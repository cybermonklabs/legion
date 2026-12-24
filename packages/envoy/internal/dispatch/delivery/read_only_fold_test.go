package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type resultsHeadsRead struct {
	read      string
	function  string
	statement string
	text      string
}

var resultsHeadsReads = []resultsHeadsRead{
	{read: "headsAttributedQuery", function: "Attributor.HeadsAttributedTo", statement: "headsAttributedQuery", text: headsAttributedQuery},
	{read: "HeadStoredAt", function: "HeadStoredAt", statement: "headStoredAtQuery", text: headStoredAtQuery},
	{read: "HeadsStoredAt", function: "HeadsStoredAt", statement: "headsStoredAtQuery", text: headsStoredAtQuery},
	{read: "mergeOfIssueQuery", function: "Attributor.MergeOfIssue", statement: "mergeOfIssueQuery", text: mergeOfIssueQuery},
	{read: "mergeInQuery", function: "Attributor.MergeIn", statement: "mergeInQuery", text: mergeInQuery},
	{read: "NewestPullRequestHead", function: "NewestPullRequestHead", statement: "newestPullRequestHeadQuery", text: newestPullRequestHeadQuery},
	{read: "LandingOf", function: "LandingOf", statement: "landingQuery", text: landingQuery},
	{read: "MergedPullRequestOf", function: "MergedPullRequestOf", statement: "mergedPullRequestOfQuery", text: mergedPullRequestOfQuery},
	{read: "headForRefresh", function: "headForRefresh", statement: "headForRefreshQuery", text: headForRefreshQuery},
	{read: "storedHistoryKeysQuery", function: "storedHistoryKeys", statement: "storedHistoryKeysQuery", text: storedHistoryKeysQuery},
}

var answeredReads = []string{
	"headsStatement.query",
	"readMerged",
	"Attributor.ReadPullRequestHead",
	"Attributor.readPullRequestHead",
	"headStandIn.judge",
	"Branches.PrefetchDefaultBranchCommit",
	"Branches.ApplyCommitOnBranch",
	"Branches.readCommitOnBranch",
	"mergeLearnedOnBranch",
	"Attributor.ReadCommitPulls",
	"Attributor.readCommitPulls",
}

var answerShapes = []string{"HeadAnswers", "BranchCarry", "CommitPulls"}

var processHolds = map[string][]string{
	"Branches":        {"mu", "known"},
	"CommitPullReads": {"mu", "holds", "completions"},
	"CommitHistories": {"mu", "held", "order", "size", "bound", "readBound"},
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
				stand := newFoldStandIn(t, pool, history)
				for _, question := range foldQuestions(t, history.steps) {
					before := len(recorder.Statements())
					if _, err := foldRead(ctx, traced, attributor, answers, stand, question); err != nil {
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
	// foldUnmarked is no writer's write: a delivery's complete write with its whole-read marker
	// taken off and the whole-read trigger off, which would judge the row incomplete, so the row
	// is complete with no marker, as 20261224055602's one-time update left a closed row.
	foldUnmarked foldWriter = "a complete row with no marker"
	foldAnswered foldWriter = "an answer of the request"
	// foldRefusedRefresh is the request's refresh of the head's pull request, read at the head's
	// read time, which GitHub refuses (404): the read-only read lays the stamp its refresh answers
	// (ReadPullRequestHead), and the writer's path stamps the row as the writer's refresh does
	// (foldWriterStamp).
	foldRefusedRefresh foldWriter = "a refresh GitHub refused"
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
	wants, stamps, refusals := foldStoredAtWants(), foldStampWants(), foldRefusedWants()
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
			stand := newFoldStandIn(t, pool, history)
			got := map[string]string{}
			for _, question := range questions {
				answer, err := foldRead(ctx, pool, attributor, answers, stand, question)
				if err != nil {
					t.Errorf("%s, the read-only read: %v", question, err)
					continue
				}
				got[question.String()] = answer
			}
			want := foldOracle(t, ctx, pool, attributor, history.steps, stand, questions)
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
			for _, stamp := range stamps[history.name] {
				question := foldQuestion{read: "headForRefresh", args: []string{stamp.repo, fmt.Sprint(stamp.number)}}
				for path, answers := range map[string]map[string]string{"the read-only read": got, "the writer's path": want} {
					if named := "stamp " + describeStamp(stamp.want); !strings.Contains(answers[question.String()], named) {
						t.Errorf("%s: %s answered %s, want %s", question, path, answers[question.String()], named)
					}
				}
			}
			for _, refused := range refusals[history.name] {
				question := foldQuestion{read: "headsAttributedQuery", args: []string{foldIssue}}
				for path, answers := range map[string]map[string]string{"the read-only read": got, "the writer's path": want} {
					heads := strings.Split(strings.Trim(answers[question.String()], "[]"), "; ")
					if !slices.ContainsFunc(heads, func(head string) bool {
						return strings.HasPrefix(head, fmt.Sprintf("#%d ", refused.number)) && strings.Contains(head, fmt.Sprintf(" refused %t ", refused.want))
					}) {
						t.Errorf("%s: %s answered %s, want #%d refused %t", question, path, answers[question.String()], refused.number, refused.want)
					}
				}
			}
		})
	}
}

