//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type pullRequestComments struct {
	mu         sync.Mutex
	byPull     map[string][]githubapp.IssueComment
	reads      int
	refusal    error
	loseAnswer bool
}

func newPullRequestComments() *pullRequestComments {
	return &pullRequestComments{byPull: map[string][]githubapp.IssueComment{}}
}

func pullRequestKey(repo string, number int) string { return fmt.Sprintf("%s#%d", repo, number) }

func (f *pullRequestComments) ListPullRequestComments(_ context.Context, repo string, number int) ([]githubapp.IssueComment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return slices.Clone(f.byPull[pullRequestKey(repo, number)]), nil
}

func (f *pullRequestComments) CreatePullRequestComment(_ context.Context, repo string, number int, body string) (githubapp.IssueComment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refusal != nil {
		return githubapp.IssueComment{}, f.refusal
	}
	key := pullRequestKey(repo, number)
	id := int64(1000 + len(f.byPull[key]))
	comment := githubapp.IssueComment{ID: id, Body: body, HTMLURL: fmt.Sprintf("https://github.com/%s/pull/%d#issuecomment-%d", repo, number, id)}
	f.byPull[key] = append(f.byPull[key], comment)
	if f.loseAnswer {
		return githubapp.IssueComment{}, errors.New("the connection closed before GitHub answered the comment")
	}
	return comment, nil
}

func (f *pullRequestComments) heal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusal, f.loseAnswer = nil, false
}

func (f *pullRequestComments) on(repo string, number int) []githubapp.IssueComment {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.byPull[pullRequestKey(repo, number)])
}

func (f *pullRequestComments) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func tellMarker(left mergebot.StagingLeft) string {
	return fmt.Sprintf("<!-- merge-bot-tell %s #%d %s -->", left.Staging, left.Number, left.Head)
}

func newIssuelessTellerCase(t *testing.T, leave func(*mergebot.StagingLeft)) (*delivery.MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	teller, database, left := newPrivatelyStagedTellerCase(t, leave)
	if _, err := database.Pool.Exec(t.Context(), `update merge_bot_stagings set members=jsonb_set(members,'{0,rank}','{"known":true,"has_issue":false}'::jsonb)
		where repo=$1 and id=$2`, left.Repo, left.Staging); err != nil {
		t.Fatal(err)
	}
	return teller, database, left
}

func newPrivatelyStagedTellerCase(t *testing.T, leave func(*mergebot.StagingLeft)) (*delivery.MergeBotTeller, *store.Store, mergebot.StagingLeft) {
	t.Helper()
	teller, database, _ := newTellerCaseLeaving(t, mergebot.ModeStage, 0, 0, func(l *mergebot.StagingLeft) {
		l.IssueKey, l.Reason, l.Test, l.Run = "", mergebot.LeftOwnFailure, "//pkg:x_test", 402
		if leave != nil {
			leave(l)
		}
	})
	pending, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), "acme/widgets", 10)
	if err != nil || len(pending) != 1 || pending[0].IssueKey != "" {
		t.Fatalf("pending departures = %+v, %v; want the one departure, with no issue", pending, err)
	}
	return teller, database, pending[0]
}

func recordedTell(t *testing.T, database *store.Store, left mergebot.StagingLeft) (comment string, recorded bool) {
	t.Helper()
	var stored *string
	err := database.Pool.QueryRow(t.Context(), `select comment_id from merge_bot_tells where repo=$1 and number=$2 and head=$3 and staging=$4`,
		left.Repo, left.Number, left.Head, left.Staging).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	if stored != nil {
		comment = *stored
	}
	return comment, true
}

func requireUntold(t *testing.T, database *store.Store, want int) {
	t.Helper()
	pending, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), "acme/widgets", 10)
	if err != nil || len(pending) != want {
		t.Fatalf("untold departures = %+v, %v; want %d", pending, err, want)
	}
}

