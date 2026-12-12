package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMixtureRequiresTheExactReviewedDigestBeforeFilling(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(mixtureFixture())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mixture.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	input, digest, err := readMixture(path)
	if err != nil || input.Schema != mixtureSchema {
		t.Fatalf("mixture read: %v", err)
	}
	want := sha256.Sum256(data)
	if digest != hex.EncodeToString(want[:]) {
		t.Fatalf("digest %q differs from the exact input bytes", digest)
	}
	r := &rig{cfg: Config{MixtureFile: path, MixtureReviewSHA256: strings.Repeat("0", 64)}}
	var result Result
	if err := r.mixture(t.Context(), &result); err == nil || !strings.Contains(err.Error(), "differs from reviewed") || result.Mixture == nil || result.Mixture.Completed || result.Mixture.InputSHA256 != digest {
		t.Fatalf("unreviewed digest reached a fill or lost evidence: result=%+v error=%v", result.Mixture, err)
	}
}

func TestRawResumeAndExpiryKeepTheirActualIDForms(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"resume", "expiry"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			member := mixtureFixture().Members[0]
			member.Packet.Envelope, member.Packet.IDForm = "raw_record", "key_template"
			subject, key := "notifications.envoy.resume.synthetic", strings.Repeat("a", 32)
			member.Constructor = "packages/envoy/internal/bus/session_resume.go::recordResumeFloorAt"
			if kind == "expiry" {
				subject, key = "notifications.envoy.kept.expired.synthetic", "envoy.kept-expired.synthetic.42"
				member.Constructor = "packages/envoy/internal/bus/kept_expiry.go::PublishKeptCopyExpiry"
			}
			member.SubjectBytes, member.IDBytes = len(subject), len(key)
			member.Packet.SubjectTemplate = []MixtureSegment{{Kind: "literal", Value: subject}}
			member.Packet.KeyTemplate = []MixtureSegment{{Kind: "literal", Value: key}}
			msg, err := (SourcePacketBuilder{}).Build(member, 1, false, 1837)
			if err != nil {
				t.Fatal(err)
			}
			if msg.Header.Get(jetstream.MsgIDHeader) != key || strings.HasSuffix(key, ":"+subject) {
				t.Fatal("raw ID acquired a fabricated subject suffix")
			}
			var body map[string]any
			if err := json.Unmarshal(msg.Data, &body); err != nil {
				t.Fatal(err)
			}
			// The table's canonical bodies: 65 B for a resume record, and for an expiry notice
			// 429 B plus the role and the sequence's decimal digits (449 B plus the role at the
			// table's 20-digit sequence; this fixture's sequence is 42).
			if kind == "resume" && (body["floor"] != float64(10_000_000) || len(msg.Data) != 65) || kind == "expiry" && (body["role"] != "synthetic" || body["sequence"] != float64(42) || len(msg.Data) != 429+len("synthetic")+len("42")) {
				t.Fatalf("raw constructor was replaced by an envelope: %s", msg.Data)
			}
		})
	}
}

func TestRigIdentityGateDoesNotSubstituteAnotherClientServer(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cfg := Config{NATSURL: cluster.URL(), Replicas: 3}
	for i := range cluster.Servers {
		// Every monitor is real, but belongs to the next client slot, not this one.
		cfg.Servers = append(cfg.Servers, ServerConfig{
			MonitorURL: cluster.Servers[(i+1)%3].MonitorURL(),
			ProfileURL: cluster.Servers[i].MonitorURL(),
		})
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	r := &rig{cfg: cfg, client: &http.Client{Transport: transport}}
	out, err := r.gateServers(t.Context())
	if err == nil || !strings.Contains(err.Error(), "identity mismatch") || out.Passed || len(out.Servers) != 1 || out.Servers[0].ClientName == out.Servers[0].MonitorName {
		t.Fatalf("client server was substituted or binding mismatch accepted: %+v error=%v", out, err)
	}
}
