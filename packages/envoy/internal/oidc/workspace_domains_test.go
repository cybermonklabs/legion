package oidc

import (
	"strings"
	"testing"
)

func TestOnWorkspaceDomainHoldsBothCallersCases(t *testing.T) {
	workspace := []string{"example.com", "xn--bcher-kva.example", "second.example"}
	for _, at := range []string{
		"example.com",
		"eng.example.com",
		"EXAMPLE.com",
		"second.example",
		"xn--bcher-kva.example",
		"bücher.example",
		"eu.bücher.example",
		"EU.bücher.example",
		"b\u00dccher.example",
		"eu\u3002bücher.example",
		"ab--cd.bücher.example",
		"\uff45\uff58\uff41\uff4d\uff50\uff4c\uff45.com",
		"example.com.",
		"bücher.example.",
		"example.com\u3002",
		"example.com\uff0e",
		"example.com\uff61",
		"bücher.example\u3002",
		"example.com.\u3002",
		"example.com\u3002\u3002",
		"example.com..",
		".example.com",
		"bücher.example\u3002\u3002",
		"",
	} {
		if !OnWorkspaceDomain(at, workspace) {
			t.Errorf("OnWorkspaceDomain(%q) = false, want true", at)
		}
	}
	for _, at := range []string{
		"outside.example",
		"bücherei.example",
		"xn--bcherei-zxa.example",
		"notbücher.example",
		"notexample.com",
		"example.com.evil.example",
		"example.co",
		"second.example.org",
	} {
		if OnWorkspaceDomain(at, workspace) {
			t.Errorf("OnWorkspaceDomain(%q) = true, want false", at)
		}
	}
	if !OnWorkspaceDomain("intranet", []string{"INTRANET"}) {
		t.Error(`OnWorkspaceDomain("intranet", ["INTRANET"]) = false: the case of a configured domain decides nothing`)
	}
	if OnWorkspaceDomain("example.com", []string{""}) {
		t.Error(`OnWorkspaceDomain("example.com", [""]) = true: an empty entry is no domain`)
	}
}

// If this test fails because it is brittle, delete it.
func TestIsDomainNameTakesALowercaseDNSNameOfAtMost253Characters(t *testing.T) {
	longest := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("a", 61)
	for _, name := range []string{"example.com", "d.example", "eng.example.co.uk", "x-1.example", "xn--bcher-kva.example", strings.Repeat("a", 63) + ".com", longest} {
		if !IsDomainName(name) {
			t.Errorf("IsDomainName(%q) = false, want true", name)
		}
	}
	if len(longest) != maxDomainLength {
		t.Fatalf("the longest row is %d characters, want %d", len(longest), maxDomainLength)
	}
	for _, name := range []string{"", "Example.com", "example", "exa_mple.com", "https://example.com", "alice@example.com", "-example.com", "example-.com", "example..com", ".example.com", "example.com.", "ex ample.com", "bücher.example",
		strings.Repeat("a", 64) + ".com", strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com", longest + "a"} {
		if IsDomainName(name) {
			t.Errorf("IsDomainName(%q) = true, want false", name)
		}
	}
}

func TestWorkspaceDomainALabelWritesAnEntryAsItsALabels(t *testing.T) {
	for entry, want := range map[string]string{
		"second.example":        "second.example",
		"bücher.example":        "xn--bcher-kva.example",
		"xn--bcher-kva.example": "xn--bcher-kva.example",
	} {
		if got, ok := WorkspaceDomainALabel(entry); !ok || got != want {
			t.Errorf("WorkspaceDomainALabel(%q) = %q, %v; want %q, true", entry, got, ok, want)
		}
	}
	for _, entry := range []string{"Second.example", "Bücher.example", "xn--a.example", "xn--bücher-.example", "second..example", "third", strings.Repeat("a", 64) + ".com"} {
		if _, ok := WorkspaceDomainALabel(entry); ok {
			t.Errorf("WorkspaceDomainALabel(%q) took it, want it refused", entry)
		}
	}
}

func TestADomainInItsOwnLettersIsItsALabelsDecoded(t *testing.T) {
	for ascii, want := range map[string]string{
		"example.com":                         "example.com",
		"xn--bcher-kva.example":               "b\u00fccher.example",
		"xn--bcher-kva.xn--bcher-kva.example": "b\u00fccher.b\u00fccher.example",
	} {
		if got := DomainInLetters(ascii); got != want {
			t.Errorf("DomainInLetters(%q) = %+q, want %+q", ascii, got, want)
		}
	}
}

func TestADomainIsConvertedAsItWasGivenAndItsALabelsHoldASCIIAlone(t *testing.T) {
	for domain, want := range map[string]string{
		"EXAMPLE.com":                                        "example.com",
		"B\u00dcCHER.example":                                "xn--bcher-kva.example",
		"bu\u0308cher\u3002example":                          "xn--bcher-kva.example",
		"ex\u0130t.example":                                  "xn--exit-swc.example",
		"XN--BCHER-KVA.example":                              "xn--bcher-kva.example",
		"\uff58n--bcher-kva.example":                         "xn--bcher-kva.example",
		"xn--bcher-kva.b\u00fccher.example":                  "xn--bcher-kva.xn--bcher-kva.example",
		"\u05d0\u05d1.example":                               "xn--4dbc.example",
		"\u0646\u0627\u0645\u0647\u200c\u0627\u06cc.example": "xn--mgba3gch31f060k.example",
	} {
		if got, ok := DomainALabels(domain); !ok || got != want {
			t.Errorf("DomainALabels(%+q) = %q, %t; want %q, true", domain, got, ok, want)
		}
	}
	for _, domain := range []string{
		"", "example", "example..com", "example.com.", "exa_mple.com", "exam ple.com", "example.\xff", "xn--example-.com",
		"xn--b\u00fccher-.example", "XN--B\u00dcCHER-.example", "\uff58n--b\u00fccher-.example", "x\u00adn--b\u00fccher-.example", "eu\u3002xn--b\u00fccher-.example",
	} {
		if got, ok := DomainALabels(domain); ok {
			t.Errorf("DomainALabels(%+q) = %q, true; want it refused", domain, got)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestDomainNameRefusalNamesTheSettingAndTheValuesLengthAndNeverTheValue(t *testing.T) {
	err := DomainNameRefusal("BROKER_SIGNIN_WORKSPACE_DOMAINS entry 2 of 3", "Bücher.example")
	if want := "BROKER_SIGNIN_WORKSPACE_DOMAINS entry 2 of 3 must be a lowercase domain name such as example.com; got a value of 14 characters"; err == nil || err.Error() != want {
		t.Fatalf("DomainNameRefusal = %v, want %q", err, want)
	}
}
