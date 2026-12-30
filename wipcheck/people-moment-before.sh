#!/usr/bin/env bash
# people-moment-before.sh: how the reader of main at dde5e019093 (natslevel.ParseOffer, the only one that parses the name) reads the name of a copy of this change
d=$(mktemp -d) && mkdir "$d/natslevel" && cp wipcheck/level-main.go.txt "$d/natslevel/level.go" && cd "$d" || exit 1
cat > go.mod <<'M'
module before
go 1.24
M
cat > main_test.go <<'G'
package before
import ("testing"; "before/natslevel")
func TestAReleaseBeforeReadsTheNameAsOneWithoutTheWords(t *testing.T) {
	const words, build = " kinds=dispatch@2027-01-20T12:00:00Z,listener@until:2027-01-20T12:00:00Z,session native=no", " legion@0123456789abcdef0123456789abcdef01234567"
	for _, name := range []string{"envoy-broker-callout", natslevel.OfferName("envoy-broker-callout", 0, 1), natslevel.OfferName("envoy-broker-callout", 2, 2)} {
		for _, after := range []string{"", build} {
			for _, with := range []string{words, " kinds=none native=yes"} {
				a, b, c := natslevel.ParseOffer(name + after)
				d, e, f := natslevel.ParseOffer(name + with + after)
				t.Logf("%q: %d-%d %v", name+with+after, d, e, f)
				if a != d || b != e || c != f { t.Errorf("without the words it reads %d-%d %v", a, b, c) }
			}
		}
	}
}
G
GOWORK=off GOFLAGS=-mod=mod go test -count=1 -v . | cut -c1-300; exit "${PIPESTATUS[0]}"
