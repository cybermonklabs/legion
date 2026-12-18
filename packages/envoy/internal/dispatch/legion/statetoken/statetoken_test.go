package statetoken

import (
	"maps"
	"strings"
	"testing"
)

// DISPATCH_LEGION_STATE_TOKEN_URLS binds project keys to daemon URLs written as a Legion setting's
// state_url is stored, so a read compares them as they are; anything else refuses the start,
// naming the entry, and never prints a URL that carries a credential.
func TestParseTakesOnlyProjectKeysAndStateURLs(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]map[string]string{
		"":                                       nil,
		"  ":                                     nil,
		"LEGION=http://legion.legion.svc:13370/": {"LEGION": "http://legion.legion.svc:13370"},
		" LEGION=https://legion.example , ACME2=http://10.0.0.7:13370 ": {"LEGION": "https://legion.example", "ACME2": "http://10.0.0.7:13370"},
	} {
		got, err := Parse(value)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("Parse(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
	for value, naming := range map[string]string{
		"LEGION":                             "entry 1 of 1 is not KEY=URL",
		"legion=http://h":                    `names "legion"`,
		"../LEGION=http://h":                 `names "../LEGION"`,
		"LEGIONLEGION=http://h":              `names "LEGIONLEGION"`,
		"LEGION=http://h,LEGION=http://g":    "names LEGION twice",
		"LEGION=":                            "entry 1 of 1 binds LEGION",
		"LEGION=http://h/legion":             "entry 1 of 1 binds LEGION",
		"LEGION=ftp://h":                     "entry 1 of 1 binds LEGION",
		"LEGION=http://h?q=1":                "entry 1 of 1 binds LEGION",
		"LEGION=http://a=b":                  "entry 1 of 1 binds LEGION",
		"ACME=http://h,LEGION=http://u:pw@h": "entry 2 of 2 binds LEGION",
	} {
		got, err := Parse(value)
		if err == nil || !strings.Contains(err.Error(), URLsVariable) || !strings.Contains(err.Error(), naming) {
			t.Errorf("Parse(%q) = %v, %v; want a refusal naming %s and %q", value, got, err, URLsVariable, naming)
			continue
		}
		if strings.Contains(err.Error(), "pw") {
			t.Errorf("Parse(%q): the refusal %q prints the URL's password", value, err)
		}
	}
}

// A daemon URL's host holds neither of DISPATCH_LEGION_STATE_TOKEN_URLS's separators, so a URL
// StateURL takes is always one entry there: a host with ',' or '=' is refused, and a plain host
// with a port is the control.
func TestStateURLRefusesAHostHoldingTheBindingsSeparators(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://a,BB=x", "http://legion,acme.example", "http://legion=acme.example:13370"} {
		if stateURL, refusal := StateURL(raw); refusal == "" {
			t.Errorf("StateURL(%q) = %q, want a refusal: Format would write it as more than one entry", raw, stateURL)
		}
	}
	if stateURL, refusal := StateURL("http://legion-legion.legion.svc:13370/"); refusal != "" || stateURL != "http://legion-legion.legion.svc:13370" {
		t.Errorf("StateURL of a plain host = %q, %q; want it taken without its trailing slash", stateURL, refusal)
	}
}

// Format writes bindings in their order, and Parse reads its value back as the same bindings.
func TestFormatRoundTripsThroughParse(t *testing.T) {
	t.Parallel()
	bindings := []Binding{{"LEGION", "http://legion-legion.legion.svc:13370"}, {"ACME", "https://acme-legion.example"}}
	value := Format(bindings)
	if want := "LEGION=http://legion-legion.legion.svc:13370,ACME=https://acme-legion.example"; value != want {
		t.Fatalf("Format = %q, want %q", value, want)
	}
	got, err := Parse(value)
	if err != nil || !maps.Equal(got, map[string]string{"LEGION": bindings[0].URL, "ACME": bindings[1].URL}) {
		t.Errorf("Parse(Format(%v)) = %v, %v; want the same bindings", bindings, got, err)
	}
	if value := Format(nil); value != "" {
		t.Errorf("Format(nil) = %q, want the unset value", value)
	}
}
