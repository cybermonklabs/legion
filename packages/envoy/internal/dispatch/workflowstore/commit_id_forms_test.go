package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The custody snapshot takes commit ids of either form, 40 lowercase hex digits in a SHA-1
// repository and 64 in a SHA-256 one, and pairs only ids of one form. No test here opens a
// database: the snapshot is built in memory, and a store read is given a fake Queryer whose rows
// hold the values Postgres would scan.

const commitIDFormsRepo = "acme/widgets"

func commitIDFormsReviewWorkflow(head, base, previousCommit string) (*TaskWorkflow, *TaskAttempt, *report.Placement) {
	reviewer := report.AttemptPlanTask{ID: "review", Role: "reviewer"}
	previous := TaskAttempt{ID: "prev", TaskKey: "review", Definition: reviewer,
		Report:   &report.Receipt{ID: "receipt-1", Run: "prev", Launch: 1, Facts: report.Facts{Commit: previousCommit}},
		Launches: []AttemptLaunch{{Number: 1, Placement: &report.Placement{Repository: commitIDFormsRepo, PullRequest: 7, Revision: previousCommit}}}}
	current := TaskAttempt{ID: "cur", TaskKey: "review", Definition: reviewer, Previous: "prev"}
	w := &TaskWorkflow{byAttempt: map[string]taskAttemptState{"prev": {index: 0}, "cur": {index: 1}}}
	w.Attempts = []TaskAttempt{previous, current}
	w.PullRequests = []TaskPull{{Repository: commitIDFormsRepo, Number: 7, Head: head, HeadRepository: commitIDFormsRepo, BaseCommit: base}}
	return w, w.Attempt("cur"), &report.Placement{Repository: commitIDFormsRepo, PullRequest: 7, Revision: head}
}

func TestCommitIDFormsReviewComparisonSubject(t *testing.T) {
	t.Parallel()
	a40, b40, d40 := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("d", 40)
	a64, b64, d64 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("d", 64)
	for _, tc := range []struct {
		name, head, base, previous string
		wantBase, wantPrevious     string
	}{
		{name: "sha1", head: a40, base: b40, previous: d40, wantBase: b40, wantPrevious: d40},
		{name: "sha256", head: a64, base: b64, previous: d64, wantBase: b64, wantPrevious: d64},
		{name: "base 40 with head 64", head: a64, base: b40, previous: d64, wantPrevious: d64},
		{name: "base 64 with head 40", head: a40, base: b64, previous: d40, wantPrevious: d40},
		{name: "previous 40 with head 64", head: a64, base: b64, previous: d40, wantBase: b64},
		{name: "previous 64 with head 40", head: a40, base: b40, previous: d64, wantBase: b40},
		{name: "uppercase base 64", head: a64, base: strings.Repeat("B", 64), previous: d64, wantPrevious: d64},
		{name: "uppercase previous 64", head: a64, base: b64, previous: strings.Repeat("D", 64), wantBase: b64},
		{name: "39 digits", head: strings.Repeat("a", 39), base: strings.Repeat("b", 39), previous: strings.Repeat("d", 39)},
		{name: "63 digits", head: strings.Repeat("a", 63), base: strings.Repeat("b", 63), previous: strings.Repeat("d", 63)},
		{name: "65 digits", head: strings.Repeat("a", 65), base: strings.Repeat("b", 65), previous: strings.Repeat("d", 65)},
		{name: "zero base and previous 64", head: a64, base: strings.Repeat("0", 64), previous: strings.Repeat("0", 64)},
		{name: "zero base and previous 40", head: a40, base: strings.Repeat("0", 40), previous: strings.Repeat("0", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, a, placement := commitIDFormsReviewWorkflow(tc.head, tc.base, tc.previous)
			got := w.ReviewComparisonSubject(a, placement)
			want := report.ReviewComparison{Repository: commitIDFormsRepo, PullRequest: 7, Head: tc.head, Base: tc.wantBase,
				PreviousReceipt: "receipt-1", Previous: tc.wantPrevious, State: report.ReviewComparisonUnavailable}
			if got == nil || !report.SameReviewComparison(got, &want) {
				t.Fatalf("ReviewComparisonSubject(head %d, base %d, previous %d digits) = %+v, want %+v",
					len(tc.head), len(tc.base), len(tc.previous), got, want)
			}
		})
	}
}

func TestCommitIDFormsAcceptedCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, result, end string
		want              bool
	}{
		{name: "sha1", result: ResultPassed, end: strings.Repeat("a", 40), want: true},
		{name: "sha256", result: ResultPassed, end: strings.Repeat("a", 64), want: true},
		{name: "sha256 not passed", result: "failed", end: strings.Repeat("a", 64)},
		{name: "uppercase 64", result: ResultPassed, end: strings.Repeat("A", 64)},
		{name: "uppercase 40", result: ResultPassed, end: strings.Repeat("A", 40)},
		{name: "39 digits", result: ResultPassed, end: strings.Repeat("a", 39)},
		{name: "63 digits", result: ResultPassed, end: strings.Repeat("a", 63)},
		{name: "65 digits", result: ResultPassed, end: strings.Repeat("a", 65)},
		// AcceptedCommit checks the form only: a zero id is taken at both lengths alike.
		{name: "zero 40", result: ResultPassed, end: strings.Repeat("0", 40), want: true},
		{name: "zero 64", result: ResultPassed, end: strings.Repeat("0", 64), want: true},
	} {
		got, ok := AcceptedCommit(Step{Result: tc.result, EndCommit: tc.end})
		wantCommit := ""
		if tc.want {
			wantCommit = tc.end
		}
		if ok != tc.want || got != wantCommit {
			t.Errorf("%s: AcceptedCommit(%s, %d digits %q) = %q, %t; want %q, %t", tc.name, tc.result, len(tc.end), tc.end, got, ok, wantCommit, tc.want)
		}
	}
}

func TestCommitIDFormsUndeliveredPositionalMerges(t *testing.T) {
	t.Parallel()
	a40, a64 := strings.Repeat("a", 40), strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, accepted, merged string
		delivered              bool
	}{
		{name: "sha1", accepted: a40, merged: a40, delivered: true},
		{name: "sha256", accepted: a64, merged: a64, delivered: true},
		{name: "accepted 40-digit prefix of merged 64", accepted: a40, merged: a64},
		{name: "accepted 64 over merged 40-digit prefix", accepted: a64, merged: a40},
		{name: "uppercase accepted 64", accepted: strings.Repeat("A", 64), merged: a64},
		{name: "accepted 63 digits", accepted: strings.Repeat("a", 63), merged: strings.Repeat("a", 63)},
		{name: "accepted 65 digits", accepted: strings.Repeat("a", 65), merged: strings.Repeat("a", 65)},
		// This path compares the accepted commit with the merged head; it refuses no zero id,
		// at either length.
		{name: "zero 40", accepted: strings.Repeat("0", 40), merged: strings.Repeat("0", 40), delivered: true},
		{name: "zero 64", accepted: strings.Repeat("0", 64), merged: strings.Repeat("0", 64), delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &TaskWorkflow{Plan: &Plan{Generation: 1, Tasks: []PlanTask{{ID: "t1", Steps: []string{"implementer"}}}}}
			w.positionalSteps = []StepRead{{Step: Step{ID: "s1", Task: "t1", Kind: StepKindStep, Role: "implementer", Generation: 1, Place: 1,
				Result: ResultPassed, EndCommit: tc.accepted, PullRequest: &StepPullRequest{Repo: commitIDFormsRepo, Number: 7},
				MadeBy: model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}}}}
			w.PullRequests = []TaskPull{{Repository: commitIDFormsRepo, Number: 7, Head: tc.merged, State: "merged", Protected: true}}
			var want []string
			if !tc.delivered {
				want = []string{"t1"}
			}
			if got := w.UndeliveredPositionalMerges(); !slices.Equal(got, want) {
				t.Fatalf("UndeliveredPositionalMerges(accepted %d digits, merged %d digits) = %q, want %q", len(tc.accepted), len(tc.merged), got, want)
			}
		})
	}
}

