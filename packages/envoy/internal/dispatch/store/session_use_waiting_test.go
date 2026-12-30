package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func waitingWorkStore(t *testing.T) *Store {
	t.Helper()
	database := openWorkStore(t, "P")
	activateWorkRules(t, database)
	endWorkTakeover(t, database, "20 minutes")
	changeRow(t, database, `update session_use_state set broker_configured = true`)
	return database
}

func waitingMessage(t *testing.T, database *Store, number int, session string) {
	t.Helper()
	changeRow(t, database, `insert into messages (id, target, author, body)
		values ($1, 'person:dave', jsonb_build_object('kind', 'session', 'id', $2::text, 'proven', true), 'waiting words')`, workMessage(number), session)
}

func waitingSeal(t *testing.T, database *Store, sessions ...string) {
	t.Helper()
	state := evidenceState(t, database)
	batch := oauthwire.NumberedUses{After: state.Broker, BrokerNewest: state.Broker + int64(len(sessions))}
	for index, session := range sessions {
		batch.Uses = append(batch.Uses, evidenceRow(state.Broker+int64(index)+1, oauthwire.SealedRecord, session))
	}
	evidenceBatch(t, database, batch)
	endWorkTakeover(t, database, "20 minutes")
}

func waitingOrigin(t *testing.T, database *Store, session string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := RecordSessionOrigin(t.Context(), tx, session, "registration", 1, json.RawMessage(`{"kind":"fresh","sessions":[]}`), true)
		return err
	})
	if err != nil { t.Fatal(err) }
}

func waitingStep(t *testing.T, database *Store) SessionUseWaitingStep {
	t.Helper()
	var step SessionUseWaitingStep
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) (err error) {
		step, err = StepSessionUseWaiting(t.Context(), tx, true, true, "")
		return err
	})
	if err != nil { t.Fatal(err) }
	return step
}

func requireWaitingRead(t *testing.T, database *Store, number int, viewer Viewer, want int) {
	t.Helper()
	if got := eventSessionRequestCount(t, database, viewer, `select count(*) from messages where id = $1::uuid`, workMessage(number)); got != want {
		t.Errorf("reader %+v reads message %d %d times, want %d", viewer, number, got, want)
	}
}

func waitingCause(t *testing.T, database *Store, number int) string {
	t.Helper()
	wait, err := SessionUseWaitSQL("messages", "t")
	if err != nil { t.Fatal(err) }
	return evidenceSQL(t, database, `select coalesce(`+wait+`, '') from messages t where id = $1`, workMessage(number))
}

func TestAnUnsealedEntryDoesNotStopTheOldEntryWalk(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	waitingMessage(t, database, 1, "unsealed")
	waitingMessage(t, database, 2, "sealed")
	recordEvidenceOwn(t, database, personalEvidence("sealed", "P"))
	waitingSeal(t, database, "sealed")
	work := openedWork("P")
	work.brokerConfigured = true
	if step := finishWork(t, database, work); step.Missing != SessionUseNothingMissing {
		t.Fatalf("walk stopped at the first unsealed entry: %+v", step)
	}
	requireProtectedMessages(t, database, "P", "02")
	requireWaitingRead(t, database, 1, Viewer{Open: true, Person: "carol"}, 0)
	requireWaitingRead(t, database, 1, Viewer{Open: true, Session: "unsealed", SessionProven: true}, 1)
	requireWaitingRead(t, database, 1, Viewer{Open: true, Sees: []string{"*", "P"}}, 1)
	requireEveryTableMarkedDone(t, database)
}

func TestARewriteAndAWaitingPassCannotExposeUnsealedWords(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	waitingMessage(t, database, 1, "waiting")
	changeRow(t, database, `update messages set body = 'replacement words' where id = $1`, workMessage(1))
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, Viewer{Open: true, Person: "carol"}, 0)
	if got := waitingCause(t, database, 1); got != "uses" { t.Errorf("wait = %q, want uses", got) }
}

func TestASealDecidesAWaitingEntryWithoutAnotherUserWrite(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("waiting", "P"))
	waitingMessage(t, database, 1, "waiting")
	waitingStep(t, database)
	waitingSeal(t, database, "waiting")
	if step := waitingStep(t, database); step.Rewritten != 1 { t.Errorf("repair = %+v, want one rewritten entry", step) }
	requireWaitingRead(t, database, 1, Viewer{Open: true, Person: "carol"}, 0)
	requireWaitingRead(t, database, 1, Viewer{Open: true, Sees: []string{"P"}}, 1)
	if got := waitingCause(t, database, 1); got != "" { t.Errorf("wait = %q after deciding", got) }
}

