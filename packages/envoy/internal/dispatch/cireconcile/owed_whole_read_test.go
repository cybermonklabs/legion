package cireconcile

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type unansweredProbe struct {
	Writer
	before func()
}

func (w unansweredProbe) CarriesHead(string, string, string, string) (cistore.Carriage, error) {
	w.before()
	return cistore.Carriage{}, errors.New("the row's bucket answered no probe")
}

func TestOnlyAReadThatBeganAfterTheLossMovesAHeadOwedItsWholeRead(t *testing.T) {
	t.Parallel()
	pull := head(56)
	carried := func(h *harness) {
		h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-56")
		h.answersTwoSuites(pull)
	}
	onceListed := func(h *harness, owe func()) {
		h.reconciler.hooks = &passHooks{headsListed: func([]unreadHead) { owe() }}
	}
	for _, row := range []struct {
		name    string
		arrange func(h *harness, owe func())
		stamped bool
	}{
		{name: "a pass that listed it before and stamps it as carried", arrange: func(h *harness, owe func()) {
			carried(h)
			onceListed(h, owe)
		}},
		{name: "a pass that listed it before and reads it whole", arrange: func(h *harness, owe func()) {
			carried(h)
			h.askWholeRead(pull)
			onceListed(h, owe)
		}},
		{name: "a pass that listed it owed, before it was owed again, and reads it whole", arrange: func(h *harness, owe func()) {
			carried(h)
			owe()
			onceListed(h, owe)
		}},
		{name: "a pass that listed it before and stamps it from GitHub's empty answer", arrange: onceListed},
		{name: "a pass that listed it before and leaves it unread after its read", arrange: func(h *harness, owe func()) {
			h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "in_progress", "", "2026-11-05T03:01:00Z"))
			onceListed(h, owe)
		}},
		{name: "a check of its deadline whose probe drew no answer", arrange: func(h *harness, owe func()) {
			carried(h)
			h.pass()
			h.exec(`update pull_request_heads set ci_record_expires_at = now() - interval '1 minute' where repo = $1 and number = $2`, gitHubRepository, pull.number)
			open, once := h.reconciler.Open, sync.OnceFunc(owe)
			h.reconciler.Open = func() (Writer, error) {
				writer, err := open()
				return unansweredProbe{Writer: writer, before: once}, err
			}
		}},
		{name: "a pass that binds no bucket, of a row an older stamp is on", stamped: true, arrange: func(h *harness, owe func()) {
			owe()
			h.exec(`update pull_request_heads set ci_read_sha = head_sha where repo = $1 and number = $2`, gitHubRepository, pull.number)
			h.reconciler.Open = func() (Writer, error) { return nil, errors.New("the row binds no bucket") }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			h.listHeads(pull)
			owed := 0
			row.arrange(h, func() {
				owed++
				if err := delivery.OweCIWholeRead(h.ctx, h.pool, delivery.CIWholeRead{Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha}); err != nil {
					t.Errorf("owe the head its whole read: %v", err)
				}
			})

			h.pass()

			var marked, stamped bool
			if err := h.pool.QueryRow(h.ctx, `select ci_record_expires_at = '-infinity' and ci_read_whole_sha = head_sha, ci_read_sha is not null
				from pull_request_heads where repo = $1 and number = $2`, gitHubRepository, pull.number).Scan(&marked, &stamped); err != nil {
				t.Fatalf("read the owed head's row: %v", err)
			}
			if owed == 0 || !marked || stamped != row.stamped {
				t.Fatalf("after the pass the head, owed its whole read %d times, is owed it %t and stamped %t, want it owed and stamped %t: %+v",
					owed, marked, stamped, row.stamped, h.ciRow(gitHubRepository, pull.number))
			}
		})
	}
}

func TestAHeadOwedItsWholeReadIsReadOnceWhereverItsRecordStands(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	pull := head(58)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-58")
	h.answersTwoSuites(pull)
	h.pass()
	if err := delivery.OweCIWholeRead(h.ctx, h.pool, delivery.CIWholeRead{Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha}); err != nil {
		t.Fatalf("owe the head its whole read: %v", err)
	}

	for range 3 {
		h.pass()
	}
	if reads := h.github.sincePath(0, runsOf(pull)); len(reads) != 1 {
		t.Fatalf("three passes read the owed head's check runs %d times, want once: the read that landed whole ends what it was owed", len(reads))
	}
	if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha || !row.expiresWithin(time.Minute, 2*time.Hour) {
		t.Fatalf("after its whole read the head's row is %+v, want it stamped and its deadline the record's expiry", row)
	}
}
