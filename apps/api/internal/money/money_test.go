package money

import "testing"

func TestParseDollars(t *testing.T) {
	ok := map[string]int64{"12": 1200, "12.5": 1250, "12.05": 1205, "$1,200.00": 120000, "-5": -500, ".99": 99, "0": 0}
	for in, want := range ok {
		if got, err := ParseDollars(in); err != nil || got != want {
			t.Errorf("ParseDollars(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "1.234", "1.", "99999999999", "1e5", "--1"} {
		if _, err := ParseDollars(in); err == nil {
			t.Errorf("ParseDollars(%q) should fail", in)
		}
	}
}

func TestFormat(t *testing.T) {
	for cents, want := range map[int64]string{0: "$0.00", 5: "$0.05", 123456: "$1,234.56", -500: "-$5.00", 100000000: "$1,000,000.00"} {
		if got := Format(cents); got != want {
			t.Errorf("Format(%d) = %q, want %q", cents, got, want)
		}
	}
}
