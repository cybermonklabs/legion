//go:build testhooks

//	the check's issue (refuseUncoveredCheck). The project check of a retraction asks about the
//	retractCheckResult asks again in its transaction (refuseRetractionOfUncoveredCheck).
//
// - withinProjectScope refuses a status change of a private project's issue before the
package sight_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// - withinProjectScope, for a comment on the private project's issue: 403 PROJECT_SCOPE, the
func TestAPrivateProjectsObjectAnswersAsAMissingObjectToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	private := rig.Issue(t, apitest.PrivateTestProject, "A private project's issue", nil)
	const heldReference = "acme/widgets#4711"
	holder := rig.Issue(t, apitest.PrivateTestProject, "A private project's import", map[string]any{"external": heldReference})
	rig.MakePrivate(t)

	t.Run("withinProjectScope: a comment on the private project's issue", func(t *testing.T) {
		comment := func(token, issue string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})
			}
		}
		rig.RefusedAsMissing(t, []string{private}, http.StatusForbidden, apicode.ProjectScope.V1Name(), private, apitest.MissingIssue,
			comment(apitest.ScopedToken, private), comment(apitest.ScopedToken, apitest.MissingIssue))
		apitest.RequireTaken(t, "the comment of the token that names the private project", comment(apitest.NamingToken, private)(), http.StatusCreated)
	})

	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run("createIssue: an issue filed into the private project at "+path, func(t *testing.T) {
			create := func(token, project, title string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.Send(t, token, http.MethodPost, path, map[string]any{
						"project": project, "title": title, "spec": "# Spec", "force": true,
					})
				}
			}
			for _, title := range []string{"Filed into another project", ""} {
				rig.RefusedAsMissing(t, []string{private}, http.StatusNotFound, "NOT_FOUND", apitest.PrivateTestProject, apitest.MissingProject,
					create(apitest.ScopedToken, apitest.PrivateTestProject, title), create(apitest.ScopedToken, apitest.MissingProject, title))
			}
			created := create(apitest.NamingToken, apitest.PrivateTestProject, "Filed into another project")()
			if issue := apitest.CreatedIssue(t, "the create of the token that names the private project", created); issue.Project != apitest.PrivateTestProject {
				t.Fatalf("the create made %s of project %s, want an issue of %s", issue.Key, issue.Project, apitest.PrivateTestProject)
			}
		})
	}

	t.Run("readIssueCreate: an import of a reference that the private project holds", func(t *testing.T) {
		importInto := func(token, project string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "external": heldReference})
			}
		}
		rig.RefusedAsMissing(t, []string{private, holder}, http.StatusNotFound, "NOT_FOUND", apitest.PrivateTestProject, apitest.MissingProject,
			importInto(apitest.ScopedToken, apitest.PrivateTestProject), importInto(apitest.ScopedToken, apitest.MissingProject))
		imported := importInto(apitest.NamingToken, apitest.PrivateTestProject)()
		apitest.RequireTaken(t, "the import of the token that names the private project", imported, http.StatusOK)
		if issue := apitest.DecodeBody[model.Issue](t, imported); issue.Key != holder {
			t.Fatalf("the import answered %s, want %s, which holds %s", issue.Key, holder, heldReference)
		}
	})

	t.Run("createGoingRequest: a question of the private project", func(t *testing.T) {
		ask := func(token, project string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v2/going-requests", map[string]any{
					"words": "What is going on there?", "project": project,
				})
			}
		}
		rig.RefusedAsMissing(t, []string{private}, http.StatusNotFound, "PROJECT_NOT_FOUND", apitest.PrivateTestProject, apitest.MissingProject,
			ask(apitest.ScopedToken, apitest.PrivateTestProject), ask(apitest.ScopedToken, apitest.MissingProject))
		apitest.RequireTaken(t, "the question of the token that names the private project", ask(apitest.NamingToken, apitest.PrivateTestProject)(), http.StatusCreated)
		missing := rig.AsPerson(t, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "What is going on there?", "project": apitest.MissingProject})
		if code, _ := testserver.RefusalOf(t, missing); missing.Code != http.StatusNotFound || code != "PROJECT_NOT_FOUND" {
			t.Errorf("a person's question of a project that does not exist: %d %s, want 404 PROJECT_NOT_FOUND", missing.Code, missing.Body.String())
		}
	})
}

func TestAPrivateParentOrBlockedByTargetAnswersAsAMissingIssueToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	private := rig.Issue(t, apitest.PrivateTestProject, "A private project's issue", map[string]any{"spec": "# Spec"})
	closer := func(title string) string {
		return rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"spec": apitest.CloseDecision})
	}
	closers := map[string][3]string{}
	for _, field := range []string{"blocked_by", "parent"} {
		closers[field] = [3]string{closer("Closed with a private " + field), closer("Closed with a missing " + field), closer("Closed by the naming token with a " + field)}
	}
	parents := [3]string{
		rig.Issue(t, apitest.BrokerTestProject, "Put under a private parent", nil),
		rig.Issue(t, apitest.BrokerTestProject, "Put under a missing parent", nil),
		rig.Issue(t, apitest.BrokerTestProject, "Put under a parent by the naming token", nil),
	}
	rig.MakePrivate(t)
	value := func(field, key string) any {
		if field == "blocked_by" {
			return []string{key}
		}
		return key
	}
	notFound := map[string]string{"blocked_by": "BLOCKED_BY_INPUT", "parent": "PARENT_INPUT"}

	for _, field := range []string{"blocked_by", "parent"} {
		t.Run("RefuseUnseenDependencies: a close that sets "+field, func(t *testing.T) {
			close := func(token, issue, target string, members map[string]any) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.Send(t, token, http.MethodPatch, "/api/v1/issues/"+issue,
						apitest.WithMembers(map[string]any{"status": "done", field: value(field, target)}, members))
				}
			}
			issues := closers[field]
			for _, members := range []map[string]any{nil, {"expected_sequence": 0}} {
				rig.RefusedAsMissing(t, []string{issues[0], issues[1], private}, http.StatusBadRequest, notFound[field], private, apitest.MissingIssue,
					close(apitest.ScopedToken, issues[0], private, members), close(apitest.ScopedToken, issues[1], apitest.MissingIssue, members))
			}
			closed := close(apitest.NamingToken, issues[2], private, nil)()
			apitest.RequireTaken(t, "the close of the token that names the private project", closed, http.StatusOK)
			if issue := apitest.DecodeBody[model.Issue](t, closed); issue.Status != "done" {
				t.Fatalf("the close left %s %s, want done", issue.Key, issue.Status)
			}
		})
	}

	t.Run("the create's read of its parent: a create under the private issue", func(t *testing.T) {
		create := func(token, parent, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": apitest.BrokerTestProject, "title": title, "parent": parent, "force": true,
				})
			}
		}
		for _, title := range []string{"Filed under another project's issue", ""} {
			rig.RefusedAsMissing(t, []string{private}, http.StatusBadRequest, "PARENT_INPUT", private, apitest.MissingIssue,
				create(apitest.ScopedToken, private, title), create(apitest.ScopedToken, apitest.MissingIssue, title))
		}
		if issue := apitest.CreatedIssue(t, "the create of the token that names the private project", create(apitest.NamingToken, private, "Filed under another project's issue")()); issue.Parent == nil || *issue.Parent != private {
			t.Fatalf("the create made %s under %v, want it under %s", issue.Key, issue.Parent, private)
		}
	})

	t.Run("validateIssueParent: a PATCH that puts an issue under the private issue", func(t *testing.T) {
		reparent := func(token, issue, parent string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": parent})
			}
		}
		rig.RefusedAsMissing(t, []string{parents[0], private}, http.StatusBadRequest, "PARENT_INPUT", private, apitest.MissingIssue,
			reparent(apitest.ScopedToken, parents[0], private), reparent(apitest.ScopedToken, parents[1], apitest.MissingIssue))
		moved := reparent(apitest.NamingToken, parents[2], private)()
		apitest.RequireTaken(t, "the PATCH of the token that names the private project", moved, http.StatusOK)
		if issue := apitest.DecodeBody[model.Issue](t, moved); issue.Parent == nil || *issue.Parent != private {
			t.Fatalf("the PATCH left %s under %v, want it under %s", issue.Key, issue.Parent, private)
		}
	})

	t.Run("writeBlockedBy: a create blocked by the private issue", func(t *testing.T) {
		create := func(token, target, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": apitest.BrokerTestProject, "title": title, "blocked_by": []string{target}, "force": true,
				})
			}
		}
		for _, title := range []string{"Waits on another project's issue", ""} {
			rig.RefusedAsMissing(t, []string{private}, http.StatusBadRequest, "BLOCKED_BY_INPUT", private, apitest.MissingIssue,
				create(apitest.ScopedToken, private, title), create(apitest.ScopedToken, apitest.MissingIssue, title))
		}
		if issue := apitest.CreatedIssue(t, "the create of the token that names the private project", create(apitest.NamingToken, private, "Waits on another project's issue")()); !slices.Equal(issue.BlockedBy, []string{private}) {
			t.Fatalf("the create made %s blocked by %v, want %s", issue.Key, issue.BlockedBy, private)
		}
	})
}

