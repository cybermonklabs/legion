package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type resultsHeadsRead struct {
	read      string
	statement string
	text      string
}

var resultsHeadsReads = []resultsHeadsRead{
	{read: "headsAttributedQuery", statement: "headsAttributedQuery", text: headsAttributedQuery},
	{read: "sharedPullRequestHeadRepoQuery", statement: "sharedPullRequestHeadRepoQuery", text: sharedPullRequestHeadRepoQuery},
	{read: "HeadStoredAt", statement: "headsStoredAtQuery", text: headsStoredAtQuery},
	{read: "mergeOfIssueQuery", statement: "mergeOfIssueQuery", text: mergeOfIssueQuery},
	{read: "mergeInQuery", statement: "mergeInQuery", text: mergeInQuery},
	{read: "NewestPullRequestHead", statement: "newestPullRequestHeadQuery", text: newestPullRequestHeadQuery},
	{read: "LandingOf", statement: "landingQuery", text: landingQuery},
	{read: "MergedPullRequestOf", statement: "mergedPullRequestOfQuery", text: mergedPullRequestOfQuery},
	{read: "headForRefresh", statement: "headForRefreshQuery", text: headForRefreshQuery},
}

// If this test fails because it is brittle, delete it.
func TestEachHeadsReadOnTheResultsPathIsOneStatement(t *testing.T) {
	t.Parallel()
	t.Run("each read sends its one statement given a request's answers", func(t *testing.T) {
		reads := map[string]resultsHeadsRead{}
		for _, read := range resultsHeadsReads {
			reads[read.read] = read
		}
		for _, history := range foldHistories() {
			t.Run(history.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx, answers := foldSetup(t, history.steps)
				attributor := NewAttributor()
				recorder := &storetest.StatementRecorder{}
				traced := storetest.Traced(t, pool, recorder, nil)
				for _, question := range foldQuestions(t, history.steps) {
					before := len(recorder.Statements())
					if _, err := foldRead(ctx, traced, attributor, answers, question); err != nil {
						t.Errorf("%s, given the request's answers: %v", question, err)
						continue
					}
					read := reads[question.read]
					if sent := recorder.Statements()[before:]; len(sent) != 1 || !strings.HasSuffix(sent[0], read.text) {
						t.Errorf("%s, given the request's answers, sent %d statements:\n\t%s\nwant one, the read's own, which ends with %s (resultsHeadsReads): "+
							"both callers of a read run its one statement, and nothing beside it",
							question, len(sent), strings.Join(sent, "\n\t"), read.statement)
					}
				}
			})
		}
	})
	t.Run("a list of commits is one statement and answers as each commit does alone", func(t *testing.T) {
		for _, history := range foldHistories() {
			t.Run(history.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx, learned := foldSetup(t, history.steps)
				for _, answers := range []HeadAnswers{{}, learned} {
					var commits []CommitOfIssue
					var want []StoredHead
					for _, question := range foldQuestions(t, history.steps) {
						if question.read != "HeadStoredAt" {
							continue
						}
						stored, unattributed, err := HeadStoredAt(ctx, pool, question.args[0], question.args[1], question.args[2], answers)
						if err != nil {
							t.Fatalf("%s: %v", question, err)
						}
						commits = append(commits, CommitOfIssue{Repo: question.args[0], SHA: question.args[1], IssueKey: question.args[2]})
						want = append(want, StoredHead{Stored: stored, Unattributed: unattributed})
					}
					recorder := &storetest.StatementRecorder{}
					got, err := HeadsStoredAt(ctx, storetest.Traced(t, pool, recorder, nil), commits, answers)
					if err != nil || !slices.Equal(got, want) {
						t.Errorf("%d commits at once: %v, %v; each alone: %v", len(commits), got, err, want)
					}
					if sent := recorder.Statements(); len(sent) != 1 {
						t.Errorf("%d commits sent %d statements, want one: %s", len(commits), len(sent), strings.Join(sent, "\n"))
					}
				}
			})
		}
	})
	t.Run("stored-only shared head read", func(t *testing.T) {
		t.Parallel()
		index := slices.IndexFunc(resultsHeadsReads, func(read resultsHeadsRead) bool {
			return read.read == "sharedPullRequestHeadRepoQuery"
		})
		if index < 0 {
			t.Fatal("resultsHeadsReads does not name the stored pair read")
		}
		registered := resultsHeadsReads[index]
		stored := timed(credited(foldHead("Acme/Widgets", 5, sha("1")), foldIssue), at(1), read(10))
		pushed := timed(credited(foldHead("Acme/Widgets", 5, sha("2")), foldIssue), at(2), read(20))
		pushed.FromEvent, pushed.Before = true, sha("1")
		pool, ctx, _ := foldSetup(t, []foldStep{delivered(stored), delivered(pushed)})
		recorder := &storetest.StatementRecorder{}
		traced := storetest.Traced(t, pool, recorder, nil)
		attributor := NewAttributor()
		for _, commits := range [][2]string{{sha("1"), sha("2")}, {sha("2"), sha("1")}} {
			before := len(recorder.Statements())
			repo, err := attributor.SharedPullRequestHeadRepo(ctx, traced, foldIssue, commits[0], commits[1])
			if err != nil || repo != "Acme/Widgets" {
				t.Errorf("shared head repository = %q, %v; want %q, nil", repo, err, "Acme/Widgets")
			}
			sent := recorder.Statements()[before:]
			if len(sent) != 1 || !strings.HasSuffix(sent[0], registered.text) {
				t.Fatalf("shared head read sent %d statements: %q; want one, %s (resultsHeadsReads)", len(sent), sent, registered.statement)
			}
			if strings.HasSuffix(sent[0], headsAttributedQuery) {
				t.Fatalf("the stored pair read sent the ordinary heads statement without the pair filter: %q", sent[0])
			}
			t.Logf("one statement; SQL after the stored heads read: %s", strings.TrimPrefix(sent[0], "with attributed as ("+headsAttributedWriterRead))
		}
	})
}

