package oidc

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

var domainShape = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

const maxDomainLength = 253

func IsDomainName(name string) bool {
	return len(name) <= maxDomainLength && domainShape.MatchString(name)
}

// DomainALabels is domain as its A-labels, and whether it is a domain name. It converts domain as it was
// given, since Go's lower case makes a plain i of U+0130 and so names another domain. A label that begins
// with xn-- holds ASCII alone (UTS #46, processing step 4). idna decodes one with other letters without an
// error, so each label is also mapped behind an a, where idna decodes none.
func DomainALabels(domain string) (string, bool) {
	ascii, err := idna.Lookup.ToASCII(domain)
	return ascii, err == nil && IsDomainName(ascii) && !hasBrokenALabel(domain)
}

func hasBrokenALabel(domain string) bool {
	for label := range strings.FieldsFuncSeq(domain, func(r rune) bool { return strings.ContainsRune(".\u3002\uff0e\uff61", r) }) {
		mapped, _ := idna.Lookup.ToUnicode("a" + label)
		if strings.HasPrefix(mapped, "axn--") && !isASCII(mapped) {
			return true
		}
	}
	return false
}

// DomainInLetters is ascii, a domain name as its A-labels, in its own letters, or as it stands where an A-label
// has none.
func DomainInLetters(ascii string) string {
	letters, err := idna.Lookup.ToUnicode(ascii)
	if err != nil {
		return ascii
	}
	return letters
}

func WorkspaceDomainALabel(entry string) (string, bool) {
	ascii, ok := DomainALabels(entry)
	return ascii, ok && entry == strings.ToLower(entry)
}

func DomainNameRefusal(setting, value string) error {
	return fmt.Errorf("%s must be a lowercase domain name such as example.com; got a value of %d characters", setting, utf8.RuneCountInString(value))
}

func OnWorkspaceDomain(at string, workspace []string) bool {
	at = strings.TrimSuffix(at, ".")
	if onAnyDomain(at, workspace) || hasEmptyLabel(at) {
		return true
	}
	if isASCII(at) {
		return false
	}
	ascii, _ := idna.Lookup.ToASCII(at)
	ascii = strings.TrimSuffix(ascii, ".")
	return onAnyDomain(ascii, workspace) || hasEmptyLabel(ascii)
}

func onAnyDomain(at string, domains []string) bool {
	for _, domain := range domains {
		tail := len(at) - len(domain)
		switch {
		case domain == "" || tail < 0:
		case tail == 0 && strings.EqualFold(at, domain):
			return true
		case tail > 0 && at[tail-1] == '.' && strings.EqualFold(at[tail:], domain):
			return true
		}
	}
	return false
}

func hasEmptyLabel(at string) bool {
	return at == "" || strings.HasPrefix(at, ".") || strings.HasSuffix(at, ".") || strings.Contains(at, "..")
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
