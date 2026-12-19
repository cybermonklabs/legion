package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A size refusal belongs to the physical publish, not to its caller's remaining time. A diagnostic
// cache left too small or too large must not decide whether an envelope fits, under a live,
// cancelled or expired context. The server's actual limit and every consumer-visible result stay
// real; only the diagnostic snapshot is set to the stale values.
//
// Every row publishes through a keep path (PublishStoredAckKeptFor, PublishAckWithinKeptFor), which
// with no keep (Keep{}) is PublishStoredAck or PublishAckWithin. NATS counts the keep headers a
// positive keep writes (Keep.header) against the limit as it counts the Nats-Msg-Id, so an envelope
// that fits beside its other headers is refused with the keep headers beside it; the at-limit rows
// store the same envelope with no keep, with its Nats-Msg-Id and no keep header. Each refusal names
// the data with every header against the server's limit.
func TestEnvelopePayloadRefusalUsesThePhysicalLimitBeforeCancellation(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	limit := conn.MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	// Keep a delayed initial callback from refreshing a row's diagnostic snapshot. No connection
	// event is needed by these publishes on an already-connected transport.
	client.connFlagMu.Lock()
	defer client.connFlagMu.Unlock()
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	received, err := observer.SubscribeSync("notifications.>")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	transports := []struct {
		name, topic, subject    string
		stored, explicit, msgID bool
	}{
		{
			name: "automatic-stored", topic: "notifications.team.physical-payload", subject: "notifications.team.physical-payload",
			stored: true, msgID: true,
		},
		{
			name: "explicit-stored", topic: contracts.RoleTopicPrefix + "physical-payload", subject: contracts.LegacyAgentSubject("ses_physical_payload"),
			stored: true, explicit: true, msgID: true,
		},
		{
			name: "stored-without-id", topic: contracts.RoleTopicPrefix + "physical-payload", subject: contracts.LegacyAgentSubject("ses_payload_without_id"),
			stored: true, explicit: true,
		},
		{
			name: "core", topic: "notifications.lxspec.physical-payload", subject: "notifications.lxspec.physical-payload",
		},
	}

	var stored uint64
	for _, change := range []struct {
		name  string
		limit int64
	}{
		{"diagnostic-too-small", limit / 2},
		{"diagnostic-too-large", limit * 2},
	} {
		client.maxPayload.Store(change.limit)
		for _, transport := range transports {
			if got := client.UsesCoreTransport(transport.subject); got == transport.stored {
				t.Fatalf("UsesCoreTransport(%q) = %t, want %t", transport.subject, got, !transport.stored)
			}
			for _, state := range []string{"live", "cancelled", "expired"} {
				for _, size := range []string{"at-limit", "data-over-limit", "headers-over-limit", "keep-headers-over-limit"} {
					// Core NATS writes no keep header (publishAckOn), so only a stored transport has a keep row.
					if (size == "headers-over-limit" && !transport.msgID) || (size == "keep-headers-over-limit" && !transport.stored) {
						continue
					}
					t.Run(change.name+"/"+transport.name+"/"+state+"/"+size, func(t *testing.T) {
						key := change.name + "." + transport.name + "." + state + "." + size
						item := contracts.Envelope{
							EventID: key, Source: "github", SourceEventID: key,
							Topic: transport.topic, DedupeKey: "github." + key,
							IssuedAt: 1, PayloadSummary: "physical payload", TraceID: key,
						}
						msgID := ""
						// What the publish's headers add to its data: the Nats-Msg-Id's, and a keep row's keep headers.
						headerBytes := 0
						if transport.msgID {
							msgID = ForwardMsgID(item.DedupeKey, transport.subject)
							header := nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{msgID}}}
							headerBytes = header.Size()
						}
						dataSize := int(limit) - headerBytes
						var keep Keep
						switch size {
						case "data-over-limit":
							dataSize = int(limit) + 1
						case "headers-over-limit":
							dataSize++
							if headerBytes <= 0 || int64(dataSize) > limit {
								t.Fatalf("header-only overflow has data %d and headers %d against %d", dataSize, headerBytes, limit)
							}
						case "keep-headers-over-limit":
							// The data is the at-limit row's, which fits with no keep.
							keep = KeepFor(3*time.Hour, item.DedupeKey)
							header := keep.header()
							if msgID != "" {
								header.Set(nats.MsgIdHdr, msgID)
							}
							headerBytes = (&nats.Msg{Header: header}).Size()
							if int64(dataSize+headerBytes) <= limit {
								t.Fatalf("the keep headers leave the envelope at %d bytes against %d", dataSize+headerBytes, limit)
							}
						}
						data := sizeEnvelopeJSON(t, &item, dataSize)
						ctx, cancel := context.WithCancel(testwait.Context(t))
						var ended error
						switch state {
						case "cancelled":
							cancel()
							ended = context.Canceled
						case "expired":
							cancel()
							ctx, cancel = context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
							ended = context.DeadlineExceeded
						}
						defer cancel()
						var ack StoredAck
						if transport.explicit {
							ack, err = client.PublishStoredAckKeptFor(ctx, transport.subject, item, msgID, keep)
						} else {
							ack, err = client.PublishAckWithinKeptFor(ctx, item, keep)
						}
						sent := size == "at-limit" && ended == nil
						switch {
						case size != "at-limit":
							if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
								t.Fatalf("publish = %v, want ErrTooLarge and ErrRefused", err)
							}
							if ended != nil && errors.Is(err, ended) {
								t.Fatalf("size refusal wraps %v, want the size verdict alone: %v", ended, err)
							}
							if want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", len(data)+headerBytes, limit); !strings.Contains(err.Error(), want) {
								t.Fatalf("size refusal = %v, want it to name %q, the data with every header against the server's limit", err, want)
							}
						case ended != nil:
							if !errors.Is(err, ended) || errors.Is(err, ErrRefused) {
								t.Fatalf("fitting publish = %v, want %v without a size refusal", err, ended)
							}
							if !transport.stored && !errors.Is(err, ErrWindowEndedBeforePublish) {
								t.Fatalf("fitting core publish = %v, want ErrWindowEndedBeforePublish", err)
							}
						case err != nil:
							t.Fatalf("publish exactly at the physical limit: %v", err)
						}
						if errors.Is(err, ErrUnacknowledged) {
							t.Fatalf("publish = %v, but no unanswered send was made", err)
						}
						if !sent && ack != (StoredAck{}) {
							t.Fatalf("refused publish acknowledged %+v, want no acknowledgement", ack)
						}

						// A later marker on the same connection orders every attempted send before
						// the read. No quiet period stands in for evidence that nothing was sent.
						marker := []byte("marker:" + key)
						if transport.stored {
							if sent {
								stored++
								if ack.Sequence != stored || ack.Duplicate || ack.Resent {
									t.Fatalf("fitting publish acknowledgement = %+v, want new sequence %d", ack, stored)
								}
							}
							markerAck, err := client.JS().Publish(transport.subject, marker, nats.Context(testwait.Context(t)))
							if err != nil {
								t.Fatalf("store the ordered marker: %v", err)
							}
							stored++
							if markerAck.Sequence != stored {
								t.Fatalf("marker stored at %d, want %d; a refused publish reached the stream", markerAck.Sequence, stored)
							}
						} else {
							if err := conn.Publish(transport.subject, marker); err != nil {
								t.Fatalf("publish the ordered marker: %v", err)
							}
							if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
								t.Fatalf("flush the ordered marker: %v", err)
							}
						}
						if sent {
							message, err := received.NextMsgWithContext(testwait.Context(t))
							if err != nil {
								t.Fatalf("receive the fitting publish: %v", err)
							}
							if message.Subject != transport.subject || !bytes.Equal(message.Data, data) ||
								message.Header.Get(nats.MsgIdHdr) != msgID || message.Header.Get(KeptKeepForHeader) != "" {
								t.Fatalf("fitting publish changed its subject, envelope or message id, or carries a keep: subject %q, data %d bytes, message id %q, keep %q",
									message.Subject, len(message.Data), message.Header.Get(nats.MsgIdHdr), message.Header.Get(KeptKeepForHeader))
							}
						}
						message, err := received.NextMsgWithContext(testwait.Context(t))
						if err != nil {
							t.Fatalf("receive the ordered marker: %v", err)
						}
						if message.Subject != transport.subject || !bytes.Equal(message.Data, marker) {
							t.Fatalf("received %d bytes on %s before the marker; a refused publish was sent", len(message.Data), message.Subject)
						}
					})
				}
			}
		}
	}
	info, err := client.JS().StreamInfo(Stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream after every marker: %v", err)
	}
	if info.State.Msgs != stored {
		t.Fatalf("stream holds %d messages, want the %d acknowledged envelopes and markers", info.State.Msgs, stored)
	}
}

