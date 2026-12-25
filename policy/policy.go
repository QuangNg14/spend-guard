// Package policy decides whether a single spend is allowed under a spend policy.
package policy

import (
	"fmt"
	"strings"
)

type Policy struct {
	Version              int64            `json:"version"`
	CategoryLimits       map[string]int64 `json:"categoryLimits"`
	MonthlyBudgets       map[string]int64 `json:"monthlyBudgets"` // a category without one has no budget
	BlockedMerchants     []string         `json:"blockedMerchants"`
	ReceiptRequiredCents int64            `json:"receiptRequiredCents"`
}

type Spend struct {
	Merchant    string `json:"merchant"`
	Category    string `json:"category"`
	AmountCents int64  `json:"amountCents"`
	Currency    string `json:"currency"`
	// Review is set when the spend's figures could not be verified and a person must check them.
	Review string `json:"review,omitempty"`
}

type Outcome string

const (
	Approved      Outcome = "approved"
	NeedsApproval Outcome = "needs_approval"
	Declined      Outcome = "declined"
	// NeedsReceipt means the spend lacks a merchant, a currency or a positive amount, so nothing can be decided or posted.
	NeedsReceipt Outcome = "needs_receipt"
)

type Decision struct {
	Outcome         Outcome  `json:"outcome"`
	ReceiptRequired bool     `json:"receiptRequired"`
	Reasons         []string `json:"reasons"`
	PolicyVersion   int64    `json:"policyVersion"`
}

// Evaluate applies every rule and returns the most severe outcome with a reason for each rule that fired.
// monthSpent is what the spend's category has already used of its budget this month; it is ignored without a budget.
func Evaluate(p Policy, s Spend, monthSpent int64) Decision {
	d := Decision{Outcome: Approved, PolicyVersion: p.Version}
	if strings.TrimSpace(s.Merchant) == "" {
		d.Reasons = append(d.Reasons, "no merchant was found")
	}
	if s.Currency == "" {
		d.Reasons = append(d.Reasons, "no currency was found")
	}
	if s.AmountCents <= 0 {
		d.Reasons = append(d.Reasons, "no positive total was found")
	}
	if len(d.Reasons) > 0 {
		d.Outcome = NeedsReceipt
		return d
	}
	escalate := func(o Outcome, reason string) {
		if o == Declined || d.Outcome == Approved {
			d.Outcome = o
		}
		d.Reasons = append(d.Reasons, reason)
	}

	for _, m := range p.BlockedMerchants {
		if strings.EqualFold(strings.TrimSpace(m), strings.TrimSpace(s.Merchant)) {
			escalate(Declined, fmt.Sprintf("merchant %q is blocked", s.Merchant))
		}
	}
	limit, known := p.CategoryLimits[s.Category]
	switch {
	case s.Category == "":
		escalate(NeedsApproval, "merchant category is unknown")
	case !known:
		escalate(Declined, fmt.Sprintf("category %q is not allowed", s.Category))
	case s.Currency != "USD":
		escalate(NeedsApproval, fmt.Sprintf("%s spend needs review because limits are in USD", s.Currency))
	case s.AmountCents > limit:
		escalate(NeedsApproval, fmt.Sprintf("%s exceeds the %s limit of %s", Dollars(s.AmountCents), s.Category, Dollars(limit)))
	}
	if budget, ok := p.MonthlyBudgets[s.Category]; ok && s.Currency == "USD" && s.AmountCents > budget-monthSpent {
		escalate(NeedsApproval, fmt.Sprintf("only %s of the %s monthly %s budget is left",
			Dollars(max(0, budget-monthSpent)), Dollars(budget), s.Category))
	}
	if s.Review != "" {
		escalate(NeedsApproval, s.Review)
	}
	if d.Outcome == Approved {
		d.Reasons = append(d.Reasons, fmt.Sprintf("within the %s limit of %s", s.Category, Dollars(limit)))
	}
	if s.AmountCents >= p.ReceiptRequiredCents {
		d.ReceiptRequired = true
		d.Reasons = append(d.Reasons, fmt.Sprintf("receipt required at or above %s", Dollars(p.ReceiptRequiredCents)))
	}
	return d
}

// Validate rejects a policy an admin should not be able to save.
func (p Policy) Validate() error {
	if len(p.CategoryLimits) == 0 {
		return fmt.Errorf("at least one category limit is required")
	}
	for c, limit := range p.CategoryLimits {
		if c == "" || c != strings.ToLower(strings.TrimSpace(c)) {
			return fmt.Errorf("category %q must be lowercase with no surrounding spaces", c)
		}
		if limit < 0 {
			return fmt.Errorf("limit for %q must not be negative", c)
		}
	}
	for c, budget := range p.MonthlyBudgets {
		if _, ok := p.CategoryLimits[c]; !ok {
			return fmt.Errorf("budget for %q needs a category limit too", c)
		}
		if budget < 0 {
			return fmt.Errorf("budget for %q must not be negative", c)
		}
	}
	for _, m := range p.BlockedMerchants {
		if strings.TrimSpace(m) == "" {
			return fmt.Errorf("blocked merchant names must not be empty")
		}
	}
	if p.ReceiptRequiredCents < 0 {
		return fmt.Errorf("receipt threshold must not be negative")
	}
	return nil
}

func Dollars(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s$%d.%02d", sign, cents/100, cents%100)
}