func TestAWaitingRowCommittedAfterTheSealIsFoundByPolling(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("late-commit", "P"))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil { t.Fatal(err) }
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `insert into messages (id, target, author, body) values
		($1, 'person:dave', '{"kind":"session","id":"late-commit","proven":true}', 'late words')`, workMessage(1)); err != nil { t.Fatal(err) }
	waitingSeal(t, database, "late-commit")
	waitingStep(t, database)
	if err := tx.Commit(t.Context()); err != nil { t.Fatal(err) }
	if step := waitingStep(t, database); step.Rewritten != 1 { t.Errorf("poll after the late commit = %+v", step) }
	if got := waitingCause(t, database, 1); got != "" { t.Errorf("late row still waits on %q", got) }
}

func TestEveryUndecidedOriginGetsItsOwnWaitingRow(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	for _, session := range []string{"first", "second"} { recordEvidenceOwn(t, database, personalEvidence(session)) }
	changeRow(t, database, `insert into messages (id, target, author, body) values
		($1, 'session:second', '{"kind":"session","id":"first","proven":true}', 'two origins')`, workMessage(1))
	if count := evidenceSQL(t, database, `select count(*)::text from session_use_waiting where source_table='messages' and row_key=jsonb_build_object('id',$1::text)`, workMessage(1)); count != "2" { t.Fatalf("waiting origins = %s, want 2", count) }
	waitingSeal(t, database, "first")
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, Viewer{Open: true, Person: "carol"}, 0)
	waitingSeal(t, database, "second")
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, Viewer{Open: true, Person: "carol"}, 1)
}

func TestASealedUnknownOriginIsNotRewrittenOnEveryPoll(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	const session = "73000000-0000-4000-8000-000000000001"
	waitingSeal(t, database, session)
	waitingMessage(t, database, 1, session)
	if got := waitingCause(t, database, 1); got != "origin" { t.Fatalf("wait = %q, want origin", got) }
	before := evidenceSQL(t, database, `select xmin::text from messages where id=$1`, workMessage(1))
	for range 3 {
		if step := waitingStep(t, database); step.Rewritten != 0 { t.Fatalf("unchanged unknown origin was rewritten: %+v", step) }
	}
	if after := evidenceSQL(t, database, `select xmin::text from messages where id=$1`, workMessage(1)); after != before { t.Fatalf("three idle polls changed xmin from %s to %s", before, after) }
	waitingOrigin(t, database, session)
	if step := waitingStep(t, database); step.Rewritten != 1 { t.Errorf("new origin did not decide the entry: %+v", step) }
	requireWaitingRead(t, database, 1, Viewer{Open: true, Person: "carol"}, 1)
}

func TestARestoreClosureKeepsUndecidedWordsAndStopsRepairingThem(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("restore-pending", "P"))
	waitingMessage(t, database, 1, "restore-pending")
	changeRow(t, database, `insert into session_use_closures (session_sha256,session_id,project_keys) values ($1,'restore-pending','{P}')`, evidenceSessionSHA256("restore-pending"))
	closed, err := SessionUseClosedSQL("messages", "t")
	if err != nil { t.Fatal(err) }
	if got := evidenceSQL(t, database, `select (`+closed+`)::text from messages t where id=$1`, workMessage(1)); got != "true" { t.Errorf("closed waiting item = %s, want true", got) }
	waitingSeal(t, database, "restore-pending")
	before := evidenceSQL(t, database, `select xmin::text from messages where id=$1`, workMessage(1))
	for range 3 { if step := waitingStep(t, database); step.Rewritten != 0 { t.Errorf("closed line was taken: %+v", step) } }
	if after := evidenceSQL(t, database, `select xmin::text from messages where id=$1`, workMessage(1)); after != before { t.Errorf("closed entry was rewritten") }
	requireWaitingRead(t, database, 1, Viewer{Open:true, Person:"carol"}, 0)
	if got := waitingCause(t, database, 1); got != "uses" { t.Errorf("closed wait = %q, want uses", got) }
}

