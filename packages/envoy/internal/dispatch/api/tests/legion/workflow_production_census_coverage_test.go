//go:build testhooks

package legion_test

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const otherProductionCoverageRepo = "acme/production-side"

type productionCoverageDelivery struct {
	name, repo, head, merge, build string
	pull                           int
}

func (d productionCoverageDelivery) pending(check string) issuekit.IssueCloseCheckDelivery {
	return issuekit.IssueCloseCheckDelivery{Check: check, Repository: d.repo, PullRequest: d.pull, MergeCommit: d.merge}
}

func TestProductionCheckCoverageFollowsEachProtectedDelivery(t *testing.T) {
	for _, first := range []int{0, 1} {
		t.Run([]string{"shared_id_b_missing", "shared_id_a_missing"}[first], func(t *testing.T) {
			t.Parallel()
			rig := newProductionCoverageRig(t, ownCheckAfterMerge, true, first)
			a, b := rig.deliveries[first], rig.deliveries[1-first]
			rig.requirePending(t, a.pending("k1"), b.pending("k1"))
			rig.recordPass(t, "k1", a.repo, a.head)
			rig.requirePending(t, a.pending("k1"), b.pending("k1"))
			rig.recordPass(t, "k1", a.repo, a.build)
			rig.requirePending(t, b.pending("k1"))
			rig.recordPass(t, "k1", b.repo, b.head)
			rig.requirePending(t, b.pending("k1"))
			rig.recordPass(t, "k1", b.repo, b.build)
			rig.requireClose(t)
		})
	}

	t.Run("same_repository_ancestor", func(t *testing.T) {
		t.Parallel()
		rig := newProductionCoverageRig(t, ownCheckAfterMerge, false, 0)
		a, b := rig.deliveries[0], rig.deliveries[1]
		rig.requirePending(t, a.pending("k1"), b.pending("k1"))
		rig.recordPass(t, "k1", a.repo, a.merge)
		rig.requirePending(t, b.pending("k1"))
		rig.recordPass(t, "k1", b.repo, b.merge)
		rig.requireClose(t)
	})

	t.Run("joint_merge_alone_covers_both", func(t *testing.T) {
		t.Parallel()
		rig := newProductionCoverageRig(t, ownCheckAfterMerge, false, 0)
		a, b := rig.deliveries[0], rig.deliveries[1]
		rig.requirePending(t, a.pending("k1"), b.pending("k1"))
		rig.recordJointPass(t, "k1", b.merge)
		rig.requireClose(t)
	})

	t.Run("unrelated_branch", func(t *testing.T) {
		t.Parallel()
		rig := newProductionCoverageRig(t, ownCheckAfterMerge, false, 0)
		a, b := rig.deliveries[0], rig.deliveries[1]
		rig.recordPass(t, "k1", a.repo, rig.unrelated)
		rig.requirePending(t, a.pending("k1"), b.pending("k1"))
		rig.recordJointPass(t, "k1", b.build)
		rig.requireClose(t)
	})

	t.Run("unknown_ancestry", func(t *testing.T) {
		t.Parallel()
		rig := newProductionCoverageRig(t, ownCheckAfterMerge, false, 0)
		a, b := rig.deliveries[0], rig.deliveries[1]
		var unread atomic.Int32
		rig.Github.Answer(http.MethodGet, "/repos/"+b.repo+"/compare/"+b.build+"..."+a.merge, func(w http.ResponseWriter, _ *http.Request) {
			unread.Add(1)
			core.WriteJSON(w, http.StatusBadGateway, map[string]string{"message": "Comparison unavailable"})
		})
		rig.recordPass(t, "k1", b.repo, b.build)
		rig.requirePending(t, a.pending("k1"))
		if unread.Load() == 0 {
			t.Fatal("Dispatch never requested the comparison whose ancestry was unknown")
		}
		rig.recordJointPass(t, "k1", b.merge)
		rig.requireClose(t)
	})

	const separateChecks = `:::check{#verify-a when="after_merge"}
The A component passes on the integrated build.
:::

:::check{#verify-b when="after_merge"}
The B component passes on the integrated build.
:::
`
	for _, first := range []int{0, 1} {
		t.Run([]string{"separate_checks_b_last", "separate_checks_a_last"}[first], func(t *testing.T) {
			t.Parallel()
			rig := newProductionCoverageRig(t, separateChecks, false, 0)
			a, b := rig.deliveries[0], rig.deliveries[1]
			checks := [2]string{"verify-a", "verify-b"}
			firstCheck, missing := checks[first], checks[1-first]
			rig.requirePending(t, a.pending(firstCheck), b.pending(firstCheck), a.pending(missing), b.pending(missing))
			rig.recordJointPass(t, firstCheck, b.build)
			rig.requirePending(t, a.pending(missing), b.pending(missing))
			rig.recordJointPass(t, missing, b.build)
			rig.requireClose(t)
		})
	}

	t.Run("live_deploy_only_its_repository", func(t *testing.T) {
		t.Parallel()
		rig := newProductionCoverageRig(t, testserver.LiveDeployCheck("renderer"), true, 0)
		a := rig.deliveries[0]
		rig.requirePending(t, a.pending("live"))
		apitest.WantStatus(t, "record the repository's live deployment", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/deploys",
			map[string]any{"repo": a.repo, "program": "renderer", "commit": a.build}, "alice"), http.StatusCreated)
		rig.requirePending(t, a.pending("live"))
		rig.recordPass(t, "live", a.repo, a.build)
		rig.requireClose(t)
	})
}

