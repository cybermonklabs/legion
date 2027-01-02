package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type recordTrace struct {
	storetest.StatementArgsRecorder
	backend atomic.Uint32
	// recording is called before each record goes to the database, with its place among the records.
	recording func(record int)
}

func (r *recordTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = r.StatementArgsRecorder.TraceBatchStart(ctx, conn, data)
	if slices.ContainsFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool { return strings.Contains(query.SQL, batchRecord) }) {
		r.backend.Store(conn.PgConn().PID())
		if r.recording != nil {
			r.recording(len(r.Matching(batchRecord)))
		}
	}
	return ctx
}

type heldTopics struct {
	publishOnly
	held map[string]<-chan error
}

func (p *heldTopics) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *heldTopics) PublishAsync(item contracts.Envelope) <-chan error {
	if answer, held := p.held[item.Topic]; held {
		return answer
	}
	return answered(nil)
}

type wholeBatches struct {
	publishOnly
	stored  func(batches int)
	mu      sync.Mutex
	batches [][]string
	singles []string
}

func (p *wholeBatches) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *wholeBatches) PublishBatchAsync(_ context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	batch := make([]string, len(items))
	for index, item := range items {
		batch[index] = item.Subject + " " + item.MsgID
	}
	p.mu.Lock()
	p.batches = append(p.batches, batch)
	batches := len(p.batches)
	p.mu.Unlock()
	if p.stored != nil {
		p.stored(batches)
	}
	outcome := make(chan envoybustest.BatchOutcome, 1)
	outcome <- envoybustest.BatchOutcome{Sent: len(items), Stored: len(items)}
	return envoybustest.FanOutBatch(len(items), outcome)
}

func (p *wholeBatches) PublishAsync(item contracts.Envelope) <-chan error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.singles = append(p.singles, item.Topic+" "+envoybustest.StoredMsgID(item))
	return answered(nil)
}

type earlyWake struct {
	inFlight []string
	records  int
}

type ownerGroup struct {
	database *store.Store
	trace    *recordTrace
	deps     Deps
	holder   uuid.UUID
	wakes    []earlyWake
}

type batchEnd struct {
	result batchResult
	err    error
}

func newOwnerGroup(t *testing.T, issues int, publisher Publisher) *ownerGroup {
	t.Helper()
	group := &ownerGroup{database: storetest.Open(t), trace: &recordTrace{}}
	seedIssue(t, group.database, "T-1", nil)
	if _, err := group.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'T-' || n, 'TT', n, 'Another issue', '{"kind":"user","id":"alice"}', 'V' from generate_series(2, $1::int) n
	`, issues); err != nil {
		t.Fatalf("create the other issues: %v", err)
	}
	shared := newLanes(nil)
	shared.wake = func() {
		shared.mu.Lock()
		defer shared.mu.Unlock()
		group.wakes = append(group.wakes, earlyWake{
			inFlight: slices.Sorted(maps.Keys(shared.inFlight)), records: len(group.recorded()),
		})
	}
	group.deps = Deps{Store: tracedStore(t, group.database, group.trace), Publisher: publisher, Broker: events.NewBroker(), lanes: shared}
	group.holder = holding(t, group.deps).instance
	return group
}

func groupIssue(number int) string { return fmt.Sprintf("T-%d", number) }

func lastTopicOf(number int) string {
	return contracts.DispatchIssueSubject("TT", groupIssue(number), "message.created")
}

func (g *ownerGroup) messages(t *testing.T, issues ...int) []model.Event {
	t.Helper()
	written := make([]model.Event, len(issues))
	for index, number := range issues {
		written[index] = model.Event{
			IssueKey: new(groupIssue(number)), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(groupIssue(number)), Body: "Next"}},
		}
	}
	return appendEvents(t, g.database, events.NewBroker(), written...)
}

func (g *ownerGroup) mention(t *testing.T, number int, session string) (model.Event, string) {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice"}
	body := "@" + session + " please look."
	comment := seedComment(t, g.database, groupIssue(number), alice, body, nil)
	event := appendEvent(t, g.database, events.NewBroker(), model.Event{
		IssueKey: new(groupIssue(number)), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: comment, IssueKey: new(groupIssue(number)), Body: body, Mentions: mentionOf(session),
		}},
	})
	seedMentionDelivery(t, g.database, comment, session, "queued")
	seedIntents(t, g.database, event, comment)
	return event, comment
}

func (g *ownerGroup) refuseRecords(t *testing.T, number int, code string) {
	t.Helper()
	if _, err := g.database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function refuse_records() returns trigger language plpgsql as $$
		begin
			if exists (select from public.events e where e.id = new.id and e.issue_key = '%s') then raise exception 'the record is refused' using errcode = '%s'; end if;
			return new;
		end $$;
		create trigger refuse_records before update on event_delivery_state for each row execute function refuse_records();
	`, groupIssue(number), code)); err != nil {
		t.Fatalf("make the records of issue %d fail: %v", number, err)
	}
}

func refusedOwners(logs *lockedBuffer) []string {
	var owners []string
	for line := range strings.Lines(logs.String()) {
		if _, rest, refused := strings.Cut(line, `the database refused the record of an owner's events for its data, so they are sent again" owner=`); refused {
			owner, _, _ := strings.Cut(rest, " ")
			owners = append(owners, owner)
		}
	}
	return owners
}

func sentKeys(items []contracts.Envelope) []string {
	var keys []string
	for _, item := range items {
		keys = append(keys, item.Topic+" "+item.DedupeKey)
	}
	slices.Sort(keys)
	return keys
}

func (g *ownerGroup) scan(t *testing.T) batchEnd {
	t.Helper()
	result, err := scanBatch(t.Context(), g.deps, unfenced{}, g.holder)
	return batchEnd{result: result, err: err}
}

func (g *ownerGroup) scanBeside(t *testing.T) <-chan batchEnd {
	t.Helper()
	ended := make(chan batchEnd, 1)
	go func() {
		result, err := scanBatch(t.Context(), g.deps, unfenced{}, g.holder)
		ended <- batchEnd{result: result, err: err}
	}()
	return ended
}

