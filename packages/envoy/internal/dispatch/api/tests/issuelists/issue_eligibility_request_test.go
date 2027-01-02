//go:build testhooks

package issuelists_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type issueEligibilityReader struct {
	name    string
	present bool
	read    func(ctx context.Context, served *api.ServerForTest, key string) (model.IssueEligibility, error)
}

func issueEligibilityReaders() []issueEligibilityReader {
	inTransaction := func(ctx context.Context, served *api.ServerForTest, read func(pgx.Tx) (model.Issue, error)) (model.IssueEligibility, error) {
		tx, err := served.Deps.Store.Pool.Begin(ctx)
		if err != nil {
			return model.IssueEligibility{}, err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		issue, err := read(tx)
		return issue.IssueEligibility, err
	}
	return []issueEligibilityReader{
		{name: "the issue on the pool", read: func(ctx context.Context, served *api.ServerForTest, key string) (model.IssueEligibility, error) {
			issue, err := api.ServerLoadIssueForTest(served, ctx, served.Deps.Store.Pool, key)
			return issue.IssueEligibility, err
		}},
		{name: "the issue in a transaction", read: func(ctx context.Context, served *api.ServerForTest, key string) (model.IssueEligibility, error) {
			return inTransaction(ctx, served, func(tx pgx.Tx) (model.Issue, error) { return api.ServerLoadIssueForTest(served, ctx, tx, key) })
		}},
		{name: "the parts of the issue", read: func(ctx context.Context, served *api.ServerForTest, key string) (model.IssueEligibility, error) {
			read, err := api.ServerReadIssuePartsForTest(served, ctx, model.Actor{}, key, issues.IssueReadParts{})
			return read.Issue.IssueEligibility, err
		}},
		{name: "the final state after a write", present: true, read: func(ctx context.Context, served *api.ServerForTest, key string) (model.IssueEligibility, error) {
			return inTransaction(ctx, served, func(tx pgx.Tx) (model.Issue, error) { return issues.FinalIssueStateForTest(ctx, tx, key) })
		}},
		{name: "the workflow", present: true, read: func(ctx context.Context, served *api.ServerForTest, key string) (model.IssueEligibility, error) {
			snapshot, err := api.ServerReadIssueWorkflowForTest(served, ctx, key)
			if err != nil {
				return model.IssueEligibility{}, err
			}
			return model.IssueEligibility{Eligible: &snapshot.Admission.Eligible, UnmetBlockers: snapshot.Admission.BlockedBy}, nil
		}},
	}
}

func checkedAdmission(ctx context.Context, q core.Queryer, key, project string) error {
	daemon := core.LegionDaemonSessionPrefix + project
	sequence := int64(1)
	return legionkit.CheckIssueAdmission(ctx, q, core.IssueWriteCall{
		Key:    key,
		Fields: core.UpdateIssueInput{CheckAdmission: true, ExpectedSeq: &sequence},
		Writer: core.IssueWriter{
			Actor:         model.Actor{Kind: "session", ID: daemon, Proven: true},
			Credential:    &model.Credential{Session: daemon, Scopes: []string{model.ScopeLegionStatus}},
			CallerProject: sightkit.TiedTo(project),
		},
	}, model.Issue{Key: key, Project: project, Status: "todo", Labels: []string{"legion"}})
}

// TestASharedReaderOnTheRequestPoolCountsAHiddenBlockerAndDoesNotNameIt reads the eligibility of issues that wait, with each
// reader that the routes share, on the request pool. The context carries the viewer of the database alone, so the server's own
// filter of the unmet blockers does nothing here, and what a reader gets is what the store gave. The same reads on the owner's
// pool say what holds each issue.
func TestASharedReaderOnTheRequestPoolCountsAHiddenBlockerAndDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const limited = "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	file := func(project, title, status string, blockers ...string) string {
		key := rig.Issue(t, project, title, map[string]any{"labels": []string{"legion"}, "blocked_by": append([]string{}, blockers...)})
		apitest.WantStatus(t, "move "+key+" to "+status, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		return key
	}
	hiddenOpen := file(apitest.PrivateTestProject, "Open and not seen", "todo")
	hiddenSince := file(apitest.PrivateTestProject, "Done since and not seen", "todo")
	seenOpen := file(apitest.BrokerTestProject, "Open and seen", "todo")
	type waitingIssue struct {
		key, by     string
		seen, every []string
	}
	waiting := []waitingIssue{
		{by: "a hidden open blocker", key: file(apitest.BrokerTestProject, "Waits on a hidden one", "todo", hiddenOpen), every: []string{hiddenOpen}},
		{by: "a visible and a hidden open blocker", key: file(apitest.BrokerTestProject, "Waits on two", "todo", seenOpen, hiddenOpen),
			seen: []string{seenOpen}, every: slices.Sorted(slices.Values([]string{seenOpen, hiddenOpen}))},
	}
	waitedOnce := waitingIssue{by: "a hidden blocker that was done since", key: file(apitest.BrokerTestProject, "Waited on a hidden one", "todo", hiddenSince)}
	waiting = append(waiting, waitedOnce)
	waitedOnce.every = []string{hiddenSince}
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.WantStatus(t, "finish "+hiddenSince, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+hiddenSince, map[string]any{"status": "done"}), http.StatusOK)
	rig.MakePrivate(t)
	testserver.AwaitBackgroundWrites(t, rig.Served)

	viewers := []struct {
		name    string
		viewer  store.Viewer
		limited bool
	}{
		{"a member of the private project's list", store.Viewer{Person: apitest.BrokerTestPerson, Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, Open: true}, false},
		{"a full member who isn't on the list", store.Viewer{Person: "erin@example.com", Sees: []string{apitest.BrokerTestProject}, Open: true}, false},
		{"a limited member", store.Viewer{Person: limited, Sees: []string{apitest.BrokerTestProject}}, true},
	}
	onRequests := rig.Deps
	onRequests.Store = rig.Served.Deps.Requests
	requests, owner := testserver.DirectServer(onRequests), testserver.DirectServer(rig.Deps)
	var asV2 context.Context
	api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { asV2 = r.Context() })(
		httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v2/issues", nil))

	readers := issueEligibilityReaders()
	atACut := slices.DeleteFunc(slices.Clone(readers), func(reader issueEligibilityReader) bool { return reader.present })
	times := []struct {
		when    string
		ctx     context.Context
		readers []issueEligibilityReader
		waiting []waitingIssue
	}{
		{"now", asV2, readers, waiting},
		{"before the last blocker was done", asof.WithCut(asV2, cut), atACut, []waitingIssue{waitedOnce}},
	}
	for _, at := range times {
		for _, reader := range at.readers {
			for _, issue := range at.waiting {
				want := model.NewIssueEligibility(issue.every)
				if got, err := reader.read(at.ctx, owner, issue.key); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("as the owner, %s: %s of an issue with %s answers %s (%v), want %s", at.when, reader.name, issue.by, apitest.AsJSON(t, got), err, apitest.AsJSON(t, want))
				}
			}
		}
	}
	readAsRequests := func(state testserver.RowSecurityState) {
		t.Helper()
		for _, at := range times {
			for _, reader := range at.readers {
				state.RequireRole(t, reader.name, func() {
					for _, viewer := range viewers {
						if viewer.limited && !state.Policies {
							continue
						}
						ctx := roles.Load().Watch(store.WithViewer(at.ctx, viewer.viewer), reader.name)
						for _, issue := range at.waiting {
							want := model.NewIssueEligibility(issue.seen)
							if slices.Contains(viewer.viewer.Sees, apitest.PrivateTestProject) {
								want = model.NewIssueEligibility(issue.every)
							}
							free := len(issue.every) == 0
							want.Eligible = &free
							if got, err := reader.read(ctx, requests, issue.key); err != nil || !reflect.DeepEqual(got, want) {
								t.Errorf("while %s, %s: %s of an issue with %s answers %s %s (%v), want %s",
									state.Name, at.when, reader.name, issue.by, viewer.name, apitest.AsJSON(t, got), err, apitest.AsJSON(t, want))
							}
						}
					}
				})
			}
		}
	}
	requireAdmissions := func(state testserver.RowSecurityState) {
		t.Helper()
		for _, issue := range waiting {
			for _, viewer := range viewers {
				if viewer.limited && !state.Policies {
					continue
				}
				err := checkedAdmission(store.WithViewer(asV2, viewer.viewer), requests.Deps.Store.Pool, issue.key, apitest.BrokerTestProject)
				var refused *apicode.Refused
				if len(issue.every) == 0 {
					if err != nil {
						t.Errorf("while %s, %s checks the admission of an issue with %s: %v, want it admitted", state.Name, viewer.name, issue.by, err)
					}
				} else if !errors.As(err, &refused) || refused.Code != apicode.IssueChanged || strings.Contains(err.Error(), apitest.PrivateTestProject+"-") {
					t.Errorf("while %s, %s checks the admission of an issue with %s: %v, want %s and no hidden key", state.Name, viewer.name, issue.by, err, apicode.IssueChanged.Name())
				}
			}
		}
	}

	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		readAsRequests(state)
		requireAdmissions(state)
	})
}
