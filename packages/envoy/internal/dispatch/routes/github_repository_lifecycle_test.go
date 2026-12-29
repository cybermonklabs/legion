package routes

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

// sharedRepositoryRig is a rig whose Acme/Shared the outsider sees through PUBLIC, beside the private HIDDEN. The handler it
// returns answers from a GitHub that holds nothing in that repository.
func sharedRepositoryRig(t *testing.T) (*repositoryRig, http.Handler) {
	t.Helper()
	rig := newRepositoryRig(t)
	rig.project(t, "PUBLIC", "public")
	rig.project(t, "HIDDEN", "private", repositoryMember)
	rig.exec(t, `update projects set default_repo = 'acme/shared' where key = 'PUBLIC';`+
		repositoryIssue("PUBLIC", 1, "")+repositoryIssue("HIDDEN", 1, ""))
	return rig, rig.router(t, &repositoryGitHub{absent: true, installations: map[string]int{}}, nil)
}

func (r *repositoryRig) wantAbsentItem(t *testing.T, what string, absent http.Handler, target string) {
	t.Helper()
	before := len(r.github.content())
	r.wantSame(t, what, r.read(repositoryOutsider, target), readRepository(absent, http.MethodGet, repositoryOwner, target), target)
	if asked := r.github.content()[before:]; len(asked) != 0 {
		t.Errorf("%s: GET %s asked GitHub %q, want nothing", what, target, asked)
	}
}

func sharedCIReads(sha string) []string {
	return []string{
		"repos/acme/shared/commits/" + sha + "/check-runs?per_page=100",
		"repos/acme/shared/actions/runs?head_sha=" + sha,
	}
}