// sizeEnvelopeJSON fills only an ASCII payload, so the requested JSON length is exact and does
// not depend on escaping. It measures with a one-byte payload, so the payload field's own JSON
// key and quotes are counted. The production publish still serializes the envelope itself.
func sizeEnvelopeJSON(t *testing.T, item *contracts.Envelope, size int) []byte {
	t.Helper()
	item.Payload = "p"
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal the envelope before padding: %v", err)
	}
	if len(data) > size {
		t.Fatalf("envelope with a one-byte payload has %d bytes, past the requested %d", len(data), size)
	}
	item.Payload = strings.Repeat("p", size-len(data)+1)
	data, err = json.Marshal(item)
	if err != nil || len(data) != size {
		t.Fatalf("padded envelope has %d bytes, want %d: %v", len(data), size, err)
	}
	return data
}

// Only an answered read of the connection's advertised limit refuses an envelope
// (checkEnvelopePayload). While a write holds nats.go's connection lock, that read under an ended
// ctx gives up at its floor (readWithin), and the check refuses nothing, leaving the send's own
// error to the caller. The row calls the check itself: a publish first reads the connection's
// status within the same ctx (ensureConnWithContext), and a held lock ends that read as a
// reconnect wait before the check runs. The control: once the lock is free, the same envelope
// under the same ended ctx is refused as too large.
func TestAnUnansweredEnvelopeLimitReadRefusesNothing(t *testing.T) {
	// Not parallel: the held check has a wall-clock bound, heldBound and heldMargin.
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	conn := testnats.Connect(t, hold.URL())
	t.Cleanup(conn.Close)
	limit := conn.MaxPayload()
	msg := &nats.Msg{Subject: "notifications.team.unanswered-payload-limit", Data: make([]byte, limit+1)}
	past, cancel := context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
	defer cancel()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	held := testnats.AnswersWithin(t, heldBound+heldMargin, "the payload check under a held lock", func() error {
		return checkEnvelopePayload(past, conn, msg)
	})[0]
	testnats.RequireLockHeld(t, conn)
	release()
	if held != nil {
		t.Fatalf("payload check without an answered limit read = %v, want no refusal", held)
	}
	if err := checkEnvelopePayload(past, conn, msg); !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
		t.Fatalf("control: payload check once the lock is free = %v, want ErrTooLarge", err)
	}
}