const (
	foldIssue        = "HEAD-701"
	foldLinkingIssue = "GDGT-702"
)

type foldWriter string

const (
	foldDelivery    foldWriter = "a delivery"
	foldReadThrough foldWriter = "a writer's read-through"
	foldLegacyRule  foldWriter = "a row of rule 0"
	foldAnswered    foldWriter = "an answer of the request"
	foldStamped     foldWriter = "a refresh of the request that GitHub answered 404"
)

type foldStep struct {
	writer foldWriter
	pulls  CommitPulls
}

type foldQuestion struct {
	read string
	args []string
}

func (q foldQuestion) String() string {
	return q.read + "(" + strings.Join(q.args, ", ") + ")"
}

// If this test fails because it is brittle, delete it.
func TestTheReadOnlyFoldAnswersAsTheWritersPath(t *testing.T) {
	t.Parallel()
	wants := foldStoredAtWants()
	for _, history := range foldHistories() {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx, answers := foldSetup(t, history.steps)
			attributor := NewAttributor()
			if held, runs := len(answers.columns.repo), foldAnswerRuns(history.steps); held != runs {
				t.Errorf("the request holds %d answers, want %d, at most three for each run of its answers for one pull request equal in every "+
					"column but checked_at (HeadAnswers.Add, plan D33)", held, runs)
			}
			questions := foldQuestions(t, history.steps)
			for _, stored := range wants[history.name] {
				question := foldQuestion{read: "HeadStoredAt", args: []string{stored.repo, stored.commit, foldIssue}}
				if !slices.ContainsFunc(questions, func(asked foldQuestion) bool { return asked.String() == question.String() }) {
					questions = append(questions, question)
				}
			}
			got := map[string]string{}
			for _, question := range questions {
				answer, err := foldRead(ctx, pool, attributor, answers, question)
				if err != nil {
					t.Errorf("%s, the read-only read: %v", question, err)
					continue
				}
				got[question.String()] = answer
			}
			want := foldOracle(t, ctx, pool, attributor, history.steps, questions)
			for _, question := range questions {
				if answer, read := got[question.String()]; read && answer != want[question.String()] {
					t.Errorf("%s: the read-only read answered\n\t%s\nwant the writer's path's\n\t%s", question, answer, want[question.String()])
				}
			}
			for _, stored := range wants[history.name] {
				question := foldQuestion{read: "HeadStoredAt", args: []string{stored.repo, stored.commit, foldIssue}}
				for path, answers := range map[string]map[string]string{"the read-only read": got, "the writer's path": want} {
					if stored := fmt.Sprintf("stored %t,", stored.want); !strings.HasPrefix(answers[question.String()], stored) {
						t.Errorf("%s: %s answered %s, want %s", question, path, answers[question.String()], stored)
					}
				}
			}
		})
	}
}

