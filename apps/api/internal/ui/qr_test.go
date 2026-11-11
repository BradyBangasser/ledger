package ui

import (
	"strings"
	"testing"
)

func TestQR(t *testing.T) {
	svg := string(QR("https://invoices.bangasser.dev/pay/abc123"))
	if !strings.HasPrefix(svg, `<svg class="qr" viewBox="0 0 `) || !strings.Contains(svg, `<path d="M`) {
		t.Fatalf("unexpected svg: %.120s", svg)
	}
	if QR(strings.Repeat("x", 5000)) != "" {
		t.Fatal("oversized input should return empty")
	}
}
