//go:build testhooks

package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// TestAnOldPublisherHoldingPastAClaimLapseSharesTheNewRelaysKey models an old sweep with the
// current OwedMentionAttemptSQL predicate; it does not execute an old binary or freeze the old
// predicate. A real duty.Hold renews on the test database's clock, and a real new outbox stands by.
// Envoy's endpoints are a stand-in. The old sweep's send goes to real JetStream with the message ID of
// the listener's keyed send, and the new relay's through Dispatch's own publisher. JetStream decides
// whether a second copy is stored.
//
// The old sweep sends after the claim lapses and dies before recording its answer. Once that claim
// lapses too, the new holder retries the intent. The key-mismatch control changes only the intent's
// key after the old send and requires the same one-copy oracle to reject the resulting two copies.
// The unclaimed-write control exercises the old selection inside a rolled-back transaction.
func TestAnOldPublisherHoldingPastAClaimLapseSharesTheNewRelaysKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		wrongNewKey bool
	}{
		{name: "control different key stores two copies", wrongNewKey: true},
		{name: "same key stores one copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldHoldCompatibility(t, tc.wrongNewKey)
		})
	}
}

func oldHoldCompatibility(t *testing.T, wrongNewKey bool) {
	t.Helper()
	ctx := context.Background()
	const session = "s-old-hold"
	const target = "session:" + session
	const body = "A new build's mention while an old publisher holds the outbox."

	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	reader := testnats.Connect(t, url)
	t.Cleanup(reader.Close)
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	sends, err := envoybus.ConnectPublisher("dispatch-session-sends", []string{url}, func(string) (string, bool) { return "", false },
		natsgrant.DispatchPublisherReplyPrefix("example-dispatch"), envoybus.PublisherClocks{})
	if err != nil {
		t.Fatalf("connect the publisher of sends: %v", err)
	}
	t.Cleanup(sends.Close)

	base := storetest.Open(t)
	// now() in the reopened store follows this clock. Table defaults were bound to Postgres's
	// built-in now() at migration time, so align this attempt's created_at below with its claim.
	var start time.Time
	if err := base.Pool.QueryRow(ctx, `select pg_catalog.now() + interval '5 minutes'`).Scan(&start); err != nil {
		t.Fatalf("read the test clock's start: %v", err)
	}
	holdClock := clocktest.New(start)
	database, moveClock := databaseMoment(t, base, holdClock)
	broker := events.NewBroker()
	seedIssue(t, database, relayIssue, nil)
	handler, background := relayAPI(t, database, broker, listener.URL, func(input *api.DepsInput) {
		input.EnvoyDirectory = func(client *dispatchenvoy.Client) dispatchenvoy.Directory {
			return dispatchenvoy.NewDirect(client, listener.Sessions(nil), oldHoldStream{Publisher: sends, listener: listener, session: session})
		}
	})
	rig := &relayRig{database: database, broker: broker, handler: handler, relay: background.RelayIntent, listener: listener}
	rig.requireRelay(t)

	oldID := uuid.New()
	options := publisherHoldOptions
	options.Clock = holdClock
	oldHold, err := duty.TryHold(ctx, database.Pool, publisherHold, oldID, options)
	if err != nil || oldHold == nil {
		t.Fatalf("the old publisher takes the hold: hold=%v error=%v", oldHold, err)
	}
	t.Cleanup(func() {
		if err := oldHold.Release(context.Background()); err != nil {
			t.Errorf("release the model old publisher's hold: %v", err)
		}
	})

	publisher, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the new publisher: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, publisher) })
	deps := rig.deps(t)
	deps.Publisher = publisher
	newOutbox := New(deps)
	newOutbox.clock = clocktest.New(time.Time{})
	waits := standbyWaits(t, newOutbox)
	standbyListening := newOutbox.afterListening
	atRest := restReading(t, newOutbox)
	restListening := newOutbox.afterListening
	newOutbox.afterListening = func() {
		standbyListening()
		restListening()
	}
	t.Cleanup(runOn(t, newOutbox))
	waitFor(t, "the new publisher to stand by behind the old hold", func() bool { return waits() > 0 })

	comment := rig.mention(t, body, nil, target)
	intent := requireCommittedIntents(t, database, comment, 1)[0]
	// This literal is the old sender's <comment>:<target>:<mention mode> key, not a value
	// obtained from the new intent or the new sender's key builder.
	oldKey := comment + ":" + target + ":steer"
	if intent.DedupeID != oldKey {
		t.Fatalf("new intent key %q, old sender's key %q", intent.DedupeID, oldKey)
	}
	tag, err := database.Pool.Exec(ctx, `
		update comment_deliveries set created_at = now()
		where comment_id = $1 and target = $2 and attempt = 1
	`, comment, target)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("align the attempt's creation with the test database clock: %v (%d rows)", err, tag.RowsAffected())
	}
	requireOldSweepUnclaimedControl(t, database, comment, target)
	if sends := listener.allSends(); len(sends) != 0 {
		t.Fatalf("the new write sent before the old hold was released: %v", sends)
	}

	advanceOldHoldPastLapse(t, holdClock, moveClock, oldHold)
	if got := holdingProcess(t, database); got != oldID || newOutbox.Publishing() {
		t.Fatalf("after a claim lapse the holder is %s and new publisher active=%v, want old holder %s alone", got, newOutbox.Publishing(), oldID)
	}
	if !oldSweepOwesMention(t, database.Pool, comment, target) {
		t.Fatal("the old sweep did not find the new attempt owed after its claim and creation aged past a minute")
	}
	// The base's sweep reads the owed predicate and its bound send takes a free attempt's claim.
	// This models those two steps, then the sender stops after the send and before settle.
	tag, err = database.Pool.Exec(ctx, `
		update comment_deliveries d set claimed_at = now()
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1 and d.state = 'pending'
		  and `+model.OwedMentionAttemptSQL("d"), comment, target)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the model old sweep claims its owed attempt: %v (%d rows)", err, tag.RowsAffected())
	}
	oldHoldSend(t, listener, js, session, body, oldKey)
	if sends := listener.sendsUnder(oldKey); len(sends) != 1 || sends[0].answered != sendStored {
		t.Fatalf("the old sender's send = %v, want one stored send", sends)
	}
	if wrongNewKey {
		tag, err = database.Pool.Exec(ctx, `update delivery_intents set dedupe_id = $2 where id = $1`, intent.ID, oldKey+":wrong")
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change the new key for the negative control: %v (%d rows)", err, tag.RowsAffected())
		}
	}

	// The old sender did not settle. It was a separate old server's sweep from the publisher
	// holding the lease. Its claim lapses while that old publisher continues to renew the hold.
	advanceOldHoldPastLapse(t, holdClock, moveClock, oldHold)
	if got := holdingProcess(t, database); got != oldID || newOutbox.Publishing() {
		t.Fatalf("the old holder changed before release: holder=%s new publishing=%v", got, newOutbox.Publishing())
	}
	if err := oldHold.Release(ctx); err != nil {
		t.Fatalf("release the old publisher's hold: %v", err)
	}
	settled := awaitIntentSettled(t, database, intent.ID)
	if settled.State != model.IntentSent {
		t.Fatalf("new relay settled the intent as %+v, want sent", settled)
	}
	event := eventOfPost(t, database, "comment.created", comment)
	waitFor(t, "the new publisher to record the comment's event", func() bool { return publishedAt(t, database, event) != nil })
	atRest("the new publisher to rest after the comment")
	if got := holdingProcess(t, database); got != newOutbox.instance {
		t.Fatalf("publisher hold names %s after release, want new publisher %s", got, newOutbox.instance)
	}
	attempt := commentAttempt(t, database, comment, target, 1)
	if attempt.state != model.DeliveryStateSent || attempt.duplicate != !wrongNewKey {
		t.Fatalf("attempt 1 reads %s (error %v), duplicate=%v; want sent, duplicate=%v",
			attempt.state, attempt.failure, attempt.duplicate, !wrongNewKey)
	}
	if receipts := commentReceipts(t, database, comment, target, 1); receipts != 1 {
		t.Fatalf("the attempt has %d receipts, want one", receipts)
	}

	taken := listener.allSends()
	newSubject, err := native.DispatchAgentSubject("TT", session)
	if err != nil {
		t.Fatalf("name Dispatch's subject of %s: %v", session, err)
	}
	ids := slices.Concat(storedMsgIDs(t, reader, contracts.LegacyAgentSubject(session)), storedMsgIDs(t, reader, newSubject))
	proof := oldHoldOneCopy(taken, ids, session, oldKey)
	if !wrongNewKey && proof != nil {
		t.Fatal(proof)
	}
	if wrongNewKey {
		wrong := oldKey + ":wrong"
		if proof == nil {
			t.Fatal("the one-copy oracle accepted the different-key control")
		}
		wantIDs := []string{
			envoybustest.ForwardMsgID(contracts.AgentSendDedupeKey(session, oldKey), contracts.LegacyAgentSubject(session)),
			envoybustest.ForwardMsgID(contracts.AgentSendDedupeKey(session, wrong), contracts.LegacyAgentSubject(session)),
		}
		if len(taken) != 2 || taken[0].key != oldKey || taken[0].answered != sendStored ||
			taken[1].key != wrong || taken[1].answered != sendStored || !slices.Equal(ids, wantIDs) {
			t.Fatalf("different-key control: sends=%v, stored IDs=%v, want both sends stored under %v", taken, ids, wantIDs)
		}
		t.Logf("different-key control rejected: %v", proof)
	}
}

