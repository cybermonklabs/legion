package mergewindow_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const (
	actionsApp       = mergewindowtest.RequiredCheckApp
	otherApp   int64 = 1001
)

func TestRunningHolderWaitsOnlyForChecksThatStillRun(t *testing.T) {
	t.Parallel()
	type check = mergewindow.GitHubCheckEvidence
	queued := func(name string, app int64) check { return check{Name: name, App: app, State: "QUEUED"} }
	ended := func(name, conclusion string, app int64) check {
		return check{Name: name, App: app, State: "COMPLETED", Conclusion: conclusion}
	}
	status := func(name, state string) check { return check{Name: name, State: state} }
	title := ended("pr-title", "SUCCESS", actionsApp)
	passed := ended("ci-ok", "SUCCESS", actionsApp)
	for _, row := range []struct {
		name     string
		contexts []check
		required map[string][]int64
		change   func(*mergewindow.PullRequest)
		want     []string
		ok       bool
	}{
		{name: "every check passed", contexts: []check{title, passed}, ok: true},
		{name: "ci-ok is queued", contexts: []check{title, queued("ci-ok", actionsApp)}, want: []string{"ci-ok"}, ok: true},
		{name: "both required checks are queued", contexts: []check{queued("pr-title", actionsApp), queued("ci-ok", actionsApp)}, want: []string{"ci-ok", "pr-title"}, ok: true},
		{name: "ci-ok has no run while another run of its App runs", contexts: []check{title, queued("test", actionsApp)}, want: []string{"ci-ok"}, ok: true},
		{name: "ci-ok has no run beside its own pending status and a run of another App", contexts: []check{title, status("ci-ok", "PENDING"), queued("build", otherApp)}},
		{name: "ci-ok has no run beside a run of its App that completed with no conclusion", contexts: []check{title, ended("test", "", actionsApp)}},
		{name: "ci-ok of another App failed while its own App's is queued", contexts: []check{title, ended("ci-ok", "FAILURE", otherApp), queued("ci-ok", actionsApp)}, want: []string{"ci-ok"}, ok: true},
		{name: "ci-ok failed", contexts: []check{title, ended("ci-ok", "FAILURE", actionsApp)}},
		{name: "ci-ok was cancelled", contexts: []check{title, ended("ci-ok", "CANCELLED", actionsApp)}},
		{name: "ci-ok timed out", contexts: []check{title, ended("ci-ok", "TIMED_OUT", actionsApp)}},
		{name: "ci-ok requires action", contexts: []check{title, ended("ci-ok", "ACTION_REQUIRED", actionsApp)}},
		{name: "a check of no App has a pending status", required: map[string][]int64{"legacy": nil}, contexts: []check{title, passed, status("legacy", "PENDING")}, want: []string{"legacy"}, ok: true},
		{name: "a check of no App has no run while a run of another App goes", required: map[string][]int64{"legacy": nil}, contexts: []check{title, passed, queued("build", otherApp)}, want: []string{"legacy"}, ok: true},
		{name: "a check of no App failed beside its pending status", required: map[string][]int64{"legacy": nil}, contexts: []check{title, passed, ended("legacy", "FAILURE", otherApp), status("legacy", "PENDING")}},
		{name: "merge-bot of GitHub Actions failed", required: map[string][]int64{checknames.MergeBotCheck: {actionsApp}}, contexts: []check{title, queued("ci-ok", actionsApp), ended(checknames.MergeBotCheck, "FAILURE", actionsApp)}},
		{name: "merge-bot of the bot's own App failed", required: map[string][]int64{checknames.MergeBotCheck: {mergewindow.MergeBotApp}}, contexts: []check{title, queued("ci-ok", actionsApp), ended(checknames.MergeBotCheck, "FAILURE", mergewindow.MergeBotApp)}, want: []string{"ci-ok"}, ok: true},
		{name: "a review is required", contexts: []check{title, queued("ci-ok", actionsApp)}, change: reviewRequired},
		{name: "it is a draft", contexts: []check{title, queued("ci-ok", actionsApp)}, change: func(p *mergewindow.PullRequest) { p.Draft = true }},
		{name: "it is in GitHub's queue", contexts: []check{title, queued("ci-ok", actionsApp)}, change: func(p *mergewindow.PullRequest) { p.Queued = true }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
				o := p.GitHubReadiness
				o.Rules.Required, o.Rules.Checks.CheckApps = []string{"ci-ok", "pr-title"}, map[string][]int64{"ci-ok": {actionsApp}, "pr-title": {actionsApp}}
				for name, apps := range row.required {
					o.Rules.Required = append(o.Rules.Required, name)
					if len(apps) > 0 {
						o.Rules.Checks.CheckApps[name] = apps
					}
				}
				o.Rules.Checks.Version = mergewindowtest.RulesVersion(*o.Rules)
				o.HeadChecks.Contexts = nil
				for k, c := range row.contexts {
					if c.App > 0 {
						c.Run = int64(k + 1)
					}
					o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, c)
				}
				if row.change != nil {
					row.change(p)
				}
			})
			producer := mergewindow.AdmissionProducer{App: mergewindow.MergeBotApp, Check: checknames.MergeBotCheck, DispatchApp: mergewindowtest.DispatchApp}
			got, ok := mergewindow.RunningHolder(p, "base", producer, mergewindow.RequireHeadCIOK)
			if ok != row.ok || !slices.Equal(got, row.want) {
				t.Fatalf("RunningHolder is %v, ok %t; want %v, ok %t", got, ok, row.want, row.ok)
			}
		})
	}
}

// A required merge-window run of Dispatch's own App that still runs is no running required check:
// the window posts that check, and readiness does not count it, so #1, whose ci-ok passed, is
// ready with no running check. Each row requires merge-window, pinned to Dispatch's App or to no
// App, with its newest run in progress.
//
// Fails where RunningHolder counts the window's own run as a running required check.
func TestTheWindowsOwnRunIsNoRunningRequiredCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pins []int64
	}{
		{"pinned_to_dispatchs_app", []int64{mergewindowtest.DispatchApp}},
		{"unpinned", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("ACME", 10), func(p *mergewindow.PullRequest) {
				o := p.GitHubReadiness
				o.Rules.Required = append(o.Rules.Required, checknames.MergeWindowCheck)
				if row.pins != nil {
					o.Rules.Checks.CheckApps[checknames.MergeWindowCheck] = row.pins
				}
				o.Rules.Checks.Version = mergewindowtest.RulesVersion(*o.Rules)
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
					Name: checknames.MergeWindowCheck, App: mergewindowtest.DispatchApp, Run: 7, State: "IN_PROGRESS",
				})
			})
			producer := mergewindow.AdmissionProducer{DispatchApp: mergewindowtest.DispatchApp}
			checks, ok := mergewindow.RunningHolder(p, "base", producer, mergewindow.BranchRulesAdmission)
			if !ok || len(checks) != 0 {
				t.Fatalf("RunningHolder is %v, ok %t; want no running check, ok true", checks, ok)
			}
		})
	}
}
