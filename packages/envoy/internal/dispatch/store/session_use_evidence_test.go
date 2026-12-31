package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func evidenceUse(number int64, session, project string) oauthwire.NumberedUse {
	projects := []string{}
	if project != "" {
		projects = append(projects, project)
	}
	return oauthwire.NumberedUse{Number: number, Kind: oauthwire.UseRecord, Session: session,
		Principal: new("account:example"), Principals: []string{}, CoveredBy: []int64{}, TokenUse: oauthwire.TokenUse{
			Person: new("person@example.com"), Service: new(""), ProjectScope: new("named"), Projects: &projects}}
}

func evidenceRow(number int64, kind, session string) oauthwire.NumberedUse {
	return oauthwire.NumberedUse{Number: number, Kind: kind, Session: session, Principals: []string{}, CoveredBy: []int64{}}
}

func evidenceBatch(t *testing.T, database *Store, batch oauthwire.NumberedUses) oauthwire.UseConfirmation {
	t.Helper()
	if batch.Uses == nil {
		batch.Uses = []oauthwire.NumberedUse{}
	}
	if batch.OwnUses == nil {
		batch.OwnUses = []oauthwire.OwnSessionUse{}
	}
	if batch.HeldOwn == nil {
		batch.HeldOwn = []int64{}
	}
	if batch.NotHeldOwn == nil {
		batch.NotHeldOwn = []int64{}
	}
	if batch.HistoricalAccounts == nil {
		batch.HistoricalAccounts = []oauthwire.HistoricalAccount{}
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	receipt, err := IngestBrokerUses(t.Context(), tx, batch)
	if err != nil {
		t.Fatal(err)
	}
	if err := receipt.ValidateFor(batch); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func evidenceState(t *testing.T, database *Store) SessionUseState {
	t.Helper()
	state, err := ReadSessionUseState(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func recordEvidenceOwn(t *testing.T, database *Store, own oauthwire.OwnSessionUse) int64 {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	number, _, err := RecordOwnSessionUse(t.Context(), tx, own, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return number
}

func personalEvidence(session string, projects ...string) oauthwire.OwnSessionUse {
	if projects == nil {
		projects = []string{}
	}
	return oauthwire.OwnSessionUse{Kind: oauthwire.OwnUseRecord, Session: session,
		Person: new("person@example.com"), Projects: &projects, TranscriptSources: json.RawMessage("null")}
}

func evidenceSQL(t *testing.T, database *Store, statement string, args ...any) string {
	t.Helper()
	var value string
	if err := database.Pool.QueryRow(t.Context(), statement, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestBrokerUsesCommitOnlyTheirReceivedPrefix(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	page := make([]oauthwire.NumberedUse, oauthwire.MaxNumberedUses)
	for index := range page {
		page[index] = evidenceUse(int64(index+1)*10, "paged-session", "")
	}
	receipt := evidenceBatch(t, database, oauthwire.NumberedUses{Uses: page, BrokerNewest: 5010})
	if receipt.Confirmed != 5000 || receipt.Reset || receipt.BrokerComplete || evidenceState(t, database).Broker != 5000 {
		t.Fatalf("first page confirmed %+v; want received prefix 5000, not head 5010", receipt)
	}
	last := evidenceRow(5010, oauthwire.SealedRecord, "paged-session")
	receipt = evidenceBatch(t, database, oauthwire.NumberedUses{After: 5000, Uses: []oauthwire.NumberedUse{last}, BrokerNewest: 5010})
	if receipt.Confirmed != 5010 || !receipt.BrokerComplete {
		t.Fatalf("last page = %+v", receipt)
	}
	if got := evidenceSQL(t, database, `select broker_sealed::text from agent_sessions where id='paged-session'`); got != "true" {
		t.Fatal(got)
	}
}

func TestBrokerResetLeavesTheSubmittedBatchUntouched(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceUse(10, "kept", "")}, BrokerNewest: 10})
	receipt := evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, Uses: []oauthwire.NumberedUse{evidenceUse(30, "not-stored", "")}, BrokerNewest: 30})
	if !receipt.Reset || receipt.Confirmed != 10 || receipt.BrokerComplete {
		t.Fatalf("reset = %+v", receipt)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_broker_records where number=30`); got != "0" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from agent_sessions where id='not-stored'`); got != "0" {
		t.Fatal(got)
	}
}

func usedNumbers(uses []oauthwire.NumberedUse) []int64 {
	numbers := make([]int64, len(uses))
	for index, use := range uses {
		numbers[index] = use.Number
	}
	return numbers
}

func TestBrokerGetsBackEachRecordThatItsMessageLacks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	held := map[int64]oauthwire.NumberedUse{}
	stored := []oauthwire.NumberedUse{}
	for _, number := range []int64{10, 20, 30, 40, 50} {
		held[number] = evidenceUse(number, fmt.Sprintf("restored-%d", number), "")
		stored = append(stored, held[number])
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: stored, BrokerNewest: 50})
	for _, message := range []struct {
		name      string
		after     int64
		carried   []oauthwire.NumberedUse
		newest    int64
		returned  []int64
		confirmed int64
		complete  bool
	}{
		{name: "every record", returned: []int64{10, 20, 30, 40, 50}, complete: true},
		{name: "below, between and above", carried: []oauthwire.NumberedUse{held[20], held[40]}, newest: 40, returned: []int64{10, 30, 50}, confirmed: 40, complete: true},
		{name: "after a confirmed number", after: 20, carried: []oauthwire.NumberedUse{held[40]}, newest: 40, returned: []int64{30, 50}, confirmed: 40, complete: true},
		{name: "a page before the last", carried: []oauthwire.NumberedUse{held[20]}, newest: 40, returned: []int64{10}, confirmed: 20},
	} {
		t.Run(message.name, func(t *testing.T) {
			answer := evidenceBatch(t, database, oauthwire.NumberedUses{After: message.after, Uses: message.carried, BrokerNewest: message.newest})
			if !slices.Equal(usedNumbers(answer.BrokerUses), message.returned) || answer.Confirmed != message.confirmed || answer.Reset || answer.BrokerComplete != message.complete {
				t.Fatalf("answer = %+v, want the records %v, confirmed %d and complete %t", answer, message.returned, message.confirmed, message.complete)
			}
			for _, use := range answer.BrokerUses {
				if !reflect.DeepEqual(use, held[use.Number]) {
					t.Errorf("record %d came back as %+v, want %+v", use.Number, use, held[use.Number])
				}
			}
		})
	}
}

func TestBrokerThatLostMoreThanOneAnswerHoldsGetsEverythingBack(t *testing.T) {
	t.Parallel()
	for _, lost := range []struct {
		name    string
		records int
		heldFor string
	}{
		{"more records", 2*oauthwire.MaxNumberedUses + 1, ""},
		{"more bytes", 5, strings.Repeat("x", oauthwire.MaxUseBytes/4)},
		{"more bytes in the answer than in the database", 5, strings.Repeat("<", oauthwire.MaxUseBytes/4/len(`\u003c`))},
	} {
		t.Run(lost.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			stored := make([]oauthwire.NumberedUse, lost.records+1)
			for index := range stored {
				stored[index] = evidenceUse(int64(index+1), "restored", "")
				if index < lost.records {
					stored[index].HeldFor = &lost.heldFor
				}
			}
			newest := int64(len(stored))
			for page := range slices.Chunk(stored, oauthwire.MaxNumberedUses) {
				evidenceBatch(t, database, oauthwire.NumberedUses{After: page[0].Number - 1, Uses: page, BrokerNewest: newest})
			}
			broker, after, resets, complete := []oauthwire.NumberedUse{stored[lost.records]}, int64(0), 0, false
			for range 10 {
				page := slices.DeleteFunc(slices.Clone(broker), func(use oauthwire.NumberedUse) bool { return use.Number <= after })
				page = page[:min(len(page), oauthwire.MaxNumberedUses)]
				answer := evidenceBatch(t, database, oauthwire.NumberedUses{After: after, Uses: page, BrokerNewest: newest})
				if answer.Reset {
					resets++
					if answer.Confirmed != after || answer.BrokerComplete {
						t.Fatalf("a message after %d was reset to %d and complete %t, want %d and false", after, answer.Confirmed, answer.BrokerComplete, after)
					}
				}
				body, err := json.Marshal(answer.BrokerUses)
				if err != nil {
					t.Fatal(err)
				}
				if len(answer.BrokerUses) > oauthwire.MaxNumberedUses || len(body) > oauthwire.MaxUseBytes {
					t.Fatalf("one answer returned %d records in a list of %d bytes", len(answer.BrokerUses), len(body))
				}
				broker, after = append(broker, answer.BrokerUses...), answer.Confirmed
				slices.SortFunc(broker, func(left, right oauthwire.NumberedUse) int { return int(left.Number - right.Number) })
				if complete = answer.BrokerComplete; complete {
					break
				}
			}
			if !complete || resets == 0 || !reflect.DeepEqual(broker, stored) {
				t.Fatalf("complete %t after %d resets, and the broker holds %v, want every one of %d records", complete, resets, usedNumbers(broker), len(stored))
			}
		})
	}
}