// TestTheStoredRowsMemoAnswersAsTheWritersPath: one request reads, at each of three commits, the
// stored rows its pull requests' histories stand in from (storedHistoryKeys) through its memo
// (ReadScope), and between the first two learns answers that move one pull request to a new head,
// move another to a new base branch, and leave a third at its stored head and base, each decided by
// a body trailer before the commits, so none read a history. A writer's request stores the answers
// under its context (StoreCommitPulls), and a read-only caller's lays them on the stored rows
// (HeadAnswers.Add). At the second commit each path reads the rows again and answers as its read
// with no scope does, and the two answer alike: the same base branch, rule, proof and commit keys
// for each pull request, so the same keys stand in for each. The third commit reads nothing and
// answers as the second.
//
// The negative controls: a write that drops nothing from the memo, after which the writer's second
// commit answers the rows as they were stored before the answers; an Add that leaves a pull
// request's answers at the version they had (HeadAnswers.version), after which the read-only
// caller's does; and no memo, under which the third commit reads the rows again.
func TestTheStoredRowsMemoAnswersAsTheWritersPath(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedFoldIssues(t, ctx, pool)
	numbers := []int32{5, 6, 7}
	for _, number := range numbers {
		foldWrite(t, ctx, pool, delivered(timed(historyRead(credited(head(int(number), sha(fmt.Sprint(number))), foldIssue), true), at(5), read(10))))
	}
	decided := func(answer PullRequestHead) PullRequestHead {
		return timed(sourced(credited(answer, foldIssue), "title_body"), at(6), read(20))
	}
	learned := CommitPulls{Heads: []PullRequestHead{
		decided(head(5, sha("1"))),
		decided(based(head(6, sha("6")), "release")),
		decided(head(7, sha("7"))),
	}}
	recorder := &storedRowsRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	// ask is the stored rows as one commit's read answers them, and how many statements it read
	// them in.
	ask := func(ctx context.Context, answers HeadAnswers) (string, int) {
		t.Helper()
		recorder.takeAsked()
		stored, err := storedHistoryKeys(ctx, traced, deliveryRepo, numbers, answers)
		if err != nil {
			t.Fatalf("read the stored rows: %v", err)
		}
		return describeStoredHistories(stored), len(recorder.takeAsked())
	}
	readOnly := WithReadScope(ctx, &ReadScope{})
	var answers HeadAnswers
	firstReadOnly, _ := ask(readOnly, answers)
	answers.Add(learned)
	secondReadOnly, reads := ask(readOnly, answers)
	if reads != 1 {
		t.Errorf("the read-only caller's second commit read the stored rows in %d statements, want one: the answers it laid changed them", reads)
	}
	if want, _ := ask(ctx, answers); secondReadOnly != want {
		t.Errorf("the read-only caller's second commit answered\n\t%s\nwant its read with no scope's\n\t%s", secondReadOnly, want)
	}
	if third, reads := ask(readOnly, answers); reads != 0 || third != secondReadOnly {
		t.Errorf("the read-only caller's third commit read the stored rows in %d statements and answered\n\t%s\nwant none and its second commit's\n\t%s",
			reads, third, secondReadOnly)
	}
	scope := &ReadScope{}
	writer := WithReadScope(ctx, scope)
	if firstWriter, _ := ask(writer, HeadAnswers{}); firstWriter != firstReadOnly {
		t.Errorf("the first commit answered the writer\n\t%s\nwant the read-only caller's\n\t%s", firstWriter, firstReadOnly)
	}
	if _, err := StoreCommitPulls(writer, pool, nil, learned, scope); err != nil {
		t.Fatalf("store the answers: %v", err)
	}
	secondWriter, reads := ask(writer, HeadAnswers{})
	if reads != 1 {
		t.Errorf("the writer's second commit read the stored rows in %d statements, want one: its own writes changed them", reads)
	}
	if want, _ := ask(ctx, HeadAnswers{}); secondWriter != want {
		t.Errorf("the writer's second commit answered\n\t%s\nwant its read with no scope's\n\t%s", secondWriter, want)
	}
	if secondWriter != secondReadOnly {
		t.Errorf("the second commit answered the writer\n\t%s\nwant the read-only caller's\n\t%s", secondWriter, secondReadOnly)
	}
	if secondWriter == firstReadOnly {
		t.Errorf("setup: the answers changed none of the stored rows: %s", secondWriter)
	}
	if third, reads := ask(writer, HeadAnswers{}); reads != 0 || third != secondWriter {
		t.Errorf("the writer's third commit read the stored rows in %d statements and answered\n\t%s\nwant none and its second commit's\n\t%s",
			reads, third, secondWriter)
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

// foldStamp is the stamp a history's row of pull request number of repo must hold on both paths
// once the request's answers are laid on (headForRefresh): the read that left its attribution
// incomplete, zero for none.
type foldStamp struct {
	repo   string
	number int
	want   EarlierRead
}

// foldStampWants is the stamps the histories that lay a stamped answer must end with, by history.
func foldStampWants() map[string][]foldStamp {
	return map[string][]foldStamp{
		"an incomplete answer at the same head and base over a row a history read decided": {
			{deliveryRepo, 5, foldFailedRead("read-b", 6)},
		},
		"a stamped incomplete answer over a complete row": {
			{deliveryRepo, 5, foldFailedRead("read-b", 6)},
		},
		"a run of stamped incomplete answers equal but for their stamps' moments": {
			{deliveryRepo, 5, foldFailedRead("read-b", 22)},
		},
		"an older stamped incomplete answer over a stamped incomplete row": {
			{deliveryRepo, 5, foldFailedRead("read-a", 3)},
		},
		"a refused read's stamp of an incomplete row": {
			{deliveryRepo, 5, foldFailedRead("read-b", 20)},
		},
		"a cut body's copy of the row's own second over a proven row": {
			{deliveryRepo, 5, foldFailedRead("the delivery", 11)},
		},
		"a complete answer over a stamped incomplete row": {
			{deliveryRepo, 5, EarlierRead{}},
		},
		"a refused read's stamp of a complete row with no marker": {
			{deliveryRepo, 5, EarlierRead{Cause: foldWholeReadJudgement}},
		},
	}
}

// foldRefused is whether a history's head of deliveryRepo's pull request number, among foldIssue's
// (headsAttributedQuery), must read refused, its stamp made at its read time, on both paths.
type foldRefused struct {
	number int
	want   bool
}

// foldRefusedWants is the refusals the histories that stamp a row must end with, by history: a
// refused read's stamp, whose moment is the row's read time, and a copy that keeps the row's read
// time beside a stamp of its own moment.
func foldRefusedWants() map[string][]foldRefused {
	return map[string][]foldRefused{
		"a refused read's stamp of an incomplete row":                 {{5, true}},
		"a cut body's copy of the row's own second over a proven row": {{5, false}},
		"a refused read's stamp of a complete row with no marker":     {{5, false}},
	}
}

func foldHistories() []foldHistory {
	return []foldHistory{
		{"a writer's row and no answer", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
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
		// A delivery's write that read the whole history at sha 1 on main, whose commit trailer
		// decided the credit; the request's answer at that head and base is incomplete. The writer
		// stores it as any incomplete write: incomplete, with no marker, not history decided,
		// stamped with the answer's read and unread, and so must the read-only laying.
		{"an incomplete answer at the same head and base over a row a history read decided", []foldStep{
			delivered(timed(historyRead(credited(head(5, sha("1")), foldIssue), true), at(5), read(10))),
			answered(timed(stamped(incomplete(head(5, sha("1"))), "read-b", 6), at(6), nil)),
		}},
		// The request's read fails a complete row's history at a new head: the row takes the
		// answer's stamp.
		{"a stamped incomplete answer over a complete row", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(timed(stamped(incomplete(head(5, sha("2"))), "read-b", 6), at(6), nil)),
		}},
		// Three answers of one read's failures, equal but for their stamps' moments: the request
		// holds the first and one answer carrying the last moment, which the row ends with.
		{"a run of stamped incomplete answers equal but for their stamps' moments", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			answered(timed(stamped(incomplete(head(5, sha("2"))), "read-b", 20), at(6), nil)),
			answered(timed(stamped(incomplete(head(5, sha("2"))), "read-b", 21), at(6), nil)),
			answered(timed(stamped(incomplete(head(5, sha("2"))), "read-b", 22), at(6), nil)),
		}},
		// An intake left the row incomplete; the request's answer is older, so the event-time
		// guard refuses it, and the row keeps the intake's stamp.
		{"an older stamped incomplete answer over a stamped incomplete row", []foldStep{
			delivered(timed(stamped(incomplete(credited(head(5, sha("2")), foldIssue)), "read-a", 3), at(3), nil)),
			answered(timed(stamped(incomplete(head(5, sha("1"))), "read-b", 20), at(2), nil)),
		}},
		// A complete answer clears the stamp an intake left.
		{"a complete answer over a stamped incomplete row", []foldStep{
			delivered(timed(stamped(incomplete(credited(head(5, sha("2")), foldIssue)), "read-a", 3), at(3), nil)),
			answered(timed(credited(head(5, sha("2")), foldIssue), at(4), read(20))),
		}},
		// A complete write credited the row to the issue, and an intake then left it incomplete,
		// keeping the issue; the request's refresh of it, which GitHub refused, stamps it read with
		// that read, both at minute 20, as a read-only caller's stamp answers the row
		// (ReadPullRequestHead): the row reads refused on both paths.
		{"a refused read's stamp of an incomplete row", []foldStep{
			delivered(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			delivered(timed(stamped(incomplete(head(5, sha("1"))), "read-a", 3), at(3), nil)),
			answered(timed(stamped(incomplete(head(5, sha("1"))), "read-b", 20), at(3), read(20))),
		}},
		// A complete row of a source a history can change that holds no whole-read marker; the
		// request's refresh of it, which GitHub refused, at minute 20. The writer's stamp is an
		// update, which the whole-read trigger judges: the row ends incomplete at a rule of at most
		// 18, stamped with the trigger's judgement and no read (pull_request_heads_whole_read), and
		// not refused; the read-only stamp must answer the row so.
		{"a refused read's stamp of a complete row with no marker", []foldStep{
			unmarked(timed(credited(head(5, sha("1")), foldIssue), at(1), read(10))),
			refusedRefresh(timed(credited(head(5, sha("1")), foldIssue), at(1), read(20))),
		}},
		// A whole read proved the row, read at minute 10; the intake's copy of an envelope of the row's
		// own second whose body the listener cut leaves it incomplete, keeping its read time, with a
		// stamp of minute 11: no refusal, on either path. The request's answer of another pull
		// request makes the read-only read lay its answers.
		{"a cut body's copy of the row's own second over a proven row", []foldStep{
			delivered(timed(historyRead(credited(head(5, sha("1")), foldIssue), true), at(5), read(10))),
			delivered(copied(timed(stamped(incomplete(head(5, sha("1"))), "the delivery", 11), at(5), nil))),
			answered(timed(credited(head(6, sha("6")), foldIssue), at(1), read(20))),
		}},
		// The same, but a link decided the credit after the whole read: the keys stay, the credit is
		// no history's, and the incomplete answer applies.
		{"an incomplete answer over a row whose keys were kept while a link decided it", []foldStep{
			delivered(timed(historyRead(credited(head(5, sha("1")), foldIssue), true), at(5), read(10))),
			delivered(timed(sourced(credited(head(5, sha("1")), foldIssue), "external_link"), at(6), read(11))),
			answered(timed(incomplete(head(5, sha("1"))), at(7), nil)),
		}},
		// The same, but a body trailer at the same head and base decided the credit after the whole
		// read: the keys stay, history_decided is false, and the incomplete answer applies.
		{"an incomplete answer over a row whose keys stayed while a body trailer decided it", []foldStep{
			delivered(timed(historyRead(credited(head(5, sha("1")), foldIssue), true), at(5), read(10))),
			delivered(timed(sourced(credited(head(5, sha("1")), foldIssue), "title_body"), at(6), read(11))),
			answered(timed(incomplete(head(5, sha("1"))), at(7), nil)),
		}},
		// A row a history read decided on main; the request's incomplete read is at the same head
		// on another base branch, so the base moved and the answer applies.
		{"an incomplete answer at the same head on another base over a row a history read decided", []foldStep{
			delivered(timed(historyRead(credited(head(5, sha("1")), foldIssue), true), at(5), read(10))),
			answered(timed(based(incomplete(head(5, sha("1"))), "release"), at(6), nil)),
		}},
		// Pull request 8, which no issue links, so its commits decide (foldGitHubOf): a delivery's
		// whole read at sha 1, whose keys name foldIssue; the request's whole read at sha 2, whose
		// history names no issue. The old head's keys stand in for nothing at the new head: the
		// writer's write keeps the new head's keys, and the read-only read answers the new head's
		// history from the request's memo, so both credit nobody with no history call.
		{"a whole-read answer at a new head over a row whose keys are of the old head", []foldStep{
			delivered(timed(historyRead(credited(head(8, sha("1")), foldIssue), true), at(5), read(10))),
			answered(timed(historyRead(head(8, sha("2")), true), at(6), read(20))),
		}},
		// A delivery's whole read at sha 1 on main, whose keys name foldIssue; the request's complete
		// read at sha 1 on release, which a body trailer decided before the commits, so it read no
		// history. The base moved, so the writer's write keeps no keys, and only the base keeps the
		// stored keys from standing in at release, where the history names no issue.
		{"a complete answer at the same head on another base over a row whose keys name an issue", []foldStep{
			delivered(timed(historyRead(credited(head(8, sha("1")), foldIssue), true), at(5), read(10))),
			answered(timed(based(sourced(credited(head(8, sha("1")), foldIssue), "title_body"), "release"), at(6), read(20))),
		}},
		// A delivery's whole read at sha 1, whose keys name foldIssue; then the request's complete
		// answers at sha 2 and back at sha 1, each decided by a body trailer before the commits, so
		// neither read the history. The writer's write at sha 2 drops the keys and its write back at
		// sha 1 keeps none, so the read-only laying keeps none either (laid_heads' keys_kept), though
		// its last answer has the stored row's head and base: both sides read the history at sha 1,
		// which names no issue, and credit nobody.
		{"answers that move the head away and back over a row whose keys name an issue", []foldStep{
			delivered(timed(historyRead(credited(head(8, sha("1")), foldIssue), true), at(5), read(10))),
			answered(timed(sourced(credited(head(8, sha("2")), foldIssue), "title_body"), at(6), read(20))),
			answered(timed(sourced(credited(head(8, sha("1")), foldIssue), "title_body"), at(7), read(21))),
		}},
		// No row; the request's whole read at sha 1, whose history names foldIssue in a commit
		// trailer, before a later read of the same pull request: the read-only read takes the
		// history from the request's memo, the writer's its stored keys, and neither calls GitHub.
		{"an answer of the request that read the history before a later read of the pull request", []foldStep{
			answered(timed(historyRead(credited(head(8, sha("1")), foldIssue), true), at(5), read(20))),
		}},
	}
}

// historyRead is head written from a whole history read, whose keys name its issue where it has
// one, decided by that history where decided says so.
func historyRead(head PullRequestHead, decided bool) PullRequestHead {
	keys := &commitKeys{trailers: []string{}, mentions: []string{}}
	if head.IssueKey != nil {
		keys.trailers, keys.mentions = []string{*head.IssueKey}, []string{*head.IssueKey}
	}
	head.historyKeys, head.historyDecided = keys, decided
	return head
}

// sourced is head credited by source, a source decided before the commits, so no history decided it.
func sourced(head PullRequestHead, source string) PullRequestHead {
	head.AttributionSource, head.historyKeys, head.historyDecided = source, nil, false
	return head
}

// based is head on the base branch base.
func based(head PullRequestHead, base string) PullRequestHead {
	head.BaseRef = base
	return head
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
		case foldRefusedRefresh:
			answering = true
			for _, head := range step.pulls.Heads {
				answers.Add(foldReadOnlyStamp(t, ctx, pool, answers, head))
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

// foldStampRead is the id of the read a refused refresh's step makes, on both paths.
const foldStampRead = "read-b"

// foldWholeReadJudgement is the cause the whole-read trigger stamps on a row it judges incomplete
// (pull_request_heads_whole_read), with no read and at its write's moment.
const foldWholeReadJudgement = "judged before the whole commit-history read"

// foldRefusingGitHub is a client of a GitHub that answers 404 for every pull request.
func foldRefusingGitHub(t *testing.T) *githubapp.Client {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	return fake.newTestClient()
}

// foldReadOnlyStamp is the read-only refresh of head's pull request at head's read time, with the
// request's answers so far, which GitHub refuses: the stamp ReadPullRequestHead answers.
func foldReadOnlyStamp(t *testing.T, ctx context.Context, pool *store.Pool, answers HeadAnswers, head PullRequestHead) CommitPulls {
	t.Helper()
	pulls, err := NewAttributor().ReadPullRequestHead(WithReadID(ctx, foldStampRead), pool, foldRefusingGitHub(t), nil,
		head.Repo, head.Number, *head.CheckedAt, answers)
	if !errors.Is(err, ErrPullRequestNotFound) || len(pulls.Heads) != 1 {
		t.Fatalf("the read-only refresh of %s#%d answered %+v and %v, want the row's stamp and GitHub's refusal", head.Repo, head.Number, pulls.Heads, err)
	}
	return pulls
}

// foldWriterStamp is the writer's refresh of head's pull request at head's read time, in tx, which
// GitHub refuses: the refresh's read (readPullRequestHead), then MarkPullRequestHeadChecked's
// statement with the arguments the refresh passes it (freshPullRequestHead).
func foldWriterStamp(t *testing.T, ctx context.Context, pool *store.Pool, tx pgx.Tx, head PullRequestHead) {
	t.Helper()
	ctx = WithReadID(ctx, foldStampRead)
	now := *head.CheckedAt
	read, stamp, err := NewAttributor().readPullRequestHead(ctx, noPageWaits{}, silentLog, pool, foldRefusingGitHub(t), nil, HeadAnswers{},
		head.Repo, head.Number, now, false, false)
	if !stamp || !errors.Is(read.refusal, ErrPullRequestNotFound) {
		t.Fatalf("the writer's refresh of %s#%d read %+v, %t, %v; want GitHub's refusal to stamp", head.Repo, head.Number, read, stamp, err)
	}
	var named bool
	if err := tx.QueryRow(ctx, stampPullRequestHeadChecked+"\n\treturning "+stampNamesRead, head.Repo, head.Number, now,
		AttributionRuleVersion, ReadIDOf(ctx), causeText(errors.Join(read.refusal, err))).Scan(&named); err != nil {
		t.Fatalf("the writer's stamp of %s#%d: %v", head.Repo, head.Number, err)
	}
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

// foldFailedRead is the read by that failed a history at(minute).
func foldFailedRead(by string, minute int) EarlierRead {
	return EarlierRead{By: by, At: at(minute), Cause: "the history read of " + by + " failed"}
}

// stamped is head from a read whose attribution by's read at(minute) left incomplete
// (foldFailedRead).
func stamped(head PullRequestHead, by string, minute int) PullRequestHead {
	head.incomplete = foldFailedRead(by, minute)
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

// copied is head as an event's copy of the pull request writes it (PullRequestHead.FromEvent).
func copied(head PullRequestHead) PullRequestHead {
	head.FromEvent = true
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

// unmarked is a step that stores head complete with no whole-read marker (foldUnmarked).
func unmarked(head PullRequestHead) foldStep {
	return foldStep{writer: foldUnmarked, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
}

// refusedRefresh is the request's refresh of head's pull request at head's read time, which GitHub
// refuses (foldRefusedRefresh).
func refusedRefresh(head PullRequestHead) foldStep {
	return foldStep{writer: foldRefusedRefresh, pulls: CommitPulls{Heads: []PullRequestHead{head}}}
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
		if _, err := StoreCommitPulls(ctx, pool, nil, step.pulls, nil); err != nil {
			t.Fatalf("%s: %v", step.writer, err)
		}
	case foldLegacyRule:
		for _, head := range step.pulls.Heads {
			stampLegacyAttributionRule(t, ctx, pool, head.Repo, head.Number)
		}
	case foldUnmarked:
		for _, head := range step.pulls.Heads {
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatalf("%s of %s#%d: %v", step.writer, head.Repo, head.Number, err)
			}
			for _, statement := range []struct {
				sql  string
				args []any
			}{
				{`alter table pull_request_heads disable trigger pull_request_heads_whole_read`, nil},
				{`update pull_request_heads set attribution_whole_read_at = null where repo = $1 and number = $2`, []any{head.Repo, head.Number}},
				{`alter table pull_request_heads enable trigger pull_request_heads_whole_read`, nil},
			} {
				if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
					t.Fatalf("%s of %s#%d: %v", step.writer, head.Repo, head.Number, err)
				}
			}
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
		case "HeadsStoredAt":
			for _, issue := range []string{foldIssue, foldLinkingIssue} {
				questions = append(questions, foldStoredAtCommits(steps, read.read, issue)...)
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
						questions = append(questions, foldQuestion{read: read.read, args: key[:]})
					}
				}
			}
		case "storedHistoryKeysQuery":
			asked := map[[4]string]bool{}
			for _, step := range steps {
				for _, head := range step.pulls.Heads {
					key := [4]string{head.Repo, fmt.Sprint(head.Number), head.HeadSHA, head.BaseRef}
					if !asked[key] {
						asked[key] = true
						questions = append(questions, foldQuestion{read: read.read, args: key[:]})
					}
				}
			}
		default:
			t.Fatalf("the fold test asks nothing of the read %s", read.read)
		}
	}
	return questions
}

// foldStoredAtCommits is read's question, for issue, of every commit a step names a head at in
// each repository, one question for each spelling of a repository the steps name: its
// arguments are the repository, issue, and then the commits, each once, in the order the steps
// name them.
func foldStoredAtCommits(steps []foldStep, read, issue string) []foldQuestion {
	var questions []foldQuestion
	place := map[string]int{}
	for _, step := range steps {
		for _, head := range step.pulls.Heads {
			index, held := place[head.Repo]
			if !held {
				index = len(questions)
				place[head.Repo] = index
				questions = append(questions, foldQuestion{read: read, args: []string{head.Repo, issue}})
			}
			if !slices.Contains(questions[index].args[2:], head.HeadSHA) {
				questions[index].args = append(questions[index].args, head.HeadSHA)
			}
		}
	}
	return questions
}

func foldOracle(t *testing.T, ctx context.Context, pool *store.Pool, attributor *Attributor, steps []foldStep, stand *foldStandIn, questions []foldQuestion) map[string]string {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the oracle's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for index, step := range steps {
		for _, head := range step.pulls.Heads {
			switch step.writer {
			case foldAnswered:
				if _, err := upsertPullRequestHeadInTx(ctx, tx, nil, head); err != nil {
					t.Fatalf("the oracle's step %d, %s of %s#%d: %v", index, step.writer, head.Repo, head.Number, err)
				}
			case foldRefusedRefresh:
				foldWriterStamp(t, ctx, pool, tx, head)
			}
		}
	}
	answers := map[string]string{}
	for _, question := range questions {
		answer, err := foldRead(ctx, tx, attributor, HeadAnswers{}, stand, question)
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
		if step.writer == foldRefusedRefresh {
			for _, head := range step.pulls.Heads {
				runs[fmt.Sprintf("%s#%d", strings.ToLower(head.Repo), head.Number)] = run{answer: string(foldRefusedRefresh), held: 1, lastRead: true}
				held++
			}
			continue
		}
		if step.writer != foldAnswered {
			continue
		}
		for _, head := range step.pulls.Heads {
			pull := fmt.Sprintf("%s#%d", strings.ToLower(head.Repo), head.Number)
			wholeRead, historyRead, historyDecided := head.laidProof()
			stampedBy, stampedCause, _ := head.laidStamp()
			answer := fmt.Sprintf("%s %s %s %s %s %s %t %s %t %t %t %s %s", head.Repo, head.HeadSHA, head.BaseRef, head.State,
				foldColumn(head.IssueKey), head.AttributionSource, head.AttributionComplete, foldColumn(head.EventAt),
				wholeRead, historyRead, historyDecided, foldColumn(stampedBy), foldColumn(stampedCause))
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

func foldRead(ctx context.Context, q store.Queryer, attributor *Attributor, answers HeadAnswers, stand *foldStandIn, question foldQuestion) (string, error) {
	args := question.args
	switch question.read {
	case "headsAttributedQuery":
		heads, err := attributor.HeadsAttributedTo(ctx, q, args[0], answers)
		return describeAttributedHeads(heads), err
	case "HeadStoredAt":
		heads, err := HeadStoredAt(ctx, q, args[0], args[1], args[2], answers)
		return describeStoredHeads(heads, args[2]), err
	case "HeadsStoredAt":
		heads, err := HeadsStoredAt(ctx, q, args[0], args[2:], args[1], answers)
		commits := make([]string, len(args)-2)
		for index, sha := range args[2:] {
			commits[index] = fmt.Sprintf("%.7s %s", sha, describeStoredHeads(heads[sha], args[1]))
		}
		return strings.Join(commits, "; "), err
	case "mergeOfIssueQuery":
		merged, err := attributor.MergeOfIssue(ctx, q, args[0], answers)
		return fmt.Sprintf("%+v", merged), err
	case "mergeInQuery":
		merged, err := attributor.MergeIn(ctx, q, args[0], args[1], answers)
		return fmt.Sprintf("%+v", merged), err
	case "NewestPullRequestHead":
		head, found, err := NewestPullRequestHead(ctx, q, args[0], answers)
		return describeNewestHead(head, found), err
	case "LandingOf":
		merged, err := LandingOf(ctx, q, args[0], args[1], answers)
		return fmt.Sprintf("%+v", merged), err
	case "MergedPullRequestOf":
		var number int
		if _, err := fmt.Sscan(args[1], &number); err != nil {
			return "", err
		}
		merged, found, err := MergedPullRequestOf(ctx, q, args[0], number, answers)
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
		if err != nil || !found {
			return fmt.Sprintf("%s, %t", value, found), err
		}
		return fmt.Sprintf("%s, %t, proof %+v, stamp %s", value, found, *head.stamp, describeStamp(head.incomplete)), nil
	case "storedHistoryKeysQuery":
		return stand.attribute(ctx, q, attributor, answers, question.args)
	}
	return "", fmt.Errorf("no read answers %s", question.read)
}

// describeStoredHeads is the rows a stored-heads read answered at one commit, as the fold test
// compares them: whether any is stored there, whether one is unattributed for issue, and each row
// with its stamp.
func describeStoredHeads(heads []StoredHead, issue string) string {
	unattributed := slices.ContainsFunc(heads, func(head StoredHead) bool { return head.Unattributed })
	rows := make([]string, len(heads))
	for index, head := range heads {
		rows[index] = fmt.Sprintf("#%d unattributed %t stamp %s", head.Number, head.Unattributed, describeStamp(head.Incomplete))
	}
	return fmt.Sprintf("stored %t, unattributed for %s %t, rows [%s]", len(heads) > 0, issue, unattributed, strings.Join(rows, "; "))
}

// foldStandIn is the GitHub stand-in of one fold history's commit-pulls questions
// (storedHistoryKeysQuery): GitHub's answer for a pull request at a head and base names its own
// repository as the head's and no source stronger than the commits, and lists the history at that
// head (foldGitHubOf), so where no stored keys and no request's memo answer it, the attribution
// reads it, one call. A question reads the stored rows on the queryer it is asked on, one
// statement, and attributes on the history's untraced pool through the stand-in, which counts the
// history calls.
type foldStandIn struct {
	pool   *store.Pool
	client *githubapp.Client
	github foldGitHub
	steps  []foldStep
	calls  atomic.Int32
	mu     sync.Mutex
	head   string
}

// foldGitHub is what a fold history's stand-in lists as each head's history, by the head; a head it
// names nothing for lists two commits that name no issue.
type foldGitHub struct {
	histories map[string][]string
}

// foldGitHubOf is the stand-in's history at each head, by the history's name: the histories whose
// question reaches the commits, of pull request 8, which no issue links.
func foldGitHubOf(name string) foldGitHub {
	trailed := []string{"the work\n\nDispatch: " + foldIssue}
	return map[string]foldGitHub{
		"a whole-read answer at a new head over a row whose keys are of the old head": {
			histories: map[string][]string{sha("1"): trailed},
		},
		"an answer of the request that read the history before a later read of the pull request": {
			histories: map[string][]string{sha("1"): trailed},
		},
	}[name]
}

func newFoldStandIn(t *testing.T, pool *store.Pool, history foldHistory) *foldStandIn {
	t.Helper()
	stand := &foldStandIn{pool: pool, github: foldGitHubOf(history.name), steps: history.steps}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		stand.calls.Add(1)
		messages := stand.historyAt(stand.asked())
		commits := make([]githubapp.Commit, len(messages))
		for i, message := range messages {
			commits[i] = githubapp.Commit{SHA: fmt.Sprintf("%040x", i+1), Message: message}
		}
		writeListPage(t, w, r, commits)
	})
	stand.client = fake.newTestClient()
	return stand
}

func (s *foldStandIn) asked() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.head
}

func (s *foldStandIn) historyAt(head string) []string {
	if messages, held := s.github.histories[head]; held {
		return messages
	}
	return []string{"a step of the work", "another step of the work"}
}

// reads is a memo of one request's history reads of its own, seeded as headCommitMessages.commitReads
// seeds one, with the stand-in's history at each head an answer of the history's request read the
// whole history at: no question's read fills another's.
func (s *foldStandIn) reads() *CommitMessageReads {
	done := make(chan struct{})
	close(done)
	reads := &CommitMessageReads{reads: map[historyKey]*commitMessageRead{}}
	for _, step := range s.steps {
		if step.writer != foldAnswered {
			continue
		}
		for _, head := range step.pulls.Heads {
			if head.historyKeys != nil {
				reads.reads[historyKey{repo: strings.ToLower(head.Repo), number: head.Number, head: head.HeadSHA}] = &commitMessageRead{done: done, messages: s.historyAt(head.HeadSHA)}
			}
		}
	}
	return reads
}

// attribute is a commit-pulls read's attribution of the pull request args name, its repository, its
// number, its head and its base: the stored rows read on q with answers (storedHistoryKeys), then
// the attribution of GitHub's answer for it, whose stored keys stand in for its history where that
// row holds them at that head and base, and whose history the request's memo (reads) answers
// where it holds it. The answer names the credit, its source, its completeness and the history
// calls it made.
func (s *foldStandIn) attribute(ctx context.Context, q store.Queryer, attributor *Attributor, answers HeadAnswers, args []string) (string, error) {
	repo, head, base := args[0], args[2], args[3]
	var number int
	if _, err := fmt.Sscan(args[1], &number); err != nil {
		return "", err
	}
	stored, err := storedHistoryKeys(ctx, q, repo, []int32{int32(number)}, answers)
	if err != nil {
		return "", err
	}
	answer, err := json.Marshal(map[string]any{
		"number": number, "title": fmt.Sprintf("Pull request %d", number), "body": "", "state": "open",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "updated_at": "2026-11-20T09:30:00Z",
		"head": map[string]any{"ref": "legion/work", "sha": head, "repo": map[string]any{"full_name": repo}},
		"base": map[string]any{"ref": base, "repo": map[string]any{"full_name": repo}},
	})
	if err != nil {
		return "", err
	}
	var payload pullRequestPayload
	if err := json.Unmarshal(answer, &payload); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.head = head
	s.mu.Unlock()
	before := s.calls.Load()
	attributed, err := attributor.attributePayload(ctx, noPageWaits{}, silentLog, s.pool, s.client, s.reads(), false,
		tokenFor(ctx, s.client, repo), repo, storedHead{}, payload, stored[number].keysFor(payload))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("credits %q from %s, complete %t, %d history calls",
		creditedTo(attributed.issueKey), attributed.source, attributed.complete, s.calls.Load()-before), nil
}

func describeAttributedHeads(heads []AttributedHead) string {
	described := make([]string, 0, len(heads))
	for _, head := range heads {
		described = append(described, fmt.Sprintf("#%d from %q at %.7s read %s updated %s linked %q rule %d proven %t refused %t stamp %s",
			head.Number, head.HeadRef, head.HeadSHA, describeFoldTime(head.CheckedAt), describeFoldTime(head.EventAt), head.LinkedRepo,
			head.AttributionRule, head.Proven, head.Refused, describeStamp(head.Incomplete)))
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

// describeStamp is the stamp of the read that left a row's attribution incomplete in short: its
// id, its cause and its moment in UTC, "-" for none. The whole-read trigger's judgement is stamped
// at its write's moment, which a read-only read, writing nothing, has none of, so its moment is
// left out.
func describeStamp(read EarlierRead) string {
	at := "-"
	switch {
	case read.Cause == foldWholeReadJudgement:
		at = "its write's"
	case !read.At.IsZero():
		at = read.At.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("{by %q, cause %q, at %s}", read.By, read.Cause, at)
}