func (g *ownerGroup) recorded() [][]int64 {
	var records [][]int64
	for _, statement := range g.trace.Matching(batchRecord) {
		ids, _ := statement.Args[2].([]int64)
		records = append(records, slices.Sorted(slices.Values(ids)))
	}
	return records
}

func (g *ownerGroup) requireRecords(t *testing.T, want ...[]int64) {
	t.Helper()
	if got := g.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the records wrote the events %v, want %v", got, want)
	}
}

func (g *ownerGroup) requireWakes(t *testing.T, want ...earlyWake) {
	t.Helper()
	if !reflect.DeepEqual(g.wakes, want) {
		t.Fatalf("the lanes given back early woke the scan with %+v left in flight and recorded, want %+v", g.wakes, want)
	}
}

func (g *ownerGroup) requireMayBeSent(t *testing.T, want bool, written ...model.Event) {
	t.Helper()
	for _, event := range written {
		if got := g.deps.prior.mayInclude(event.ID); got != want {
			t.Fatalf("event %d counts as one that may have been sent: %t, want %t", event.ID, got, want)
		}
	}
}

func (g *ownerGroup) requirePublished(t *testing.T, want bool, written ...model.Event) {
	t.Helper()
	for _, event := range written {
		if got := publishedAt(t, g.database, event.ID) != nil; got != want {
			t.Fatalf("event %d is published: %t, want %t", event.ID, got, want)
		}
	}
}

func TestAHundredIssuesWhoseAnswersAreAllInAreRecordedByOneStatement(t *testing.T) {
	t.Parallel()
	group := newOwnerGroup(t, batchSize, &recordingPublisher{})
	issues := make([]int, batchSize)
	for index := range issues {
		issues[index] = index + 1
	}
	written := group.messages(t, issues...)
	ids := make([]int64, len(written))
	for index, event := range written {
		ids[index] = event.ID
	}

	end := group.scan(t)
	if end.err != nil || end.result.published != batchSize || end.result.blocked {
		t.Fatalf("the batch came to %+v and %v, want %d events published", end.result, end.err, batchSize)
	}
	group.requireRecords(t, ids)
	group.requireWakes(t, earlyWake{records: 1})
	if left := unpublishedCount(t, group.database); left != 0 {
		t.Fatalf("%d events are unpublished, want none", left)
	}
}

func TestAnOwnerThatFinishesAloneIsRecordedAtOnceAndThoseThatFinishDuringItsRecordTogether(t *testing.T) {
	t.Parallel()
	answers := make(chan error)
	answer := sync.OnceFunc(func() { close(answers) })
	defer answer()
	group := newOwnerGroup(t, 3, &heldTopics{held: map[string]<-chan error{lastTopicOf(2): answers, lastTopicOf(3): answers}})
	written := group.messages(t, 1, 2, 3)
	lock, err := group.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(t.Context(), `select from events where id = $1 for no key update`, written[0].ID); err != nil {
		t.Fatal(err)
	}

	ended := group.scanBeside(t)
	backend := testwait.Until(t, "the record of the one owner whose sends are answered", func() (uint32, bool) {
		pid := group.trace.backend.Load()
		return pid, pid != 0
	})
	storetest.WaitForQueuedBehind[batchEnd](t, lock, backend, nil)
	group.requireRecords(t, []int64{written[0].ID})
	answer()
	if err := lock.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	end := testwait.Receive(t, "the batch to end", ended)
	if end.err != nil || end.result.published != 3 || end.result.blocked {
		t.Fatalf("the batch came to %+v and %v, want its three events published", end.result, end.err)
	}
	group.requireRecords(t, []int64{written[0].ID}, []int64{written[1].ID, written[2].ID})
	group.requireWakes(t, earlyWake{inFlight: []string{"T-2", "T-3"}, records: 1}, earlyWake{records: 2})
}

func TestAnOwnerTheBatchsEndDecidesHoldsBackNoOtherOwnerOfItsGroup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		answer     error
		attempts   int
		unrecorded bool
	}{
		{name: "a send that the stream did not acknowledge", answer: fmt.Errorf("bus: %w", envoybustest.ErrNotAcknowledged), attempts: 1},
		{name: "a send that lost its connection", answer: fmt.Errorf("bus: %w", envoybustest.ErrUnavailable)},
		{name: "a send that the hold's deadline refused", answer: fmt.Errorf("bus: %w", envoybustest.ErrWindowDeadline), unrecorded: true},
		{name: "a send that was never made", answer: fmt.Errorf("%w: %w", envoybustest.ErrUnsent, envoybustest.ErrWindowStopped)},
		{name: "a send whose answer was lost", answer: envoybustest.ErrWindowStopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			group := newOwnerGroup(t, 3, &answeringTopics{answers: map[string]error{lastTopicOf(2): row.answer}})
			written := group.messages(t, 1, 2, 3)

			end := group.scan(t)
			if end.err != nil || end.result.published != 2 {
				t.Fatalf("the batch came to %+v and %v, want the two other owners' events published", end.result, end.err)
			}
			want := [][]int64{{written[0].ID, written[2].ID}, {written[1].ID}}
			if row.unrecorded {
				want = want[:1]
			}
			group.requireRecords(t, want...)
			group.requireWakes(t, earlyWake{inFlight: []string{"T-2"}, records: 1})
			group.requirePublished(t, true, written[0], written[2])
			group.requirePublished(t, false, written[1])
			if left := readEventRow(t, group.database, written[1].ID); left.attempts != row.attempts {
				t.Fatalf("the owner left to the batch's end has attempt_count %d, want %d", left.attempts, row.attempts)
			}
		})
	}
}