type foldHistory struct {
	name  string
	steps []foldStep
}

type foldStoredAt struct {
	repo, commit string
	want         bool
}

func foldStoredAtWants() map[string][]foldStoredAt {
	return map[string][]foldStoredAt{
		"a newer answer under another case of the stored row's name": {
			{gadgetsRepo, sha("1"), false}, {gadgetsRepo, sha("2"), true},
		},
		"two answers of one request in two cases of one name": {
			{gadgetsRepo, sha("1"), false}, {gadgetsRepo, sha("2"), true},
		},
	}
}

func foldHistories() []foldHistory {
	stored := timed(credited(foldHead("Acme/Widgets", 5, sha("1")), foldIssue), at(1), read(10))
	pushed := timed(credited(foldHead("Acme/Widgets", 5, sha("2")), foldIssue), at(2), read(20))
	pushed.FromEvent, pushed.Before = true, sha("1")
	return []foldHistory{
		{"a writer's row and no answer", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
		}},
		{"a stored push keeps both heads", []foldStep{
			delivered(stored), delivered(pushed),
		}},
		{"an answer and no row", []foldStep{
			answered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(20))),
		}},
		{"an answer over a row that credits nobody", []foldStep{
			delivered(timed(head(5, sha("1")), at(1), read(10))),
			answered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(2), read(20))),
		}},
		{"an answer over a writer's read-through row of the same event", []foldStep{
			readThrough(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(20))),
		}},
		{"an answer whose attribution was incomplete over a row attributed to an issue", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldLinkingIssue), at(1), read(10))),
			answered(timed(incomplete(head(5, sha("2"))), at(2), nil)),
		}},
		{"an incomplete answer of another pull request over a row attributed to an issue", []foldStep{
			delivered(numbered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10)), 501)),
			answered(numbered(timed(incomplete(head(5, sha("2"))), at(2), nil), 502)),
		}},
		{"an incomplete answer of another pull request after the one that attributed it", []foldStep{
			delivered(numbered(timed(credited(head(5, sha("1")), foldLinkingIssue), at(1), read(10)), 501)),
			answered(numbered(timed(credited(head(5, sha("2")), foldIssue), at(2), read(20)), 502)),
			answered(numbered(timed(incomplete(head(5, sha("3"))), at(3), nil), 502)),
		}},
		{"an answer that an id could credit, its commits refused, over a row attributed to an issue", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(creditableByID(timed(incomplete(head(5, sha("2"))), at(2), read(20)))),
		}},
		{"an answer that an id could credit, of a merged pull request with no stored row", []foldStep{
			answered(creditableByID(timed(merged(head(5, sha("1")), "release", sha("m")), at(1), read(20)))),
		}},
		{"two incomplete answers equal but for their read times, the second carrying none", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(timed(incomplete(head(5, sha("2"))), at(2), read(20))),
			answered(timed(incomplete(head(5, sha("2"))), at(2), nil)),
		}},
		{"a complete answer with no read time over a stored row", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(2), nil)),
		}},
		{"an answer with no event time over a stored row", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(3), read(10))),
			answered(eventless(credited(head(5, sha("2")), foldIssue), read(20))),
		}},
		{"a merged pull request answered beside an open one stored", []foldStep{
			delivered(timed(credited(head(6, sha("6")), foldIssue), at(1), read(20))),
			answered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(1), read(20))),
		}},
		{"two answers of the request for one pull request", []foldStep{
			answered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(20))),
			answered(timed(incomplete(head(5, sha("2"))), at(2), nil)),
		}},
		{"answers of the request for two pull requests interleaved", []foldStep{
			answered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(20))),
			answered(timed(credited(head(6, sha("6")), foldIssue), at(3), read(22))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(2), read(25))),
		}},
		{"a stored row whose event is newer than the request's answer", []foldStep{
			delivered(timed(head(5, sha("1")), at(3), read(10))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(2), read(20))),
		}},
		{"two answers of the request out of event order", []foldStep{
			answered(timed(credited(head(5, sha("1")), foldIssue), at(3), read(20))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(2), read(25))),
		}},
		{"two answers equal but for their event times around a stored row's event", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(2), read(10))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(3), read(20))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(1), read(25))),
		}},
		{"many answers for one pull request", manyAnswers()},
		{"the moved head", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(2), read(20))),
		}},
		{"an answer of a merge's own second that says the merged pull request is open", []foldStep{
			delivered(timed(credited(merged(head(5, sha("2")), "release", sha("m")), foldIssue), at(5), read(10))),
			answered(timed(credited(head(5, sha("1")), foldIssue), at(5), read(20))),
		}},
		{"an answer of the row's own second at another head", []foldStep{
			delivered(timed(credited(head(5, sha("2")), foldIssue), at(5), read(10))),
			answered(timed(credited(head(5, sha("1")), foldIssue), at(5), read(20))),
		}},
		{"a run of equal answers of the row's own second at another head", []foldStep{
			delivered(timed(credited(head(5, sha("2")), foldIssue), at(5), read(10))),
			answered(timed(credited(head(5, sha("1")), foldIssue), at(5), read(20))),
			answered(timed(credited(head(5, sha("1")), foldIssue), at(5), read(21))),
			answered(timed(credited(head(5, sha("1")), foldIssue), at(5), read(22))),
		}},
		{"an answer of the row's own second that says the open pull request merged", []foldStep{
			delivered(timed(credited(head(5, sha("2")), foldIssue), at(5), read(10))),
			answered(timed(credited(merged(head(5, sha("2")), "release", sha("m")), foldIssue), at(5), read(20))),
		}},
		{"a run of equal answers whose middle answer alone carries a read time", []foldStep{
			delivered(timed(credited(merged(head(5, sha("2")), "release", sha("m")), foldIssue), at(5), read(10))),
			judgedByRule0(head(5, sha("2"))),
			answered(timed(credited(merged(head(5, sha("2")), "release", sha("m")), foldIssue), at(6), nil)),
			answered(timed(credited(merged(head(5, sha("2")), "release", sha("m")), foldIssue), at(6), read(20))),
			answered(timed(credited(merged(head(5, sha("2")), "release", sha("m")), foldIssue), at(6), nil)),
		}},
		{"a newer answer under another case of the stored row's name", []foldStep{
			delivered(timed(foldHead("Acme/Gadgets", 70, sha("1")), at(3), read(10))),
			answered(timed(foldHead(gadgetsRepo, 70, sha("2")), at(5), read(20))),
		}},
		{"two answers of one request in two cases of one name", []foldStep{
			answered(timed(foldHead("Acme/Gadgets", 70, sha("1")), at(3), read(10))),
			answered(timed(foldHead(gadgetsRepo, 70, sha("2")), at(5), read(20))),
		}},
		{"a merged answer with GitHub's ids and no stored row", []foldStep{
			answered(numbered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(1), read(20)), 501)),
		}},
		{"a merged answer of another repository's pull request over a stored merged row", []foldStep{
			delivered(numbered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(1), read(10)), 501)),
			answered(inRepository(timed(credited(merged(head(5, sha("2")), "release", sha("n")), foldIssue), at(2), read(20)), 32, 502)),
		}},
		{"a merged answer without GitHub's ids over a stored merged row with them", []foldStep{
			delivered(numbered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(1), read(10)), 501)),
			answered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(2), read(20))),
		}},
		{"a refresh GitHub answered 404 over a stored merged row with GitHub's ids", []foldStep{
			delivered(numbered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(1), read(10)), 501)),
			refreshStamped(numbered(timed(credited(merged(head(5, sha("1")), "release", sha("m")), foldIssue), at(1), read(10)), 501), read(20)),
		}},
	}
}

