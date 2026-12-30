//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func readChecks(t *testing.T, rig testserver.HiddenResultsRig, reader, path string) (map[string]displaymodel.CheckBlock, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader)
	apitest.RequireTaken(t, reader+" reads "+path, response, http.StatusOK)
	answer := apitest.DecodeBody[struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
		Items  []displaymodel.CheckBlock `json:"items"`
	}](t, response)
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range slices.Concat(answer.Checks, answer.Items) {
		checks[check.BlockID] = check
	}
	return checks, response.Body.String()
}

func storeOpenHead(t *testing.T, rig testserver.HiddenResultsRig, owner string, number int, commit string) {
	t.Helper()
	gateRig{served: rig.Served, issue: owner, repo: apitest.CloseCheckRepo}.Head(t, number, fmt.Sprintf("legion/work-%d", number), commit, nil)
}

func stateLine(answer, reason string, roles []string, noRole bool, results []string, commit string) string {
	return fmt.Sprintf("%s %q from %v no_role=%t by %v at %q", answer, reason, roles, noRole, results, commit)
}

func stateLines(stands displaymodel.CheckPassStands) string {
	lines := []string{stateLine(stands.Answer, stands.Reason, stands.Roles, stands.NoRole, stands.Results, stands.Commit)}
	for _, subject := range stands.Subjects {
		lines = append(lines, stateLine(subject.Answer, subject.Reason, subject.Roles, subject.NoRole, subject.Results, subject.Basis.Commit))
	}
	slices.Sort(lines[1:])
	return strings.Join(lines, "\n")
}

func openHeadLines(answer, reason string, roles []string, noRole bool, results ...string) string {
	return stateLine(answer, reason, roles, noRole, nil, "") + "\n" + stateLine(answer, reason, roles, noRole, results, apitest.HeadCommit)
}

func TestTheStateOfACheckCountsResultsItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	var verification strings.Builder
	for _, group := range []struct {
		attributes string
		checks     []string
	}{
		{apitest.CiCheckOrdinary, []string{"b1", "b2", "b3", "b4", "b5", "b6"}},
		{`when="after_merge"`, []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8"}},
		{`when="default_branch"`, []string{"d1", "d2"}},
		{`when="after_merge" subject="production" program="worker"`, []string{"l1", "l2", "l3"}},
	} {
		for _, check := range group.checks {
			verification.WriteString(apitest.CiCheckBlock(check, group.attributes) + "\n")
		}
	}
	owner, hidden := rig.Verified(t, "Owns the checks", verification.String())
	storeOpenHead(t, rig, owner, 70, apitest.HeadCommit)
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseCheckRepo, 12, apitest.MergeCommit, owner, "main", apitest.MergeCommit)
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.IntegrationCommit), http.StatusCreated)

	type recorded struct{ check, role, verdict, commit string }
	seen := map[string][]string{}
	for _, result := range []recorded{
		{"b3", "implementer", "pass", apitest.HeadCommit}, {"b3", "reviewer", "pass", apitest.HeadCommit},
		{"b4", "implementer", "pass", apitest.HeadCommit}, {"b5", "implementer", "pass", apitest.HeadCommit}, {"b6", "", "pass", apitest.HeadCommit},
		{"a3", "implementer", "pass", apitest.MergeCommit}, {"a5", "implementer", "pass", apitest.MergeCommit},
		{"a6", "implementer", "pass", apitest.MergeCommit}, {"a7", "", "pass", apitest.MergeCommit},
		{"a8", "implementer", "pass", apitest.MergeCommit}, {"a8", "", "pass", apitest.MergeCommit}, {"a8", "implementer", "fail", apitest.IntegrationCommit},
		{"l3", "", "pass", apitest.IntegrationCommit},
	} {
		id := rig.Record(t, owner, owner, result.check, result.role, result.verdict, result.commit)
		seen[result.check] = append([]string{id}, seen[result.check]...)
	}
	results, checksV2 := "/api/v1/issues/"+owner+"/results", "/api/v2/issues/"+owner+"/checks"
	without, _ := readChecks(t, rig, testserver.HiddenResultsOutsider, results+"?results=standing")

	var hiddenIDs []string
	for _, result := range []recorded{
		{"b1", "tester", "pass", apitest.HeadCommit}, {"b2", "", "pass", apitest.HeadCommit}, {"b3", "tester", "fail", apitest.HeadCommit},
		{"b4", "tester", "pass", apitest.HeadCommit}, {"b5", "tester", "fail", apitest.HeadCommit}, {"b6", "tester", "pass", apitest.HeadCommit},
		{"a1", "tester", "pass", apitest.MergeCommit}, {"a2", "", "pass", apitest.MergeCommit}, {"a3", "tester", "fail", apitest.IntegrationCommit},
		{"a4", "tester", "pass", apitest.StrayCommit}, {"a5", "tester", "pass", apitest.MergeCommit}, {"a6", "tester", "pass", apitest.IntegrationCommit},
		{"a7", "tester", "pass", apitest.MergeCommit}, {"a8", "tester", "pass", apitest.MergeCommit},
		{"d1", "tester", "pass", apitest.MergeCommit}, {"d2", "", "pass", apitest.MergeCommit},
		{"l1", "tester", "pass", apitest.IntegrationCommit}, {"l2", "", "pass", apitest.IntegrationCommit}, {"l3", "tester", "pass", apitest.IntegrationCommit},
	} {
		id := rig.Record(t, owner, hidden, result.check, result.role, result.verdict, result.commit)
		hiddenIDs = append(hiddenIDs, id)
		if result.check == "b5" {
			rig.Retract(t, id)
		}
	}
	atHead := results + "?at=" + apitest.HeadCommit
	readChecks(t, rig, testserver.HiddenResultsMember, results)
	for _, path := range []string{results, results + "?results=standing", atHead, checksV2} {
		_, member := readChecks(t, rig, testserver.HiddenResultsMember, path)
		if _, outsider := readChecks(t, rig, testserver.HiddenResultsOutsider, path); outsider != member || !strings.Contains(outsider, hiddenIDs[0]) {
			t.Errorf("with every project public, %s answers one person %s\nand another %s\nwant one answer that names %s", path, member, outsider, hiddenIDs[0])
		}
	}
	rig.MakePrivate(t)

	implementer := []string{"implementer"}
	want := map[string]string{
		"b1": openHeadLines("yes", "", nil, false),
		"b2": openHeadLines("yes", "", nil, false),
		"b3": openHeadLines("unknown", "pass_and_fail", nil, false, seen["b3"][0]),
		"b4": openHeadLines("yes", "", implementer, false, seen["b4"]...),
		"b5": openHeadLines("yes", "", implementer, false, seen["b5"]...),
		"b6": openHeadLines("yes", "", nil, true, seen["b6"]...),
		"a1": stateLine("yes", "", nil, false, nil, ""),
		"a2": stateLine("yes", "", nil, false, nil, ""),
		"a3": stateLine("no", "fail", nil, false, nil, ""),
		"a4": stateLine("unknown", "not_placed", nil, false, nil, ""),
		"a5": stateLine("yes", "", implementer, false, seen["a5"], apitest.MergeCommit),
		"a6": stateLine("yes", "", implementer, false, seen["a6"], apitest.MergeCommit),
		"a7": stateLine("yes", "", nil, true, seen["a7"], apitest.MergeCommit),
		"a8": stateLine("yes", "", implementer, true, nil, apitest.MergeCommit),
		"d1": stateLine("yes", "", nil, false, nil, ""),
		"d2": stateLine("yes", "", nil, false, nil, ""),
		"l1": stateLine("yes", "", nil, false, nil, ""),
		"l2": stateLine("yes", "", nil, false, nil, ""),
		"l3": stateLine("yes", "", nil, true, seen["l3"], apitest.IntegrationCommit),
	}
	for _, path := range []string{results, atHead, checksV2} {
		member, _ := readChecks(t, rig, testserver.HiddenResultsMember, path)
		for _, reader := range []string{testserver.HiddenResultsOutsider, testserver.HiddenResultsLimited} {
			got, body := readChecks(t, rig, reader, path)
			testserver.RequireHidesResults(t, reader+"'s read of "+path, body, hidden, hiddenIDs...)
			for check, lines := range want {
				stands := got[check].PassStands
				if stands.Answer != member[check].PassStands.Answer || stands.Reason != member[check].PassStands.Reason {
					t.Errorf("%s reads %s as %s %q at %s, and a member of both projects as %s %q", reader, check, stands.Answer, stands.Reason,
						path, member[check].PassStands.Answer, member[check].PassStands.Reason)
				}
				if read := stateLines(stands); path != atHead && read != lines {
					t.Errorf("%s reads the state of %s at %s as\n%s\nwant\n%s\n(a member of both projects reads\n%s)", reader, check, path, read, lines,
						stateLines(member[check].PassStands))
				}
				if ids := core.ResultIDsOf(got[check].Results); !slices.Equal(ids, seen[check]) {
					t.Errorf("%s reads the results %v of %s at %s, want %v", reader, ids, check, path, seen[check])
				}
			}
		}
	}

	standing, body := readChecks(t, rig, testserver.HiddenResultsOutsider, results+"?results=standing")
	testserver.RequireHidesResults(t, "the standing results", body, hidden, hiddenIDs...)
	counted := func(check displaymodel.CheckBlock) string {
		if check.ResultCount == nil {
			return "no count"
		}
		return fmt.Sprintf("%d results, shown %v", *check.ResultCount, core.ResultIDsOf(check.Results))
	}
	for check, before := range without {
		if after := counted(standing[check]); after != counted(before) {
			t.Errorf("results=standing answers %s of %s, want the %s of a database without the hidden result", after, check, counted(before))
		}
	}

	past := testserver.WithAsOf(t, results, testserver.SettledResultsCut(t, rig.Database, rig.Served))
	if _, body := readChecks(t, rig, testserver.HiddenResultsMember, past); !strings.Contains(body, hiddenIDs[0]) {
		t.Errorf("a member's read of the past does not hold the result %s: %s", hiddenIDs[0], body)
	}
	for _, reader := range []string{testserver.HiddenResultsOutsider, testserver.HiddenResultsLimited} {
		got, body := readChecks(t, rig, reader, past)
		testserver.RequireHidesResults(t, reader+"'s read of the past", body, hidden, hiddenIDs...)
		if ids := core.ResultIDsOf(got["b3"].Results); !slices.Equal(ids, seen["b3"]) {
			t.Errorf("%s reads the results %v of b3 in the past, want %v", reader, ids, seen["b3"])
		}
	}
}

