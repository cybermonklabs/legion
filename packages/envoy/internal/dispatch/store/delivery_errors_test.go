package store

import (
	"strings"
	"testing"
)

const toldWords = "the run in PA failed"

type toldAttempt struct {
	number       int
	name         string
	error, event string
	moved        bool
}

// storeToldErrors writes for each attempt the row as a release before this one stores it, and the event of it where it has
// one. The receiver has used the private project, and nobody has said so yet.
func storeToldErrors(t *testing.T, database *Store, attempts []toldAttempt) {
	t.Helper()
	for _, attempt := range attempts {
		writeToReceiver(t, database, attempt.number, waitingOutsider, "receiver")
		changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, error_author)
			values ($1, 1, 'aside', 'receiver', 'failed', $2, '{"kind":"session","id":"receiver","proven":true}')`, workMessage(attempt.number), attempt.error)
		if attempt.event != "none" {
			changeRow(t, database, `insert into events (type, actor, payload, notify, seq) values ('message.delivery', '{"kind":"session","id":"receiver","proven":true}',
				jsonb_strip_nulls(jsonb_build_object('message_id', $1::text, 'attempt', 1, 'state', 'failed', 'target', 'session:receiver', 'error', nullif($2::text, ''))), false, 1)`,
				workMessage(attempt.number), attempt.event)
		}
	}
}

func requireToldErrors(t *testing.T, database *Store, attempts []toldAttempt) {
	t.Helper()
	const reads = `select count(*) from message_deliveries d where d.message_id = $1::uuid and `
	for _, attempt := range attempts {
		id := workMessage(attempt.number)
		if got := eventSessionRequestCount(t, database, waitingMember, reads+ReportedErrorSQL("d.")+` = $2`, id, attempt.error); got != 1 {
			t.Errorf("%s: who sees the project reads the words %d times, want once", attempt.name, got)
		}
		general := eventSessionRequestCount(t, database, waitingOutsider, reads+ReportedErrorSQL("d.")+` = '`+WithheldReason+`'`, id)
		rows := eventSessionRequestCount(t, database, waitingOutsider, reads+`true`, id)
		want, hides := 0, 0
		if attempt.moved {
			want = 1
		}
		if attempt.moved && attempt.error != "" {
			hides = 1
		}
		if general != hides || rows != want {
			t.Errorf("%s: who does not see the project reads %d attempts, %d with the general text, want %d and %d", attempt.name, rows, general, want, hides)
		}
	}
}

// TestAnErrorReportedBeforeTheUseWasStoredMovesToItsEvent: an attempt gives its words to the event that holds them. One
// without such an event keeps them, and who may not see the project reads no attempt, as from a release before.
func TestAnErrorReportedBeforeTheUseWasStoredMovesToItsEvent(t *testing.T) {
	t.Parallel()
	attempts := []toldAttempt{
		{1, "an event with the words", toldWords, toldWords, true},
		{2, "no event", toldWords, "none", false},
		{3, "an event with another text", toldWords, "an earlier text", false},
		{4, "an empty error", "", "", true},
	}
	for _, by := range []string{"the work over old entries", "the fill of the stored rows"} {
		t.Run(by, func(t *testing.T) {
			database := waitingWorkStore(t)
			recordEvidenceOwn(t, database, personalEvidence("receiver"))
			waitingSeal(t, database, "receiver")
			storeToldErrors(t, database, attempts)
			recordEvidenceOwn(t, database, personalEvidence("receiver", "PA"))
			if strings.HasPrefix(by, "the fill") {
				if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, toldErrorKeyFills()); err != nil {
					t.Fatal(err)
				}
			}
			work := openedWork("PA")
			work.brokerConfigured = true
			finishWork(t, database, work)
			requireToldErrors(t, database, attempts)
			if left := evidenceSQL(t, database, `select count(*)::text from message_deliveries where error = $1`, toldWords); left != "2" {
				t.Errorf("%s attempts keep the words, want the two without their event", left)
			}
		})
	}
}
