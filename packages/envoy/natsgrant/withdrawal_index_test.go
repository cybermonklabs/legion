package natsgrant_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func TestTheEdgeReadsWithdrawalFactsButCannotPublishThem(t *testing.T) {
	const machine = "index-edge"
	grant, err := natsgrant.Edge(machine, []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	seed, public := testnats.User(t)
	adminSeed, adminPublic := testnats.User(t)
	// Each subject is quoted as a NATS configuration literal: encoding/json escapes `>` as
	// \u003e, which nats-server's parser refuses, and the edge grant's subjects carry `>`.
	list := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for i, subject := range subjects {
			quoted[i] = strconv.Quote(subject)
		}
		return "[" + strings.Join(quoted, ", ") + "]"
	}
	serverConfig := fmt.Sprintf("jetstream {}\nauthorization { users: [{nkey: %q, permissions: {publish: {allow: %s, deny: %s}, subscribe: %s}}, {nkey: %q}] }",
		public, list(grant.Publish), list(grant.PublishDeny), list(grant.Subscribe), adminPublic)
	_, uri := testnats.StartConfig(t, serverConfig, []string{"-js"}, false)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(adminSeed)), bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	for _, bucket := range bus.ListenerBuckets() {
		if _, err := owner.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage}); err != nil {
			t.Fatal(err)
		}
	}
	client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx := testwait.Context(t)
	const factSubject = "notifications.envoy.kept.withdrawn.PRIV.lead-reviewer.1"
	if _, found, err := client.ExactStoredMessage(ctx, factSubject); err != nil || found {
		t.Fatalf("Edge INFO absence: found=%t err=%v", found, err)
	}
	if _, err := owner.PublishRetained(ctx, factSubject, []byte(`{"kind":"withdrawn","fixture":true}`), "edge-read-fixture"); err != nil {
		t.Fatal(err)
	}
	if stored, found, err := client.ExactStoredMessage(ctx, factSubject); err != nil || !found || stored.Subject != factSubject {
		t.Fatalf("Edge INFO/complete GET: %+v %t %v", stored, found, err)
	}
	for _, subject := range []string{factSubject, bus.KeptRoleSubject("PRIV.lead-reviewer")} {
		if _, err := client.PublishRetained(ctx, subject, []byte("{}"), "forbidden-edge-write"); !errors.Is(err, bus.ErrPublishDenied) {
			t.Fatalf("Edge publish to %s was not refused: %v", subject, err)
		}
	}

	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const sender, holder = "ses_index_edge_sender", "ses_index_edge_holder"
	for token, session := range map[string]string{"sender-token": sender, "holder-token": holder} {
		broker.Says(token, ciphertoken.Introspection{Active: true, Session: session, Person: "reader@example.test", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"PRIV"}, ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(), ExpiresAt: time.Now().Add(time.Hour).Unix()})
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../cmd/listener", Target: "."})
	port := cmdtest.HoldPort(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte("listener-account-token"), 0600); err != nil {
		t.Fatal(err)
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port.Port)
	cmd := exec.Command(binary)
	cmd.Env = []string{"NATS_URLS=" + uri, bus.NkeySeedEnvVar + "=" + seed, "ENVOY_MACHINE_ID=" + machine, "ENVOY_EDGE_PROJECTS=PRIV", "ENVOY_LISTEN_HOST=127.0.0.1", "PORT=" + strconv.Itoa(port.Port), "ENVOY_AGENT_SECRETS_URL=" + broker.Server.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account, "ENVOY_PUBLIC_URL=" + origin, "TMPDIR=" + os.Getenv("TMPDIR")}
	port.Pass(cmd, "ENVOY_LISTEN_FD")
	process := cmdtest.Start(t, "the granted Edge listener", cmd)
	testwait.Until(t, "the granted Edge listener's ready HTTP API", func() (string, bool) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		return response.Status, response.StatusCode == http.StatusOK
	})
	call := func(token, path, body string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		signed := caller.Signed(t, http.MethodPost, origin+path, token)
		request.Header = signed.Header.Clone()
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, data
	}
	for token, session := range map[string]string{"sender-token": sender, "holder-token": holder} {
		status, body := call(token, "/v1/interests/subscribe", fmt.Sprintf(`{"session_id":%q,"topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"index-edge"}}`, session))
		if status != http.StatusOK {
			t.Fatalf("Edge register: %d %s; %s", status, body, process.Output.String())
		}
	}
	status, data := call("holder-token", "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"PRIV.lead-reviewer"}`, holder))
	if status != http.StatusOK {
		t.Fatalf("Edge claim: %d %s", status, data)
	}
	body := fmt.Sprintf(`{"topic":"notifications.role.PRIV.lead-reviewer","source":"agent","source_session":%q,"message":"a granted prompt duplicate","idempotency_key":"edge-index-key"}`, sender)
	var event string
	for pass := range 2 {
		status, data := call("sender-token", "/v1/messages/publish", body)
		var response struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal(data, &response); err != nil || status != http.StatusOK {
			t.Fatalf("Edge prompt duplicate pass %d: %d %s; %s", pass, status, data, process.Output.String())
		}
		if pass == 0 {
			event = response.EventID
		} else if response.EventID != event {
			t.Fatal("granted Edge duplicate changed the stored event")
		}
	}
}
