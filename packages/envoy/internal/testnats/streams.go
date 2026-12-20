//go:build unix

package testnats

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// jetStreamWait bounds each JetStream request of a context Cluster.JetStream opens, main's bound:
// internal/bus's TestRaisingTheStreamWhileAPublisherSendsKeepsEveryAcknowledgedMessage counts a
// publish that draws no answer across the stream's raise as failed once this wait ends, and with
// the test binary's deadline in its place that publish waits out the whole run.
// A2's callers still use this bound; A2 deletes it with its last caller. A create of a stream of
// more than one copy on a cluster is answered from the stream's first leader, once its members
// have elected one (processStreamLeaderChange), and on a loaded machine that election can come
// after jetStreamWait, or the answer never come (sendCreate). Such a create goes through
// Cluster.CreateStream.
const jetStreamWait = 10 * time.Second

// JetStream is a JetStream context, each request of it bounded by jetStreamWait, on whichever
// running member of the cluster answers (Connect), closed when the test ends. A test creates a
// stream of more than one copy with Cluster.CreateStream, and updates a stream with UpdateStream,
// not through it.
func (c *Cluster) JetStream(t testing.TB) natsgo.JetStreamContext {
	t.Helper()
	conn := Connect(t, c.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(jetStreamWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

// MemberJetStream is a JetStream context on member i alone. Its requests use the same bound as
// Cluster.JetStream, and its connection closes when t ends.
func (c *Cluster) MemberJetStream(t testing.TB, i int) natsgo.JetStreamContext {
	t.Helper()
	conn := Connect(t, c.Servers[i].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(jetStreamWait))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", c.Name(i), err)
	}
	return js
}

// createConnectOptions are the options of CreateStream's own connection, which retries its first
// dial and reconnects after a drop for as long as it is open: nats.go's handshake timeout for one
// dial (a second) and its pause between two dials (100 ms). Neither bounds the create, which
// sendCreate waits for through the shared wait.
var createConnectOptions = []natsgo.Option{
	natsgo.Timeout(time.Second), natsgo.RetryOnFailedConnect(true), natsgo.MaxReconnects(-1),
	natsgo.ReconnectWait(100 * time.Millisecond),
}

// CreateStream creates the stream config names on a connection of its own to the cluster
// (CreateStreamOn). The connection retries its first dial as it reconnects after a drop
// (createConnectOptions): a create sent before it has connected waits in it, as on a loaded
// machine whose members take longer than a dial's handshake timeout to answer a dial, and a create
// whose answer a drop lost is sent again on it.
func (c *Cluster) CreateStream(t testing.TB, config natsgo.StreamConfig) {
	t.Helper()
	conn, err := natsgo.Connect(c.URL(), createConnectOptions...)
	if err != nil {
		t.Fatalf("connect to the cluster to create stream %s: %v", config.Name, err)
	}
	defer conn.Close()
	CreateStreamOn(t, conn, config)
}

// CreateStreamOn creates the stream config names on conn, sending the create until the cluster
// answers it (SendCreate), and fails the test with the cluster's refusal. conn is the connection
// whose grant the create is made under. A stream the cluster already holds under the name with
// another configuration is refused as "stream name already in use", and the failure then names
// each field config sets that the stream the cluster holds sets otherwise (streamDifference): a
// send again of this create is answered with the stream it made, so that refusal is never this
// create's own stream.
func CreateStreamOn(t testing.TB, conn *natsgo.Conn, config natsgo.StreamConfig) {
	t.Helper()
	js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	err = sendCreate(t, conn, "create stream "+config.Name, createSendWait, []string{"$JS.API.STREAM.CREATE." + config.Name}, func() error {
		_, err := js.AddStream(&config)
		return err
	})
	if errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		info, readErr := js.StreamInfo(config.Name)
		if readErr != nil {
			t.Fatalf("create stream %s: the cluster holds a stream of that name with another configuration, and its read failed: %v", config.Name, readErr)
		}
		t.Fatalf("create stream %s: the cluster holds a stream of that name with another configuration: %s", config.Name, streamDifference(config, info.Config))
	}
	if err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
}

// firstUpdateReadWait is how long a run of reads (ReadLimit) waits for the answer to its first read
// before it takes the read as lost and reads again. A read sent while a stream's or a consumer's
// group elects a leader can draw no answer, as UpdateStream's update can, so a read cut short is
// sent again rather than waited out; each later read's wait follows what the reads before it came
// to.
const firstUpdateReadWait = 500 * time.Millisecond

// readAgainFloor is the shortest send ReadAgain's half-window cap makes: below it, halving a short
// window would cut a send too short to find an answer slower than half that window, which a caller
// that only reads again waits for (consumernames' read loop, TestReadAgainWaitsItsWholeWaitInAShortWindow).
// It is a normal election's wait, jetStreamWait's span, but its own constant: ReadAgain's floor is
// not Cluster.JetStream's request bound, and does not end with it.
const readAgainFloor = 10 * time.Second

// ReadLimit is the wait of a fixture's next read of a stream's or a consumer's state in a run of
// reads, grown from the reads before it as the bus grows a start's reads (readLimit,
// internal/bus/start_wait.go), which the bus caps at its request timeout. A read the
// server leaves unanswered, or answers with a 503 while it knows no leader, sets the next wait to
// twice what that read waited, when that is longer: a read that waited its whole wait doubles it,
// and a 503 that came at once leaves it as it was. A read it answers sets the wait to three times
// that read's own time, never under firstUpdateReadWait. So a member that answers later than the
// first wait is waited for after a few reads, not read again at that wait for as long as it stays
// slow, and the wait grows only as fast as the reads spend time. The wait has no cap of its own: a
// loaded member can answer later than any fixed span, and the caller's context ends the run.
// UpdateStream's reads of the stream make one run, and so do the reads a forced-order row makes
// inside a bounded window (ReadWithin, ReadAgain).
type ReadLimit struct{ limit time.Duration }

// NewReadLimit is a new run of reads, whose first read waits firstUpdateReadWait.
func NewReadLimit() *ReadLimit { return &ReadLimit{limit: firstUpdateReadWait} }

func (r *ReadLimit) lost(took time.Duration) { r.limit = max(r.limit, 2*took) }

func (r *ReadLimit) answered(took time.Duration) { r.limit = max(firstUpdateReadWait, 3*took) }

// ReadWithin sends read, a read of a stream's or a consumer's state, once, with a context that ends
// at limit's wait, at half the time ctx has left when ctx has a deadline, or at ctx's end, whichever
// comes first, and sets the next read's wait from what this one came to (ReadLimit). A read the
// server leaves unanswered then answers its context's error (readLost) rather than holding its
// caller to the end of ctx, and leaves the caller at least half its window: nats-server v2.15.1
// leaves a CONSUMER.INFO unanswered from every member while the consumer's new group has no leader
// and its preferred member has not applied the assignment (jsConsumerInfoRequest,
// jetstream_api.go:5641-5646 and :5706-5716), and nats.go sends a request once, so a read sent into
// that moment never draws an answer. It is for a read inside a bounded window that goes on to other
// work when the read comes to nothing, as a fetch loop does between reads. A caller that has nothing
// to do but read again takes ReadAgain, whose sends may take most of what is left of the window.
func ReadWithin[T any](ctx context.Context, limit *ReadLimit, read func(context.Context) (T, error)) (T, error) {
	return readFor(ctx, limit, windowWait(ctx, limit, 0), read)
}

// readFor sends read once, with a context that ends after wait or at ctx's end, whichever comes
// first, and sets the next read's wait from what this one came to (ReadLimit).
func readFor[T any](ctx context.Context, limit *ReadLimit, wait time.Duration, read func(context.Context) (T, error)) (T, error) {
	send, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	sent := time.Now()
	value, err := read(send)
	if readLost(err) {
		limit.lost(time.Since(sent))
	} else {
		limit.answered(time.Since(sent))
	}
	return value, err
}

// windowWait bounds limit's wait so a caller in a bounded context leaves room in its window: half
// the time ctx has left, never below floor, whichever is smaller than limit's whole wait, or that
// whole wait when ctx has no deadline. floor is 0 for a caller with other work in the window
// (ReadWithin) and readAgainFloor for one that only reads again (ReadAgain).
func windowWait(ctx context.Context, limit *ReadLimit, floor time.Duration) time.Duration {
	wait := limit.limit
	if deadline, bounded := ctx.Deadline(); bounded {
		wait = min(wait, max(floor, time.Until(deadline)/2))
	}
	return wait
}

// ReadAgain sends read again while the server leaves it unanswered or answers the 503 of a member
// that knows no leader (readLost), until an answer or ctx's end, and returns the last send's value
// and error. Each send waits limit's whole wait, or, when ctx has a deadline, the larger of
// readAgainFloor and half the time ctx has left when that is smaller, so a grown wait still leaves
// the window room to send again: a lost read doubles the wait with no cap (lost), and one send let
// run to a fixed window's end would leave no retry for an answer that comes after it. A read changes
// nothing, so a send cut short is safe to send again. The 503 comes at once, so the next send waits
// until this send's wait would have ended, as UpdateStream's next send waits one read wait after a
// 503, and a member electing its leader is not sent a read in a loop. It is for a read whose caller
// waits for its answer, as a wait for a consumer to be led does, and so has nothing else to do in
// its window: the half-window cap never cuts its send below readAgainFloor, where ReadWithin's
// caller, with other work, leaves at once with half its window.
func ReadAgain[T any](ctx context.Context, limit *ReadLimit, read func(context.Context) (T, error)) (T, error) {
	for {
		wait := windowWait(ctx, limit, readAgainFloor)
		next := time.Now().Add(wait)
		value, err := readFor(ctx, limit, wait, read)
		if !readLost(err) || ctx.Err() != nil {
			return value, err
		}
		pace := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			pace.Stop()
			return value, err
		case <-pace.C:
		}
	}
}

