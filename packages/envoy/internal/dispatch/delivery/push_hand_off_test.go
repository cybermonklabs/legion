package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// markingPushes stands for the architecture importer (architecture.Importer.Pushed): it marks each
// enabled source of the push's repository and branch for the importer's next pass in the intake's
// transaction, as the importer does, and then records the hand-off; the start it answers records an
// import.
type markingPushes struct {
	recordingPushes
}

func (m *markingPushes) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (func(), error) {
	if _, err := tx.Exec(ctx, `update architecture_sources set succeeded_at = null
		where enabled and lower(repo) = lower($1) and branch = $2`, repo, branch); err != nil {
		return nil, err
	}
	return m.recordingPushes.Pushed(ctx, tx, repo, branch)
}

// seedPushedSource stores an enabled architecture source on acme/widgets' main whose latest sync
// succeeded, so it is not due until a push of main marks it.
func seedPushedSource(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ARCH', 'Architecture', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, last_sync_at, succeeded_at)
		values ('ARCH', 'acme/widgets', 'main', 11, '{"kind":"user","id":"alice"}', now(), now())`); err != nil {
		t.Fatalf("seed the architecture source on acme/widgets' main: %v", err)
	}
}

// closingPushEnvelope is a push to acme/widgets' main whose head commit's subject is the squash
// merge of #81, whose open head row has main as its base (pushHeads), so the push's lost-close
// check leaves that row unread.
func closingPushEnvelope(t *testing.T) contracts.Envelope {
	t.Helper()
	envelope := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	payload["head_subject"] = "fix: the work (#81)"
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope.Payload = string(raw)
	return envelope
}

// pushWrites is what a push's hand-off writes: its source marked for the importer's next pass,
// #81's head row left unread, and the claim of its delivery.
type pushWrites struct {
	due, unread, claimed bool
}

func readPushWrites(t *testing.T, ctx context.Context, pool *store.Pool, delivery string) pushWrites {
	t.Helper()
	var got pushWrites
	if err := pool.QueryRow(ctx, `
		select coalesce((select succeeded_at is null from architecture_sources where project_key = 'ARCH'), false),
		       coalesce((select checked_at is null from pull_request_heads where repo = 'acme/widgets' and number = 81), false),
		       exists (select from applied_deliveries where delivery_id = $1 and effect = $2)`,
		delivery, effectPushHandOff).Scan(&got.due, &got.unread, &got.claimed); err != nil {
		t.Fatalf("read what the push's hand-off wrote: %v", err)
	}
	return got
}

const refusePushClaims = `
	create function refuse_push_claims() returns trigger language plpgsql as $$
	begin
		raise exception 'the test refuses the claim of a push';
	end $$;
	create trigger refuse_push_claims before insert on applied_deliveries
		for each row when (new.effect = '` + effectPushHandOff + `') execute function refuse_push_claims();`

const refusePushClaimCommits = `
	create function refuse_push_claim_commits() returns trigger language plpgsql as $$
	begin
		raise exception 'the test refuses the commit of a push claim';
	end $$;
	create constraint trigger refuse_push_claim_commits after insert on applied_deliveries
		deferrable initially deferred
		for each row when (new.effect = '` + effectPushHandOff + `') execute function refuse_push_claim_commits();`

const refuseLostCloseWrites = `
	create function refuse_lost_close_writes() returns trigger language plpgsql as $$
	begin
		raise exception 'the test refuses the lost-close write';
	end $$;
	create trigger refuse_lost_close_writes before update on pull_request_heads
		for each row when (new.number = 81) execute function refuse_lost_close_writes();`

// A push whose hand-off transaction does not commit, because the database refuses the write of
// its delivery's claim or the commit, starts no import and commits nothing: its source is not
// marked, #81's head row is not left unread, and no claim is stored. The intake answers
// errPushNotHandedOver, so deliver hands the envelope back. Its redelivery then hands the push over
// once, and a replay after that starts no second import.
//
// Fails at BASE, where the importer's mark commits and its import starts before the claim is
// written in a transaction of its own, and a claim that fails is logged and the push acknowledged:
// the first assertion to fail is the count of imports the attempt whose claim did not commit
// started (1, want 0), and the redelivery then starts a second import.
func TestAPushWhoseHandOffDoesNotCommitStartsNoImportAndItsRedeliveryStartsOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, refuse, allow string
	}{
		{"the write of its claim fails", refusePushClaims, `drop trigger refuse_push_claims on applied_deliveries`},
		{"its commit fails", refusePushClaimCommits, `drop trigger refuse_push_claim_commits on applied_deliveries`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedPushedSource(t, ctx, pool)
			pushHeads(t, ctx, pool)
			pushes := &markingPushes{}
			in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
			envelope := closingPushEnvelope(t)
			if _, err := pool.Exec(ctx, row.refuse); err != nil {
				t.Fatalf("make the database refuse the push's claim: %v", err)
			}

			_, err := in.route(ctx, nil, &envelope)
			if started := pushes.imports(); len(started) != 0 {
				t.Fatalf("the hand-off whose transaction did not commit started %d imports; want none: an import starts only once the claim, the lost-close write and the sources' mark have committed",
					len(started))
			}
			if !errors.Is(err, errPushNotHandedOver) {
				t.Fatalf("the hand-off whose transaction did not commit answered %v; want %v, so the envelope is handed back", err, errPushNotHandedOver)
			}
			if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{}) {
				t.Fatalf("the hand-off whose transaction did not commit left %+v; want nothing written: the source not due, #81 not left unread, and no claim", got)
			}

			if _, err := pool.Exec(ctx, row.allow); err != nil {
				t.Fatalf("let the database take the push's claim: %v", err)
			}
			for delivery := range 2 {
				if _, err := in.route(ctx, nil, &envelope); err != nil {
					t.Fatalf("route delivery %d of the push: %v", delivery+2, err)
				}
			}
			want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
			if started := pushes.imports(); !slices.Equal(started, want) {
				t.Fatalf("the redelivery and a replay after it started imports %+v; want %+v: the redelivery's, once", started, want)
			}
			if got, want := readPushWrites(t, ctx, pool, envelope.SourceEventID), (pushWrites{due: true, unread: true, claimed: true}); got != want {
				t.Fatalf("after the redelivery the push left %+v; want %+v", got, want)
			}
		})
	}
}

// A push whose lost-close write the database refuses (the update that leaves #81's head row
// unread) is handed back with that refusal as its cause, before the importer is handed the push:
// its source is not marked, no claim is stored and no import starts. Its redelivery, once the
// database takes the write, hands the push over once, and a replay after that starts no second
// import.
//
// Fails at BASE, where a lost-close write that fails is logged at WARN and the push is handed over
// and acknowledged with no claim: the first assertion to fail is the count of imports the attempt
// whose lost-close write failed started (1, want 0).
func TestAPushWhoseLostCloseWriteFailsIsHandedBackBeforeItsHandOffAndItsRedeliveryHandsItOverOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedPushedSource(t, ctx, pool)
	pushHeads(t, ctx, pool)
	pushes := &markingPushes{}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := closingPushEnvelope(t)
	if _, err := pool.Exec(ctx, refuseLostCloseWrites); err != nil {
		t.Fatalf("make the database refuse the push's lost-close write: %v", err)
	}

	_, err := in.route(ctx, nil, &envelope)
	if started := pushes.imports(); len(started) != 0 {
		t.Fatalf("the hand-off whose lost-close write failed started %d imports; want none", len(started))
	}
	if !errors.Is(err, errPushNotHandedOver) || !strings.Contains(fmt.Sprint(err), "the test refuses the lost-close write") {
		t.Fatalf("the hand-off whose lost-close write failed answered %v; want %v with the database's refusal of that write as its cause, so the envelope is handed back",
			err, errPushNotHandedOver)
	}
	if handed := pushes.recorded(); len(handed) != 0 {
		t.Fatalf("the hand-off whose lost-close write failed handed the importer %+v; want nothing: the hand-off stops at that write", handed)
	}
	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{}) {
		t.Fatalf("the hand-off whose lost-close write failed left %+v; want nothing written: the source not due, #81 not left unread, and no claim", got)
	}

	if _, err := pool.Exec(ctx, `drop trigger refuse_lost_close_writes on pull_request_heads`); err != nil {
		t.Fatalf("let the database take the push's lost-close write: %v", err)
	}
	for delivery := range 2 {
		if _, err := in.route(ctx, nil, &envelope); err != nil {
			t.Fatalf("route delivery %d of the push: %v", delivery+2, err)
		}
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	if handed, started := pushes.recorded(), pushes.imports(); !slices.Equal(handed, want) || !slices.Equal(started, want) {
		t.Fatalf("the redelivery and a replay after it handed the importer %+v and started %+v; want %+v each: the redelivery's, once",
			handed, started, want)
	}
	if got, want := readPushWrites(t, ctx, pool, envelope.SourceEventID), (pushWrites{due: true, unread: true, claimed: true}); got != want {
		t.Fatalf("after the redelivery the push left %+v; want %+v", got, want)
	}
}

// A push whose claim the database refuses at its first delivery is handed back, not acknowledged.
// Its redelivery writes the claim and hands the push over, so the push is acknowledged with its
// claim stored and one import started, and the refused first delivery reached no mark.
//
// Fails at BASE, where a claim that could not be written is logged and the push acknowledged: the
// push is acknowledged with no claim of its delivery, and its claim's write was tried once.
func TestAPushWhoseClaimCannotBeWrittenIsHandedBackAndNotAcknowledgedUnclaimed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	seedPushedSource(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		create sequence push_claim_tries;
		create function refuse_first_push_claim() returns trigger language plpgsql as $$
		begin
			if nextval('push_claim_tries') = 1 then
				raise exception 'the test refuses the first claim of a push';
			end if;
			return new;
		end $$;
		create trigger refuse_first_push_claim before insert on applied_deliveries
			for each row when (new.effect = '`+effectPushHandOff+`') execute function refuse_first_push_claim();`); err != nil {
		t.Fatalf("make the database refuse the push's first claim: %v", err)
	}
	natsClient := intakeTestClient(t)
	pushes := &markingPushes{}
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.pushes = pushes
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	envelope := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
	if err := natsClient.Publish(envelope); err != nil {
		t.Fatalf("publish %s: %v", envelope.Topic, err)
	}
	waitFor(t, func() bool { return len(pushes.imports()) >= 1 }, func() string {
		return fmt.Sprintf("the push started imports %+v; want one", pushes.imports())
	})
	awaitAcknowledged(t, natsClient)
	got := readPushWrites(t, ctx, pool, envelope.SourceEventID)
	if !got.claimed {
		t.Fatalf("the push was acknowledged with no claim of its delivery (%+v); want the claim its redelivery wrote once the first delivery's write of it was refused: a push acknowledged unclaimed is handed over again at a replay", got)
	}
	var tries int64
	if err := pool.QueryRow(ctx, `select last_value from push_claim_tries`).Scan(&tries); err != nil {
		t.Fatalf("read how often the push's claim was written: %v", err)
	}
	if tries != 2 {
		t.Fatalf("the push's claim was written %d times; want 2: the first delivery's, refused, and its redelivery's", tries)
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	if handed, started := pushes.recorded(), pushes.imports(); !slices.Equal(handed, want) || !slices.Equal(started, want) {
		t.Fatalf("the importer was handed %+v and started %+v; want %+v each: the redelivery's hand-off alone, since the refused first delivery reached no mark",
			handed, started, want)
	}
	if !got.due {
		t.Fatalf("after the redelivery the push's source is not marked (%+v); want it due at the importer's next pass", got)
	}
}

