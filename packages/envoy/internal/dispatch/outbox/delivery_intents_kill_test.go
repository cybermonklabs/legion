//go:build testhooks

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// relayKillCopyEnv marks the copy of this test binary one of the three kill tests starts, and
// carries what the copy relays on (relayKillMarker, as JSON). Only those tests read it, each in the
// copy that -test.run names it alone.
const relayKillCopyEnv = "DISPATCH_TEST_RELAY_KILL_COPY"

// relayKillMarker is what the copy relays on: the parent's database, the front of its stand-in
// listener, and the point its relay kills itself at.
type relayKillMarker struct {
	Database string `json:"database"`
	Listener string `json:"listener"`
	Point    string `json:"point"`
}

// The points a copy's relay kills itself at.
const (
	// killAtFirstRelay: the copy holds the publisher hold and its first pass has reached the
	// intent, and the relay is killed as the outbox calls it, before it does anything: after the
	// write's commit, before the relay's first act on the intent.
	killAtFirstRelay = "the relay's first call"
	// killAfterSend: the listener has answered the relay's send, and its settle has not run
	// (depsHooks.afterIntentSend).
	killAfterSend = "afterIntentSend"
	// killAfterSettle: the relay's settle has committed, and the batch's record has not run
	// (depsHooks.afterIntentSettle).
	killAfterSettle = "afterIntentSettle"
)

// The lines the copy writes on its standard output, the one channel a process killed at once
// leaves its parent: the kill point and the intent it held, written just before the copy sends
// itself SIGKILL, and the copy's word that it had no relay to run.
const (
	relayKillAt      = "relay kill copy: killed at "
	relayKillNoRelay = "relay kill copy: the API server's Background has no RelayIntent"
)

// relayKillGuard is the copy's -test.timeout, a hang guard only: the copy builds one server and
// runs one outbox until its relay reaches its kill point, which takes seconds, and ends in its own
// SIGKILL before any bound of its own.
const relayKillGuard = 3 * time.Minute

// TestAKillAfterTheCommitDeliversTheMentionOnce: a process killed after a comment's write
// committed its mention's delivery intent, and before its relay did anything with it, leaves the
// mention to the next relay, which delivers it once (dispatch://INFRA-7343, R2, "a kill at any
// point delivers each intent once"; plan v9, W1). The copy of this binary holds the publisher hold
// and is killed as its outbox first calls its relay.
func TestAKillAfterTheCommitDeliversTheMentionOnce(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(relayKillCopyEnv); encoded != "" {
		relayUntilKilled(t, encoded)
		return
	}
	killTheRelay(t, "TestAKillAfterTheCommitDeliversTheMentionOnce", killAtFirstRelay, []string{sendStored})
}

// TestAKillAfterTheSendBeforeItsOutcomeDeliversTheMentionOnce: a process killed after the listener
// answered its relay's send of a mention and before the settle recorded that answer leaves the
// attempt pending under its claim, and the next relay sends it again under the same idempotency
// key, which the listener answers duplicate: the session holds one copy, and the attempt and the
// intent settle once (dispatch://INFRA-7343, R2; plan v9, W1, Decision 1's one key per delivery).
func TestAKillAfterTheSendBeforeItsOutcomeDeliversTheMentionOnce(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(relayKillCopyEnv); encoded != "" {
		relayUntilKilled(t, encoded)
		return
	}
	killTheRelay(t, "TestAKillAfterTheSendBeforeItsOutcomeDeliversTheMentionOnce", killAfterSend, []string{sendStored, sendDuplicate})
}

// TestAKillAfterTheOutcomeSendsNothingMore: a process killed after its relay's settle committed a
// mention's outcome, and before the batch recorded its event, leaves the event to the next relay,
// whose batch finds the intent settled and sends the mention nothing more (dispatch://INFRA-7343,
// R2; plan v9, W1).
func TestAKillAfterTheOutcomeSendsNothingMore(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(relayKillCopyEnv); encoded != "" {
		relayUntilKilled(t, encoded)
		return
	}
	killTheRelay(t, "TestAKillAfterTheOutcomeSendsNothingMore", killAfterSettle, []string{sendStored})
}