// clusterNotAvailable is the JetStream error code of the 503 a member answers while it knows no
// leader of the metadata group (JSClusterNotAvailErr, nats-server v2.15.1
// jetstream_errors_generated.go). Other 503s carry other codes, insufficient resources (10023)
// among them, and are refusals.
const clusterNotAvailable natsgo.ErrorCode = 10008

// leaderUnknown reports whether err is that 503 (clusterNotAvailable), by its error code: the
// HTTP status alone is shared by refusals. It reads the code from either client's error, wrapped or
// not: the legacy context's (natsgo.JetStreamError, whose APIError is *natsgo.APIError) and the
// jetstream package's (jetstream.JetStreamError, whose APIError is *jetstream.APIError), two types
// neither of which errors.As converts to the other. A forced-order read through a jetstream.Consumer
// or internal/bus's SessionConsumers gets the second.
func leaderUnknown(err error) bool {
	var legacy natsgo.JetStreamError
	if errors.As(err, &legacy) && legacy.APIError() != nil && legacy.APIError().ErrorCode == clusterNotAvailable {
		return true
	}
	var modern jetstream.JetStreamError
	return errors.As(err, &modern) && modern.APIError() != nil && modern.APIError().ErrorCode == jetstream.ErrorCode(clusterNotAvailable)
}