func manyAnswers() []foldStep {
	steps := []foldStep{
		delivered(timed(foldHead(gadgetsRepo, 9, sha("1")), at(3), read(4))),
	}
	readMinute := 30
	run := func(count int, answer PullRequestHead) {
		for range count {
			readMinute++
			answer.CheckedAt = nil
			if answer.AttributionComplete {
				answer.CheckedAt = read(readMinute)
			}
			steps = append(steps, answered(answer))
		}
	}
	pull9 := func(commit string) PullRequestHead {
		return credited(foldHead(gadgetsRepo, 9, commit), foldLinkingIssue)
	}
	closed := pull9(sha("3"))
	closed.State = "closed"
	run(8, timed(pull9(sha("1")), at(5), nil))
	run(6, timed(pull9(sha("2")), at(6), nil))
	run(4, timed(pull9(sha("3")), at(4), nil))
	run(5, timed(incomplete(pull9(sha("3"))), at(7), nil))
	run(4, timed(closed, at(8), nil))
	run(5, timed(foldHead(gadgetsRepo, 9, sha("4")), at(9), nil))
	run(3, timed(pull9(sha("2")), at(8), nil))
	run(4, timed(pull9(sha("4")), at(9), nil))
	run(5, pull9(sha("5")))
	run(6, timed(merged(pull9(sha("5")), "release", sha("m")), at(10), nil))
	run(3, timed(pull9(sha("6")), at(9), nil))
	return steps
}

