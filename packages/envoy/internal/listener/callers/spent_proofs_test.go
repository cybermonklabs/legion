package callers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSpentProofsRefuseAProofTheBucketAlreadyHolds(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	js, err := client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	open := func() *spentProofs {
		kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, js, &natsgo.KeyValueConfig{
			Bucket: bus.DPoPProofBucket, TTL: spentProofRetention, Storage: natsgo.FileStorage, Replicas: 1,
		})
		if err != nil {
			t.Fatalf("open %s: %v", bus.DPoPProofBucket, err)
		}
		return newSpentProofs(kv)
	}
	first, second := open(), open()
	ctx := testwait.Context(t)
	expiry := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	used, err := first.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/send", expiry)
	if err != nil || used {
		t.Fatalf("the first sight of a proof = (%t, %v), want (false, nil)", used, err)
	}
	used, err = second.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/send", expiry)
	if err != nil || !used {
		t.Fatalf("the same proof at the other listener = (%t, %v), want (true, nil)", used, err)
	}
	used, err = second.CheckAndSetDPoPProofUsed(ctx, "jti-rig-1", "jkt", "", "POST", "http://127.0.0.1:9020/v1/messages/publish", expiry)
	if err != nil || used {
		t.Fatalf("the same jti on another target URI = (%t, %v), want (false, nil)", used, err)
	}
	status, err := first.handle.Load().Status()
	if err != nil {
		t.Fatalf("read the bucket's status: %v", err)
	}
	if status.TTL() != spentProofRetention {
		t.Fatalf("the bucket's TTL = %s, want %s", status.TTL(), spentProofRetention)
	}
}

func TestBrokerTokensRefuseABusWithNoJetStream(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "", nil, true)
	conn, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatalf("connect to a bus with no JetStream: %v", err)
	}
	t.Cleanup(conn.Close)

	tokens := NewBrokers(BrokerConfig{
		BrokerURL:        "https://broker.example",
		AccountTokenFile: "/var/run/secrets/broker/token",
		Origin:           callerstest.Origin,
	})
	err = tokens.open(t.Context(), conn, 1)
	if err == nil {
		t.Fatal("a listener took broker tokens on a bus with no JetStream")
	}
	if !strings.Contains(err.Error(), EnvBrokerURL) || !strings.Contains(err.Error(), bus.DPoPProofBucket) {
		t.Fatalf("the refusal = %q, want it to name %s and %s", err, EnvBrokerURL, bus.DPoPProofBucket)
	}
	if tokens.verifier.Load() != nil {
		t.Fatal("the credential is live after its bucket could not be opened")
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	request.Host = "127.0.0.1:9020"
	request.Header.Set("Authorization", "DPoP some-access-token")
	Admit(Auth{Brokers: tokens, Logger: logging.NewWithWriter("test-machine", &logtest.Buffer{})},
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })).
		ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}