func TestMergeBotTellsADepartureWithNoIssueOnItsPullRequest(t *testing.T) {
	t.Parallel()
	teller, database, left := newIssuelessTellerCase(t, nil)
	if told, err := teller.Tell(t.Context(), left); told || err == nil {
		t.Fatalf("Tell by a teller with no way to comment on the pull request = %t %v; want it untold, with an error", told, err)
	}
	if comment, recorded := recordedTell(t, database, left); recorded {
		t.Fatalf("a tell that posted nothing recorded the departure as told, with the comment %q", comment)
	}
	requireUntold(t, database, 1)

	comments := newPullRequestComments()
	teller.WithPullRequestComments(comments)
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("Tell = %t %v; want it told", told, err)
	}
	posted := comments.on(left.Repo, left.Number)
	if len(posted) != 1 {
		t.Fatalf("comments on #%d = %+v; want one", left.Number, posted)
	}
	body := posted[0].Body
	if !strings.HasSuffix(body, "\n"+tellMarker(left)) {
		t.Errorf("the comment does not end with the line %q:\n%s", tellMarker(left), body)
	}
	for _, text := range []string{
		fmt.Sprintf("#2 at %.12s left merge bot staging %s on acme/widgets.\n", left.Head, left.Staging),
		"Reason: the failed test reads a file that this pull request changes.\n",
		"Run: https://github.com/acme/widgets/actions/runs/402\n",
		"Failed test:\n```\n//pkg:x_test\n```",
		"The merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot.",
	} {
		if !strings.Contains(body, text) {
			t.Errorf("the comment does not hold %q:\n%s", text, body)
		}
	}
	for _, private := range []string{"HIDDEN", "secret-rank"} {
		if strings.Contains(body, private) {
			t.Errorf("the comment holds the private text %q:\n%s", private, body)
		}
	}
	if comment, recorded := recordedTell(t, database, left); !recorded || comment != posted[0].HTMLURL {
		t.Fatalf("the tell recorded %t with the comment %q; want the pull request comment %q", recorded, comment, posted[0].HTMLURL)
	}
	if n := apitest.CountRows(t, database, `select count(*) from comments`); n != 0 {
		t.Fatalf("the tell wrote %d Dispatch comments; want none for a departure with no issue", n)
	}
	requireUntold(t, database, 0)

	reads := comments.readCount()
	if told, err := teller.Tell(t.Context(), left); told || err != nil {
		t.Fatalf("a repeated Tell = %t %v; want it not told again", told, err)
	}
	if posted := comments.on(left.Repo, left.Number); len(posted) != 1 || comments.readCount() != reads {
		t.Fatalf("a repeated Tell left %d comments after %d more reads; want the one comment and no read", len(posted), comments.readCount()-reads)
	}
}

func TestMergeBotTellRecordsThePullRequestCommentThatHoldsItsMarker(t *testing.T) {
	t.Parallel()
	teller, database, left := newIssuelessTellerCase(t, nil)
	comments := newPullRequestComments()
	other := githubapp.IssueComment{ID: 76, Body: fmt.Sprintf("Another staging.\n<!-- merge-bot-tell %s #%d %s -->", uuid.Must(uuid.NewV7()), left.Number, left.Head),
		HTMLURL: "https://github.com/acme/widgets/pull/2#issuecomment-76"}
	earlier := githubapp.IssueComment{ID: 77, Body: "An earlier post of this tell.\r\n\r\n" + tellMarker(left), HTMLURL: "https://github.com/acme/widgets/pull/2#issuecomment-77"}
	comments.byPull[pullRequestKey(left.Repo, left.Number)] = []githubapp.IssueComment{other, earlier}
	teller.WithPullRequestComments(comments)
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("Tell = %t %v; want it told", told, err)
	}
	if posted := comments.on(left.Repo, left.Number); len(posted) != 2 {
		t.Fatalf("comments on #%d = %+v; want the two that were there, and no new one", left.Number, posted)
	}
	if comment, recorded := recordedTell(t, database, left); !recorded || comment != earlier.HTMLURL {
		t.Fatalf("the tell recorded %t with the comment %q; want the earlier comment %q", recorded, comment, earlier.HTMLURL)
	}
}

