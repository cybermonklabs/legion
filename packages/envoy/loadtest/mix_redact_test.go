package main

import (
	"strings"
	"testing"
)

// TestRedactHostHidesABracketedIPv6Address: a bracketed IPv6 Host is split on its port boundary, not
// its first colon, so no part of the address survives in the fixture. Seen failing first: the host
// was cut at its first colon, so the rest of the address, its brackets and its port stayed in the
// redacted value.
func TestRedactHostHidesABracketedIPv6Address(t *testing.T) {
	t.Parallel()
	r := newRedactor(true)
	got := r.host("[2001:db8::1]:8080")
	if strings.Contains(got, "2001") || strings.Contains(got, "db8") || strings.Contains(got, "::") {
		t.Errorf("redacted host %q still holds part of the IPv6 address", got)
	}
	if !strings.HasSuffix(got, ":8080") {
		t.Errorf("redacted host %q dropped or mangled the port", got)
	}
}
