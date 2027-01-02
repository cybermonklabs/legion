package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestMixRedactHidesTheCallerOfAJSONLine: an entry whose line production wrote as JSON is redacted
// as one written as text is, and its numbers stay numbers, so the fixture reads as the line did.
func TestMixRedactHidesTheCallerOfAJSONLine(t *testing.T) {
	t.Parallel()
	entry := loggingEntry{Timestamp: time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC), JSONPayload: json.RawMessage(`{"message":"dispatch: request","method":"GET","route":"/api/v1/issues/{key}","path":"/api/v1/issues/REAL-7","caller_kind":"user","caller":"someone@example.org","host":"real-host.example.org:8766","address":"198.51.100.7","peer":"198.51.100.8","user_agent":"dispatch/21.41.1 (@sjawhar/pi-envoy)","status":200,"elapsed_ms":22,"bytes":10954,"db_ms":21}`)}
	raw, err := json.Marshal([]loggingEntry{entry})
	if err != nil {
		t.Fatal(err)
	}
	b, err := mixRedact(raw, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"REAL-7", "someone", "real-host", "198.51.100"} {
		if strings.Contains(string(b), private) {
			t.Errorf("the redacted fixture still holds %q:\n%s", private, b)
		}
	}
	var page []loggingEntry
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	line, ok := parseRequestLine(page[0].Timestamp, page[0].line())
	if !ok || line.Status != 200 || line.Bytes != 10954 || line.DBMs != 21 || line.Route != "/api/v1/issues/{key}" || !strings.Contains(string(page[0].JSONPayload), `"status": 200`) {
		t.Errorf("the redacted line reads as %+v (%t):\n%s", line, ok, page[0].JSONPayload)
	}
}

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