func TestALookUpOfIssuesByKeyTakesItsViewerFromTheRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	both := []string{
		rig.Issue(t, apitest.BrokerTestProject, "An issue of one project", nil),
		rig.Issue(t, apitest.PrivateTestProject, "An issue of another project", nil),
	}
	pool, caller := rig.Database.Pool, core.ProjectTie{}
	refuse := func(ctx context.Context, keys []string) error {
		return issuekit.RefuseUnseenDependencies(ctx, pool, caller, issuekit.NeedsAddWaits(keys), "")
	}
	lookUps := []struct {
		name string
		seen func(ctx context.Context, keys []string) ([]string, error)
	}{
		{"core.IssuesVisibleTo", func(ctx context.Context, keys []string) ([]string, error) {
			visible, err := core.IssuesVisibleTo(ctx, pool, caller, keys)
			return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !visible[key] }), err
		}},
		{"core.VisibleBlockers", func(ctx context.Context, keys []string) ([]string, error) {
			return core.VisibleBlockers(ctx, pool, caller, keys)
		}},
		{"issuekit.RefuseUnseenDependencies", func(ctx context.Context, keys []string) ([]string, error) {
			err := refuse(ctx, keys)
			if _, refused := errors.AsType[*apicode.Refused](err); !refused {
				return keys, err
			}
			return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return refuse(ctx, []string{key}) != nil }), nil
		}},
	}
	for _, viewer := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"no viewer in the context", t.Context(), nil},
		{"a viewer that is carried and not read", core.WithRequestViewer(t.Context(), model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}), nil},
		{"the server's own viewer", core.WithHeldViewer(t.Context(), *model.ServerViewer), both},
		{"a viewer that sees one of two projects", core.WithHeldViewer(t.Context(), model.Viewer{
			Person: apitest.BrokerTestPerson, Sees: []string{apitest.BrokerTestProject},
		}), both[:1]},
	} {
		for _, lookUp := range lookUps {
			t.Run(viewer.name+": "+lookUp.name, func(t *testing.T) {
				if seen, err := lookUp.seen(viewer.ctx, nil); err != nil || len(seen) != 0 {
					t.Errorf("the look-up of no keys answers %v and the error %v, want neither", seen, err)
				}
				seen, err := lookUp.seen(viewer.ctx, both)
				_, refused := errors.AsType[*apicode.Refused](err)
				switch {
				case viewer.want == nil && (err == nil || refused):
					t.Errorf("the look-up of %v answers %v and the error %v, want an error that is no refusal", both, seen, err)
				case viewer.want != nil && (err != nil || !slices.Equal(seen, viewer.want)):
					t.Errorf("the look-up of %v answers %v and the error %v, want %v", both, seen, err, viewer.want)
				}
			})
		}
	}
}

const namesAnotherProject = "project " + apitest.BrokerTestProject

type tieOutsideThePrivateProject struct {
	tie   core.ProjectTie
	named string
}

func tiesOutsideThePrivateProject() map[string]tieOutsideThePrivateProject {
	return map[string]tieOutsideThePrivateProject{
		"a token of another project": {core.TiedTo(apitest.BrokerTestProject), namesAnotherProject},
		"a token that lost the private project": {core.TieOf(model.Actor{Credential: &model.Credential{
			ProjectScope: cipheroauth.ProjectScopeNamed, LostProjects: []string{apitest.PrivateTestProject},
		}}), "no project any more"},
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	private := rig.Issue(t, apitest.PrivateTestProject, "A private project's issue", nil)
	own := rig.Issue(t, apitest.BrokerTestProject, "An issue of the caller's own project", nil)
	rig.MakePrivate(t)
	ctx := context.Background()
	for _, site := range []struct {
		name, code string
		read       func(tx pgx.Tx, caller core.ProjectTie, key string) error
	}{
		{"readCreateParent", "PARENT_INPUT", func(tx pgx.Tx, caller core.ProjectTie, key string) error {
			_, _, err := issuekit.ReadCreateParentForTest(ctx, tx, caller, key)
			return err
		}},
		{"validateIssueParent", "PARENT_INPUT", func(tx pgx.Tx, caller core.ProjectTie, key string) error {
			return issuekit.ValidateIssueParentForTest(ctx, tx, own, caller, key)
		}},
		{"writeBlockedBy", "BLOCKED_BY_INPUT", func(tx pgx.Tx, caller core.ProjectTie, key string) error {
			return issuekit.WriteBlockedByForTest(ctx, tx, nil, own, apitest.BrokerTestProject, caller, *core.NewIssueWaitsInputForTest(core.IssueWaitsInputFieldsForTest{
				Targets: []string{key}, Provided: true, Field: core.BlockedByMemberForTest,
			}), []string{key}, nil)
		}},
	} {
		t.Run(site.name, func(t *testing.T) {
			answer := func(caller core.ProjectTie, key string) error {
				t.Helper()
				tx, err := rig.Database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction of %s: %v", site.name, err)
				}
				defer tx.Rollback(ctx)
				return site.read(tx, caller, key)
			}
			for caller, outside := range tiesOutsideThePrivateProject() {
				var refused, missing *apicode.Refused
				if err := answer(outside.tie, private); !errors.As(err, &refused) {
					t.Fatalf("%s of the private key %s for %s answered %v, want the error of a key that no issue holds", site.name, private, caller, err)
				}
				if err := answer(outside.tie, apitest.MissingIssue); !errors.As(err, &missing) {
					t.Fatalf("%s of the missing key %s for %s answered %v, want its 400 %s", site.name, apitest.MissingIssue, caller, err, site.code)
				}
				want := strings.ReplaceAll(missing.Message, apitest.MissingIssue, private)
				if refused.Code.Status() != http.StatusBadRequest || refused.Code.V1Name() != site.code ||
					refused.Code != missing.Code || refused.Message != want {
					t.Errorf("%s for %s answers %d %s %q for the private key and %d %s %q for a missing key, want one 400 %s",
						site.name, caller, refused.Code.Status(), refused.Code.V1Name(), refused.Message, missing.Code.Status(), missing.Code.V1Name(), missing.Message, site.code)
				}
			}
			if err := answer(core.TiedTo(apitest.PrivateTestProject), private); err != nil {
				t.Errorf("%s for a caller that names %s answered %v, want the key taken", site.name, apitest.PrivateTestProject, err)
			}
		})
	}
}

// TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne: refuseUncoveredCheck and
// refuseRetractionOfUncoveredCheck, the checks of a check's issue's project that readResultRequest
// that no result holds. Through HTTP, resolveCheck and withinProjectScope refuse such a check
// If this test fails because it is brittle, delete it.
func TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "A private project's approved issue", map[string]any{"spec": "# Spec"})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	own := rig.Issue(t, apitest.BrokerTestProject, "Records on a private project's check", map[string]any{"parent": parent})
	rig.MakePrivate(t)
	ctx := context.Background()
	for _, site := range []struct {
		name, code string
		status     int
		check      func(tx pgx.Tx, caller core.ProjectTie) error
		missing    func(t *testing.T) (int, string)
	}{
		{
			name: "refuseUncoveredCheck", code: "UNKNOWN_CHECK", status: http.StatusBadRequest,
			check: func(tx pgx.Tx, caller core.ProjectTie) error {
				return results.RefuseUncoveredCheckForTest(ctx, tx, caller, parent, "k1")
			},
			missing: func(t *testing.T) (int, string) {
				absent := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+own+"/results", apitest.ResultBody("k9", "pass", apitest.NewHeadCommit, nil))
				return absent.Code, strings.ReplaceAll(absent.Body.String(), "k9", "k1")
			},
		},
		{
			name: "refuseRetractionOfUncoveredCheck", code: apicode.ProjectScope.V1Name(), status: http.StatusForbidden,
			check: func(tx pgx.Tx, caller core.ProjectTie) error {
				return checks.RefuseRetractionOfUncoveredCheckForTest(ctx, tx, caller, parent)
			},
			missing: func(t *testing.T) (int, string) {
				absent := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/results/"+apitest.MissingResult+"/retract",
					map[string]any{"reason": "The run was against the wrong commit."})
				return absent.Code, absent.Body.String()
			},
		},
	} {
		t.Run(site.name, func(t *testing.T) {
			answer := func(caller core.ProjectTie) error {
				t.Helper()
				tx, err := rig.Database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction of %s: %v", site.name, err)
				}
				defer tx.Rollback(ctx)
				return site.check(tx, caller)
			}
			status, missing := site.missing(t)
			for caller, outside := range tiesOutsideThePrivateProject() {
				err := answer(outside.tie)
				if err == nil {
					t.Fatalf("%s for %s took the private project's check k1, want the answer of a target that does not exist", site.name, caller)
				}
				refused := httptest.NewRecorder()
				api.ServerWriteHandlerErrorForTest(rig.Served, refused, httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil), err)
				if code, _ := testserver.RefusalOf(t, refused); refused.Code != site.status || code != site.code {
					t.Fatalf("%s for %s of the private project's check k1: status=%d body=%s, want %d %s",
						site.name, caller, refused.Code, refused.Body.String(), site.status, site.code)
				}
				body := strings.ReplaceAll(missing, namesAnotherProject, outside.named)
				if refused.Code != status || refused.Body.String() != body {
					t.Errorf("%s for %s answers %d %s for the private project's check, and its route answers %d %s for a target that does not exist, want one answer",
						site.name, caller, refused.Code, refused.Body.String(), status, body)
				}
			}
			if err := answer(core.TiedTo(apitest.PrivateTestProject)); err != nil {
				t.Errorf("%s for a caller that names %s answered %v, want the check taken", site.name, apitest.PrivateTestProject, err)
			}
		})
	}
}

