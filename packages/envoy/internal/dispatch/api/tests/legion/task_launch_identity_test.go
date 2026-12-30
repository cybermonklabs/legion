//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A launch an earlier release confirmed, or one GitHub did not answer, holds no GitHub IDs. Its report
// is confirmed later from Dispatch's attributed observation of the launch's own pull request or from
// GitHub, and the IDs are then recorded on the launch. A conflicting identity is refused with its
// reason, and only an identity nobody can read is left pending for retry.
func TestAReportConfirmsTheIdentityItsLaunchDidNotRecord(t *testing.T) {
	t.Parallel()
	const renamedRepo, otherPullNumber, missingPullNumber = "acme/widgets-renamed", apitest.SettlementPull + 1, apitest.SettlementPull + 29
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	otherRepositoryID := repositoryID + 1
	otherPullID := apitest.TestPullID(otherRepositoryID, apitest.SettlementPull)
	type identity struct{ repository, pull int64 }
	for _, tc := range []struct {
		name string
		// olderRelease strips the IDs a launch recorded, as the placement an earlier release wrote.
		olderRelease bool
		// launchOutage makes GitHub fail while the launch confirms; GitHub answers again before the report.
		launchOutage bool
		// unobserved keeps the head row without IDs, as the rows an earlier release wrote.
		unobserved bool
		// observedLater gives the head row its IDs after a first report found none anywhere.
		observedLater bool
		// githubDown keeps GitHub failing for every report.
		githubDown bool
		renamed    bool
		// githubOther makes GitHub name a different repository and pull at the launch's name.
		githubOther bool
		// unattributed keeps the head row's IDs but marks its attribution incomplete.
		unattributed bool
		// pullIDOnly leaves the launch a pull ID without its repository ID.
		pullIDOnly bool
		// twoSpellings adds a second row of the pull under another spelling of the repository.
		twoSpellings bool
		// replacedRow gives the launch's pull row the IDs of a new repository's pull, unattributed.
		replacedRow bool
		// renamedRow adds an attributed row of the pull, with its IDs, under the repository's new name.
		renamedRow bool
		// ambiguousHeld adds another attributed pull of the issue under the launch's name, with another repository's ID.
		ambiguousHeld bool
		// forkParent adds the fork parent's same-numbered pull, read through the launch's repository.
		forkParent bool
		// pullMissing makes GitHub answer 404 for the launch's own pull at the report.
		pullMissing bool
		// concurrent records this identity on the launch while the report reads GitHub.
		concurrent *identity
		supplied   *report.ResultPullRequest
		wantStatus int
		wantCode   string
		wantReason string
		// wantLaunch is the identity the launch holds after the report.
		wantLaunch identity
		// wantReceipt is the receipt's identity, where it is not the launch's own pull.
		wantReceipt *identity
		// wantChecked is whether the receipt's IDs were already attributed to the issue.
		wantChecked, wantDelivered bool
	}{
		{name: "an earlier release's launch, confirmed by the attributed observation", olderRelease: true, unobserved: true, observedLater: true, githubDown: true,
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true, wantDelivered: true},
		{name: "an earlier release's launch waits for a held repository ID, then GitHub confirms", olderRelease: true, unobserved: true, observedLater: true,
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true, wantDelivered: true},
		{name: "an earlier release's launch in a repository renamed since", olderRelease: true, renamed: true,
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true},
		{name: "a launch GitHub did not answer waits for a held repository ID", launchOutage: true, unobserved: true, observedLater: true,
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true, wantDelivered: true},
		{name: "nobody can read the identity", olderRelease: true, unobserved: true, githubDown: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "holds no repository ID for acme/widgets"},
		{name: "a name reused before the first report binds nothing without a held repository ID", olderRelease: true, unobserved: true, githubOther: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "/webhook/github"},
		{name: "the attributed observation and GitHub disagree", olderRelease: true, githubOther: true,
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "name different pull requests"},
		{name: "another writer records the same identity during the read", olderRelease: true, concurrent: &identity{repositoryID, pullID},
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true},
		{name: "another writer records a different identity during the read", olderRelease: true, concurrent: &identity{otherRepositoryID, otherPullID},
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "GitHub names IDs that differ", wantLaunch: identity{otherRepositoryID, otherPullID}},
		{name: "supplied IDs that differ from the launch's", supplied: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: otherRepositoryID, PullID: otherPullID},
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "differ from the IDs its launch recorded", wantLaunch: identity{repositoryID, pullID}},
		{name: "a partial supplied identity", olderRelease: true, supplied: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID},
			wantStatus: http.StatusBadRequest, wantCode: "RUN_REPORT_INPUT", wantReason: "supplied together"},
		{name: "an unattributed observation holds no repository ID", olderRelease: true, unattributed: true, githubOther: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "holds no repository ID for acme/widgets"},
		{name: "a fork parent's pull read through the launch's repository is not its observation", olderRelease: true, forkParent: true,
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true},
		{name: "a launch's own pull GitHub answers 404 for, while Dispatch holds it, waits", pullMissing: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "GitHub did not answer with both IDs",
			wantLaunch: identity{repositoryID, pullID}},
		{name: "supplied IDs of a new repository at the name, against Dispatch's observation", olderRelease: true, githubOther: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: otherRepositoryID, PullID: otherPullID},
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "differ from Dispatch's observation of the pull request"},
		{name: "another pull of a new repository at the name, against the launch's own pull", olderRelease: true, githubOther: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: otherPullNumber},
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "different repository from the one Dispatch holds"},
		{name: "another pull of the launch's repository", olderRelease: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: otherPullNumber},
			wantLaunch: identity{repositoryID, 0}, wantReceipt: &identity{repositoryID, apitest.TestPullID(repositoryID, otherPullNumber)}},
		{name: "supplied IDs of another repository, against the held repository ID", olderRelease: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: otherPullNumber, RepositoryID: otherRepositoryID, PullID: apitest.TestPullID(otherRepositoryID, otherPullNumber)},
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "differs from the one Dispatch holds"},
		{name: "two spellings of the observation, then a new repository at the name", olderRelease: true, twoSpellings: true, githubOther: true,
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "name different pull requests"},
		{name: "a new repository's webhook replaced the launch's pull row", olderRelease: true, replacedRow: true, githubOther: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "holds no repository ID for acme/widgets"},
		{name: "GitHub answers that the pull request does not exist", olderRelease: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: missingPullNumber},
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "does not exist"},
		{name: "an earlier release's launch whose own pull GitHub answers 404 for, while Dispatch holds it, waits", olderRelease: true, pullMissing: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "GitHub answers that the pull request does not exist"},
		{name: "a renamed repository's launch with no held ID waits, though Dispatch holds the pull under the new name", olderRelease: true, unobserved: true,
			renamed: true, renamedRow: true,
			wantStatus: http.StatusServiceUnavailable, wantCode: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", wantReason: "After a rename"},
		{name: "a renamed repository's launch waits, then the old name's attributed row with its IDs binds it once", olderRelease: true, unobserved: true,
			renamed: true, renamedRow: true, observedLater: true,
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true, wantDelivered: true},
		{name: "two held repository IDs for the launch's name bind nothing", olderRelease: true, ambiguousHeld: true,
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "holds different repository IDs"},
		{name: "supplied IDs of a launch that recorded none are recorded on it", olderRelease: true,
			supplied:   &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, RepositoryID: repositoryID, PullID: pullID},
			wantLaunch: identity{repositoryID, pullID}, wantChecked: true},
		{name: "a launch with a pull ID and no repository ID", olderRelease: true, pullIDOnly: true,
			wantStatus: http.StatusConflict, wantCode: "RUN_REPORT_CONFLICT", wantReason: "pull ID without its repository ID", wantLaunch: identity{0, pullID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
			apitest.SeedExec(t, f.Database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, apitest.SettlementRepo)
			repoPath := "/repos/" + apitest.SettlementRepo
			pullPath := fmt.Sprintf("%s/pulls/%d", repoPath, apitest.SettlementPull)
			var githubDown atomic.Bool
			var reads atomic.Int32
			githubDown.Store(tc.launchOutage)
			f.Github.Answer(http.MethodGet, repoPath, func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				switch {
				case githubDown.Load():
					w.WriteHeader(http.StatusServiceUnavailable)
				// A renamed repository's rows stay under the old name (reconcile.go); GitHub redirects the old name.
				case tc.renamed && !tc.githubOther:
					http.Redirect(w, r, githubtest.URL(r, "/repos/"+renamedRepo), http.StatusMovedPermanently)
				case tc.githubOther:
					routing.WriteJSON(w, http.StatusOK, map[string]any{"id": otherRepositoryID, "full_name": apitest.SettlementRepo, "default_branch": "main"})
				default:
					routing.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": apitest.SettlementRepo, "default_branch": "main"})
				}
			})
			f.Github.Answer(http.MethodGet, "/repos/"+renamedRepo, func(w http.ResponseWriter, _ *http.Request) {
				routing.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": renamedRepo, "default_branch": "main"})
			})
			var concurrentWrites atomic.Int32
			var concurrentFor atomic.Value
			f.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if githubDown.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if run, _ := concurrentFor.Load().(string); tc.pullMissing && run != "" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if tc.renamed && !tc.githubOther {
					http.Redirect(w, r, githubtest.URL(r, fmt.Sprintf("/repos/%s/pulls/%d", renamedRepo, apitest.SettlementPull)), http.StatusMovedPermanently)
					return
				}
				if run, _ := concurrentFor.Load().(string); tc.concurrent != nil && run != "" && concurrentWrites.Add(1) == 1 {
					if _, err := f.Database.Pool.Exec(r.Context(), `update workflow_run_launches
						set placement = placement || jsonb_build_object('repository_id', $3::bigint, 'pull_id', $4::bigint)
						where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, run, tc.concurrent.repository, tc.concurrent.pull); err != nil {
						t.Errorf("another writer records the launch's identity during the read: %v", err)
					}
				}
				repository, pull := repositoryID, pullID
				if tc.githubOther {
					repository, pull = otherRepositoryID, otherPullID
				}
				routing.WriteJSON(w, http.StatusOK, map[string]any{"id": pull, "number": apitest.SettlementPull,
					"base": map[string]any{"repo": map[string]any{"id": repository, "full_name": apitest.SettlementRepo}}})
			})
			f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", renamedRepo, apitest.SettlementPull), func(w http.ResponseWriter, _ *http.Request) {
				routing.WriteJSON(w, http.StatusOK, map[string]any{"id": pullID, "number": apitest.SettlementPull,
					"base": map[string]any{"repo": map[string]any{"id": repositoryID, "full_name": renamedRepo}}})
			})
			f.Github.Answer(http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, otherPullNumber), func(w http.ResponseWriter, _ *http.Request) {
				repository := repositoryID
				if tc.githubOther {
					repository = otherRepositoryID
				}
				routing.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TestPullID(repository, otherPullNumber), "number": otherPullNumber,
					"base": map[string]any{"repo": map[string]any{"id": repository, "full_name": apitest.SettlementRepo}}})
			})

			launched := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-0123456789abcdef")
			binding := f.ConfirmAt(t, launched, worker, apitest.TaskWorkflowHead)
			launchIdentity := func() (report.Placement, identity) {
				t.Helper()
				var placement report.Placement
				if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
					where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, launched).Scan(&placement); err != nil {
					t.Fatalf("read the launch placement: %v", err)
				}
				return placement, identity{placement.RepositoryID, placement.PullID}
			}
			if _, got := launchIdentity(); tc.launchOutage && got != (identity{}) {
				t.Fatalf("a launch GitHub did not answer recorded %+v, want no IDs", got)
			}
			if tc.olderRelease {
				apitest.SeedExec(t, f.Database, "an earlier release wrote the placement without IDs", `update workflow_run_launches
					set placement = placement - 'repository_id' - 'pull_id' where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, launched)
			}
			if tc.renamedRow {
				apitest.SeedExec(t, f.Database, "GitHub's events after the rename recorded the pull under the new name", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id)
					select $3, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id
					from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, renamedRepo)
			}
			if tc.unobserved {
				apitest.SeedExec(t, f.Database, "an earlier release observed the pull without IDs", `update pull_request_heads
					set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.unattributed {
				apitest.SeedExec(t, f.Database, "Dispatch holds the pull's IDs without a complete attribution", `update pull_request_heads
					set attribution_complete = false where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.pullIDOnly {
				apitest.SeedExec(t, f.Database, "a placement holds a pull ID without its repository ID", `update workflow_run_launches
					set placement = placement || jsonb_build_object('pull_id', $3::bigint) where issue_key = $1 and run_id = $2 and launch = 1`,
					f.Issue.Key, launched, pullID)
			}
			if tc.forkParent {
				apitest.SeedExec(t, f.Database, "the fork parent's pull, learned through the launch's repository", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id, read_via)
					select 'upstream/widgets', number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, $3, $4, repo
					from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, otherRepositoryID, otherPullID)
			}
			if tc.ambiguousHeld {
				apitest.SeedExec(t, f.Database, "the issue's attributed pull of another repository at the same name", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id)
					select repo, $3, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, $4, $5
					from pull_request_heads where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull, otherPullNumber, otherRepositoryID, apitest.TestPullID(otherRepositoryID, otherPullNumber))
			}
			if tc.twoSpellings {
				apitest.SeedExec(t, f.Database, "a legacy row holds the pull under another spelling of the repository", `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id)
					select upper(repo), number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, pull_repository_id, pull_request_id
					from pull_request_heads where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.replacedRow {
				apitest.SeedExec(t, f.Database, "a new repository's webhook replaced the pull's row with its own IDs", `update pull_request_heads
					set pull_repository_id = $3, pull_request_id = $4, attribution_complete = false where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull, otherRepositoryID, otherPullID)
			}
			githubDown.Store(tc.githubDown)
			concurrentFor.Store(launched)
			facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}", PullRequest: tc.supplied}
			noReceipt := func(what string) {
				t.Helper()
				if apitest.TaskAttemptIn(t, f.Workflow(t), launched).Report != nil {
					t.Fatalf("%s left a receipt", what)
				}
			}
			if tc.observedLater {
				apitest.RequireRefused(t, f.Submit(t, launched, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				noReceipt("a report nobody could confirm")
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("c", 40))
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.wantStatus != 0 {
				response := f.Submit(t, launched, binding, worker, facts)
				apitest.RequireRefused(t, response, tc.wantStatus, tc.wantCode)
				if !strings.Contains(response.Body.String(), tc.wantReason) {
					t.Errorf("refusal %s does not say %q", response.Body.String(), tc.wantReason)
				}
				noReceipt("a refused identity")
				if placement, got := launchIdentity(); got != tc.wantLaunch || placement.Repository != apitest.SettlementRepo || placement.PullRequest != apitest.SettlementPull {
					t.Fatalf("after the refusal the launch holds %+v, want %s#%d with %+v", placement, apitest.SettlementRepo, apitest.SettlementPull, tc.wantLaunch)
				}
				return
			}
			receipt := f.ReportFor(t, launched, binding, worker, facts)
			placement, got := launchIdentity()
			if got != tc.wantLaunch || placement.Repository != apitest.SettlementRepo || placement.PullRequest != apitest.SettlementPull || placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("the launch holds %+v, want its original %s#%d at %s with %+v", placement, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, tc.wantLaunch)
			}
			var checked bool
			var savedRepository, savedPull int64
			if err := f.Database.Pool.QueryRow(t.Context(), `select pull_identity_checked, coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
				from workflow_run_reports where id = $1`, receipt.ID).Scan(&checked, &savedRepository, &savedPull); err != nil {
				t.Fatal(err)
			}
			wantReceipt := identity{repositoryID, pullID}
			if tc.wantReceipt != nil {
				wantReceipt = *tc.wantReceipt
			}
			if checked != tc.wantChecked || (identity{savedRepository, savedPull}) != wantReceipt {
				t.Fatalf("receipt identity = (%d, %d) checked %t, want %+v checked %t",
					savedRepository, savedPull, checked, wantReceipt, tc.wantChecked)
			}
			if delivered := apitest.TaskAttemptIn(t, f.Workflow(t), launched).Delivered; delivered != tc.wantDelivered {
				t.Fatalf("source delivered = %t, want %t", delivered, tc.wantDelivered)
			}
			githubDown.Store(true)
			before := reads.Load()
			if replay := f.ReportFor(t, launched, binding, worker, facts); !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("the repeated report returned %+v, want the original receipt %+v", replay, receipt)
			}
			if reads.Load() != before {
				t.Fatal("the repeated report read GitHub")
			}
		})
	}
}