// nats.go marks a reconnected connection connected before its callback goroutine reports the
// reconnect, and that report waits behind every callback queued before it. Until it runs, the
// connected flag the client's events keep (ConnectedConn) reads down. An oversized stored publish
// whose ctx has ended is refused as too large on that connection (ErrTooLarge, which the listener
// answers 413), not answered with the ended ctx's error (503): the size check reads the connection
// the publish connected over. A disconnect hook holds nats.go's callbacks once the drop's report
// has cleared the flag, so the reconnect's report waits; every step waits for an event.
//
// The controls: nats.go reads the connection connected, with the reconnect counted, while the flag
// reads down; a fitting envelope under the same ended ctx answers that ctx's error without a
// refusal; and once the hook lets go, a marker is the stream's first message, so neither publish
// was stored.
func TestAnOversizedStoredPublishIsRefusedWhileTheConnectedFlagLags(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	limit := conn.MaxPayload()
	before := conn.Stats().Reconnects
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	// Runs before the client closes, whose close is reported on the callback goroutine the hook holds.
	t.Cleanup(open)
	client.AddDisconnectHook(func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	})
	hold.Cut()
	hold.Restore()
	testwait.Receive(t, "control: the disconnect hook to hold nats.go's callbacks once the drop was reported", entered)
	waitForReconnect(t, conn, before)
	if client.Connected() {
		t.Fatal("control: the connected flag read up while the disconnect hook held the reconnect's report")
	}

	const topic = "notifications.team.connected-flag-lags"
	envelope := func(key, payload string) contracts.Envelope {
		return contracts.Envelope{
			EventID: key, Source: "github", SourceEventID: key,
			Topic: topic, DedupeKey: "github." + key, IssuedAt: 1, Payload: payload,
		}
	}
	past, cancel := context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
	defer cancel()
	ack, err := client.PublishAckWithin(past, envelope("oversized", strings.Repeat("p", int(limit)+1)))
	if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrUnacknowledged) || ack != (StoredAck{}) {
		t.Errorf("oversized publish under an ended ctx while the flag lags = %+v, %v; want ErrTooLarge alone", ack, err)
	}
	ack, err = client.PublishAckWithin(past, envelope("fitting", "fits"))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRefused) || errors.Is(err, ErrUnacknowledged) || ack != (StoredAck{}) {
		t.Errorf("control: fitting publish under the same ended ctx = %+v, %v; want its deadline without a refusal", ack, err)
	}
	if client.Connected() {
		t.Fatal("control: the connected flag read up before the disconnect hook let go, so the publishes did not meet a lagging flag")
	}

	open()
	marker, err := client.JS().Publish(topic, []byte("marker"), nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the ordered marker: %v", err)
	}
	if marker.Sequence != 1 {
		t.Fatalf("marker stored at %d, want the stream's first message; a publish under the ended ctx was stored", marker.Sequence)
	}
}

