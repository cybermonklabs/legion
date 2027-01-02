package natsversion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// printsHubRule names the variable under which this test binary, run again by hubRuleOfAChild,
// prints the hub rule its build took and ends the test there.
const printsHubRule = "NATSVERSION_TEST_PRINTS_HUB_RULE"

// hubRuleOfAChild runs test again in a child process of this test binary with ENVOY_TEST_HUB_RULE
// set to value, since a build reads it only at its start, and answers the child's output and its
// error, with ran true. In the child, where printsHubRule is set, it prints the hub rule as JSON
// after "HUBRULE " and answers ran false, and the test then returns.
func hubRuleOfAChild(t *testing.T, value string) (output string, ran bool, err error) {
	t.Helper()
	if os.Getenv(printsHubRule) != "" {
		rule, _ := json.Marshal(CurrentHubRule())
		fmt.Printf("HUBRULE %s\n", rule)
		return "", false, nil
	}
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	child.Env = append(os.Environ(), printsHubRule+"=1", "ENVOY_TEST_HUB_RULE="+value)
	out, err := child.CombinedOutput()
	return string(out), true, err
}

// childRule is the hub rule a child of hubRuleOfAChild printed, or "" where it printed none.
func childRule(output string) string {
	for line := range strings.Lines(output) {
		if rule, ok := strings.CutPrefix(strings.TrimSpace(line), "HUBRULE "); ok {
			return rule
		}
	}
	return ""
}

// The edges of a rule's semver order and its patched builds, beside the rows that
// internal/bus's TestAGateServesOnlyTheBuildsTheRulePasses runs on fixture servers: a later line
// passes, a prerelease of the minimum and a version that cannot be read do not, and neither does a
// build whose INFO names no commit, even against a patched entry that names none either.
func TestAHubRuleOrdersVersionsBySemver(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	rule := HubRule{Minimum: "2.15.5", Refused: []string{"2.15.7"}}
	readAs := func(build HubBuild, err error) func(context.Context) (HubBuild, error) {
		return func(context.Context) (HubBuild, error) { return build, err }
	}

	if err := (HubRule{}).Refusal(t.Context(), ServiceFanOut, func(context.Context) (HubBuild, error) {
		t.Error("an unset rule read the hub's build")
		return HubBuild{}, nil
	}); err != nil {
		t.Errorf("an unset rule refused: %v", err)
	}
	if err := rule.Refusal(t.Context(), ServiceFanOut, readAs(HubBuild{Version: "2.15.5", GitCommit: "bbb2222"}, nil)); err != nil {
		t.Errorf("the rule refused the minimum: %v", err)
	}
	if err := rule.Refusal(t.Context(), ServiceFanOut, readAs(HubBuild{Version: "2.15.4", GitCommit: "aaa1111"}, nil)); !errors.Is(err, ErrHubNotFixed) || errors.Is(err, ErrHubUnread) {
		t.Errorf("the rule answered %v for a release below its minimum, want ErrHubNotFixed alone", err)
	}
	if err := rule.Refusal(t.Context(), ServiceFanOut, readAs(HubBuild{Version: "2.15.7", GitCommit: "ggg7777"}, nil)); !errors.Is(err, ErrHubNotFixed) {
		t.Errorf("the rule answered %v for a refused release above its minimum, want ErrHubNotFixed", err)
	}
	unread := errors.New("no INFO kept")
	err := rule.Refusal(t.Context(), ServiceFanOut, readAs(HubBuild{}, unread))
	if !errors.Is(err, ErrHubUnread) || !errors.Is(err, unread) || errors.Is(err, ErrHubNotFixed) {
		t.Errorf("the rule answered %v for a build it cannot read, want ErrHubUnread wrapping %v", err, unread)
	}
}

