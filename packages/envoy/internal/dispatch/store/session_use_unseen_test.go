package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func writeToReceiver(t *testing.T, database *Store, number int, writer Viewer, receiver string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, writer); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into messages (id, target, author, body)
			values ($1, 'session:' || $2, jsonb_build_object('kind', 'user', 'id', $3::text), 'words for the receiver')`, workMessage(number), receiver, writer.Person)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func unseenOf(t *testing.T, database *Store, number int) string {
	t.Helper()
	return evidenceSQL(t, database, `select coalesce(string_agg(session_id || ' ' || project_keys::text, ',' order by session_id), '')
		from session_use_unseen where message_id = $1`, workMessage(number))
}

// TestALaterUseOfTheReceiverLeavesAMessageToTheSightOfItsWriter: the writer of the first message did not see the private
// project, and the writer of the second did. The receiver's use of it is stored afterwards.
func TestALaterUseOfTheReceiverLeavesAMessageToTheSightOfItsWriter(t *testing.T) {
	t.Parallel()
	for _, receiver := range []struct {
		name   string
		sealed bool
	}{{"known-receiver", true}, {"waiting-receiver", false}} {
		t.Run(receiver.name, func(t *testing.T) {
			database := waitingWorkStore(t)
			recordEvidenceOwn(t, database, personalEvidence(receiver.name))
			if receiver.sealed {
				waitingSeal(t, database, receiver.name)
			}
			writeToReceiver(t, database, 1, waitingOutsider, receiver.name)
			writeToReceiver(t, database, 2, waitingMember, receiver.name)
			if first, second := unseenOf(t, database, 1), unseenOf(t, database, 2); first != receiver.name+" {PA}" || second != "" {
				t.Fatalf("kept what the writers did not see as %q and %q, want the project of the first alone", first, second)
			}

			recordEvidenceOwn(t, database, personalEvidence(receiver.name, "PA"))
			if !receiver.sealed {
				waitingSeal(t, database, receiver.name)
				waitingStep(t, database)
			}
			work := openedWork("PA")
			work.brokerConfigured = true
			requireRead := func(when string) {
				t.Helper()
				t.Log(when)
				requireWaitingRead(t, database, 1, waitingOutsider, 1)
				requireWaitingRead(t, database, 2, waitingOutsider, 0)
				requireWaitingRead(t, database, 2, waitingMember, 1)
				requireProtectedMessages(t, database, "PA", "02")
			}
			finishWork(t, database, work)
			requireRead("after the work over old entries")
			changeRow(t, database, `delete from session_use_work`)
			finishWork(t, database, work)
			requireRead("after the work ran again")
			changeRow(t, database, `update messages set body = 'the same words again' where id = any($1::uuid[])`, []string{workMessage(1), workMessage(2)})
			requireRead("after a write that names no writer")

			changeRow(t, database, `delete from session_use_unseen where message_id = $1`, workMessage(1))
			changeRow(t, database, `delete from session_use_work`)
			finishWork(t, database, work)
			requireWaitingRead(t, database, 1, waitingOutsider, 0)
		})
	}
}

func TestWhatAWriterDidNotSeeGoesWithItsMessage(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("receiver"))
	writeToReceiver(t, database, 1, waitingOutsider, "receiver")
	changeRow(t, database, `delete from messages where id = $1`, workMessage(1))
	if left := evidenceSQL(t, database, `select count(*)::text from session_use_unseen`); left != "0" {
		t.Errorf("%s lines outlive their message", left)
	}
}
