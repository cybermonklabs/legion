//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAResultPinMustNameTheChecksCurrentWords(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Pinned result", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded+"\nOnly the document changed here.\n")
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1"

	readRows := func(t *testing.T) (count, version int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(max(check_version), 0) from check_results where issue_key = $1
		`, issue.Key).Scan(&count, &version); err != nil {
			t.Fatalf("read result rows: %v", err)
		}
		return count, version
	}
	for _, row := range []struct {
		name, suffix string
		accepted     bool
	}{
		{"old words", "@v1", false},
		{"missing version", "@v2147483647", false},
		{"unpinned", "", true},
		{"version that wrote current words", "@v2", true},
		{"current version with unchanged words", "@v3", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := ref + row.suffix
			body := apitest.ResultBody(check, "pass", apitest.HeadCommit, nil)
			before, _ := readRows(t)
			preview := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", body, "alice")
			if row.accepted {
				if preview.Code != http.StatusOK {
					t.Errorf("preview %s: status=%d body=%s, want 200", check, preview.Code, preview.Body)
				}
			} else if code, message := testserver.RefusalOf(t, preview); preview.Code != http.StatusBadRequest ||
				code != "UNKNOWN_CHECK" || !strings.Contains(message, "the current document version is v3") {
				t.Errorf("preview %s: status=%d body=%s, want 400 UNKNOWN_CHECK naming current version v3", check, preview.Code, preview.Body)
			}
			if count, _ := readRows(t); count != before {
				t.Errorf("preview %s changed the row count from %d to %d", check, before, count)
			}

			written := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/results", body, "alice")
			count, version := readRows(t)
			if !row.accepted {
				if code, message := testserver.RefusalOf(t, written); written.Code != http.StatusBadRequest ||
					code != "UNKNOWN_CHECK" || !strings.Contains(message, "the current document version is v3") || count != before {
					t.Errorf("write %s: status=%d code=%q text=%q, added %d rows (highest check_version=%d), want 400 UNKNOWN_CHECK naming v3 and no new rows",
						check, written.Code, code, message, count-before, version)
				}
				return
			}
			if written.Code != http.StatusCreated || count != before+1 || version != 2 {
				t.Fatalf("write %s: status=%d body=%s, added %d result rows (highest check_version=%d), want 201 and one new row at v2",
					check, written.Code, written.Body, count-before, version)
			}
			if got := apitest.DecodeBody[apitest.RecordedResult](t, written).Result.CheckVersion; got != 2 {
				t.Errorf("result of %s: check_version=%d, want 2", check, got)
			}
		})
	}
}

func TestAResultRequestRefusesAProjectAfterAccessLoss(t *testing.T) {
	t.Parallel()
	rewordedSibling := strings.Replace(siblingChecks, "A sibling check nobody reworded.", "A sibling check somebody reworded.", 1)
	for _, tc := range []struct {
		name, route, edit                  string
		v2, unpinned, restore, personScope bool
		removeGrant, holdRefresh, noEdit   bool
		lookupRefusal                      int
	}{
		{name: "preview of stale pin", route: "/results/dry-run"},
		{name: "preview with a current pin", route: "/results/dry-run", noEdit: true},
		{name: "preview without a pin", route: "/results/dry-run", unpinned: true, noEdit: true},
		{name: "preview with a missing commit", route: "/results/dry-run", noEdit: true, lookupRefusal: http.StatusBadRequest},
		{name: "v2 write with a missing commit after grant removal", route: "/results", v2: true, removeGrant: true, noEdit: true, lookupRefusal: http.StatusBadRequest},
		{name: "v2 preview with an unreadable linked repository", route: "/results/dry-run", v2: true, noEdit: true, lookupRefusal: http.StatusBadGateway},
		{name: "write with stale pin", route: "/results"},
		{name: "write with restored words", route: "/results", restore: true},
		{name: "v2 write with restored words", route: "/results", v2: true, restore: true},
		{name: "v2 preview after grant removal", route: "/results/dry-run", v2: true, removeGrant: true},
		{name: "v2 write loses grant during refresh", route: "/results", v2: true, removeGrant: true, holdRefresh: true},
		{name: "unpinned write with reworded check", route: "/results", unpinned: true},
		{name: "unpinned retry after grant removal", route: "/results", unpinned: true, removeGrant: true},
		{name: "first write with unchanged pinned words", route: "/results", edit: rewordedSibling},
		{name: "first write after grant removal with unchanged pinned words", route: "/results", edit: rewordedSibling, removeGrant: true},
		{name: "write loses person sight during refresh", route: "/results", personScope: true, holdRefresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			const linkedRepo = "acme/tools"
			held := make(chan struct{})
			release := make(chan struct{})
			stop := t.Context().Done()
			options := testserver.ResultsGitHubOptions(t, map[string]bool{repo: true, linkedRepo: tc.lookupRefusal == http.StatusBadGateway}, nil, "main",
				nil, apitest.GitHubRoute{
					Pattern: "GET /repos/" + repo + "/commits/" + apitest.HeadCommit,
					Handler: func(w http.ResponseWriter, _ *http.Request) {
						select {
						case <-release:
						default:
							if offerCheckRead(held, struct{}{}, stop) != nil || awaitCheckGate(release, stop) != nil {
								return
							}
						}
						if tc.lookupRefusal != 0 {
							w.WriteHeader(http.StatusUnprocessableEntity)
							fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, apitest.HeadCommit)
							return
						}
						fmt.Fprintf(w, `{"sha":%q}`, apitest.HeadCommit)
					},
				}, apitest.GitHubRoute{
					Pattern: "GET /repos/" + linkedRepo + "/pulls/7",
					Handler: func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
						fmt.Fprint(w, `{"message":"Server Error"}`)
					},
				})
			var read *heldResultVersionRead
			unpinnedRetry := tc.unpinned && !tc.noEdit
			if tc.holdRefresh || unpinnedRetry {
				read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
				if unpinnedRetry {
					read.contains = "rollback"
				}
				options.Tracer = read
			}
			rig := testserver.NewPrivateProjectRig(t, options)
			token := apitest.ScopedToken
			if tc.personScope {
				token = "person-scoped-token"
				rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
			}
			testserver.SetDefaultRepository(t, rig.Handler, apitest.PrivateTestProject, repo)
			parent := rig.Issue(t, apitest.PrivateTestProject, "Holds the pinned check", map[string]any{"spec": "# Spec"})
			if tc.lookupRefusal == http.StatusBadGateway {
				apitest.LinkPullRequests(t, rig.Handler, parent, "https://github.com/"+linkedRepo+"/pull/7")
			}
			child := rig.Issue(t, apitest.BrokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
			owner := "/api/v1/issues/" + parent
			document := apitest.UploadDocument(t, rig.Handler, owner, "verification.md", siblingChecks).Artifact.ID
			var checkReads *heldCheckReads
			if unpinnedRetry {
				unblocked := make(chan struct{})
				close(unblocked)
				checkReads = &heldCheckReads{
					API: dispatchapi.ServerDepsForTest(rig.Served).Docs, artifactID: document, stop: stop,
					resolved: make(chan struct{}), release: unblocked,
					reading: make(chan struct{}), reread: unblocked,
				}
				dispatchapi.ServerDepsForTest(rig.Served).Docs = checkReads
			}
			if tc.removeGrant {
				testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, string(model.MemberRestricted), apitest.BrokerTestProject)
				testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, string(model.MemberRestricted), apitest.PrivateTestProject)
			}
			api := "/api/v1"
			if tc.v2 {
				api = "/api/v2"
			}
			path := api + "/issues/" + child + tc.route
			ref := "k1"
			if !tc.unpinned {
				ref = "dispatch://" + parent + "/artifact/verification-md#b-k1@v1"
			}
			body := apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil)
			present := func() *http.Request {
				if tc.removeGrant {
					return apitest.NewDispatchRequest(t, http.MethodPost, path, body, apitest.AccessRestricted)
				}
				return rig.Caller.Presenting(t, http.MethodPost, path, token, body)
			}
			request := present().WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
			done := apitest.StartResultRequest(rig.Handler, request)

			awaitResultStep(t, "look up the commit", held, done)
			if !tc.noEdit {
				edit := tc.edit
				if edit == "" {
					edit = siblingChecksReworded
				}
				apitest.UploadDocument(t, rig.Handler, owner, "verification.md", edit)
				apitest.RequireIndexedAt(t, rig.Database, document, 2)
			}
			if tc.edit != "" {
				for _, stamp := range []struct {
					block   string
					version int
				}{{"k1", 1}, {"k3", 2}} {
					indexed, err := issues.IndexedCheckBlockForTest(t.Context(), rig.Database.Pool, issues.CheckBlockRefForTest{ArtifactID: document, BlockID: stamp.block})
					if err != nil || indexed.Version != stamp.version {
						t.Fatalf("indexed %s at v%d, want v%d: %v", stamp.block, indexed.Version, stamp.version, err)
					}
				}
			}
			if tc.restore {
				apitest.UploadDocument(t, rig.Handler, owner, "verification.md", siblingChecks)
				apitest.RequireIndexedAt(t, rig.Database, document, 3)
			}
			if read != nil {
				read.armed.Store(true)
				close(release)
				step := "read the newer document version"
				if unpinnedRetry {
					step = "roll back the stale first attempt"
				}
				awaitResultStep(t, step, read.held, done)
			}
			if tc.removeGrant {
				apitest.AccessWrite(t, rig.Database, "remove the restricted member's grant", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson,
						apitest.AccessRestricted, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
					return err
				})
			} else {
				rig.MakePrivate(t)
			}
			unblock := release
			if read != nil {
				unblock = read.release
			}
			requireResultRefusedAfterAccessLoss(t, rig, parent, child, unblock, done, func() *httptest.ResponseRecorder {
				return rig.Serve(present())
			})
			if tc.lookupRefusal != 0 {
				wantCode, wantRepo := "RESULT_COMMIT_UNKNOWN", repo
				if tc.lookupRefusal == http.StatusBadGateway {
					wantCode, wantRepo = "GITHUB_UNREADABLE", linkedRepo
				}
				visible := rig.AsPerson(t, http.MethodPost, path, body)
				code, message := testserver.RefusalOf(t, visible)
				if visible.Code != tc.lookupRefusal || code != wantCode || !strings.Contains(message, wantRepo) {
					t.Errorf("caller who still sees the check: status=%d body=%s, want %d %s naming %s",
						visible.Code, visible.Body, tc.lookupRefusal, wantCode, wantRepo)
				}
			}
			if checkReads != nil {
				select {
				case <-checkReads.resolved:
				default:
					t.Error("the unpinned request did not read the check before the edit")
				}
				select {
				case <-checkReads.reading:
					t.Error("the unpinned retry read the live check after access was lost")
				default:
				}
			}
		})
	}
}

func TestAResultWriteRechecksProjectAccessUnderOwnerLocks(t *testing.T) {
	t.Parallel()
	read := &heldResultVersionRead{
		held: make(chan struct{}), release: make(chan struct{}),
		contains: "select max(number) from artifact_versions where artifact_id = $1",
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: read})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Holds the check", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	path := "/api/v1/issues/" + child + "/results"
	body := apitest.ResultBody("dispatch://"+parent+"/artifact/verification-md#b-k1@v1", "pass", apitest.HeadCommit, nil)
	request := rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, body).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	read.armed.Store(true)
	done := apitest.StartResultRequest(rig.Handler, request)
	awaitResultStep(t, "read the saved version under the owner locks", read.held, done)

	rig.MakePrivate(t)
	requireResultRefusedAfterAccessLoss(t, rig, parent, child, read.release, done, func() *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, body)
	})
}

func TestAnUnpinnedResultDoesNotReportContentionAfterAccessLoss(t *testing.T) {
	t.Parallel()
	locks := &heldResultStatements{
		stop: t.Context().Done(), held: make(chan struct{}), release: make(chan struct{}),
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: locks})
	otherProcess, _ := testserver.OneConnectionHandler(t, rig.Deps)
	parent := rig.Issue(t, apitest.PrivateTestProject, "Holds the changing check", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
	owner := "/api/v1/issues/" + parent
	document := apitest.UploadDocument(t, rig.Handler, owner, "verification.md", siblingChecks).Artifact.ID
	path := "/api/v1/issues/" + child + "/results"
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	request := rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, body).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := apitest.StartResultRequest(rig.Handler, request)

	awaitResultStep(t, "lock the issues on the first attempt", locks.held, done)
	apitest.UploadDocument(t, otherProcess, owner, "verification.md", siblingChecksReworded)
	apitest.RequireIndexedAt(t, rig.Database, document, 2)
	locks.release <- struct{}{}
	awaitResultStep(t, "lock the issues on the retry", locks.held, done)
	apitest.UploadDocument(t, otherProcess, owner, "verification.md", siblingChecksRewordedAgain)
	apitest.RequireIndexedAt(t, rig.Database, document, 3)
	rig.MakePrivate(t)
	requireResultRefusedAfterAccessLoss(t, rig, parent, child, locks.release, done, func() *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, body)
	})
}

func TestAResultPinUsesFreshProjectGrantsOnInitialRead(t *testing.T) {
	t.Parallel()
	read := &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: read})
	apitest.SeedSnapshotReader(t, rig.Database)
	parent := rig.Issue(t, apitest.PrivateTestProject, "Holds the check", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
	owner := "/api/v1/issues/" + parent
	document := apitest.UploadDocument(t, rig.Handler, owner, "verification.md", siblingChecks).Artifact.ID
	rig.MakePrivate(t)
	grantPath := "/api/v2/projects/" + apitest.PrivateTestProject + "/access/persons/" + apitest.SnapshotReader
	apitest.RequireTaken(t, "grant access to the check's project", rig.AsPerson(t, http.MethodPut, grantPath, nil), http.StatusOK)

	path := "/api/v1/issues/" + child + "/results/dry-run"
	body := apitest.ResultBody("dispatch://"+parent+"/artifact/verification-md#b-k1@v1", "pass", apitest.HeadCommit, nil)
	apitest.RequireTaken(t, "read the check while the grant exists", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, apitest.SnapshotReader), http.StatusOK)
	request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, apitest.SnapshotReader).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	read.armed.Store(true)
	done := apitest.StartResultRequest(rig.Handler, request)
	awaitResultStep(t, "read the initial document version", read.held, done)

	apitest.RequireTaken(t, "remove the grant", rig.AsPerson(t, http.MethodDelete, grantPath, nil), http.StatusOK)
	apitest.UploadDocument(t, rig.Handler, owner, "verification.md", siblingChecksReworded)
	apitest.RequireIndexedAt(t, rig.Database, document, 2)
	requireResultRefusedAfterAccessLoss(t, rig, parent, child, read.release, done, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, apitest.SnapshotReader)
	})
}

func awaitResultStep(t *testing.T, step string, held <-chan struct{}, done <-chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case <-held:
	case response := <-done:
		t.Fatalf("result answered before it could %s: status=%d body=%s", step, response.Code, response.Body)
	case <-testwait.Context(t).Done():
		t.Fatalf("the result neither answered nor reached the step to %s", step)
	}
}

func requireResultRefusedAfterAccessLoss(t *testing.T, rig *testserver.PrivateProjectRig, parent, child string, release chan struct{}, done <-chan *httptest.ResponseRecorder, fresh func() *httptest.ResponseRecorder) {
	t.Helper()
	before := rig.Written(t, parent, child)
	close(release)
	response := testwait.Receive(t, "the result after the caller lost project access", done)
	if after := rig.Written(t, parent, child); after != before {
		t.Errorf("the request changed %s to %s, want nothing written", before, after)
	}
	missing := fresh()
	if code, message := testserver.RefusalOf(t, missing); missing.Code != http.StatusBadRequest ||
		code != "UNKNOWN_CHECK" || strings.Contains(message, "current document version") {
		t.Fatalf("fresh request: status=%d body=%s, want the missing-check refusal without a version", missing.Code, missing.Body)
	}
	if response.Code != missing.Code || response.Body.String() != missing.Body.String() {
		t.Errorf("request after access loss: status=%d body=%s, want the fresh refusal: status=%d body=%s",
			response.Code, response.Body, missing.Code, missing.Body)
	}
}

func TestAResultPinWritesAfterTheBlockIndexCatchesUp(t *testing.T) {
	t.Parallel()
	t.Run("reworded check", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", "@v2", false) })
	t.Run("new check", func(t *testing.T) { resultPinWaitsForIndex(t, "k9", "@v2", false) })
	t.Run("save races with the post-wait read", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", "@v2", true) })
	t.Run("reworded check without a version", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", "", false) })
	t.Run("new check without a version", func(t *testing.T) { resultPinWaitsForIndex(t, "k9", "", false) })
}

func resultPinWaitsForIndex(t *testing.T, blockID, pin string, saveDuringRead bool) {
	t.Helper()
	const blockBound = 20
	clock := newResultRetryClock()
	options := testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound}
	var read *heldResultVersionRead
	if saveDuringRead {
		read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
		options.Tracer = read
	}
	handler, database, deps := testserver.NewTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Pinned result waits for the index", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	apitest.UploadDocument(t, handler, owner, "verification.md",
		siblingChecksReworded+"\n:::check{#k9}\nThe new check runs.\n:::\n\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-" + blockID + pin
	request := apitest.NewDispatchRequest(t, http.MethodPost, owner+"/results", apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recorded := apitest.StartResultRequest(handler, request)
	retryAt := clock.awaitWait(t, recorded)
	wantVersion := 2
	if read == nil {
		testserver.ReconcileBlockIndexPass(t, deps)
		apitest.RequireIndexedAt(t, database, document, 2)
		clock.Set(retryAt)
	} else {
		apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
		apitest.RequireIndexedAt(t, database, document, 3)
		read.armed.Store(true)
		clock.Set(retryAt)
		testwait.Receive(t, "the retry to read the current document version", read.held)
		apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
		apitest.RequireIndexedAt(t, database, document, 4)
		wantVersion = 4
		close(read.release)
	}
	response := testwait.Receive(t, "the result after reconciliation", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after the index caught up: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
	if got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.CheckVersion; got != wantVersion {
		t.Errorf("result of %s: check_version=%d, want %d", ref, got, wantVersion)
	}
}

func TestCapabilityDefersAnOwedResultIndexUntilTheWriteRetries(t *testing.T) {
	t.Parallel()
	for _, carry := range []bool{false, true} {
		name, route := "record", "/api/v2/issues/{key}/results"
		if carry {
			name, route = "carry", "/api/v2/issues/{key}/result-carries"
		}
		t.Run(name, func(t *testing.T) {
			const blockBound = 20
			clock := newResultRetryClock()
			rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
			caller := rig.Class(t, "browser")
			owner := "/api/v1/issues/" + apitest.CapabilityTitled
			documents := make(map[*testserver.BrokerTokenRig]string)
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				uploads := resultIndexUploadHandler(t, twin, caller)
				document := apitest.UploadDocument(t, uploads, owner, "verification.md", siblingChecksReworded).Artifact.ID
				documents[twin] = document
				apitest.RequireIndexedAt(t, twin.Database, document, 1)
				if carry {
					apitest.WriteHeadOf(t, twin.Database, "acme/result-index", 701, apitest.CapabilityTitled, apitest.PrEventOf("opened", apitest.FormerA, 0))
					source := twin.Serve(caller.Request(t, http.MethodPost, "/api/v2/issues/"+apitest.CapabilityTitled+"/results",
						apitest.ResultBody("k1", "pass", apitest.FormerA, nil)))
					apitest.RequireTaken(t, "record the carry's source pass", source, http.StatusCreated)
					apitest.WriteHeadOf(t, twin.Database, "acme/result-index", 701, apitest.CapabilityTitled, apitest.PushOf(apitest.FormerA, apitest.NewHeadCommit, 10))
				}
				apitest.UploadDocument(t, uploads, owner, "verification.md", siblingChecks)
				apitest.RequireIndexedAt(t, twin.Database, document, 2)
				apitest.UploadDocument(t, uploads, owner, "verification.md",
					siblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
				if indexed := apitest.BlockIndexVersion(t, twin.Database, document); indexed != nil {
					t.Fatalf("block index stands at v%d, want it owed", *indexed)
				}
			}
			ref := "dispatch://" + apitest.CapabilityTitled + "/artifact/verification-md#b-k1@v3"
			body := apitest.ResultBody(ref, "pass", apitest.NewHeadCommit, nil)
			delete(body, "role")
			if carry {
				body = map[string]any{
					"check": ref, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
				}
			}
			path := strings.ReplaceAll(route, "{key}", apitest.CapabilityTitled)
			answer := rig.Ask(t, caller, "dispatch_result", map[string]string{"issue": apitest.CapabilityTitled}, body).Answer
			step := apitest.OneStep(t, name, answer)
			if answer.Decision != "at-call" || len(answer.Gaps) != 0 ||
				step.Method != http.MethodPost || step.Route != route || step.Path != path ||
				step.Verdict != "at-call" || step.Reason != "RULE_AT_CALL" || step.Code != "BLOCK_INDEX_OWED" {
				t.Errorf("capability while the index is owed: %+v, want %s %s at-call RULE_AT_CALL BLOCK_INDEX_OWED",
					answer, http.MethodPost, route)
			}
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				if indexed := apitest.BlockIndexVersion(t, twin.Database, documents[twin]); indexed != nil {
					t.Fatalf("block index after capability stands at v%d, want it still owed", *indexed)
				}
			}
			request := caller.Request(t, http.MethodPost, path, body).
				WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
			done := apitest.StartResultRequest(rig.Call.Handler, request)
			retryAt := clock.awaitWait(t, done)
			testserver.ReconcileBlockIndexPass(t, rig.Call.Deps)
			apitest.RequireIndexedAt(t, rig.Call.Database, documents[rig.Call], 3)
			clock.Set(retryAt)
			response := testwait.Receive(t, "the result after its index retry", done)
			apitest.RequireTaken(t, "write the result after its index catches up", response, http.StatusCreated)
			result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
			if result.CheckVersion != 3 || result.CommitSHA != apitest.NewHeadCommit || result.Verdict != "pass" {
				t.Errorf("result after its index retry: %+v, want a pass at v3 and %s", result, apitest.NewHeadCommit)
			}
			if carry && !strings.Contains(response.Body.String(), `"carried_from":"`+apitest.FormerA+`"`) {
				t.Errorf("the carry lost its source commit after its index retry: %s", response.Body)
			}
			var rows int
			if err := rig.Call.Database.Pool.QueryRow(t.Context(), `select count(*) from check_results
				where issue_key = $1 and check_artifact_id = $2 and commit_sha = $3`,
				apitest.CapabilityTitled, documents[rig.Call], apitest.NewHeadCommit).Scan(&rows); err != nil || rows != 1 {
				t.Errorf("the retried write stored %d result rows at the new commit (%v), want one", rows, err)
			}
		})
	}
}

func TestCapabilityDeniesAHiddenCheckWithAnOwedIndex(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{DeferBlockIndexBlocks: blockBound})
	browser := rig.Class(t, "browser")
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		testserver.SeedMember(t, twin.Database, twin.Deps, apitest.UnlistedPerson, string(model.MemberFull), "")
		apitest.SeedExec(t, twin.Database, "the recording issue's private parent",
			`update issues set parent_key = $2 where key = $1`, apitest.CapabilityTitled, apitest.CapabilityPrivateIssue)
		owner := "/api/v1/issues/" + apitest.CapabilityPrivateIssue
		uploads := resultIndexUploadHandler(t, twin, browser)
		document := apitest.UploadDocument(t, uploads, owner, "verification.md", siblingChecks).Artifact.ID
		apitest.RequireIndexedAt(t, twin.Database, document, 1)
		apitest.UploadDocument(t, uploads, owner, "verification.md",
			siblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
		if indexed := apitest.BlockIndexVersion(t, twin.Database, document); indexed != nil {
			t.Fatalf("private block index stands at v%d, want it owed", *indexed)
		}
	}
	hidden := testserver.UnseenCredentialClass(t, apitest.PrivateTestProject, rig.Check, rig.Call)
	limited, holder := rig.Class(t, "project-scoped"), testserver.NewBrokerCaller(t)
	loss := apitest.LiveNamedToken(holder.Jkt)
	loss.Projects, loss.IssuedProjects = []string{}, []string{apitest.PrivateTestProject}
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		twin.Broker.Says("lost", loss)
	}
	lost := apitest.CredentialClass{Name: "project-scoped-lost", Session: apitest.BrokerTestSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return holder.Presenting(t, method, path, "lost", body)
	}}
	ref := "dispatch://" + apitest.CapabilityPrivateIssue + "/artifact/verification-md#b-k1@v2"
	for _, row := range []struct {
		name, route string
		body        map[string]any
	}{
		{"record", "/api/v2/issues/{key}/results", apitest.ResultBody(ref, "pass", apitest.NewHeadCommit, nil)},
		{"carry", "/api/v2/issues/{key}/result-carries", map[string]any{
			"check": ref, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
		}},
	} {
		delete(row.body, "role")
		t.Run(row.name, func(t *testing.T) {
			targets := map[string]string{"issue": apitest.CapabilityTitled}
			visible := rig.Ask(t, browser, "dispatch_result", targets, row.body).Answer
			step := apitest.OneStep(t, row.name, visible)
			if visible.Decision != "at-call" || len(visible.Gaps) != 0 ||
				step.Method != http.MethodPost || step.Route != row.route ||
				step.Path != strings.ReplaceAll(row.route, "{key}", apitest.CapabilityTitled) ||
				step.Verdict != "at-call" || step.Reason != "RULE_AT_CALL" || step.Code != "BLOCK_INDEX_OWED" {
				t.Errorf("readable parent's owed index: %+v, want at-call RULE_AT_CALL BLOCK_INDEX_OWED", visible)
			}
			for _, caller := range []apitest.CredentialClass{hidden, limited, lost} {
				answer := rig.Ask(t, caller, "dispatch_result", targets, row.body).Answer
				call := rig.Call.Serve(caller.Request(t, http.MethodPost,
					strings.ReplaceAll(row.route, "{key}", apitest.CapabilityTitled), row.body))
				if code, _ := testserver.RefusalOf(t, call); call.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
					t.Errorf("the %s caller's call of a hidden check: status=%d body=%s, want 400 UNKNOWN_CHECK", caller.Name, call.Code, call.Body)
				}
				apitest.RequireDeniedAsItsCall(t, row.name+" by "+caller.Name, answer, http.MethodPost, row.route, call)
			}
		})
	}
}

func resultIndexUploadHandler(t *testing.T, twin *testserver.BrokerTokenRig, caller apitest.CredentialClass) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signed := caller.Request(t, r.Method, r.URL.RequestURI(), nil)
		for _, cookie := range signed.Cookies() {
			r.AddCookie(cookie)
		}
		r.Header.Set("Origin", apitest.TestServerURL)
		twin.Handler.ServeHTTP(w, r)
	})
}

type resultRetryClock struct {
	*clocktest.Fake
	waits chan time.Duration
}

func newResultRetryClock() *resultRetryClock {
	return &resultRetryClock{Fake: clocktest.New(time.Time{}), waits: make(chan time.Duration)}
}

func (c *resultRetryClock) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx.Value(heldCheckReadKey{}) != nil {
		select {
		case c.waits <- delay:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Fake.Sleep(ctx, delay)
}

func (c *resultRetryClock) awaitWait(t *testing.T, done <-chan *httptest.ResponseRecorder) time.Time {
	t.Helper()
	select {
	case duration := <-c.waits:
		if duration != time.Second {
			t.Fatalf("the request waited %s, want one second", duration)
		}
		at := c.Now().Add(time.Second)
		c.AwaitArmedAt(t, "the result's index retry", at)
		return at
	case response := <-done:
		t.Fatalf("the result answered without waiting for its index: status=%d body=%s", response.Code, response.Body)
	case <-testwait.Context(t).Done():
		t.Fatal("the result neither waited for its index nor answered")
	}
	return time.Time{}
}

type heldResultVersionRead struct {
	armed    atomic.Bool
	held     chan struct{}
	release  chan struct{}
	contains string
}

func (h *heldResultVersionRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	matches := strings.Contains(data.SQL, "from artifact_versions") && strings.Contains(data.SQL, "max(")
	if h.contains != "" {
		matches = strings.Contains(data.SQL, h.contains)
	}
	if ctx.Value(heldCheckReadKey{}) != nil && matches && h.armed.CompareAndSwap(true, false) {
		close(h.held)
		_ = awaitCheckGate(h.release, ctx.Done())
	}
	return ctx
}

func (*heldResultVersionRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAResultPinCanNameCurrentWordsAcrossADeferredIndexPass(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Check words indexed in one pass", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	large := siblingChecksReworded + "\n" + strings.Repeat("- A list item.\n", blockBound)
	apitest.UploadDocument(t, handler, owner, "verification.md", large)
	apitest.UploadDocument(t, handler, owner, "verification.md", large+"\nOnly the document changed here.\n")
	apitest.UploadDocument(t, handler, owner, "verification.md", large+"\nAnother edit outside the check.\n")
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	stale := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, apitest.ResultBody(stale, "pass", apitest.HeadCommit, nil), "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
			t.Errorf("%s before reconciliation: status=%d body=%s, want 400 UNKNOWN_CHECK", path, response.Code, response.Body)
		}
	}
	current := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v4"
	for _, named := range []string{current, "k1"} {
		for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
			request := apitest.NewDispatchRequest(t, http.MethodPost, path, apitest.ResultBody(named, "pass", apitest.HeadCommit, nil), "alice").
				WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
			done := apitest.StartResultRequest(handler, request)
			clock.Set(clock.awaitWait(t, done))
			response := testwait.Receive(t, "the refused result with an owed index", done)
			if code, message := testserver.RefusalOf(t, response); response.Code != http.StatusConflict || code != "BLOCK_INDEX_OWED" || !strings.Contains(message, current) {
				t.Errorf("%s of %s before reconciliation: status=%d body=%s, want 409 BLOCK_INDEX_OWED naming %s", path, named, response.Code, response.Body, current)
			}
		}
	}
	preview := func(named string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", apitest.ResultBody(named, "pass", apitest.HeadCommit, nil), "alice")
	}
	if response := preview("k3"); response.Code != http.StatusOK {
		t.Errorf("preview the unchanged check k3 before reconciliation: status=%d body=%s, want 200", response.Code, response.Body)
	}
	if response := preview("k9"); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "UNKNOWN_CHECK") {
		t.Errorf("preview k9, which no version holds, before reconciliation: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("pins before reconciliation: %d result rows (%v), want none", rows, err)
	}
	testserver.ReconcileBlockIndexPass(t, deps)
	apitest.RequireIndexedAt(t, database, document, 4)

	for _, pin := range []int{2, 3, 4} {
		ref := fmt.Sprintf("dispatch://%s/artifact/verification-md#b-k1@v%d", issue.Key, pin)
		response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/results", apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil), "alice")
		if response.Code != http.StatusCreated {
			t.Errorf("write %s: status=%d body=%s, want 201", ref, response.Code, response.Body)
			continue
		}
		if got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.CheckVersion; got != 2 {
			t.Errorf("result of %s: check_version=%d, want 2", ref, got)
		}
	}
	retyped := ":::requirement{#k1}\nA requirement now holds this ID.\n:::\n\n" + strings.Repeat("- A list item.\n", blockBound)
	apitest.UploadDocument(t, handler, owner, "verification.md", retyped)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v5"
	response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil), "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Errorf("preview a requirement before the index catches up: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
	}
}

// postResult moves the clock on where the request waits for an owed index, which it does once at most.
func postResult(t *testing.T, handler http.Handler, clock *resultRetryClock, issue, login, named string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		apitest.ResultBody(named, "pass", apitest.HeadCommit, nil), login).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := apitest.StartResultRequest(handler, request)
	select {
	case <-clock.waits:
		at := clock.Now().Add(time.Second)
		clock.AwaitArmedAt(t, "the result's index retry", at)
		clock.Set(at)
		return testwait.Receive(t, "the result after its retry", done)
	case response := <-done:
		return response
	case <-testwait.Context(t).Done():
	}
	t.Fatalf("the result of %q neither waited for its index nor answered", named)
	return nil
}

// A check that an edit reworded or added takes no result until the block index holds it, and a check whose ID an owed
// document adds is not taken for the check of another issue. Each other check answers at once.
func TestAResultWithoutAVersionWhileAnIndexIsOwed(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
	parent := apitest.CreateInteractionIssue(t, handler, "RESP", "The parent", "A spec\n")
	child := apitest.CreatedIssue(t, "the child", apitest.CreateIssueUnder(t, handler, "RESP", "The child", parent.Key, map[string]any{"spec": "A spec\n"}))
	check := func(id, words string) string { return fmt.Sprintf(":::check{#%s}\n%s\n:::\n\n", id, words) }
	verification := func(issue, text string) string {
		return apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", text).Artifact.ID
	}
	ofParent := verification(parent.Key, check("both", "The parent's check.")+check("above", "Only the parent has this check."))
	ofChild := verification(child.Key, check("reworded", "The old words.")+check("steady", "The same words.")+check("removed", "The check that goes."))

	post := func(named string) (code string, recorded apitest.RecordedResult) {
		t.Helper()
		response := postResult(t, handler, clock, child.Key, "alice", named)
		if response.Code == http.StatusCreated {
			return "", apitest.DecodeBody[apitest.RecordedResult](t, response)
		}
		code, _ = testserver.RefusalOf(t, response)
		return code, recorded
	}
	results := func() int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results`).Scan(&rows); err != nil {
			t.Fatalf("count the results: %v", err)
		}
		return rows
	}
	type answer struct {
		code, issue string
		version     int
	}
	owed, unknown, ambiguous := answer{code: "BLOCK_INDEX_OWED"}, answer{code: "UNKNOWN_CHECK"}, answer{code: "CHECK_AMBIGUOUS"}
	type row struct {
		check         string
		during, after answer
	}
	leaves := func(edited, document string, ops []map[string]any, rows []row) {
		t.Helper()
		ops = append(ops, map[string]any{"op": "insert", "after": "end", "markdown": strings.Repeat("A paragraph of its own.\n\n", blockBound+1)})
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{"ops": ops}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the edit of %s: status=%d body=%s, want 200", edited, response.Code, response.Body)
		}
		if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
			t.Fatalf("block index of %s stands at v%d, want it owed", edited, *indexed)
		}
		answers := func(when string, want func(row) answer) {
			t.Helper()
			for _, row := range rows {
				before := results()
				code, recorded := post(row.check)
				got := answer{code, recorded.Result.CheckIssueKey, recorded.Result.CheckVersion}
				if want := want(row); got != want {
					t.Errorf("%s %s, a result of %q answers %+v, want %+v", when, edited, row.check, got, want)
				}
				stored := results() - before
				if code == "" && stored != 1 || code != "" && stored != 0 {
					t.Errorf("%s %s, a result of %q answers %+v and stores %d results", when, edited, row.check, got, stored)
				}
			}
		}
		answers("before the pass over", func(row row) answer { return row.during })
		testserver.ReconcileBlockIndexPass(t, deps)
		apitest.RequireIndexedAt(t, database, document, 2)
		answers("after the pass over", func(row row) answer { return row.after })
	}
	taken := func(issue string, version int) answer { return answer{issue: issue, version: version} }

	leaves("the child's checks", ofChild, []map[string]any{
		{"op": "replace", "find": "The old words.", "with": "The new words."},
		{"op": "delete", "block": "removed"},
		{"op": "insert", "after": "block:reworded", "markdown": check("added", "The new check.") + check("both", "The child's check.")},
	}, []row{
		{"reworded", owed, taken(child.Key, 2)},
		{"added", owed, taken(child.Key, 2)},
		{"both", owed, ambiguous},
		{"removed", unknown, unknown},
		{"mistyped", unknown, unknown},
		{"steady", taken(child.Key, 1), taken(child.Key, 1)},
		{"above", taken(parent.Key, 1), taken(parent.Key, 1)},
	})
	leaves("the parent's checks", ofParent, []map[string]any{
		{"op": "insert", "after": "block:above", "markdown": check("steady", "The parent's check with the ID of its child's.")},
	}, []row{
		{"steady", owed, ambiguous},
		{"added", taken(child.Key, 2), taken(child.Key, 2)},
		{"above", taken(parent.Key, 1), taken(parent.Key, 1)},
	})
}

func TestAResultPinStillMatchesAfterOnlyTheChecksBranchesChange(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESP", "Branches changed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "verification.md", siblingChecks)
	apitest.UploadDocument(t, handler, owner, "verification.md",
		strings.Replace(siblingChecks, `surface="cli"`, `surface="cli"`+wordsMovedBranch, 1))
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/results", apitest.ResultBody(ref, "pass", apitest.HeadCommit, nil), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after a branch-only edit: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
}