// readLost reports whether a request came to nothing a sender can use, so it can be sent again:
// no answer within its wait, or the server's 503 with no leader (leaderUnknown).
func readLost(err error) bool {
	return errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || leaderUnknown(err)
}

// LeaderlessStream is a three-copy stream after HoldStreamWithoutLeader stopped its leader and
// one peer, and a copy that answered a read with no leader. Restart starts those members again.
type LeaderlessStream struct {
	cluster *Cluster
	Info    *natsgo.StreamInfo
	Stopped []int
	Kept    int
}

// Restart starts the members HoldStreamWithoutLeader stopped. The caller waits for the particular
// fact it needs after the recovery, rather than this helper deciding an election duration.
func (h *LeaderlessStream) Restart(t testing.TB) {
	t.Helper()
	for _, member := range h.Stopped {
		h.cluster.Servers[member].Start(t)
	}
}

// HoldStreamWithoutLeader stops a stream's leader and one peer, and returns only after the copy
// left running has answered a read naming no leader. A member can take leadership alone while the
// others first stop; that attempt is restored and selected again. readWait is the caller's read
// limit, so a test keeps the limit its behaviour asserts rather than duplicating election setup.
// Each attempt is one try of a wait on a server's own fact (until, testDeadline), so the attempts
// have no count and no bound of their own: the wait's failure at its end names the stream and
// prints the last attempt's stopped members, the copy it left running and the leader that copy
// named.
func HoldStreamWithoutLeader(t testing.TB, cluster *Cluster, stream string, readWait time.Duration) *LeaderlessStream {
	t.Helper()
	var attempt leaderlessAttempt
	what := fmt.Sprintf("the copy of stream %s left running, once its leader and one peer stop, to answer a read naming no leader", stream)
	return until(t, boundOf(t), what, func() (leaderlessAttempt, bool) {
		attempt.number++
		read := AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
		members := []int{cluster.Member(read.Cluster.Leader)}
		for _, peer := range read.Cluster.Replicas {
			members = append(members, cluster.Member(peer.Name))
		}
		if slices.Contains(members, -1) || len(slices.Compact(slices.Sorted(slices.Values(members)))) != 3 {
			t.Fatalf("the read of %s names members %v, not three distinct members of the cluster", stream, members)
		}
		stopped, kept := members[:2], members[2]
		for _, member := range stopped {
			cluster.Servers[member].Stop(t)
		}
		js := cluster.MemberJetStream(t, kept)
		// Each read of the copy left running is bounded by readWait, and a read that draws no
		// answer is sent again (awaitInfo) until one is answered, with no bound of its own but that
		// wait's end: its failure prints the last read and its error.
		answer := awaitInfo(t, fmt.Sprintf("a read of %s on member %d, the copy left running, to be answered", stream, kept),
			func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
			func(*natsgo.StreamInfo) bool { return true },
			describeStream)
		if answer.Cluster == nil {
			t.Fatalf("the read of %s on member %d names no cluster: %+v", stream, kept, answer)
		}
		attempt.stopped, attempt.kept, attempt.leader = stopped, kept, answer.Cluster.Leader
		t.Logf("%s", attempt)
		if answer.Cluster.Leader == "" {
			attempt.held = &LeaderlessStream{cluster: cluster, Info: answer, Stopped: stopped, Kept: kept}
			return attempt, true
		}
		for _, member := range stopped {
			cluster.Servers[member].Start(t)
		}
		cluster.AwaitReady(t)
		return attempt, false
	}).held
}

// leaderlessAttempt is HoldStreamWithoutLeader's last attempt: its number, the members it stopped,
// the copy it left running and the leader that copy named, and the held stream once that copy
// named none.
type leaderlessAttempt struct {
	number  int
	stopped []int
	kept    int
	leader  string
	held    *LeaderlessStream
}

func (a leaderlessAttempt) String() string {
	return fmt.Sprintf("attempt %d: stopped members %v; the copy left running, member %d, names leader %q", a.number, a.stopped, a.kept, a.leader)
}