func TestAnOwnerWithARelayLaunchedAheadHoldsBackNoOtherOwner(t *testing.T) {
	t.Parallel()
	answers := make(chan error)
	group := newOwnerGroup(t, 2, &heldTopics{held: map[string]<-chan error{lastTopicOf(2): answers}})
	first, firstComment := group.mention(t, 1, "mentioned")
	second, _ := group.mention(t, 1, "mentioned")
	other := group.messages(t, 2)[0]
	launched, gate := make(chan struct{}), make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	defer open()
	group.deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
		if intent.PostID == firstComment {
			select {
			case <-launched:
				return model.IntentOutcome{Retry: true, Error: "the listener gave no answer"}, nil
			case <-ctx.Done():
				return model.IntentOutcome{}, ctx.Err()
			}
		}
		close(launched)
		err := turn.Await(ctx)
		close(answers)
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return model.IntentOutcome{}, err
	}

	ended := group.scanBeside(t)
	testwait.Eventually(t, "the other owner published while the relay launched ahead still runs", func() bool {
		return publishedAt(t, group.database, other.ID) != nil
	})
	open()
	end := testwait.Receive(t, "the batch to end", ended)
	if end.err != nil || end.result.published != 1 {
		t.Fatalf("the batch came to %+v and %v, want the other owner's event alone published", end.result, end.err)
	}
	group.requireRecords(t, []int64{other.ID}, []int64{first.ID, second.ID})
	group.requireWakes(t, earlyWake{inFlight: []string{"T-1"}, records: 1})
	group.requirePublished(t, false, first, second)
}

func TestAnOwnerWithAReleasedEventKeepsItsLaneAndTheOthersOfItsGroupGiveTheirsBack(t *testing.T) {
	t.Parallel()
	group := newOwnerGroup(t, 3, &countingPublisher{})
	written := group.messages(t, 1, 1, 2, 3)
	earlier, later, reached, sending := written[0], written[1], written[2], written[3]
	backOffIn(t, group.database, earlier.ID, 3, time.Hour)
	if _, err := group.database.Pool.Exec(t.Context(), `update event_delivery_state set published_destinations = $2 where id = $1`, reached.ID,
		[]string{contracts.LegacyDispatchIssueSubject("T-2", reached.Type), lastTopicOf(2)}); err != nil {
		t.Fatalf("record what the second issue's event has reached: %v", err)
	}
	pending, stopped, _, err := readBatch(t.Context(), group.deps, group.holder)
	if err != nil || stopped || len(pending) != len(written) {
		t.Fatalf("the batch read %d events, stopped %t, and %v, want %d", len(pending), stopped, err, len(written))
	}
	for index := range pending {
		if pending[index].event.ID == earlier.ID {
			pending[index].nextAttempt = nil
		}
	}

	result, err := publishBatch(t.Context(), group.deps, unfenced{}, group.holder, pending, false)
	if err != nil || !result.blocked || result.published != 2 {
		t.Fatalf("the batch came to %+v and %v, want it blocked with two events published", result, err)
	}
	group.requireRecords(t, []int64{earlier.ID, later.ID, reached.ID}, []int64{sending.ID})
	group.requireWakes(t, earlyWake{inFlight: []string{"T-1", "T-3"}, records: 1}, earlyWake{inFlight: []string{"T-1"}, records: 2})
	group.requirePublished(t, true, reached, sending)
	group.requirePublished(t, false, earlier, later)
	if left := len(group.deps.lanes.inFlight); left != 0 {
		t.Fatalf("%d lanes are in flight after the batch, want none", left)
	}
}

func TestAnEventThatItsRecordLeavesOpenIsNeitherCountedNorKeepsItsOwnersLane(t *testing.T) {
	t.Parallel()
	publisher := &countingPublisher{}
	group := newOwnerGroup(t, 2, publisher)
	registry, counter := publishedCounter()
	group.deps.EventsPublished = counter
	written := group.messages(t, 1, 2)
	unmark(t, group.database, written[0].ID)
	publisher.published = func(topic string) {
		if topic != lastTopicOf(1) {
			return
		}
		if _, err := group.database.Pool.Exec(t.Context(), `insert into event_recipients_written (event_id) values ($1)`, written[0].ID); err != nil {
			t.Errorf("write the first event's recipients during its send: %v", err)
		}
	}

	end := group.scan(t)
	if end.err != nil || end.result.published != 1 || end.result.blocked {
		t.Fatalf("the batch came to %+v and %v, want one event published and the scan going on", end.result, end.err)
	}
	group.requireRecords(t, []int64{written[0].ID, written[1].ID})
	group.requireWakes(t, earlyWake{records: 1})
	group.requirePublished(t, false, written[0])
	group.requirePublished(t, true, written[1])
	if counted := publishedTotal(t, registry); counted != 1 {
		t.Fatalf("the record counted %v events published, want 1", counted)
	}
}

