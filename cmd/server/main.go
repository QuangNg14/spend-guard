package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.temporal.io/sdk/client"

	"github.com/QuangNg14/spend-guard/api"
	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/internal/telemetry"
	"github.com/QuangNg14/spend-guard/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	// Docker and Kubernetes stop a container with SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	flush, err := telemetry.Start(ctx, "spend-guard-server")
	if err != nil {
		return err
	}
	defer flush()

	approvalTimeout, err1 := duration("APPROVAL_TIMEOUT", 48*time.Hour)
	escalationTimeout, err2 := duration("ESCALATION_TIMEOUT", 24*time.Hour)
	rateLimit, err3 := strconv.ParseFloat(cmp.Or(os.Getenv("RATE_LIMIT"), "20"), 64)
	if err3 != nil || rateLimit < 0 {
		err3 = fmt.Errorf("RATE_LIMIT=%q is not a number of requests per second; use 0 for no limit", os.Getenv("RATE_LIMIT"))
	}
	tlsConfig, err4 := serverTLS(os.Getenv("TLS_CERT_FILE"), os.Getenv("TLS_KEY_FILE"))
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	tc, err := telemetry.DialTemporal()
	if err != nil {
		return err
	}
	defer tc.Close()
	telemetry.Serve(ctx, os.Getenv("OPS_ADDR"), func(ctx context.Context) error {
		_, err := tc.CheckHealth(ctx, &client.CheckHealthRequest{})
		return errors.Join(db.Ping(ctx), err)
	})

	s := &api.Server{
		DB:                db,
		Temporal:          tc,
		TaskQueue:         cmp.Or(os.Getenv("TASK_QUEUE"), expense.TaskQueue),
		ApprovalTimeout:   approvalTimeout,
		EscalationTimeout: escalationTimeout,
		RateLimit:         rateLimit,
	}
	if err := s.ObserveBusiness(); err != nil {
		return err
	}
	go resume(ctx, s)
	addr := cmp.Or(os.Getenv("LISTEN_ADDR"), "127.0.0.1:8080")
	srv := &http.Server{
		Addr:              addr,
		Handler:           otelhttp.NewHandler(s.Routes(), "http"),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSConfig:         tlsConfig,
	}
	failed := make(chan error, 1)
	if tlsConfig != nil {
		go func() { failed <- srv.ListenAndServeTLS("", "") }()
		slog.Info("listening", "url", "https://"+addr)
	} else {
		go func() { failed <- srv.ListenAndServe() }()
		slog.Info("listening", "url", "http://"+addr)
	}
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(grace)
}

// resume picks up expenses that have no workflow: once a minute those the system should be working on, and at start
// and once an hour also those that wait for a person, which can be many and lose nothing by waiting.
func resume(ctx context.Context, s *api.Server) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for minute := 0; ; minute++ {
		statuses, age := store.SystemStatuses, time.Minute // a request may still be starting a newer one
		if minute%60 == 0 {
			statuses, age = slices.Concat(store.SystemStatuses, store.PeopleStatuses), 0
		}
		n, err := s.Resume(ctx, statuses, age)
		if n > 0 {
			slog.Warn("started workflows for expenses that had none", "expenses", n)
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("looking for expenses without a workflow", "error", err)
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

// serverTLS returns nil when no certificate is configured. The files are read again for every handshake, so a
// renewed certificate is used without a restart.
func serverTLS(certFile, keyFile string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if _, err := tls.LoadX509KeyPair(certFile, keyFile); err != nil {
		return nil, fmt.Errorf("TLS_CERT_FILE and TLS_KEY_FILE: %w", err)
	}
	return &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		c, err := tls.LoadX509KeyPair(certFile, keyFile)
		return &c, err
	}}, nil
}

func duration(env string, fallback time.Duration) (time.Duration, error) {
	v := os.Getenv(env)
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s=%q is not a positive duration such as 48h", env, v)
	}
	return d, nil
}