// commitIDFormsRow is one row of a fake store read. Scan sets each destination to the value the row
// holds, which must have the destination's type, and decodes a json.RawMessage as pgx decodes json.
type commitIDFormsRow struct {
	values []any
	err    error
}

func (r commitIDFormsRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("fake row: scan into %d destinations, the row holds %d values", len(dest), len(r.values))
	}
	for i, d := range dest {
		target := reflect.ValueOf(d).Elem()
		switch v := r.values[i].(type) {
		case json.RawMessage:
			if err := json.Unmarshal(v, d); err != nil {
				return fmt.Errorf("fake row: decode value %d: %w", i, err)
			}
		case nil:
			target.SetZero()
		default:
			value := reflect.ValueOf(v)
			if !value.Type().AssignableTo(target.Type()) {
				return fmt.Errorf("fake row: destination %d is %s, the row holds %T", i, target.Type(), v)
			}
			target.Set(value)
		}
	}
	return nil
}

type commitIDFormsRows struct {
	rows [][]any
	at   int
}

func (r *commitIDFormsRows) Close()                                       {}
func (r *commitIDFormsRows) Err() error                                   { return nil }
func (r *commitIDFormsRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *commitIDFormsRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *commitIDFormsRows) Values() ([]any, error)                       { return nil, errors.New("fake rows: no values") }
func (r *commitIDFormsRows) RawValues() [][]byte                          { return nil }
func (r *commitIDFormsRows) Conn() *pgx.Conn                              { return nil }
func (r *commitIDFormsRows) TypeMap() *pgtype.Map                         { return nil }

func (r *commitIDFormsRows) Next() bool {
	if r.at >= len(r.rows) {
		return false
	}
	r.at++
	return true
}

func (r *commitIDFormsRows) Scan(dest ...any) error {
	return commitIDFormsRow{values: r.rows[r.at-1]}.Scan(dest...)
}

// commitIDFormsQueryer answers each QueryRow with the next scripted row, and each Query with rows.
type commitIDFormsQueryer struct {
	next []commitIDFormsRow
	rows [][]any
}

func (q *commitIDFormsQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	if len(q.next) == 0 {
		return commitIDFormsRow{err: fmt.Errorf("fake queryer: unexpected read %s", strings.Join(strings.Fields(sql), " "))}
	}
	row := q.next[0]
	q.next = q.next[1:]
	return row
}

func (q *commitIDFormsQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &commitIDFormsRows{rows: q.rows}, nil
}

// commitIDFormsHeadRow is ReadTaskPullHead's row: repo, head, branch, issue, event_at, facts_at,
// in_repository, author, state, attribution_complete, ambiguous, repository id and pull id.
func commitIDFormsHeadRow(head, branch, issue, state string, factsAt time.Time) commitIDFormsRow {
	eventAt, inRepository := factsAt.Add(-time.Minute), true
	return commitIDFormsRow{values: []any{commitIDFormsRepo, head, branch, issue, &eventAt, &factsAt, &inRepository,
		"octocat", state, true, false, int64(91), int64(92)}}
}

var commitIDFormsHeads = []struct {
	name, head string
	known      bool
}{
	{name: "sha1", head: strings.Repeat("a", 40), known: true},
	{name: "sha256", head: strings.Repeat("a", 64), known: true},
	{name: "uppercase 64", head: strings.Repeat("A", 64)},
	{name: "uppercase 40", head: strings.Repeat("A", 40)},
	{name: "39 digits", head: strings.Repeat("a", 39)},
	{name: "63 digits", head: strings.Repeat("a", 63)},
	{name: "65 digits", head: strings.Repeat("a", 65)},
}