func TestMergeBotTellLeavesADepartureUntoldUntilGitHubHoldsItsComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(*pullRequestComments)
	}{
		{"refused", func(f *pullRequestComments) { f.refusal = errors.New("GitHub answered 502") }},
		{"answer lost", func(f *pullRequestComments) { f.loseAnswer = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newIssuelessTellerCase(t, nil)
			comments := newPullRequestComments()
			tc.arrange(comments)
			teller.WithPullRequestComments(comments)
			if told, err := teller.Tell(t.Context(), left); told || err == nil {
				t.Fatalf("Tell with a failed comment = %t %v; want it untold, with an error", told, err)
			}
			if comment, recorded := recordedTell(t, database, left); recorded {
				t.Fatalf("a failed comment recorded the departure as told, with the comment %q", comment)
			}
			requireUntold(t, database, 1)
			comments.heal()
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("the next Tell = %t %v; want it told", told, err)
			}
			posted := comments.on(left.Repo, left.Number)
			if len(posted) != 1 {
				t.Fatalf("comments on #%d = %+v; want one", left.Number, posted)
			}
			if comment, recorded := recordedTell(t, database, left); !recorded || comment != posted[0].HTMLURL {
				t.Fatalf("the tell recorded %t with the comment %q; want %q", recorded, comment, posted[0].HTMLURL)
			}
			requireUntold(t, database, 0)
		})
	}
}

func TestMergeBotTellsAForkWithNoIssueOnceOnItsPullRequest(t *testing.T) {
	t.Parallel()
	teller, database, left := newIssuelessTellerCase(t, func(l *mergebot.StagingLeft) {
		l.Reason, l.Test, l.Run = mergebot.LeftNotReady, mergebot.LeftFromFork, 0
	})
	comments := newPullRequestComments()
	teller.WithPullRequestComments(comments)
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("the first tell of the fork = %t %v; want it told", told, err)
	}
	posted := comments.on(left.Repo, left.Number)
	if len(posted) != 1 || !strings.Contains(posted[0].Body, "Not ready:\n```\n"+mergebot.LeftFromFork+"\n```") {
		t.Fatalf("comments on #%d = %+v; want one that names the fork", left.Number, posted)
	}
	again := left
	again.Staging = uuid.Must(uuid.NewV7())
	if told, err := teller.Tell(t.Context(), again); !told || err != nil {
		t.Fatalf("the fork's next tell at the same head = %t %v; want it told", told, err)
	}
	if posted := comments.on(left.Repo, left.Number); len(posted) != 1 {
		t.Fatalf("comments on #%d after the fork's next tell = %+v; want the first alone", left.Number, posted)
	}
	if comment, recorded := recordedTell(t, database, again); !recorded || comment != "" {
		t.Fatalf("the fork's next tell recorded %t with the comment %q; want it recorded with none", recorded, comment)
	}
}

func TestMergeBotStagingRouteLinksThePullRequestCommentOfADepartureWithNoIssue(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "OLD")
	apitest.SeedExec(t, db, "private staged project", `update projects set owner='bob', visibility='private' where key='OLD'`)
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	id := stagingDayRow(t, db, "acme/widgets", day, []mergebot.Member{
		{Number: 7, Head: "head-seven", Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "OLD-7", Project: "OLD"}},
		{Number: 8, Head: "head-eight", Rank: mergewindow.DeliveryRank{Known: true}},
	})
	apitest.SeedExec(t, db, "departures that name no issue", `insert into merge_bot_staging_left values
		('acme/widgets',$1,7,'head-seven','','own_failure',41,'//private:test'),
		('acme/widgets',$1,8,'head-eight','','own_failure',41,'//public:test')`, id)
	const seven, eight = "https://github.com/acme/widgets/pull/7#issuecomment-7", "https://github.com/acme/widgets/pull/8#issuecomment-8"
	apitest.SeedExec(t, db, "their pull request comments", `insert into merge_bot_tells (repo,staging,number,head,comment_id) values
		('acme/widgets',$1,7,'head-seven',$2),
		('acme/widgets',$1,8,'head-eight',$3)`, id, seven, eight)
	for _, tc := range []struct{ login, seven string }{
		{"bob", seven},
		{"alice", ""},
	} {
		t.Run(tc.login, func(t *testing.T) {
			report := botDayJSON(t, handler, "staging", tc.login, "repo=Acme/Widgets&day=2026-12-07")
			left := report["stagings"].([]any)[0].(map[string]any)["left"].([]any)
			first, second := left[0].(map[string]any), left[1].(map[string]any)
			if first["told"] != true || first["comment"] != tc.seven || second["told"] != true || second["comment"] != eight {
				t.Fatalf("departures = %+v; want #7's comment %q and #8's %q", left, tc.seven, eight)
			}
		})
	}
}