func TestAHiddenPassWithNoRoleIsNamedAtNoHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	owner, hidden := rig.Verified(t, "Has two open pull requests",
		apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k3", apitest.CiCheckOrdinary))
	heads := []string{apitest.HeadCommit, apitest.NewHeadCommit}
	var hiddenIDs, both []string
	for index, head := range heads {
		storeOpenHead(t, rig, owner, 70+index, head)
		both = append(both, rig.Record(t, owner, owner, "k2", "", "pass", head))
		for _, check := range []string{"k1", "k2", "k3"} {
			hiddenIDs = append(hiddenIDs, rig.Record(t, owner, hidden, check, "", "pass", head))
		}
	}
	first := rig.Record(t, owner, owner, "k3", "", "pass", heads[0])
	rig.MakePrivate(t)

	at := func(index int, noRole bool, results ...string) string {
		return stateLine("yes", "", nil, noRole, results, heads[index])
	}
	want := map[string][]string{
		"k1": {stateLine("yes", "", nil, false, nil, ""), at(0, false), at(1, false)},
		"k2": {stateLine("yes", "", nil, true, nil, ""), at(0, true, both[0]), at(1, true, both[1])},
		"k3": {stateLine("yes", "", nil, false, nil, ""), at(0, true, first), at(1, false)},
	}
	for _, path := range []string{"/api/v1/issues/" + owner + "/results", "/api/v2/issues/" + owner + "/checks"} {
		member, _ := readChecks(t, rig, testserver.HiddenResultsMember, path)
		got, body := readChecks(t, rig, testserver.HiddenResultsOutsider, path)
		testserver.RequireHidesResults(t, "the outsider's read of "+path, body, hidden, hiddenIDs...)
		for check, lines := range want {
			slices.Sort(lines[1:])
			if !member[check].PassStands.NoRole {
				t.Errorf("a member of both projects reads the state of %s at %s as\n%s\nwant a pass of a session with no role", check, path, stateLines(member[check].PassStands))
			}
			if read := stateLines(got[check].PassStands); read != strings.Join(lines, "\n") {
				t.Errorf("the outsider reads the state of %s at %s as\n%s\nwant\n%s", check, path, read, strings.Join(lines, "\n"))
			}
		}
	}
}

func TestTheMergeGateAndAnOutsiderReadOneState(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	owner, hidden := rig.Verified(t, "Waits at the gate", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
	storeOpenHead(t, rig, owner, 70, apitest.HeadCommit)
	hiddenIDs := []string{
		rig.Record(t, owner, hidden, "k1", "tester", "pass", apitest.HeadCommit),
		rig.Record(t, owner, hidden, "k2", "tester", "fail", apitest.HeadCommit),
	}
	rig.MakePrivate(t)

	gate, err := api.NewGateReader(*api.ServerDepsForTest(rig.Served), nil).ResultsAt(t.Context(), owner, apitest.HeadCommit, apitest.CloseCheckRepo, "", 70)
	if err != nil || !gate.Read || !slices.Equal(gate.Failing, []string{"k2"}) {
		t.Errorf("the gate reads %+v (%v), want k1 passed by the hidden result and k2 alone failing", gate, err)
	}
	for _, path := range []string{"/api/v1/issues/" + owner + "/results", "/api/v2/issues/" + owner + "/checks"} {
		got, body := readChecks(t, rig, testserver.HiddenResultsOutsider, path+"?at="+apitest.HeadCommit)
		testserver.RequireHidesResults(t, "the outsider's read of "+path, body, hidden, hiddenIDs...)
		for check, want := range map[string]string{
			"k1": stateLine("yes", "", nil, false, nil, apitest.HeadCommit),
			"k2": stateLine("no", "fail", nil, false, nil, apitest.HeadCommit),
		} {
			if read := stateLines(got[check].PassStands); read != want {
				t.Errorf("the outsider reads the state of %s at %s as %s, want %s", check, path, read, want)
			}
		}
	}
}
