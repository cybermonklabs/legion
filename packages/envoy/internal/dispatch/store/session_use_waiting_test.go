package store

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	sessionUseJudgement = `public.session_use_judged(text, jsonb, text[], jsonb, boolean, boolean, boolean)`
	sessionUseWaitRule  = `public.session_use_waits(text, text, timestamptz)`
)

var (
	waitingOutsider = Viewer{Open: true, Person: "carol"}
	waitingMember   = Viewer{Open: true, Person: "carol", Sees: []string{"PA"}}
	waitingEvery    = Viewer{Open: true, Person: "carol", EveryProject: true, Sees: []string{"PA"}}
)

func provenSession(name string) Viewer { return Viewer{Open: true, Session: name, SessionProven: true} }

func waitingWorkStore(t *testing.T) *Store {
	t.Helper()
	database := openWorkStore(t, "PA")
	activateWaitingRules(t, database)
	return database
}

func activateWaitingRules(t *testing.T, database *Store) {
	t.Helper()
	activateWorkRules(t, database)
	endWorkTakeover(t, database, "20 minutes")
	changeRow(t, database, `update session_use_state set broker_configured = true`)
}

func waitingMessage(t *testing.T, database *Store, number int, session string) {
	t.Helper()
	changeRow(t, database, `insert into messages (id, target, author, body)
		values ($1, 'person:dave', jsonb_build_object('kind', 'session', 'id', $2::text, 'proven', true), 'waiting words')`, workMessage(number), session)
}