// The staging route shows a departure's evidence only to the readers of the project that its
// pull request's staged rank names. The pull request's comment goes to everyone who reads the
// repository, so where the staging staged the pull request with the rank of a Dispatch issue, the
// comment gives the reason and the run and leaves the evidence out.
func TestMergeBotTellWithholdsTheEvidenceOfAPullRequestStagedWithAnIssuesRank(t *testing.T) {
	t.Parallel()
	teller, database, left := newPrivatelyStagedTellerCase(t, nil)
	comments := newPullRequestComments()
	teller.WithPullRequestComments(comments)
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("Tell = %t %v; want it told", told, err)
	}
	posted := comments.on(left.Repo, left.Number)
	if len(posted) != 1 {
		t.Fatalf("comments on #%d = %+v; want one", left.Number, posted)
	}
	body := posted[0].Body
	for _, text := range []string{"Reason: the failed test reads a file that this pull request changes.\n", "Run: https://github.com/acme/widgets/actions/runs/402\n",
		"Evidence: not shown here.\n", "\n" + tellMarker(left)} {
		if !strings.Contains(body, text) {
			t.Errorf("the comment does not hold %q:\n%s", text, body)
		}
	}
	for _, private := range []string{"//pkg:x_test", "Failed test:", "HIDDEN", "secret-rank"} {
		if strings.Contains(body, private) {
			t.Errorf("the comment holds %q:\n%s", private, body)
		}
	}
	if comment, recorded := recordedTell(t, database, left); !recorded || comment != posted[0].HTMLURL {
		t.Fatalf("the tell recorded %t with the comment %q; want %q", recorded, comment, posted[0].HTMLURL)
	}
}

func asUnknownStagingsNotice(t *testing.T, database *store.Store, left mergebot.StagingLeft) mergebot.StagingLeft {
	t.Helper()
	for _, sql := range []string{
		`delete from merge_bot_staging_left where repo=$1 and staging=$2`,
		`update merge_bot_stagings set verdict='unknown',unknown_reason='fixture cause' where repo=$1 and id=$2`,
	} {
		if _, err := database.Pool.Exec(t.Context(), sql, left.Repo, left.Staging); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := mergebotstore.New(database.Pool).UntoldLeft(t.Context(), left.Repo, 10)
	if err != nil || len(pending) != 1 || pending[0].Reason != mergebot.LeftUnknown || pending[0].IssueKey != "" || pending[0].Detail != "fixture cause" {
		t.Fatalf("untold notices = %+v, %v; want the unknown staging's notice of its one member, with no issue", pending, err)
	}
	return pending[0]
}

type racingPullRequestComments struct {
	*pullRequestComments
	lists atomic.Int32
	both  chan struct{}
}

func (f *racingPullRequestComments) ListPullRequestComments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error) {
	listed, err := f.pullRequestComments.ListPullRequestComments(ctx, repo, number)
	if f.lists.Add(1) == 2 {
		close(f.both)
	}
	select {
	case <-f.both:
	case <-time.After(5 * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return listed, err
}

// Two tellers, as on two replicas, that tell the same notice at once post one comment: each holds
// the notice's lock from its read of the notice's receipt to its record of it, so the second reads
// the first's receipt and posts nothing. The notice of an unknown staging has no departure row, and
// its lock holds all the same. A fork head's notices in a staging and in a group are two notices
// that share one comment, and one lock, so the second tell finds the first's comment and posts
// nothing. Each list reads the comments, then waits up to five seconds for the other teller's list,
// so tellers that did not wait for each other would both read no comment and both post.
func TestMergeBotTellPostsOneCommentWhenTwoTellersTellAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		unknown, fork bool
	}{{"a departure", false, false}, {"an unknown staging's notice", true, false}, {"a fork head's notices in a staging and a group", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var leave func(*mergebot.StagingLeft)
			if tc.fork {
				leave = func(l *mergebot.StagingLeft) {
					l.Reason, l.Test, l.Run = mergebot.LeftNotReady, mergebot.LeftFromFork, 0
				}
			}
			teller, database, left := newIssuelessTellerCase(t, leave)
			if tc.unknown {
				left = asUnknownStagingsNotice(t, database, left)
			}
			notices := []mergebot.StagingLeft{left, left}
			if tc.fork {
				notices[1] = groupForkNotice(t, database, left)
			}
			comments := &racingPullRequestComments{pullRequestComments: newPullRequestComments(), both: make(chan struct{})}
			teller.WithPullRequestComments(comments)
			var wg sync.WaitGroup
			results := make([]error, len(notices))
			for i := range results {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, results[i] = teller.Tell(t.Context(), notices[i])
				}()
			}
			wg.Wait()
			if err := errors.Join(results...); err != nil {
				t.Fatalf("the two tells answered %v; want no error", err)
			}
			posted := comments.on(left.Repo, left.Number)
			if len(posted) != 1 {
				t.Fatalf("comments on #%d = %+v; want one from the two tells", left.Number, posted)
			}
			distinct := notices[:1]
			if tc.fork {
				distinct = notices
			}
			var linked []string
			for _, notice := range distinct {
				comment, recorded := recordedTell(t, database, notice)
				if !recorded || comment != "" && comment != posted[0].HTMLURL {
					t.Fatalf("the tell of the notice in %s recorded %t with the comment %q; want it recorded with %q or none", notice.Staging, recorded, comment, posted[0].HTMLURL)
				}
				if comment != "" {
					linked = append(linked, notice.Staging.String())
				}
			}
			if len(linked) != 1 {
				t.Fatalf("receipts that link the comment = %v; want one", linked)
			}
		})
	}
}