func TestBrokerNumberedPayloadCannotBeRewritten(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	batch := oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceUse(10, "immutable", "")}, BrokerNewest: 10}
	evidenceBatch(t, database, batch)
	evidenceBatch(t, database, batch)
	batch.Uses[0].Person = new("other@example.com")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := IngestBrokerUses(t.Context(), tx, batch); !errors.Is(err, ErrBrokerUseConflict) {
		t.Fatalf("changed payload = %v", err)
	}
	if got := evidenceSQL(t, database, `select payload->>'person' from session_use_broker_records where number=10`); got != "person@example.com" {
		t.Fatal(got)
	}
}

func TestOverlappingBrokerSendersNeverRewindEvidence(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	start := make(chan struct{})
	failures := make(chan error, 2)
	var running sync.WaitGroup
	for _, records := range [][]oauthwire.NumberedUse{
		{evidenceUse(10, "overlap-a", ""), evidenceUse(20, "overlap-b", "")},
		{evidenceUse(10, "overlap-a", ""), evidenceUse(20, "overlap-b", ""), evidenceUse(40, "overlap-c", "")},
	} {
		running.Go(func() {
			<-start
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				failures <- err
				return
			}
			defer tx.Rollback(t.Context())
			_, err = IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{Uses: records, BrokerNewest: 40})
			if err == nil {
				err = tx.Commit(t.Context())
			}
			failures <- err
		})
	}
	close(start)
	running.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if state := evidenceState(t, database); state.Broker != 40 {
		t.Fatalf("state = %+v", state)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_broker_records`); got != "3" {
		t.Fatal(got)
	}
}

func TestBrokerEvidencePreservesNullEmptyAndOldPrincipals(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	unknown, empty := evidenceUse(10, "unknown-claims", ""), evidenceUse(20, "explicit-empty", "")
	unknown.Person, unknown.Projects, unknown.Principal, unknown.Service = nil, nil, nil, nil
	empty.Person = new("")
	old := evidenceRow(30, oauthwire.BeforeRecords, "old-session")
	old.Principals = []string{"account:a", "account:b"}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{unknown, empty, old}, BrokerNewest: 30})
	if got := evidenceSQL(t, database, `select jsonb_build_array(payload->'person',payload->'projects',payload->'principal',payload->'service')::text from session_use_broker_records where number=10`); got != `[null, null, null, null]` {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select jsonb_build_array(payload->'person',payload->'projects')::text from session_use_broker_records where number=20`); got != `["", []]` {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select broker_history||':'||seen_before::text||':'||(person is null)::text from agent_sessions where id='old-session'`); got != "before_records:true:true" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select array_to_string(broker_principals,',') from agent_sessions where id='old-session'`); got != "account:a,account:b" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select session_projects_unknown::text from agent_sessions where id='unknown-claims'`); got != "true" {
		t.Fatal(got)
	}
}

func TestBrokerRejectsMalformedBatchesBeforeWriting(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, batch := range []oauthwire.NumberedUses{
		{After: -1},
		{Uses: []oauthwire.NumberedUse{evidenceUse(20, "descending", ""), evidenceUse(10, "descending", "")}, BrokerNewest: 20},
		{Uses: []oauthwire.NumberedUse{evidenceUse(10, strings.Repeat("s", MaxSessionIDBytes+1), "")}, BrokerNewest: 10},
		{Uses: []oauthwire.NumberedUse{evidenceUse(10, "beyond-head", "")}, BrokerNewest: 9},
		{Uses: []oauthwire.NumberedUse{evidenceRow(10, oauthwire.IssuedWithYes, "no-reference")}, BrokerNewest: 10},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, ingestErr := IngestBrokerUses(t.Context(), tx, batch)
		_ = tx.Rollback(t.Context())
		if ingestErr == nil {
			t.Fatalf("invalid batch accepted: %+v", batch)
		}
	}
	if state := evidenceState(t, database); state.Broker != 0 {
		t.Fatalf("state = %+v", state)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{})
}

func TestOwnReplayPagesRetainOriginalNumbersAndLastSeal(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for index := range 501 {
		recordEvidenceOwn(t, database, personalEvidence(fmt.Sprintf("own-%03d", index)))
	}
	first := evidenceBatch(t, database, oauthwire.NumberedUses{})
	if len(first.OwnUses) != 500 || first.OwnComplete || len(first.SessionsToSeal) != 500 || first.SealsComplete {
		t.Fatalf("first page = %+v", first)
	}
	last := first.OwnUses[499].Number
	second := evidenceBatch(t, database, oauthwire.NumberedUses{OwnNewest: last, SealCursor: first.SealCursor})
	if len(second.OwnUses) != 1 || !second.OwnComplete || second.OwnUses[0].Number != first.OwnNewest {
		t.Fatalf("second page = %+v", second)
	}
	replayed := second.OwnUses[0]
	changeRow(t, database, `delete from session_use_own_records where number=$1`, replayed.Number)
	wrapper := evidenceRow(10, oauthwire.DispatchOwnRecord, replayed.Session)
	wrapper.Own = &replayed
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 10})
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_own_records`); got != "501" {
		t.Fatal(got)
	}
	if evidenceState(t, database).OwnAny != replayed.Number {
		t.Fatal("own replay allocated a replacement number")
	}
}

func TestOwnUseNumbersStayInvisibleUntilEarlierCommit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(t.Context())
	number, _, err := RecordOwnSessionUse(t.Context(), first, personalEvidence("first-writer"), "", true)
	if err != nil {
		t.Fatal(err)
	}
	second, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback(t.Context())
	if _, err := second.Exec(t.Context(), `set local lock_timeout='1ms'`); err != nil {
		t.Fatal(err)
	}
	_, _, err = RecordOwnSessionUse(t.Context(), second, personalEvidence("second-writer"), "", true)
	if !ReadSQLState(err).Is("55P03") {
		t.Fatalf("second writer escaped commit lock: %v", err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_own_records`); got != "0" {
		t.Fatal(got)
	}
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next := recordEvidenceOwn(t, database, personalEvidence("second-writer")); next <= number {
		t.Fatalf("numbers %d then %d", number, next)
	}
}

func TestOwnUnresolvedAppendDoesNotWaitForSessionRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "agent_sessions", map[string]any{"id": "locked-personal"})
	blocker, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(t.Context())
	if _, err := blocker.Exec(t.Context(), `select from agent_sessions where id='locked-personal' for update`); err != nil {
		t.Fatal(err)
	}
	own := personalEvidence("locked-personal", "PA")
	own.Unresolved, own.Person = true, nil
	number := recordEvidenceOwn(t, database, own)
	if got := evidenceSQL(t, database, `select use->'person'::text from session_use_own_records where number=$1`, number); got != "null" {
		t.Fatal(got)
	}
}

func TestARepeatedUseWaitsForNoWriterThatNamesItsSession(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for session, record := range map[string]func(tx pgx.Tx, session, project string) error{
		"personal-and-named": func(tx pgx.Tx, session, project string) error {
			_, _, err := RecordOwnSessionUse(t.Context(), tx, personalEvidence(session, project), "", true)
			return err
		},
		"proven-and-named": func(tx pgx.Tx, session, project string) error {
			use := evidenceUse(0, session, project)
			_, _, err := RecordProvenSessionUse(t.Context(), tx, SessionUse{Session: session, Person: *use.Person, Projects: *use.Projects, Broker: true},
				oauthwire.SessionUse{Session: session, Principal: use.Principal, Person: use.Person, Service: use.Service, ProjectScope: use.ProjectScope, Projects: use.Projects}, true)
			return err
		},
	} {
		t.Run(session, func(t *testing.T) {
			recordAtOnce := func(project string) error {
				return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(t.Context(), `set local lock_timeout='1ms'`); err != nil {
						return err
					}
					return record(tx, session, project)
				})
			}
			if err := recordAtOnce("PA"); err != nil {
				t.Fatal(err)
			}
			writer, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(t.Context())
			if _, err := writer.Exec(t.Context(), `select from agent_sessions where id=$1 for key share`, session); err != nil {
				t.Fatal(err)
			}
			if err := recordAtOnce("PA"); err != nil {
				t.Errorf("a repeated use waits for a writer that names its session: %v", err)
			}
			if err := recordAtOnce("PB"); !ReadSQLState(err).Is("55P03") {
				t.Errorf("a new use passes a writer that names its session: %v", err)
			}
		})
	}
}

func TestSessionOriginPersistsUnknownAndProjectFloorMeaning(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	origin := func(session, registration string, at int64, raw string) int64 {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		number, err := RecordSessionOrigin(t.Context(), tx, session, registration, at, json.RawMessage(raw), true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		return number
	}
	unknown := origin("unknown-origin", "registration-a", 1000, "")
	if got := evidenceSQL(t, database, `select ever_registered::text||':'||(transcript_sources is null)::text from session_use_sessions where session_id='unknown-origin'`); got != "true:true" {
		t.Fatal(got)
	}
	none := origin("none-origin", "registration-b", 2000, `{"kind":"none"}`)
	if again := origin("none-origin", "registration-b", 2000, `{"kind":"none"}`); again != none {
		t.Fatalf("repeat allocated %d after %d", again, none)
	}
	if state := evidenceState(t, database); state.OwnAny != none || unknown >= none {
		t.Fatalf("none floor = %+v", state)
	}
	named := origin("fork-origin", "registration-c", 3000, `{"kind":"sessions","sessions":["private-parent"]}`)
	if state := evidenceState(t, database); state.OwnAny != named {
		t.Fatalf("fork floor = %+v", state)
	}
	page := evidenceBatch(t, database, oauthwire.NumberedUses{OwnNewest: none}).OwnUses
	if len(page) != 1 || page[0].Registration == nil || *page[0].Registration != "registration-c" || page[0].RegisteredAt == nil || *page[0].RegisteredAt != 3000 {
		t.Fatalf("origin replay = %+v", page)
	}
	origin("fork-origin", "older-registration", 2000, `{"kind":"none"}`)
	if got := evidenceSQL(t, database, `select transcript_registration from session_use_sessions where session_id='fork-origin'`); got != "registration-c" {
		t.Fatal(got)
	}
}

func TestRestoreRequiresTheExactOwnRecordNotAHigherNumber(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "BEFORE"})
	first := recordEvidenceOwn(t, database, personalEvidence("lost-own", "BEFORE"))
	second := recordEvidenceOwn(t, database, personalEvidence("later-own"))
	changeRow(t, database, `delete from session_use_own_records where number=$1`, first)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	state, err := ObserveSessionUseFloor(t.Context(), tx, 0, []SessionUseOutstanding{{Number: first, SessionSHA256: evidenceSessionSHA256("lost-own")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state.RestoreRevision != 1 || len(state.MissingOwn) != 1 || state.MissingOwn[0].Number != first {
		t.Fatalf("missing exact record = %+v", state)
	}
	recordEvidenceOwn(t, database, personalEvidence("after-restore"))
	if state := evidenceState(t, database); len(state.MissingOwn) != 1 || state.MissingOwn[0].Number != first || state.OwnAny <= second {
		t.Fatalf("later row laundered missing record: %+v", state)
	}
	plant(t, database, "projects", map[string]any{"key": "AFTER"})
	request := evidenceBatch(t, database, oauthwire.NumberedUses{})
	if !slices.Contains(request.MissingOwn, first) || !request.OwnComplete {
		t.Fatalf("the answer asks for %v and says that it sends every record of its own: %t, want %d and true", request.MissingOwn, request.OwnComplete, first)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{NotHeldOwn: []int64{first}, OwnNewest: request.OwnNewest})
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "1" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select resolution from session_use_floor_losses where number=$1`, first); got != "closed" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select array_to_string(project_keys,',') from session_use_closures`); got != "BEFORE" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_floor_losses where resolution is null`); got != "0" {
		t.Fatal(got)
	}
}

