package statetoken

import (
	"maps"
	"strings"
	"testing"
)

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