func waitingReply(t *testing.T, database *Store, number, quoted int, author string) {
	t.Helper()
	changeRow(t, database, `insert into messages (id, target, author, body, in_reply_to, replies_to_quote)
		values ($1, 'person:dave', $2, 'a quoting reply', $3, 'waiting words')`, workMessage(number), author, workMessage(quoted))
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
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := RecordSessionOrigin(t.Context(), tx, session, "registration", 1, json.RawMessage(`{"kind":"none"}`), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func waitingStep(t *testing.T, database *Store) int {
	t.Helper()
	rewritten, err := database.passSessionUseWaiting(t.Context(), true, func(context.Context) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	return rewritten
}

func waitingVersion(t *testing.T, database *Store, number int) string {
	t.Helper()
	return evidenceSQL(t, database, `select xmin::text from messages where id = $1`, workMessage(number))
}

func requireWaitingRead(t *testing.T, database *Store, number int, viewer Viewer, want int) {
	t.Helper()
	if got := eventSessionRequestCount(t, database, viewer, `select count(*) from messages where id = $1::uuid`, workMessage(number)); got != want {
		t.Errorf("reader %+v reads message %d %d times, want %d", viewer, number, got, want)
	}
}

func requireWaitingCause(t *testing.T, database *Store, number int, want string) {
	t.Helper()
	wait, err := SessionUseWaitSQL("messages", "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := evidenceSQL(t, database, `select coalesce(`+wait+`, '') from messages t where id = $1`, workMessage(number)); got != want {
		t.Errorf("message %d waits for %q, want %q", number, got, want)
	}
}

func requireWaitingLines(t *testing.T, database *Store, number int, want string) {
	t.Helper()
	if got := evidenceSQL(t, database, `select coalesce(string_agg(session_id, ',' order by session_id), '') from session_use_waiting
		where source_table = 'messages' and row_key = jsonb_build_object('id', $1::text)`, workMessage(number)); got != want {
		t.Errorf("message %d has lines for %q, want %q", number, got, want)
	}
}

func TestAnUnsealedEntryDoesNotStopTheOldEntryWalk(t *testing.T) {
	t.Parallel()
	database := openWorkStore(t, "PA")
	recordEvidenceOwn(t, database, personalEvidence("unsealed"))
	recordEvidenceOwn(t, database, personalEvidence("sealed-in-p", "PA"))
	recordEvidenceOwn(t, database, personalEvidence("sealed"))
	for index, session := range []string{"unsealed", "sealed-in-p", "sealed", "unheard"} {
		waitingMessage(t, database, index+1, session)
	}
	activateWaitingRules(t, database)
	waitingSeal(t, database, "sealed-in-p", "sealed")
	requireOutside := func(when string, want ...int) {
		t.Helper()
		for index, count := range want {
			t.Logf("message %d, %s", index+1, when)
			requireWaitingRead(t, database, index+1, waitingOutsider, count)
		}
	}
	requireOutside("before the walk", 1, 1, 1, 1)

	work := openedWork("PA")
	work.brokerConfigured = true
	if step := finishWork(t, database, work); step.Missing != SessionUseNothingMissing {
		t.Fatalf("the walk stopped at an unsealed entry: %+v", step)
	}
	requireEveryTableMarkedDone(t, database)
	requireOutside("after the walk", 0, 0, 1, 0)
	requireProtectedMessages(t, database, "PA", "02")
	requireWaitingRead(t, database, 1, provenSession("unsealed"), 1)
	requireWaitingRead(t, database, 1, waitingEvery, 1)
	requireWaitingCause(t, database, 1, "old")
	if sealed := evidenceSQL(t, database, `select broker_sealed::text from session_use_sessions where session_id = 'unheard'`); sealed != "false" {
		t.Errorf("the walk listed the session that no evidence named with sealed = %s, want false", sealed)
	}

	waitingSeal(t, database, "unsealed")
	waitingStep(t, database)
	requireOutside("after the seal of the first", 1, 0, 1, 0)
	requireWaitingCause(t, database, 1, "")
}

func TestARewriteAndAWaitingPassCannotExposeUnsealedWords(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	waitingMessage(t, database, 1, "waiting")
	changeRow(t, database, `update messages set body = 'replacement words' where id = $1`, workMessage(1))
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, waitingOutsider, 0)
	requireWaitingCause(t, database, 1, "uses")

	editStoredFunction(t, database, "a stamp that drops the mark", functionEdit{sessionUseJudgement, `|| added || marks) key`, `|| added) key`})
	changeRow(t, database, `update messages set body = 'more words' where id = $1`, workMessage(1))
	requireWaitingRead(t, database, 1, waitingOutsider, 1)
}

func TestASealDecidesAWaitingEntryWithoutAnotherUserWrite(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("waiting", "PA"))
	waitingMessage(t, database, 1, "waiting")
	if rewritten := waitingStep(t, database); rewritten != 0 {
		t.Errorf("a pass before the seal wrote %d entries, want 0", rewritten)
	}
	waitingSeal(t, database, "waiting")
	requireWaitingRead(t, database, 1, waitingMember, 0)
	if rewritten := waitingStep(t, database); rewritten != 1 {
		t.Errorf("the pass after the seal wrote %d entries, want 1", rewritten)
	}
	requireWaitingRead(t, database, 1, waitingOutsider, 0)
	requireWaitingRead(t, database, 1, waitingMember, 1)
	requireWaitingCause(t, database, 1, "")
}

func TestAWaitingRowCommittedAfterTheSealIsFoundByPolling(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("late-commit", "PA"))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `insert into messages (id, target, author, body) values
		($1, 'person:dave', '{"kind":"session","id":"late-commit","proven":true}', 'late words')`, workMessage(1)); err != nil {
		t.Fatal(err)
	}
	waitingSeal(t, database, "late-commit")
	waitingStep(t, database)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireWaitingCause(t, database, 1, "uses")
	if rewritten := waitingStep(t, database); rewritten != 1 {
		t.Errorf("the pass after the late commit wrote %d entries, want 1", rewritten)
	}
	requireWaitingCause(t, database, 1, "")
	requireWaitingRead(t, database, 1, waitingMember, 1)
}