func TestExactOwnReplayResolvesHoleWithoutClosingSession(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	original := personalEvidence("recovered", "PA")
	original.Number = recordEvidenceOwn(t, database, original)
	changeRow(t, database, `delete from session_use_own_records where number=$1`, original.Number)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := ObserveSessionUseFloor(t.Context(), tx, 0, []SessionUseOutstanding{{Number: original.Number, SessionSHA256: evidenceSessionSHA256(original.Session)}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wrapper := evidenceRow(10, oauthwire.DispatchOwnRecord, original.Session)
	wrapper.Own = &original
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 10})
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_floor_losses where resolution is null`); got != "0" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "0" {
		t.Fatal(got)
	}
}

func TestBrokerTakeoverRequiresCurrentActivationAndEverySeal(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	activation := "2026-12-29T09:00:00Z"
	ownNumber := recordEvidenceOwn(t, database, personalEvidence("personal-only"))
	plant(t, database, "messages", map[string]any{"id": "00000000-0000-4000-8000-000000000001", "author": json.RawMessage(`{"kind":"session","id":"ended-entry-only"}`), "target": "session:recipient-only", "body": "old"})
	finishEvidenceCensus(t, database)
	first := evidenceBatch(t, database, oauthwire.NumberedUses{KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	if evidenceState(t, database).TakeoverEnd != nil || first.SealsComplete || !slices.Contains(first.SessionsToSeal, "ended-entry-only") || !slices.Contains(first.SessionsToSeal, "personal-only") {
		t.Fatalf("premature takeover = %+v", first)
	}
	rows := make([]oauthwire.NumberedUse, len(first.SessionsToSeal))
	for index, session := range first.SessionsToSeal {
		rows[index] = evidenceRow(int64(index+1), oauthwire.SealedRecord, session)
	}
	last := int64(len(rows))
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: rows, BrokerNewest: last, OwnNewest: first.OwnNewest, HeldOwn: []int64{ownNumber}, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	if evidenceState(t, database).TakeoverEnd == nil {
		t.Fatal("complete current activation has no takeover end")
	}
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T10:00:00Z',seen_at=null`)
	evidenceBatch(t, database, oauthwire.NumberedUses{After: last, BrokerNewest: last, OwnNewest: first.OwnNewest, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	if evidenceState(t, database).TakeoverEnd != nil {
		t.Fatal("old activation completed new takeover")
	}
}

func TestSessionUseLinesNeedExactYesAndDatabaseClock(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PRIVATE"})
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	activation := "2026-12-29T09:00:00Z"
	use := evidenceUse(10, "timed", "PRIVATE")
	use.FirstTokenAt = new(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use}, BrokerNewest: 10, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	if got := evidenceSQL(t, database, `select (session_use_times->'PRIVATE'='null'::jsonb)::text from agent_sessions where id='timed'`); got != "true" {
		t.Fatal(got)
	}
	yes := evidenceRow(20, oauthwire.IssuedWithYes, "timed")
	yes.UseNumber = new(int64(10))
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{yes}, BrokerNewest: 20, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	if got := evidenceSQL(t, database, `select ((session_use_times->>'PRIVATE')::timestamptz=(select ingested_at from session_use_broker_records where number=10))::text from agent_sessions where id='timed'`); got != "true" {
		t.Fatal(got)
	}
	recordEvidenceOwn(t, database, personalEvidence("timed", "PRIVATE"))
	if got := evidenceSQL(t, database, `select (session_use_times->'PRIVATE'='null'::jsonb)::text from agent_sessions where id='timed'`); got != "true" {
		t.Fatal(got)
	}
	fallback := use
	fallback.Number, fallback.Kind = 30, oauthwire.IssuedWithoutYes
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, Uses: []oauthwire.NumberedUse{fallback}, BrokerNewest: 30})
	if got := evidenceSQL(t, database, `select (session_person_times->'person@example.com'='null'::jsonb)::text from agent_sessions where id='timed'`); got != "true" {
		t.Fatal(got)
	}
}

func TestTokenOnlyConflictingProjectsHaveUnionWithoutGuessedPlacement(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"PA", "QA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	first, second := evidenceUse(10, "token-only", "PA"), evidenceUse(20, "token-only", "QA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{first, second}, BrokerNewest: 20})
	if got := evidenceSQL(t, database, `select (project_key is null)::text||':'||array_to_string(target_project_keys,',') from agent_sessions where id='token-only'`); got != "true:PA,QA" {
		t.Fatal(got)
	}
	personScoped := evidenceUse(30, "person-scoped", "PA")
	personScoped.ProjectScope = new("person")
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, Uses: []oauthwire.NumberedUse{personScoped}, BrokerNewest: 30})
	if got := evidenceSQL(t, database, `select (project_key is null)::text from agent_sessions where id='person-scoped'`); got != "true" {
		t.Fatal(got)
	}
}

func TestRestoreClosureKeepsCumulativeProtectionAndNoLine(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"PA", "QA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	recordEvidenceOwn(t, database, personalEvidence("known-before"))
	closeRestore := func(id string, projects []string, sessions ...string) {
		t.Helper()
		finishEvidenceCensus(t, database)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := BeginSessionUseRestore(t.Context(), tx, oauthwire.SessionUseRestore{Restore: id, ID: id, Sessions: sessions, Projects: projects, All: true}, false); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		closed := []string{}
		for {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			step, err := StepSessionUseRestore(t.Context(), tx, id)
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			closed = append(closed, step.Sessions...)
			if step.Done {
				break
			}
		}
		if !slices.Contains(closed, "known-before") || !slices.Contains(closed, "absent-backup") {
			t.Fatalf("closure omitted known names: %v", closed)
		}
	}
	closeRestore("restore-1", []string{"PA"}, "absent-backup")
	closeRestore("restore-2", []string{"QA"}, "absent-backup")
	if got := evidenceSQL(t, database, `select array_to_string(project_keys,',') from session_use_closures where session_id='absent-backup'`); got != "PA,QA" {
		t.Fatal(got)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceUse(10, "absent-backup", "PA"), evidenceRow(20, oauthwire.SealedRecord, "absent-backup")}, BrokerNewest: 20})
	if got := evidenceSQL(t, database, `select restore_closed::text||':'||seen_before::text||':'||(session_use_times->'PA'='null'::jsonb)::text from agent_sessions where id='absent-backup'`); got != "true:true:true" {
		t.Fatal(got)
	}
}