func groupForkNotice(t *testing.T, database *store.Store, left mergebot.StagingLeft) mergebot.StagingLeft {
	t.Helper()
	group := left
	group.Staging, group.Reason, group.Test = uuid.Must(uuid.NewV7()), mergebot.LeftFromFork, ""
	if _, err := database.Pool.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests)
		values ($1,$2,$3,$4,'',$5,0,'','{}')`, group.Repo, group.Staging, group.Number, group.Head, group.Reason); err != nil {
		t.Fatal(err)
	}
	return group
}

type listingHookPullRequestComments struct {
	*pullRequestComments
	onList func()
}

func (f *listingHookPullRequestComments) ListPullRequestComments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error) {
	listed, err := f.pullRequestComments.ListPullRequestComments(ctx, repo, number)
	f.onList()
	return listed, err
}

// A teller of the release before writes a notice's receipt with no comment, and takes no lock. Where
// that receipt lands after this tell read none, the tell posts its comment all the same, and its
// record puts the comment's link in that receipt, so the comment stays linked.
func TestMergeBotTellLinksItsCommentInAReceiptThatTheReleaseBeforeWroteMeanwhile(t *testing.T) {
	t.Parallel()
	teller, database, left := newIssuelessTellerCase(t, nil)
	comments := &listingHookPullRequestComments{pullRequestComments: newPullRequestComments(), onList: func() {
		if _, err := database.Pool.Exec(context.Background(), `insert into merge_bot_tells(repo,number,head,staging) values ($1,$2,$3,$4) on conflict do nothing`,
			left.Repo, left.Number, left.Head, left.Staging); err != nil {
			t.Error(err)
		}
	}}
	teller.WithPullRequestComments(comments)
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("Tell = %t %v; want it told", told, err)
	}
	posted := comments.on(left.Repo, left.Number)
	if len(posted) != 1 {
		t.Fatalf("comments on #%d = %+v; want one", left.Number, posted)
	}
	if comment, recorded := recordedTell(t, database, left); !recorded || comment != posted[0].HTMLURL {
		t.Fatalf("the receipt recorded %t with the comment %q; want %q", recorded, comment, posted[0].HTMLURL)
	}
}

// The comment shows of a departure only what the staging route shows of it to a reader who sees no
// project: its reason, its run and its test, and the test only where the route shows it to such a
// reader. It shows no failure log line and no cause that the route does not show, and gives no
// count of conflicting files where it leaves the files out. The route leaves the test out where an
// issue that such a reader does not see links the pull request; for a readiness fact, which can come
// from a project's issue; and for failed tests of a staging that also staged a pull request that
// such a reader does not see. The fact that a pull request's branch is in a fork is GitHub's own, so
// a fork's notice keeps it.
func TestMergeBotTellShowsOnlyTheEvidenceThatTheStagingRouteShowsToEveryone(t *testing.T) {
	t.Parallel()
	const hiddenLink = `insert into issue_external_links (issue_key, url, kind) values ('HIDDEN-1', 'https://github.com/acme/widgets/pull/2', 'url')`
	for _, tc := range []struct {
		name, setup, evidence string
		leave                 func(*mergebot.StagingLeft)
		unknown, shown        bool
		absent                []string
	}{
		{name: "a failed test", evidence: "Failed test:\n```\n//pkg:x_test\n```", shown: true},
		{name: "a failed test with its log line", evidence: "Failed test:\n```\n//pkg:x_test\n```", shown: true, absent: []string{"fixture log line", "Log line:"},
			leave: func(l *mergebot.StagingLeft) { l.Log = "fixture log line" }},
		{name: "a failed test of a pull request that a hidden issue links", evidence: "//pkg:x_test", setup: hiddenLink},
		{name: "a conflict of a pull request that a hidden issue links", evidence: "a.go", setup: hiddenLink, absent: []string{"files that conflict"},
			leave: func(l *mergebot.StagingLeft) {
				l.Reason, l.Test, l.Run, l.Files, l.FileCount = mergebot.LeftConflict, "a.go", 0, []string{"a.go"}, 102
			}},
		{name: "a readiness fact", evidence: "fixture_fact", leave: func(l *mergebot.StagingLeft) {
			l.Reason, l.Test = mergebot.LeftNotReady, "fixture_fact"
		}},
		{name: "a fork", evidence: "Not ready:\n```\nfrom_fork\n```", shown: true, leave: func(l *mergebot.StagingLeft) {
			l.Reason, l.Test = mergebot.LeftNotReady, string(mergebot.LeftOutFromFork)
		}},
		{name: "an unknown staging's cause", evidence: "fixture cause", unknown: true, absent: []string{"Cause details:"}},
		{name: "failed tests of a staging of public pull requests", evidence: "Failed tests:\n```\n//pkg:y_test\n```", shown: true, leave: func(l *mergebot.StagingLeft) {
			l.Reason, l.Test = mergebot.LeftFailedAlone, "//pkg:y_test"
		}},
		{name: "failed tests of a staging with a hidden issue's pull request", evidence: "//pkg:y_test", leave: func(l *mergebot.StagingLeft) {
			l.Reason, l.Test = mergebot.LeftFailedAlone, "//pkg:y_test"
		}, setup: `update merge_bot_stagings set members=members||'[{"number":5,"head":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","rank":{"known":true,"has_issue":true,"issue_key":"HIDDEN-1","project":"HIDDEN"}}]'::jsonb where repo='acme/widgets'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			teller, database, left := newIssuelessTellerCase(t, tc.leave)
			if tc.setup != "" {
				if _, err := database.Pool.Exec(t.Context(), tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			if tc.unknown {
				left = asUnknownStagingsNotice(t, database, left)
			}
			comments := newPullRequestComments()
			teller.WithPullRequestComments(comments)
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell = %t %v; want it told", told, err)
			}
			posted := comments.on(left.Repo, left.Number)
			if len(posted) != 1 {
				t.Fatalf("comments on #%d = %+v; want one", left.Number, posted)
			}
			body := posted[0].Body
			if strings.Contains(body, tc.evidence) != tc.shown || strings.Contains(body, "Evidence: not shown here.\n") == tc.shown {
				t.Fatalf("the comment shows %q: %t; want %t:\n%s", tc.evidence, strings.Contains(body, tc.evidence), tc.shown, body)
			}
			for _, text := range tc.absent {
				if strings.Contains(body, text) {
					t.Errorf("the comment holds %q:\n%s", text, body)
				}
			}
		})
	}
}