func TestEveryUndecidedOriginGetsItsOwnWaitingRow(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	for _, session := range []string{"first", "second"} {
		recordEvidenceOwn(t, database, personalEvidence(session))
	}
	for number := range 2 {
		changeRow(t, database, `insert into messages (id, target, author, body) values
			($1, 'session:second', '{"kind":"session","id":"first","proven":true}', 'two origins')`, workMessage(number+1))
		requireWaitingLines(t, database, number+1, "first,second")
	}
	changeRow(t, database, `delete from session_use_waiting where session_id = 'second' and row_key = jsonb_build_object('id', $1::text)`, workMessage(2))

	waitingSeal(t, database, "first")
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, waitingOutsider, 0)
	requireWaitingRead(t, database, 2, waitingOutsider, 1)
	waitingSeal(t, database, "second")
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, waitingOutsider, 1)
}

func TestASealedUnknownOriginIsNotRewrittenOnEveryPoll(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	const session = "73000000-0000-4000-8000-000000000001"
	waitingSeal(t, database, session)
	waitingMessage(t, database, 1, session)
	requireWaitingCause(t, database, 1, "origin")
	before := waitingVersion(t, database, 1)
	for range 3 {
		if rewritten := waitingStep(t, database); rewritten != 0 {
			t.Fatalf("a pass without new evidence wrote %d entries, want 0", rewritten)
		}
	}
	if after := waitingVersion(t, database, 1); after != before {
		t.Fatalf("three idle passes changed the row version from %s to %s", before, after)
	}

	const rule, control = `when not facts.origin_known then`, `when not facts.origin_known and since <> 'infinity'::timestamptz then`
	editStoredFunction(t, database, "a job that asks for the seal alone", functionEdit{sessionUseWaitRule, rule, control})
	if rewritten := waitingStep(t, database); rewritten == 0 {
		t.Error("a job that asks for the seal alone wrote nothing, so the idle passes prove nothing")
	}
	editStoredFunction(t, database, "the rule again", functionEdit{sessionUseWaitRule, control, rule})

	requireWaitingRead(t, database, 1, waitingOutsider, 0)
	waitingOrigin(t, database, session)
	if rewritten := waitingStep(t, database); rewritten != 1 {
		t.Errorf("the pass after the origin is known wrote %d entries, want 1", rewritten)
	}
	requireWaitingRead(t, database, 1, waitingOutsider, 1)
}

func TestARestoreClosureKeepsUndecidedWordsAndStopsRepairingThem(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("restore-pending"))
	waitingMessage(t, database, 1, "restore-pending")
	changeRow(t, database, `insert into session_use_closures (session_sha256, session_id, project_keys) values ($1, 'restore-pending', '{}')`,
		evidenceSessionSHA256("restore-pending"))
	closed, err := SessionUseClosedSQL("messages", "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := evidenceSQL(t, database, `select (`+closed+`)::text from messages t where id = $1`, workMessage(1)); got != "true" {
		t.Errorf("the waiting entry is closed = %s, want true", got)
	}
	waitingSeal(t, database, "restore-pending")
	before := waitingVersion(t, database, 1)
	for range 3 {
		if rewritten := waitingStep(t, database); rewritten != 0 {
			t.Errorf("a pass wrote %d entries of a closed session, want 0", rewritten)
		}
	}
	if after := waitingVersion(t, database, 1); after != before {
		t.Errorf("three passes changed the row version of a closed entry from %s to %s", before, after)
	}
	changeRow(t, database, `update messages set body = 'replacement words' where id = $1`, workMessage(1))
	requireWaitingRead(t, database, 1, waitingOutsider, 0)
	requireWaitingCause(t, database, 1, "uses")

	editStoredFunction(t, database, "a judgement that does not read the closures", functionEdit{sessionUseWaitRule, `since <= facts.closed_at or `, ``})
	changeRow(t, database, `update messages set body = 'more words' where id = $1`, workMessage(1))
	requireWaitingRead(t, database, 1, waitingOutsider, 1)
}