func TestOutstandingOwnRowsRequireExactAcknowledgment(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first := recordEvidenceOwn(t, database, personalEvidence("first-outstanding"))
	second := recordEvidenceOwn(t, database, personalEvidence("second-outstanding"))
	evidenceBatch(t, database, oauthwire.NumberedUses{OwnNewest: second})
	outstanding, err := ReadSessionUseOutstanding(t.Context(), database.Pool)
	if err != nil || len(outstanding) != 2 {
		t.Fatalf("prefix laundered outstanding rows: %v (%v)", outstanding, err)
	}
	answer := evidenceBatch(t, database, oauthwire.NumberedUses{OwnNewest: second, HeldOwn: []int64{second}})
	if !slices.Equal(answer.ConfirmedOwn, []int64{second}) {
		t.Fatalf("exact ack=%v", answer.ConfirmedOwn)
	}
	outstanding, err = ReadSessionUseOutstanding(t.Context(), database.Pool)
	if err != nil || len(outstanding) != 1 || outstanding[0].Number != first {
		t.Fatalf("exact ack removed wrong row: %v (%v)", outstanding, err)
	}
}

func TestOutstandingCapacityRefusesNewButNotIdenticalOwnUse(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	own := personalEvidence("existing-capacity")
	number := recordEvidenceOwn(t, database, own)
	changeRow(t, database, `insert into session_use_own_records(number,session_id,session_sha256,use,identity_sha256,broker_required)
		select $1::bigint+n,'capacity-'||n,$2,jsonb_build_object('number',$1::bigint+n),'capacity-'||n,true from generate_series(1,9999) n`, number, evidenceSessionSHA256("capacity"))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if repeated, _, err := RecordOwnSessionUse(t.Context(), tx, own, "", true); err != nil || repeated != number {
		t.Fatalf("identical full-list record=%d (%v)", repeated, err)
	}
	_, _, err = RecordOwnSessionUse(t.Context(), tx, personalEvidence("over-capacity"), "", true)
	if !errors.Is(err, ErrSessionUseOutstandingFull) {
		t.Fatalf("capacity allowed a new row: %v", err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_own_records`); got != "10000" {
		t.Fatal(got)
	}
}

func TestReplayedAlreadyIssuedUseNeverGainsDatabaseLine(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PA"})
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	activation := "2026-12-29T09:00:00Z"
	use := evidenceUse(10, "restored-use", "PA")
	yes := evidenceRow(20, oauthwire.IssuedWithYes, use.Session)
	yes.UseNumber = new(int64(10))
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use, yes}, BrokerNewest: 20, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	if got := evidenceSQL(t, database, `select (session_use_times->'PA'='null'::jsonb)::text from agent_sessions where id='restored-use'`); got != "true" {
		t.Fatal(got)
	}
}

func TestStaleOriginCannotReplaceNewUnknownRegistration(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	record := func(registration string, at int64, raw json.RawMessage) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := RecordSessionOrigin(t.Context(), tx, "origin-regression", registration, at, raw, true); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	record("new-unknown", 3000, nil)
	record("old-clean", 2000, json.RawMessage(`{"kind":"none"}`))
	if got := evidenceSQL(t, database, `select transcript_registration||':'||(transcript_sources is null)::text from session_use_sessions where session_id='origin-regression'`); got != "new-unknown:true" {
		t.Fatal(got)
	}
}

func TestOwnReplayRefusesDifferentSessionForMissingHash(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := ObserveSessionUseFloor(t.Context(), tx, 0, []SessionUseOutstanding{{Number: 10, SessionSHA256: evidenceSessionSHA256("expected")}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wrong := personalEvidence("different")
	wrong.Number = 10
	wrapper := evidenceRow(20, oauthwire.DispatchOwnRecord, "different")
	wrapper.Own = &wrong
	tx, err = database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 20}); !errors.Is(err, ErrBrokerUseConflict) {
		t.Fatalf("wrong hash replay accepted: %v", err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_own_records`); got != "0" {
		t.Fatal(got)
	}
}

func TestNarrowedCoverageKeepsPriorLineButCannotBroadenAuthority(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PA"})
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	activation := "2026-12-29T09:00:00Z"
	use := evidenceUse(10, "covered-use", "PA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use}, BrokerNewest: 10, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	yes := evidenceRow(20, oauthwire.IssuedWithYes, use.Session)
	yes.UseNumber = new(int64(10))
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{yes}, BrokerNewest: 20})
	narrow := use
	narrow.Number, narrow.Principal = 30, new("person:example")
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, Uses: []oauthwire.NumberedUse{narrow}, BrokerNewest: 30})
	if got := evidenceSQL(t, database, `select (session_use_times->'PA'='null'::jsonb)::text from agent_sessions where id='covered-use'`); got != "true" {
		t.Fatal(got)
	}
	coverage := evidenceRow(40, oauthwire.IssuedWithCoverage, use.Session)
	coverage.UseNumber, coverage.CoveredBy = new(int64(30)), []int64{10}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 30, Uses: []oauthwire.NumberedUse{coverage}, BrokerNewest: 40})
	if got := evidenceSQL(t, database, `select ((session_use_times->>'PA')::timestamptz=(select ingested_at from session_use_broker_records where number=10))::text from agent_sessions where id='covered-use'`); got != "true" {
		t.Fatal(got)
	}
	wider := evidenceUse(50, use.Session, "QA")
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 40, Uses: []oauthwire.NumberedUse{wider}, BrokerNewest: 50})
	coverage.Number, coverage.UseNumber = 60, new(int64(50))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{After: 50, Uses: []oauthwire.NumberedUse{coverage}, BrokerNewest: 60}); err == nil {
		t.Fatal("coverage broadened PA evidence to QA")
	}
	if got := evidenceSQL(t, database, `select (session_use_times->'QA'='null'::jsonb)::text from agent_sessions where id='covered-use'`); got != "true" {
		t.Fatal(got)
	}
}

func finishEvidenceCensus(t *testing.T, database *Store) {
	t.Helper()
	for range 1000 {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		step, err := StepSessionUseCensus(t.Context(), tx)
		if err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if step.Done {
			return
		}
	}
	t.Fatal("bounded source census did not finish")
}

func TestSealAndOriginDoNotConsumeTheFirstRealUse(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceRow(10, oauthwire.SealedRecord, "future-first")}, BrokerNewest: 10})
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := RecordSessionOrigin(t.Context(), tx, "future-first", "registration", 1000, json.RawMessage(`{"kind":"none"}`), true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from agent_sessions where id='future-first'`); got != "0" {
		t.Fatal(got)
	}
	recordEvidenceOwn(t, database, personalEvidence("future-first"))
	if got := evidenceSQL(t, database, `select person||':'||broker_sealed::text from agent_sessions where id='future-first'`); got != "person@example.com:true" {
		t.Fatal(got)
	}
}

func TestHashClosureMatchesLateRegistrationAndNotAnotherSession(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PA"})
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveSessionUseFloor(t.Context(), tx, 0, []SessionUseOutstanding{{Number: 100, SessionSHA256: evidenceSessionSHA256("lost-unknown")}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	request := evidenceBatch(t, database, oauthwire.NumberedUses{})
	if !slices.Equal(request.MissingOwn, []int64{100}) {
		t.Fatalf("missing request=%v", request.MissingOwn)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{NotHeldOwn: []int64{100}, OwnNewest: request.OwnNewest})
	tx, err = database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSessionOrigin(t.Context(), tx, "lost-unknown", "later", 2000, json.RawMessage(`{"kind":"none"}`), true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	lost, err := ReadSessionUseSession(t.Context(), database.Pool, "lost-unknown", true)
	if err != nil || !lost.Closed || !slices.Contains(lost.Projects, "PA") {
		t.Fatalf("matching late origin=%+v (%v)", lost, err)
	}
	other, err := ReadSessionUseSession(t.Context(), database.Pool, "new-unrelated", true)
	if err != nil || other.Closed {
		t.Fatalf("unrelated session closed=%+v (%v)", other, err)
	}
}

func TestReplicatedHashClosureSurvivesAnotherDispatchRestore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	projects := []string{"PA"}
	hash := evidenceSessionSHA256("twice-restored")
	own := oauthwire.OwnSessionUse{Number: 100, Kind: oauthwire.OwnRestoreClosed, SessionSHA256: &hash, Projects: &projects, TranscriptSources: json.RawMessage("null")}
	wrapper := evidenceRow(10, oauthwire.DispatchOwnRecord, "")
	wrapper.Own = &own
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 10})
	changeRow(t, database, `delete from session_use_closures; delete from session_use_own_records; delete from session_use_broker_records; update session_use_state set broker=0,own_any=0`)
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 10})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, "twice-restored", true)
	if err != nil || !got.Closed || !slices.Equal(got.Projects, []string{"PA"}) {
		t.Fatalf("second restore=%+v (%v)", got, err)
	}
}

func TestClosedSourceKeepsForkProtection(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	projects := []string{"PA"}
	own := oauthwire.OwnSessionUse{Number: 100, Kind: oauthwire.OwnRestoreClosed, Session: "closed-parent", Projects: &projects, TranscriptSources: json.RawMessage("null")}
	wrapper := evidenceRow(10, oauthwire.DispatchOwnRecord, own.Session)
	wrapper.Own = &own
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 10})
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSessionOrigin(t.Context(), tx, "child", "child-registration", 1000, json.RawMessage(`{"kind":"sessions","sessions":["closed-parent"]}`), true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSessionUseSession(t.Context(), database.Pool, "child", true)
	if err != nil || !got.Closed || !slices.Contains(got.Projects, "PA") || got.ProjectTimes["PA"] != nil {
		t.Fatalf("fork closure=%+v (%v)", got, err)
	}
}

func TestCensusResumesWithoutCompletingBeforeTheLastSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "messages", map[string]any{"id": "00000000-0000-4000-8000-000000000002", "author": json.RawMessage(`{"kind":"session","id":"ended-census"}`), "target": "session:census-recipient", "body": "ended"})
	first := evidenceBatch(t, database, oauthwire.NumberedUses{})
	if first.SealsComplete {
		t.Fatal("unwalked canonical sources counted as complete")
	}
	finishEvidenceCensus(t, database)
	page := evidenceBatch(t, database, oauthwire.NumberedUses{})
	if !slices.Contains(page.SessionsToSeal, "ended-census") || !slices.Contains(page.SessionsToSeal, "census-recipient") {
		t.Fatalf("canonical entries omitted: %v", page.SessionsToSeal)
	}
}

func TestStaleActivationLineIsUnknownWithoutAnotherSessionWrite(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	activation := "2026-12-29T09:00:00Z"
	use := evidenceUse(10, "activation-line", "PA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use}, BrokerNewest: 10, KnewRowRulesSince: &activation, KnewEffectiveOn: new(true)})
	yes := evidenceRow(20, oauthwire.IssuedWithYes, use.Session)
	yes.UseNumber = new(int64(10))
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{yes}, BrokerNewest: 20})
	first, err := ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || first.ProjectTimes["PA"] == nil {
		t.Fatalf("first line=%+v (%v)", first, err)
	}
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T10:00:00Z',seen_at=null`)
	next, err := ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || next.ProjectTimes["PA"] != nil {
		t.Fatalf("stale line survived activation=%+v (%v)", next, err)
	}
}

