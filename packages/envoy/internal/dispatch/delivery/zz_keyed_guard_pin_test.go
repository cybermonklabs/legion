package delivery

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Scratch-only: linkedPullRequestsRead is held byte for byte to the text main's
// linkedPullRequestsQuery (b8d5819464c5), copied below, answered; and HeadsAttributedTo, given no
// answers and given some, sends what main's headsAttributedRead().query sent, newHeadsStatement
// being main's and this tree's alike.

func oldLinkedPullRequestsQuery() string {
	return `with recursive ` + linkedPullRequestTerms() + `
	select repo, number from linked_pulls order by url`
}

var errHeadsPinStop = errors.New("pin: stop")

type headsPinRecorder struct {
	sql  []string
	args [][]any
}

func (r *headsPinRecorder) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sql, r.args = append(r.sql, sql), append(r.args, args)
	return nil, errHeadsPinStop
}

func (r *headsPinRecorder) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	r.sql, r.args = append(r.sql, sql), append(r.args, args)
	return nil
}

func TestPinStatementsLinkedPullRequests(t *testing.T) {
	t.Parallel()
	old := oldLinkedPullRequestsQuery()
	if linkedPullRequestsRead != old {
		t.Errorf("linkedPullRequestsRead is\n%q\nwant main's\n%q", linkedPullRequestsRead, old)
	}
	if linkedPullRequestsRead == old+" " {
		t.Error("control: the comparison passes a text one byte off main's")
	}
	r := &headsPinRecorder{}
	_, _ = NewAttributor().LinkedPullRequests(context.Background(), r, "PIN-1")
	if len(r.sql) != 1 || r.sql[0] != old || !reflect.DeepEqual(r.args[0], []any{"PIN-1"}) {
		t.Errorf("LinkedPullRequests sent %q with %#v, want main's one statement with the issue's key", r.sql, r.args)
	}
}

func TestPinStatementsHeadsAttributedTo(t *testing.T) {
	t.Parallel()
	var answers HeadAnswers
	answers.Add(CommitPulls{Heads: []PullRequestHead{{Repo: "acme/widgets", Number: 7, HeadSHA: "abc123", State: "open"}}})
	if answers.empty() {
		t.Fatal("the pin's answers hold none")
	}
	main := newHeadsStatement(linkedPullRequestTerms(), headsAttributedQuery, 1, "")
	for _, given := range []struct {
		name    string
		answers HeadAnswers
	}{{"no answers", HeadAnswers{}}, {"answers", answers}} {
		r := &headsPinRecorder{}
		_, _ = NewAttributor().HeadsAttributedTo(context.Background(), r, "PIN-1", given.answers)
		sql, args := main.query(given.answers, "PIN-1")
		if len(r.sql) != 1 {
			t.Errorf("%s: sent %d statements, want 1", given.name, len(r.sql))
			continue
		}
		if r.sql[0] != sql {
			t.Errorf("%s: sends\n%q\nwant main's\n%q", given.name, r.sql[0], sql)
		}
		if !reflect.DeepEqual(r.args[0], args) {
			t.Errorf("%s: binds %#v, want main's %#v", given.name, r.args[0], args)
		}
		if r.sql[0] == sql+" " {
			t.Errorf("%s: control: the comparison passes a text one byte off main's", given.name)
		}
	}
}
