package natsversion

import (
	"context"
	"errors"
	"testing"
)

// The edges of a rule's semver order and its patched builds, beside the rows that
// internal/bus's TestAGateServesOnlyTheBuildsTheRulePasses runs on fixture servers: a later line
// passes, a prerelease of the minimum and a version that cannot be read do not, and neither does a
// build whose INFO names no commit, even against a patched entry that names none either.
func TestAHubRuleOrdersVersionsBySemver(t *testing.T) {
	rule := HubRule{Minimum: "2.15.5", Patched: []HubBuild{{Version: "2.15.4-envoy.1"}}}
	for _, row := range []struct {
		name   string
		build  HubBuild
		passes bool
	}{
		{"a later line", HubBuild{Version: "2.16.0", GitCommit: "ddd4444"}, true},
		{"a prerelease of the minimum", HubBuild{Version: "2.15.5-RC.1", GitCommit: "eee5555"}, false},
		{"a version that cannot be read", HubBuild{Version: "2.15.x", GitCommit: "fff6666"}, false},
		{"a patched build with no commit", HubBuild{Version: "2.15.4-envoy.1"}, false},
	} {
		if got := rule.Passes(row.build); got != row.passes {
			t.Errorf("%s: Passes(%+v) = %v, want %v", row.name, row.build, got, row.passes)
		}
	}
}

// An unset rule refuses nothing and reads nothing. A set one passes what it passes, and refuses the
// rest with ErrHubNotFixed, and a build it cannot read with ErrHubUnread, wrapping the read's error.
func TestAHubRuleRefusesWithErrHubNotFixedOrErrHubUnread(t *testing.T) {
	rule := HubRule{Minimum: "2.15.5", Refused: []string{"2.15.7"}}
	readAs := func(build HubBuild, err error) func(context.Context) (HubBuild, error) {
		return func(context.Context) (HubBuild, error) { return build, err }
	}

	if err := (HubRule{}).Refusal(t.Context(), func(context.Context) (HubBuild, error) {
		t.Error("an unset rule read the hub's build")
		return HubBuild{}, nil
	}); err != nil {
		t.Errorf("an unset rule refused: %v", err)
	}
	if err := rule.Refusal(t.Context(), readAs(HubBuild{Version: "2.15.5", GitCommit: "bbb2222"}, nil)); err != nil {
		t.Errorf("the rule refused the minimum: %v", err)
	}
	if err := rule.Refusal(t.Context(), readAs(HubBuild{Version: "2.15.4", GitCommit: "aaa1111"}, nil)); !errors.Is(err, ErrHubNotFixed) || errors.Is(err, ErrHubUnread) {
		t.Errorf("the rule answered %v for a release below its minimum, want ErrHubNotFixed alone", err)
	}
	if err := rule.Refusal(t.Context(), readAs(HubBuild{Version: "2.15.7", GitCommit: "ggg7777"}, nil)); !errors.Is(err, ErrHubNotFixed) {
		t.Errorf("the rule answered %v for a refused release above its minimum, want ErrHubNotFixed", err)
	}
	unread := errors.New("no INFO kept")
	err := rule.Refusal(t.Context(), readAs(HubBuild{}, unread))
	if !errors.Is(err, ErrHubUnread) || !errors.Is(err, unread) || errors.Is(err, ErrHubNotFixed) {
		t.Errorf("the rule answered %v for a build it cannot read, want ErrHubUnread wrapping %v", err, unread)
	}
}