func TestNoBrokerRecordsMoreThanCapacityWithoutOutstandingEntries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for index := range 10001 {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		own := personalEvidence(fmt.Sprintf("no-broker-%d", index))
		own.Unresolved = true
		if _, _, err := RecordOwnSessionUse(t.Context(), tx, own, "", false); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	outstanding, err := ReadSessionUseOutstanding(t.Context(), database.Pool)
	if err != nil || len(outstanding) != 0 {
		t.Fatalf("no-broker outstanding=%v (%v)", outstanding, err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_own_records`); got != "10001" {
		t.Fatal(got)
	}
}

func beginEvidenceRestore(t *testing.T, database *Store, restore oauthwire.SessionUseRestore, configured bool) {
	t.Helper()
	finishEvidenceCensus(t, database)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := BeginSessionUseRestore(t.Context(), tx, restore, configured); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func stepEvidenceRestore(t *testing.T, database *Store, id string) SessionUseRestoreStep {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	step, err := StepSessionUseRestore(t.Context(), tx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return step
}

func TestOperatorRestoreCommitsBoundedStepsAndWaitsForExactRetention(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for index := range 251 {
		recordEvidenceOwn(t, database, personalEvidence(fmt.Sprintf("restore-page-%03d", index)))
	}
	restore := oauthwire.SessionUseRestore{Restore: "paged-restore", ID: "paged-restore", All: true, Projects: []string{"PA"}}
	beginEvidenceRestore(t, database, restore, true)
	first := stepEvidenceRestore(t, database, restore.ID)
	if len(first.Sessions) != 250 || first.Done {
		t.Fatalf("first restore step=%+v", first)
	}
	beginEvidenceRestore(t, database, restore, true)
	second := stepEvidenceRestore(t, database, restore.ID)
	if len(second.Sessions) != 1 || second.Done || !second.WaitingForBroker {
		t.Fatalf("last unretained restore step=%+v", second)
	}
	for {
		pending := []int64{}
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(number order by number),'{}') from (select number from session_use_own_records where not broker_retained order by number limit 500) p`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if len(pending) == 0 {
			break
		}
		evidenceBatch(t, database, oauthwire.NumberedUses{HeldOwn: pending, OwnNewest: evidenceState(t, database).OwnAny})
	}
	last := stepEvidenceRestore(t, database, restore.ID)
	if !last.Done || last.WaitingForBroker || len(last.Sessions) != 0 {
		t.Fatalf("retained completion=%+v", last)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "251" {
		t.Fatal(got)
	}
}

func TestOperatorRestoreStopsAtCapacityWithoutEvictingAnEntry(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	number := recordEvidenceOwn(t, database, personalEvidence("capacity-restore"))
	changeRow(t, database, `insert into session_use_own_records(number,session_id,session_sha256,use,identity_sha256,broker_required)
		select $1::bigint+n,'held-'||n,$2,jsonb_build_object('number',$1::bigint+n),'held-'||n,true from generate_series(1,9999) n`, number, evidenceSessionSHA256("held"))
	beginEvidenceRestore(t, database, oauthwire.SessionUseRestore{Restore: "full-restore", ID: "full-restore", All: true, Projects: []string{"PA"}}, true)
	step := stepEvidenceRestore(t, database, "full-restore")
	if !step.WaitingForBroker || step.Done || len(step.Sessions) != 0 {
		t.Fatalf("full step=%+v", step)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_own_records`); got != "10000" {
		t.Fatal(got)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "0" {
		t.Fatal(got)
	}
}

func TestNoBrokerOperatorRestoreClosesKnownNamesOnly(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	recordEvidenceOwn(t, database, personalEvidence("dispatch-known"))
	beginEvidenceRestore(t, database, oauthwire.SessionUseRestore{Restore: "no-broker-restore", ID: "no-broker-restore", Sessions: []string{"envoy-only"}, Projects: []string{"PA"}}, false)
	step := stepEvidenceRestore(t, database, "no-broker-restore")
	if !step.Done || step.WaitingForBroker || !slices.Contains(step.Sessions, "envoy-only") || !slices.Contains(step.Sessions, "dispatch-known") {
		t.Fatalf("no broker step=%+v", step)
	}
	unknown, err := ReadSessionUseSession(t.Context(), database.Pool, "never-known-script", false)
	if err != nil || unknown.Closed {
		t.Fatalf("unnamed script closed=%+v (%v)", unknown, err)
	}
}

func TestRestoreIdentityCannotBeReusedForOtherInput(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	restore := oauthwire.SessionUseRestore{Restore: "immutable-operator", ID: "immutable-operator", All: true, Projects: []string{"PA"}}
	beginEvidenceRestore(t, database, restore, false)
	restore.Projects = []string{"QA"}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := BeginSessionUseRestore(t.Context(), tx, restore, false); err == nil {
		t.Fatal("changed restore identity accepted")
	}
	if got := evidenceSQL(t, database, `select array_to_string(project_keys,',') from session_use_restore_jobs where restore_id='immutable-operator'`); got != "PA" {
		t.Fatal(got)
	}
}

func TestRestorePageIsRefused(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	finishEvidenceCensus(t, database)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for name, page := range map[string]oauthwire.SessionUseRestore{
		"no restore":       {ID: "page"},
		"no identity":      {Restore: "restore"},
		"a negative bound": {Restore: "restore", ID: "page", BrokerNewest: -1},
		"more names":       {Restore: "restore", ID: "page", Sessions: slices.Repeat([]string{"named"}, oauthwire.MaxNumberedUses+1)},
	} {
		if err := BeginSessionUseRestore(t.Context(), tx, page, true); err == nil {
			t.Errorf("a restore page with %s was accepted", name)
		}
	}
	if err := BeginSessionUseRestore(t.Context(), tx, oauthwire.SessionUseRestore{Restore: "restore", ID: "page", Sessions: slices.Repeat([]string{"named"}, oauthwire.MaxNumberedUses)}, true); err != nil {
		t.Fatal(err)
	}
}

func TestALaterRestorePageReadsWhatTheDatabaseSaidAtTheFirst(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PA"})
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceUse(10, "sealed-before", "PA"),
		evidenceRow(20, oauthwire.SealedRecord, "sealed-before"), evidenceUse(30, "sealed-between", "PA")}, BrokerNewest: 30})
	page := func(id string, sessions ...string) {
		t.Helper()
		beginEvidenceRestore(t, database, oauthwire.SessionUseRestore{Restore: "two-pages", ID: id, Sessions: sessions, RowRulesSince: workActivation, BrokerNewest: 30}, true)
	}
	page("first")
	plant(t, database, "projects", map[string]any{"key": "QA"})
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 30, Uses: []oauthwire.NumberedUse{evidenceRow(40, oauthwire.SealedRecord, "sealed-between")}, BrokerNewest: 40})
	page("second", "named-later")
	if step := stepEvidenceRestore(t, database, "second"); !slices.Equal(step.Sessions, []string{"named-later", "sealed-between"}) {
		t.Errorf("the second page closed %v, want the session that it names and the one that the first page found unsealed", step.Sessions)
	}
	if got := evidenceSQL(t, database, `select string_agg(distinct array_to_string(project_keys, ','), ' ') from session_use_closures`); got != "PA" {
		t.Errorf("the second page closed for the projects %q, want only the project of the first", got)
	}
}

func TestExactOwnProofRejectsUnrequestedNegativeAndOriginalConflict(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, batch := range []oauthwire.NumberedUses{{NotHeldOwn: []int64{100}}, {OwnUses: []oauthwire.OwnSessionUse{{Number: 100, Kind: oauthwire.OwnUseRecord, Session: "unrequested", TranscriptSources: json.RawMessage("null")}}}} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, ingestErr := IngestBrokerUses(t.Context(), tx, batch)
		_ = tx.Rollback(t.Context())
		if ingestErr == nil {
			t.Fatal("unrequested proof accepted")
		}
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "0" {
		t.Fatal(got)
	}
}

func TestProvenUseKeepsPlacementAndSkipsOnlyExactAlreadyToldIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"PA", "QA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	first := evidenceUse(10, "proven-placement", "PA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{first}, BrokerNewest: 10})
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	placed := SessionUse{Session: first.Session, Person: *first.Person, Project: "PA", Projects: *first.Projects, Broker: true}
	proven := oauthwire.SessionUse{Session: first.Session, Principal: first.Principal, Person: first.Person, Service: first.Service, ProjectScope: first.ProjectScope, Projects: first.Projects}
	if number, settled, err := RecordProvenSessionUse(t.Context(), tx, placed, proven, true); err != nil || number != 0 || !settled {
		t.Fatalf("exact already told=%d (%v)", number, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := evidenceUse(20, first.Session, "QA")
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{second}, BrokerNewest: 20})
	if got := evidenceSQL(t, database, `select project_key||':'||broker_use_placement::text from agent_sessions where id='proven-placement'`); got != "PA:false" {
		t.Fatal(got)
	}
	proven.Principal = new("different-account")
	tx, err = database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if number, settled, err := RecordProvenSessionUse(t.Context(), tx, placed, proven, true); err != nil || number == 0 || !settled {
		t.Fatalf("different original identity=%d (%v)", number, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAnEdgesReportIsNoUseFromBeforeTheRecords(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "PA"})
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "session", "id": "wrote-before"}})
	for session, want := range map[string]string{"first-seen": "person@example.com, known", "wrote-before": "nobody, unknown"} {
		use := evidenceUse(0, session, "PA")
		reported := SessionUse{Session: session, Person: *use.Person, Project: "PA", Projects: *use.Projects, Broker: true, AtEdge: true}
		if _, err := RecordSessionUse(t.Context(), database.Pool, reported); err != nil {
			t.Fatal(err)
		}
		proved := reported
		proved.AtEdge = false
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, _, err := RecordProvenSessionUse(t.Context(), tx, proved, oauthwire.SessionUse{Session: session, Principal: use.Principal, Person: use.Person, Service: use.Service, ProjectScope: use.ProjectScope, Projects: use.Projects}, true)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := evidenceSQL(t, database, `select coalesce(held.person, 'nobody') || case when facts.projects_unknown then ', unknown' else ', known' end
			from agent_sessions held cross join lateral public.session_use_facts(held.id) facts where held.id = $1`, session); got != want {
			t.Errorf("%s, which an edge reported first, has as its only person and its projects: %s, want %s", session, got, want)
		}
	}
}

func TestOriginOnlySourceNamesAreIncludedInSealing(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSessionOrigin(t.Context(), tx, "origin-child", "registration", 1000, json.RawMessage(`{"kind":"sessions","sessions":["origin-only-parent"]}`), true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	finishEvidenceCensus(t, database)
	names, _, _, err := SessionUseSessionsToSeal(t.Context(), database.Pool, "")
	if err != nil || !slices.Contains(names, "origin-child") || !slices.Contains(names, "origin-only-parent") {
		t.Fatalf("origin-only names=%v (%v)", names, err)
	}
}

func TestCoverageKeepsFallbackAndOwnNullEvidence(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	use := evidenceUse(10, "covered-fallback", "PA")
	fallback := use
	fallback.Number, fallback.Kind = 20, oauthwire.IssuedWithoutYes
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use, fallback}, BrokerNewest: 20})
	narrow := use
	narrow.Number = 30
	coverage := evidenceRow(40, oauthwire.IssuedWithCoverage, use.Session)
	coverage.UseNumber, coverage.CoveredBy = new(int64(30)), []int64{20}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, Uses: []oauthwire.NumberedUse{narrow, coverage}, BrokerNewest: 40})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || got.ProjectTimes["PA"] != nil {
		t.Fatalf("fallback coverage=%+v (%v)", got, err)
	}
	own := personalEvidence("covered-own", "PA")
	ownNumber := recordEvidenceOwn(t, database, own)
	own.Number = ownNumber
	wrapper := evidenceRow(50, oauthwire.DispatchOwnRecord, own.Session)
	wrapper.Own = &own
	narrow.Session, narrow.Number = own.Session, 60
	coverage.Session, coverage.Number = own.Session, 70
	coverage.UseNumber, coverage.CoveredBy = new(int64(60)), []int64{50}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 40, Uses: []oauthwire.NumberedUse{wrapper, narrow, coverage}, BrokerNewest: 70})
	got, err = ReadSessionUseSession(t.Context(), database.Pool, own.Session, true)
	if err != nil || got.ProjectTimes["PA"] != nil || got.PersonTimes["person@example.com"] != nil {
		t.Fatalf("own coverage=%+v (%v)", got, err)
	}
}

func TestCoverageChecksPersonlessServiceAndIndependentProjectUnion(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	use := evidenceUse(10, "coverage-service", "PA")
	use.Person, use.Service = new(""), new("")
	use.Kind = oauthwire.IssuedWithoutYes
	other := evidenceUse(20, use.Session, "QA")
	other.Kind = oauthwire.IssuedWithoutYes
	target := evidenceUse(30, use.Session, "PA")
	target.Person, target.Service = new(""), new("")
	projects := []string{"PA", "QA"}
	target.Projects = &projects
	coverage := evidenceRow(40, oauthwire.IssuedWithCoverage, use.Session)
	coverage.UseNumber, coverage.CoveredBy = new(int64(30)), []int64{10, 20}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use, other, target, coverage}, BrokerNewest: 40})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || !slices.Equal(got.Projects, projects) || got.ProjectTimes["QA"] != nil {
		t.Fatalf("project union=%+v (%v)", got, err)
	}
	target.Number, target.Service = 50, new("different-service")
	coverage.Number, coverage.UseNumber = 60, new(int64(50))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, ingestErr := IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{After: 40, Uses: []oauthwire.NumberedUse{target, coverage}, BrokerNewest: 60})
	_ = tx.Rollback(t.Context())
	if ingestErr == nil {
		t.Fatal("coverage accepted another personless service")
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_broker_records where number>=50`); got != "0" {
		t.Fatal(got)
	}
}

func TestKnownPersonalTokenDoesNotStandForAPersonlessService(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	own := personalEvidence("coverage-own-service", "PA")
	own.Person = new("")
	own.Number = recordEvidenceOwn(t, database, own)
	wrapper := evidenceRow(10, oauthwire.DispatchOwnRecord, own.Session)
	wrapper.Own = &own
	target := evidenceUse(20, own.Session, "PA")
	target.Person, target.Service = new(""), new("")
	coverage := evidenceRow(30, oauthwire.IssuedWithCoverage, own.Session)
	coverage.UseNumber, coverage.CoveredBy = new(int64(20)), []int64{10}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, ingestErr := IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper, target, coverage}, BrokerNewest: 30})
	_ = tx.Rollback(t.Context())
	if ingestErr == nil {
		t.Fatal("own row fabricated a service identity")
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_broker_records`); got != "0" {
		t.Fatal(got)
	}
}

func TestOriginEvidenceConflictNeverBecomesComplete(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	record := func(registration string, at int64, raw json.RawMessage) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := RecordSessionOrigin(t.Context(), tx, "conflicting-origin", registration, at, raw, true); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	record("registration", 1000, nil)
	record("registration", 1000, json.RawMessage(`{"kind":"none"}`))
	got, err := ReadSessionUseSession(t.Context(), database.Pool, "conflicting-origin", true)
	if err != nil || !got.SourcesComplete {
		t.Fatalf("matching later evidence=%+v (%v)", got, err)
	}
	record("other-registration", 1000, json.RawMessage(`{"kind":"none"}`))
	got, err = ReadSessionUseSession(t.Context(), database.Pool, "conflicting-origin", true)
	if err != nil || got.SourcesComplete || !got.Registered {
		t.Fatalf("conflicting registration=%+v (%v)", got, err)
	}
}

func TestPartialNegativeProofWaitsWithoutRollingBackReplay(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ObserveSessionUseFloor(t.Context(), tx, 0, []SessionUseOutstanding{{Number: 100, SessionSHA256: evidenceSessionSHA256("lost-proof")}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{})
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceRow(10, oauthwire.SealedRecord, "retained-page")}, BrokerNewest: 20, NotHeldOwn: []int64{100}})
	if got := evidenceSQL(t, database, `select broker::text||':'||(select count(*) from session_use_closures)::text from session_use_state`); got != "10:0" {
		t.Fatal(got)
	}
	newest := recordEvidenceOwn(t, database, personalEvidence("newer-than-peer"))
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{evidenceRow(20, oauthwire.SealedRecord, "last-page")}, BrokerNewest: 20, NotHeldOwn: []int64{100}})
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "0" {
		t.Fatal(got)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, BrokerNewest: 20, OwnNewest: newest, NotHeldOwn: []int64{100}})
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_floor_losses where resolution='closed'`); got != "1" {
		t.Fatal(got)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, BrokerNewest: 20, OwnNewest: newest, NotHeldOwn: []int64{100}})
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_closures`); got != "1" {
		t.Fatal(got)
	}
}

func TestClosureAcknowledgmentCoversEveryAccumulatedProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	beginEvidenceRestore(t, database, oauthwire.SessionUseRestore{Restore: "local-closure", ID: "local-closure", Sessions: []string{"closure-union"}, Projects: []string{"PA"}, All: true}, true)
	stepEvidenceRestore(t, database, "local-closure")
	projects := []string{"QA"}
	remote := oauthwire.OwnSessionUse{Number: evidenceState(t, database).OwnAny + 1, Kind: oauthwire.OwnRestoreClosed, Session: "closure-union", Projects: &projects, TranscriptSources: json.RawMessage("null")}
	wrapper := evidenceRow(10, oauthwire.DispatchOwnRecord, remote.Session)
	wrapper.Own = &remote
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{wrapper}, BrokerNewest: 10})
	if got := evidenceSQL(t, database, `select broker_retained::text from session_use_closures where session_id='closure-union'`); got != "false" {
		t.Fatal(got)
	}
	unrelated := recordEvidenceOwn(t, database, personalEvidence("unrelated-ack"))
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, BrokerNewest: 10, HeldOwn: []int64{unrelated}})
	if got := evidenceSQL(t, database, `select broker_retained::text from session_use_closures where session_id='closure-union'`); got != "false" {
		t.Fatal(got)
	}
	var local int64
	if err := database.Pool.QueryRow(t.Context(), `select number from session_use_own_records where session_id='closure-union' and not broker_retained`).Scan(&local); err != nil {
		t.Fatal(err)
	}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, BrokerNewest: 10, HeldOwn: []int64{local}})
	if got := evidenceSQL(t, database, `select broker_retained::text from session_use_closures where session_id='closure-union'`); got != "true" {
		t.Fatal(got)
	}
}

func TestSealCursorRequiresEveryPageAndCurrentActivation(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	changeRow(t, database, `insert into session_use_sessions(session_id,session_sha256)
		select 'seal-'||lpad(n::text,4,'0'),repeat('0',64) from generate_series(1,501) n`)
	finishEvidenceCensus(t, database)
	first, cursor, complete, err := SessionUseSessionsToSeal(t.Context(), database.Pool, "")
	if err != nil || len(first) != 500 || cursor == "" || complete {
		t.Fatalf("first cursor page=%d,%q,%v (%v)", len(first), cursor, complete, err)
	}
	second, _, complete, err := SessionUseSessionsToSeal(t.Context(), database.Pool, cursor)
	if err != nil || len(second) != 1 || complete || second[0] != "seal-0501" {
		t.Fatalf("final unsealed page=%v,%v (%v)", second, complete, err)
	}
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T10:00:00Z',seen_at=null`)
	reset, _, complete, err := SessionUseSessionsToSeal(t.Context(), database.Pool, cursor)
	if err != nil || len(reset) != 500 || reset[0] != "seal-0001" || complete {
		t.Fatalf("stale cursor=%v,%v (%v)", reset, complete, err)
	}
	if _, _, _, err := SessionUseSessionsToSeal(t.Context(), database.Pool, "not base64"); err == nil {
		t.Fatal("invalid cursor accepted")
	}
}