func TestOnlyReservedUndecidedMarksAreRemoved(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, key := range []string{"*session:x", "*writer:session:x", "*writer:person:p", "*writer:system"} {
		if !IsUndecidedMark(key) {
			t.Errorf("%q is not recognised", key)
		}
	}
	for _, key := range []string{"*", "!", "*other", "*session:", "*writer:person:", "*writer:system:x", "PA", ""} {
		if IsUndecidedMark(key) {
			t.Errorf("%q was recognised as an undecided mark", key)
		}
	}
	if got := evidenceSQL(t, database, `select array_to_json(public.session_use_unmarked(array['PA','*session:x',null,'*','!','','*other','QA','*writer:system']))::text`); got != `["PA",null,"*","!","","*other","QA"]` {
		t.Errorf("unmarked = %s", got)
	}
	if got := evidenceSQL(t, database, `select (public.session_use_unmarked(null::text[]) is null)::text`); got != "true" {
		t.Errorf("null targets became known: %s", got)
	}
}

func TestSessionUseRowKeysMatchTheDatabasePrimaryKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		_, listed := sessionUseKeyColumns[name]
		if !listed && !RowSecurityClasses.judgesSessionUse(name) && !RowSecurityClasses.boundsPropagation(name) {
			continue
		}
		keys, err := sessionUsePrimaryKey(t.Context(), database.Pool, name)
		if err != nil {
			t.Fatal(err)
		}
		if got := sessionUseRowKeys(name); !slices.Equal(got, keys) {
			t.Errorf("%s names its rows by %q, its primary key is %q", name, got, keys)
		}
	}
}

func TestSessionUseWaitAndClosureFollowCopiedCauses(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	waitingMessage(t, database, 1, "quoted")
	waitingReply(t, database, 2, 1, `{"kind":"user","id":"carol"}`)
	requireWaitingCause(t, database, 2, "uses")
	changeRow(t, database, `insert into session_use_closures (session_sha256, session_id, project_keys) values ($1, 'quoted', '{}')`, evidenceSessionSHA256("quoted"))
	closed, err := SessionUseClosedSQL("messages", "t")
	if err != nil {
		t.Fatal(err)
	}
	if got := evidenceSQL(t, database, `select (`+closed+`)::text from messages t where id = $1`, workMessage(2)); got != "true" {
		t.Errorf("the reply is closed = %s, want true", got)
	}
}

func TestTheDatabaseAnswersWhatEachTableWaitsFor(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if !RowSecurityClasses[name].installed() {
			continue
		}
		wait, err := SessionUseWaitSQL(name, "t")
		if err != nil {
			t.Fatal(err)
		}
		closed, err := SessionUseClosedSQL(name, "t")
		if err != nil {
			t.Fatal(err)
		}
		known, err := SessionUseKnownTargetsSQL(name, "t")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `select `+wait+`, `+closed+`, `+known+` from public.`+name+` t`); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSessionUseFactsAgreeWithTheEvidenceReader(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, session := range []string{"script", "75000000-0000-4000-8000-000000000001"} {
		recordEvidenceOwn(t, database, personalEvidence(session, "PA"))
		waitingSeal(t, database, session)
		want, err := ReadSessionUseSession(t.Context(), database.Pool, session, true)
		if err != nil {
			t.Fatal(err)
		}
		var sealed, known, closed, unknown bool
		var projects json.RawMessage
		if err := database.Pool.QueryRow(t.Context(), `select sealed, origin_known, closed_at is not null, projects_unknown, project_times from public.session_use_facts($1)`,
			session).Scan(&sealed, &known, &closed, &unknown, &projects); err != nil {
			t.Fatal(err)
		}
		if sealed != want.Sealed || known != want.SourcesComplete || closed != want.Closed || unknown != want.ProjectsUnknown {
			t.Errorf("%s: SQL says sealed=%t known=%t closed=%t unknown=%t, Go says %+v", session, sealed, known, closed, unknown, want)
		}
		if string(projects) != `{"PA": null}` {
			t.Errorf("%s has the lines %s", session, projects)
		}
	}
}

