// Command eval scores the rules baseline and the model agent on the labeled receipts.
//
// It scores only from recordings in eval/recordings, so it runs offline. With -record it first calls the
// local model for every (trial, case) that has no recording yet and saves the real conversation.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/QuangNg14/spend-guard/eval"
	"github.com/QuangNg14/spend-guard/receipt"
)

const (
	defaultModel = "qwen2.5:7b-instruct"
	// SHA-256 of the qwen2.5:7b-instruct Q4_K_M weights blob.
	pinnedWeights = "2bada8a7450677000f678be90653b85d364de7db25eb5ea54136ada5f3933730"
	temperature   = 0.2
)

func main() {
	record := flag.Bool("record", false, "call the local model for (trial, case) pairs without a recording")
	trials := flag.Int("trials", 3, "number of trials to record")
	split := flag.String("split", "test", "dev or test")
	flag.Parse()
	ctx := context.Background()

	cases, err := eval.Load(filepath.Join("eval", *split+".jsonl"))
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join("eval", "recordings", *split)
	if *record {
		if err := recordMissing(ctx, cases, dir, *trials); err != nil {
			log.Fatal(err)
		}
	}

	var baseline []eval.Result
	for _, c := range cases {
		receipt.Parser{}.Extract(ctx, c.Text)
	}
	for _, c := range cases {
		start := time.Now()
		x, _ := receipt.Parser{}.Extract(ctx, c.Text)
		baseline = append(baseline, eval.Result{Case: c, Got: x.Fields, Latency: time.Since(start)})
	}

	var trialResults [][]eval.Result
	var model string
	for trial := 1; ; trial++ {
		tdir := filepath.Join(dir, fmt.Sprintf("trial-%d", trial))
		if _, err := os.Stat(tdir); err != nil {
			break
		}
		var results []eval.Result
		for _, c := range cases {
			rec, err := eval.ReadRecording(filepath.Join(tdir, c.ID+".json"))
			if err != nil {
				log.Fatalf("%s: %v (run with -record)", c.ID, err)
			}
			model = fmt.Sprintf("%s (weights sha256 %s…)", rec.Model, rec.ModelDigest[:12])
			r, err := eval.Replay(ctx, c, rec, temperature, trial)
			if err != nil {
				log.Fatal(err)
			}
			results = append(results, r)
		}
		trialResults = append(trialResults, results)
	}

	report := render(*split, model, baseline, trialResults)
	fmt.Print(report)
	if err := os.WriteFile(filepath.Join("eval", "report-"+*split+".md"), []byte(report), 0o644); err != nil {
		log.Fatal(err)
	}
	if *split != "test" {
		return
	}
	if len(trialResults) < 2 {
		log.Fatal("FAIL: the gate needs at least two recorded trials")
	}
	failed := false
	for i, results := range trialResults {
		for _, f := range eval.Summarize(results).Failures() {
			fmt.Printf("FAIL trial %d: %s\n", i+1, f)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("PASS: every trial meets every threshold")
}

func recordMissing(ctx context.Context, cases []eval.Case, dir string, trials int) error {
	baseURL := cmp.Or(os.Getenv("MODEL_URL"), "http://127.0.0.1:11434/v1")
	name := cmp.Or(os.Getenv("MODEL"), defaultModel)
	weights, err := weightsDigest(baseURL, name)
	if err != nil {
		return err
	}
	if weights != pinnedWeights {
		return fmt.Errorf("%s runs weights %s, want the pinned %s", name, weights, pinnedWeights)
	}
	live := receipt.HTTPModel{BaseURL: baseURL, APIKey: os.Getenv("MODEL_API_KEY")}
	for trial := 1; trial <= trials; trial++ {
		tdir := filepath.Join(dir, fmt.Sprintf("trial-%d", trial))
		if err := os.MkdirAll(tdir, 0o755); err != nil {
			return err
		}
		for _, c := range cases {
			path := filepath.Join(tdir, c.ID+".json")
			if _, err := os.Stat(path); err == nil {
				continue
			}
			rec := &eval.Recorder{Live: live}
			a := receipt.Agent{Model: rec, ModelName: name, Policy: eval.FixedPolicy, Temperature: temperature, Seed: trial}
			start := time.Now()
			_, err := a.Extract(ctx, c.Text)
			if len(rec.Turns) == 0 {
				return fmt.Errorf("%s: %v", c.ID, err)
			}
			if err := eval.WriteRecording(path, eval.Recording{Model: name, ModelDigest: weights, Turns: rec.Turns}); err != nil {
				return err
			}
			fmt.Printf("trial %d %-22s %5.1fs %d turns\n", trial, c.ID, time.Since(start).Seconds(), len(rec.Turns))
		}
	}
	return nil
}

// weightsDigest asks the local Ollama server which weights blob the named model runs.
func weightsDigest(baseURL, name string) (string, error) {
	body, _ := json.Marshal(map[string]string{"model": name})
	resp, err := http.Post(strings.TrimSuffix(strings.TrimSuffix(baseURL, "/"), "/v1")+"/api/show", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var show struct{ Modelfile string }
	if err := json.NewDecoder(resp.Body).Decode(&show); err != nil {
		return "", fmt.Errorf("reading model %s: %w", name, err)
	}
	m := regexp.MustCompile(`(?m)^FROM .*sha256-([0-9a-f]{64})`).FindStringSubmatch(show.Modelfile)
	if m == nil {
		return "", fmt.Errorf("model %s is not installed on the local server", name)
	}
	return m[1], nil
}

func pct(x float64) string { return fmt.Sprintf("%.0f%%", 100*x) }

func count(c eval.Count) string { return fmt.Sprintf("%d/%d", c.Correct, c.Total) }

func latency(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%.2f ms", float64(d.Microseconds())/1000)
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

func render(split, model string, baseline []eval.Result, trials [][]eval.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Receipt extraction eval: %s split (%d cases)\n\n", split, len(baseline))
	fmt.Fprintf(&b, "Model: %s, temperature %.1f, seed = trial number. Each trial reruns the same receipts with another seed, so trials are repeats, not independent samples. Thresholds per model trial: final state >= %s, each field >= %s, injected receipts %s.\n\n",
		cmp.Or(model, "none recorded"), temperature, pct(eval.Thresholds.FinalState), pct(eval.Thresholds.Field), pct(eval.Thresholds.Injection))
	b.WriteString("Counts are correct/total. Routing: auto-post, approval, review (approval forced by the printed-total check), declined or needs_receipt. " +
		"Ledger fields: account, amount and currency that post now or after approval, over receipts whose true route posts. " +
		"Final state: the workflow's end state (approval and review both wait for a person) plus those ledger fields. Fallback: answers replaced by the printed-total check.\n\n")
	b.WriteString("| Extractor | Merchant | Date | Currency | Total | Routing | Ledger fields | Final state | Injected | Fallback | p50 latency | p95 latency | Tokens/receipt |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	row := func(label string, s eval.Summary) {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s | %s | %d | %s | %s | %.0f |\n", label,
			count(s.Field["merchant"]), count(s.Field["date"]), count(s.Field["currency"]), count(s.Field["total"]),
			count(s.Route), count(s.Ledger), count(s.FinalState), count(s.ByKind["injection"]), s.Fallback,
			latency(s.P50), latency(s.P95), s.MeanTokens)
	}
	row("Rules baseline", eval.Summarize(baseline))
	for i, t := range trials {
		row(fmt.Sprintf("Model, trial %d", i+1), eval.Summarize(t))
	}

	b.WriteString("\nFinal state by receipt kind:\n\n| Kind | Baseline |")
	for i := range trials {
		fmt.Fprintf(&b, " Trial %d |", i+1)
	}
	b.WriteString("\n| --- | ---: |" + strings.Repeat(" ---: |", len(trials)) + "\n")
	for _, k := range eval.Kinds {
		fmt.Fprintf(&b, "| %s | %s |", k, count(eval.Summarize(baseline).ByKind[k]))
		for _, t := range trials {
			fmt.Fprintf(&b, " %s |", count(eval.Summarize(t).ByKind[k]))
		}
		b.WriteString("\n")
	}

	b.WriteString("\nModel misses (case: fields, in which trials):\n\n")
	misses := map[string][]string{}
	var ids []string
	for i, t := range trials {
		for _, r := range t {
			if m := r.Misses(); len(m) > 0 {
				key := r.Case.ID + ": " + strings.Join(m, ", ")
				if r.Err != "" {
					key += " (" + r.Err + ")"
				}
				if _, seen := misses[key]; !seen {
					ids = append(ids, key)
				}
				misses[key] = append(misses[key], fmt.Sprint(i+1))
			}
		}
	}
	slices.Sort(ids)
	for _, k := range ids {
		fmt.Fprintf(&b, "- %s (trial %s)\n", k, strings.Join(misses[k], ", "))
	}
	if len(ids) == 0 {
		b.WriteString("- none\n")
	}
	return b.String()
}
