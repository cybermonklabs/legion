package startup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsversion"
)

// The start retries what a later attempt can get past, NATS not answering or not ready yet, and
// ends on anything else: a refused credential or a configuration the connect refuses before it
// dials would fail every attempt the same way. A server that ended the handshake because the
// CONNECT came after its auth_timeout, a slow link's doing, is one a later dial gets past, and so
// is the version read an owning client's ensure makes finding its connection closed
// (natsversion.ConnectedVersion, which wraps nats.ErrConnectionClosed there), and a request the bus
// names as sent while nats.go reconnects its connection (bus.ErrReconnecting), whatever nats.go's
// own words for it: a KV lookup's is that the server is too old for KV, since a connection that is
// reconnecting reports no server version.
func TestTheStartRetriesOnlyNATSConnectionErrors(t *testing.T) {
	t.Parallel()
	closed := testnats.Connect(t, testnats.URL(t))
	closed.Close()
	_, closedVersion := natsversion.ConnectedVersion(context.Background(), closed)
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{name: "connection closed during the handshake", err: io.EOF, retry: true},
		{name: "no server answered", err: natsgo.ErrNoServers, retry: true},
		{name: "a request timed out", err: fmt.Errorf("open bucket: %w", natsgo.ErrTimeout), retry: true},
		{name: "a JetStream request ran out of time", err: context.DeadlineExceeded, retry: true},
		{name: "no responders", err: natsgo.ErrNoResponders, retry: true},
		{name: "JetStream temporarily unavailable", err: &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}, retry: true},
		{name: "the server ended the handshake at its auth timeout", err: serverProtocolError("Authentication Timeout"), retry: true},
		{name: "the version read found the connection closed", err: closedVersion, retry: true},
		{name: "a request sent while nats.go reconnects", err: fmt.Errorf("open envoy_listener KV bucket: KV_envoy_listener STREAM.INFO: bus: %w: %w", bus.ErrReconnecting, bus.ErrNoServerVersion), retry: true},
		{name: "an answer that belongs to another request", err: fmt.Errorf("open bucket: %w", bus.ErrOtherAnswer), retry: true},
		{name: "a refused credential", err: natsgo.ErrAuthorization},
		{name: "a remote NATS refused", err: fmt.Errorf("%w: nats.example.test", bus.ErrRemoteNATS)},
		{name: "a JetStream refusal", err: &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10058, Description: "stream name already in use"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := natsConnectionError(tc.err); got != tc.retry {
				t.Fatalf("natsConnectionError(%v) = %t, want %t", tc.err, got, tc.retry)
			}
		})
	}
}

type serverProtocolError string

func (e serverProtocolError) Error() string { return "nats: " + string(e) }

func (e serverProtocolError) Is(target error) bool {
	return strings.ToLower(e.Error()) == target.Error()
}

// Each class of a step's failures doubles a wait of its own from refusedRetryFirst up to
// refusedRetryCap, so a refusal of one kind that follows another's waits from the first wait
// again.
func TestEachStartClassBacksOffOnItsOwnWait(t *testing.T) {
	t.Parallel()
	backoff := newStartBackoff(clock.Real())
	for i, step := range []struct {
		class startClass
		want  time.Duration
	}{
		{classGrantRefused, time.Second},
		{classGrantRefused, 2 * time.Second},
		{classConnectionLimit, time.Second},
		{classGrantRefused, 4 * time.Second},
		{classOther, time.Second},
		{classAccountState, time.Second},
	} {
		if got := backoff.take(step.class); got != step.want {
			t.Fatalf("wait %d, class %d = %s, want %s", i+1, step.class, got, step.want)
		}
	}
	capped := newRefusedBackoff(16 * time.Second)
	for _, want := range []time.Duration{16 * time.Second, refusedRetryCap, refusedRetryCap} {
		if got := capped.take(); got != want {
			t.Fatalf("a backoff from 16 s waits %s, want %s", got, want)
		}
	}
}

