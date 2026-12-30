#!/usr/bin/env bash
# people-domains.sh red | tests | probe: the rules for a person's address and a domain's spelling
set -uo pipefail
export GOMAXPROCS=8
quiet() { grep -vE ' INFO | WARN |"level":"(INFO|WARN)"|^=== |^\s*--- (SKIP|PASS)|_test.go:[0-9]+: > ' | cut -c1-600; }
case $1 in
red)
  old=$(mktemp); cat >"$old" <<'OLD'
diff --git a/packages/envoy/internal/cipher/config/edge.go b/packages/envoy/internal/cipher/config/edge.go
index 5545dc02d7..8ff40399b5 100644
--- a/packages/envoy/internal/cipher/config/edge.go
+++ b/packages/envoy/internal/cipher/config/edge.go
@@ -7,8 +7,6 @@ import (
 	"strconv"
 	"strings"
 
-	"golang.org/x/net/idna"
-
 	"github.com/sjawhar/envoy/internal/cipher/record"
 	"github.com/sjawhar/envoy/internal/oidc"
 	"github.com/sjawhar/envoy/internal/redact"
@@ -107,9 +105,9 @@ func (c *Config) WorkspaceDomains() []string {
 	if c.SignIn.Domain == "" {
 		return nil
 	}
-	domain := strings.ToLower(c.SignIn.Domain)
-	if ascii, err := idna.Lookup.ToASCII(domain); err == nil {
-		domain = ascii
+	domain, ok := oidc.DomainALabels(c.SignIn.Domain)
+	if !ok {
+		domain = c.SignIn.Domain
 	}
 	return append([]string{domain}, c.SignInWorkspaceDomains...)
 }
diff --git a/packages/envoy/internal/cipher/projectaccess/member.go b/packages/envoy/internal/cipher/projectaccess/member.go
index 32cd8046a7..fd1b554010 100644
--- a/packages/envoy/internal/cipher/projectaccess/member.go
+++ b/packages/envoy/internal/cipher/projectaccess/member.go
@@ -5,8 +5,7 @@ import (
 	"slices"
 	"strings"
 	"unicode"
-
-	"golang.org/x/net/idna"
+	"unicode/utf8"
 
 	"github.com/sjawhar/envoy/internal/login/people/rights"
 	"github.com/sjawhar/envoy/internal/oidc"
@@ -15,7 +14,8 @@ import (
 // ClassifyMember is a person's kind by Dispatch's answer for their address (Client.MemberKind), or by
 // the kept one that stands for it at the hub's sign-in (Client.MemberKindOrKept). Dispatch
 // answers MemberNone for everybody it has no row for, so then only an address on one of the configured
-// Workspace domains is a colleague's.
+// Workspace domains is a colleague's. A malformed address is nobody's: before the @ it holds a dot-atom of
+// RFC 5322, with the characters outside ASCII that RFC 6532 adds as far as one can see them.
 func ClassifyMember(kind, address string, workspace []string) (rights.Member, error) {
 	switch kind {
 	case MemberFull:
@@ -35,12 +35,26 @@ func ClassifyMember(kind, address string, workspace []string) (rights.Member, er
 }
 
 func onWorkspace(address string, workspace []string) bool {
-	local, domain, found := strings.Cut(address, "@")
-	if !found || local == "" || strings.ContainsAny(local, "<>(),;:\\\"[]") ||
-		strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") ||
-		strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
+	local, domain, _ := strings.Cut(address, "@")
+	if !utf8.ValidString(address) || !isDotAtom(local) {
 		return false
 	}
-	ascii, err := idna.Lookup.ToASCII(domain)
-	return err == nil && oidc.IsDomainName(ascii) && slices.Contains(workspace, ascii)
+	ascii, valid := oidc.DomainALabels(domain)
+	return valid && slices.Contains(workspace, ascii)
+}
+
+func isDotAtom(local string) bool {
+	for atom := range strings.SplitSeq(local, ".") {
+		if atom == "" || strings.ContainsFunc(atom, func(r rune) bool { return !inAtom(r) }) {
+			return false
+		}
+	}
+	return true
+}
+
+func inAtom(r rune) bool {
+	if r < utf8.RuneSelf {
+		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", r)
+	}
+	return unicode.IsPrint(r) && !unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
 }
OLD
  patch -R -p1 -s --batch <"$old" || exit 9
  go -C packages/envoy test -tags testhooks -count=1 -run 'TestMemberClassification|TestTheOperatorsDomain' ./internal/cipher/projectaccess/ ./internal/cipher/config/ 2>&1 | quiet; printf 'DOMAINS_OLD_CODE_EXIT %d, want 1\n' "${PIPESTATUS[0]}"
  patch -p1 -s --batch <"$old"; rm "$old"
  ;;
tests)
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ./internal/oidc/... ./internal/cipher/config/ ./internal/cipher/projectaccess/... ./internal/cipher/api/ 2>&1 | quiet; printf 'DOMAINS_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run "$2" ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)' | cut -c1-200; printf 'DOMAINS_CIPHERD_EXIT %d\n' "${PIPESTATUS[0]}"
  ;;
probe)
  f=packages/envoy/internal/cipher/projectaccess/zz_probe_test.go
  cat >"$f" <<'GO'
package projectaccess_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"

	"golang.org/x/net/idna"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/oidc"
)

func oldSetting(domain string) string {
	domain = strings.ToLower(domain)
	if ascii, err := idna.Lookup.ToASCII(domain); err == nil {
		return ascii
	}
	return domain
}

func newSetting(domain string) string {
	cfg := &config.Config{}
	cfg.SignIn.Domain = domain
	return cfg.WorkspaceDomains()[0]
}

func oldFull(address string, workspace []string) bool {
	local, domain, found := strings.Cut(address, "@")
	if !found || local == "" || strings.ContainsAny(local, "<>(),;:\\\"[]") ||
		strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") ||
		strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	ascii, err := idna.Lookup.ToASCII(domain)
	return err == nil && oidc.IsDomainName(ascii) && slices.Contains(workspace, ascii)
}

func newFull(address string, workspace []string) bool {
	kind, err := projectaccess.ClassifyMember(projectaccess.MemberNone, address, workspace)
	return err == nil && kind == rights.MemberFull
}

type tally struct {
	mu    sync.Mutex
	seen  int
	count map[string]int
	first map[string][]string
}

func (c *tally) add(kind, spelled string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count[kind]++
	if len(c.first[kind]) < 6 {
		c.first[kind] = append(c.first[kind], fmt.Sprintf("%+q", spelled))
	}
}

func sweep(base string, judge func(c *tally, r rune, spelled string)) *tally {
	c := &tally{count: map[string]int{}, first: map[string][]string{}}
	runes, places := []rune(base), []func([]rune, rune) string{}
	for i := range runes {
		places = append(places, func(b []rune, r rune) string { return string(b[:i]) + string(r) + string(b[i+1:]) })
	}
	for i := range len(runes) + 1 {
		places = append(places, func(b []rune, r rune) string { return string(b[:i]) + string(r) + string(b[i:]) })
	}
	var all sync.WaitGroup
	const parts = 64
	for part := range rune(parts) {
		all.Go(func() {
			seen := 0
			for r := part; r <= unicode.MaxRune; r += parts {
				if 0xD800 <= r && r <= 0xDFFF {
					continue
				}
				for _, place := range places {
					judge(c, r, place(runes, r))
					seen++
				}
			}
			c.mu.Lock()
			c.seen += seen
			c.mu.Unlock()
		})
	}
	all.Wait()
	return c
}

func class(r rune) string {
	for name, table := range map[string]*unicode.RangeTable{"L": unicode.L, "M": unicode.M, "N": unicode.N, "P": unicode.P, "S": unicode.S, "Z": unicode.Z, "Cc": unicode.Cc, "Cf": unicode.Cf, "Co": unicode.Co} {
		if unicode.Is(table, r) {
			return name
		}
	}
	return "unassigned"
}

func (c *tally) report(t *testing.T, name string) {
	t.Logf("PROBE %s: %d spellings", name, c.seen)
	for kind, n := range c.count {
		t.Logf("PROBE   %s: %d, such as %s", kind, n, strings.Join(c.first[kind], " "))
	}
}

func TestProbeSettings(t *testing.T) {
	for _, base := range []string{"exit.example", "b\u00fccher.example", "INTRANET", "xn--bcher-kva.example"} {
		sweep(base, func(c *tally, r rune, spelled string) {
			before, after := oldSetting(spelled), newSetting(spelled)
			_, valid := oidc.DomainALabels(spelled)
			if before != after {
				kind := "malformed setting, given another way"
				if valid {
					kind = "WELL FORMED setting, given another way"
				} else if strings.EqualFold(before, after) {
					kind = "malformed setting, another case alone"
				}
				c.add(kind, spelled)
				for _, at := range []string{before, after, spelled, "eu." + before} {
					place := "outside ASCII"
					if strings.IndexFunc(spelled, func(r rune) bool { return r >= 0x80 }) < 0 {
						place = "OF ASCII ALONE"
					}
					was, is := oidc.OnWorkspaceDomain(at, []string{before}), oidc.OnWorkspaceDomain(at, []string{after})
					if was != is {
						c.add(fmt.Sprintf("setting %s, the edge's refusal goes from %t to %t", place, was, is), spelled)
					}
					if full := newFull("ana@"+at, []string{before}); full != newFull("ana@"+at, []string{after}) {
						c.add(fmt.Sprintf("setting %s, the sign-in's full goes from %t to %t", place, full, !full), spelled)
					}
				}
			}
			if _, took := idnaTook(spelled); took != valid && spelled == strings.ToLower(spelled) {
				c.add("entry of the other setting, judged another way at the start", spelled)
			}
		}).report(t, "setting "+fmt.Sprintf("%+q", base))
	}
}

func idnaTook(entry string) (string, bool) {
	ascii, err := idna.Lookup.ToASCII(entry)
	return ascii, err == nil && oidc.IsDomainName(ascii)
}

func TestProbeAddresses(t *testing.T) {
	for _, row := range []struct{ local, domain, workspace string }{
		{"", "exit.example", "exit.example"}, {"", "b\u00fccher.example", "xn--bcher-kva.example"}, {"", "xn--b\u00fccher-.example", "xn--bcher-kva.example"}, {"", "xn--bcher-kva.example", "xn--bcher-kva.example"},
	} {
		workspace := []string{row.workspace}
		sweep(row.domain, func(c *tally, r rune, spelled string) {
			before, after := oldFull("ana@"+spelled, workspace), newFull("ana@"+spelled, workspace)
			switch {
			case before && !after:
				c.add("full before, limited now, by a character of class "+class(r), spelled)
			case !before && after:
				c.add("LIMITED BEFORE, FULL NOW", spelled)
			case after:
				c.add("full before and now", spelled)
			}
			if after && !oidc.OnWorkspaceDomain(spelled, workspace) {
				c.add("FULL WHERE THE EDGE CALLS THEM OUTSIDE", spelled)
			}
		}).report(t, "domain "+fmt.Sprintf("%+q", row.domain))
	}
	sweep("ab", func(c *tally, r rune, spelled string) {
		before, after := oldFull(spelled+"@example.com", []string{"example.com"}), newFull(spelled+"@example.com", []string{"example.com"})
		switch {
		case before && !after:
			c.add("full before, limited now, by a character of class "+class(r), spelled)
		case !before && after:
			c.add("LIMITED BEFORE, FULL NOW", spelled)
		case after && r >= 0x80:
			c.add("full before and now, outside ASCII, of class "+class(r), spelled)
		}
	}).report(t, "part before the @")
}
GO
  go -C packages/envoy test -tags testhooks -count=1 -timeout 30m -v -run 'TestProbe' ./internal/cipher/projectaccess/ 2>&1 | grep -E 'PROBE|^(---|ok|FAIL|panic)|zz_probe' | cut -c1-500; printf 'DOMAINS_PROBE_EXIT %d\n' "${PIPESTATUS[0]}"
  rm "$f"
  ;;
esac
