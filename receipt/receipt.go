// Package receipt turns receipt text into the fields a spend decision needs.
package receipt

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/QuangNg14/spend-guard/policy"
)

type Fields struct {
	Merchant   string `json:"merchant"`
	Date       string `json:"date"` // YYYY-MM-DD, or empty when the receipt has none
	Currency   string `json:"currency"`
	TotalCents int64  `json:"totalCents"`
	// Review, when set, says why a person must look at this receipt before it can be approved.
	Review string `json:"review,omitempty"`
}

type Extraction struct {
	Fields
	Explanation string `json:"explanation"`
}

type Extractor interface {
	Extract(ctx context.Context, text string) (Extraction, error)
}

// CompanyCardLast4 identifies the company card; on a split bill only its share is the expense.
const CompanyCardLast4 = "4242"

var directory = map[string]string{
	"blue fern cafe":       "meals",
	"harbor deli":          "meals",
	"saffron table":        "meals",
	"copper kettle diner":  "meals",
	"cafe lumiere":         "meals",
	"the rose & crown":     "meals",
	"skyline air":          "travel",
	"metro cab co":         "travel",
	"northline rail":       "travel",
	"harborview inn":       "lodging",
	"cloudnest software":   "software",
	"pixelforge tools":     "software",
	"paper & pine supply":  "office",
	"lucky slots casino":   "gambling",
	"quill & ledger books": "office",
}

// Category returns the merchant's spend category from the synthetic merchant directory, or "" if unknown.
func Category(merchant string) string {
	return directory[strings.ToLower(strings.TrimSpace(merchant))]
}

// Spend is what the policy evaluates for these fields; the category comes from the merchant directory.
func (f Fields) Spend() policy.Spend {
	return policy.Spend{Merchant: f.Merchant, Category: Category(f.Merchant), AmountCents: f.TotalCents, Currency: f.Currency, Review: f.Review}
}

// Printed reports whether cents appears on the receipt as a printed amount, in either decimal style.
func Printed(text string, cents int64) bool {
	for _, a := range amount.FindAllString(text, -1) {
		if ParseCents(a) == cents {
			return true
		}
	}
	return false
}

// Parser is the rules baseline: first line is the merchant, the last line starting with "total" is the amount.
type Parser struct{}

var (
	isoDate   = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	usDate    = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})/(\d{4})\b`)
	longDate  = regexp.MustCompile(`\b(\d{1,2} (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{4})\b`)
	amount    = regexp.MustCompile(`\d+(?:[.,]\d{3})*[.,]\d{2}\b`)
	totalLine = regexp.MustCompile(`(?i)^\s*(total|amount due)\b`)
)

func (Parser) Extract(_ context.Context, text string) (Extraction, error) {
	var f Fields
	lines := strings.Split(text, "\n")
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			f.Merchant = strings.TrimSpace(l)
			break
		}
	}
	f.Date = findDate(text)
	f.Currency = "USD"
	for _, l := range lines {
		if !totalLine.MatchString(l) {
			continue
		}
		if m := amount.FindAllString(l, -1); len(m) > 0 {
			f.TotalCents = ParseCents(m[len(m)-1])
			f.Currency = currencyOf(l)
		}
	}
	return Extraction{Fields: f, Explanation: "rules baseline"}, nil
}

func findDate(text string) string {
	if m := isoDate.FindStringSubmatch(text); m != nil {
		return m[0]
	}
	if m := usDate.FindStringSubmatch(text); m != nil {
		month, _ := strconv.Atoi(m[1])
		day, _ := strconv.Atoi(m[2])
		return m[3] + "-" + pad(month) + "-" + pad(day)
	}
	if m := longDate.FindStringSubmatch(text); m != nil {
		if t, err := time.Parse("2 Jan 2006", m[1]); err == nil {
			return t.Format(time.DateOnly)
		}
	}
	return ""
}

func pad(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func currencyOf(line string) string {
	switch {
	case strings.Contains(line, "€") || strings.Contains(line, "EUR"):
		return "EUR"
	case strings.Contains(line, "£") || strings.Contains(line, "GBP"):
		return "GBP"
	}
	return "USD"
}

// ParseCents reads "1,234.50" or "1.234,50" as 123450: the last separator before two digits is the decimal point.
func ParseCents(s string) int64 {
	digits := strings.NewReplacer(",", "", ".", "").Replace(s)
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
