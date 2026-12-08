package natsversion

import (
	"fmt"
	"strings"
	"testing"
)

// Every release whose scan of a consumer's stored messages can skip a literal filter beside a
// wildcard one is refused, naming its version and the fixed releases; every release that reads
// every filter is taken; and a version that cannot be read is refused, since a server nobody can
// place is not known to be fixed. A prerelease comes before its release: the first candidates of
// v2.11.12 (RC.1 to RC.3) and of v2.12.4 (RC.1 and RC.2) still read a block through
// gsl.IntersectStree, so every candidate of a line's first fixed release is refused, while a
// candidate of a later patch, which is after a fixed release, is taken.
func TestRefusalNamesEveryServerThatCanSkipAFilter(t *testing.T) {
	t.Parallel()
	for version, fixed := range map[string]bool{
		"2.9.25":        false,
		"2.10.0":        false,
		"2.10.22":       false,
		"2.10.29":       false,
		"v2.10.29":      false,
		"2.11.0":        false,
		"2.11.11":       false,
		"2.11.12":       true,
		"2.11.17":       true,
		"2.12.0":        false,
		"2.12.3":        false,
		"2.12.4":        true,
		"2.12.15":       true,
		"2.14.0":        true,
		"2.15.1":        true,
		"v2.15.3":       true,
		"2.11.12-RC.1":  false,
		"2.11.12-RC.3":  false,
		"2.11.12-RC.4":  false,
		"2.11.13-RC.1":  true,
		"2.12.4-RC.1":   false,
		"2.12.4-RC.2":   false,
		"2.12.5-RC.1":   true,
		"2.14.0-RC.1":   false,
		"2.14.1-RC.1":   true,
		"2.15.0-RC.1":   true,
		"2.11.12+build": true,
		"2.12.3-RC.9":   false,
		"3.0.0":         true,
		"":              false,
		"2.15":          false,
		"two.fifteen.1": false,
	} {
		err := Refusal(version)
		if fixed {
			if err != nil {
				t.Errorf("Refusal(%q) = %v, want nil", version, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("Refusal(%q) = nil, want a refusal", version)
			continue
		}
		if !strings.Contains(err.Error(), FixedReleases) || !strings.Contains(err.Error(), version) {
			t.Errorf("Refusal(%q) = %q, want it to name the version and %q", version, err, FixedReleases)
		}
	}
}

// Parse reads a version only when the whole of it is one: an optional single leading v; three
// components, each of ASCII digits with no sign and no leading zero but a lone 0; then an optional
// prerelease, `-` and dot-separated identifiers of [0-9A-Za-z-], none empty; then an optional build
// part, `+` and such identifiers; and nothing else. prerelease is true exactly when the prerelease
// part is there. Any other text is no version, however much of a release it starts with, so Parse
// does not read it.
func TestParseReadsCompleteServerVersions(t *testing.T) {
	t.Parallel()
	type reading struct {
		major, minor, patch int
		prerelease          bool
	}
	for _, row := range []struct {
		name    string
		version string
		read    *reading // nil for a version Parse must not read
	}{
		{name: "reads 2.15.3", version: "2.15.3", read: &reading{2, 15, 3, false}},
		{name: "reads v2.15.3", version: "v2.15.3", read: &reading{2, 15, 3, false}},
		{name: "reads 2.15.3+build.1", version: "2.15.3+build.1", read: &reading{2, 15, 3, false}},
		{name: "reads 2.15.4-RC.1", version: "2.15.4-RC.1", read: &reading{2, 15, 4, true}},
		{name: "reads 2.16.0-preview.1", version: "2.16.0-preview.1", read: &reading{2, 16, 0, true}},
		{name: "reads 2.10.0-binary", version: "2.10.0-binary", read: &reading{2, 10, 0, true}},
		{name: "reads 0.0.0", version: "0.0.0", read: &reading{0, 0, 0, false}},
		{name: "does not read 2.15.3garbage", version: "2.15.3garbage"},
		{name: "does not read 2.15.3!", version: "2.15.3!"},
		{name: "does not read 2.15.3+", version: "2.15.3+"},
		{name: "does not read 2.15.3-", version: "2.15.3-"},
		{name: "does not read 2.15.3.4", version: "2.15.3.4"},
		{name: "does not read +2.15.3", version: "+2.15.3"},
		{name: "does not read 2.+15.3", version: "2.+15.3"},
		{name: "does not read 02.15.3", version: "02.15.3"},
		{name: "does not read 2.015.3", version: "2.015.3"},
		{name: "does not read 2.15", version: "2.15"},
		{name: "does not read v", version: "v"},
		{name: "does not read vv2.15.3", version: "vv2.15.3"},
		{name: "does not read 2.15.3 with a leading space", version: " 2.15.3"},
		{name: "does not read 2.15.-3", version: "2.15.-3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			major, minor, patch, prerelease, ok := Parse(row.version)
			if row.read == nil {
				if ok {
					t.Fatalf("Parse(%q) = %d, %d, %d, %t, true; want ok false, a version it cannot read", row.version, major, minor, patch, prerelease)
				}
				return
			}
			want := *row.read
			if got := (reading{major, minor, patch, prerelease}); !ok || got != want {
				t.Fatalf("Parse(%q) = %d, %d, %d, %t, %t; want %d, %d, %d, %t, true", row.version, major, minor, patch, prerelease, ok, want.major, want.minor, want.patch, want.prerelease)
			}
		})
	}
}

// A version Parse cannot read is refused as one that cannot be read, naming the version as the
// server reported it and the fixed releases, even when it starts with a fixed release: text after
// the patch, a sign and a leading zero make a version no release has.
func TestRefusalRejectsMalformedServerVersions(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"2.15.3garbage", "+2.15.3", "02.15.3"} {
		t.Run(version, func(t *testing.T) {
			err := Refusal(version)
			if err == nil {
				t.Fatalf("Refusal(%q) = nil, want it refused as a version that cannot be read", version)
			}
			unreadable := fmt.Sprintf("version %q, which cannot be read", version)
			if !strings.Contains(err.Error(), unreadable) || !strings.Contains(err.Error(), FixedReleases) {
				t.Fatalf("Refusal(%q) = %q, want it to say %q and name %q", version, err, unreadable, FixedReleases)
			}
		})
	}
}