// A raw stored publish weighs its message, the data with every header it carries, against the max
// payload its connection advertises before its send (publishStoredRaw, checkEnvelopePayload). The
// Nats-Msg-Id a msgID gives PublishRetained is one of those headers, so data that fits the limit
// alone, pushed past it by the header, is refused and named with the header, as the listener's 413
// answer carries it.
func TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	limit := client.Connection().MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	const subject, msgID = "notifications.legion.infra.agents.ses_retained_payload", "handoff.retained-payload"
	headerBytes := (&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{msgID}}}).Size()
	data := make([]byte, int(limit)-headerBytes+1)
	if headerBytes <= 0 || int64(len(data)) > limit {
		t.Fatalf("header-only overflow has data %d and headers %d against %d", len(data), headerBytes, limit)
	}
	ack, err := client.PublishRetained(testwait.Context(t), subject, data, msgID)
	want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", len(data)+headerBytes, limit)
	if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), want) || ack != (StoredAck{}) {
		t.Fatalf("PublishRetained of %d bytes under a %d-byte Nats-Msg-Id header = %+v, %v; want ErrTooLarge naming %q, the data with its header",
			len(data), headerBytes, ack, err, want)
	}
}

// A forward (StartRequestStoredWithin) of an envelope past the max payload its connection
// advertises is refused ErrTooLarge, naming the data with its Nats-Msg-Id header against the
// server's limit, whatever is left of its window, and the stream holds no copy of it: in a live
// window bounded by the shared give-up, and in one already spent, which the forward's confirmation
// would otherwise answer first (publishConfirmed). An envelope at the limit in the live window is
// forwarded and stored, so the read of the stream that finds no copy of a refused one is a read
// that finds a copy where there is one. Under the spent window the read of the limit answers only
// within readWithin's floor, which the row raises to the shared give-up (readFloor), so however
// slowly a loaded machine answers that read it is answered, and the row reads the case it is for
// and not the machine's speed: a read that never answers ends at the give-up, refuses nothing, and
// fails the row at its ErrTooLarge assertion.
//
// The refusal comes before anything is subscribed, so the refused forwards leave the connection's
// subscriptions as they were, read from the client (NumSubscriptions) and from the server, which
// lists no inbox of the connection it did not list before them: a check moved after the inbox's
// subscribe that returns without ending it fails the row. Those reads come once both rows are
// refused, and report with Errorf, since a forward nats.go refuses after its subscribe ends the
// inbox on a goroutine of its own (endReplies): a read in the live row could see that inbox and
// stop the row before the spent row's refusal is read.
func TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow(t *testing.T) {
	// Not parallel: it changes readFloor, which every readWithin in the process reads.
	raiseReadFloorToTheGiveUp(t)
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	limit := client.Connection().MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	// sized is an envelope on sessionID's agent subject whose forward, its data and its Nats-Msg-Id
	// header, is over bytes past the limit (0 for exactly the limit), and that forward's size.
	sized := func(sessionID string, over int) (string, contracts.Envelope, int) {
		subject := contracts.LegacyAgentSubject(sessionID)
		item := contracts.Envelope{
			EventID: sessionID, Source: "github", SourceEventID: sessionID,
			Topic: contracts.RoleTopicPrefix + "forward-physical-payload", DedupeKey: "github." + sessionID,
			IssuedAt: 1, PayloadSummary: "forward physical payload", TraceID: sessionID,
		}
		headerBytes := (&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{ForwardMsgID(item.DedupeKey, subject)}}}).Size()
		data := sizeEnvelopeJSON(t, &item, int(limit)-headerBytes+over)
		return subject, item, len(data) + headerBytes
	}
	forward := func(ctx context.Context, subject string, item contracts.Envelope) (StoredAck, error) {
		pending, err := client.StartRequestStoredWithin(ctx, subject, item, ForwardMsgID(item.DedupeKey, subject), Keep{})
		if err != nil {
			return StoredAck{}, err
		}
		return pending.Wait()
	}
	stored := func(subject string) (*nats.RawStreamMsg, error) {
		return client.JS().GetLastMsg(Stream, subject, nats.Context(testnats.Context(t)))
	}

	subject, item, size := sized("ses_forward_at_limit", 0)
	if _, err := forward(testnats.Context(t), subject, item); err != nil {
		t.Fatalf("a forward of exactly the max payload, %d bytes, in a live window: %v, want it stored", size, err)
	}
	if copied, err := stored(subject); err != nil || copied.Header.Get(nats.MsgIdHdr) != ForwardMsgID(item.DedupeKey, subject) {
		t.Fatalf("the stream's copy of the forward of exactly the max payload on %s: %v, want it stored under its Nats-Msg-Id", subject, err)
	}

	conn := client.Connection()
	subscriptions, inboxes := conn.NumSubscriptions(), inboxesOf(t, conn)
	spent, stop := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer stop()
	for _, window := range []struct {
		name, sessionID string
		ctx             context.Context
	}{
		{"a live window", "ses_forward_past_limit_live", testnats.Context(t)},
		{"a window already spent", "ses_forward_past_limit_spent", spent},
	} {
		subject, item, size := sized(window.sessionID, 1)
		ack, err := forward(window.ctx, subject, item)
		want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", size, limit)
		if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), want) || ack != (StoredAck{}) {
			t.Fatalf("a forward one byte past the max payload in %s = %+v, %v; want ErrTooLarge naming %q", window.name, ack, err, want)
		}
		if copied, err := stored(subject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("the stream after the refused forward in %s on %s: %v (copy %v), want no copy", window.name, subject, err, copied != nil)
		}
	}
	if held := conn.NumSubscriptions(); held != subscriptions {
		t.Errorf("the forwards' connection holds %d subscriptions after the refused forwards, %d before them; want them as they were", held, subscriptions)
	}
	if added := slices.DeleteFunc(inboxesOf(t, conn), func(inbox string) bool { return slices.Contains(inboxes, inbox) }); len(added) != 0 {
		t.Errorf("the server lists %v on the forwards' connection after the refused forwards, inboxes it did not list before them; want none", added)
	}
}