func TestLiveDeploymentPassUsesTheScopeOfItsCases(t *testing.T) {
	rig := newProductionCoverageRig(t, testserver.LiveDeployCheck("renderer"), false, 0)
	a, b := rig.deliveries[0], rig.deliveries[1]
	apitest.WantStatus(t, "record the joint repository's live deployment", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/deploys",
		map[string]any{"repo": b.repo, "program": "renderer", "commit": b.build}, "alice"), http.StatusCreated)
	written := sendDeliveryPass(t, rig, "v2", rig.approvedCheck("live"), b.build,
		[]map[string]any{jointDeliverySubject(b)}, []map[string]any{jointDeliveryCase(t, rig, b, b.build)})
	apitest.WantStatus(t, "record the live pass scoped to B", written, http.StatusCreated)
	rig.requirePending(t, a.pending("live"))
	rig.recordJointPass(t, "live", b.build)
	rig.requireClose(t)
}

type productionCoverageRig struct {
	testserver.TaskSettlementFixture
	close        testserver.CloseRig
	architect    testserver.TourCaller
	verification string
	deliveries   [2]productionCoverageDelivery
	unrelated    string
	origin       productionCoverageOrigin
	work         string
}

func newProductionCoverageRig(t *testing.T, checks string, separateRepositories bool, first int) productionCoverageRig {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	closeRig := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	architect := f.Worker(t, "session-coverage-architect")
	testserver.HoldRole(t, f.Handler, f.Issue.Key, "architect", architect.Token)
	origin, work, base := newProductionCoverageOrigin(t, "primary repository")
	a := newProductionCoverageDelivery(t, origin, work, apitest.SettlementRepo, base, "a", apitest.SettlementPull)
	bRepo, bOrigin, bWork, bBase := a.repo, origin, work, a.merge
	if separateRepositories {
		bRepo = otherProductionCoverageRepo
		bOrigin, bWork, bBase = newProductionCoverageOrigin(t, "side repository")
	}
	b := newProductionCoverageDelivery(t, bOrigin, bWork, bRepo, bBase, "b", apitest.SettlementPull+1)
	unrelated := origin.Commit(t, work, base, "unrelated branch", map[string]string{"unrelated.txt": "side work"})
	for _, delivery := range []productionCoverageDelivery{a, b} {
		f.ServeTaskPullIdentity(delivery.repo, delivery.pull)
	}
	if separateRepositories {
		if slices.Contains(strings.Fields(origin.Git(t, work, "rev-list", "--all")), b.merge) ||
			slices.Contains(strings.Fields(bOrigin.Git(t, bWork, "rev-list", "--all")), a.merge) {
			t.Fatal("a repository unexpectedly holds the other repository's protected merge")
		}
		serveProductionCoverageGit(t, f, a.repo, origin, work, a.build, a.head, a.merge, unrelated)
		serveProductionCoverageGit(t, f, b.repo, bOrigin, bWork, b.build, b.head, b.merge)
		f.Github.Answer(http.MethodGet, "/repos/"+a.repo+"/commits/"+b.build, func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "No commit found for SHA: " + b.build})
		})
	} else {
		if origin.Git(t, work, "merge-base", a.merge, b.merge) != a.merge ||
			origin.Git(t, work, "merge-base", a.merge, b.build) != a.merge ||
			origin.Git(t, work, "merge-base", b.merge, b.build) != b.merge ||
			origin.Git(t, work, "merge-base", a.merge, unrelated) != base ||
			origin.Git(t, work, "merge-base", b.merge, unrelated) != base {
			t.Fatal("Git must prove the joint build contains both merges and the unrelated branch contains neither")
		}
		serveProductionCoverageGit(t, f, a.repo, origin, work, b.build, a.head, a.merge, b.head, b.merge, unrelated)
	}
	var tasks []map[string]any
	for _, d := range []productionCoverageDelivery{a, b} {
		work, review := "work-"+d.name, "review-"+d.name
		tasks = append(tasks, map[string]any{"id": work, "role": "implementer", "repository": d.repo},
			map[string]any{"id": review, "role": "reviewer", "repository": d.repo, "attests": []string{work}},
			map[string]any{"id": "merge-" + d.name, "role": "merger", "merge_of": work, "needs": []string{review}})
	}
	apitest.WantStatus(t, "select the two named merge tasks", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon,
		map[string]any{"source": "default", "generation": 1, "merge_mode": "explicit", "tasks": tasks}), http.StatusOK)
	bases := map[string]string{a.repo: base}
	if separateRepositories {
		bases[b.repo] = bBase
	}
	for repo, sha := range bases {
		apitest.SeedExec(t, f.Database, "record the default branch", `insert into merge_window_repositories
			(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`, repo, sha)
	}
	byName := [2]productionCoverageDelivery{a, b}
	for _, d := range []productionCoverageDelivery{byName[first], byName[1-first]} {
		landProductionCoverageDelivery(t, f, d)
	}
	if !separateRepositories {
		cases := fmt.Sprintf("\n\nJoint delivery case %s#%d example.com/delivery:TestProtected/a\n\nJoint delivery case %s#%d example.com/delivery:TestProtected/b\n:::\n",
			a.repo, a.pull, b.repo, b.pull)
		checks = strings.ReplaceAll(checks, "\n:::\n", cases)
	}
	verification := closeRig.Verification(t, checks)
	apitest.PublishGatedSteps(t, f.Handler, closeRig.Project, []string{model.GatedStepCriteria})
	apitest.ApproveVersion(t, f.Handler, verification, "alice", 1)
	t.Logf("protected deliveries: A %s#%d at %s, B %s#%d at %s", a.repo, a.pull, a.merge, b.repo, b.pull, b.merge)
	return productionCoverageRig{TaskSettlementFixture: f, close: closeRig, architect: architect, verification: verification,
		deliveries: byName, unrelated: unrelated, origin: origin, work: work}
}