// A listed patched build checks no service by itself: General has it check every service, and a
// hold the services it names, ahead of the minimum; a minimum has every service checked. A held
// service with no minimum passes only a listed patched build, by version and commit; once the
// minimum is set it passes a release from the minimum too, with General set as well. Five planted
// readings each take a row the wrong way, so the rows fail each: a hold that refuses every hub to a
// held service, a hold that ignores the minimum, a list alone read as general, a check that
// ignores General, and a combined branch that passes only listed patched builds.
func TestAHeldServiceIsCheckedAheadOfTheMinimum(t *testing.T) {
	t.Parallel()
	listed, stock := HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}, HubBuild{Version: "2.15.4", GitCommit: "a1b2c3d"}
	held := HubRule{Hold: []Service{ServiceCatchUp, ServiceFanOut}, Patched: []HubBuild{listed}}
	withMinimum := HubRule{Minimum: "2.15.5", Hold: held.Hold, Patched: held.Patched}
	listAlone := HubRule{Patched: held.Patched}
	general := HubRule{General: true, Patched: held.Patched}
	allThree := HubRule{General: true, Minimum: "2.15.5", Hold: held.Hold, Patched: held.Patched}
	rows := []struct {
		name    string
		rule    HubRule
		service Service
		build   HubBuild
		serves  bool
	}{
		{"a listed build alone: the role service on stock 2.15.4", listAlone, ServiceRoleService, stock, true},
		{"the general list: the role service on stock 2.15.4", general, ServiceRoleService, stock, false},
		{"the general list: the role service on the listed build", general, ServiceRoleService, listed, true},
		{"a held service with no minimum, on the listed build", held, ServiceFanOut, listed, true},
		{"a held service with no minimum, on stock 2.15.4", held, ServiceFanOut, stock, false},
		{"a held service with no minimum, on the listed version at another commit", held, ServiceFanOut, HubBuild{Version: "2.15.4-envoy.1", GitCommit: "def5678"}, false},
		{"a held service under the minimum 2.15.5, on 2.15.5", withMinimum, ServiceFanOut, HubBuild{Version: "2.15.5", GitCommit: "bbb2222"}, true},
		{"a held service under the minimum 2.15.5, on stock 2.15.4", withMinimum, ServiceFanOut, stock, false},
		{"a service the hold does not name, with no minimum, on stock 2.15.4", held, ServiceRoleService, stock, true},
		{"a service the hold does not name, under the minimum, on stock 2.15.4", withMinimum, ServiceRoleService, stock, false},
		{"a service the hold does not name, under the minimum, on the listed build", withMinimum, ServiceRoleService, listed, true},
		{"General, a hold and a minimum: a held service on 2.15.5, not listed", allThree, ServiceFanOut, HubBuild{Version: "2.15.5", GitCommit: "bbb2222"}, true},
		{"General, a hold and a minimum: a held service on stock 2.15.4", allThree, ServiceFanOut, stock, false},
		{"General, a hold and a minimum: a held service on the listed build", allThree, ServiceFanOut, listed, true},
	}
	planted := []struct {
		name, wrongOn string
		serves        func(HubRule, Service, HubBuild) bool
	}{
		{"a hold that refuses every hub", "a held service with no minimum, on the listed build", func(r HubRule, s Service, b HubBuild) bool {
			return !r.SetFor(s) || !slices.Contains(r.Hold, s) && r.Passes(b)
		}},
		{"a hold that ignores the minimum", "a held service under the minimum 2.15.5, on 2.15.5", func(r HubRule, s Service, b HubBuild) bool {
			if slices.Contains(r.Hold, s) {
				return slices.Contains(r.Patched, b)
			}
			return !r.SetFor(s) || r.Passes(b)
		}},
		{"a list alone read as general", "a listed build alone: the role service on stock 2.15.4", func(r HubRule, s Service, b HubBuild) bool {
			return r.Minimum == "" && len(r.Patched) == 0 || r.Passes(b)
		}},
		{"a check that ignores General", "the general list: the role service on stock 2.15.4", func(r HubRule, s Service, b HubBuild) bool {
			return !(HubRule{Minimum: r.Minimum, Patched: r.Patched, Refused: r.Refused, Hold: r.Hold}).SetFor(s) || r.Passes(b)
		}},
		{"a combined branch that passes only listed patched builds", "General, a hold and a minimum: a held service on 2.15.5, not listed", func(r HubRule, s Service, b HubBuild) bool {
			if r.General && slices.Contains(r.Hold, s) {
				return slices.Contains(r.Patched, b)
			}
			return !r.SetFor(s) || r.Passes(b)
		}},
	}
	wrong := map[string][]string{}
	for _, row := range rows {
		err := row.rule.Refusal(t.Context(), row.service, func(context.Context) (HubBuild, error) { return row.build, nil })
		if (err == nil) != row.serves {
			t.Errorf("%s: the rule answered %v, want serving %v", row.name, err, row.serves)
		}
		for _, check := range planted {
			if check.serves(row.rule, row.service, row.build) != row.serves {
				wrong[check.name] = append(wrong[check.name], row.name)
			}
		}
	}
	for _, check := range planted {
		if !slices.Contains(wrong[check.name], check.wrongOn) {
			t.Errorf("the planted check, %s, takes the row %q as the rule does: it got wrong only %q", check.name, check.wrongOn, wrong[check.name])
		}
	}
}