// withinProjectScope and reaches the results route's own check of the check's issue.
// project: both ask a token's list about the check's issue (refuseUncoveredCheck,
// If this test fails because it is brittle, delete it.
func TestAResultOnAPrivateProjectsCheckAnswersAsAMissingCheckToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "A private project's approved issue", map[string]any{"spec": "# Spec"})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	own := rig.Issue(t, apitest.BrokerTestProject, "Records on a private project's check", map[string]any{"parent": parent})
	recorded := rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/issues/"+own+"/results", apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil))
	apitest.RequireTaken(t, "the result recorded before the project is private", recorded, http.StatusCreated)
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
	ambiguous := rig.Issue(t, apitest.BrokerTestProject, "Holds a check of the private parent's id", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+ambiguous, "verification.md", apitest.TwoChecks)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md",
		strings.Replace(apitest.TwoChecks, "The server records a result against a check.", "The server records a result only for the current words.", 1))
	rig.MakePrivate(t)

	for _, route := range []struct{ name, path string }{
		{"readResultRequest: a result", "/api/v1/issues/" + own + "/results"},
		{"readResultRequest: a result's dry run", "/api/v1/issues/" + own + "/results/dry-run"},
	} {
		t.Run(route.name+" on the private project's check", func(t *testing.T) {
			record := func(token, check string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.Send(t, token, http.MethodPost, route.path, apitest.ResultBody(check, "pass", apitest.NewHeadCommit, nil))
				}
			}
			rig.RefusedAsMissing(t, []string{own, parent}, http.StatusBadRequest, "UNKNOWN_CHECK", "k1", "k9",
				record(apitest.ScopedToken, "k1"), record(apitest.ScopedToken, "k9"))
			for _, pin := range []string{"@v1", "@v2"} {
				privateRef := "dispatch://" + parent + "/artifact/verification-md#b-k1" + pin
				missingRef := "dispatch://" + own + "/artifact/verification-md#b-k9" + pin
				rig.RefusedAsMissing(t, []string{own, parent}, http.StatusBadRequest, "UNKNOWN_CHECK", privateRef, missingRef,
					record(apitest.ScopedToken, privateRef), record(apitest.ScopedToken, missingRef))
			}
			want := http.StatusCreated
			if strings.HasSuffix(route.path, "/dry-run") {
				want = http.StatusOK
			}
			apitest.RequireTaken(t, "the same write of the token that names the private project", record(apitest.NamingToken, "k1")(), want)
		})
	}

	t.Run("resolveCheck: a check id that the private parent's Verification document holds too", func(t *testing.T) {
		record := func(token, path string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+ambiguous+path, apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil))
		}
		for _, route := range []struct {
			path string
			want int
		}{{"/results/dry-run", http.StatusOK}, {"/results", http.StatusCreated}} {
			taken := record(apitest.ScopedToken, route.path)
			apitest.RequireTaken(t, "the scoped token's write to "+route.path, taken, route.want)
			if strings.Contains(taken.Body.String(), parent) {
				t.Errorf("the scoped token's write to %s names the private issue %s: %s", route.path, parent, taken.Body.String())
			}
			if route.path == "/results" {
				if check := apitest.DecodeBody[apitest.RecordedResult](t, taken).Result.CheckIssueKey; check != ambiguous {
					t.Errorf("the scoped token's result is on the check of %s, want the check of %s", check, ambiguous)
				}
			}
		}
		for _, path := range []string{"/results/dry-run", "/results"} {
			refused := record(apitest.NamingToken, path)
			if code, message := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_AMBIGUOUS" ||
				!strings.Contains(message, parent) || !strings.Contains(message, ambiguous) {
				t.Errorf("the write to %s of the token that names the private project: status=%d body=%s, want 409 CHECK_AMBIGUOUS naming %s and %s",
					path, refused.Code, refused.Body.String(), parent, ambiguous)
			}
		}
	})

	t.Run("retractCheckResult: a retraction of a result on the private project's check", func(t *testing.T) {
		retract := func(token, id, reason string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": reason})
			}
		}
		for _, reason := range []string{"The run was against the wrong commit.", " "} {
			rig.RefusedAsMissing(t, []string{own, parent}, http.StatusForbidden, apicode.ProjectScope.V1Name(), result, apitest.MissingResult,
				retract(apitest.ScopedToken, result, reason), retract(apitest.ScopedToken, apitest.MissingResult, reason))
		}
		keyed := func(id, key, reason string) *httptest.ResponseRecorder {
			request := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/results/"+id+"/retract", apitest.ScopedToken, map[string]any{"reason": reason})
			request.Header.Set("Idempotency-Key", key)
			return rig.Serve(request)
		}
		for _, key := range []string{uuid.NewString(), "not a key"} {
			for _, reason := range []string{"The run was against the wrong commit.", "Another reason under the same key."} {
				before := rig.Written(t, own, parent)
				private, missing := keyed(result, key, reason), keyed(apitest.MissingResult, key, reason)
				if after := rig.Written(t, own, parent); after != before {
					t.Errorf("the keyed retractions under %q changed %s to %s, want nothing written", key, before, after)
				}
				want := strings.ReplaceAll(missing.Body.String(), apitest.MissingResult, result)
				if private.Code != http.StatusForbidden || private.Code != missing.Code || private.Body.String() != want ||
					private.Header().Get("Idempotency-Key") != missing.Header().Get("Idempotency-Key") {
					t.Errorf("under the key %q the private check's retraction answers %d %s (key %q), and a missing result's %d %s (key %q), want one 403",
						key, private.Code, private.Body.String(), private.Header().Get("Idempotency-Key"),
						missing.Code, missing.Body.String(), missing.Header().Get("Idempotency-Key"))
				}
			}
		}
		apitest.RequireTaken(t, "the retraction of the token that names the private project", retract(apitest.NamingToken, result, "The run was against the wrong commit.")(), http.StatusCreated)
	})

	t.Run("the unlisted person's token naming the private project is answered as by a missing check and a missing result", func(t *testing.T) {
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
		unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
		record := func(token, check string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+own+"/results", apitest.ResultBody(check, "pass", apitest.NewHeadCommit, nil))
			}
		}
		rig.RefusedAsMissing(t, []string{own, parent}, http.StatusBadRequest, "UNKNOWN_CHECK", "k1", "k9", record(unlisted, "k1"), record(unlisted, "k9"))
		recorded := record(apitest.NamingToken, "k1")()
		apitest.RequireTaken(t, "the member's token's result on k1", recorded, http.StatusCreated)
		result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
		if result.CheckIssueKey != parent {
			t.Fatalf("the member's token's result is on the check of %s, want the check of %s", result.CheckIssueKey, parent)
		}
		retract := func(id string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, unlisted, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": "The run was against the wrong commit."})
			}
		}
		rig.RefusedAsMissing(t, []string{own, parent}, http.StatusForbidden, apicode.ProjectScope.V1Name(), result.ID, apitest.MissingResult,
			retract(result.ID), retract(apitest.MissingResult))
	})
}

func TestAStatusChangeLeavesOutAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	type family struct{ own, private, privateTitle string }
	below := func(title string) family {
		own := rig.Issue(t, apitest.BrokerTestProject, title+", the parent", nil)
		privateTitle := title + ", the private child"
		return family{own: own, private: rig.Issue(t, apitest.PrivateTestProject, privateTitle, map[string]any{"parent": own}), privateTitle: privateTitle}
	}
	cases := []struct {
		name                string
		body                map[string]any
		scoped, named       family
		dryRun              int
		own, private, moved [2]string
	}{
		{
			name: "include_children into work over a private child", body: map[string]any{"status": "todo", "include_children": true},
			scoped: below("Picked up over a private child"), named: below("Picked up by the naming token"),
			dryRun: http.StatusOK,
		},
		{
			name: "unlink_children over a private child", body: map[string]any{"status": "backlog", "unlink_children": true},
			scoped: below("Put back over a private child"), named: below("Put back by the naming token"),
			dryRun: http.StatusOK,
		},
	}
	rig.MakePrivate(t)
	cases[0].own, cases[0].private, cases[0].moved = [2]string{"todo", ""}, [2]string{model.IssueStatusTriage, cases[0].scoped.own}, [2]string{"todo", cases[0].named.own}
	cases[1].own, cases[1].private, cases[1].moved = [2]string{"backlog", ""}, [2]string{model.IssueStatusTriage, cases[1].scoped.own}, [2]string{model.IssueStatusTriage, ""}
	checker := testserver.RuleRig{Database: rig.Database}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			scoped := test.scoped
			path := "/api/v1/issues/" + scoped.own + "/status-change"
			leftOut := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
				t.Helper()
				answer := apitest.DecodeBody[struct {
					Issue struct {
						Parent *string `json:"parent"`
					} `json:"issue"`
					Changed []struct {
						Key    string  `json:"key"`
						Parent *string `json:"parent"`
					} `json:"changed"`
					Issues []struct {
						Key string `json:"key"`
					} `json:"issues"`
					Error string `json:"error"`
				}](t, response)
				body := response.Body.String()
				for _, entry := range answer.Changed {
					if entry.Key == scoped.private {
						t.Errorf("%s names %s in changed: %s", what, scoped.private, body)
					}
				}
				for _, issue := range answer.Issues {
					if issue.Key == scoped.private {
						t.Errorf("%s names %s in issues: %s", what, scoped.private, body)
					}
				}
				if strings.Contains(body, scoped.privateTitle) || strings.Contains(answer.Error, scoped.private) {
					t.Errorf("%s names %s or its title: %s", what, scoped.private, body)
				}
				if test.own[1] != scoped.private && strings.Contains(body, scoped.private) {
					t.Errorf("%s names %s: %s", what, scoped.private, body)
				}
			}
			before := rig.Written(t, scoped.own, scoped.private)
			planned := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, apitest.WithMembers(test.body, map[string]any{"dry_run": true}))
			if planned.Code != test.dryRun {
				t.Fatalf("the dry run: status=%d body=%s, want %d", planned.Code, planned.Body.String(), test.dryRun)
			}
			leftOut(t, "the dry run", planned)
			if after := rig.Written(t, scoped.own, scoped.private); after != before {
				t.Fatalf("the dry run changed %s to %s, want nothing written", before, after)
			}

			privateBefore := rig.Written(t, scoped.private)
			moved := rig.Send(t, apitest.ScopedToken, http.MethodPost, path, test.body)
			apitest.RequireTaken(t, "the status change", moved, http.StatusOK)
			leftOut(t, "the status change", moved)
			checker.RequireIssue(t, scoped.own, test.own[0], test.own[1])
			checker.RequireIssue(t, scoped.private, test.private[0], test.private[1])
			if test.own[1] != scoped.private {
				if after := rig.Written(t, scoped.private); privateRow(after) != privateRow(privateBefore) {
					t.Errorf("the status change changed %s to %s, want the private issue as it was", privateBefore, after)
				}
			}

			named := test.named
			apitest.RequireTaken(t, "the status change of the token that names the private project",
				rig.Send(t, apitest.NamingToken, http.MethodPost, "/api/v1/issues/"+named.own+"/status-change", test.body), http.StatusOK)
			checker.RequireIssue(t, named.private, test.moved[0], test.moved[1])
		})
	}
}