func TestAnItemIsReadableAgainOnceItsHiddenLinkIsRemoved(t *testing.T) {
	t.Parallel()
	const number = 15
	rig, absent := sharedRepositoryRig(t)
	rig.exec(t, repositoryMerged(number, "PUBLIC-1", "branch", "PUBLIC-1"))
	targets := append(sharedCIReads(repositoryHeadSHA(number)),
		fmt.Sprintf("repos/acme/shared/pulls/%d", number), fmt.Sprintf("repos/acme/shared/issues/%d", number))

	for _, target := range targets {
		rig.wantRead(t, "a pull request that names a visible issue alone", repositoryOutsider, target)
	}
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ('HIDDEN-1', 'https://github.com/acme/shared/pull/15/files', 'url')`)
	for _, target := range targets {
		rig.wantAbsentItem(t, "once a hidden issue links it", absent, target)
		rig.wantRead(t, "once a hidden issue links it", repositoryMember, target)
	}
	rig.exec(t, `delete from issue_external_links where issue_key = 'HIDDEN-1'`)
	for _, target := range targets {
		rig.wantRead(t, "once that link is removed", repositoryOutsider, target)
	}
}

// The close without a merge deletes the stored former heads, and only a reopen brings back a head row that is open. What hides
// a head in between has to outlive both. The second pull request lives the same life with no link, so the link alone hides.
func TestTheHeadsOfAClosedAndReopenedPullRequestStayHidden(t *testing.T) {
	t.Parallel()
	const linked, unlinked = 31, 32
	rig, absent := sharedRepositoryRig(t)
	former := func(number int) string { return repositoryHeadSHA(number + 100) }
	begun := time.Now().Add(-time.Hour)
	write := func(number, minute int, head, before, state string, reopened bool) {
		t.Helper()
		at, now := begun.Add(time.Duration(minute)*time.Minute), time.Now()
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: "Acme/Shared", Number: number, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: state,
			AttributionSource: "none", AttributionComplete: true, Title: "The work", EventAt: &at, CheckedAt: &now,
			FromEvent: true, Before: before, Reopened: reopened,
		}); err != nil {
			t.Fatalf("write #%d as %s at minute %d: %v", number, state, minute, err)
		}
	}
	// The words of both are read, or each would be hidden without a link.
	rig.exec(t, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_head_repo, attribution_title_keys, attribution_title_only_keys,
			attribution_body_trailer_keys, attribution_commit_keys, attribution_commit_trailer_keys, attribution_branch_keys, attribution_cited_issues)
		select 'Acme/Shared', number, 'The work', 'https://github.com/Acme/Shared/pull/' || number, 'alice', 'acme/shared', '{}', '{}', '{}', '{}', '{}', '{}', '{}'
		from unnest($1::integer[]) number`, []int{linked, unlinked})
	for _, number := range []int{linked, unlinked} {
		write(number, 0, former(number), "", "open", false)
		write(number, 1, repositoryHeadSHA(number), former(number), "open", false)
	}
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ('HIDDEN-1', 'https://github.com/acme/shared/pull/31/files', 'url')`)

	check := func(when string) {
		t.Helper()
		for _, head := range []struct{ name, linked, unlinked string }{
			{"its current head", repositoryHeadSHA(linked), repositoryHeadSHA(unlinked)},
			{"its former head", former(linked), former(unlinked)},
		} {
			for _, target := range sharedCIReads(head.linked) {
				rig.wantAbsentItem(t, when+", "+head.name, absent, target)
				rig.wantRead(t, when+", "+head.name, repositoryMember, target)
			}
			for _, target := range sharedCIReads(head.unlinked) {
				rig.wantRead(t, when+", "+head.name+" of the pull request that no issue links", repositoryOutsider, target)
			}
		}
	}
	check("while it is open")
	for _, number := range []int{linked, unlinked} {
		write(number, 2, repositoryHeadSHA(number), "", "closed", false)
	}
	check("closed without a merge")
	for _, number := range []int{linked, unlinked} {
		write(number, 3, repositoryHeadSHA(number), "", "open", true)
	}
	check("reopened")
}

// The merge bot tells issues of departures a page at a time, and each departure that waits names its repository.
func TestADepartureBeyondANoticePageStillNamesItsRepository(t *testing.T) {
	t.Parallel()
	const repository, page = "acme/many-departures", 100
	rig := newRepositoryRig(t)
	rig.project(t, "HPAGE", "private", repositoryMember)
	rig.exec(t, repositoryIssue("HPAGE", 1, ""))
	rig.exec(t, `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		select $1, ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, n, 'head-' || n, 'NOBODY-1', 'own_failure', 1, '//pkg:test'
		from generate_series(1, $2::int) n`, repository, page)
	rig.wantRead(t, "beside departures of an issue that does not exist", repositoryOutsider, repositoryPull(repository))

	rig.exec(t, `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
		values ($1, 'ffffffff-ffff-4fff-8fff-ffffffffffff', 9, 'head-9', 'HPAGE-1', 'own_failure', 1, '//pkg:test')`, repository)
	told, err := mergebotstore.New(rig.database.Pool).UntoldLeft(t.Context(), repository, page)
	if err != nil || len(told) != page || slices.ContainsFunc(told, func(left mergebot.StagingLeft) bool { return left.IssueKey == "HPAGE-1" }) {
		t.Fatalf("the first page holds %d departures (%v), want %d without the hidden project's", len(told), err, page)
	}
	rig.wantOnlyTheMemberAnswered(t, repositoryPull(repository))
}

// A stored proof of a check, and the state that Dispatch computed of one, each keep the repository they were made for. That is
// no statement that their project uses it.
func TestAProofOrAStateOfACheckNamesNoRepository(t *testing.T) {
	t.Parallel()
	rig := newRepositoryRig(t)
	for _, record := range []struct {
		name, suffix, insert string
	}{
		{"the result of a spec check", "PROOF", `insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest,
				job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
			values ('PROJECT', 'REPOSITORY', 'c1', repeat('a', 40), 'digest', 'spec', 'leg', 1, 1, 1, 'pass', '{}', 'a-session')`},
		{"the read of a spec check's run", "READ", `insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event,
				head_sha, outcome, results)
			values ('REPOSITORY', 1, 1, 'PROJECT', '.github/workflows/ci.yml', 'push', repeat('a', 40), 'recorded', 1)`},
		{"the state of a check", "STATE", `insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq)
			values ('PROJECT-1', 'REPOSITORY', repeat('a', 40), null, '{c1}', '{5}', 0);
			insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, reason, event_seq)
			values ('PROJECT-1', 'REPOSITORY', repeat('a', 40), 'c1', '0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c', 1, 'no', 'fail', 0)`},
	} {
		t.Run(record.name, func(t *testing.T) {
			alone, hidden := "acme/alone-"+strings.ToLower(record.suffix), "acme/hidden-"+strings.ToLower(record.suffix)
			private, public := "V"+record.suffix, "G"+record.suffix
			store := func(project, repository string) {
				t.Helper()
				rig.exec(t, repositoryIssue(project, 1, "")+strings.NewReplacer("PROJECT", project, "REPOSITORY", repository).Replace(record.insert))
			}
			rig.project(t, private, "private", repositoryMember)
			store(private, alone)
			rig.wantRead(t, "beside a hidden project's record alone", repositoryOutsider, repositoryPull(alone))

			rig.privateDefault(t, "D"+record.suffix, hidden)
			rig.project(t, public, "public")
			store(public, hidden)
			rig.wantHidden(t, "beside a visible project's record", repositoryPull(hidden))
		})
	}
}