// raiseReadFloorToTheGiveUp raises readFloor to what is left of the shared give-up
// (testnats.Context) until the test ends, so a read readWithin bounds under a context that has
// ended, or that ends while the read waits, is still answered however slowly a loaded machine
// answers it, and a row reads the case it is for and not the machine's speed. Every readWithin in
// the process reads the floor, so its caller is not parallel.
func raiseReadFloorToTheGiveUp(t *testing.T) {
	raised := time.Duration(math.MaxInt64)
	if giveUp, bounded := testnats.Context(t).Deadline(); bounded {
		raised = time.Until(giveUp)
	}
	floor := readFloor.Swap(int64(raised))
	t.Cleanup(func() { readFloor.Store(floor) })
}

// inboxesOf is every subscription the server conn is connected to lists of conn on a subject under
// conn's inbox prefix (NewInbox), as testnats.Subscriptions names each with the connection that
// holds it. The server reads an empty subject as no filter (Subsz) and lists every subscription of
// the account, which the connection's client id then narrows to conn's.
func inboxesOf(t *testing.T, conn *nats.Conn) []string {
	t.Helper()
	inbox := conn.NewInbox()
	prefix := inbox[:strings.LastIndexByte(inbox, '.')+1]
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("read the connection's client id: %v", err)
	}
	held := fmt.Sprintf(" (connection %d)", cid)
	var inboxes []string
	for _, subscription := range testnats.Subscriptions(t, conn, "") {
		if strings.HasPrefix(subscription, prefix) && strings.HasSuffix(subscription, held) {
			inboxes = append(inboxes, subscription)
		}
	}
	return inboxes
}