func privateRow(written string) string {
	parts := strings.Split(written, "; ")
	kept := []string{parts[0]}
	for _, part := range parts[1:] {
		if strings.HasPrefix(part, "events ") || strings.HasPrefix(part, "comments ") || strings.HasPrefix(part, "asks ") {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "; ")
}

func TestAParentStatusConflictLeavesOutAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}}})
	type family struct{ parent, child, title string }
	newFamily := func(title string) family {
		parent := rig.Issue(t, apitest.BrokerTestProject, title+", the parent", nil)
		childTitle := title + ", the private child"
		child := rig.Issue(t, apitest.PrivateTestProject, childTitle, map[string]any{"parent": parent})
		return family{parent: parent, child: child, title: childTitle}
	}
	closeWithChildren := newFamily("Closed with its children")
	closed := newFamily("Closed alone")
	patched := newFamily("Closed by a PATCH")
	rig.MakePrivate(t)

	type conflict struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
	}
	refused := func(t *testing.T, what string, f family, status int, code string, want []string, send func() *httptest.ResponseRecorder) {
		t.Helper()
		before := rig.Written(t, f.parent, f.child)
		response := send()
		if after := rig.Written(t, f.parent, f.child); after != before {
			t.Errorf("%s changed %s to %s, want nothing written", what, before, after)
		}
		answer := apitest.DecodeBody[conflict](t, response)
		if response.Code != status || answer.Code != code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
		listed := []string{}
		for _, issue := range answer.Issues {
			listed = append(listed, issue.Key)
		}
		if code == "PARENT_STATUS_CONFLICT" && !slices.Equal(listed, want) {
			t.Errorf("%s lists %v, want %v: %s", what, listed, want, response.Body.String())
		}
		if len(want) == 0 && (strings.Contains(response.Body.String(), f.child) || strings.Contains(response.Body.String(), f.title)) {
			t.Errorf("%s names the private child %s: %s", what, f.child, response.Body.String())
		}
	}
	statusChange := func(token string, f family, body map[string]any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+f.parent+"/status-change", body)
		}
	}
	dryRun := func(body map[string]any) map[string]any {
		return apitest.WithMembers(body, map[string]any{"dry_run": true})
	}

	t.Run("a status change to done with include_children", func(t *testing.T) {
		body := map[string]any{"status": "done", "include_children": true}
		refused(t, "the call", closeWithChildren, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(apitest.ScopedToken, closeWithChildren, body))
		refused(t, "the dry run", closeWithChildren, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(apitest.ScopedToken, closeWithChildren, dryRun(body)))
		apitest.RequireTaken(t, "the call of the token that names the private project", statusChange(apitest.NamingToken, closeWithChildren, body)(), http.StatusOK)
		testserver.RuleRig{Database: rig.Database}.RequireIssue(t, closeWithChildren.child, "done", closeWithChildren.parent)
	})

	t.Run("a status change to done", func(t *testing.T) {
		body := map[string]any{"status": "done"}
		refused(t, "the call", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(apitest.ScopedToken, closed, body))
		refused(t, "the dry run", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(apitest.ScopedToken, closed, dryRun(body)))
		refused(t, "the call of the token that names the private project", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{closed.child}, statusChange(apitest.NamingToken, closed, body))
		refused(t, "the dry run of the token that names the private project", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{closed.child}, statusChange(apitest.NamingToken, closed, dryRun(body)))
	})

	t.Run("a PATCH of the status to done", func(t *testing.T) {
		patch := func(token string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPatch, "/api/v1/issues/"+patched.parent, map[string]any{"status": "done"})
			}
		}
		refused(t, "the PATCH", patched, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, patch(apitest.ScopedToken))
		refused(t, "the PATCH of the token that names the private project", patched, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{patched.child}, patch(apitest.NamingToken))
	})
}

func TestAnAcceptanceWriteLeavesOutAPrivateProjectsOpenChild(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Accepted over a private child", nil)
	childTitle := "The open private child of an accepted issue"
	child := rig.Issue(t, apitest.PrivateTestProject, childTitle, map[string]any{"parent": parent})
	rig.MakePrivate(t)
	body := map[string]any{"status": "done", "refuse_open_foreign_children": true}
	listed := []string{child + " " + apitest.PrivateTestProject + " " + model.IssueStatusTriage}
	for _, write := range []struct {
		name string
		send func(t *testing.T) *httptest.ResponseRecorder
		want []string
	}{
		{"the token that names another project", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, []string{}},
		{"the token that names the private project", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.NamingToken, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, listed},
		{"a person", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, listed},
	} {
		t.Run(write.name, func(t *testing.T) {
			before := rig.Written(t, parent, child)
			response := write.send(t)
			if after := rig.Written(t, parent, child); after != before {
				t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("status=%d body=%s, want 409 FOREIGN_CHILD_OPEN", response.Code, response.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.ForeignChildOpenAnswer](t, response)
			got := []string{}
			for _, issue := range refusal.Issues {
				got = append(got, issue.Key+" "+issue.Project+" "+issue.Status)
			}
			if refusal.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(got, write.want) {
				t.Errorf("the refusal lists %v, want FOREIGN_CHILD_OPEN listing %v: %s", got, write.want, response.Body.String())
			}
			names := strings.Contains(response.Body.String(), child) || strings.Contains(response.Body.String(), childTitle)
			if len(write.want) == 0 && names {
				t.Errorf("the refusal names the private child %s: %s", child, response.Body.String())
			}
			if len(write.want) > 0 && !strings.Contains(refusal.Error, child) {
				t.Errorf("the refusal's message %q does not name the child %s", refusal.Error, child)
			}
		})
	}
}

func committedIssueWriteSelections(ctx context.Context, q core.Queryer, ids []int64) ([]model.WriteEventDestinations, error) {
	rows, err := q.Query(ctx, `
		select e.id, e.issue_key, i.project_key, e.type, e.payload
		from events e join issues i on i.key = e.issue_key
		where e.id = any($1) order by e.id`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.WriteEventDestinations, error) {
		var event model.Event
		var payload []byte
		if err := row.Scan(&event.ID, &event.IssueKey, &event.Project, &event.Type, &payload); err != nil {
			return model.WriteEventDestinations{}, err
		}
		decoded, err := model.DecodeEventPayload(event.Type, payload)
		event.Payload = decoded
		return model.WriteEventDestinations{Event: event}, err
	})
}