// A launch that recorded no repository gives a name-only pull request nothing to confirm it against,
// so the report must send the pull request's IDs.
func TestAReportOfALaunchWithoutARepositorySendsItsPullIDs(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	f.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull)
	f.SetPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true})
	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-0123456789abcdef")
	binding := f.Confirm(t, attempt, f.Team, worker)
	facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}}
	response := f.Submit(t, attempt, binding, worker, facts)
	apitest.RequireRefused(t, response, http.StatusBadRequest, "RUN_REPORT_INPUT")
	if !strings.Contains(response.Body.String(), "must carry its repository_id and pull_id") {
		t.Errorf("refusal %s does not name the missing IDs", response.Body.String())
	}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	for _, tc := range []struct {
		name                 string
		repositoryID, pullID any
		code                 string
	}{
		{"zero repository ID", 0, pullID, "RUN_REPORT_INPUT"},
		{"zero pull ID", repositoryID, 0, "RUN_REPORT_INPUT"},
		{"string repository ID", fmt.Sprint(repositoryID), pullID, "INVALID_JSON"},
		{"string pull ID", repositoryID, fmt.Sprint(pullID), "INVALID_JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := f.ReportRequest(t, attempt, worker, map[string]any{
				"launch": 1, "binding_id": binding, "summary": facts.Summary, "commit": facts.Commit, "body": facts.Body,
				"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull,
					"repository_id": tc.repositoryID, "pull_id": tc.pullID},
			}, uuid.NewString())
			apitest.RequireRefused(t, f.Serve(request), http.StatusBadRequest, tc.code)
		})
	}
	if apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Report != nil {
		t.Fatal("a report without both positive integer IDs left a receipt")
	}
	facts.PullRequest.RepositoryID, facts.PullRequest.PullID = repositoryID, pullID
	receipt := f.ReportFor(t, attempt, binding, worker, facts)
	other := f.Worker(t, "session-fedcba9876543210")
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, other, facts), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	if replay := f.ReportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("the original worker's retry returned %+v, want %+v", replay, receipt)
	}
	var savedRepository, savedPull int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
		from workflow_run_reports where id = $1`, receipt.ID).Scan(&savedRepository, &savedPull); err != nil {
		t.Fatal(err)
	}
	if savedRepository != repositoryID || savedPull != pullID {
		t.Fatalf("receipt IDs = (%d, %d), want (%d, %d)", savedRepository, savedPull, repositoryID, pullID)
	}
}