// A push that a former holder of the delivery durable routes, after a later holder's advance moved
// its fence, writes nothing and starts no import: its hand-off transaction begins through the fence
// and is refused. The same delivery routed by the later holder hands the push over.
//
// Fails at BASE, where the importer's mark and the lost-close write go through the pool, unfenced,
// and the import starts before the fenced claim is refused: the former holder's push started an
// import.
func TestAPushHandOffOfAFormerHolderOfTheDurableWritesNothingAndStartsNoImport(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedPushedSource(t, ctx, pool)
	pushHeads(t, ctx, pool)
	pushes := &markingPushes{}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := closingPushEnvelope(t)
	hold := func() context.Context {
		t.Helper()
		fence, err := duty.AdvanceGeneration(ctx, pool, PushIntakeHold())
		if err != nil {
			t.Fatal(err)
		}
		handling, end := duty.WithFence(ctx, fence)
		t.Cleanup(end)
		return handling
	}
	former, successor := hold(), hold()

	_, err := in.route(former, nil, &envelope)
	if started := pushes.imports(); len(started) != 0 {
		t.Fatalf("the former holder's push started %d imports; want none", len(started))
	}
	if !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("the former holder's push answered %v; want %v", err, duty.ErrFenced)
	}
	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{}) {
		t.Fatalf("the former holder's push left %+v; want nothing written: the source not due, #81 not left unread, and no claim", got)
	}

	if _, err := in.route(successor, nil, &envelope); err != nil {
		t.Fatalf("control: the later holder's push: %v", err)
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	if started := pushes.imports(); !slices.Equal(started, want) {
		t.Fatalf("control: the later holder's push started imports %+v; want %+v", started, want)
	}
	if got, want := readPushWrites(t, ctx, pool, envelope.SourceEventID), (pushWrites{due: true, unread: true, claimed: true}); got != want {
		t.Fatalf("control: the later holder's push left %+v; want %+v", got, want)
	}
}