func TestTwoUndecidedWritersOfAQuoteAreReadByNeitherAlone(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	for _, session := range []string{"first", "second"} {
		recordEvidenceOwn(t, database, personalEvidence(session))
	}
	waitingMessage(t, database, 1, "first")
	waitingReply(t, database, 2, 1, `{"kind":"session","id":"second","proven":true}`)
	waitingMessage(t, database, 3, "second")
	requireWaitingRead(t, database, 1, provenSession("first"), 1)
	requireWaitingRead(t, database, 3, provenSession("second"), 1)
	requireWaitingRead(t, database, 2, provenSession("first"), 0)
	requireWaitingRead(t, database, 2, provenSession("second"), 0)
	requireWaitingRead(t, database, 2, waitingEvery, 1)

	waitingSeal(t, database, "first")
	waitingStep(t, database)
	requireWaitingRead(t, database, 2, provenSession("second"), 1)
	requireWaitingRead(t, database, 2, waitingOutsider, 0)
	waitingSeal(t, database, "second")
	waitingStep(t, database)
	requireWaitingRead(t, database, 2, waitingOutsider, 1)
}

func TestAQuoteTakesTheProjectsOfASessionWhoseMessageIsLost(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	for _, session := range []string{"first", "second"} {
		recordEvidenceOwn(t, database, personalEvidence(session, "PA"))
	}
	quoteAndLose := func(source, reply int, session string) {
		t.Helper()
		waitingMessage(t, database, source, session)
		waitingReply(t, database, reply, source, `{"kind":"user","id":"alice"}`)
		loseWaitingMessage(t, database, source)
		requireWaitingRead(t, database, reply, waitingMember, 0)
	}

	quoteAndLose(1, 2, "first")
	waitingSeal(t, database, "first")
	waitingStep(t, database)
	requireWaitingRead(t, database, 2, waitingOutsider, 0)
	requireWaitingRead(t, database, 2, waitingMember, 1)

	quoteAndLose(3, 4, "second")
	waitingSeal(t, database, "second")
	editStoredFunction(t, database, "a judgement that forgets a lost source", functionEdit{sessionUseJudgement, `where not rewritten and not exists(`, `where false and not exists(`})
	waitingStep(t, database)
	requireWaitingRead(t, database, 4, waitingOutsider, 1)
}

func loseWaitingMessage(t *testing.T, database *Store, number int) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `delete from messages where id = $1`, workMessage(number))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestABroadcastWaitsForEachSessionThatItReached(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	broadcast := func(id string, first int, sessions ...string) {
		t.Helper()
		changeRow(t, database, `insert into broadcasts (id, author, body, delivery) values ($1, '{"kind":"user","id":"alice"}', 'to all', 'btw')`, id)
		for index, session := range sessions {
			recordEvidenceOwn(t, database, personalEvidence(session))
			changeRow(t, database, `insert into messages (id, target, author, body, broadcast_id, broadcast_position)
				values ($1, 'session:' || $2::text, '{"kind":"user","id":"alice"}', 'to all', $3, $4)`, workMessage(first+index), session, id, index+1)
		}
	}
	requireRead := func(id string, viewer Viewer, want int) {
		t.Helper()
		if got := eventSessionRequestCount(t, database, viewer, `select count(*) from broadcasts where id = $1::uuid`, id); got != want {
			t.Errorf("reader %+v reads broadcast %s %d times, want %d", viewer, id, got, want)
		}
	}
	const (
		kept    = "76000000-0000-4000-8000-000000000001"
		lost    = "76000000-0000-4000-8000-000000000002"
		control = "76000000-0000-4000-8000-000000000003"
	)
	broadcast(kept, 1, "first", "second")
	requireRead(kept, Viewer{Open: true, Person: "alice"}, 1)
	requireRead(kept, waitingOutsider, 0)
	waitingSeal(t, database, "first")
	waitingStep(t, database)
	requireRead(kept, waitingOutsider, 0)
	waitingSeal(t, database, "second")
	waitingStep(t, database)
	requireRead(kept, waitingOutsider, 1)

	broadcast(lost, 3, "third", "fourth")
	loseWaitingMessage(t, database, 3)
	waitingSeal(t, database, "third")
	waitingStep(t, database)
	requireRead(lost, waitingOutsider, 0)
	waitingSeal(t, database, "fourth")
	waitingStep(t, database)
	requireRead(lost, waitingOutsider, 1)

	editStoredFunction(t, database, "a stamp that judges no mark that it copies again", functionEdit{`public.broadcasts_row_security_stamp()`,
		`session_use_recopied and session_use_marked`, `false and session_use_marked`})
	broadcast(control, 5, "fifth", "sixth")
	loseWaitingMessage(t, database, 5)
	waitingSeal(t, database, "fifth")
	waitingStep(t, database)
	requireRead(control, waitingOutsider, 1)
}