func TestARecordThatFailsLeavesItsWholeGroupToBeSentAgainUnderTheSameIDs(t *testing.T) {
	t.Parallel()
	publisher := &recordingPublisher{}
	group := newOwnerGroup(t, 2, publisher)
	registry, counter := publishedCounter()
	group.deps.EventsPublished = counter
	written := group.messages(t, 1, 2)
	ids := []int64{written[0].ID, written[1].ID}
	if _, err := group.database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function refuse_one_mark() returns trigger language plpgsql as $$
		begin
			if new.id = %d and new.published_at is not null then raise exception 'the record fails' using errcode = 'object_not_in_prerequisite_state'; end if;
			return new;
		end $$;
		create trigger refuse_one_mark before update on event_delivery_state for each row execute function refuse_one_mark();
	`, written[0].ID)); err != nil {
		t.Fatalf("make the first event's record fail: %v", err)
	}

	end := group.scan(t)
	if end.err == nil || !end.result.blocked || end.result.published != 0 {
		t.Fatalf("the batch whose record failed came to %+v and %v, want the failure and nothing published", end.result, end.err)
	}
	group.requireRecords(t, ids)
	group.requireWakes(t)
	group.requirePublished(t, false, written...)
	if counted := publishedTotal(t, registry); counted != 0 {
		t.Fatalf("the failed record counted %v events published, want none", counted)
	}
	first := publisher.all()
	if _, err := group.database.Pool.Exec(t.Context(), `drop trigger refuse_one_mark on event_delivery_state`); err != nil {
		t.Fatal(err)
	}

	end = group.scan(t)
	if end.err != nil || end.result.published != 2 {
		t.Fatalf("the next batch came to %+v and %v, want both events published", end.result, end.err)
	}
	group.requireRecords(t, ids, ids)
	group.requirePublished(t, true, written...)
	if again := publisher.all()[len(first):]; len(first) != len(written) || !slices.Equal(sentKeys(again), sentKeys(first)) {
		t.Fatalf("the next batch sent %v, want again the first one's two copies %v", sentKeys(again), sentKeys(first))
	}
	if counted := publishedTotal(t, registry); counted != 2 {
		t.Fatalf("the two records counted %v events published, want 2", counted)
	}
}

func TestARefusedRecordHoldsBackNoOtherOwnerOfItsGroup(t *testing.T) {
	t.Parallel()
	publisher := &recordingPublisher{}
	group := newOwnerGroup(t, 3, publisher)
	registry, counter := publishedCounter()
	group.deps.EventsPublished = counter
	var logs lockedBuffer
	group.deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	written := group.messages(t, 1, 2, 3)
	refused := written[1]
	group.refuseRecords(t, 2, pgerrcode.RaiseException)
	copiesOfRefused := func(items []contracts.Envelope) []string {
		return sentKeys(slices.DeleteFunc(slices.Clone(items), func(item contracts.Envelope) bool {
			return item.Topic != lastTopicOf(2)
		}))
	}
	requireTogetherThenAlone := func(records [][]int64, ids ...int64) {
		t.Helper()
		want := [][]int64{ids}
		for _, id := range ids {
			want = append(want, []int64{id})
		}
		if len(records) != 0 {
			slices.SortFunc(records[1:], slices.Compare[[]int64])
		}
		if !reflect.DeepEqual(records, want) {
			t.Fatalf("the records wrote the events %v, want %v", records, want)
		}
	}

	end := group.scan(t)
	if end.err == nil || !end.result.blocked || end.result.fenced || end.result.published != 2 {
		t.Fatalf("the batch came to %+v and %v, want the refusal and the two other owners' events published", end.result, end.err)
	}
	requireTogetherThenAlone(group.recorded(), written[0].ID, refused.ID, written[2].ID)
	group.requireWakes(t, earlyWake{inFlight: []string{"T-2"}, records: 4})
	group.requirePublished(t, true, written[0], written[2])
	group.requirePublished(t, false, refused)
	if counted := publishedTotal(t, registry); counted != 2 {
		t.Fatalf("the records counted %v events published, want 2", counted)
	}
	if owners := refusedOwners(&logs); !slices.Equal(owners, []string{"T-2"}) {
		t.Fatalf("the log names the refused owners %v, want T-2 once", owners)
	}
	if left := len(group.deps.lanes.inFlight); left != 0 {
		t.Fatalf("%d lanes are in flight after the batch, want none", left)
	}

	first := publisher.all()
	next := group.messages(t, 1, 3)
	end = group.scan(t)
	if end.err == nil || !end.result.blocked || end.result.published != 2 {
		t.Fatalf("the next batch came to %+v and %v, want the refusal again and the others' next events published", end.result, end.err)
	}
	requireTogetherThenAlone(group.recorded()[4:], refused.ID, next[0].ID, next[1].ID)
	group.requireWakes(t, earlyWake{inFlight: []string{"T-2"}, records: 4}, earlyWake{inFlight: []string{"T-2"}, records: 8})
	group.requirePublished(t, true, next...)
	group.requirePublished(t, false, refused)
	before, again := copiesOfRefused(first), copiesOfRefused(publisher.all()[len(first):])
	if len(before) != 1 || !slices.Equal(again, before) {
		t.Fatalf("the next batch sent the refused owner's event as %v, want again its one copy %v", again, before)
	}
	if counted := publishedTotal(t, registry); counted != 4 {
		t.Fatalf("the records counted %v events published, want 4", counted)
	}
	if owners := refusedOwners(&logs); !slices.Equal(owners, []string{"T-2", "T-2"}) {
		t.Fatalf("the log names the refused owners %v, want T-2 once for each batch", owners)
	}
}

func TestARefusedOwnersSessionCopiesAloneAreKeptAsLate(t *testing.T) {
	t.Parallel()
	group := newOwnerGroup(t, 3, &countingPublisher{})
	group.deps.ControllerDeliveryGate = true
	group.deps.late = &lateCopies{store: group.database, kept: map[lateCopyKey]lateCopy{}}
	if _, err := group.database.Pool.Exec(t.Context(), `update issues set route = 'session:s-' || number`); err != nil {
		t.Fatal(err)
	}
	written := group.messages(t, 1, 2, 3)
	group.refuseRecords(t, 2, pgerrcode.RaiseException)

	end := group.scan(t)
	if !store.ReadSQLState(end.err).Is(pgerrcode.RaiseException) || end.result.fenced || end.result.published != 2 {
		t.Fatalf("the batch came to %+v and %v, want the refusal and the two other owners' events published", end.result, end.err)
	}
	ids := eventNumbers(written)
	// Each owner's session copy is answered from publishAutomaticCopy's goroutine, so the owners are
	// settled, and recorded, as their answers come in (publishBatch), and which of them share a record
	// is not fixed. The flow is: the record that holds the refused owner's event is refused and, where
	// it is a group, each owner of it is then recorded alone; every event is in one record beside those.
	records := group.recorded()
	at := slices.IndexFunc(records, func(record []int64) bool { return slices.Contains(record, ids[1]) })
	if at < 0 {
		t.Fatalf("the records wrote the events %v, want one with the refused owner's event %d", records, ids[1])
	}
	refusedGroup, later := records[at], slices.Clone(records[at+1:])
	if len(refusedGroup) > 1 {
		for _, id := range refusedGroup {
			alone := slices.IndexFunc(later, func(record []int64) bool { return slices.Equal(record, []int64{id}) })
			if alone < 0 {
				t.Fatalf("the records wrote the events %v, want each owner of the refused group %v alone after it", records, refusedGroup)
			}
			later = slices.Delete(later, alone, alone+1)
		}
	}
	if once := slices.Concat(slices.Concat(records[:at]...), refusedGroup, slices.Concat(later...)); !slices.Equal(slices.Sorted(slices.Values(once)), ids) {
		t.Fatalf("the records wrote the events %v, want each of %v in one record beside the refused group's owners alone", records, ids)
	}
	group.requirePublished(t, false, written[1])
	for _, number := range []int{1, 3} {
		copied := contracts.LegacyAgentSubject(fmt.Sprintf("s-%d", number))
		if row := readEventRow(t, group.database, ids[number-1]); row.publishedAt == nil || !slices.Contains(row.destinations, copied) {
			t.Fatalf("the event of issue %d reads %+v, want it published and its session's copy, %s, recorded", number, row, copied)
		}
	}
	want := []lateCopyKey{{event: ids[1], session: "s-2"}}
	if kept := slices.Collect(maps.Keys(group.deps.late.kept)); !slices.Equal(kept, want) {
		t.Fatalf("the copies %+v are kept to be recorded late, want the refused owner's alone, %+v", kept, want)
	}
}

func TestARecordRefusedAtTheBatchsEndLeavesOnlyItsOwnerUnrecorded(t *testing.T) {
	t.Parallel()
	unanswered := fmt.Errorf("bus: %w", envoybustest.ErrNotAcknowledged)
	group := newOwnerGroup(t, 3, &answeringTopics{answers: map[string]error{
		lastTopicOf(1): unanswered, lastTopicOf(2): unanswered, lastTopicOf(3): unanswered,
	}})
	var logs lockedBuffer
	group.deps.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	written := group.messages(t, 1, 2, 3)
	group.refuseRecords(t, 2, pgerrcode.RaiseException)

	end := group.scan(t)
	if end.err == nil || !end.result.blocked || end.result.fenced {
		t.Fatalf("the batch came to %+v and %v, want the refusal", end.result, end.err)
	}
	first, second, third := written[0].ID, written[1].ID, written[2].ID
	group.requireRecords(t, []int64{first, second, third}, []int64{first}, []int64{second}, []int64{third})
	group.requireWakes(t)
	for index, attempts := range []int{1, 0, 1} {
		if row := readEventRow(t, group.database, written[index].ID); row.attempts != attempts || (row.nextAttempt != nil) != (attempts == 1) {
			t.Fatalf("event %d reads %+v, want attempt_count %d", written[index].ID, row, attempts)
		}
	}
	if owners := refusedOwners(&logs); !slices.Equal(owners, []string{"T-2"}) {
		t.Fatalf("the log names the refused owners %v, want T-2 once", owners)
	}
	if settled := strings.Count(logs.String(), `msg="dispatch outbox: publish event"`); settled != 3 {
		t.Fatalf("the batch logged %d failed sends, want each of its three events once", settled)
	}
}

func TestARecordThatRunsOutOfTimeIsNotTriedOwnerByOwner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(*testing.T, *ownerGroup) *storetest.StatementArgsRecorder
	}{
		{name: "the database cancels the statement", end: func(t *testing.T, group *ownerGroup) *storetest.StatementArgsRecorder {
			group.refuseRecords(t, 2, pgerrcode.QueryCanceled)
			return &group.trace.StatementArgsRecorder
		}},
		{name: "the statement's deadline passes", end: func(t *testing.T, group *ownerGroup) *storetest.StatementArgsRecorder {
			late := &recordPastItsTimeout{}
			group.deps.Store = tracedStore(t, group.database, late)
			return &late.StatementArgsRecorder
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			group := newOwnerGroup(t, 3, &recordingPublisher{})
			written := group.messages(t, 1, 2, 3)
			statements := row.end(t, group)

			end := group.scan(t)
			if end.err == nil || !end.result.blocked || end.result.published != 0 {
				t.Fatalf("the batch came to %+v and %v, want the failure and nothing published", end.result, end.err)
			}
			if records := len(statements.Matching(batchRecord)); records != 1 {
				t.Fatalf("the batch made %d record statements, want 1", records)
			}
			group.requireWakes(t)
			group.requirePublished(t, false, written...)
		})
	}
}

func TestAnOwnerNotReachedInTimeStaysUnrecorded(t *testing.T) {
	t.Parallel()
	unanswered := fmt.Errorf("bus: %w", envoybustest.ErrNotAcknowledged)
	group := newOwnerGroup(t, 4, &answeringTopics{answers: map[string]error{
		lastTopicOf(1): unanswered, lastTopicOf(2): unanswered, lastTopicOf(3): unanswered, lastTopicOf(4): unanswered,
	}})
	written := group.messages(t, 1, 2, 3, 4)
	group.refuseRecords(t, 2, pgerrcode.RaiseException)
	late := &recordPastItsTimeout{spared: 3}
	group.deps.Store = tracedStore(t, group.database, late)

	end := group.scan(t)
	if !errors.Is(end.err, context.DeadlineExceeded) || !store.ReadSQLState(end.err).Is(pgerrcode.RaiseException) || !end.result.blocked {
		t.Fatalf("the batch came to %+v and %v, want the refusal and the deadline", end.result, end.err)
	}
	if records := len(late.Matching(batchRecord)); records != 4 {
		t.Fatalf("the batch made %d record statements, want 4: its owners together, two of them alone and the one that ran out of time", records)
	}
	for index, attempts := range []int{1, 0, 0, 0} {
		if row := readEventRow(t, group.database, written[index].ID); row.attempts != attempts {
			t.Fatalf("event %d has attempt_count %d, want %d", written[index].ID, row.attempts, attempts)
		}
	}
}

func TestOnlyARefusalOfItsDataHasARecordTriedOwnerByOwner(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{
		pgerrcode.CardinalityViolation:         true,
		pgerrcode.InvalidTextRepresentation:    true,
		pgerrcode.CheckViolation:               true,
		pgerrcode.ProgramLimitExceeded:         true,
		pgerrcode.RaiseException:               true,
		pgerrcode.ConnectionFailure:            false,
		pgerrcode.SerializationFailure:         false,
		pgerrcode.DeadlockDetected:             false,
		pgerrcode.UndefinedColumn:              false,
		pgerrcode.TooManyConnections:           false,
		pgerrcode.ObjectNotInPrerequisiteState: false,
		pgerrcode.LockNotAvailable:             false,
		pgerrcode.QueryCanceled:                false,
		pgerrcode.AdminShutdown:                false,
	} {
		if got := refusedForItsData(fmt.Errorf("record the batch's outcome: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("a record that failed with SQLSTATE %s is tried owner by owner: %t, want %t", code, got, want)
		}
	}
	if refusedForItsData(context.DeadlineExceeded) || refusedForItsData(nil) {
		t.Error("a record that failed with no SQLSTATE, or that succeeded, is tried owner by owner")
	}
}

func TestAHoldLostAtAGroupsRecordFencesTheBatchAndGivesNoLaneBackEarly(t *testing.T) {
	t.Parallel()
	publisher := &countingPublisher{}
	group := newOwnerGroup(t, 2, publisher)
	written := group.messages(t, 1, 2)
	publisher.published = func(topic string) {
		if topic != lastTopicOf(2) {
			return
		}
		if err := writePublisherHold(t.Context(), group.database, uuid.New()); err != nil {
			t.Errorf("give the hold to another process: %v", err)
		}
	}

	end := group.scan(t)
	if end.err != nil || !end.result.fenced || end.result.published != 0 {
		t.Fatalf("the batch whose hold was lost came to %+v and %v, want it fenced with nothing counted", end.result, end.err)
	}
	group.requireRecords(t, []int64{written[0].ID, written[1].ID})
	group.requireWakes(t)
}

func TestAHoldLostAtTheRecordOfFastBatchesLeavesEachEventToGoAloneUnderItsID(t *testing.T) {
	t.Parallel()
	publisher, taker := &wholeBatches{}, uuid.New()
	group := newOwnerGroup(t, 2, publisher)
	group.deps.prior = &priorSends{unmarked: map[int64]struct{}{}}
	written := group.messages(t, 1, 1, 1, 2, 2, 2)
	publisher.stored = func(batches int) {
		if batches != 2 {
			return
		}
		if err := writePublisherHold(t.Context(), group.database, taker); err != nil {
			t.Errorf("give the hold to another process: %v", err)
		}
	}

	end := group.scan(t)
	if end.err != nil || !end.result.fenced || end.result.published != 0 {
		t.Fatalf("the batch whose hold was lost came to %+v and %v, want it fenced with nothing counted", end.result, end.err)
	}
	if len(publisher.batches) != 2 || len(publisher.singles) != 0 {
		t.Fatalf("setup: the owners' events went in the fast batches %v and alone as %v, want one fast batch for each owner", publisher.batches, publisher.singles)
	}
	group.requireRecords(t, eventNumbers(written))
	group.requireWakes(t)
	group.requirePublished(t, false, written...)
	group.requireMayBeSent(t, true, written...)

	lapseHold(t, group.database, taker)
	again := &wholeBatches{}
	next := New(Deps{Store: group.database, Publisher: again, Broker: events.NewBroker()})
	hold := takeHold(t, next)
	if ended := next.readPriorSends(t.Context()); ended != "" {
		t.Fatalf("the next holder's read of the events before its take ended %q", ended)
	}
	if ended := next.scan(t.Context(), hold); ended != (scanEnd{}) {
		t.Fatalf("the next holder's scan ended %+v", ended)
	}
	group.requirePublished(t, true, written...)
	first := slices.Sorted(slices.Values(slices.Concat(publisher.batches...)))
	alone := slices.Sorted(slices.Values(again.singles))
	if len(again.batches) != 0 || !slices.Equal(alone, first) {
		t.Fatalf("the next holder sent the fast batches %v and alone %v, want alone each send of the first batches, %v", again.batches, alone, first)
	}
}

func TestAHoldLostBetweenTheRecordsOfSingleOwnersKeepsThoseBeforeItAndLeavesTheOthers(t *testing.T) {
	t.Parallel()
	publisher := &wholeBatches{}
	group := newOwnerGroup(t, 4, publisher)
	group.deps.prior = &priorSends{unmarked: map[int64]struct{}{}}
	written := group.messages(t, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4)
	group.refuseRecords(t, 2, pgerrcode.RaiseException)
	group.trace.recording = func(record int) {
		if record != 4 {
			return
		}
		if err := writePublisherHold(t.Context(), group.database, uuid.New()); err != nil {
			t.Errorf("give the hold to another process: %v", err)
		}
	}

	end := group.scan(t)
	if !store.ReadSQLState(end.err).Is(pgerrcode.RaiseException) || !end.result.fenced {
		t.Fatalf("the batch came to %+v and %v, want it fenced, with the refusal", end.result, end.err)
	}
	if len(publisher.batches) != 4 || len(publisher.singles) != 0 {
		t.Fatalf("setup: the owners' events went in the fast batches %v and alone as %v, want one fast batch for each owner", publisher.batches, publisher.singles)
	}
	ids := eventNumbers(written)
	group.requireRecords(t, ids, ids[:3], ids[3:6], ids[6:9])
	group.requireWakes(t)
	group.requirePublished(t, true, written[:3]...)
	group.requirePublished(t, false, written[3:]...)
	group.requireMayBeSent(t, false, written[:3]...)
	group.requireMayBeSent(t, true, written[3:]...)
	if left := len(group.deps.lanes.inFlight); left != 0 {
		t.Fatalf("%d lanes are in flight after the batch, want none", left)
	}
}

func TestAnOwnersHeldEventIsSettledBehindItsFailedOneInAGroup(t *testing.T) {
	t.Parallel()
	group := newOwnerGroup(t, 2, &answeringTopics{answers: map[string]error{lastTopicOf(1): errors.New("the stream refused it")}})
	written := group.messages(t, 1, 1, 2)
	failed, held, other := written[0], written[1], written[2]

	end := group.scan(t)
	if end.err != nil || end.result.published != 1 || end.result.blocked {
		t.Fatalf("the batch came to %+v and %v, want the other owner's event published and nothing released", end.result, end.err)
	}
	group.requireRecords(t, []int64{failed.ID, held.ID, other.ID})
	group.requireWakes(t, earlyWake{records: 1})
	group.requirePublished(t, true, other)
	before, behind := readEventRow(t, group.database, failed.ID), readEventRow(t, group.database, held.ID)
	if before.publishedAt != nil || before.attempts != 1 || before.nextAttempt == nil {
		t.Fatalf("the failed event reads %+v, want it backed off once", before)
	}
	if behind.publishedAt != nil || behind.attempts != 0 || behind.nextAttempt == nil || !behind.nextAttempt.Equal(*before.nextAttempt) {
		t.Fatalf("the held event reads %+v, want it unsent and due with the failed one at %v", behind, before.nextAttempt)
	}
}

func TestEachOwnerOfAGroupKeepsItsMentionBeforeItsNextMessage(t *testing.T) {
	t.Parallel()
	publisher := &countingPublisher{}
	group := newOwnerGroup(t, 2, publisher)
	group.deps.ControllerDeliveryGate = true
	if _, err := group.database.Pool.Exec(t.Context(), `update issues set route = 'session:s-' || number`); err != nil {
		t.Fatal(err)
	}
	var written []model.Event
	for _, number := range []int{1, 2} {
		mentioning, _ := group.mention(t, number, fmt.Sprintf("s-%d", number))
		written = append(written, mentioning, group.messages(t, number)[0])
	}
	group.deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
		if err := turn.Await(ctx); err != nil {
			return model.IntentOutcome{}, err
		}
		if err := publisher.Publish(contracts.Envelope{Topic: "mention " + intent.Addressee}); err != nil {
			return model.IntentOutcome{}, err
		}
		for _, settle := range []string{
			`update comment_deliveries set state = 'sent' where comment_id = $1`,
			`update delivery_intents set state = 'sent', settled_at = now() where post_id = $1`,
		} {
			if _, err := group.database.Pool.Exec(ctx, settle, intent.PostID); err != nil {
				return model.IntentOutcome{}, err
			}
		}
		return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
	}

	end := group.scan(t)
	if end.err != nil || end.result.published != len(written) {
		t.Fatalf("the batch came to %+v and %v, want %d events published", end.result, end.err, len(written))
	}
	requireOrder := func(want ...string) {
		t.Helper()
		got := slices.DeleteFunc(publisher.attempted(), func(topic string) bool { return !slices.Contains(want, topic) })
		if !slices.Equal(got, want) {
			t.Errorf("the copies went out as %v, want %v", got, want)
		}
	}
	for _, number := range []int{1, 2} {
		key, session := groupIssue(number), fmt.Sprintf("s-%d", number)
		requireOrder("mention "+session, contracts.LegacyAgentSubject(session))
		requireOrder(contracts.DispatchIssueSubject("TT", key, "comment.created"), contracts.DispatchIssueSubject("TT", key, "message.created"))
	}
	var ids []int64
	for _, record := range group.recorded() {
		ids = append(ids, record...)
	}
	slices.Sort(ids)
	if want := []int64{written[0].ID, written[1].ID, written[2].ID, written[3].ID}; !slices.Equal(ids, want) {
		t.Fatalf("the records wrote the events %v, want each of %v once", ids, want)
	}
}

// mentionOrderWait is how long the tests below hold one send back for another to go out first. A
// send the outbox does not order behind the held one goes at once, well inside it; a send ordered
// behind it waits it out, and the held send then goes.
const mentionOrderWait = 5 * time.Second

func waitAtMost(ctx context.Context, done <-chan struct{}, wait time.Duration) error {
	select {
	case <-done:
	case <-time.After(wait):
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// mentionGroup is an owner group of one issue whose route is session s-1, with the delivery gate
// on, as TestEachOwnerOfAGroupKeepsItsMentionBeforeItsNextMessage's is.
func mentionGroup(t *testing.T, publisher Publisher) *ownerGroup {
	t.Helper()
	group := newOwnerGroup(t, 1, publisher)
	group.deps.ControllerDeliveryGate = true
	if _, err := group.database.Pool.Exec(t.Context(), `update issues set route = 'session:s-1'`); err != nil {
		t.Fatal(err)
	}
	return group
}

// relayMentions relays each mention as TestEachOwnerOfAGroupKeepsItsMentionBeforeItsNextMessage
// does: once its turn came and before returned, it publishes "mention <addressee>" and settles
// the mention sent.
func (g *ownerGroup) relayMentions(publisher *countingPublisher, before func(context.Context) error) {
	g.deps.Intents = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
		if err := turn.Await(ctx); err != nil {
			return model.IntentOutcome{}, err
		}
		if before != nil {
			if err := before(ctx); err != nil {
				return model.IntentOutcome{}, err
			}
		}
		if err := publisher.Publish(contracts.Envelope{Topic: "mention " + intent.Addressee}); err != nil {
			return model.IntentOutcome{}, err
		}
		for _, settle := range []string{
			`update comment_deliveries set state = 'sent' where comment_id = $1`,
			`update delivery_intents set state = 'sent', settled_at = now() where post_id = $1`,
		} {
			if _, err := g.database.Pool.Exec(ctx, settle, intent.PostID); err != nil {
				return model.IntentOutcome{}, err
			}
		}
		return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
	}
}

// TestARoutineCopyWaitsForTheMentionOfAnEarlierEventToItsSession holds the mention's send until the
// routine copy of the owner's next message went to the same session, or mentionOrderWait passed: a
// copy the outbox does not order behind the mention then goes first on every run, where
// TestEachOwnerOfAGroupKeepsItsMentionBeforeItsNextMessage sees it go first on some. The routine
// copy has a chain of its own, so that routine debt holds no deliberate mail back, and waits for
// the owner's earlier deliberate send to its session (chainSend.afterDeliberate).
func TestARoutineCopyWaitsForTheMentionOfAnEarlierEventToItsSession(t *testing.T) {
	t.Parallel()
	const session = "s-1"
	subject := contracts.LegacyAgentSubject(session)
	copied := make(chan struct{})
	var once sync.Once
	publisher := &countingPublisher{published: func(topic string) {
		if topic == subject {
			once.Do(func() { close(copied) })
		}
	}}
	group := mentionGroup(t, publisher)
	mentioning, _ := group.mention(t, 1, session)
	next := group.messages(t, 1)[0]
	group.relayMentions(publisher, func(ctx context.Context) error { return waitAtMost(ctx, copied, mentionOrderWait) })

	end := group.scan(t)
	if end.err != nil || end.result.published != 2 {
		t.Fatalf("the batch came to %+v and %v, want events %d and %d published", end.result, end.err, mentioning.ID, next.ID)
	}
	got := slices.DeleteFunc(publisher.attempted(), func(topic string) bool { return topic != "mention "+session && topic != subject })
	if want := []string{"mention " + session, subject}; !slices.Equal(got, want) {
		t.Fatalf("the session got %v, want %v: the earlier event's mention before the next message's routine copy", got, want)
	}
}

// TestARoutineCopyWaitsForAMentionLeftToALaterScan is the same order across batches: the mention
// failed, so its event waits out a back-off with the session's deliberate key unreached, and the
// next scan sends the owner's next message to its issue's topic but holds its routine copy to the
// session until the mention's event is due.
func TestARoutineCopyWaitsForAMentionLeftToALaterScan(t *testing.T) {
	t.Parallel()
	const session = "s-1"
	subject := contracts.LegacyAgentSubject(session)
	publisher := &countingPublisher{}
	group := mentionGroup(t, publisher)
	mentioning, _ := group.mention(t, 1, session)
	group.deps.Intents = func(context.Context, model.DeliveryIntent, *model.SendTurn, model.Fence) (model.IntentOutcome, error) {
		return model.IntentOutcome{}, errors.New("the listener did not answer")
	}
	if end := group.scan(t); end.result.published != 0 {
		t.Fatalf("the first batch came to %+v and %v, want the mention failed and nothing published", end.result, end.err)
	}
	if _, err := group.database.Pool.Exec(t.Context(), `
		update event_delivery_state set next_attempt_at = now() + interval '1 hour' where id = $1
	`, mentioning.ID); err != nil {
		t.Fatalf("keep the mention's event in back-off for the next scan: %v", err)
	}
	backedOff := readEventRow(t, group.database, mentioning.ID)
	if backedOff.publishedAt != nil || backedOff.nextAttempt == nil {
		t.Fatalf("the mention's event reads %+v, want it unpublished and backed off", backedOff)
	}

	next := group.messages(t, 1)[0]
	group.scan(t)
	if attempted := publisher.attempted(); slices.Contains(attempted, subject) {
		t.Fatalf("the publisher was asked for %v, want no copy to %s before the earlier mention reached it", attempted, subject)
	}
	held := readEventRow(t, group.database, next.ID)
	if held.publishedAt != nil || !slices.Contains(held.destinations, lastTopicOf(1)) || held.nextAttempt == nil || !held.nextAttempt.Equal(*backedOff.nextAttempt) {
		t.Fatalf("the next message reads %+v, want its topic reached and its copy held until the mention's event is due at %v", held, backedOff.nextAttempt)
	}
}

// copiesAfter is a countingPublisher whose automatic copies wait until first is closed, or wait
// has passed, before they are sent.
type copiesAfter struct {
	*countingPublisher
	first <-chan struct{}
	wait  time.Duration
}

func (p copiesAfter) PublishAutomaticEnvelope(
	ctx context.Context, holder, subject string, item contracts.Envelope, messageID string, keep envoybustest.Keep,
) (envoybustest.StoredAck, error) {
	if err := waitAtMost(ctx, p.first, p.wait); err != nil {
		return envoybustest.StoredAck{}, err
	}
	return p.countingPublisher.PublishAutomaticEnvelope(ctx, holder, subject, item, messageID, keep)
}

// TestADeliberateMentionDoesNotWaitForAnEarlierRoutineCopyToItsSession is the other direction, the
// one the delivery gate needs: the routine copy of the owner's message to the session is still
// being sent, held until the mention of the next event went out or mentionOrderWait passed, and
// the mention goes out beside it, not behind it.
func TestADeliberateMentionDoesNotWaitForAnEarlierRoutineCopyToItsSession(t *testing.T) {
	t.Parallel()
	const session = "s-1"
	subject, mention := contracts.LegacyAgentSubject(session), "mention "+session
	mentioned := make(chan struct{})
	var once sync.Once
	counting := &countingPublisher{published: func(topic string) {
		if topic == mention {
			once.Do(func() { close(mentioned) })
		}
	}}
	group := mentionGroup(t, copiesAfter{countingPublisher: counting, first: mentioned, wait: mentionOrderWait})
	first := group.messages(t, 1)[0]
	mentioning, _ := group.mention(t, 1, session)
	group.relayMentions(counting, nil)

	end := group.scan(t)
	if end.err != nil || end.result.published != 2 {
		t.Fatalf("the batch came to %+v and %v, want events %d and %d published", end.result, end.err, first.ID, mentioning.ID)
	}
	got := slices.DeleteFunc(counting.attempted(), func(topic string) bool { return topic != mention && topic != subject })
	if len(got) == 0 || got[0] != mention || !slices.Contains(got, subject) {
		t.Fatalf("the session got %v, want the later event's mention first and the earlier message's routine copy after it", got)
	}
}
