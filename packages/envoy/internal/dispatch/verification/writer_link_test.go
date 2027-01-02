package verification

import (
	"fmt"
	"strings"
	"testing"
)

const linkOrigin = "https://dispatch.example.test"

// TestTheCheckRunLinksEachStoredDecisionAtItsRevision: on Dispatch's canonical origin, the line
// that reads each pull request's stored decision links the decision's route at its repository,
// number and revision, and keeps the command that prints it.
func TestTheCheckRunLinksEachStoredDecisionAtItsRevision(t *testing.T) {
	t.Parallel()
	_, _, summary := CheckRunText(linkOrigin, []DecidedPR{
		textPR(13, "ACME-2", 42, textFail(false, textCounted(1, 0, 1), Missing{Kind: KindCheck, Detail: "k3 has no state at 1111111111"})),
		textPR(12, "ACME-1", 41, textPass(true, textCounted(1, 1, 1))),
	})
	wantTextLines(t, summary,
		"#12 (ACME-1, Legion), decision 41: counted 1 check results, 1 attestations, 1 acceptance records; passes",
		"Read the decision: [acme/app#12 at revision 41](https://dispatch.example.test/api/v2/verification?repo=acme%2Fapp&number=12&revision=41), "+
			"or dispatch verification --repo acme/app --pr 12 --revision 41",
		"#13 (ACME-2, not Legion), decision 42: counted 1 check results, 0 attestations, 1 acceptance records; missing check: k3 has no state at 1111111111",
		"Read the decision: [acme/app#13 at revision 42](https://dispatch.example.test/api/v2/verification?repo=acme%2Fapp&number=13&revision=42), "+
			"or dispatch verification --repo acme/app --pr 13 --revision 42")
}

// TestTheLinkToAPrivateProjectsDecisionNamesNothingOfItsIssue: the run of a pull request whose
// issue is of a private project links its stored decision like any other, and neither the link nor
// its text names the issue's key. The key, and each item of the issue, holds the word "secret".
func TestTheLinkToAPrivateProjectsDecisionNamesNothingOfItsIssue(t *testing.T) {
	t.Parallel()
	private := DecidedPR{Repo: textRepo, Number: 12, Issue: "SECRET-9", Private: true, Revision: 41, Decision: textFail(false, []Record{
		{Kind: KindCheck, ID: "k-secret-check", Commit: textHead, Source: "session secret-session (tester)", Detail: "a secret reason"},
	}, Missing{Kind: KindAcceptance, Detail: "no acceptance of SECRET-9 names #12"})}
	conclusion, title, summary := CheckRunText(linkOrigin, []DecidedPR{private})
	wantTextLines(t, summary,
		"#12 (an issue of a private project), decision 41: counted 1 records; 1 items missing",
		"Read the decision: [acme/app#12 at revision 41](https://dispatch.example.test/api/v2/verification?repo=acme%2Fapp&number=12&revision=41), "+
			"or dispatch verification --repo acme/app --pr 12 --revision 41")
	for field, value := range map[string]string{"conclusion": conclusion, "title": title, "summary": summary} {
		if strings.Contains(strings.ToLower(value), "secret") {
			t.Errorf("the %s names something of the private issue: %q", field, value)
		}
	}
}

// TestTheCheckRunNamesOnlyTheCommandWhereDispatchHasNoOrigin: with no canonical origin
// (DISPATCH_SERVER_URL unset), the line that reads a stored decision names the command alone. A
// link with no origin would lead nowhere on GitHub, whose pages it would be read against.
func TestTheCheckRunNamesOnlyTheCommandWhereDispatchHasNoOrigin(t *testing.T) {
	t.Parallel()
	_, _, summary := CheckRunText("", []DecidedPR{textPR(12, "ACME-1", 41, textPass(false, textCounted(1, 0, 1)))})
	wantTextLines(t, summary,
		"#12 (ACME-1, not Legion), decision 41: counted 1 check results, 0 attestations, 1 acceptance records; passes",
		"Read the decision: dispatch verification --repo acme/app --pr 12 --revision 41")
	if strings.Contains(summary, "](") || strings.Contains(summary, "/api/") {
		t.Errorf("the summary of a Dispatch with no origin holds a link: %q", summary)
	}
}

// TestTheWriterLinksEachPostedDecisionOnItsOrigin: the writer's Origin reaches the run it posts,
// whose summary links each deciding pull request's decision at the revision the writer stored,
// and names nothing of the issue of a private project.
func TestTheWriterLinksEachPostedDecisionOnItsOrigin(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.writer.Origin = linkOrigin
	r.pull(1, head1, issue1)
	r.pull(2, head2, hidden)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(hidden, 2, head2)
	r.clearMarks()
	r.owe(issue1)
	r.owe(hidden)
	r.round()
	runs := r.runs()
	for _, pr := range []struct {
		number int
		head   string
	}{{1, head1}, {2, head2}} {
		var revision int64
		if err := r.db.Pool.QueryRow(t.Context(), `select revision from verification_decisions where repo = $1 and number = $2`, wRepo, pr.number).Scan(&revision); err != nil {
			t.Fatalf("read #%d's stored decision: %v", pr.number, err)
		}
		run, ok := runs[pr.head]
		if !ok {
			t.Fatalf("no run at #%d's head", pr.number)
		}
		link := fmt.Sprintf("[o/r#%[1]d at revision %[2]d](https://dispatch.example.test/api/v2/verification?repo=o%%2Fr&number=%[1]d&revision=%[2]d)", pr.number, revision)
		if !strings.Contains(run.Summary, link) {
			t.Errorf("the run at #%d's head has the summary %q; want it to link %s", pr.number, run.Summary, link)
		}
	}
	if private := runs[head2]; strings.Contains(private.Summary, "PRIV") || strings.Contains(private.Title, "PRIV") {
		t.Errorf("the run of a private project's pull request names its issue: %q %q", private.Title, private.Summary)
	}
}