func TestAPersonalUseAfterTheWalkHidesWhatIsWrittenLater(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	recordEvidenceOwn(t, database, personalEvidence("script"))
	waitingSeal(t, database, "script")
	waitingMessage(t, database, 1, "script")
	work := openedWork("PA")
	work.brokerConfigured = true
	if step := finishWork(t, database, work); step.Missing != SessionUseNothingMissing {
		t.Fatalf("the finished work misses %q", step.Missing)
	}
	recordEvidenceOwn(t, database, personalEvidence("script", "PA"))
	waitingMessage(t, database, 2, "script")
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, waitingOutsider, 1)
	requireWaitingRead(t, database, 2, waitingOutsider, 0)
	requireWaitingRead(t, database, 2, waitingMember, 1)
}

func TestAnEditedMessageTakesTheProjectsUsedBeforeItsEdit(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	waitingMessage(t, database, 1, "timed")
	waitingMessage(t, database, 2, "timed")
	use, issued := evidenceUse(1, "timed", "PA"), evidenceRow(2, oauthwire.IssuedWithYes, "timed")
	use.ProjectScope, issued.UseNumber = new("person"), new(int64(1))
	for _, row := range []oauthwire.NumberedUse{use, issued} {
		evidenceBatch(t, database, oauthwire.NumberedUses{After: row.Number - 1, Uses: []oauthwire.NumberedUse{row}, BrokerNewest: row.Number,
			KnewRowRulesSince: new(workActivation), KnewEffectiveOn: new(true)})
	}
	changeRow(t, database, `update messages set body = 'words after the use', edited_at = now() where id = $1`, workMessage(2))
	waitingSeal(t, database, "timed")
	waitingStep(t, database)
	for number, outsider := range map[int]int{1: 1, 2: 0} {
		requireWaitingCause(t, database, number, "")
		requireWaitingRead(t, database, number, waitingOutsider, outsider)
		requireWaitingRead(t, database, number, waitingMember, 1)
	}
}

func TestASessionNameTooLongForEvidenceTakesEveryPrivateProjectAtOnce(t *testing.T) {
	t.Parallel()
	database := waitingWorkStore(t)
	longest, longer := strings.Repeat("n", MaxSessionIDBytes), strings.Repeat("n", MaxSessionIDBytes+1)
	if number := recordEvidenceOwn(t, database, personalEvidence(longest)); number == 0 {
		t.Error("the use of a session with the longest name got no number")
	}
	if number := recordEvidenceOwn(t, database, personalEvidence(longer)); number != 0 {
		t.Errorf("the use of a session with a longer name got the number %d", number)
	}
	waitingMessage(t, database, 1, longest)
	waitingMessage(t, database, 2, longer)
	requireWaitingLines(t, database, 1, longest)
	requireWaitingLines(t, database, 2, "")
	requireWaitingRead(t, database, 1, waitingMember, 0)
	requireWaitingRead(t, database, 2, waitingMember, 1)
	requireWaitingRead(t, database, 2, waitingOutsider, 0)

	waitingSeal(t, database, longest)
	waitingStep(t, database)
	requireWaitingRead(t, database, 1, waitingOutsider, 1)
}
