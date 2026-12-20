package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestPersonOrderJournalUpdatesTheSameAnswerWithoutLosingOtherAnswers(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	id := uuid.NewString()
	entry := mergebot.PersonOrderJournal{
		Repo: "cybermonklabs/legion", AskID: id, AnswerEventID: 42, Number: 7, OrderedHead: "head-a",
		Choice: mergebot.PersonOrderNext, Followed: false, Reason: "held",
	}
	if err := s.RecordPersonOrder(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
	entry.Followed, entry.Reason, entry.CoveredHead = true, "", "head-b"
	if err := s.RecordPersonOrder(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
	ended := entry
	ended.Followed, ended.Reason, ended.CoveredHead = false, "the current head is not covered", ""
	if err := s.RecordPersonOrder(t.Context(), ended); err != nil {
		t.Fatal(err)
	}
	entry.AnswerEventID, entry.Followed, entry.Reason = 43, false, "withdrawn"
	entry.Choice = mergebot.PersonOrderKeepHold
	if err := s.RecordPersonOrder(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from merge_bot_person_order_journal where ask_id=$1`, id).Scan(&count); err != nil || count != 2 {
		t.Fatalf("journal count = %d, %v; want 2", count, err)
	}
	var number int
	var head, choice, reason, covered string
	var followed bool
	var observed time.Time
	if err := pool.QueryRow(t.Context(), `select number,ordered_head,choice,followed,reason,covered_head,observed_at from merge_bot_person_order_journal where ask_id=$1 and answer_event_id=42`, id).Scan(&number, &head, &choice, &followed, &reason, &covered, &observed); err != nil {
		t.Fatal(err)
	}
	if number != 7 || head != "head-a" || choice != string(mergebot.PersonOrderNext) || !followed || reason != "the current head is not covered" || covered != "head-b" || observed.IsZero() {
		t.Fatalf("journal row = %d %q %q %t %q %q %v", number, head, choice, followed, reason, covered, observed)
	}
}
