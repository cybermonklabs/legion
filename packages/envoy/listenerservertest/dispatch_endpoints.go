package listenerservertest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// WithDispatchEndpoints has the listener serve its endpoints for Dispatch beside its routes, and keep a
// presence record of each session that registers (DispatchSessions).
func WithDispatchEndpoints() Option {
	return func(s *settings) { s.dispatchEndpoints = true }
}

func provisionDispatchEndpoints(t *testing.T, natsURL string) {
	t.Helper()
	js := bustest.Client(t, natsURL).JS()
	private, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivateProjectsBucket})
	if err != nil {
		t.Fatalf("create %s: %v", bus.PrivateProjectsBucket, err)
	}
	// The endpoints answer nothing of a session before this mark.
	if _, err := private.Put(bus.PrivateProjectsSyncedKey, []byte("2027-01-01T00:00:00Z")); err != nil {
		t.Fatalf("mark %s as complete: %v", bus.PrivateProjectsBucket, err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.PresenceBucket}); err != nil {
		t.Fatalf("create %s: %v", native.PresenceBucket, err)
	}
}

// DispatchSessions asks the listener's endpoints and reads the presence records, as Dispatch does, and
// returns once the listener serves those endpoints.
func (s *Server) DispatchSessions(t testing.TB) *envoybus.DispatchSessions {
	t.Helper()
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the listener to serve its endpoints for Dispatch", func() (string, bool) {
		status, answer, err := s.call(reading, http.MethodGet, "/healthz", nil)
		if err != nil {
			return err.Error(), false
		}
		var health listenerwire.Health
		_ = json.Unmarshal(answer, &health)
		return fmt.Sprintf("status %d %.300s", status, answer), health.DispatchEndpoints != nil && *health.DispatchEndpoints
	})
	sessions, err := envoybus.ConnectDispatchSessions(t.Name(), []string{s.natsURL}, testnats.SeedOnly(""), natsgrant.DispatchEndpointsReplyPrefix(machineID), machineID)
	if err != nil {
		t.Fatalf("connect to the listener's endpoints for Dispatch: %v", err)
	}
	t.Cleanup(sessions.Close)
	if err := sessions.AwaitReplies(testwait.Context(t)); err != nil {
		t.Fatalf("await the replies of the listener's endpoints for Dispatch: %v", err)
	}
	return sessions
}

// RecordIdentity records whose registration sessionID's last one was, with the key and the proof that it
// came under, as a registration under a broker's token does.
func (s *Server) RecordIdentity(t testing.TB, sessionID, principal, keyThumbprint, proofHash string) {
	t.Helper()
	ctx := testwait.Context(t)
	known, err := session.OpenKnownSessions(ctx, s.client.Connection(), session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known sessions: %v", err)
	}
	record, found, err := known.Read(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read the record of %s: found %t (%v)", sessionID, found, err)
	}
	admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
	if err != nil {
		t.Fatalf("admit %s's registration as %q: %v", sessionID, principal, err)
	}
	record.Principal, record.KeyThumbprint, record.ProofHash = principal, keyThumbprint, proofHash
	if err := known.RecordRegistrationWithin(ctx, admission, record, nil); err != nil {
		t.Fatalf("record %s's registration as %q: %v", sessionID, principal, err)
	}
}

// RecordHandover records that successor took role over from previous.
func (s *Server) RecordHandover(t testing.TB, role, previous, successor string) {
	t.Helper()
	if err := s.client.WriteTakeoverRecord(testwait.Context(t), bus.HandoverSubject(role, previous, successor), bus.TakeoverRecord{ClaimedAt: 1}); err != nil {
		t.Fatalf("record the handover of %s from %s to %s: %v", role, previous, successor, err)
	}
}

// RecordLegionAgent records sessionID as the agent that holds role on issue for a Legion daemon that
// answers, so that a message to the session is the daemon's to hand over.
func (s *Server) RecordLegionAgent(t testing.TB, sessionID, issue, role string) {
	t.Helper()
	const project = "infra"
	ctx := testwait.Context(t)
	agents, err := legionagents.Open(ctx, s.client.Connection(), legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the Legion agents: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: sessionID, LegionProject: project, Issue: issue, Role: role, RoleToken: legionclaim.RoleToken(project, issue, role),
		Title: "Legion " + role + " · " + issue, Harness: "omp", StartedAt: "2027-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("record the Legion agent %s: %v", sessionID, err)
	}
	if _, err := agents.PutProject(ctx, project, legionagents.Project{Answering: true, UpdatedAt: "2027-01-01T00:00:00Z"}); err != nil {
		t.Fatalf("record that the daemon of %s answers: %v", project, err)
	}
}
