package api

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/QuangNg14/spend-guard/store"
)

// ObserveBusiness reports open expenses and budgets, read from PostgreSQL whenever metrics are collected.
func (s *Server) ObserveBusiness() error {
	m := otel.Meter("spend-guard")
	var gauges []metric.Observable
	var failed error
	gauge := func(name, description string) metric.Int64ObservableGauge {
		g, err := m.Int64ObservableGauge(name, metric.WithDescription(description))
		if err != nil {
			failed = err
		}
		gauges = append(gauges, g)
		return g
	}
	open := gauge("spend_guard.expenses.open", "Unfinished expenses by status.")
	stuck := gauge("spend_guard.expenses.stuck", "Expenses that wait for the system, not a person, and have not moved for an hour.")
	budget := gauge("spend_guard.budget.limit.cents", "Monthly budget by category.")
	spent := gauge("spend_guard.budget.spent.cents", "Spent this month by category, for categories with a budget.")
	if failed != nil {
		return failed
	}
	_, err := m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		byStatus, late, err := store.OpenExpenses(ctx, s.DB)
		if err != nil {
			return err
		}
		for status, n := range byStatus {
			o.ObserveInt64(open, n, metric.WithAttributes(attribute.String("status", status)))
		}
		o.ObserveInt64(stuck, late)
		uses, err := store.Budgets(ctx, s.DB)
		if err != nil {
			return err
		}
		for _, u := range uses {
			category := metric.WithAttributes(attribute.String("category", u.Category))
			o.ObserveInt64(budget, u.BudgetCents, category)
			o.ObserveInt64(spent, u.SpentCents, category)
		}
		return nil
	}, gauges...)
	return err
}