func TestTheStartRuleClassifiesEachFailureInOneOrder(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("%w: Permissions Violation for Publish to %q", natsgo.ErrPermissionViolation, "$JS.API.STREAM.UPDATE.KV_"+bus.CIStateBucket)
	start := New(Config{Replicas: 3})
	store := func(after error) Step {
		return start.storeStep("CI store", []string{bus.CIStateBucket}, &storeTry{after: after})
	}
	connect := start.ConnectStep()
	spentProof := start.spentProofStep(&stepConn{})
	ciCopies := start.ReadStep(WebhookListenerGrant, "CI copies stream", "ENVOY_CI_COPIES", "open the CI copy stream identity")
	noPeers := &natsgo.APIError{Code: http.StatusInternalServerError, ErrorCode: 10005, Description: "no suitable peers for placement"}
	maxStreams := &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10027, Description: "maximum number of streams reached"}
	serverFailed := &natsgo.APIError{Code: http.StatusInternalServerError, ErrorCode: 10051, Description: "stream read failed"}
	readRefused := func(stream string) error {
		return fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, "$JS.API.STREAM.INFO."+stream, natsgo.ErrPermissionViolation)
	}
	for _, row := range []struct {
		name string
		step Step
		err  error
		want startClass
	}{
		{name: "a store open answered from the cluster's state beside a refusal of its bucket", step: store(refusal), err: noPeers, want: classClusterState},
		{name: "a store open that ran out of time beside a refusal of its bucket", step: store(refusal), err: natsgo.ErrTimeout, want: classGrantRefused},
		{name: "a store open the account's limit refused", step: store(nil), err: maxStreams, want: classAccountState},
		{name: "a store open nothing answered", step: store(nil), err: natsgo.ErrTimeout, want: classUnreachable},
		{name: "a store open the server refused as asked", step: store(nil), err: &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10058, Description: "stream name already in use"}, want: classOther},
		{name: "the main connect a connection limit refused", step: connect, err: natsgo.ErrMaxAccountConnectionsExceeded, want: classConnectionLimit},
		{name: "the main connect's stream refused by the grant", step: connect, err: fmt.Errorf("ensure stream: %w", bus.ErrPublishDenied), want: classGrantRefused},
		{name: "the main connect's stream answered from the cluster's state", step: connect, err: noPeers, want: classClusterState},
		{name: "the main connect refused at its last try", step: connect, err: natsgo.ErrAuthorization, want: classCredentialRefused},
		{name: "the main connect refused at its last try beside a NATS that did not answer", step: connect, err: fmt.Errorf("%w: %w", natsgo.ErrAuthorization, natsgo.ErrNoServers), want: classCredentialRefused},
		{name: "the main connect nothing answered after an earlier refusal", step: connect, err: fmt.Errorf("%w (last refusal of the credential: %w)", natsgo.ErrNoServers, natsgo.ErrAuthorization), want: classUnreachable},
		{name: "the main connect a connection limit refused after an earlier refusal", step: connect, err: fmt.Errorf("%w (last refusal of the credential: %w)", natsgo.ErrMaxConnectionsExceeded, natsgo.ErrAuthorization), want: classConnectionLimit},
		{name: "the spent-proof bucket answered from the cluster's state", step: spentProof, err: noPeers, want: classClusterState},
		{name: "the spent-proof bucket refused by the grant", step: spentProof, err: fmt.Errorf("ensure bucket: %w", bus.ErrPublishDenied), want: classGrantRefused},
		{name: "the spent-proof bucket the account's limit refused", step: spentProof, err: maxStreams, want: classAccountState},
		{name: "the spent-proof bucket nothing answered", step: spentProof, err: natsgo.ErrTimeout, want: classUnreachable},
		{name: "the CI copies stream's identity nothing answered", step: ciCopies, err: fmt.Errorf("read ENVOY_CI_COPIES stream identity: %w", context.DeadlineExceeded), want: classUnreachable},
		{name: "the CI copies stream's identity answered from the cluster's state", step: ciCopies, err: noPeers, want: classClusterState},
		{name: "the CI copies stream's identity refused by the grant", step: ciCopies, err: readRefused("ENVOY_CI_COPIES"), want: classGrantRefused},
		{name: "the CI copies stream's identity the server failed", step: ciCopies, err: serverFailed, want: classAccountState},
		{name: "the CI copies stream's identity with no creation time", step: ciCopies, err: errors.New("ENVOY_CI_COPIES stream info has no valid creation time"), want: classOther},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.step.classify(row.err).class; got != row.want {
				t.Fatalf("classify(%v) = %d, want %d", row.err, got, row.want)
			}
		})
	}
}

// JetStream's "temporarily unavailable" (JSClusterNotAvailErr, 10008), what a routine JetStream
// leader change answers until its election ends, is logged at WARN for its first 30 s
// (clusterUnavailableWarnFor) and at ERROR at each try after, on the backoff of every answer of
// the cluster's state. The main connect here meets eight such answers on a fake clock that moves
// to each wait the start arms, so the row waits no wall time: five WARN lines with waits of 1 s,
// 2 s, 4 s, 8 s and 16 s, each under 30 s after the first answer, then three ERROR lines with a
// wait of 30 s, each 30 s or more after it, and the start returns what its ninth try opened.
// TestAListenerWhoseJetStreamIsTemporarilyUnavailableWarnsAndStaysUnready shows a real member
// answering 10008 to a listener process.
func TestAStartAnsweredTemporarilyUnavailableWarnsForThirtySecondsThenErrsAtEachTry(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	logs := &cmdtest.LockedBuffer{}
	step := New(Config{Logger: logging.NewWithWriter("test", logs), Replicas: 3}).ConnectStep()
	step.Clock = fake
	unavailable := &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: natsgo.JSErrCodeJetStreamNotAvailable, Description: "JetStream system temporarily unavailable"}
	var tried []time.Time
	opened := Run(step, func() (string, error) {
		tried = append(tried, fake.Now())
		if len(tried) <= 8 {
			return "", unavailable
		}
		return "opened", nil
	})
	if opened != "opened" || len(tried) != 9 {
		t.Fatalf("the start returned %q after %d tries, want what its ninth try opened", opened, len(tried))
	}
	answers := parttest.Lines(logs.String(), clusterStateLine, map[string]any{"stream": bus.Stream, "code": float64(natsgo.JSErrCodeJetStreamNotAvailable)})
	if len(answers) != 8 {
		t.Fatalf("the start logged %d %q lines for eight answers of 10008, want one each:\n%s", len(answers), clusterStateLine, logs.String())
	}
	for index, record := range answers {
		since := tried[index].Sub(tried[0])
		level, wait := "WARN", []string{"1s", "2s", "4s", "8s", "16s", "30s", "30s", "30s"}[index]
		if index >= 5 {
			level = "ERROR"
		}
		if record["level"] != level || record["retry_in"] != wait || (level == "WARN") != (since < clusterUnavailableWarnFor) {
			t.Fatalf("answer %d, %s after the first = %v, want %s with retry_in %s", index+1, since, record, level, wait)
		}
	}
}
