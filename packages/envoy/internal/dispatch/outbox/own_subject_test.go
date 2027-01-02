package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ownSubjectReader struct {
	mu       sync.Mutex
	asked    [][]int64
	takes    map[string]time.Duration
	withheld []int64
	fails    map[string]error
}

func (r *ownSubjectReader) read(ctx context.Context, events []model.Event) (map[int64]model.Event, error) {
	ids, takes := make([]int64, len(events)), time.Duration(0)
	var failure error
	for index, event := range events {
		ids[index], takes = event.ID, max(takes, r.takes[*event.IssueKey])
		failure = cmp.Or(failure, r.fails[*event.IssueKey])
	}
	r.mu.Lock()
	r.asked = append(r.asked, ids)
	r.mu.Unlock()
	if failure != nil {
		return nil, failure
	}
	select {
	case <-ctx.Done():
	case <-time.After(takes):
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	told, err := wholeOwnSubjects(ctx, events)
	maps.DeleteFunc(told, func(id int64, _ model.Event) bool { return slices.Contains(r.withheld, id) })
	return told, err
}

func (r *ownSubjectReader) takeAsked() [][]int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	asked := r.asked
	r.asked = nil
	return asked
}

type ownSubjectRig struct {
	database  *store.Store
	broker    *events.Broker
	reader    *ownSubjectReader
	publisher *recordingPublisher
	outbox    *Outbox
}

const ownSubjectClaimant = "session-claimant"

