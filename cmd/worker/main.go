package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/internal/telemetry"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	flush, err := telemetry.Start(ctx, "spend-guard-worker")
	if err != nil {
		return err
	}
	defer flush()
	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	c, err := telemetry.DialTemporal()
	if err != nil {
		return err
	}
	defer c.Close()
	telemetry.Serve(ctx, os.Getenv("OPS_ADDR"), func(ctx context.Context) error {
		_, err := c.CheckHealth(ctx, &client.CheckHealthRequest{})
		return errors.Join(db.Ping(ctx), err)
	})

	// Activities still running after the stop timeout are cancelled. Temporal then retries them on another
	// worker, which is safe because each one is idempotent.
	w := worker.New(c, cmp.Or(os.Getenv("TASK_QUEUE"), expense.TaskQueue), worker.Options{WorkerStopTimeout: 10 * time.Second})
	w.RegisterWorkflow(expense.Workflow)
	crash := os.Getenv("CRASH_AFTER_LEDGER_INSERT") == "1"
	if crash {
		slog.Warn("CRASH_AFTER_LEDGER_INSERT is set: this worker exits after its first ledger posting; for tests only")
	}
	w.RegisterActivity(&expense.Activities{DB: db, Extractor: extractor(db), CrashAfterLedgerInsert: crash})
	return w.Run(worker.InterruptCh())
}

// extractor uses the model agent when MODEL_URL points at an OpenAI-compatible server, and the rules parser otherwise.
func extractor(db *pgxpool.Pool) receipt.Extractor {
	url := os.Getenv("MODEL_URL")
	if url == "" {
		slog.Info("MODEL_URL not set; extracting receipts with the rules parser")
		return receipt.Parser{}
	}
	return receipt.Agent{
		Model:     receipt.HTTPModel{BaseURL: url, APIKey: os.Getenv("MODEL_API_KEY")},
		ModelName: cmp.Or(os.Getenv("MODEL"), "qwen2.5:7b-instruct"),
		Check: func(ctx context.Context, s policy.Spend) (policy.Decision, error) {
			return store.CheckPolicy(ctx, db, s)
		},
		Temperature: 0.2,
	}
}