func foldSetup(t *testing.T, steps []foldStep) (*store.Pool, context.Context, HeadAnswers) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedFoldIssues(t, ctx, pool)
	var answers HeadAnswers
	answering := false
	for index, step := range steps {
		switch step.writer {
		case foldAnswered:
			answering = true
			answers.Add(step.pulls)
			continue
		case foldStamped:
			answering = true
			for _, head := range step.pulls.Heads {
				stamp, found, err := refreshStamp(ctx, pool, head.Repo, head.Number, *head.CheckedAt, answers)
				if err != nil || !found {
					t.Fatalf("step %d, %s of %s#%d, finds the row %t: %v", index, step.writer, head.Repo, head.Number, found, err)
				}
				answers.Add(stamp)
			}
			continue
		}
		if answering {
			t.Fatalf("step %d, %s, comes after an answer of the request: the fold lays one request's answers "+
				"on the rows stored when its statements run, so every writer's step comes first", index, step.writer)
		}
		foldWrite(t, ctx, pool, step)
	}
	return pool, ctx, answers
}

func at(minute int) time.Time {
	return time.Date(2026, 11, 20, 9, minute, 0, 0, time.UTC)
}

func read(minute int) *time.Time {
	moment := at(minute)
	return &moment
}

func sha(digit string) string {
	return strings.Repeat(digit, 40)
}

func head(number int, commit string) PullRequestHead {
	return foldHead(deliveryRepo, number, commit)
}

