package mergebotstore_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPersonOrderCandidatesReadAnsweredQuestionsAndOriginalActor(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	for _, statement := range []string{
		`insert into projects(key,name,default_assignee) values('TEST','Test','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('TEST-1','TEST',1,'A change','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	answer := model.AskAnswer{User: "alice", Selected: []string{"Next, despite the hold"}, At: at}
	options := []model.AskOption{{Label: "Next, despite the hold"}, {Label: "At its rank, despite the hold"}, {Label: "Keep the hold"}}
	answerJSON, _ := json.Marshal(answer)
	optionsJSON, _ := json.Marshal(options)
	actor := `{"kind":"user","id":"alice","proven":true}`
	seed := func(question, state string, withEvent bool) string {
		t.Helper()
		id := uuid.NewString()
		var savedAnswer any = string(answerJSON)
		if state == "open" {
			savedAnswer = nil
		}
		_, err := pool.Exec(t.Context(), `insert into asks(id,issue_key,author,question,options,state,answer) values($1,'TEST-1','{"kind":"session","id":"agent"}',$2,$3::jsonb,$4,$5::jsonb)`, id, question, string(optionsJSON), state, savedAnswer)
		if err != nil {
			t.Fatal(err)
		}
		if withEvent {
			payload := fmt.Sprintf(`{"id":%q,"answer":%s}`, id, answerJSON)
			_, err = pool.Exec(t.Context(), `insert into events(issue_key,seq,type,actor,payload,notify) values('TEST-1',(select coalesce(max(seq),0)+1 from events where issue_key='TEST-1'),'ask.answered',$1::jsonb,$2::jsonb,false)`, actor, payload)
			if err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	prefix := "Merge bot order: cybermonklabs/legion#7 at " + strings.Repeat("a", 40)
	good := seed(prefix, "answered", true)
	unproved := seed(prefix+"\nOther", "answered", false)
	malformed := seed("Merge bot order: malformed", "answered", true)
	badAnswer := seed(prefix+"\nBad answer", "answered", false)
	if _, err := pool.Exec(t.Context(), `update asks set answer = '"not an answer"'::jsonb where id = $1`, badAnswer); err != nil {
		t.Fatal(err)
	}
	seed(prefix, "open", false)
	seed("Not an order\n"+prefix, "answered", true)
	payload := fmt.Sprintf(`{"id":%q,"answer":%s,"restored":true}`, good, answerJSON)
	if _, err := pool.Exec(t.Context(), `insert into events(issue_key,seq,type,actor,payload,notify) values('TEST-1',(select max(seq)+1 from events where issue_key='TEST-1'),'ask.answered','{"kind":"user","id":"bob","proven":true}',$1::jsonb,false)`, payload); err != nil {
		t.Fatal(err)
	}
	restored := fmt.Sprintf(`{"id":%q,"answer":%s,"restored":true}`, unproved, answerJSON)
	if _, err := pool.Exec(t.Context(), `insert into events(issue_key,seq,type,actor,payload,notify) values('TEST-1',(select max(seq)+1 from events where issue_key='TEST-1'),'ask.answered',$1::jsonb,$2::jsonb,false)`, actor, restored); err != nil {
		t.Fatal(err)
	}
	candidates, err := s.PersonOrderCandidates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 4 {
		t.Fatalf("got %d candidates, want 4: %+v", len(candidates), candidates)
	}
	selected, results := mergebot.SelectPersonOrders(candidates)
	if len(selected) != 1 || selected[7].AskID != good {
		t.Fatalf("selected=%+v", selected)
	}
	reasons := map[string]string{}
	for _, result := range results {
		reasons[result.Candidate.Ask.ID] = result.Reason
	}
	if reasons[good] != "" || reasons[unproved] == "" || reasons[malformed] == "" || reasons[badAnswer] == "" {
		t.Fatalf("reasons=%+v", reasons)
	}
}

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
