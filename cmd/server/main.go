package main

import (
	"cmp"
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"time"

	"go.temporal.io/sdk/client"

	"github.com/QuangNg14/spend-guard/api"
	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	tc, err := client.Dial(client.Options{HostPort: cmp.Or(os.Getenv("TEMPORAL_ADDRESS"), "127.0.0.1:7233")})
	if err != nil {
		log.Fatal(err)
	}
	defer tc.Close()

	s := &api.Server{
		DB:                db,
		Temporal:          tc,
		TaskQueue:         cmp.Or(os.Getenv("TASK_QUEUE"), expense.TaskQueue),
		ApprovalTimeout:   duration("APPROVAL_TIMEOUT", 48*time.Hour),
		EscalationTimeout: duration("ESCALATION_TIMEOUT", 24*time.Hour),
	}
	addr := cmp.Or(os.Getenv("LISTEN_ADDR"), "127.0.0.1:8080")
	srv := &http.Server{Addr: addr, Handler: s.Routes(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("listening on http://%s", addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func duration(env string, fallback time.Duration) time.Duration {
	v := os.Getenv(env)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		log.Fatalf("%s: %v", env, err)
	}
	return d
}
