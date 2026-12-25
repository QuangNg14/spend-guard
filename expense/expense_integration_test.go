//go:build integration

package expense_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/QuangNg14/spend-guard/api"
	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/internal/pgtest"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

const travelReceipt = `SKYLINE AIR
Booking ref QX7Y2
Date: 2026-10-14
Fare                      512.00
Taxes and fees             88.00
TOTAL                 USD 600.00
VISA ****4242`

const lunchReceipt = `BLUE FERN CAFE
412 Harbor Way
10/14/2026 12:41
Oat latte                   4.75
Avocado toast              11.50
Tax                         2.15
TOTAL                      18.40
VISA ****4242`

type harness struct {
	t     *testing.T
	s     *api.Server
	db    *pgxpool.Pool
	dbURL string
	queue string
	tc    client.Client
	api   string
}

func newHarness(t *testing.T, approvalTimeout time.Duration) *harness {
	db, dbURL := pgtest.New(t)
	tc, err := client.Dial(client.Options{HostPort: os.Getenv("TEMPORAL_ADDRESS")})
	if err != nil {
		t.Fatalf("Temporal: %v (run through scripts/local.py)", err)
	}
	t.Cleanup(tc.Close)
	h := &harness{t: t, db: db, dbURL: dbURL, queue: fmt.Sprintf("test-%d", rand.Uint64()), tc: tc}
	h.s = &api.Server{DB: db, Temporal: tc, TaskQueue: h.queue, ApprovalTimeout: approvalTimeout, EscalationTimeout: time.Hour}
	srv := httptest.NewServer(h.s.Routes())
	t.Cleanup(srv.Close)
	h.api = srv.URL
	return h
}

// output collects what a child process prints while the test may be reading it.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

type workerProc struct {
	cmd  *exec.Cmd
	out  *output
	done chan error
}

func (h *harness) startWorker(env ...string) *workerProc {
	bin := os.Getenv("WORKER_BIN")
	if bin == "" {
		h.t.Fatal("WORKER_BIN is required (run through scripts/local.py)")
	}
	w := &workerProc{cmd: exec.Command(bin), out: &output{}, done: make(chan error, 1)}
	w.cmd.Env = append(os.Environ(), append(env, "DATABASE_URL="+h.dbURL, "TASK_QUEUE="+h.queue)...)
	w.cmd.Stdout, w.cmd.Stderr = w.out, w.out
	if err := w.cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	go func() { w.done <- w.cmd.Wait() }()
	h.t.Cleanup(func() {
		w.cmd.Process.Kill()
		if h.t.Failed() {
			h.t.Logf("worker %d output:\n%s", w.cmd.Process.Pid, w.out)
		}
	})
	return w
}