type productionCoverageOrigin struct{ env []string }

func newProductionCoverageOrigin(t *testing.T, name string) (productionCoverageOrigin, string, string) {
	t.Helper()
	work := t.TempDir()
	fixtureDate := apitest.MergedHeadsAt.Format(time.RFC3339)
	origin := productionCoverageOrigin{env: []string{
		"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_DATE=" + fixtureDate, "GIT_COMMITTER_DATE=" + fixtureDate,
	}}
	origin.Git(t, work, "init", "--quiet", "--template=", "--object-format=sha1", "-b", "main")
	base := origin.Commit(t, work, "", name, nil)
	return origin, work, base
}

func (o productionCoverageOrigin) Git(t testing.TB, work string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.com"}, args...)...)
	cmd.Dir, cmd.Env = work, o.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (o productionCoverageOrigin) Commit(t *testing.T, work, parent, name string, files map[string]string) string {
	t.Helper()
	if parent != "" {
		o.Git(t, work, "switch", "--quiet", "--detach", parent)
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(work, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) != 0 {
		o.Git(t, work, "add", "--all")
	}
	o.Git(t, work, "commit", "--quiet", "--allow-empty", "-m", name)
	sha := o.Git(t, work, "rev-parse", "HEAD")
	o.Git(t, work, "update-ref", "refs/coverage/"+sha, sha)
	return sha
}

func newProductionCoverageDelivery(t *testing.T, origin productionCoverageOrigin, work, repo, base, name string, pull int) productionCoverageDelivery {
	t.Helper()
	files := map[string]string{name + ".txt": name}
	head := origin.Commit(t, work, base, "work "+name, files)
	merge := origin.Commit(t, work, base, "squash "+name, files)
	build := origin.Commit(t, work, merge, "build "+name, nil)
	if origin.Git(t, work, "merge-base", head, merge) != base || origin.Git(t, work, "merge-base", merge, build) != merge {
		t.Fatalf("Git did not separate the pre-delivery head and the build containing delivery %s", name)
	}
	return productionCoverageDelivery{name: name, repo: repo, head: head, merge: merge, build: build, pull: pull}
}

func serveProductionCoverageGit(t *testing.T, f testserver.TaskSettlementFixture, repo string, origin productionCoverageOrigin, work, main string, commits ...string) {
	t.Helper()
	prefix := "/repos/" + repo
	commits = append(commits, main)
	ancestors := make(map[string][]string, len(commits))
	for _, sha := range commits {
		ancestors[sha] = strings.Fields(origin.Git(t, work, "rev-list", sha))
		f.Github.Answer(http.MethodGet, prefix+"/commits/"+sha, func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, map[string]string{"sha": sha})
		})
		f.Github.Answer(http.MethodGet, prefix+"/commits/"+sha+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, []any{})
		})
	}
	for _, left := range append(slices.Clone(commits), "main") {
		leftSHA := left
		if left == "main" {
			leftSHA = main
		}
		for _, right := range commits {
			status := "diverged"
			switch {
			case leftSHA == right:
				status = "identical"
			case slices.Contains(ancestors[right], leftSHA):
				status = "ahead"
			case slices.Contains(ancestors[leftSHA], right):
				status = "behind"
			}
			f.Github.Answer(http.MethodGet, prefix+"/compare/"+left+"..."+right, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]string{"status": status})
			})
		}
	}
}

