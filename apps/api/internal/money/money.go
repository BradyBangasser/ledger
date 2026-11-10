// Package money converts between integer cents and human-entered dollar strings.
package money

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// MaxCents is the largest amount ledger stores (the Postgres integer limit, about $21M).
const MaxCents = 1<<31 - 1

// ParseDollars parses "12", "12.5", "$1,200.00" or "-5" into cents.
func ParseDollars(s string) (int64, error) {
	s = strings.TrimSpace(s)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	s = strings.TrimPrefix(s, "$")
	s = strings.ReplaceAll(s, ",", "")
	if s == "" {
		return 0, errors.New("amount is empty")
	}
	whole, frac, hasFrac := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if hasFrac && (len(frac) == 0 || len(frac) > 2) {
		return 0, fmt.Errorf("%q: use at most two decimal places", s)
	}
	for len(frac) < 2 {
		frac += "0"
	}
	w, err1 := strconv.ParseUint(whole, 10, 32)
	f, err2 := strconv.ParseUint(frac, 10, 8)
	if err1 != nil || err2 != nil {
		return 0, fmt.Errorf("%q is not a dollar amount", s)
	}
	cents := int64(w)*100 + int64(f)
	if cents > MaxCents {
		return 0, errors.New("amount is too large")
	}
	if neg {
		cents = -cents
	}
	return cents, nil
}

// Format renders cents as dollars, e.g. 123456 -> "$1,234.56".
func Format(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	whole := strconv.FormatInt(cents/100, 10)
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return fmt.Sprintf("%s$%s.%02d", sign, b.String(), cents%100)
}

// Input renders cents for an editable form field, e.g. 1250 -> "12.50".
func Input(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}