func TestCensusUsesStablePrimaryKeyAndFindsEndedEntryOnNextPage(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for index := range 501 {
		plant(t, database, "messages", map[string]any{"id": fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1),
			"author": json.RawMessage(fmt.Sprintf(`{"kind":"session","id":"entry-owner-%03d"}`, index)), "target": "person:reader", "body": "old"})
	}
	messageSource := -1
	for index, source := range evidenceCensusSources() {
		if source.table == "messages" {
			messageSource = index
		}
	}
	if messageSource < 0 {
		t.Fatal("canonical message source absent")
	}
	changeRow(t, database, `update session_use_census set source_index=$1,activation='',after_key=null`, messageSource)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if step, err := StepSessionUseCensus(t.Context(), tx); err != nil || !step.Progressed || step.Done {
		t.Fatalf("first message page=%+v (%v)", step, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_sessions where session_id like 'entry-owner-%'`); got != "500" {
		t.Fatal(got)
	}
	tx, err = database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StepSessionUseCensus(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_sessions where session_id like 'entry-owner-%'`); got != "501" {
		t.Fatal(got)
	}
}

func TestCensusDoesNotCompleteAcrossSwitchChange(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	finishEvidenceCensus(t, database)
	changeRow(t, database, `update row_security_switch set turned_on_at='2026-12-29T09:00:00Z',seen_at=null`)
	if evidenceState(t, database).CensusComplete {
		t.Fatal("old census completed a new activation")
	}
	finishEvidenceCensus(t, database)
	if !evidenceState(t, database).CensusComplete {
		t.Fatal("current census never completed")
	}
}