func landProductionCoverageDelivery(t *testing.T, f testserver.TaskSettlementFixture, d productionCoverageDelivery) {
	t.Helper()
	plan := productionCensusPlan{TaskSettlementFixture: f}
	delivery := productionCensusDelivery{suffix: d.name, repo: d.repo, number: d.pull, head: d.head, merge: d.merge}
	delivery.observe(t, plan, "open")
	delivery.land(t, plan, nil)
	workflow := f.Workflow(t)
	work := apitest.TaskSlotIn(t, workflow, "work-"+d.name)
	if row := apitest.TaskAttemptIn(t, workflow, work.Attempt); !row.Delivered {
		t.Fatalf("the named merge for %s did not deliver its original attempt at %s: %+v", d.name, d.merge, row)
	}
}

func (r productionCoverageRig) recordPass(t *testing.T, check, repository, commit string) {
	t.Helper()
	body := apitest.ResultBody(check, "pass", commit, nil)
	delete(body, "role")
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the architect's "+check+" pass",
		r.Call(t, http.MethodPost, "/results", r.architect, body), http.StatusCreated)).Result
	var storedRepo string
	if repo := apitest.StoredCommitRepo(t, r.Database, result); repo != nil {
		storedRepo = *repo
	}
	if result.ID == "" || result.CheckBlockID != check || result.CheckArtifactID != r.verification || result.CheckVersion != 1 ||
		result.CommitSHA != commit || result.Session != r.architect.Token || result.Role != "architect" || cmp.Or(storedRepo, apitest.SettlementRepo) != repository {
		t.Fatalf("stored pass = %+v (repository %q), want approved %s v1 on %s at %s from the architect", result, storedRepo, check, repository, commit)
	}
	t.Logf("recorded %s pass %s at %s %s", check, result.ID, repository, commit)
}

func (r productionCoverageRig) requirePending(t *testing.T, want ...issuekit.IssueCloseCheckDelivery) {
	t.Helper()
	close := r.close
	var subjects []string
	for _, pending := range want {
		subjects = append(subjects, fmt.Sprintf("%s for %s#%d at %s", pending.Check, pending.Repository, pending.PullRequest, pending.MergeCommit))
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, subjects...)
	state := close.CloseState(t, close.Daemon)
	closedEvents := close.Events(t, "issue.closed")
	if state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() || closedEvents != 0 {
		t.Fatalf("expected a check-blocked open issue and zero close events, got %+v and %d events", state, closedEvents)
	}
	checkOrder := func(a, b issuekit.IssueCloseCheckDelivery) int {
		return cmp.Or(strings.Compare(a.Check, b.Check), strings.Compare(a.Repository, b.Repository), cmp.Compare(a.PullRequest, b.PullRequest))
	}
	got := state.Blockers[0].Checks
	slices.SortFunc(got, checkOrder)
	slices.SortFunc(want, checkOrder)
	if !slices.Equal(got, want) {
		t.Fatalf("missing delivery checks = %+v, want %+v", got, want)
	}
	t.Logf("verified close stayed open for %v", subjects)
}

func (r productionCoverageRig) requireClose(t *testing.T) {
	t.Helper()
	if state := r.close.CloseState(t, r.Daemon); state.State != "open" || len(state.Blockers) != 0 || r.close.Events(t, "issue.closed") != 0 {
		t.Fatalf("ready for verified close must still be open with no blockers or close events: %+v", state)
	}
	requireVerifiedCloseOnce(t, r.close)
	state := r.close.CloseState(t, r.Daemon)
	mark := r.close.ClosedMark(t)
	if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseVerified ||
		mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil {
		t.Fatalf("the one close did not record verified disposition: state %+v, event %+v", state, mark)
	}
	t.Logf("Dispatch recorded one verified close for %s: %s", r.Issue.Key, *mark.RequestID)
}