// The compiled rule lists builds and checks no service. So the gate of each passes a server that the
// rule does not list, NATS's own 2.15.4 here, and a new build of the servers waits for no release of
// catch-up.
func TestTheCompiledRuleRefusesNoServiceAnUnlistedServer(t *testing.T) {
	t.Parallel()
	for _, service := range []Service{ServiceCatchUp, ServiceFanOut, ServiceRoleService} {
		err := HubRefusal(t.Context(), service, func(context.Context) (HubBuild, error) {
			return HubBuild{Version: "2.15.4", GitCommit: "0045630"}, nil
		})
		if err != nil {
			t.Errorf("%s is refused a server that the rule does not list: %v", service, err)
		}
	}
}

// No release may carry a rule whose minimum is no NATS release, whose hold or general value rests
// on no patched build, whose hold names a service that is none of the hub's, or names one of
// catch-up and fan-out without the other, and this build's own rule is none of those.
func TestARuleNoReleaseMayCarryIsInvalid(t *testing.T) {
	t.Parallel()
	listed := []HubBuild{{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}}
	for _, row := range []struct {
		name    string
		rule    HubRule
		invalid string
	}{
		{"no rule", HubRule{}, ""},
		{"a minimum alone", HubRule{Minimum: "2.15.5"}, ""},
		{"a minimum whose patch is no number", HubRule{Minimum: "2.15.x"}, "is no NATS release"},
		{"a minimum that is a pre-release", HubRule{Minimum: "2.15.5-RC.1"}, "is no NATS release"},
		{"a minimum that names a line", HubRule{Minimum: "2.15"}, "is no NATS release"},
		{"a minimum that is no release, beside a general patched list", HubRule{Minimum: "2.15.x", General: true, Patched: listed}, "is no NATS release"},
		{"catch-up and fan-out held on a patched build", HubRule{Hold: []Service{ServiceCatchUp, ServiceFanOut}, Patched: listed}, ""},
		{"the role service held on a patched build", HubRule{Hold: []Service{ServiceRoleService}, Patched: listed}, ""},
		{"a general patched list", HubRule{General: true, Patched: listed}, ""},
		{"a general value with no patched build", HubRule{General: true}, "rests on no patched build"},
		{"a hold on no patched build", HubRule{Hold: []Service{ServiceCatchUp, ServiceFanOut}}, "rests on no patched build"},
		{"fan-out held without catch-up", HubRule{Hold: []Service{ServiceFanOut}, Patched: listed}, "without the other"},
		{"catch-up held without fan-out", HubRule{Hold: []Service{ServiceCatchUp, ServiceRoleService}, Patched: listed}, "without the other"},
		{"a hold of a service the hub does not have", HubRule{Hold: []Service{"fanout"}, Patched: listed}, "none of the hub's services"},
	} {
		err := row.rule.Invalid()
		switch {
		case row.invalid == "" && err != nil:
			t.Errorf("%s: %v", row.name, err)
		case row.invalid != "" && (err == nil || !strings.Contains(err.Error(), row.invalid)):
			t.Errorf("%s: Invalid answered %v, want an error naming %q", row.name, err, row.invalid)
		}
	}
	if err := CurrentHubRule().Invalid(); err != nil {
		t.Errorf("this build's hub rule is one no release may carry: %v", err)
	}
}
