package prclose

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAClosePassWithNothingToCloseCostsTheSameStatementsWhateverIsStored(t *testing.T) {
	t.Parallel()
	one := quietClosePass(t, 1)
	fifty := quietClosePass(t, 50)
	if len(one) != 1 || len(fifty) != len(one) {
		t.Fatalf("a quiet close pass ran %d statements over 1 stored pull request and %d over 50; want one each\nwith 1:\n%s\nwith 50:\n%s",
			len(one), len(fifty), strings.Join(one, "\n---\n"), strings.Join(fifty, "\n---\n"))
	}
	t.Logf("a quiet close pass ran %d statement over 1 stored pull request and over 50", len(one))
}

func quietClosePass(t *testing.T, pulls int) []string {
	t.Helper()
	r := newRulesRig(t)
	old := r.now.Add(-8 * 24 * time.Hour)
	for n := 1; n <= pulls; n++ {
		key := r.issue("ACME", n, nil, nil)
		if n%2 != 0 {
			// Reopened pull request whose done entry has already closed it.
			r.move(key, "done", old, false)
			r.exec(`insert into pull_request_closes (repo, number, issue_key, rule, status, entered_at, comment_id, commented_at, close_sent_at, closed_at)
				values ($1, $2, $3, 'done', 'done', $4, $2::integer, $4, $4, $4)`, testRepo, n, key, old)
		} else {
			// Old enough for an idle close, but the issue does not advance a priority.
			r.move(key, "in_progress", old, true)
		}
		r.pull(n, key, old, old, testRepo)
	}
	recorder := &storetest.StatementRecorder{}
	r.pool = storetest.Traced(t, r.pool, recorder, nil)
	r.pass()
	if got := r.github.requests(); len(got) != 0 {
		t.Errorf("quiet close pass over %d stored pull requests made GitHub requests: %+v", pulls, got)
	}
	return recorder.Statements()
}
