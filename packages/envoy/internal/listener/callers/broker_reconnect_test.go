package callers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBrokerTokensAreCheckedOnAReplacedConnection(t *testing.T) {
	t.Parallel()
	const token = "access-token-replaced-connection"
	for _, row := range []struct {
		name          string
		replace, late bool
	}{
		{name: "a connection replaced after the hook was registered", replace: true},
		{name: "a connection replaced before the hook was registered", replace: true, late: true},
		{name: "a hook run on the same connection keeps the store's handle"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := ciphertokentest.NewStubBroker(t)
			caller := ciphertokentest.NewCaller(t)
			broker.Says(token, callerstest.SessionAnswer("ses_replaced", "person@example.com", caller.JKT()))
			accountFile := filepath.Join(t.TempDir(), "account-token")
			if err := os.WriteFile(accountFile, []byte("listener-account-token\n"), 0o600); err != nil {
				t.Fatalf("write the listener's own account token: %v", err)
			}
			logs := &cmdtest.LockedBuffer{}
			logger := logging.NewWithWriter("test-machine", logs)
			client := parttest.Client(t)
			tokens := NewBrokers(BrokerConfig{BrokerURL: broker.Server.URL, AccountTokenFile: accountFile, Origin: callerstest.Origin})
			if err := tokens.open(t.Context(), client.Connection(), 1); err != nil {
				t.Fatalf("open the spent-proof bucket: %v", err)
			}
			handler := Admit(Auth{Brokers: tokens, Logger: logger}, callerstest.NoContent)
			built := tokens.verifier.Load()
			began := time.Now()
			kept := listenerBrokerTokensOver(t, broker.Server.URL, tokens.proofs, func(o *ciphertoken.Options) {
				o.Now = func() time.Time { return began }
			}).verifier.Load()
			tokens.verifier.Store(kept)
			present := func(request *http.Request, want int, what string) {
				t.Helper()
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request.Clone(t.Context()))
				if recorder.Code != want {
					t.Fatalf("%s = %d %s, want %d:\n%s", what, recorder.Code, recorder.Body, want, logs.String())
				}
			}
			newProof := func() *http.Request {
				return callerstest.BrokerRequest(t, caller, http.MethodGet, "/v1/sessions", token, "")
			}
			saved := newProof()
			present(saved, http.StatusNoContent, "a valid token with a new proof before anything happened to the connection")
			asked, handle := broker.Count(), tokens.proofs.handle.Load()
			follow := func() {
				client.AddReconnectHook(tokens.Reconnect)
				if err := tokens.Reconnect(t.Context(), client.Connection()); err != nil {
					t.Fatalf("move the store to the client's current connection: %v", err)
				}
			}

			if !row.late {
				follow()
			}
			if row.replace {
				closed, hooked := client.Connection(), client.HookedConnectionEvents()
				closed.Close()
				testwait.Until(t, "the client to replace its closed connection and run its reconnect hooks", func() (uint64, bool) {
					current, runs := client.ConnectedConn(), client.HookedConnectionEvents()
					return runs, current != nil && current != closed && runs > hooked
				})
			} else if err := tokens.Reconnect(t.Context(), client.Connection()); err != nil {
				t.Fatalf("the hook on the connection the store opened on = %v, want nil", err)
			}
			if row.late {
				follow()
			}
			if moved := tokens.proofs.handle.Load() != handle; moved != row.replace {
				t.Fatalf("the store's handle was opened again: %t, want %t", moved, row.replace)
			}
			if current := tokens.proofs.handle.Load().Conn(); current != client.Connection() {
				t.Fatalf("the store's handle is on connection %p, want the client's own %p", current, client.Connection())
			}
			present(newProof(), http.StatusNoContent, "a valid token with a new proof on the client's current connection")
			if again := broker.Count(); again != asked {
				t.Fatalf("the broker was asked %d more times about a token it had answered for, want its kept answer used", again-asked)
			}
			if tokens.verifier.Load() != kept {
				t.Fatal("the verifier was replaced, and its introspection cache, limiter and gauge with it")
			}
			present(saved, http.StatusUnauthorized, "the proof used before the hook ran, presented again after it")
			if _, err := built.Verify(t.Context(), newProof()); err != nil {
				t.Fatalf("the verifier the start built refused a valid token with a new proof: %v", err)
			}
		})
	}
}

type movedDuringCreate struct {
	jetstream.KeyValue
	move func()
}

func (k *movedDuringCreate) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	k.move()
	return 1, nil
}

func TestAProofRecordedWhileTheStoreMovesKeepsItsOwnHandle(t *testing.T) {
	t.Parallel()
	recording, current := &movedDuringCreate{}, &movedDuringCreate{}
	proofs := newSpentProofs(bus.NewKeyValue(lostCreate{}, recording, nil))
	recording.move = func() {
		kv := bus.NewKeyValue(lostCreate{}, current, nil)
		proofs.handle.Store(&kv)
	}
	spend := &proofSpend{}
	spent, err := proofs.CheckAndSetDPoPProofUsed(withProofSpend(t.Context(), spend), "jti-recorded-during-a-move", "", "", http.MethodGet, callerstest.Origin+"/v1/sessions", time.Time{})
	if err != nil || spent {
		t.Fatalf("record a proof while the store moves = (%t, %v), want (false, nil)", spent, err)
	}
	if proofs.handle.Load().WatchHandle() != current {
		t.Fatal("the store did not move while the proof was recorded")
	}
	if spend.kv.WatchHandle() != recording {
		t.Fatal("the proof is given back on the store's new handle, want the one that recorded it")
	}
}

type lostCreate struct {
	nats.KeyValue
	code nats.ErrorCode
}

func (lostCreate) Bucket() string { return bus.DPoPProofBucket }

func (k lostCreate) Create(string, []byte) (uint64, error) {
	return 0, &nats.APIError{Code: http.StatusBadRequest, ErrorCode: k.code, Description: "wrong last sequence"}
}
