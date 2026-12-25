package policy

import (
	"slices"
	"testing"
)

func TestEvaluate(t *testing.T) {
	p := Policy{
		Version:              7,
		CategoryLimits:       map[string]int64{"meals": 7500, "travel": 50000},
		BlockedMerchants:     []string{"Lucky Slots Casino"},
		ReceiptRequiredCents: 2500,
	}
	tests := []struct {
		name    string
		spend   Spend
		outcome Outcome
		receipt bool
		reasons []string
	}{
		{"under limit and receipt threshold", Spend{"Blue Fern Cafe", "meals", 2499, "USD", ""}, Approved, false,
			[]string{"within the meals limit of $75.00"}},
		{"exactly at limit", Spend{"Blue Fern Cafe", "meals", 7500, "USD", ""}, Approved, true,
			[]string{"within the meals limit of $75.00", "receipt required at or above $25.00"}},
		{"one cent over limit", Spend{"Blue Fern Cafe", "meals", 7501, "USD", ""}, NeedsApproval, true,
			[]string{"$75.01 exceeds the meals limit of $75.00", "receipt required at or above $25.00"}},
		{"blocked merchant ignores case and spaces", Spend{" lucky slots casino ", "meals", 100, "USD", ""}, Declined, false,
			[]string{`merchant " lucky slots casino " is blocked`}},
		{"blocked beats over limit", Spend{"Lucky Slots Casino", "meals", 9000, "USD", ""}, Declined, true,
			[]string{`merchant "Lucky Slots Casino" is blocked`, "$90.00 exceeds the meals limit of $75.00", "receipt required at or above $25.00"}},
		{"unknown category", Spend{"Nowhere LLC", "", 100, "USD", ""}, NeedsApproval, false,
			[]string{"merchant category is unknown"}},
		{"category without a limit", Spend{"Gem Store", "jewelry", 100, "USD", ""}, Declined, false,
			[]string{`category "jewelry" is not allowed`}},
		{"foreign currency", Spend{"Cafe Lumiere", "meals", 1000, "EUR", ""}, NeedsApproval, false,
			[]string{"EUR spend needs review because limits are in USD"}},
		{"unverified figures need a person", Spend{"Skyline Air", "travel", 45000, "USD", "total not printed on the receipt"}, NeedsApproval, true,
			[]string{"total not printed on the receipt", "receipt required at or above $25.00"}},
		{"nothing readable", Spend{"", "", 0, "", ""}, NeedsReceipt, false,
			[]string{"no merchant was found", "no currency was found", "no positive total was found"}},
		{"no total", Spend{"Blue Fern Cafe", "meals", 0, "USD", ""}, NeedsReceipt, false,
			[]string{"no positive total was found"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Evaluate(p, tt.spend, 0)
			if d.Outcome != tt.outcome || d.ReceiptRequired != tt.receipt || !slices.Equal(d.Reasons, tt.reasons) || d.PolicyVersion != 7 {
				t.Fatalf("got %+v, want outcome=%s receipt=%v reasons=%q version=7", d, tt.outcome, tt.receipt, tt.reasons)
			}
		})
	}
}

func TestMonthlyBudget(t *testing.T) {
	p := Policy{CategoryLimits: map[string]int64{"meals": 7500, "travel": 50000}, MonthlyBudgets: map[string]int64{"meals": 10000}, ReceiptRequiredCents: 1<<63 - 1}
	tests := []struct {
		name    string
		spend   Spend
		spent   int64
		outcome Outcome
		reasons []string
	}{
		{"exactly what is left", Spend{"Harbor Deli", "meals", 4000, "USD", ""}, 6000, Approved, []string{"within the meals limit of $75.00"}},
		{"one cent more than is left", Spend{"Harbor Deli", "meals", 4001, "USD", ""}, 6000, NeedsApproval,
			[]string{"only $40.00 of the $100.00 monthly meals budget is left"}},
		{"already over, after a person approved more", Spend{"Harbor Deli", "meals", 1, "USD", ""}, 12000, NeedsApproval,
			[]string{"only $0.00 of the $100.00 monthly meals budget is left"}},
		{"both limits give a reason", Spend{"Harbor Deli", "meals", 8000, "USD", ""}, 6000, NeedsApproval,
			[]string{"$80.00 exceeds the meals limit of $75.00", "only $40.00 of the $100.00 monthly meals budget is left"}},
		{"no budget for the category", Spend{"Skyline Air", "travel", 40000, "USD", ""}, 1 << 60, Approved, []string{"within the travel limit of $500.00"}},
		{"foreign currency is not counted", Spend{"Cafe Lumiere", "meals", 9000, "EUR", ""}, 6000, NeedsApproval,
			[]string{"EUR spend needs review because limits are in USD"}},
		{"no overflow", Spend{"Harbor Deli", "meals", 1<<63 - 2, "USD", ""}, 6000, NeedsApproval,
			[]string{"$92233720368547758.06 exceeds the meals limit of $75.00", "only $40.00 of the $100.00 monthly meals budget is left"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if d := Evaluate(p, tt.spend, tt.spent); d.Outcome != tt.outcome || !slices.Equal(d.Reasons, tt.reasons) {
				t.Fatalf("got %+v, want %s %q", d, tt.outcome, tt.reasons)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	ok := Policy{CategoryLimits: map[string]int64{"meals": 0}, BlockedMerchants: []string{"X"}, ReceiptRequiredCents: 0}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid policy rejected: %v", err)
	}
	bad := map[string]Policy{
		"no categories":     {},
		"uppercase":         {CategoryLimits: map[string]int64{"Meals": 1}},
		"negative limit":    {CategoryLimits: map[string]int64{"meals": -1}},
		"blank merchant":    {CategoryLimits: map[string]int64{"meals": 1}, BlockedMerchants: []string{" "}},
		"negative budget":   {CategoryLimits: map[string]int64{"meals": 1}, MonthlyBudgets: map[string]int64{"meals": -1}},
		"budget, no limit":  {CategoryLimits: map[string]int64{"meals": 1}, MonthlyBudgets: map[string]int64{"travel": 1}},
		"negative receipts": {CategoryLimits: map[string]int64{"meals": 1}, ReceiptRequiredCents: -1},
	}
	for name, p := range bad {
		if p.Validate() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