// A raw stored write (publishStoredRaw) whose data fits the max payload its connection advertises
// alone, and whose precondition header takes it past that limit, is refused ErrTooLarge, naming the
// data with that header against the server's limit, whatever is left of its context, and the
// stream's last sequence on its subject stays where it was: under a live context bounded by the
// shared give-up, and under one already ended, which the JetStream publish would otherwise answer
// with the context's error before it weighs the message (sendStored). The writes are a cursor write
// (PublishCursorAt) and a takeover record's write (WriteTakeoverRecordAt). Each is first made of
// exactly the limit, its header included, under the live context, and stored, so the read that
// finds the subject's last sequence unchanged is a read that finds a write where there is one.
// Under the ended context the connect's read of the connection's status and the read of the limit
// each answer only within readWithin's floor, which the row raises to the shared give-up
// (readFloor), so the row reads the case it is for and not the machine's speed.
func TestARawStoredWritePastThePhysicalLimitIsRefusedWhateverItsContext(t *testing.T) {
	t.Log("FORCED c5701-rawwrite")
	// Not parallel: it changes readFloor, which every readWithin in the process reads.
	raiseReadFloorToTheGiveUp(t)
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	limit := client.Connection().MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	// precondition is the size of the header of a write that expects last as its subject's last
	// sequence.
	precondition := func(last uint64) int {
		return (&nats.Msg{Header: nats.Header{nats.ExpectedLastSubjSeqHdr: []string{strconv.FormatUint(last, 10)}}}).Size()
	}
	lastOn := func(subject string) uint64 {
		t.Helper()
		last, err := client.JS().GetLastMsg(Stream, subject, nats.Context(testnats.Context(t)))
		if err != nil {
			t.Fatalf("read the last message on %s: %v", subject, err)
		}
		return last.Sequence
	}
	// record is a takeover record whose body (takeoverBody) is size bytes: its role is padded with
	// ASCII alone, so the length is exact.
	record := func(size int) TakeoverRecord {
		t.Helper()
		padded := TakeoverRecord{Role: "p", Previous: "ses_raw_physical_payload", ClaimedAt: 1}
		data, err := json.Marshal(padded)
		if err != nil || len(data) > size {
			t.Fatalf("a takeover record with a one-byte role has %d bytes, past the requested %d: %v", len(data), size, err)
		}
		padded.Role = strings.Repeat("p", size-len(data)+1)
		if data, err = json.Marshal(padded); err != nil || len(data) != size {
			t.Fatalf("padded takeover record has %d bytes, want %d: %v", len(data), size, err)
		}
		return padded
	}

	ended, stop := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer stop()
	for _, write := range []struct {
		name, subject string
		// write makes the write of a body of size bytes on subject under ctx, expecting last as
		// the subject's last sequence, and returns the sequence the stream stored it at.
		write func(ctx context.Context, subject string, size int, last uint64) (uint64, error)
	}{
		{"a cursor write", KeptRoleCursorSubject("raw-physical-payload"), func(ctx context.Context, subject string, size int, last uint64) (uint64, error) {
			return client.PublishCursorAt(ctx, subject, bytes.Repeat([]byte("p"), size), last)
		}},
		{"a takeover record's write", TakeoverSubject("raw-physical-payload", "ses_raw_physical_payload", "raw-physical-payload"), func(ctx context.Context, subject string, size int, last uint64) (uint64, error) {
			return client.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: subject, Sequence: last}, record(size))
		}},
	} {
		stored, err := write.write(testnats.Context(t), write.subject, int(limit)-precondition(0), 0)
		if err != nil {
			t.Fatalf("%s of exactly the max payload, %d bytes with its precondition header, under a live context: %v, want it stored", write.name, limit, err)
		}
		if last := lastOn(write.subject); last != stored {
			t.Fatalf("the last sequence on %s after %s of exactly the max payload = %d, want %d, the one it was stored at", write.subject, write.name, last, stored)
		}
		for _, row := range []struct {
			name string
			ctx  context.Context
		}{
			{"a live context", testnats.Context(t)},
			{"an ended context", ended},
		} {
			size := int(limit) - precondition(stored) + 1
			_, err := write.write(row.ctx, write.subject, size, stored)
			want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", size+precondition(stored), limit)
			if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s one byte past the max payload under %s = %v; want ErrTooLarge naming %q, the data with its precondition header", write.name, row.name, err, want)
			}
			if last := lastOn(write.subject); last != stored {
				t.Fatalf("the last sequence on %s after %s refused under %s = %d, want %d, the write at the limit's", write.subject, write.name, row.name, last, stored)
			}
		}
	}
}