func writeAudienceSession(id string) model.WriteRecipient {
	return model.WriteRecipient{Kind: "session", ID: id, State: "routed"}
}

func audienceNamesRecipient(answer *model.WriteRecipients, kind, id string) bool {
	return slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool {
		return item.Kind == kind && item.ID == id
	})
}

func TestWriteAudienceHidesChildFactsOutsideTheWritersProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Settle:            time.Hour,
		IssuesTestOptions: apitest.IssuesTestOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}},
	})
	const architect = "ses_parent_architect"
	const ordinaryRecipient = "ses_parent_ordinary_route"
	const privateObserver = "ses_private_child_observer"
	const childArchitect = "ses_private_child_architect"
	const restrictedPerson = "bob@example.com"
	apitest.SeedExec(t, rig.Database, "add a person who can write public issues",
		`insert into people (email, member_kind) values ($1, 'full')`, restrictedPerson)
	for session, project := range map[string]string{
		architect: apitest.BrokerTestProject, ordinaryRecipient: apitest.BrokerTestProject,
		privateObserver: apitest.PrivateTestProject, childArchitect: apitest.PrivateTestProject,
	} {
		apitest.SeedExec(t, rig.Database, "record the project that the recipient session works in",
			`insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	}
	for _, row := range []struct {
		name                                         string
		privateParent, seesBoth, architectLacksScope bool
		resolver                                     string
	}{
		{name: "restricted writer, private parent", privateParent: true},
		{name: "authorized writer, private parent", privateParent: true, seesBoth: true},
		{name: "restricted writer, private child"},
		{name: "authorized writer, private child", seesBoth: true},
		{name: "authorized writer, parent architect cannot read child", seesBoth: true, architectLacksScope: true},
		{name: "restricted writer, resolver unavailable", resolver: "unavailable"},
		{name: "restricted writer, partial resolution", resolver: "partial"},
		{name: "authorized writer, partial resolution", seesBoth: true, resolver: "partial"},
	} {
		t.Run(row.name, func(t *testing.T) {
			parentProject, childProject := apitest.BrokerTestProject, apitest.PrivateTestProject
			if row.privateParent {
				parentProject, childProject = childProject, parentProject
			}
			parent := rig.Issue(t, parentProject, row.name+" parent", nil)
			child := rig.Issue(t, childProject, row.name+" child", map[string]any{"parent": parent})
			written := child
			if !row.privateParent {
				written = rig.Issue(t, apitest.BrokerTestProject, row.name+" public grandchild", map[string]any{"parent": child})
				apitest.SeedExec(t, rig.Database, "close the child and grandchild before reopening the grandchild",
					`update issues set status = 'done', closed_at = now() where key = any($1)`, []string{child, written})
			}
			rig.MakePrivate(t)
			api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, _ func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				if row.resolver == "unavailable" {
					return nil, errors.New("recipient resolution unavailable")
				}
				selected, err := committedIssueWriteSelections(ctx, rig.Database.Pool, ids)
				if err != nil {
					return nil, err
				}
				for i := range selected {
					selection := &selected[i]
					switch {
					case selection.Event.Type == "child.status" && *selection.Event.IssueKey == parent:
						selection.Items = []model.WriteRecipient{writeAudienceSession(ordinaryRecipient)}
						selection.AwaitingArchitect = row.architectLacksScope
						if !selection.AwaitingArchitect {
							selection.Items = append(selection.Items, writeAudienceSession(architect))
						}
					case !row.privateParent && *selection.Event.IssueKey == child:
						selection.Items = []model.WriteRecipient{writeAudienceSession(privateObserver), writeAudienceSession(childArchitect)}
					}
				}
				if row.resolver == "partial" {
					err = errors.New("recipient resolution incomplete")
				}
				return selected, err
			}
			from := apitest.LastEventID(t, rig.Database)
			path := "/api/v1/issues/" + written
			payload := map[string]any{"status": "in_progress"}
			var response *httptest.ResponseRecorder
			if row.seesBoth {
				response = rig.AsPerson(t, http.MethodPatch, path, payload)
			} else {
				response = rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, path, payload, "", ""), restrictedPerson))
			}
			apitest.RequireTaken(t, "move the public issue into work", response, http.StatusOK)

			var visibleID, childFactID int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select id from events where id > $1 and issue_key = $2 and type = 'issue.updated'
			`, from, written).Scan(&visibleID); err != nil {
				t.Fatalf("committed public status event: %v", err)
			}
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select id from events where id > $1 and issue_key = $2 and type = 'child.status'
				and payload->>'child_key' = $3
			`, from, parent, child).Scan(&childFactID); err != nil {
				t.Fatalf("committed child fact for %s about %s: %v", parent, child, err)
			}
			answer := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients
			if answer == nil {
				t.Fatalf("write returned no audience: %s", response.Body.String())
			}
			if !slices.Contains(answer.EventIDs, visibleID) {
				t.Errorf("write answer misses visible status event %d: %+v", visibleID, answer)
			}
			if got := slices.Contains(answer.EventIDs, childFactID); got != row.seesBoth {
				t.Errorf("write answer names child fact %d = %v, want %v: %+v", childFactID, got, row.seesBoth, answer)
			}
			wantArchitect := row.seesBoth && !row.architectLacksScope
			for _, recipient := range []struct {
				session string
				want    bool
			}{{architect, wantArchitect}, {ordinaryRecipient, row.seesBoth}} {
				if got := audienceNamesRecipient(answer, "session", recipient.session); got != recipient.want {
					t.Errorf("write answer names %s = %v, want %v: %+v", recipient.session, got, recipient.want, answer)
				}
			}
			if !row.privateParent {
				for _, kind := range []string{"issue.updated", "comment.created"} {
					var privateIDs []int64
					if err := rig.Database.Pool.QueryRow(t.Context(), `
						select array_agg(id order by id) from events
						where id > $1 and issue_key = $2 and type = $3
					`, from, child, kind).Scan(&privateIDs); err != nil || len(privateIDs) == 0 {
						t.Fatalf("no committed %s events on the private child %s: %v", kind, child, err)
					}
					for _, id := range privateIDs {
						if got := slices.Contains(answer.EventIDs, id); got != row.seesBoth {
							t.Errorf("write answer names private child %s event %d = %v, want %v: %+v", kind, id, got, row.seesBoth, answer)
						}
					}
				}
				for _, session := range []string{privateObserver, childArchitect} {
					if got := audienceNamesRecipient(answer, "session", session); got != row.seesBoth {
						t.Errorf("write answer names the private child's recipient %s = %v, want %v: %+v", session, got, row.seesBoth, answer)
					}
				}
			}
			if want := row.seesBoth && row.resolver == "" && !row.architectLacksScope; answer.Known != want {
				t.Errorf("write answer complete = %v, want %v: %+v", answer.Known, want, answer)
			}
		})
	}
}

func TestAKeptWriteAnswerLeavesOutAChildFactOnceItsChildIsHidden(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Settle:            time.Hour,
		IssuesTestOptions: apitest.IssuesTestOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}},
	})
	const restrictedPerson = "bob@example.com"
	apitest.SeedExec(t, rig.Database, "add a person who can write public issues",
		`insert into people (email, member_kind) values ($1, 'full')`, restrictedPerson)
	parent := rig.Issue(t, apitest.BrokerTestProject, "kept answer parent", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "kept answer child", map[string]any{"parent": parent})
	written := rig.Issue(t, apitest.BrokerTestProject, "kept answer public grandchild", map[string]any{"parent": child})
	apitest.SeedExec(t, rig.Database, "close the child and grandchild before reopening the grandchild",
		`update issues set status = 'done', closed_at = now() where key = any($1)`, []string{child, written})
	from := apitest.LastEventID(t, rig.Database)
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+written, map[string]any{"status": "in_progress"}, "", ""), restrictedPerson)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	first := send()
	apitest.RequireTaken(t, "move the public issue into work while no project is private", first, http.StatusOK)
	var childFactID int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select id from events where id > $1 and issue_key = $2 and type = 'child.status'
		and payload->>'child_key' = $3
	`, from, parent, child).Scan(&childFactID); err != nil {
		t.Fatalf("committed child fact for %s about %s: %v", parent, child, err)
	}
	named := func(response *httptest.ResponseRecorder) bool {
		t.Helper()
		answer := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients
		if answer == nil {
			t.Fatalf("write returned no audience: %s", response.Body.String())
		}
		return slices.Contains(answer.EventIDs, childFactID)
	}
	if !named(first) {
		t.Fatalf("while no project is private, the write answer lacks child fact %d: %s", childFactID, first.Body.String())
	}
	rig.MakePrivate(t)
	again := send()
	if again.Code != http.StatusOK || !apitest.Replayed(again) {
		t.Fatalf("the repeat once %s is private: %d %s, want the kept answer", apitest.PrivateTestProject, again.Code, again.Body.String())
	}
	if named(again) {
		t.Errorf("once %s is private, the kept answer still names child fact %d about %s: %s", apitest.PrivateTestProject, childFactID, child, again.Body.String())
	}
}