func advanceOldHoldPastLapse(t *testing.T, clock *clocktest.Fake, move func(time.Time), hold *duty.Hold) {
	t.Helper()
	start := clock.Now()
	for clock.Now().Sub(start) <= model.DeliveryClaimLapse {
		advanceRenewal(t, clock, move, hold, func() {})
	}
}

type oldHoldQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func oldSweepOwesMention(t *testing.T, db oldHoldQueryer, comment, target string) bool {
	t.Helper()
	var owed bool
	if err := db.QueryRow(context.Background(), `
		select exists (select 1 from comment_deliveries d
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1 and d.state = 'pending'
		  and `+model.OwedMentionAttemptSQL("d")+`)`, comment, target).Scan(&owed); err != nil {
		t.Fatalf("read the base sweep's owed predicate: %v", err)
	}
	return owed
}

func requireOldSweepUnclaimedControl(t *testing.T, database *store.Store, comment, target string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unclaimed-write control: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		update comment_deliveries set created_at = now() - interval '2 minutes'
		where comment_id = $1 and target = $2 and attempt = 1
	`, comment, target); err != nil {
		t.Fatalf("age the control attempt without ageing its claim: %v", err)
	}
	if oldSweepOwesMention(t, tx, comment, target) {
		t.Fatal("the old sweep takes the aged attempt despite the write's live claim")
	}
	if _, err := tx.Exec(ctx, `
		update comment_deliveries set claimed_at = null
		where comment_id = $1 and target = $2 and attempt = 1
	`, comment, target); err != nil {
		t.Fatalf("remove the control attempt's claim: %v", err)
	}
	if !oldSweepOwesMention(t, tx, comment, target) {
		t.Fatal("the unclaimed-write control was not selected by the old sweep")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the unclaimed-write control: %v", err)
	}
}

// oldHoldSend stores the old sender's message as the listener's keyed send stored it.
func oldHoldSend(t *testing.T, listener *standInListener, js natsgo.JetStreamContext, session, body, key string) {
	t.Helper()
	item := contracts.AgentSendEnvelope(session, key, contracts.Message{Source: "dispatch", Text: body})
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the model old sender's message: %v", err)
	}
	ack, err := js.Publish(item.Topic, data, natsgo.MsgId(envoybustest.ForwardMsgID(item.DedupeKey, item.Topic)), natsgo.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("store the model old sender's message: %v", err)
	}
	listener.recordStored(session, key, ack.Duplicate)
}

// oldHoldStream is Dispatch's publisher of sends on the real stream, which alone says what is a repeat.
type oldHoldStream struct {
	*envoybus.Publisher
	listener *standInListener
	session  string
}

func (s oldHoldStream) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, id string) (envoybus.StoredAck, error) {
	ack, err := s.Publisher.PublishStoredAck(ctx, subject, item, id)
	if err == nil {
		s.listener.recordStored(s.session, strings.TrimPrefix(item.DedupeKey, contracts.AgentSendDedupeKey(s.session, "")), ack.Duplicate)
	}
	return ack, err
}

func (l *standInListener) recordStored(session, key string, duplicate bool) {
	answer := sendStored
	if duplicate {
		answer = sendDuplicate
	}
	l.record(standInSend{session: session, key: key, answered: answer})
}

func oldHoldOneCopy(sends []standInSend, ids []string, session, oldKey string) error {
	wantID := envoybustest.ForwardMsgID(contracts.AgentSendDedupeKey(session, oldKey), contracts.LegacyAgentSubject(session))
	if len(sends) != 2 || sends[0].session != session || sends[1].session != session ||
		sends[0].key != oldKey || sends[1].key != oldKey ||
		sends[0].answered != sendStored || sends[1].answered != sendDuplicate ||
		!slices.Equal(ids, []string{wantID}) {
		return fmt.Errorf("sends=%v, stored IDs=%v; want two sends under %q, stored then duplicate, and one stored ID %q", sends, ids, oldKey, wantID)
	}
	return nil
}
