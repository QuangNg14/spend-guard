package main

import (
	"cmp"
	"context"
	"log"
	"os"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/QuangNg14/spend-guard/expense"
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
		Extractor:              receipt.Parser{},
		CrashAfterLedgerInsert: os.Getenv("CRASH_AFTER_LEDGER_INSERT") == "1",
	})
	if err := w.Run(worker.InterruptCh()); err != nil {
		log.Fatal(err)
	}
}