func TestWriteAudienceIsUnknownWhileAChildFactWaitsForItsArchitect(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	root := rig.Issue(t, apitest.BrokerTestProject, "Legion workflow root", map[string]any{"labels": []string{"legion"}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent awaiting an architect", map[string]any{"parent": root})
	child := rig.Issue(t, apitest.BrokerTestProject, "Child that changes status", map[string]any{"parent": parent})
	const architect = "ses_waiting_parents_next_architect"
	for _, row := range []struct {
		status string
		holder bool
	}{{status: "in_progress"}, {status: "testing", holder: true}} {
		api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, _ func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			selected, err := committedIssueWriteSelections(ctx, rig.Database.Pool, ids)
			for i := range selected {
				selection := &selected[i]
				if selection.Event.Type == "child.status" && *selection.Event.IssueKey == parent {
					selection.AwaitingArchitect = !row.holder
					if row.holder {
						selection.Items = []model.WriteRecipient{writeAudienceSession(architect)}
					}
				}
			}
			return selected, err
		}
		from := apitest.LastEventID(t, rig.Database)
		response := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": row.status})
		apitest.RequireTaken(t, "change the child's status", response, http.StatusOK)
		var fact int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select id from events where id > $1 and issue_key = $2 and type = 'child.status'
			and payload->>'child_key' = $3
		`, from, parent, child).Scan(&fact); err != nil {
			t.Fatalf("committed child status fact: %v", err)
		}
		answer := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients
		if answer == nil || !slices.Contains(answer.EventIDs, fact) {
			t.Fatalf("no write audience for the committed child fact %d: %s", fact, response.Body.String())
		}
		if answer.Known != row.holder {
			t.Errorf("write audience complete with architect present=%v: got %v for event %d", row.holder, answer.Known, fact)
		}
		if got := audienceNamesRecipient(answer, "session", architect); got != row.holder {
			t.Errorf("write answer names the receiving architect = %v, want %v: %+v", got, row.holder, answer)
		}
	}
}

func TestAnOrdinaryIssueCommentHasACompleteAudienceWithoutAnArchitect(t *testing.T) {
	t.Parallel()
	const recipient = "ses_ordinary_issue_subscriber"
	listenerURL, listener := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour, EnvoyURL: listenerURL})
	issue := rig.Issue(t, apitest.BrokerTestProject, "A discussion not handed to Legion", nil)
	listener.Mu.Lock()
	listener.Interests[recipient] = []string{"notifications.dispatch.issue." + issue + ".comment.>"}
	listener.Mu.Unlock()
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database}, ids)
	}
	from := apitest.LastEventID(t, rig.Database)
	response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Please check the wording."})
	apitest.RequireTaken(t, "write a comment on the ordinary issue", response, http.StatusCreated)
	var event int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select id from events where id > $1 and issue_key = $2 and type = 'comment.created'
	`, from, issue).Scan(&event); err != nil {
		t.Fatalf("read the committed comment on %s: %v", issue, err)
	}
	answer := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients
	if answer == nil || !slices.Contains(answer.EventIDs, event) {
		t.Fatalf("no write audience for committed event %d: %s", event, response.Body.String())
	}
	if len(answer.Items) != 1 || answer.Items[0].Kind != "session" || answer.Items[0].ID != recipient || !answer.Known {
		t.Errorf("write audience for the ordinary issue's comment: %+v; want only %s, known", answer, recipient)
	}
}

func TestWriteAudienceFiltersHiddenChildEventsAndUnnamedPeopleTogether(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Settle:            time.Hour,
		IssuesTestOptions: apitest.IssuesTestOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}},
	})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Hidden child", map[string]any{"parent": parent})
	written := rig.Issue(t, apitest.BrokerTestProject, "Visible grandchild", map[string]any{"parent": child})
	apitest.SeedExec(t, rig.Database, "close the child and grandchild", `
		update issues set status = 'done', closed_at = now() where key = any($1)`, []string{child, written})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessFull, "full", "")
	rig.MakePrivate(t)

	var visibleID, childFactID, unresolvedID int64
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, _ func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		selected, err := committedIssueWriteSelections(ctx, rig.Database.Pool, ids)
		if err != nil {
			return nil, err
		}
		for i := range selected {
			selection := &selected[i]
			event := selection.Event
			switch {
			case event.Type == "issue.updated" && *event.IssueKey == written:
				visibleID = event.ID
				selection.Items = []model.WriteRecipient{
					{Kind: "person", ID: apitest.AccessRestricted, State: "inbox"},
					{Kind: "person", ID: apitest.AccessFull, State: "inbox"},
				}
			case event.Type == "child.status" && *event.IssueKey == parent:
				childFactID = event.ID
			case event.Type == "issue.updated" && *event.IssueKey == child:
				unresolvedID = event.ID
			}
		}
		selected = slices.DeleteFunc(selected, func(selection model.WriteEventDestinations) bool {
			return selection.Event.ID == unresolvedID
		})
		return selected, errors.New("recipient resolution incomplete")
	}
	from := apitest.LastEventID(t, rig.Database)
	request := apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+written, map[string]any{"status": "in_progress"}, "", "")
	response := rig.Serve(apitest.WithPerson(request, apitest.AccessRestricted))
	apitest.RequireTaken(t, "reopen the visible grandchild", response, http.StatusOK)
	if unresolvedID == 0 {
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select id from events where id > $1 and issue_key = $2 and type = 'issue.updated'
		`, from, child).Scan(&unresolvedID); err != nil {
			t.Fatalf("committed update of the private child %s: %v", child, err)
		}
	}
	if visibleID == 0 || childFactID == 0 {
		t.Fatalf("expected the visible event and the child fact to reach the resolver: visible=%d hidden child fact=%d", visibleID, childFactID)
	}
	answer := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients
	if answer == nil {
		t.Fatalf("write returned no audience: %s", response.Body.String())
	}
	if !slices.Contains(answer.EventIDs, visibleID) || slices.Contains(answer.EventIDs, childFactID) {
		t.Errorf("event IDs %v, want visible event %d present and child fact %d absent", answer.EventIDs, visibleID, childFactID)
	}
	if slices.Contains(answer.EventIDs, unresolvedID) {
		t.Errorf("event IDs %v expose unresolved private update %d", answer.EventIDs, unresolvedID)
	}
	if answer.Known {
		t.Errorf("write audience complete despite hidden events: %+v", answer)
	}
	if !audienceNamesRecipient(answer, "person", apitest.AccessRestricted) || audienceNamesRecipient(answer, "person", apitest.AccessFull) {
		t.Errorf("recipients %v, want %s named and %s absent", answer.Items, apitest.AccessRestricted, apitest.AccessFull)
	}
}

func TestAWriterWhoDoesNotSeeTheParentReplacesItAndNeverRemovesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	above := rig.Issue(t, apitest.PrivateTestProject, "Above a public issue", nil)
	beside := rig.Issue(t, apitest.BrokerTestProject, "Another public issue", nil)
	below := rig.Issue(t, apitest.BrokerTestProject, "Below a private issue", map[string]any{"parent": above})
	rig.MakePrivate(t)
	for _, write := range []struct {
		version, writer  string
		parent           any
		answered, stored string
	}{
		{"v1", apitest.UnlistedPerson, nil, `null`, above},
		{"v2", apitest.UnlistedPerson, nil, `null`, above},
		{"v2", apitest.UnlistedPerson, beside, `"` + beside + `"`, beside},
		{"v2", apitest.BrokerTestPerson, above, `"` + above + `"`, above},
		{"v2", apitest.BrokerTestPerson, nil, `null`, ""},
	} {
		what := fmt.Sprintf("%s sends the parent %v by %s", write.writer, write.parent, write.version)
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/"+write.version+"/issues/"+below,
			map[string]any{"parent": write.parent, "title": "Below, as " + what}, write.writer)
		apitest.RequireTaken(t, what, answer, http.StatusOK)
		body := answer.Body.String()
		if !strings.Contains(body, `"parent":`+write.answered) || write.writer == apitest.UnlistedPerson && strings.Contains(body, above) {
			t.Errorf("%s: %s, want the parent %s and no word of a hidden one", what, body, write.answered)
		}
		if stored := apitest.CountRows(t, rig.Database, "select count(*) from issues where key = $1 and coalesce(parent_key, '') = $2", below, write.stored); stored != 1 {
			t.Errorf("%s: %s does not have the parent %q", what, below, write.stored)
		}
	}
}

func TestAClearOfTheParentAnswersAsWithNoParentWhereItsWriterDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	above := rig.Issue(t, apitest.PrivateTestProject, "Above public issues", nil)
	beside := rig.Issue(t, apitest.BrokerTestProject, "Beside the public issues", nil)
	issues := map[string]map[bool]string{}
	for _, state := range []string{"open", "closed", "Legion's"} {
		issues[state] = map[bool]string{}
		for _, hidden := range []bool{true, false} {
			fields := map[string]any{}
			if hidden {
				fields["parent"] = above
			}
			if state == "Legion's" {
				fields["labels"] = []string{"legion"}
			}
			key := rig.Issue(t, apitest.BrokerTestProject, fmt.Sprintf("An issue %s below a private one: %t", state, hidden), fields)
			if state == "closed" {
				apitest.RequireTaken(t, "close "+key, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
			}
			issues[state][hidden] = key
		}
	}
	rig.MakePrivate(t)
	type outcome struct {
		status, events int
		code           string
		moved, updated bool
	}
	for _, state := range []string{"open", "closed", "Legion's"} {
		for _, field := range []string{"", "rank", "title", "status"} {
			for _, version := range []string{"v1", "v2"} {
				more, want := map[string]any{}, outcome{status: http.StatusOK, events: 1, moved: true, updated: true}
				if state == "closed" {
					want = outcome{status: http.StatusConflict, code: "ISSUE_CLOSED"}
				}
				switch field {
				case "rank":
					more[field] = map[string]any{map[string]string{"v1": "after", "v2": "before"}[version]: beside}
				case "title":
					more[field] = "The same parent, by " + version
				case "status":
					more[field] = map[string]string{"v1": "todo", "v2": "backlog"}[version]
				}
				answers := map[bool]outcome{}
				for hidden, key := range issues[state] {
					body := maps.Clone(more)
					body["parent"] = nil
					read := func() (seq int64, updated time.Time, events int) {
						if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq, updated_at, (select count(*) from events where issue_key = key)
							from issues where key = $1`, key).Scan(&seq, &updated, &events); err != nil {
							t.Fatal(err)
						}
						return seq, updated, events
					}
					seq, updated, events := read()
					answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/"+version+"/issues/"+key, body, apitest.UnlistedPerson)
					afterSeq, afterUpdated, afterEvents := read()
					refusal := struct{ Code string }{}
					if answer.Code != http.StatusOK {
						refusal = apitest.DecodeBody[struct{ Code string }](t, answer)
					}
					answers[hidden] = outcome{status: answer.Code, code: refusal.Code, events: afterEvents - events, moved: afterSeq > seq, updated: afterUpdated.After(updated)}
					if strings.Contains(answer.Body.String(), above) {
						t.Errorf("%s of %v to an issue that is %s names the parent that its writer does not see: %s", version, body, state, answer.Body)
					}
				}
				if answers[true] != want || answers[false] != want {
					t.Errorf("%s with %v beside a null parent, on an issue that is %s: %+v below a hidden parent and %+v with no parent, want %+v for both",
						version, more, state, answers[true], answers[false], want)
				}
			}
		}
		if stored := apitest.CountRows(t, rig.Database, "select count(*) from issues where key = $1 and parent_key = $2", issues[state][true], above); stored != 1 {
			t.Errorf("the issue that is %s lost the parent that its writer does not see", state)
		}
	}
}

func TestAParentSetWhileAClearOfItWaitsIsNotRemoved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{TestHooks: true})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	above := rig.Issue(t, apitest.PrivateTestProject, "Set above a public issue", nil)
	key := rig.Issue(t, apitest.BrokerTestProject, "Moved below a private issue", nil)
	rig.MakePrivate(t)
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(key)); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"parent": nil}, apitest.UnlistedPerson)
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if _, err := holder.Exec(t.Context(), `update issues set parent_key = $2 where key = $1`, key, above); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the clear's answer", answered)
	apitest.RequireRefused(t, answer, http.StatusConflict, "PARENT_CONTENDED")
	if body := answer.Body.String(); strings.Contains(body, above) || strings.Contains(body, "'s parent") {
		t.Errorf("the refused clear tells its writer of a parent that they do not see: %s", body)
	}
	if stored := apitest.CountRows(t, rig.Database, "select count(*) from issues where key = $1 and parent_key = $2", key, above); stored != 1 {
		t.Errorf("the clear removed a parent that was set after it read the issue")
	}
}