// UpdateStream is a test's own update of a stream: a change an operator or another program makes
// for the code under test to find. config is a read of the stream with the test's changes made to
// it. UpdateStream sends config through js, and returns the stream's info as soon as the update is
// answered, or, when the stream did not hold every setting of config before the send, as soon as a
// read of the stream holds them all. It fails the test at once when the server refuses the update,
// with the server's answer. For a stream that already held config, it never returns while an
// update it sent can still reach the server; for one that did not, a read that holds config ends
// the wait, and a second send after the leader-unknown 503 (below) can still be in flight then.
//
// Before it sends, it reads the stream to learn whether it already holds config
// (heldBeforeUpdate). A read holds config when settingsNotHeld names no setting of config that it
// holds otherwise, and settingsNotHeld leaves out the server's own metadata, the keys under
// "_nats." that the server sets itself (serverMetadata). So when the stream already holds config,
// as it does before an update that changes only such a key, or nothing, a read holds config before
// the update reaches the server as much as after it: no read can show that the update landed, and
// a read that ended the wait would leave the update in flight, for the test's next step, a watch
// of the stream's writes among them, to see it land. For such a stream only the update's own
// answer ends the wait, and UpdateStream sends no read of the stream after the update. When the
// stream did not hold config, a read that holds it shows that the update landed, since
// UpdateStream takes its update for the only write that brings the stream to config while it runs.
//
// The answer may never come. nats-server answers an update only from the member that leads the
// stream's group when it applies the update (processClusterUpdateStream, nats-server v2.15.1). So
// an update applied while the group elects a leader, as happens on a loaded machine, gets no
// answer, although every member applies it. For a stream that did not hold config, UpdateStream
// therefore reads the stream from the moment it sends, and does not wait out js's own wait first.
// Reading at once also finds the change before a keeper of the code under test puts back what the
// change took away (keepStream, whose period these tests set to 250 ms). For a stream that already
// held config there is only the answer to wait for, and an update that draws any error but a
// refusal or the 503 below, nats.go's timeout or a context's deadline among them, may have reached
// the server or may still reach it: nats.go keeps what it writes while its connection is down in
// its reconnect buffer, and writes that buffer once it has reconnected (flushReconnectPendingItems
// in doReconnect, nats.go v1.55.0 nats.go:3603), whether or not the request's waiter is still
// there, since a request whose context ends drops only its reply's entry (requestWithContext,
// context.go:75-79). UpdateStream then fails the test, naming the stream and the error, rather than
// return while the update can still land, and does not send it again (below).
//
// It waits through the shared wait (testwait.Until), the reads before the send included, and has
// no bound and no pace of its own. Each read waits as long as the reads before it showed the server
// needs (ReadLimit), and after the send each try reads the stream once, unless the stream
// already held config. When nothing ends the wait after the send, the give-up names the stream and
// prints what the update drew and each setting the last read held otherwise, or, for a stream that
// already held config, that it held them before the send, so no read can end the wait.
//
// It sends the update again only after the 503 with error code 10008 (leaderUnknown): a member
// answers that while it knows no leader of the metadata group, before anything is proposed
// (jsStreamUpdateRequest, nats-server v2.15.1 jetstream_api.go:1673-1676), so that send was not
// applied. Any other 503, as insufficient resources (10023), is a refusal. The next send waits one
// read wait after the 503, so a cluster electing its leader is not sent the update a hundred times
// a second.
// Any other answer, and no answer, is never sent again: an update replaces the whole configuration
// with no compare, and nats-server has no conditional update (the corrected rule on a stream
// update), so a second send could write over a change that the code under test made after the
// first send landed. A 503 can come from a member that has not yet heard of a leader another member
// just became, which may apply that send; the second send carries the same configuration, so it
// writes over nothing but a change the code under test made between the two, and a caller whose
// code under test restores what the update takes away holds it until UpdateStream returns
// (holdKeeperUpdates, internal/bus/keeper_test.go).
func UpdateStream(t testing.TB, js natsgo.JetStreamContext, config natsgo.StreamConfig) *natsgo.StreamInfo {
	t.Helper()
	limit := NewReadLimit()
	// One context for every read of the run, ending at the shared wait's give-up: a read the server
	// leaves unanswered never runs past the moment the wait gives up.
	ctx := testwait.Context(t)
	read := updateRead{config: config, heldBefore: heldBeforeUpdate(t, ctx, js, config, limit)}
	type answer struct {
		info *natsgo.StreamInfo
		err  error
	}
	answered := make(chan answer, 1)
	send := func() {
		sent := config
		go func() {
			info, err := js.UpdateStream(&sent)
			answered <- answer{info, err}
		}()
	}
	send()
	var sendAgainAt time.Time
	what := fmt.Sprintf("the update of stream %s to be answered, or a read of the stream to hold it", config.Name)
	if read.heldBefore {
		what = fmt.Sprintf("the update of stream %s to be answered", config.Name)
	}
	return testwait.Until(t, what, func() (updateRead, bool) {
		select {
		case got := <-answered:
			switch {
			case got.err == nil:
				read.info = got.info
				return read, true
			case leaderUnknown(got.err):
				t.Logf("the update of stream %s drew %v: no member applied it; it is sent again", config.Name, got.err)
				sendAgainAt = time.Now().Add(limit.limit)
			default:
				var refusal natsgo.JetStreamError
				if errors.As(got.err, &refusal) && refusal.APIError() != nil {
					t.Fatalf("the server refused the update of stream %s: %v", config.Name, got.err)
				}
				if read.heldBefore {
					t.Fatalf("the update of stream %s drew %v, and may still reach the server: the stream held every setting of it before the send, so no read can show whether it did, and a second send could write over a change made after the first landed", config.Name, got.err)
				}
			}
			read.unanswered = got.err
		default:
		}
		if !sendAgainAt.IsZero() && !time.Now().Before(sendAgainAt) {
			sendAgainAt = time.Time{}
			send()
		}
		if read.heldBefore {
			return read, false
		}
		info, err := readStream(ctx, js, config.Name, limit)
		switch {
		case err != nil:
			read.lost = err
		case len(settingsNotHeld(config, info.Config)) == 0:
			read.info = info
			return read, true
		default:
			read.last, read.lost = info, nil
		}
		return read, false
	}).info
}