func credited(head PullRequestHead, issue string) PullRequestHead {
	head.IssueKey, head.AttributionSource = &issue, "title"
	return head
}

func incomplete(head PullRequestHead) PullRequestHead {
	head.AttributionComplete = false
	return head
}

func numbered(head PullRequestHead, pullID int64) PullRequestHead {
	head.PullRepositoryID, head.PullRequestID = creditedRepository, pullID
	return head
}

func inRepository(head PullRequestHead, repositoryID, pullID int64) PullRequestHead {
	head.PullRepositoryID, head.PullRequestID = repositoryID, pullID
	return head
}

func creditableByID(head PullRequestHead) PullRequestHead {
	head.creditableByID = true
	return head
}

func timed(head PullRequestHead, event time.Time, readAt *time.Time) PullRequestHead {
	head.EventAt, head.CheckedAt = &event, readAt
	return head
}

func eventless(head PullRequestHead, readAt *time.Time) PullRequestHead {
	head.EventAt, head.CheckedAt = nil, readAt
	return head
}

func merged(head PullRequestHead, base, commit string) PullRequestHead {
	head.State, head.BaseRef, head.MergeCommitSHA = "merged", base, commit
	return head
}

func delivered(head PullRequestHead) foldStep {
	return foldStep{writer: foldDelivery, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
}

func judgedByRule0(head PullRequestHead) foldStep {
	return foldStep{writer: foldLegacyRule, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
}

func readThrough(head PullRequestHead) foldStep {
	return foldStep{writer: foldReadThrough, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
}

func answered(head PullRequestHead) foldStep {
	return foldStep{writer: foldAnswered, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
}

// refreshStamped is a read-only refresh of head's pull request that GitHub answered 404, or whose
// repository the App cannot read, at readAt: the request lays the row as it reads it (refreshStamp),
// and the writer's refresh stamps the stored row (MarkPullRequestHeadChecked). head names the row
// and the questions asked of it.
func refreshStamped(head PullRequestHead, readAt *time.Time) foldStep {
	head.CheckedAt = readAt
	return foldStep{writer: foldStamped, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
}

func foldHead(repo string, number int, commit string) PullRequestHead {
	return PullRequestHead{
		Repo: repo, Number: number, HeadSHA: commit, HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true,
		Title: fmt.Sprintf("Pull request %d", number), URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
	}
}

func seedFoldIssues(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if key := seedHeadIssue(t, ctx, pool, 701); key != foldIssue {
		t.Fatalf("seeded %s, want %s", key, foldIssue)
	}
	if key := seedGadgetsIssue(t, ctx, pool, 702); key != foldLinkingIssue {
		t.Fatalf("seeded %s, want %s", key, foldLinkingIssue)
	}
	link := "https://github.com/" + deliveryRepo + "/pull/5"
	if _, err := pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')
	`, foldLinkingIssue, link); err != nil {
		t.Fatalf("link %s to %s: %v", foldLinkingIssue, link, err)
	}
	attributor := NewAttributor()
	linked, err := attributor.LinkedPullRequests(ctx, pool, foldLinkingIssue)
	if err != nil || len(linked) != 1 || linked[0] != (LinkedPullRequest{Repo: deliveryRepo, Number: 5}) {
		t.Fatalf("the pull requests %s links = %v, %v; want %s#5 alone", foldLinkingIssue, linked, err, deliveryRepo)
	}
}

func foldWrite(t *testing.T, ctx context.Context, pool *store.Pool, step foldStep) {
	t.Helper()
	switch step.writer {
	case foldDelivery:
		for _, head := range step.pulls.Heads {
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatalf("%s of %s#%d: %v", step.writer, head.Repo, head.Number, err)
			}
		}
	case foldReadThrough:
		if _, err := StoreCommitPulls(ctx, pool, nil, step.pulls, StoredCommitPulls{}); err != nil {
			t.Fatalf("%s: %v", step.writer, err)
		}
	case foldLegacyRule:
		for _, head := range step.pulls.Heads {
			stampLegacyAttributionRule(t, ctx, pool, head.Repo, head.Number)
		}
	default:
		t.Fatalf("%s writes nothing", step.writer)
	}
}

func foldQuestions(t *testing.T, steps []foldStep) []foldQuestion {
	t.Helper()
	var questions []foldQuestion
	for _, read := range resultsHeadsReads {
		switch read.read {
		case "sharedPullRequestHeadRepoQuery":
			continue
		case "headsAttributedQuery", "mergeOfIssueQuery", "NewestPullRequestHead":
			for _, issue := range []string{foldIssue, foldLinkingIssue} {
				questions = append(questions, foldQuestion{read: read.read, args: []string{issue}})
			}
		case "HeadStoredAt":
			asked := map[[2]string]bool{}
			for _, step := range steps {
				for _, head := range step.pulls.Heads {
					if commit := [2]string{head.Repo, head.HeadSHA}; !asked[commit] {
						asked[commit] = true
						for _, issue := range []string{foldIssue, foldLinkingIssue} {
							questions = append(questions, foldQuestion{read: read.read, args: []string{head.Repo, head.HeadSHA, issue}})
						}
					}
				}
			}
		case "mergeInQuery":
			questions = append(questions, foldQuestion{read: read.read, args: []string{foldLinkingIssue, deliveryRepo}})
		case "LandingOf", "MergedPullRequestOf", "headForRefresh":
			asked := map[[2]string]bool{}
			for _, step := range steps {
				for _, head := range step.pulls.Heads {
					argument := head.HeadRef
					if read.read != "LandingOf" {
						argument = fmt.Sprint(head.Number)
					}
					key := [2]string{head.Repo, argument}
					if !asked[key] {
						asked[key] = true
						args := key[:]
						if read.read == "LandingOf" {
							args = append(args, fmt.Sprint(creditedRepository))
						}
						questions = append(questions, foldQuestion{read: read.read, args: args})
					}
				}
			}
		default:
			t.Fatalf("the fold test asks nothing of the read %s", read.read)
		}
	}
	return questions
}

func foldOracle(t *testing.T, ctx context.Context, pool *store.Pool, attributor *Attributor, steps []foldStep, questions []foldQuestion) map[string]string {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the oracle's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for index, step := range steps {
		switch step.writer {
		case foldAnswered:
			for _, head := range step.pulls.Heads {
				if _, err := upsertPullRequestHeadInTx(ctx, tx, nil, head); err != nil {
					t.Fatalf("the oracle's step %d, %s of %s#%d: %v", index, step.writer, head.Repo, head.Number, err)
				}
			}
		case foldStamped:
			for _, head := range step.pulls.Heads {
				if _, err := tx.Exec(ctx, stampPullRequestHeadChecked, head.Repo, head.Number, *head.CheckedAt, AttributionRuleVersion, int64(math.MaxInt64)); err != nil {
					t.Fatalf("the oracle's step %d, %s of %s#%d: %v", index, step.writer, head.Repo, head.Number, err)
				}
			}
		}
	}
	answers := map[string]string{}
	for _, question := range questions {
		answer, err := foldRead(ctx, tx, attributor, HeadAnswers{}, question)
		if err != nil {
			t.Fatalf("%s, the writer's read: %v", question, err)
		}
		answers[question.String()] = answer
	}
	return answers
}

func foldAnswerRuns(steps []foldStep) int {
	type run struct {
		answer   string
		held     int
		lastRead bool
	}
	held := 0
	runs := map[string]run{}
	for _, step := range steps {
		if step.writer != foldAnswered && step.writer != foldStamped {
			continue
		}
		for _, head := range step.pulls.Heads {
			pull := fmt.Sprintf("%s#%d", strings.ToLower(head.Repo), head.Number)
			answer := fmt.Sprintf("%s %s %s %s %s %t %s", head.Repo, head.HeadSHA, head.BaseRef, head.State,
				foldColumn(head.IssueKey), head.AttributionComplete, foldColumn(head.EventAt))
			current, known := runs[pull]
			switch {
			case !known || current.answer != answer:
				current = run{answer: answer, held: 1}
			case current.held == 1 || (current.held == 2 && current.lastRead && head.CheckedAt == nil):
				current.held++
			default:
				current.lastRead = head.CheckedAt != nil
				runs[pull] = current
				continue
			}
			current.lastRead = head.CheckedAt != nil
			runs[pull] = current
			held++
		}
	}
	return held
}

func foldColumn[T any](value *T) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprint(*value)
}

func foldRead(ctx context.Context, q store.Queryer, attributor *Attributor, answers HeadAnswers, question foldQuestion) (string, error) {
	args := question.args
	switch question.read {
	case "headsAttributedQuery":
		heads, err := attributor.HeadsAttributedTo(ctx, q, args[0], answers, nil, nil)
		return describeAttributedHeads(heads), err
	case "HeadStoredAt":
		stored, unattributed, err := HeadStoredAt(ctx, q, args[0], args[1], args[2], answers)
		return fmt.Sprintf("stored %t, unattributed for %s %t", stored, args[2], unattributed), err
	case "mergeOfIssueQuery":
		merged, err := attributor.MergeOfIssue(ctx, q, args[0], store.RepositoryWalk{}, answers)
		return fmt.Sprintf("%+v", merged), err
	case "mergeInQuery":
		merged, err := attributor.MergeIn(ctx, q, args[0], args[1], store.RepositoryWalk{}, answers)
		return fmt.Sprintf("%+v", merged), err
	case "NewestPullRequestHead":
		head, found, err := NewestPullRequestHead(ctx, q, args[0], answers)
		return describeNewestHead(head, found), err
	case "LandingOf":
		var repositoryID int64
		if _, err := fmt.Sscan(args[2], &repositoryID); err != nil {
			return "", err
		}
		merged, err := LandingOf(ctx, q, store.RepositoryWalk{Source: args[0], Expected: repositoryID}, args[1], answers)
		return fmt.Sprintf("%+v", merged), err
	case "MergedPullRequestOf":
		var number int
		if _, err := fmt.Sscan(args[1], &number); err != nil {
			return "", err
		}
		merged, found, err := MergedPullRequestOf(ctx, q, args[0], number, store.RepositoryWalk{}, answers)
		return fmt.Sprintf("%+v, %t", merged, found), err
	case "headForRefresh":
		var number int
		if _, err := fmt.Sscan(args[1], &number); err != nil {
			return "", err
		}
		head, found, err := headForRefresh(ctx, q, args[0], number, answers)
		if err != nil {
			return "", err
		}
		value, err := json.Marshal(head)
		return fmt.Sprintf("%s, %t", value, found), err
	}
	return "", fmt.Errorf("no read answers %s", question.read)
}

func describeAttributedHeads(heads []AttributedHead) string {
	described := make([]string, 0, len(heads))
	for _, head := range heads {
		described = append(described, fmt.Sprintf("#%d from %q at %.7s read %s under rule %d updated %s linked %q",
			head.Number, head.HeadRef, head.HeadSHA, describeFoldTime(head.CheckedAt), head.AttributionRule, describeFoldTime(head.EventAt), head.LinkedRepo))
	}
	return "[" + strings.Join(described, "; ") + "]"
}

func describeNewestHead(head NewestHead, found bool) string {
	if !found {
		return "no head"
	}
	return fmt.Sprintf("%s#%d at %.7s", head.Repo, head.Number, head.HeadSHA)
}

func describeFoldTime(moment *time.Time) string {
	if moment == nil {
		return "-"
	}
	return moment.UTC().Format(time.TimeOnly)
}