// post sends body as the given person. The manager and finance hold their roles; anyone else holds none.
func (h *harness) post(path string, body any, person string) int {
	h.t.Helper()
	roles := map[string][]string{"manager@example.test": {store.RoleApprover}, "finance@example.test": {store.RoleFinance}}[person]
	token, err := store.IssueToken(context.Background(), h.db, "test", person, roles, time.Hour)
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", h.api+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (h *harness) status(id string) string {
	var s string
	if err := h.db.QueryRow(context.Background(), `SELECT status FROM expenses WHERE id = $1`, id).Scan(&s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *harness) waitForStatus(id, want string) {
	h.t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for h.status(id) != want {
		if time.Now().After(deadline) {
			h.t.Fatalf("expense %s is %q after 45s, want %q", id, h.status(id), want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type ledgerRow struct {
	id, amount int64
	account    string
}

func (h *harness) ledger(id string) []ledgerRow {
	rows, err := h.db.Query(context.Background(),
		`SELECT id, amount_cents, account FROM ledger_entries WHERE source = $1 ORDER BY id`, "expense:"+id)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []ledgerRow
	for rows.Next() {
		var r ledgerRow
		rows.Scan(&r.id, &r.amount, &r.account)
		out = append(out, r)
	}
	return out
}

func (h *harness) result(id string) expense.Result {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var res expense.Result
	if err := h.tc.GetWorkflow(ctx, id, "").Get(ctx, &res); err != nil {
		h.t.Fatal(err)
	}
	return res
}

func submit(id, text string) map[string]string {
	return map[string]string{"id": id, "receiptText": text}
}

func (h *harness) hasEvent(id string, want enums.EventType) bool {
	h.t.Helper()
	it := h.tc.GetWorkflowHistory(context.Background(), id, "", false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		ev, err := it.Next()
		if err != nil {
			h.t.Fatal(err)
		}
		if ev.EventType == want {
			return true
		}
	}
	return false
}

func (h *harness) waitForEvent(id string, want enums.EventType) {
	h.t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for !h.hasEvent(id, want) {
		if time.Now().After(deadline) {
			h.t.Fatalf("no %s in the history of %s after 45s", want, id)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A receipt with no readable total ends in needs_receipt: nothing is posted, and posting it anyway is refused as a
// permanent error rather than retried.
func TestUnreadableReceiptEndsWithoutPosting(t *testing.T) {
	h := newHarness(t, time.Hour)
	const id = "exp-blurry-1"
	h.startWorker()
	if code := h.post("/api/expenses", submit(id, "HARBOR DELI\nthank you, come again"), "dana@example.test"); code != 202 {
		t.Fatalf("submit: status %d", code)
	}
	if res := h.result(id); res.Status != "needs_receipt" || h.status(id) != "needs_receipt" || len(h.ledger(id)) != 0 {
		t.Fatalf("result %+v, status %q, ledger %+v", res, h.status(id), h.ledger(id))
	}
	if _, err := store.PostExpense(context.Background(), h.db, id); !store.IsPermanent(err) {
		t.Fatalf("posting an unreadable expense: %v, want a permanent error", err)
	}
}

// The approval wait and the escalation timer live in Temporal, not in the worker: the worker is killed while the
// expense waits, the 4-second approval timeout expires while no worker exists, and a new worker escalates and
// then posts once finance approves.
func TestApprovalSurvivesWorkerLossAndEscalates(t *testing.T) {
	h := newHarness(t, 4*time.Second)
	const id = "exp-travel-1"
	first := h.startWorker()

	if code := h.post("/api/expenses", submit(id, travelReceipt), "dana@example.test"); code != 202 {
		t.Fatalf("submit: status %d", code)
	}
	h.waitForStatus(id, "needs_approval")
	h.waitForEvent(id, enums.EVENT_TYPE_TIMER_STARTED)

	first.cmd.Process.Kill()
	<-first.done
	deadline := time.Now().Add(15 * time.Second)
	for !h.hasEvent(id, enums.EVENT_TYPE_TIMER_FIRED) {
		if time.Now().After(deadline) {
			t.Fatal("the approval timer did not fire while no worker ran")
		}
		time.Sleep(250 * time.Millisecond)
	}
	if s := h.status(id); s != "needs_approval" {
		t.Fatalf("status %q while no worker runs; nothing should have executed", s)
	}

	h.startWorker()
	h.waitForStatus(id, "escalated")
	if code := h.post("/api/expenses/"+id+"/approval", map[string]any{"approved": true}, "manager@example.test"); code != 403 {
		t.Fatalf("manager deciding after escalation: status %d, want 403", code)
	}
	if code := h.post("/api/expenses/"+id+"/approval", map[string]any{"approved": true, "note": "client offsite"}, "finance@example.test"); code != 202 {
		t.Fatalf("approval: status %d", code)
	}
	h.waitForStatus(id, "posted")

	res := h.result(id)
	rows := h.ledger(id)
	if len(rows) != 1 || rows[0] != (ledgerRow{res.LedgerEntryID, 60000, "travel"}) || res.Status != "posted" {
		t.Fatalf("ledger %+v, result %+v; want one $600.00 travel entry", rows, res)
	}

	var trail []string
	r, _ := h.db.Query(context.Background(), `SELECT actor || ' ' || action FROM audit_log WHERE subject = $1 ORDER BY id`, "expense:"+id)
	for r.Next() {
		var s string
		r.Scan(&s)
		trail = append(trail, s)
	}
	if strings.Join(trail, "; ") != "system expense.escalated; finance@example.test expense.approved" {
		t.Fatalf("audit trail: %q", trail)
	}

	if code := h.post("/api/expenses", submit(id, travelReceipt), "dana@example.test"); code != 202 {
		t.Fatalf("resubmit: status %d", code)
	}
	if code := h.post("/api/expenses", submit(id, travelReceipt+"\nedited"), "dana@example.test"); code != 409 {
		t.Fatalf("resubmit with different content: status %d, want 409", code)
	}
	if code := h.post("/api/expenses/"+id+"/approval", map[string]any{"approved": true}, "finance@example.test"); code != 409 {
		t.Fatalf("approving a posted expense: status %d, want 409", code)
	}
	if rows := h.ledger(id); len(rows) != 1 {
		t.Fatalf("ledger rows after resubmission: %d", len(rows))
	}
}

// The posting activity commits its ledger row and the worker exits before reporting completion. Temporal retries
// the activity on a new worker, which finds the row by its idempotency key instead of inserting another.
func TestRetriedPostingWritesOneLedgerEntry(t *testing.T) {
	h := newHarness(t, time.Hour)
	const id = "exp-lunch-1"
	crashing := h.startWorker("CRASH_AFTER_LEDGER_INSERT=1")
	if code := h.post("/api/expenses", submit(id, lunchReceipt), "dana@example.test"); code != 202 {
		t.Fatalf("submit: status %d", code)
	}

	select {
	case err := <-crashing.done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Fatalf("worker exit: %v", err)
		}
	case <-time.After(45 * time.Second):
		t.Fatal("worker did not reach the ledger insert")
	}
	if rows := h.ledger(id); len(rows) != 1 {
		t.Fatalf("after the crash: %d ledger rows, want the committed one", len(rows))
	}
	desc, err := h.tc.DescribeWorkflow(context.Background(), id, "")
	if err != nil || desc.Status != enums.WORKFLOW_EXECUTION_STATUS_RUNNING {
		t.Fatalf("workflow should still be running: %v %v", err, desc)
	}

	h.startWorker()
	res := h.result(id)
	rows := h.ledger(id)
	if len(rows) != 1 || rows[0] != (ledgerRow{res.LedgerEntryID, 1840, "meals"}) || res.Status != "posted" {
		t.Fatalf("ledger %+v, result %+v; want the original entry only", rows, res)
	}

	var postScheduled int64
	var attempts int32
	it := h.tc.GetWorkflowHistory(context.Background(), id, "", false, enums.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for it.HasNext() {
		ev, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		if s := ev.GetActivityTaskScheduledEventAttributes(); s != nil && s.ActivityType.GetName() == "Post" {
			postScheduled = ev.EventId
		}
		if s := ev.GetActivityTaskStartedEventAttributes(); s != nil && s.ScheduledEventId == postScheduled {
			attempts = s.Attempt
		}
	}
	if attempts != 2 {
		t.Fatalf("posting ran %d times, want 2 (the crashed attempt and the retry)", attempts)
	}
}

// Expenses can be left without a workflow: a server stops between storing the receipt and starting it, or Temporal
// loses its data. A sweep starts one for each, which continues from the status PostgreSQL holds.
func TestExpensesWithoutAWorkflowAreResumed(t *testing.T) {
	h := newHarness(t, time.Hour)
	ctx := context.Background()
	if code := h.post("/api/expenses", submit("exp-started", lunchReceipt), "dana@example.test"); code != 202 {
		t.Fatalf("submit: status %d", code)
	}
	trip := receipt.Extraction{Fields: receipt.Fields{Merchant: "Skyline Air", Currency: "USD", TotalCents: 60000}}
	for _, id := range []string{"exp-stored", "exp-waiting", "exp-escalated", "exp-approved"} {
		if _, err := store.CreateExpense(ctx, h.db, id, "dana@example.test", travelReceipt); err != nil {
			t.Fatal(err)
		}
		if id == "exp-stored" {
			continue
		}
		if err := store.SaveExtraction(ctx, h.db, id, trip); err != nil {
			t.Fatal(err)
		}
		if d, err := store.DecideExpense(ctx, h.db, id, trip.Spend()); err != nil || d.Outcome != policy.NeedsApproval {
			t.Fatalf("%s: %+v, %v", id, d, err)
		}
	}
	if err := errors.Join(store.EscalateExpense(ctx, h.db, "exp-escalated"),
		store.RecordApproval(ctx, h.db, "exp-approved", true, "manager@example.test", "")); err != nil {
		t.Fatal(err)
	}

	all := slices.Concat(store.SystemStatuses, store.PeopleStatuses)
	for _, step := range []struct {
		statuses []string
		age      time.Duration
		want     int
	}{
		{all, time.Minute, 0}, // too recent
		{store.SystemStatuses, 0, 2},
		{all, 0, 2},
		{all, 0, 0},
	} {
		if n, err := h.s.Resume(ctx, step.statuses, step.age); n != step.want || err != nil {
			t.Fatalf("%v older than %s: resumed %d, %v; want %d", step.statuses, step.age, n, err, step.want)
		}
	}

	h.startWorker()
	h.waitForStatus("exp-stored", "needs_approval")
	yes := map[string]any{"approved": true}
	for id, person := range map[string]string{"exp-stored": "manager", "exp-waiting": "manager", "exp-escalated": "finance"} {
		if code := h.post("/api/expenses/"+id+"/approval", yes, person+"@example.test"); code != 202 {
			t.Fatalf("approving %s: status %d", id, code)
		}
	}
	for id, cents := range map[string]int64{"exp-started": 1840, "exp-stored": 60000, "exp-waiting": 60000, "exp-escalated": 60000, "exp-approved": 60000} {
		if res, rows := h.result(id), h.ledger(id); res.Status != "posted" || h.status(id) != "posted" || len(rows) != 1 || rows[0].amount != cents {
			t.Fatalf("%s: result %+v, status %s, ledger %+v", id, res, h.status(id), rows)
		}
	}
}