func TestNewUseCannotEraseHistoricalProjectUncertainty(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "agent_sessions", map[string]any{"id": "historical-uncertainty", "person": "first@example.com"})
	use := evidenceUse(10, "historical-uncertainty", "PA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use, evidenceRow(20, oauthwire.SealedRecord, use.Session)}, BrokerNewest: 20})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || !got.ProjectsUnknown {
		t.Fatalf("historical uncertainty=%+v (%v)", got, err)
	}
	recordEvidenceOwn(t, database, personalEvidence(use.Session, "QA"))
	got, err = ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || !got.ProjectsUnknown || got.Closed {
		t.Fatalf("new own use erased history=%+v (%v)", got, err)
	}
}

func recordHistoricalOperatorFact(t *testing.T, database *Store, enabled bool) {
	t.Helper()
	changeRow(t, database, `insert into session_history_complete(complete_from,old_projects_account_only) values(now(),$1)
		on conflict(singleton) do update set old_projects_account_only=excluded.old_projects_account_only`, enabled)
}

func TestHistoricalMappingsUnionAcrossChangesAndAbsentEntries(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, project := range []string{"PA", "QA", "RA", "SA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "agent_sessions", map[string]any{"id": "mapped-old", "target_project_keys": []string{"SA"}})
	old := evidenceRow(10, oauthwire.BeforeRecords, "mapped-old")
	old.Principals = []string{"account:old"}
	q, r := []string{"QA"}, []string{"RA"}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{old}, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:old", Projects: &q}}})
	recordHistoricalOperatorFact(t, database, true)
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:old", Projects: &r}}})
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:old", Projects: nil}}})
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{evidenceUse(20, old.Session, "PA")}, BrokerNewest: 20})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA", "QA", "RA", "SA"}) {
		t.Fatalf("historical project union=%+v (%v)", got, err)
	}
	if _, unknown := got.PersonTimes["*"]; !unknown {
		t.Fatal("operator fact restored only-person rights")
	}
	recordHistoricalOperatorFact(t, database, false)
	got, err = ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || !got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA", "QA", "RA", "SA"}) {
		t.Fatalf("lost operator fact=%+v (%v)", got, err)
	}
}

func TestHistoricalAbsentMappingDiffersFromKnownNoProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	old := evidenceRow(10, oauthwire.BeforeRecords, "old-none")
	old.Principals = []string{"account:none"}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{old}, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:none"}}})
	recordHistoricalOperatorFact(t, database, true)
	got, err := ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || !got.ProjectsUnknown {
		t.Fatalf("absent mapping authorized history=%+v (%v)", got, err)
	}
	recordHistoricalOperatorFact(t, database, false)
	none := []string{}
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:none", Projects: &none}}})
	got, err = ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || !got.ProjectsUnknown {
		t.Fatalf("known none without operator fact=%+v (%v)", got, err)
	}
	recordHistoricalOperatorFact(t, database, true)
	got, err = ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || got.ProjectsUnknown || len(got.Projects) != 0 {
		t.Fatalf("explicit no-project proof=%+v (%v)", got, err)
	}
}

func TestHistoricalProofNeedsEveryHistoricalPrincipalAndKeepsRawUnknowns(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	old := evidenceRow(10, oauthwire.BeforeRecords, "old-partial")
	old.Principals = []string{"account:a", "account:b"}
	none := []string{}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{old}, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:a", Projects: &none}}})
	recordHistoricalOperatorFact(t, database, true)
	got, err := ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || !got.ProjectsUnknown {
		t.Fatalf("partial account proof=%+v (%v)", got, err)
	}
	raw := evidenceUse(20, old.Session, "")
	raw.Projects = nil
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{raw}, BrokerNewest: 20, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:b", Projects: &none}}})
	got, err = ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || !got.ProjectsUnknown {
		t.Fatalf("operator fact erased raw unknown=%+v (%v)", got, err)
	}
	empty := evidenceRow(30, oauthwire.BeforeRecords, "old-unidentified")
	evidenceBatch(t, database, oauthwire.NumberedUses{After: 20, Uses: []oauthwire.NumberedUse{empty}, BrokerNewest: 30})
	got, err = ReadSessionUseSession(t.Context(), database.Pool, empty.Session, true)
	if err != nil || !got.ProjectsUnknown {
		t.Fatalf("missing historical principal authorized=%+v (%v)", got, err)
	}
}