func TestRemovingTheLastOwnerReplacesTheFormerSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, "")
	r.exec(`insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/' || $2 || '/pull/1', 'pull_request')`, issue1, wRepo)
	r.settleCheckScopes()
	r.reader.pass(issue1, 1, head1)
	r.passOf(r.writer)
	r.wantConclusion(head1, "success", "the pull request belonged to the issue that linked it")
	conclusion, revision, posted, err := Published(t.Context(), r.db.Pool, wRepo, head1)
	if err != nil || conclusion != "success" || revision == 0 || !posted {
		t.Fatalf("with its owner the run was (%s, %d, %t, %v), want a posted success", conclusion, revision, posted, err)
	}
	r.exec(`delete from issue_external_links where issue_key = $1`, issue1)
	conclusion, after, posted, err := Published(t.Context(), r.db.Pool, wRepo, head1)
	if err != nil || conclusion != "success" || after != revision || posted {
		t.Fatalf("after unlinking, the earlier run was (%s, %d, %t, %v), want the success at revision %d to be owed", conclusion, after, posted, err, revision)
	}
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#1 has no issue") || r.marks(issue1) != 0 {
		t.Fatalf("removing the last issue link left %+v, want a no-owner failure with the old owner's mark served", run)
	}
}

func TestScopeReentryReplacesSuccessAfterLastOwnerRemoval(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, "")
	r.exec(`insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/' || $2 || '/pull/1', 'pull_request')`, issue1, wRepo)
	r.settleCheckScopes()
	r.reader.pass(issue1, 1, head1)
	r.passOf(r.writer)
	r.wantConclusion(head1, "success", "the pull request belonged to the issue that linked it")

	narrowed := r.writerOf(wApp, wRepo2)
	r.catchUp(narrowed)
	r.exec(`delete from issue_external_links where issue_key = $1`, issue1)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("removing the last issue link left %d marks for %s, want one", n, issue1)
	}
	r.passOf(narrowed)
	if n := r.marks(issue1); n != 0 {
		t.Fatalf("the writer outside the repository left %d marks for %s, want none", n, issue1)
	}
	r.wantConclusion(head1, "success", "the head was outside the writer's scope")

	r.passOf(r.writerOf(wApp, wRepo))
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#1 has no issue") {
		t.Fatalf("the repository's return to scope left %+v, want a no-owner failure", run)
	}
}

func TestPullRequestReopenedAfterScopeReentryLosesItsFormerSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, "")
	r.exec(`insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/' || $2 || '/pull/1', 'pull_request')`, issue1, wRepo)
	r.settleCheckScopes()
	r.reader.pass(issue1, 1, head1)
	r.passOf(r.writer)
	r.wantConclusion(head1, "success", "the pull request belonged to the issue that linked it")

	narrowed := r.writerOf(wApp, wRepo2)
	r.catchUp(narrowed)
	r.exec(`delete from issue_external_links where issue_key = $1`, issue1)
	r.passOf(narrowed)
	if n := r.marks(issue1); n != 0 {
		t.Fatalf("the writer outside the repository left %d marks for %s, want none", n, issue1)
	}
	r.wantConclusion(head1, "success", "the head was outside the writer's scope")

	restored := r.writerOf(wApp, wRepo)
	r.catchUp(restored)
	r.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = 1`, wRepo)
	r.roundOf(restored)
	r.exec(`update pull_request_heads set state = 'open' where repo = $1 and number = 1`, wRepo)
	r.passOf(restored)
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#1 has no issue") {
		t.Fatalf("reopening the pull request at the same head left %+v, want a no-owner failure", run)
	}
}

func TestAChangedOriginRepostsTheLinksOnce(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.passOf(r.writer)
	newOrigin := r.writerOf(wApp, wRepo)
	newOrigin.Origin = linkOrigin
	r.passOf(newOrigin)
	if run := r.runs()[head1]; !strings.Contains(run.Summary, linkOrigin) {
		t.Fatalf("after the origin changed the run has summary %q, want a link to %s", run.Summary, linkOrigin)
	}
	r.passOf(newOrigin)
	restarted := r.writerOf(wApp, wRepo)
	restarted.Origin = linkOrigin
	r.passOf(restarted)
	if posts := r.github.Posted(); len(posts) != 2 {
		t.Fatalf("after passes and a restart at the same origin GitHub got %d writes, want exactly two", len(posts))
	}
}