// killTheRelay is the parent's run of one kill test, named test: a person's comment mentioning
// s-kill is written through this test's API server, with no relay running, and commits its intent.
// A copy of this binary (docs/testing.md, "A Go test that starts a copy of its own test binary":
// -test.run names test alone, which reads its marker) runs an API server and an outbox of its own
// over the same database and the same stand-in listener, whose relay sends the copy SIGKILL at
// point. The parent then runs a fresh relay. The stand-in applies the listener's rule, one stored
// copy per agent.<session>.<idempotency key> and a repeat answered duplicate, and wantSends is
// what it answered each send of the mention, the copy's and the fresh relay's, in order. Once the
// fresh relay has settled the intent and published the comment's event, s-kill's subject holds the
// mention once, under the mention's key; the log holds one comment.delivery receipt of the
// attempt; and the attempt and the intent are sent.
func killTheRelay(t *testing.T, test, point string, wantSends []string) {
	t.Helper()
	listener := newStandInListener(t, map[string]string{"s-kill": answersStored}, nil)
	rig := newRelayRig(t, listener)
	comment := rig.mention(t, "A mention whose relay is killed at "+point+" ("+uuid.NewString()+")", nil, "session:s-kill")
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	rig.requireRelay(t)
	key := model.CommentMentionIdempotencyKey(comment, "session:s-kill", "steer", 1)
	if intent.DedupeID != key {
		t.Fatalf("the mention's intent carries the dedupe id %q, want the attempt's own key %q (plan v9, D2)", intent.DedupeID, key)
	}

	encoded, err := json.Marshal(relayKillMarker{Database: rig.database.Pool.Config().ConnString(), Listener: listener.url, Point: point})
	if err != nil {
		t.Fatalf("encode the copy's marker: %v", err)
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], relayKillGuard, "^"+test+"$", relayKillCopyEnv+"="+string(encoded))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !diedOfSIGKILL(exit) {
		t.Fatalf("the copy ended (%v) rather than being killed at %s:\nstdout:\n%s\nstderr:\n%s", err, point, stdout, stderr)
	}
	killed, ok := markedLine(stdout, relayKillAt)
	if want := point + " " + intent.ID; !ok || killed != want {
		t.Fatalf("the copy was killed at %q, want %q:\nstdout:\n%s\nstderr:\n%s", killed, want, stdout, stderr)
	}
	t.Logf("the copy's relay was killed at %s holding intent %s; the stand-in took %v", point, intent.ID, listener.allSends())

	_, atRest := rig.runRelay(t, nil)
	event := eventOfPost(t, rig.database, "comment.created", comment)
	settled := awaitIntentSettled(t, rig.database, intent.ID)
	waitFor(t, fmt.Sprintf("the comment's event %d published by the fresh relay", event), func() bool {
		return publishedAt(t, rig.database, event) != nil
	})
	atRest("the fresh relay resting once it published the comment's event")

	var answered []string
	for _, send := range listener.sendsUnder(key) {
		answered = append(answered, send.answered)
	}
	if fmt.Sprint(answered) != fmt.Sprint(wantSends) {
		t.Fatalf("the stand-in answered the mention's sends %v, want %v: %v", answered, wantSends, listener.sendsUnder(key))
	}
	stored := countOfCopies(listener.lanes.of("s-kill"), sendOf(key))
	if lane := listener.lanes.of("s-kill"); stored != 1 || lane[indexOf(lane, sendOf(key))].key != contracts.AgentSendDedupeKey("s-kill", key) {
		t.Fatalf("s-kill's subject holds %+v, want the mention once, under %q", lane, contracts.AgentSendDedupeKey("s-kill", key))
	}
	if receipts := commentReceipts(t, rig.database, comment, "session:s-kill", 1); receipts != 1 {
		t.Fatalf("the log holds %d comment.delivery receipts of the mention's attempt 1, want 1: the attempt settled once", receipts)
	}
	if attempt := commentAttempt(t, rig.database, comment, "session:s-kill", 1); attempt.state != model.DeliveryStateSent {
		t.Fatalf("the mention's attempt 1 reads %s (error %v), want sent", attempt.state, attempt.failure)
	}
	if settled.State != model.IntentSent || settled.SettledAt == nil {
		t.Fatalf("the mention's intent settled as %+v, want sent with its settle time", settled)
	}
}

// relayUntilKilled is the copy's run: on the parent's database, through the parent's stand-in
// listener, it runs an API server and an outbox whose relay is that server's, and has the relay
// write the kill point and the intent on its standard output and send the copy SIGKILL at the
// marker's point. A copy whose relay never reaches its point fails at its hang guard, as a test
// does.
func relayUntilKilled(t *testing.T, encoded string) {
	var marker relayKillMarker
	if err := json.Unmarshal([]byte(encoded), &marker); err != nil {
		t.Fatalf("decode the copy's marker %s: %v", relayKillCopyEnv, err)
	}
	database, err := store.Open(context.Background(), marker.Database)
	if err != nil {
		t.Fatalf("open the parent's database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	broker := events.NewBroker()
	_, background := relayAPI(t, database, broker, marker.Listener)
	if background.RelayIntent == nil {
		if _, err := fmt.Fprintln(os.Stdout, relayKillNoRelay); err != nil {
			t.Errorf("print the missing relay for the parent: %v", err)
		}
		t.Fatal("the API server's Background has no RelayIntent: the relay is dispatch://INFRA-7343's W4")
	}
	kill := func(intent model.DeliveryIntent) {
		if _, err := fmt.Fprintf(os.Stdout, "%s%s %s\n", relayKillAt, marker.Point, intent.ID); err != nil {
			t.Errorf("print the kill point for the parent: %v", err)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			t.Errorf("send the copy SIGKILL: %v", err)
		}
		select {}
	}
	relay := background.RelayIntent
	if marker.Point == killAtFirstRelay {
		relay = func(_ context.Context, intent model.DeliveryIntent, _ *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
			kill(intent)
			return model.IntentOutcome{}, nil
		}
	}
	outbox := New(Deps{
		Store: database, Publisher: &lanePublisher{lanes: newAgentLanes()}, Broker: broker, Listen: database.Pool.Listener,
		Intents: relay,
	})
	switch marker.Point {
	case killAfterSend:
		outbox.deps.afterIntentSend = kill
	case killAfterSettle:
		outbox.deps.afterIntentSettle = kill
	}
	t.Cleanup(runOn(t, outbox))
	testwait.Receive(t, "the copy's relay to reach its kill point, "+marker.Point, make(chan struct{}))
}

// diedOfSIGKILL reports whether the process exit names ended on SIGKILL.
func diedOfSIGKILL(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// markedLine is the rest of the first line of output that starts with prefix, and whether one does.
func markedLine(output, prefix string) (string, bool) {
	for line := range strings.Lines(output) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSuffix(rest, "\n"), true
		}
	}
	return "", false
}