// SealStream seals name so it no longer takes writes. It returns errors to tests that call it
// from callbacks, where they can report a failure but cannot stop the test goroutine.
func SealStream(ctx context.Context, js jetstream.JetStream, name string) error {
	stream, err := js.Stream(ctx, name)
	if err != nil {
		return fmt.Errorf("read stream %s before sealing it: %w", name, err)
	}
	config := stream.CachedInfo().Config
	config.Sealed = true
	if _, err := js.UpdateStream(ctx, config); err != nil {
		return fmt.Errorf("seal stream %s: %w", name, err)
	}
	return nil
}

// updateRead is what UpdateStream's tries have seen: whether the stream held every setting of
// config before the send, in which case no read is sent after it; the error the update drew, nil
// while no answer came; the last read of the stream that was answered; the error of the last try's
// read, nil when that read was answered; and the info UpdateStream returns once the update is
// answered or a read holds config.
type updateRead struct {
	config     natsgo.StreamConfig
	heldBefore bool
	unanswered error
	last       *natsgo.StreamInfo
	lost       error
	info       *natsgo.StreamInfo
}

func (r updateRead) String() string {
	sent := "no answer yet"
	if r.unanswered != nil {
		sent = fmt.Sprintf("no answer: %v", r.unanswered)
	}
	if r.heldBefore {
		return fmt.Sprintf("the update of stream %s drew %s, and the stream held every setting of it before the send, so no read can end the wait", r.config.Name, sent)
	}
	if r.last == nil {
		return fmt.Sprintf("the update of stream %s drew %s, and no read of the stream was answered; the last read drew %v", r.config.Name, sent, r.lost)
	}
	held := fmt.Sprintf("the update of stream %s drew %s, and the last read answered held it otherwise: %s",
		r.config.Name, sent, strings.Join(settingsNotHeld(r.config, r.last.Config), "; "))
	if r.lost != nil {
		held += fmt.Sprintf("; the read after it drew %v", r.lost)
	}
	return held
}

// heldBeforeUpdate reads the stream config names before UpdateStream sends its update, and reports
// whether the stream held every setting of config then: whether a read was answered with the
// stream's info and settingsNotHeld names no setting of config that the info holds otherwise.
//
// Only an answer about the stream decides that: the stream's info, or "stream not found", which
// js.StreamInfo returns as natsgo.ErrStreamNotFound (nats.go v1.55.0 jsm.go:1016-1019) and which
// shows a stream that does not hold config; for a stream that does not exist, the update's own
// answer, which can be the server's refusal, then decides. Every other error is no answer about the
// stream, so it says nothing about whether the stream holds config: no answer within the read's
// wait or the leader-unknown 503 (readLost), no server subscribed to the read's subject
// (natsgo.ErrNoResponders), a connection that dropped or closed while the read waited
// (natsgo.ErrDisconnected, natsgo.ErrConnectionClosed), and any other. requestWithContext returns
// those three (context.go:71, :73 and :84), and js.StreamInfo returns the request's error unchanged
// (jsm.go:1006-1008). Taking such an error for a stream that does not hold config would let a read
// end the wait while the update is in flight: when the stream holds config, the first read after
// the send holds it too, before the update lands. So the read is sent again, through the shared
// wait (testwait.Until), with no bound and no pace of its own, each read waiting as long as limit
// says (ReadLimit); the wait's give-up names the stream and the error the last read drew.
func heldBeforeUpdate(t testing.TB, ctx context.Context, js natsgo.JetStreamContext, config natsgo.StreamConfig, limit *ReadLimit) bool {
	t.Helper()
	what := fmt.Sprintf("a read of stream %s, before its update is sent, to be answered with its info or \"stream not found\"", config.Name)
	describe := func(*natsgo.StreamInfo) string { return "the read of stream " + config.Name }
	read := testwait.Until(t, what, func() (infoRead[natsgo.StreamInfo], bool) {
		info, err := readStream(ctx, js, config.Name, limit)
		return infoRead[natsgo.StreamInfo]{info: info, err: err, describe: describe}, err == nil || errors.Is(err, natsgo.ErrStreamNotFound)
	})
	return read.err == nil && len(settingsNotHeld(config, read.info.Config)) == 0
}

// readStream reads stream through js, waiting for the answer as long as limit says or to ctx's
// end, whichever comes first, and sets the next read's wait from what this read came to
// (ReadLimit). Its caller only reads again, so the read may take what is left of ctx.
func readStream(ctx context.Context, js natsgo.JetStreamContext, stream string, limit *ReadLimit) (*natsgo.StreamInfo, error) {
	return readFor(ctx, limit, limit.limit, func(ctx context.Context) (*natsgo.StreamInfo, error) {
		return js.StreamInfo(stream, natsgo.Context(ctx))
	})
}