func TestOnlyReservedUndecidedMarksAreRemoved(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, key := range []string{"*session:x", "*writer:session:x", "*writer:person:p", "*writer:system"} {
		if !IsUndecidedMark(key) { t.Errorf("%q is not recognised", key) }
	}
	for _, key := range []string{"*", "!", "*other", "*session:", "*writer:person:", "*writer:system:x", "P", ""} {
		if IsUndecidedMark(key) { t.Errorf("%q was recognised as an undecided mark", key) }
	}
	if got := evidenceSQL(t, database, `select array_to_json(public.session_use_unmarked(array['P','*session:x',null,'*','!','','*other','Q','*writer:system']))::text`); got != `["P",null,"*","!","","*other","Q"]` { t.Errorf("unmarked = %s", got) }
	if got := evidenceSQL(t, database, `select (public.session_use_unmarked(null::text[]) is null)::text`); got != "true" { t.Errorf("null targets became known: %s", got) }
}

func TestViewerMarksNeverSplitAProvenSessionName(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	expression := SessionUseViewerMarksSQL("'alice'::text", "'x,OPS'::text")
	if got := evidenceSQL(t, database, `select array_to_json(`+expression+`)::text`); got != `["*writer:person:alice","*session:x,OPS","*writer:session:x,OPS"]` { t.Errorf("marks = %s", got) }
}

func TestSessionUseRowKeysMatchTheDatabasePrimaryKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for name, table := range RowSecurityClasses {
		if !table.sessionUse { continue }
		keys, err := sessionUseWorkKey(t.Context(), database.Pool, name)
		if err != nil { t.Fatal(err) }
		if got, want := strings.Join(sessionUseRowKeys(name), ","), strings.Join(keys, ","); got != want { t.Errorf("%s key = %s, database key = %s", name, got, want) }
	}
}

func TestSessionUseWaitAndClosureFollowCopiedCauses(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	for _, table := range []string{"messages", "comments", "definitions"} {
		if _, err := SessionUseWaitSQL(table,"t"); err != nil { t.Errorf("%s wait: %v", table,err) }
		if _, err := SessionUseClosedSQL(table,"t"); err != nil { t.Errorf("%s closure: %v", table,err) }
	}
	waitingMessage(t,database,1,"quoted")
	changeRow(t,database,`insert into messages(id,target,author,body,in_reply_to,replies_to_quote) values
		($1,'person:dave','{"kind":"user","id":"carol"}','quoted words',$2,'waiting words')`,workMessage(2),workMessage(1))
	if got:=waitingCause(t,database,2); got!="uses" { t.Errorf("copied cause = %q",got) }
	changeRow(t,database,`insert into session_use_closures(session_sha256,session_id,project_keys) values($1,'quoted','{}')`,evidenceSessionSHA256("quoted"))
	closed,err:=SessionUseClosedSQL("messages","t")
	if err!=nil { t.Fatal(err) }
	if got:=evidenceSQL(t,database,`select (`+closed+`)::text from messages t where id=$1`,workMessage(2));got!="true" { t.Errorf("copied closure = %s",got) }
}

func TestSessionUseFactsAgreeWithTheEvidenceReader(t *testing.T) {
	t.Parallel()
	database:=openTestStore(t)
	for _,session:=range []string{"script","75000000-0000-4000-8000-000000000001"} {
		recordEvidenceOwn(t,database,personalEvidence(session,"P"))
		waitingSeal(t,database,session)
		want,err:=ReadSessionUseSession(t.Context(),database.Pool,session,true)
		if err!=nil {t.Fatal(err)}
		var sealed,unknown,closed bool
		var projects json.RawMessage
		if err:=database.Pool.QueryRow(t.Context(),`select sealed,origin_unknown,closed_at is not null,project_times from public.session_use_facts($1)`,session).Scan(&sealed,&unknown,&closed,&projects);err!=nil {t.Fatal(err)}
		if sealed!=want.Sealed || unknown==want.SourcesComplete || closed!=want.Closed {t.Errorf("%s SQL=(%t,%t,%t), Go=%+v",session,sealed,unknown,closed,want)}
		if string(projects)!=`{"P": null}` {t.Errorf("%s lines=%s",session,projects)}
	}
}

func ExampleSessionUseViewerMarksSQL() {
	fmt.Println(SessionUseViewerMarksSQL("null::text", "null::text") != "")
	// Output: true
}