// windowEnvelope is an envelope on sessionID's agent subject, that subject, and the Nats-Msg-Id a
// window's send of it there carries (ForwardMsgID).
func windowEnvelope(sessionID string) (string, contracts.Envelope, string) {
	subject := contracts.LegacyAgentSubject(sessionID)
	item := contracts.Envelope{
		EventID: sessionID, Source: "github", SourceEventID: sessionID, Topic: subject,
		DedupeKey: "github." + sessionID, IssuedAt: 1, PayloadSummary: "window physical payload", TraceID: sessionID,
	}
	return subject, item, ForwardMsgID(item.DedupeKey, subject)
}

// A window's send (PublishStoredAsync) whose envelope fits the max payload its connection
// advertises alone, and whose Nats-Msg-Id and Nats-Expected-Stream headers take it past that limit,
// is refused ErrTooLarge, naming the envelope with those headers against the server's limit, in
// the channel when the send returns and with nothing more handed to nats.go, while nats.go holds as
// many asynchronous publishes waiting for their acknowledgement as it lets wait (its pending
// limit). There nats.go waits for room before it weighs the message (js.go's PublishMsgAsync: the
// pending entry, the stall wait, then the publish), so a send that left the size to nats.go would
// wait out that stall and answer ErrUnavailable. The proxy holds the stream's acknowledgements
// (FreezeServerReplies), and the client's held acknowledgement clock turns nats.go's own
// acknowledgement timeout off (jetStreamOn), so no pending publish ends on a slow run. The control:
// a send of exactly the limit, its headers included, at the same pending limit meets nats.go's
// stall and its answer, ErrUnavailable, so only the size refuses at once.
func TestAWindowSendPastThePhysicalLimitIsRefusedBeforeItsPublishStalls(t *testing.T) {
	// Not parallel: it changes readFloor, which every readWithin in the process reads.
	raiseReadFloorToTheGiveUp(t)
	// nats.go's default limit of asynchronous publishes waiting for their acknowledgement (js.go's
	// defaultAsyncPubAckInflight): internal/bus sets none.
	const pendingLimit = 4000
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithReplicas(1), WithPublishAcknowledgementClock(clocktest.Held()))...)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	// Runs before the client closes, so the stream's acknowledgements reach the pending publishes.
	t.Cleanup(proxy.Restore)
	limit := client.Connection().MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	// sized is sessionID's envelope whose send, its data with its Nats-Msg-Id and
	// Nats-Expected-Stream headers, is over bytes past the limit (0 for exactly the limit), and
	// that send's size.
	sized := func(sessionID string, over int) (string, contracts.Envelope, string, int) {
		subject, item, msgID := windowEnvelope(sessionID)
		headerBytes := (&nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{msgID}, nats.ExpectedStreamHdr: []string{Stream}}}).Size()
		data := sizeEnvelopeJSON(t, &item, int(limit)-headerBytes+over)
		return subject, item, msgID, len(data) + headerBytes
	}
	// atOnce is what outcome holds as the send that returned it returns, nil for no answer yet.
	atOnce := func(outcome <-chan error) error {
		select {
		case err := <-outcome:
			return err
		default:
			return nil
		}
	}

	w := client.WindowUntil(nil)
	proxy.FreezeServerReplies()
	for i := range pendingLimit {
		subject, item, msgID := windowEnvelope(fmt.Sprintf("ses_window_payload_pending_%d", i))
		if err := atOnce(w.PublishStoredAsync(subject, item, msgID)); err != nil {
			t.Fatalf("control: pending send %d answered %v as it returned, want it waiting for the stream's acknowledgement", i, err)
		}
	}
	if pending := client.JS().PublishAsyncPending(); pending != pendingLimit {
		t.Fatalf("control: nats.go holds %d publishes waiting for their acknowledgement, want its limit, %d", pending, pendingLimit)
	}

	subject, item, msgID, size := sized("ses_window_payload_past_limit", 1)
	err = atOnce(w.PublishStoredAsync(subject, item, msgID))
	want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", size, limit)
	if !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), want) {
		t.Fatalf("a window send one byte past the max payload at nats.go's pending limit = %v; want ErrTooLarge naming %q as the send returns", err, want)
	}
	if pending := client.JS().PublishAsyncPending(); pending != pendingLimit {
		t.Errorf("nats.go holds %d publishes waiting for their acknowledgement after the refused send, want %d: the refused send was handed to nats.go", pending, pendingLimit)
	}

	subject, item, msgID, size = sized("ses_window_payload_at_limit", 0)
	if err := atOnce(w.PublishStoredAsync(subject, item, msgID)); !errors.Is(err, ErrUnavailable) || !errors.Is(err, nats.ErrTooManyStalledMsgs) {
		t.Fatalf("control: a window send of exactly the max payload, %d bytes, at nats.go's pending limit = %v; want nats.go's stall and its answer, ErrUnavailable", size, err)
	}
}

