package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

// markingPushes stands for the architecture importer (architecture.Importer.Pushed): it marks each
// enabled source of the push's repository and branch for the importer's next pass in the intake's
// transaction, as the importer does, and then records the hand-off; the start it answers records an
// import.
type markingPushes struct {
	onImport func()
	recordingPushes
}

func (m *markingPushes) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (func(), error) {
	if _, err := tx.Exec(ctx, `update architecture_sources set succeeded_at = null
		where enabled and lower(repo) = lower($1) and branch = $2`, repo, branch); err != nil {
		return nil, err
	}
	start, err := m.recordingPushes.Pushed(ctx, tx, repo, branch)
	if err != nil {
		return nil, err
	}
	return func() {
		if m.onImport != nil {
			m.onImport()
		}
		start()
	}, nil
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

// A refused source hand-off leaves the source current and starts no import.
// The head update commits independently and keeps its unread generation when the source is retried.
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
			unreadMark := func() int64 {
				var mark int64
				if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = 'acme/widgets' and number = 81`).Scan(&mark); err != nil {
					t.Fatalf("read the head's unread generation: %v", err)
				}
				return mark
			}
			before := unreadMark()
			pushes := &markingPushes{}
			in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
			envelope := closingPushEnvelope(t)
			if _, err := pool.Exec(ctx, row.refuse); err != nil {
				t.Fatalf("make the database refuse the push's claim: %v", err)
			}

			_, failures := in.route(ctx, nil, &envelope)
			if started := pushes.imports(); len(started) != 0 {
				t.Fatalf("the refused hand-off started %d imports; want none before the source claim and mark commit", len(started))
			}
			if err := joined(failures); !errors.Is(err, errPushNotHandedOver) {
				t.Fatalf("the hand-off whose transaction did not commit answered %v; want %v, so the envelope is handed back", err, errPushNotHandedOver)
			}
			if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{unread: true}) {
				t.Fatalf("the refused source hand-off left %+v; want the head unread, the source not due, and no source claim", got)
			}
			marked := unreadMark()
			if marked <= before {
				t.Fatalf("the first delivery left unread generation %d; want a new mark after %d", marked, before)
			}

			if _, err := pool.Exec(ctx, row.allow); err != nil {
				t.Fatalf("let the database take the push's claim: %v", err)
			}
			for delivery := range 2 {
				if _, failures := in.route(ctx, nil, &envelope); failures != nil {
					t.Fatalf("route delivery %d of the push: %v", delivery+2, joined(failures))
				}
				if got := unreadMark(); got != marked {
					t.Fatalf("delivery %d repeated the head update: unread generation %d, want it still at %d", delivery+2, got, marked)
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

// A push whose lost-close write the database refuses still hands its source over at its first
// delivery. The refused write is one of the push's failures, so the envelope goes back until the
// write commits, and its redeliveries write the lost-close mark without handing the push over
// again; a replay after that writes nothing and starts nothing.
func TestAPushWhoseLostCloseWriteFailsStillImportsOnItsFirstDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedPushedSource(t, ctx, pool)
	pushHeads(t, ctx, pool)
	logs := captureIntakeLogs(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	var reads atomic.Int64
	github := newAppClient(t, githubtest.Spec{
		Record: func(*http.Request) { reads.Add(1) },
		Handle: newFakeGitHub(t).mux.ServeHTTP,
	})
	pushes := &markingPushes{onImport: func() {
		_, _ = github.Installation(ctx, "acme", "widgets")
	}}
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), github, events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.pushes = pushes
	envelope := closingPushEnvelope(t)
	if _, err := pool.Exec(ctx, refuseLostCloseWrites); err != nil {
		t.Fatalf("make the database refuse every lost-close write: %v", err)
	}
	startIntake(t, in)
	awaitBoundDurable(t, client)

	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	handBacks := countHandBacks(t, ctx, pool, in, func(attempt int32) {
		if handed, started := pushes.recorded(), pushes.imports(); !slices.Equal(handed, want) || !slices.Equal(started, want) {
			t.Errorf("at hand-back %d, with the lost-close write refused, the push handed over %+v and started %+v; want %+v each: the first delivery's alone",
				attempt, handed, started, want)
		}
		if attempt == 2 {
			if _, err := pool.Exec(ctx, `drop trigger refuse_lost_close_writes on pull_request_heads;
				update architecture_sources set succeeded_at = now() where project_key = 'ARCH'`); err != nil {
				t.Errorf("allow the head update and record the source import as complete: %v", err)
			}
		}
	})
	if err := client.Publish(envelope); err != nil {
		t.Fatalf("publish push: %v", err)
	}
	awaitAcknowledged(t, client)
	if got := handBacks.Load(); got != 2 {
		t.Fatalf("the push was handed back %d times; want 2: at each delivery whose lost-close write was refused, and not once that write commits", got)
	}
	if !strings.Contains(fmt.Sprint(logs()), "the test refuses the lost-close write") {
		t.Errorf("the lost-close refusal was not reported: %v", logs())
	}
	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{unread: true, claimed: true}) {
		t.Fatalf("the acknowledged push left %+v; want the head unread, the source claim stored, and the source current", got)
	}
	var marked int64
	if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = 'acme/widgets' and number = 81`).Scan(&marked); err != nil {
		t.Fatalf("read the head's unread generation: %v", err)
	}

	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode push for replay: %v", err)
	}
	if _, err := client.JS().Publish(envelope.Topic, raw); err != nil {
		t.Fatalf("replay push: %v", err)
	}
	awaitAcknowledged(t, client)
	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{unread: true, claimed: true}) {
		t.Fatalf("after replay the push left %+v; want its receipt, the head unread, and the source still current", got)
	}
	var replayed int64
	if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = 'acme/widgets' and number = 81`).Scan(&replayed); err != nil {
		t.Fatalf("read the head's unread generation: %v", err)
	}
	if replayed != marked {
		t.Fatalf("the replay repeated the lost-close write: unread generation %d, want it still at %d", replayed, marked)
	}
	if handed, started := pushes.recorded(), pushes.imports(); !slices.Equal(handed, want) || !slices.Equal(started, want) {
		t.Fatalf("the initial delivery and its redeliveries and replay handed over %+v and started %+v; want %+v each", handed, started, want)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("after replay the push made %d GitHub requests; want the first import's one request", got)
	}
}

func TestAPushWhoseHeadExhaustsItsBudgetStillHandsOffItsSource(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedPushedSource(t, ctx, pool)
	pushHeads(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 1)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	tuning.messageTimeout = 3 * time.Second
	pushes := &markingPushes{}
	client := intakeTestClient(t)
	in := newIntake(tuning, client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.pushes = pushes
	startIntake(t, in)
	awaitBoundDurable(t, client)

	locker, pid := oneConnectionPool(t, pool)
	lock, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(ctx, `select number from pull_request_heads
		where repo = 'acme/widgets' and number = 81 for update`); err != nil {
		t.Fatal(err)
	}
	envelope := closingPushEnvelope(t)
	if err := client.Publish(envelope); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		var blocked bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where $1 = any(pg_blocking_pids(pid)) and query like '%update pull_request_heads%')`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	}, func() string { return "the push's lost-close update never waited on the held head row" })
	awaitAcknowledged(t, client)

	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{due: true, claimed: true}) {
		t.Fatalf("after the head exhausted its deadline, the acknowledged push left %+v; want the source due, its receipt stored, and the head still checked", got)
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	if got := pushes.imports(); !slices.Equal(got, want) {
		t.Fatalf("the timed-out head write left the push with imports %+v; want %+v", got, want)
	}
	if delivered := deliveryConsumerInfo(t, client).Delivered.Consumer; delivered != 1 {
		t.Fatalf("the push took %d deliveries; want one", delivered)
	}
	var kept int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes where delivery_guid = $1 and kind = 'push'`,
		envelope.SourceEventID).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("the push whose lost-close write timed out at its last delivery is kept %d times (%v); want once, for the reconcile", kept, err)
	}
}

// A push with no delivery ID claims neither effect. Its refused lost-close write is one of its
// failures, so it is handed back, and its source is still handed over.
func TestAnUnkeyedPushWhoseLostCloseWriteFailsStillImportsAndIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedPushedSource(t, ctx, pool)
	pushHeads(t, ctx, pool)
	pushes := &markingPushes{}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := closingPushEnvelope(t)
	envelope.SourceEventID = ""
	if _, err := pool.Exec(ctx, refuseLostCloseWrites); err != nil {
		t.Fatalf("make the database refuse the lost-close write: %v", err)
	}

	_, failures := in.route(ctx, nil, &envelope)
	if len(failures) != 1 || failures[0].part != partPush || !strings.Contains(failures[0].err.Error(), "the test refuses the lost-close write") {
		t.Fatalf("an unkeyed push with a refused lost-close update answered %v; want the push's refused lost-close write, so it is handed back", joined(failures))
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	if got := pushes.imports(); !slices.Equal(got, want) {
		t.Fatalf("the unkeyed push started imports %+v; want %+v", got, want)
	}
	if got := readPushWrites(t, ctx, pool, ""); got != (pushWrites{due: true}) {
		t.Fatalf("the unkeyed push left %+v; want only the source due", got)
	}
}

// A push whose hand-off receipt is stored, from an earlier delivery whose lost-close write failed,
// is not handed over again; its lost-close write, which claims its own effect, is written.
func TestAPushWithAHandOffReceiptIsNotHandedOverAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedPushedSource(t, ctx, pool)
	pushHeads(t, ctx, pool)
	pushes := &markingPushes{}
	in := &Intake{pool: pool, github: noGitHubRequests(t), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := closingPushEnvelope(t)
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ($1, 'push_hand_off')`, envelope.SourceEventID); err != nil {
		t.Fatalf("store the receipt of the earlier hand-off: %v", err)
	}
	if _, failures := in.route(ctx, nil, &envelope); failures != nil {
		t.Fatalf("redeliver a push with a hand-off receipt: %v", joined(failures))
	}
	if got := pushes.recorded(); len(got) != 0 {
		t.Fatalf("the receipt allowed another hand-off of %+v", got)
	}
	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{unread: true, claimed: true}) {
		t.Fatalf("the redelivery left %+v; want the receipt and the head left unread by the lost-close write, and the source not due", got)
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

	_, failures := in.route(former, nil, &envelope)
	if started := pushes.imports(); len(started) != 0 {
		t.Fatalf("the former holder's push started %d imports; want none", len(started))
	}
	if err := joined(failures); !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("the former holder's push answered %v; want %v", err, duty.ErrFenced)
	}
	if got := readPushWrites(t, ctx, pool, envelope.SourceEventID); got != (pushWrites{}) {
		t.Fatalf("the former holder's push left %+v; want nothing written: the source not due, #81 not left unread, and no claim", got)
	}

	if _, failures := in.route(successor, nil, &envelope); failures != nil {
		t.Fatalf("control: the later holder's push: %v", joined(failures))
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}}
	if started := pushes.imports(); !slices.Equal(started, want) {
		t.Fatalf("control: the later holder's push started imports %+v; want %+v", started, want)
	}
	if got, want := readPushWrites(t, ctx, pool, envelope.SourceEventID), (pushWrites{due: true, unread: true, claimed: true}); got != want {
		t.Fatalf("control: the later holder's push left %+v; want %+v", got, want)
	}
}
