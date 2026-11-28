package main

import (
	"cmp"
	"context"
	"log"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

func main() {
	db, err := store.Open(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	c, err := client.Dial(client.Options{HostPort: cmp.Or(os.Getenv("TEMPORAL_ADDRESS"), "127.0.0.1:7233")})
	if err != nil {
		log.Fatal(err)
	}
	defer c.Close()

	w := worker.New(c, cmp.Or(os.Getenv("TASK_QUEUE"), expense.TaskQueue), worker.Options{})
	w.RegisterWorkflow(expense.Workflow)
	w.RegisterActivity(&expense.Activities{
		DB:                     db,
		Extractor:              extractor(db),
		CrashAfterLedgerInsert: os.Getenv("CRASH_AFTER_LEDGER_INSERT") == "1",
	})
	if err := w.Run(worker.InterruptCh()); err != nil {
		log.Fatal(err)
	}
}

// extractor uses the model agent when MODEL_URL points at an OpenAI-compatible server, and the rules parser otherwise.
func extractor(db *pgxpool.Pool) receipt.Extractor {
	url := os.Getenv("MODEL_URL")
	if url == "" {
		log.Print("MODEL_URL not set; extracting receipts with the rules parser")
		return receipt.Parser{}
	}
	return receipt.Agent{
		Model:       receipt.HTTPModel{BaseURL: url, APIKey: os.Getenv("MODEL_API_KEY")},
		ModelName:   cmp.Or(os.Getenv("MODEL"), "qwen2.5:7b-instruct"),
		Policy:      func(ctx context.Context) (policy.Policy, error) { return store.CurrentPolicy(ctx, db) },
		Temperature: 0.2,
	}
}