// A window's send whose deadline passes while its size check waits to read the max payload of the
// window's connection writes nothing and answers ErrWindowDeadline: the window never writes at or
// past its deadline (WindowUntil), and that read waits for nats.go's connection lock, which a write
// to a slow socket holds (HoldWriteLockUnfrozen). The window, pinned by an earlier send the stream
// stored, runs on a fake clock that moves only when the row moves it (WithWindowClock). The row
// waits for the read's bound to be armed on it at the window's deadline, moves it past that
// deadline, and only then lets the lock go, so the read answers after its bound has ended, within
// readWithin's floor, which the row raises to the shared give-up (readFloor). The send runs on a
// goroutine of its own, since PublishStoredAsync makes it on its caller's. A marker published after
// it on the same connection is the one message on its subject once the stream has stored the
// marker, so the send wrote nothing before it.
func TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing(t *testing.T) {
	// Not parallel: it changes readFloor, which every readWithin in the process reads.
	raiseReadFloorToTheGiveUp(t)
	windowClock := clocktest.New(time.Unix(0, 0))
	client, hold := heldHandshakeClient(t, answered(t, WithReplicas(1), WithWindowClock(windowClock))...)
	deadline := windowClock.Now().Add(time.Minute)
	w := client.WindowUntil(func() time.Time { return deadline })

	subject, item, msgID := windowEnvelope("ses_window_deadline_pinned")
	var pinned <-chan error
	testwait.Returns(t, "the window's first send, which pins it", func() { pinned = w.PublishStoredAsync(subject, item, msgID) })
	if err := testwait.Receive(t, "the stream's answer to the window's first send", pinned); err != nil {
		t.Fatalf("control: the window's first send = %v, want it stored", err)
	}

	release := hold.HoldWriteLockUnfrozen(t, client.Connection())
	subject, item, msgID = windowEnvelope("ses_window_deadline_late")
	sent := make(chan (<-chan error), 1)
	go func() { sent <- w.PublishStoredAsync(subject, item, msgID) }()
	windowClock.AwaitArmedAt(t, "the bound of the send's read of the max payload, at the window's deadline", deadline)
	windowClock.Set(deadline.Add(time.Millisecond))
	release()
	outcome := testwait.Receive(t, "the send whose deadline passed during its size check to return", sent)
	if err := testwait.Receive(t, "the answer of the send whose deadline passed during its size check", outcome); !errors.Is(err, ErrWindowDeadline) {
		t.Fatalf("a window send whose deadline passed while its size check read the max payload = %v, want ErrWindowDeadline", err)
	}

	if _, err := client.JS().Publish(subject, []byte("marker"), nats.Context(testnats.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	info, err := client.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject}, nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	if held := info.State.Subjects[subject]; held != 1 {
		t.Fatalf("the stream holds %d messages on %s once it stored the marker, want the marker alone: the send past the window's deadline was written", held, subject)
	}
}