// settingsNotHeld names each setting of sent that held does not hold, as "<json name>: sent <its
// value>, the stream holds <the value held>". An empty value (nil, zero, or an empty list or map)
// holds an empty one, and metadata is compared without the server's own keys (serverMetadata).
func settingsNotHeld(sent, held natsgo.StreamConfig) []string {
	sent.Metadata, held.Metadata = withoutServerMetadata(sent.Metadata), withoutServerMetadata(held.Metadata)
	sentValue, heldValue := reflect.ValueOf(sent), reflect.ValueOf(held)
	var notHeld []string
	for i := range sentValue.NumField() {
		field := sentValue.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		want, got := sentValue.Field(i), heldValue.Field(i)
		if emptySetting(want) && emptySetting(got) || reflect.DeepEqual(want.Interface(), got.Interface()) {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		notHeld = append(notHeld, fmt.Sprintf("%s: sent %s, the stream holds %s", name, settingValue(want), settingValue(got)))
	}
	return notHeld
}

// serverMetadata is the prefix of the metadata keys nats-server sets on a stream itself, its
// version and API level among them.
const serverMetadata = "_nats."

// withoutServerMetadata is metadata without the keys the server sets itself (serverMetadata).
func withoutServerMetadata(metadata map[string]string) map[string]string {
	own := maps.Clone(metadata)
	maps.DeleteFunc(own, func(key, _ string) bool { return strings.HasPrefix(key, serverMetadata) })
	return own
}

// emptySetting reports whether value is a setting left empty: its zero value, or a list or map
// with nothing in it.
func emptySetting(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Slice, reflect.Map:
		return value.Len() == 0
	default:
		return value.IsZero()
	}
}

// settingValue is value as a failure names it: what a pointer points to, not its address.
func settingValue(value reflect.Value) string {
	if value.Kind() == reflect.Pointer && !value.IsNil() {
		return fmt.Sprintf("%+v", value.Elem().Interface())
	}
	return fmt.Sprintf("%v", value.Interface())
}

// streamDifference names each field asked sets that held sets otherwise, as the stream API writes
// the field, held's value first, asked's as the server stores it (asStored). Of the fields the API
// leaves out when they are unset, asked's unset ones are left out, as the server fills them in,
// and of asked's metadata only the keys asked names, as the server adds keys of its own. When no
// field asked sets differs, the server judged a field asked leaves unset, and the whole of held
// is named.
func streamDifference(asked, held natsgo.StreamConfig) string {
	askedFields, heldFields := apiFields(asStored(asked)), apiFields(held)
	if len(asked.Metadata) > 0 {
		kept := make(map[string]string, len(asked.Metadata))
		for key := range asked.Metadata {
			if value, ok := held.Metadata[key]; ok {
				kept[key] = value
			}
		}
		heldFields["metadata"], _ = json.Marshal(kept)
	}
	var differences []string
	for _, field := range slices.Sorted(maps.Keys(askedFields)) {
		if heldValue, ok := heldFields[field]; !ok || !bytes.Equal(heldValue, askedFields[field]) {
			if !ok {
				heldValue = []byte("unset")
			}
			differences = append(differences, fmt.Sprintf("%s holds %s, asked %s", field, heldValue, askedFields[field]))
		}
	}
	if len(differences) == 0 {
		whole, _ := json.Marshal(held)
		return "every field the create sets matches the stream held, which is " + string(whole)
	}
	return strings.Join(differences, "; ")
}

// asStored is config with each field that the stream API writes even when config leaves it
// unset, and that the server stores otherwise when it is unset, set as the server stores it.
// nats.go v1.55.0 writes max_consumers, max_msgs, max_bytes, max_msgs_per_subject and
// num_replicas with no omitempty (jsm.go:130, 135, 140, 156 and 167), so an unset one goes out as
// 0, and nats-server v2.15.1 stores one copy for num_replicas and -1, no limit, for the other four
// (checkStreamCfgLocked, server/stream.go:1959-1997). Every other field the API writes when it is
// unset goes out as the value the server stores for it, but two the server sets beside another
// field, which no caller of CreateStream sets: allow_msg_ttl beside a subject delete marker TTL
// (:2067-2076), and mirror_direct beside a mirror (:2221-2228).
func asStored(config natsgo.StreamConfig) natsgo.StreamConfig {
	if config.Replicas == 0 {
		config.Replicas = 1
	}
	if config.MaxConsumers == 0 {
		config.MaxConsumers = -1
	}
	for _, limit := range []*int64{&config.MaxMsgs, &config.MaxBytes, &config.MaxMsgsPerSubject} {
		if *limit == 0 {
			*limit = -1
		}
	}
	return config
}

// apiFields is config as the stream API writes it, field by field: a field the API marks
// omitempty is absent at its zero value.
func apiFields(config natsgo.StreamConfig) map[string]json.RawMessage {
	encoded, _ := json.Marshal(config)
	fields := map[string]json.RawMessage{}
	_ = json.Unmarshal(encoded, &fields)
	return fields
}

// heldStream is the configuration the cluster holds for stream, as the stream API writes it, or
// why it could not be read.
func heldStream(js natsgo.JetStreamContext, stream string) string {
	info, err := js.StreamInfo(stream)
	if err != nil {
		return fmt.Sprintf("a stream %s whose read failed: %v", stream, err)
	}
	encoded, _ := json.Marshal(info.Config)
	return string(encoded)
}