func TestFreshKnownUseIsNotHistoricalUncertainty(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	use := evidenceUse(10, "fresh-use", "PA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{use}, BrokerNewest: 10})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, use.Session, true)
	if err != nil || got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA"}) {
		t.Fatalf("fresh known use=%+v (%v)", got, err)
	}
}

func TestHistoricalAccountPrincipalUsesExactUnboundedIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	principal := "account:" + strings.Repeat("long-principal", 1000)
	old := evidenceRow(10, oauthwire.BeforeRecords, "long-account-session")
	old.Principals = []string{principal}
	none := []string{}
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{old}, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: principal, Projects: &none}}})
	recordHistoricalOperatorFact(t, database, true)
	got, err := ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
	if err != nil || got.ProjectsUnknown {
		t.Fatalf("long exact principal=%+v (%v)", got, err)
	}
	if held := evidenceSQL(t, database, `select principal from session_use_historical_accounts where principal_sha256=$1`, evidenceSessionSHA256(principal)); held != principal {
		t.Fatal("stored principal changed")
	}
}

func TestHistoricalAccountHashMismatchRefusesAtomicBatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	principal := "account:incoming"
	changeRow(t, database, `insert into session_use_historical_accounts(principal_sha256,principal,known,project_keys) values($1,'different-original',false,'{}')`, evidenceSessionSHA256(principal))
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, ingestErr := IngestBrokerUses(t.Context(), tx, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceUse(10, "atomic-account", "PA")}, BrokerNewest: 10, HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: principal}}})
	_ = tx.Rollback(t.Context())
	if ingestErr == nil {
		t.Fatal("hash identity mismatch accepted")
	}
	if got := evidenceSQL(t, database, `select count(*)::text from session_use_broker_records`); got != "0" {
		t.Fatal(got)
	}
	if held := evidenceSQL(t, database, `select principal from session_use_historical_accounts`); held != "different-original" {
		t.Fatal(held)
	}
}

func TestHistoricalAccountReplayWritesNoRowAndTakesNoRowLock(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	none, projects := []string{}, []string{"PA", "QA"}
	page := oauthwire.NumberedUses{HistoricalAccounts: []oauthwire.HistoricalAccount{
		{Principal: "account:absent"},
		{Principal: "account:none", Projects: &none},
		{Principal: "account:projects", Projects: &projects},
	}}
	evidenceBatch(t, database, page)
	before := evidenceSQL(t, database, `select jsonb_object_agg(principal,xmin::text)::text from session_use_historical_accounts`)
	listener := connectForTest(t, t.Context(), database)
	if _, err := listener.Exec(t.Context(), `listen dispatch_session_access_changed`); err != nil {
		t.Fatal(err)
	}
	blocker, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(t.Context())
	if _, err := blocker.Exec(t.Context(), `select from session_use_historical_accounts for update`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local lock_timeout='1ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := IngestBrokerUses(t.Context(), tx, page); err != nil {
		t.Fatalf("unchanged mapping waited for a row lock: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := evidenceSQL(t, database, `select jsonb_object_agg(principal,xmin::text)::text from session_use_historical_accounts`); after != before {
		t.Fatalf("unchanged mapping wrote a row: before=%s after=%s", before, after)
	}
	if _, err := listener.Exec(t.Context(), `select pg_notify('dispatch_session_access_changed','mapping-replay-marker')`); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	note, err := listener.WaitForNotification(bounded)
	if err != nil {
		t.Fatal(err)
	}
	if note.Payload != "mapping-replay-marker" {
		t.Fatalf("unchanged mapping announced a change: %+v", note)
	}
}

func TestUnnumberedUseAfterSealStaysHistoricallyUncertain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const session = "sealed-before-unnumbered-use"
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{evidenceRow(10, oauthwire.SealedRecord, session)}, BrokerNewest: 10})
	originTx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSessionOrigin(t.Context(), originTx, session, "before-old-writer", 1000, json.RawMessage(`{"kind":"none"}`), true); err != nil {
		t.Fatal(err)
	}
	if err := originTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: session, Person: "person@example.com", Projects: []string{"PA"}}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSessionUseSession(t.Context(), database.Pool, session, true)
	if err != nil || !got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA"}) {
		t.Fatalf("unnumbered use=%+v (%v)", got, err)
	}
	recordEvidenceOwn(t, database, personalEvidence(session, "QA"))
	got, err = ReadSessionUseSession(t.Context(), database.Pool, session, true)
	if err != nil || !got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA", "QA"}) {
		t.Fatalf("numbered use erased the unnumbered one=%+v (%v)", got, err)
	}
	if _, unknown := got.PersonTimes["*"]; !unknown {
		t.Fatal("numbered use restored only-person rights")
	}
}

func TestSeveralFirstUsesInOneBatchAreNotHistorical(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	first, second := evidenceUse(10, "fresh-batch", "PA"), evidenceUse(20, "fresh-batch", "QA")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{first, second}, BrokerNewest: 20})
	got, err := ReadSessionUseSession(t.Context(), database.Pool, "fresh-batch", true)
	if err != nil || got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA", "QA"}) {
		t.Fatalf("fresh batch=%+v (%v)", got, err)
	}
	if _, unknown := got.PersonTimes["*"]; unknown {
		t.Fatal("fresh batch lost its known person")
	}
}

func TestHistoricalSessionsKeepRevokedAndExpiredPersonalTokenProjects(t *testing.T) {
	for _, ended := range []string{"revoked", "expired"} {
		t.Run(ended, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			for _, project := range []string{"PA", "RA"} {
				plant(t, database, "projects", map[string]any{"key": project, "visibility": "private"})
			}
			values := map[string]any{"owner": "unrelated@example.com", "name": "old-" + ended, "token_hash": []byte("old-" + ended), "prefix": "old",
				"projects": []string{"PA"}, "created_at": "2025-01-01T00:00:00Z", "expires_at": "2099-01-01T00:00:00Z"}
			if ended == "revoked" {
				values["revoked_at"] = "2025-01-02T00:00:00Z"
			} else {
				values["expires_at"] = "2025-01-02T00:00:00Z"
			}
			plant(t, database, "agent_tokens", values)
			plant(t, database, "agent_tokens", map[string]any{"owner": "later@example.com", "name": "later", "token_hash": []byte("later"), "prefix": "later",
				"projects": []string{"RA"}, "created_at": "2025-03-01T00:00:00Z"})
			changeRow(t, database, `insert into session_history_complete(complete_from,old_projects_account_only) values('2025-02-01T00:00:00Z',true)
				on conflict(singleton) do update set complete_from=excluded.complete_from,old_projects_account_only=true`)
			old := evidenceRow(10, oauthwire.BeforeRecords, "old-personal-"+ended)
			old.Principals = []string{"account:none"}
			none := []string{}
			evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{old}, BrokerNewest: 10,
				HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:none", Projects: &none}}})
			got, err := ReadSessionUseSession(t.Context(), database.Pool, old.Session, true)
			if err != nil || got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA"}) {
				t.Fatalf("historical personal projects=%+v (%v)", got, err)
			}
			if line, held := got.ProjectTimes["PA"]; !held || line != nil {
				t.Fatal("historical personal project did not protect the entire session")
			}
			if _, unknown := got.PersonTimes["*"]; !unknown {
				t.Fatal("historical personal evidence restored only-person rights")
			}
			fresh := evidenceUse(20, "fresh-personal-"+ended, "")
			evidenceBatch(t, database, oauthwire.NumberedUses{After: 10, Uses: []oauthwire.NumberedUse{fresh}, BrokerNewest: 20})
			got, err = ReadSessionUseSession(t.Context(), database.Pool, fresh.Session, true)
			if err != nil || got.ProjectsUnknown || len(got.Projects) != 0 {
				t.Fatalf("old personal token applied to a fresh session=%+v (%v)", got, err)
			}
		})
	}
}

func TestHistoricalPersonalTokenProjectsDoNotResolveUnknownAccounts(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "agent_tokens", map[string]any{"owner": "unrelated@example.com", "name": "historical", "token_hash": []byte("historical"), "prefix": "old",
		"projects": []string{"PA"}, "created_at": "2025-01-01T00:00:00Z"})
	changeRow(t, database, `insert into session_history_complete(complete_from,old_projects_account_only) values('2025-02-01T00:00:00Z',true)
		on conflict(singleton) do update set complete_from=excluded.complete_from,old_projects_account_only=true`)
	absent := evidenceRow(10, oauthwire.BeforeRecords, "old-absent-account")
	absent.Principals = []string{"account:absent"}
	unidentified := evidenceRow(20, oauthwire.BeforeRecords, "old-without-account")
	evidenceBatch(t, database, oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{absent, unidentified}, BrokerNewest: 20,
		HistoricalAccounts: []oauthwire.HistoricalAccount{{Principal: "account:absent"}}})
	for _, session := range []string{absent.Session, unidentified.Session} {
		got, err := ReadSessionUseSession(t.Context(), database.Pool, session, true)
		if err != nil || !got.ProjectsUnknown || !slices.Equal(got.Projects, []string{"PA"}) {
			t.Fatalf("personal union erased account uncertainty=%+v (%v)", got, err)
		}
		if _, unknown := got.PersonTimes["*"]; !unknown {
			t.Fatal("unknown historical person was cleared")
		}
	}
}