func newOwnSubjectRig(t *testing.T, issues ...string) *ownSubjectRig {
	t.Helper()
	database := storetest.Open(t)
	seedIssue(t, database, issues[0], nil)
	for number, issue := range issues[1:] {
		if _, err := database.Pool.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'TT', $2, 'Another issue', '{"kind":"user","id":"alice"}', $3)`, issue, number+2, "V"+strconv.Itoa(number)); err != nil {
			t.Fatalf("create issue %s: %v", issue, err)
		}
	}
	seedOtherProject(t, database, "private", `insert into session_projects (session_id, project_key) values ('`+ownSubjectClaimant+`', 'TT')`)
	claimIssue(t, database, issues[0], model.Actor{Kind: "session", ID: ownSubjectClaimant})
	rig := &ownSubjectRig{database: database, broker: events.NewBroker(), reader: &ownSubjectReader{}, publisher: &recordingPublisher{}}
	rig.outbox = holding(t, Deps{Store: database, Publisher: rig.publisher, OwnSubjectEvents: rig.reader.read})
	return rig
}

func (r *ownSubjectRig) says(t *testing.T, issue string) int64 {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	return appendEvent(t, r.database, r.broker, model.Event{IssueKey: &issue, Type: "message.created", Actor: alice, Payload: model.MessageEventPayload{
		Message: model.Message{ID: uuid.NewString(), IssueKey: &issue, Author: alice, Body: "A message"},
	}}).ID
}

func (r *ownSubjectRig) scan(t *testing.T) {
	t.Helper()
	result, err := scanBatch(t.Context(), r.outbox.deps, unfenced{}, r.outbox.instance)
	if err != nil {
		t.Fatalf("scan the batch: %v", err)
	}
	if result.blocked {
		t.Error("the batch is blocked, so the scan reads no other batch behind it")
	}
}

func (r *ownSubjectRig) told(issue string) []int64 {
	told := []int64{}
	for _, item := range r.publisher.all() {
		if id, err := strconv.ParseInt(item.SourceEventID, 10, 64); err == nil && item.Topic == contracts.DispatchIssueSubject("TT", issue, "message.created") {
			told = append(told, id)
		}
	}
	return told
}

func (r *ownSubjectRig) triesAt(t *testing.T, at string, ids ...int64) {
	t.Helper()
	if _, err := r.database.Pool.Exec(t.Context(), `update event_delivery_state set next_attempt_at = `+at+` where id = any($1)`, ids); err != nil {
		t.Fatalf("set when the events are tried again: %v", err)
	}
}

func requireIDs(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func TestAnEventWithNoMessageOnItsOwnSubjectHoldsNothingBackWhileAnotherCopyWaits(t *testing.T) {
	t.Parallel()
	rig := newOwnSubjectRig(t, "TT-1")
	rig.publisher.failTopic = contracts.LegacyAgentSubject(ownSubjectClaimant)
	withheld := rig.says(t, "TT-1")
	rig.reader.withheld = []int64{withheld}
	rig.scan(t)
	requireIDs(t, "asked while the event was due", rig.reader.takeAsked(), [][]int64{{withheld}})
	if attempts, due := nextAttempt(t, rig.database, withheld); attempts != 1 || due == nil {
		t.Fatalf("the event whose session copy failed has %d attempts and is due at %v, want one attempt and a later time", attempts, due)
	}

	rig.triesAt(t, "now() + interval '1 hour'", withheld)
	later := rig.says(t, "TT-1")
	rig.scan(t)
	requireIDs(t, "asked while the first event waits", rig.reader.takeAsked(), [][]int64{{later}})
	requireIDs(t, "on the issue's subject while the first event waits", rig.told("TT-1"), []int64{later})

	rig.publisher.failTopic = ""
	rig.triesAt(t, "null", withheld, later)
	rig.scan(t)
	requireIDs(t, "on the issue's subject at the end", rig.told("TT-1"), []int64{later})
	if publishedAt(t, rig.database, withheld) == nil {
		t.Error("the event with no message on its own subject is still not through")
	}
}

func TestASessionThatEnvoyRefusesAndTheIssuesOwnSubjectAreDecidedApart(t *testing.T) {
	t.Parallel()
	const refused = "session-refused"
	claimants, refuseds := contracts.LegacyAgentSubject(ownSubjectClaimant), contracts.LegacyAgentSubject(refused)
	own := contracts.DispatchIssueSubject("TT", "TT-1", "message.created")
	for _, row := range []struct {
		name            string
		keep            func(reader *ownSubjectReader, event int64)
		throughAtOnce   bool
		first, readable map[string]int
	}{
		{
			name:          "the issue's own message is left out",
			keep:          func(reader *ownSubjectReader, event int64) { reader.withheld = []int64{event} },
			throughAtOnce: true,
			first:         map[string]int{claimants: 1},
			readable:      map[string]int{claimants: 1},
		},
		{
			name: "the issue's own message cannot be read",
			keep: func(reader *ownSubjectReader, _ int64) {
				reader.fails = map[string]error{"TT-1": context.DeadlineExceeded}
			},
			first:    map[string]int{claimants: 1},
			readable: map[string]int{claimants: 1, own: 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOwnSubjectRig(t, "TT-1")
			placeSessions(t, rig.database, map[string][]string{refused: {tieToMember}})
			execAll(t, rig.database, projectClosed, `update issues set route = 'session:`+refused+`' where key = 'TT-1'`)
			envoy := &standInEnvoy{refusals: map[string]string{refused: "outside_projects"}}
			rig.outbox.deps.PrivateCopyRefusal = envoy.refusal
			event := rig.says(t, "TT-1")
			row.keep(rig.reader, event)
			pass := func(when string, want map[string]int, through bool) {
				t.Helper()
				rig.scan(t)
				sent := map[string]int{}
				for _, item := range rig.publisher.all() {
					sent[item.Topic]++
				}
				requireIDs(t, "sent "+when, sent, want)
				requireIDs(t, "ended without a copy "+when, refusedDestinationsOf(t, rig.database, event), map[string]string{refuseds: "outside_projects"})
				requireIDs(t, "through "+when, publishedAt(t, rig.database, event) != nil, through)
				asked := map[askedCopy]int{}
				for _, one := range envoy.asked {
					asked[one]++
				}
				requireIDs(t, "Envoy asked "+when, asked, map[askedCopy]int{{ownSubjectClaimant, "TT"}: 1, {refused, "TT"}: 1})
			}
			pass("at first", row.first, row.throughAtOnce)
			rig.reader.withheld, rig.reader.fails = nil, nil
			rig.triesAt(t, "null", event)
			pass("once every message can be read", row.readable, true)
		})
	}
}

func TestAnEventThatWaitsForItsNextTryKeepsItsPlaceAndIsNotRead(t *testing.T) {
	t.Parallel()
	rig := newOwnSubjectRig(t, "TT-1")
	rig.publisher.failTopic = contracts.DispatchIssueSubject("TT", "TT-1", "message.created")
	first := rig.says(t, "TT-1")
	rig.scan(t)
	requireIDs(t, "asked while the event was due", rig.reader.takeAsked(), [][]int64{{first}})

	rig.publisher.failTopic = ""
	rig.triesAt(t, "now() + interval '1 hour'", first)
	second := rig.says(t, "TT-1")
	rig.scan(t)
	for _, asked := range rig.reader.takeAsked() {
		if slices.Contains(asked, first) {
			t.Errorf("the events %v were read together, and %d waits for its next try", asked, first)
		}
	}
	requireIDs(t, "on the issue's subject while the first event waits", rig.told("TT-1"), []int64{})

	rig.triesAt(t, "null", first, second)
	rig.scan(t)
	requireIDs(t, "on the issue's subject at the end", rig.told("TT-1"), []int64{first, second})
}

func TestAnIssueWhoseMessagesCannotBeReadHoldsUpNoOtherAndIsReadLast(t *testing.T) {
	t.Parallel()
	rig := newOwnSubjectRig(t, "TT-1", "TT-2")
	rig.reader.fails = map[string]error{"TT-1": context.DeadlineExceeded}
	first, other, second := rig.says(t, "TT-1"), rig.says(t, "TT-2"), rig.says(t, "TT-1")
	rig.scan(t)
	requireIDs(t, "asked", rig.reader.takeAsked(), [][]int64{{first, second, other}, {first}, {other}})
	requireIDs(t, "on the other issue's subject", rig.told("TT-2"), []int64{other})
	for id, want := range map[int64]int{first: 1, second: 0} {
		if attempts, _ := nextAttempt(t, rig.database, id); attempts != want {
			t.Errorf("event %d has %d attempts, want %d", id, attempts, want)
		}
	}

	later := rig.says(t, "TT-2")
	rig.triesAt(t, "null", first, second)
	rig.scan(t)
	requireIDs(t, "asked by the next pass", rig.reader.takeAsked(), [][]int64{{first, second, later}, {later}, {first}})
	requireIDs(t, "on the other issue's subject after the next pass", rig.told("TT-2"), []int64{other, later})
	requireIDs(t, "on the unread issue's subject", rig.told("TT-1"), []int64{})

	rig.reader.fails = nil
	rig.triesAt(t, "null", first, second)
	rig.scan(t)
	requireIDs(t, "on the unread issue's subject once it is read", rig.told("TT-1"), []int64{first, second})
}

func TestAnEventThatItsPassHadNoTimeToReadWaitsAndCountsNoAttempt(t *testing.T) {
	t.Parallel()
	rig := newOwnSubjectRig(t, "TT-1")
	rig.reader.fails = map[string]error{"TT-1": errOwnSubjectLater}
	event, later := rig.says(t, "TT-1"), rig.says(t, "TT-1")
	before := databaseNow(t, rig.database)
	rig.scan(t)
	after := databaseNow(t, rig.database)
	for _, id := range []int64{event, later} {
		if attempts, due := nextAttempt(t, rig.database, id); attempts != 0 || !waitsFromScan(due, before, after) {
			t.Errorf("event %d has %d attempts and is due at %v, want none and %v from the scan", id, attempts, due, mentionPendingDelay)
		}
	}
	requireIDs(t, "on the issue's subject", rig.told("TT-1"), []int64{})

	rig.reader.fails = nil
	rig.triesAt(t, "null", event, later)
	rig.scan(t)
	requireIDs(t, "on the issue's subject once it is read", rig.told("TT-1"), []int64{event, later})
}

func TestTheReadsOfOnePassAreBoundAndReachEachIssueInLaterPasses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const issues = 20
		takes := []time.Duration{time.Hour, 0, 1500 * time.Millisecond, time.Hour}
		reader := &ownSubjectReader{takes: map[string]time.Duration{}}
		var waiting []ownSubjectAsk
		for number := range issues {
			issue := fmt.Sprintf("TT-%d", number)
			reader.takes[issue] = takes[number%len(takes)]
			for event := range 2 {
				waiting = append(waiting, ownSubjectAsk{owner: issue, event: model.Event{ID: int64(2*number + event), IssueKey: &issue}})
			}
		}
		for pass := 1; ; pass++ {
			begun := time.Now()
			told, unread := ownSubjectRead(reader.read).togetherOrAlone(t.Context(), waiting)
			if took := time.Since(begun); took > 5*time.Second {
				t.Fatalf("pass %d read for %v, want 5s at most", pass, took)
			}
			if len(told)+len(unread) != len(waiting) {
				t.Fatalf("pass %d answers %d events and misses %d, of %d", pass, len(told), len(unread), len(waiting))
			}
			waiting = slices.DeleteFunc(waiting, func(ask ownSubjectAsk) bool { _, read := told[ask.event.ID]; return read })
			for index, ask := range waiting {
				if errors.Is(unread[ask.event.ID], context.DeadlineExceeded) {
					waiting[index].attempts++
				}
			}
			if !slices.ContainsFunc(waiting, func(ask ownSubjectAsk) bool { return reader.takes[ask.owner] != time.Hour }) {
				break
			}
			if pass == 2*issues {
				t.Fatalf("after %d passes, events of issues that are read within the limit still wait: %v", pass, waiting)
			}
		}
		for _, asked := range reader.takeAsked() {
			if len(asked) == 1 && asked[0]%2 == 1 && takes[asked[0]/2%int64(len(takes))] == time.Hour {
				t.Errorf("event %d was read, though the event before it of the same issue could not be", asked[0])
			}
		}
	})
}