// Copies is how many copies of a stream or a consumer a cluster holds, its leader's and its
// replicas', as its info's Cluster reports them: 0 for none reported.
func Copies(cluster *natsgo.ClusterInfo) int {
	if cluster == nil {
		return 0
	}
	return 1 + len(cluster.Replicas)
}

// leaderServes reports whether cluster names a leader that takes a write, for a group of copies
// copies. nats-server names a group's new leader before that leader takes a write, and reports
// LeaderSince only once it does (bus's leaderNotServing gives the server lines), so a group of
// more than one copy has a serving leader only with LeaderSince set; one copy has no Raft node,
// reports none, and its named member serves. A server that never reports LeaderSince
// (reportsLeaderSince) shows no more than the leader's name, which is then all this can read.
func leaderServes(cluster *natsgo.ClusterInfo, copies int) bool {
	return cluster != nil && cluster.Leader != "" && (copies <= 1 || cluster.LeaderSince != nil || !reportsLeaderSince)
}

// reportsLeaderSince is whether the nats-server this binary links reports a group leader's
// LeaderSince at all. The 2.10 line, which forced-order.sh links with -server 2.10.29, reports none:
// an R3 stream there read with its leader named and both replicas current, and no LeaderSince, for
// the whole 546 s of a wait, so a wait on more than one copy never ended there.
var reportsLeaderSince = !strings.HasPrefix(natsserver.VERSION, "2.10.")

// settled reports whether cluster shows n settled copies: a leader that takes a write
// (leaderServes), and n-1 replicas, every one current with the leader and none offline. Every wait
// below settles on it.
func settled(cluster *natsgo.ClusterInfo, n int) bool {
	return leaderServes(cluster, n) && len(cluster.Replicas) == n-1 &&
		!slices.ContainsFunc(cluster.Replicas, func(peer *natsgo.PeerInfo) bool { return !peer.Current || peer.Offline })
}

// AwaitSettledStream waits until stream holds as many settled copies as its configuration asks
// (settled), and returns its info. A test that asserts the copies a write left reads them from the
// info it returns.
func AwaitSettledStream(t testing.TB, js natsgo.JetStreamContext, stream string) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("stream %s to settle", stream),
		func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
		func(info *natsgo.StreamInfo) bool { return settled(info.Cluster, info.Config.Replicas) },
		describeStream)
}

// AwaitStreamCopies waits until stream is configured with n copies and holds n settled ones
// (settled), and returns its info. A member that was killed or lame-ducked mid-write rejoins and
// catches its streams up, which this waits out however long it takes.
func AwaitStreamCopies(t testing.TB, js natsgo.JetStreamContext, stream string, n int) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("stream %s to hold %d settled copies", stream, n),
		func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
		func(info *natsgo.StreamInfo) bool { return info.Config.Replicas == n && settled(info.Cluster, n) },
		describeStream)
}

// AwaitStreamCopiesWithin is AwaitStreamCopies under main's name and signature, from when it took
// a bound of its own; within is no longer read, and the wait is AwaitStreamCopies's.
// A2's callers still use this; A2 deletes it with its last caller.
func AwaitStreamCopiesWithin(t testing.TB, js natsgo.JetStreamContext, stream string, n int, _ time.Duration) *natsgo.StreamInfo {
	t.Helper()
	return AwaitStreamCopies(t, js, stream, n)
}

// AwaitConsumerCopies waits until stream's consumer holds n settled copies (settled), as a durable
// that sets no replica count of its own does once it has followed its stream to n, and returns its
// info.
func AwaitConsumerCopies(t testing.TB, js natsgo.JetStreamContext, stream, consumer string, n int) *natsgo.ConsumerInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("consumer %s of %s to hold %d settled copies", consumer, stream, n),
		func() (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(stream, consumer, natsgo.MaxWait(readWait))
		},
		func(info *natsgo.ConsumerInfo) bool { return settled(info.Cluster, n) },
		describeConsumer)
}

// AwaitStreamLeader waits until stream has a leader other than not, the server_name of a member
// the test stopped or "" for any, that takes a write (leaderServes), and returns its info.
func AwaitStreamLeader(t testing.TB, js natsgo.JetStreamContext, stream, not string) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("stream %s to have a leader other than %q that takes writes", stream, not),
		func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
		func(info *natsgo.StreamInfo) bool {
			return leaderServes(info.Cluster, info.Config.Replicas) && info.Cluster.Leader != not
		},
		describeStream)
}

// describeStream is what a stream wait prints of the info it read last when it ran out: the copies
// the stream's configuration asks for, and every copy the cluster reports (describeCopies).
func describeStream(info *natsgo.StreamInfo) string {
	if info == nil {
		return "no stream info was read"
	}
	return describeCopies(info.Config.Replicas, info.Cluster)
}

// describeConsumer is describeStream for a consumer wait. A durable that sets no replica count of
// its own reports none configured and follows its stream's count.
func describeConsumer(info *natsgo.ConsumerInfo) string {
	if info == nil {
		return "no consumer info was read"
	}
	return describeCopies(info.Config.Replicas, info.Cluster)
}

// describeCopies is the line both describers print: the copies the configuration asks for, and
// the state of every copy the cluster reports (describeCluster). Go gives a type parameter no way
// to reach those two fields, so the two describers stay and share this.
func describeCopies(configured int, cluster *natsgo.ClusterInfo) string {
	return fmt.Sprintf("%d copies configured, %s", configured, describeCluster(cluster))
}