func TestCommitIDFormsReadOpeningGitHubReference(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	cases := append(slices.Clone(commitIDFormsHeads),
		// The opening's head is checked for form only: a zero id is taken at both lengths alike.
		struct {
			name, head string
			known      bool
		}{name: "zero 40", head: strings.Repeat("0", 40), known: true},
		struct {
			name, head string
			known      bool
		}{name: "zero 64", head: strings.Repeat("0", 64), known: true})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			q := &commitIDFormsQueryer{next: []commitIDFormsRow{
				{values: []any{json.RawMessage(`{"opening_github_reference":{"repository":"acme/widgets","number":7}}`), created}},
				{err: pgx.ErrNoRows},
				commitIDFormsHeadRow(tc.head, "feature", "", "open", created.Add(time.Hour)),
			}}
			repository := commitIDFormsRepo
			got, err := ReadOpeningGitHubReference(t.Context(), q, "ACME-1", &repository)
			want := ""
			if tc.known {
				want = "pull_request"
			}
			if err != nil || got == nil || got.Kind != want || got.Repository != commitIDFormsRepo || got.Number != 7 {
				t.Fatalf("ReadOpeningGitHubReference(head %d digits %q) = %+v, %v; want kind %q", len(tc.head), tc.head, got, err, want)
			}
		})
	}
}

func TestCommitIDFormsReadLegacyTaskPulls(t *testing.T) {
	t.Parallel()
	cases := append(slices.Clone(commitIDFormsHeads),
		struct {
			name, head string
			known      bool
		}{name: "zero 40", head: strings.Repeat("0", 40)},
		struct {
			name, head string
			known      bool
		}{name: "zero 64", head: strings.Repeat("0", 64)})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			merge := strings.Repeat("c", len(tc.head))
			q := &commitIDFormsQueryer{rows: [][]any{{commitIDFormsRepo, 7, tc.head, merge, "merged", "main", true,
				"", "", true, []string{}, int64(91), int64(92), &stateAt, &stateAt}}}
			w := &TaskWorkflow{Plan: &Plan{}}
			w.Issue = "ACME-1"
			if err := w.readLegacyTaskPulls(t.Context(), q); err != nil {
				t.Fatalf("readLegacyTaskPulls: %v", err)
			}
			if len(w.PullRequests) != 1 || w.PullRequests[0].Head != tc.head || w.PullRequests[0].Protected != tc.known {
				t.Fatalf("readLegacyTaskPulls(head %d digits %q) = %+v, want the head kept whole and protected=%t", len(tc.head), tc.head, w.PullRequests, tc.known)
			}
			if got := w.PullRequests[0].MergedAt; got == nil || !got.Equal(stateAt) {
				t.Fatalf("readLegacyTaskPulls merged_at = %v, want %s", got, stateAt)
			}
		})
	}
}

func TestCommitIDFormsReadLegacyMergedPulls(t *testing.T) {
	t.Parallel()
	cases := append(slices.Clone(commitIDFormsHeads),
		// The merged head is checked for form only: a zero id is taken at both lengths alike.
		struct {
			name, head string
			known      bool
		}{name: "zero 40", head: strings.Repeat("0", 40), known: true},
		struct {
			name, head string
			known      bool
		}{name: "zero 64", head: strings.Repeat("0", 64), known: true})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			branch := "legion/ACME-1.impl"
			w := &TaskWorkflow{byAttempt: map[string]taskAttemptState{"impl": {index: 0}}}
			w.Issue = "ACME-1"
			w.Attempts = []TaskAttempt{{ID: "impl", TaskKey: "impl", PlanID: "plan-1", Current: true,
				Definition: report.AttemptPlanTask{ID: "impl", Role: "implementer"},
				Launches: []AttemptLaunch{{Number: 1, Session: "session-1", Agent: "agent-1",
					Placement: &report.Placement{Workspace: "worktree", PlaceKey: branch, Repository: commitIDFormsRepo, PullRequest: 7}}}}}
			q := &commitIDFormsQueryer{next: []commitIDFormsRow{
				{values: []any{true}},
				commitIDFormsHeadRow(tc.head, branch, "ACME-1", "merged", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)),
			}}
			got, err := w.ReadLegacyMergedPulls(t.Context(), q, "session-1")
			want := ""
			if tc.known {
				want = tc.head
			}
			if err != nil || len(got) != 1 || got[0].Head != want || got[0].Branch != branch || got[0].Number != 7 {
				t.Fatalf("ReadLegacyMergedPulls(head %d digits %q) = %+v, %v; want head %q", len(tc.head), tc.head, got, err, want)
			}
		})
	}
}
