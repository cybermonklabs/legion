package natsversion

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestEachProgramRefusesTheServersItsConsumersCannotRunOn holds both floors over one table: the
// daemon's, a server whose scan can skip a filter, and the listener's, which also leaves out a
// server that refuses filters overlapping in part.
func TestEachProgramRefusesTheServersItsConsumersCannotRunOn(t *testing.T) {
	t.Parallel()
	for version, taken := range map[string]struct{ daemon, listener bool }{
		"2.9.25":        {false, false},
		"2.10.0":        {false, false},
		"2.10.22":       {false, false},
		"2.10.29":       {false, false},
		"v2.10.29":      {false, false},
		"2.11.0":        {false, false},
		"2.11.11":       {false, false},
		"2.11.12":       {true, false},
		"2.11.17":       {true, false},
		"2.12.0":        {false, false},
		"2.12.3":        {false, false},
		"2.12.4":        {true, false},
		"2.12.5":        {true, true},
		"2.12.15":       {true, true},
		"2.13.0":        {true, false},
		"2.13.0-RC.1":   {true, false},
		"2.14.0":        {true, true},
		"2.15.1":        {true, true},
		"v2.15.3":       {true, true},
		"2.11.12-RC.1":  {false, false},
		"2.11.12-RC.3":  {false, false},
		"2.11.12-RC.4":  {false, false},
		"2.11.13-RC.1":  {true, false},
		"2.12.4-RC.1":   {false, false},
		"2.12.4-RC.2":   {false, false},
		"2.12.5-RC.1":   {true, false},
		"2.14.0-RC.1":   {false, false},
		"2.14.1-RC.1":   {true, true},
		"2.15.0-RC.1":   {true, true},
		"2.11.12+build": {true, false},
		"2.12.3-RC.9":   {false, false},
		"3.0.0":         {true, true},
		"":              {false, false},
		"2.15":          {false, false},
		"two.fifteen.1": {false, false},
	} {
		for _, floor := range []struct {
			name, releases string
			taken          bool
			refusal        func(string) error
		}{
			{"Refusal", FixedReleases, taken.daemon, Refusal},
			{"ListenerRefusal", ListenerReleases, taken.listener, ListenerRefusal},
		} {
			err := floor.refusal(version)
			switch {
			case floor.taken && err != nil:
				t.Errorf("%s(%q) = %v, want nil", floor.name, version, err)
			case !floor.taken && err == nil:
				t.Errorf("%s(%q) = nil, want a refusal", floor.name, version)
			case !floor.taken && (!strings.Contains(err.Error(), floor.releases) || !strings.Contains(err.Error(), version)):
				t.Errorf("%s(%q) = %q, want it to name the version and %q", floor.name, version, err, floor.releases)
			}
			var refused *RefusedRelease
			if !floor.taken && (!errors.As(err, &refused) || refused.Release != version || refused.Floor != floor.releases) {
				t.Errorf("%s(%q) = %#v, want a *RefusedRelease of that release and the floor %q", floor.name, version, err, floor.releases)
			}
		}
	}
}

func TestParseReadsCompleteServerVersions(t *testing.T) {
	t.Parallel()
	type reading struct {
		major, minor, patch int
		prerelease          bool
	}
	for _, row := range []struct {
		name    string
		version string
		read    *reading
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

// If this test fails because it is brittle, delete it.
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