// describeCluster names every peer the cluster reports and the state settled reads: the leader,
// when it took the lead (LeaderSince, "none" while it takes no write yet: leaderServes), and each
// replica's name, whether it is current with the leader, whether it is offline, how long since it
// was last active and how far behind it is. A wait that ran out prints this because printing the
// info itself prints the ClusterInfo as an address, so no CI log of a failed wait could name the
// peer that was behind.
func describeCluster(cluster *natsgo.ClusterInfo) string {
	if cluster == nil {
		return "the server reported no cluster for it"
	}
	peers := make([]string, 0, len(cluster.Replicas))
	for _, peer := range cluster.Replicas {
		if peer == nil {
			peers = append(peers, "a nil peer")
			continue
		}
		peers = append(peers, fmt.Sprintf("%s current=%t offline=%t active=%s lag=%d",
			peer.Name, peer.Current, peer.Offline, peer.Active, peer.Lag))
	}
	since := "none"
	if cluster.LeaderSince != nil {
		since = cluster.LeaderSince.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%d copies reported, leader %q since %s, replicas [%s]",
		Copies(cluster), cluster.Leader, since, strings.Join(peers, "; "))
}

// infoRead is one read of a wait that reads an info, awaitInfo's or heldBeforeUpdate's: the info it
// read and the error it drew, and the failure of a wait that ran out prints what the describer says
// of that info and that error. heldBeforeUpdate's describer names only the stream it reads, since
// that wait asks for no fact of the info, only for a read answered about the stream.
type infoRead[T any] struct {
	info     *T
	err      error
	describe func(*T) string
}

func (r infoRead[T]) String() string { return fmt.Sprintf("%s (%v)", r.describe(r.info), r.err) }

// AwaitReply sends a fixture's request until it is answered, and returns the answer's error, nil
// for a success. send makes one send, each request of it bounded by the wait it is given
// (readWait), also where one send makes several requests, as nats.go's AddConsumer reads the
// consumer before it creates it. A send that drew no answer within that wait, or the 503 with error
// code 10008 a member answers while it knows no leader of the meta group or of the stream's or
// consumer's own group (readLost), is sent again. Every other answer, a refusal among them, ends the
// wait and is returned as it came. The wait's one bound is the test's deadline (until).
func AwaitReply(t testing.TB, what string, send func(time.Duration) error) error {
	t.Helper()
	return until(t, boundOf(t), what+" to be answered", func() (error, bool) {
		err := send(readWait)
		return err, !readLost(err)
	})
}

// awaitInfo reads an info, until the end of a wait on a server's own fact (until, testDeadline),
// until a read succeeds and done holds for it, and returns that info. Each caller bounds its read
// by readWait, whatever the wait of the context it was given, so a read sent across a leader change
// that draws no answer is sent again: a member that still counts a stream's or a consumer's leader
// that is gone answers nothing for it (nats-server v2.15.1, jsStreamInfoRequest,
// jsConsumerInfoRequest, isGroupLeaderless). The failure of a wait that ran out prints what describe
// says of the info it read last and the last error.
func awaitInfo[T any](t testing.TB, what string, read func() (*T, error), done func(*T) bool, describe func(*T) string) *T {
	t.Helper()
	return until(t, boundOf(t), what, func() (infoRead[T], bool) {
		info, err := read()
		return infoRead[T]{info: info, err: err, describe: describe}, err == nil && done(info)
	}).info
}

// StreamWrites records every stream create, update and delete a JetStream account's clients ask
// for, and each request of a verb its watch also names (WatchStreamWrites). Requests for a
// bucket's stream (KV_<bucket>) reach the subscriber too.
type StreamWrites struct {
	conn  *natsgo.Conn
	sub   *natsgo.Subscription
	verbs []string
}

// WatchStreamWrites starts recording the stream writes asked of the account uri connects to, a
// lone server's (Start) or a test's own (URL), until the test ends: each create, update and
// delete, and each request of a verb also names, such as "PURGE", for a test that holds a call to
// remove nothing either.
func WatchStreamWrites(t testing.TB, uri string, also ...string) *StreamWrites {
	t.Helper()
	conn := Connect(t, uri)
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync("$JS.API.STREAM.*.*")
	if err != nil {
		t.Fatalf("watch stream writes: %v", err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("watch stream writes: %v", err)
	}
	return &StreamWrites{conn: conn, sub: sub, verbs: append([]string{"CREATE", "UPDATE", "DELETE"}, also...)}
}

// Take returns the subjects of the writes asked since the last Take. Each request reached the
// subscription before the server answered it, so the flush, a round trip after the writer's
// answer, leaves every one queued here.
func (w *StreamWrites) Take(t testing.TB) []string {
	t.Helper()
	if err := w.conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the stream-write watch: %v", err)
	}
	var subjects []string
	for {
		msg, err := w.sub.NextMsg(50 * time.Millisecond)
		if err != nil {
			return subjects
		}
		if slices.ContainsFunc(w.verbs, func(verb string) bool { return strings.HasPrefix(msg.Subject, "$JS.API.STREAM."+verb+".") }) {
			subjects = append(subjects, msg.Subject)
		}
	}
}
