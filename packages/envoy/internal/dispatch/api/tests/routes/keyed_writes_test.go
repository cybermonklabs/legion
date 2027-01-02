//go:build testhooks

package routes_test

import (
	"cmp"
	"context"
	"flag"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const keyedWritesPath = "../../testdata/keyed_writes.txt"

var writeKeyedWrites = flag.Bool("write-keyed-writes", false, "write testdata/keyed_writes.txt from this tree's routes, in place of holding the tree to it")

// repeatRules are the fields of a route that are a rule for a repeat under one Idempotency-Key. A row states each in a
// column of its own, and an operation in its policy or in the hooks of its binding.
var repeatRules = []string{
	"AnswerHoldsSecret", "AuthorizeBeforeRun", "AuthorizeRequestKey", "AuthorizeStoredSuccess", "BeforeClaim", "HidesRow", "KeepsDecision", "KeptAnswer", "KeyedFor", "Recovery",
	"RequiresRequestKey", "Reread", "Resumes", "SessionOwnsKey", "SharedKeysOf", "WithholdsStoredSuccess",
}

// asideFromRepeats are the other fields of a route, by the reason why none of them is such a rule.
var asideFromRepeats = map[string][]string{
	"it judges a request, whatever key the request brings": {
		"Caller", "Sight", "OwnerRules", "Authorities", "CreatesCredential", "CreatesCredentialStates", "Scope", "ProjectOf", "AdminsReach", "AccessAccountsReach",
		"PrivacyStoresReach", "FullMembersOnly", "SessionPath", "IDs", "Read", "CallerIntrospection", "ApproveOnly", "ApproveStates", "ApproveApprovalAsks", "Delegation",
		"DelegationState", "DelegationRead", "Judge", "PublisherReads", "ResultsScope", "DeploysScope", "TargetsPathIssue", "OutsideTeam", "ProjectScopedCallers",
		"OwnProjectOnly", "DocumentOwner", "RefusesClosedOwner", "RefusesCut", "NoSession", "BodyLimit", "Project", "ID",
	},
	"it is the address, or the form of the request and of each answer, a repeated one too": {
		"Method", "Pattern", "Description", "Handler", "VariesOnAsks", "Versions", "Internal", "Undecoded", "Resource", "Kind", "Key", "TimeFields", "Position",
		"CrossProject", "Query", "Body", "Shape", "Refusals", "List", "Orders", "OwnPage", "WritesContent", "CLI", "NoCommand", "DataChecks", "NoWriteRecipients",
		"CacheControl", "StatusChangeForm", "AbsentFields", "Freshness", "Deadline", "GoingExempt", "OnRequestPool", "DryRunKey",
	},
	"the mount stamps it, and no row states it": {
		"Version", "Successor", "TestHook", "HumaReads", "StoresNothing", "Columns", "OfRow", "Called", "SwitchReads", "Ref",
	},
	"a route that states it keeps no key, so it has no line": {"NoRequestKey"},
	"each entry of a route with cases has a line of its own": {"By", "Cases", "DryRun", "Entries"},
}

// keptNames name each KeptAnswer in the record. A write with both hooks has WithholdsStoredSuccess asked before
// AuthorizeStoredSuccess, so a value that has the server ask them in another order says so in its name.
var keptNames = map[routing.KeptAnswer]string{
	routing.KeptIssue: "issue", routing.KeptProject: "project", routing.KeptQuestion: "question", routing.KeptNoProject: "no project", routing.KeptBroadcast: "broadcast",
	routing.KeptCheck: "check", routing.KeptDryRun: "dry run", routing.KeptMarks: "marks", routing.KeptRun: "run", routing.KeptAgent: "agent", routing.KeptReminder: "reminder",
}

// TestEachKeyedWriteKeepsItsRulesForARepeat holds each write of version 2, at /api/internal too, that keeps an Idempotency-Key to the rules for a
// repeat that testdata/keyed_writes.txt records for it. A route that moves to an operation, or changes, and states
// another rule than before, or one fewer, fails here until its line is written again, so the loss stands in the
// difference of that change. The record says that a rule is stated, and not what the rule does.
//
// With -write-keyed-writes the test writes the file.
func TestEachKeyedWriteKeepsItsRulesForARepeat(t *testing.T) {
	t.Parallel()
	lines := keyedWriteLines(t, apptest.Table(false))
	if *writeKeyedWrites {
		if err := os.WriteFile(keyedWritesPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	recorded, err := os.ReadFile(keyedWritesPath)
	if err != nil {
		t.Fatal(err)
	}
	held := strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
	var differences []string
	for _, line := range held {
		if !slices.Contains(lines, line) {
			differences = append(differences, "- "+line)
		}
	}
	for _, line := range lines {
		if !slices.Contains(held, line) {
			differences = append(differences, "+ "+line)
		}
	}
	slices.SortStableFunc(differences, func(one, other string) int { return strings.Compare(one[2:], other[2:]) })
	if len(differences) > 0 {
		t.Errorf("the routes state other rules for a repeat than testdata/keyed_writes.txt records. Give the route its rule back, or write the file again with -write-keyed-writes if the change is meant:\n%s",
			strings.Join(differences, "\n"))
	} else if !slices.Equal(held, lines) {
		t.Error("testdata/keyed_writes.txt holds a line twice or out of order: write it again with -write-keyed-writes")
	}
}

// TestTheRecordOfKeyedWritesTellsEachRule: each field of a route is a rule for a repeat or aside from them, and not both,
// so a field that somebody adds fails here until it is placed. An operation has the line that a row with its rules
// would have, except where its hook can say less than the row's column.
func TestTheRecordOfKeyedWritesTellsEachRule(t *testing.T) {
	t.Parallel()
	placed := slices.Concat(append(slices.Collect(maps.Values(asideFromRepeats)), repeatRules)...)
	for _, name := range routeFields(reflect.TypeFor[core.ApiRouteForTest]()) {
		if at := slices.Index(placed, name); at < 0 {
			t.Errorf("a route has the field %s, which stands neither in repeatRules nor in asideFromRepeats", name)
		} else if slices.Contains(placed[at+1:], name) {
			t.Errorf("the field %s of a route is placed twice", name)
		}
	}
	ofProject := routing.Policy{Sight: routing.SightPath, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject}
	stated := ofProject
	stated.AnswerHoldsSecret, stated.KeptAnswer, stated.Resumes = true, routing.KeptProject, true
	for _, written := range []struct {
		why    string
		policy routing.Policy
		hooks  routing.Hooks
		rules  string
	}{
		{"no rule", ofProject, routing.Hooks{}, "none"},
		{"rules of its policy", stated, routing.Hooks{}, "AnswerHoldsSecret, KeptAnswer (project), Resumes"},
		{"hooks", ofProject, routing.Hooks{
			AuthorizeRequestKey:    func(context.Context, *routing.Request) error { return nil },
			AuthorizeStoredSuccess: func(_ context.Context, _ *routing.Request, stored []byte) ([]byte, error) { return stored, nil },
			BeforeClaim: func(context.Context, *routing.Request, string, string, string) (routing.Recovered, bool, error) {
				return routing.Recovered{}, false, nil
			},
			KeyedFor:               func(context.Context, *routing.Request) (routing.KeyedRule, bool) { return routing.KeyedRule{}, false },
			Recovery:               &routing.Recovery{},
			WithholdsStoredSuccess: func(context.Context, *routing.Request, []byte) (bool, error) { return false, nil },
		}, "AuthorizeRequestKey, AuthorizeStoredSuccess, BeforeClaim, KeyedFor (unkeyed alone), Recovery, WithholdsStoredSuccess"},
	} {
		t.Run(written.why, func(t *testing.T) {
			binding := ruledBy[keyInPath](http.MethodPost, "/projects/{key}/paints", written.policy, written.hooks)
			var routes []core.ApiRouteForTest
			for _, route := range api.OperationRoutes(binding) {
				routes = append(routes, route.Route)
			}
			want := []string{"POST /api/v2/projects/{key}/paints: " + written.rules}
			if lines := keyedWriteLines(t, routes); !slices.Equal(lines, want) {
				t.Errorf("the operation has the lines %q, want %q", lines, want)
			}
		})
	}
}

func keyedWriteLines(t *testing.T, routes []core.ApiRouteForTest) []string {
	t.Helper()
	var lines []string
	for route := range core.AnsweringRoutes(routes) {
		if route.Version != core.ApiV2 || !usecases.KeyedMethodForTest(*route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		if route.Ref.Entry {
			name = route.Called.Method + " " + route.Called.Pattern + " by " + name
		}
		rules := "none"
		if stated := rulesOf(t, *route); len(stated) > 0 {
			rules = strings.Join(stated, ", ")
		}
		lines = append(lines, name+": "+rules)
	}
	slices.SortFunc(lines, func(one, other string) int {
		_, pathOfOne, _ := strings.Cut(one, " ")
		_, pathOfOther, _ := strings.Cut(other, " ")
		return cmp.Or(strings.Compare(pathOfOne, pathOfOther), strings.Compare(one, other))
	})
	return lines
}

func rulesOf(t *testing.T, route core.ApiRouteForTest) []string {
	t.Helper()
	row, hooks, recovery := reflect.ValueOf(route.RouteRow), reflect.ValueOf(route.Hooks), route.Recovery.Keyed
	var rules []string
	for _, name := range repeatRules {
		ofRow, ofHooks := row.FieldByName(name), hooks.FieldByName(name)
		byHook := ofHooks.IsValid() && !ofHooks.IsZero()
		switch {
		// A row states these three in its Recovery. They have the words of an operation here, so a move changes no line.
		case name == "BeforeClaim":
			if byHook || recovery.ReplayBeforeClaim != nil {
				rules = append(rules, name)
			}
		case name == "Recovery":
			if byHook && route.Hooks.Recovery.Refuse != nil || recovery.Refuse != nil {
				rules = append(rules, "Recovery (refuses in its own words)")
			} else if byHook || recovery.Replay != nil {
				rules = append(rules, name)
			}
		case name == "Resumes":
			if route.Resumes || recovery.Resumes {
				rules = append(rules, name)
			}
		case name == "KeptAnswer":
			kept := usecases.KeptAnswerOf(route)
			if kept == routing.KeptUnstated {
				continue
			}
			if keptNames[kept] == "" {
				t.Errorf("the KeptAnswer %d of %s %s has no name in keptNames", kept, route.Method, route.Pattern)
			}
			rules = append(rules, name+" ("+keptNames[kept]+")")
		case name == "KeyedFor" && byHook:
			rules = append(rules, "KeyedFor (unkeyed alone)")
		case byHook || !ofRow.IsZero():
			rules = append(rules, name)
		}
	}
	return rules
}

func routeFields(route reflect.Type) []string {
	var names []string
	for field := range route.Fields() {
		if field.Name == "RouteRow" || field.Name == "Hooks" {
			names = append(names, routeFields(field.Type)...)
			continue
		}
		names = append(names, field.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}
