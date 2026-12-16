package asks

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// OrderAnswers reads the answered questions its prefix names, with the ask.answered event that
// recorded each stored answer (a restored event never counts), and leaves out an open ask and a
// question that does not start with the prefix.
func TestOrderAnswersReadAnsweredQuestionsAndTheirOriginalActor(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, statement := range []string{
		`insert into projects(key,name,default_assignee) values('TEST','Test','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('TEST-1','TEST',1,'A change','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	answerJSON, _ := json.Marshal(model.AskAnswer{User: "alice", Selected: []string{"Next, despite the hold"}, At: at})
	optionsJSON, _ := json.Marshal([]model.AskOption{{Label: "Next, despite the hold"}, {Label: "At its rank, despite the hold"}, {Label: "Keep the hold"}})
	actor := `{"kind":"user","id":"alice","proven":true}`
	event := func(id, actor string, restored bool) {
		t.Helper()
		payload := fmt.Sprintf(`{"id":%q,"answer":%s,"restored":%t}`, id, answerJSON, restored)
		if _, err := pool.Exec(t.Context(), `insert into events(issue_key,seq,type,actor,payload,notify) values('TEST-1',(select coalesce(max(seq),0)+1 from events where issue_key='TEST-1'),'ask.answered',$1::jsonb,$2::jsonb,false)`, actor, payload); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(question, state string, withEvent bool) string {
		t.Helper()
		id := uuid.NewString()
		var saved any = string(answerJSON)
		if state == "open" {
			saved = nil
		}
		if _, err := pool.Exec(t.Context(), `insert into asks(id,issue_key,author,question,options,state,answer) values($1,'TEST-1','{"kind":"session","id":"agent"}',$2,$3::jsonb,$4,$5::jsonb)`, id, question, string(optionsJSON), state, saved); err != nil {
			t.Fatal(err)
		}
		if withEvent {
			event(id, actor, false)
		}
		return id
	}
	const prefix = "Merge bot order: "
	order := prefix + "cybermonklabs/legion#7 at " + strings.Repeat("a", 40)
	good := seed(order, "answered", true)
	unrecorded := seed(order+"\nOther", "answered", false)
	malformed := seed(prefix+"malformed", "answered", true)
	unreadable := seed(order+"\nBad answer", "answered", false)
	if _, err := pool.Exec(t.Context(), `update asks set answer = '"not an answer"'::jsonb where id = $1`, unreadable); err != nil {
		t.Fatal(err)
	}
	seed(order, "open", false)
	seed("Not an order\n"+order, "answered", true)
	event(good, `{"kind":"user","id":"bob","proven":true}`, true)
	event(unrecorded, actor, true)

	answers, err := OrderAnswers(t.Context(), pool, prefix)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]OrderAnswer{}
	for _, answer := range answers {
		read[answer.AskID] = answer
	}
	if len(answers) != 4 || len(read) != 4 {
		t.Fatalf("read %d answers, want the four answered order questions: %+v", len(answers), answers)
	}
	if got := read[good]; got.IssueKey != "TEST-1" || got.AnswerEventID == 0 || !got.Answered || !got.ProvenPerson || !got.ApproveScope || len(got.Options) != 3 || !got.AnsweredAt.Equal(at) {
		t.Fatalf("the recorded answer read as %+v", got)
	}
	if got := read[unrecorded]; got.AnswerEventID != 0 || got.ProvenPerson {
		t.Fatalf("an answer only a restored event recorded read as %+v, want no event and no proven person", got)
	}
	if got := read[unreadable]; got.ReadError == "" || got.ProvenPerson || got.ApproveScope {
		t.Fatalf("an unreadable answer read as %+v", got)
	}
	if _, found := read[malformed]; !found {
		t.Fatal("an answered question with the prefix was left out")
	}
}

// Dispatch judges an order's answerer with the model's own rules: the proven person the answer
// names (model.CanonicalLogin), and an act that is the answer's and holds approve
// (model.ActorAct.Holds), under which a person at a browser holds every scope.
func TestOrderAnswerJudgesItsPersonAndScopeByTheModel(t *testing.T) {
	t.Parallel()
	approve := `{"scopes":["approve"]}`
	person := `{"scopes":["person"]}`
	for _, tc := range []struct {
		name, user, actor, answerAct string
		proven, scope                bool
	}{
		{"a person at a browser", "alice", `{"kind":"user","id":"alice","proven":true}`, "", true, true},
		{"an agent under the approve scope", "alice", `{"kind":"user","id":"alice","proven":true,"act":` + approve + `}`, approve, true, true},
		{"an agent under the person scope alone", "alice", `{"kind":"user","id":"alice","proven":true,"act":` + person + `}`, person, true, false},
		{"an act other than the answer's", "alice", `{"kind":"user","id":"alice","proven":true,"act":` + approve + `}`, "", true, false},
		{"the login in another case", "Alice", `{"kind":"user","id":"alice","proven":true}`, "", true, true},
		{"an unproven actor", "alice", `{"kind":"user","id":"alice"}`, "", false, true},
		{"another person", "alice", `{"kind":"user","id":"bob","proven":true}`, "", false, true},
		{"a session", "alice", `{"kind":"session","id":"alice","proven":true}`, "", false, true},
		{"an answer that names no person", "", `{"kind":"user","id":"alice","proven":true}`, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			act := ""
			if tc.answerAct != "" {
				act = `,"act":` + tc.answerAct
			}
			stored := fmt.Sprintf(`{"user":%q,"selected":["Next, despite the hold"],"at":"2026-01-01T00:00:00Z"%s}`, tc.user, act)
			var answer OrderAnswer
			judgeOrderAnswer(&answer, []byte(`[{"label":"Next, despite the hold"}]`), []byte(stored), []byte(tc.actor))
			if answer.ReadError != "" || !answer.Answered || answer.ProvenPerson != tc.proven || answer.ApproveScope != tc.scope {
				t.Fatalf("judged %+v, want proven person %t and approve scope %t", answer, tc.proven, tc.scope)
			}
		})
	}
}
