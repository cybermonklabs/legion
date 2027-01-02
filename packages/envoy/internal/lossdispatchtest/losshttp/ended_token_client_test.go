package losshttp_test

import (
	"bufio"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const clientBundle = "ENVOY_CLIENT_BUNDLE"

const clientCalls = `
const module = (name) => import(process.env.CLIENT + "/" + name + process.env.CLIENT_MODULES);
const { createEnvoyClient } = await module("transport");
const { brokerCredential } = await module("broker-credential");
const { AGENT_SECRETS_PROJECTS: project, BOX: box, LISTENER: baseUrl } = process.env;
const agentOf = (name) => {
  const sessionID = "ses_" + box + "_" + name;
  const answered = [];
  const client = createEnvoyClient({
    baseUrl,
    fetch: async (input, init) => {
      const response = await fetch(input, init);
      answered.push(response.status);
      return response;
    },
    credential: brokerCredential(process.env, sessionID),
  });
  const register = () =>
    client.subscribe({
      sessionID,
      directory: "/work",
      topics: [],
      port: 0,
      title: name,
      driving: false,
      plugin: { name: "@sjawhar/pi-envoy", version: "1.0.0" },
      transcriptSources: { kind: "none" },
      delivery: { consumer: true, epoch: "epoch-1" },
      clientInstanceID: "epoch-1",
    });
  const claim = async (role) => {
    const { claimed } = await client.setRole({ sessionID, role, clientInstanceID: "epoch-1" });
    if (!claimed) throw new Error(role + " has another holder");
  };
  return { sessionID, answered, client, register, claim };
};
const [registers, sends, publishes, claims] = ["registers", "sends", "publishes", "claims"].map(agentOf);
for (const agent of [registers, sends, publishes, claims]) await agent.register();
const [kept, held] = ["ses_keeps_registers", project + ".keeps-held"];
if (registers.sessionID === kept) await registers.claim(held);
const calls = [
  ["registration", registers, () => registers.register()],
  ["send", sends, () => sends.client.send({ sourceSessionID: sends.sessionID, targetSessionID: kept, message: "hello" })],
  ["publish", publishes, () => publishes.client.publish({ sourceSessionID: publishes.sessionID, topic: "notifications.role." + held, message: "hello" })],
  ["role claim", claims, () => claims.claim(project + "." + box + "-claimed")],
];
for (const [, agent] of calls) agent.answered.length = 0;
const switched = new Promise((resolve) => process.stdin.once("data", resolve));
console.log("holds its tokens");
await switched;
const said = {};
for (const [call, agent, act] of calls) {
  const refusal = await act().then(() => "", (error) => String(error.message));
  said[call] = { answered: agent.answered, refusal };
}
console.log(JSON.stringify(said));
process.exit(0);
`

type clientCall struct {
	Answered []int  `json:"answered"`
	Refusal  string `json:"refusal"`
}

type clientProcess struct {
	who   string
	stdin io.Writer
	lines chan string
}

func (s *lossHTTP) startsClient(t *testing.T, person, project string) *clientProcess {
	t.Helper()
	machine := s.logsIn(t, person)
	key, err := x509.MarshalPKCS8PrivateKey(machine.key)
	if err != nil {
		t.Fatal(err)
	}
	login, err := json.Marshal(map[string]string{
		"key": base64.StdEncoding.EncodeToString(key), "credential_id": machine.credential, "broker": s.broker.URL,
		"refresh_token": machine.token.RefreshToken, "expires_at": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"access_token": machine.token.AccessToken, "access_expires_at": machine.token.Expiry.UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), machine.box)
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	loginFile := filepath.Join(home, "device-login.json")
	if err := os.WriteFile(loginFile, login, 0o600); err != nil {
		t.Fatal(err)
	}
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	client, modules := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(os.Getenv(clientBundle))), ".js"
	if os.Getenv(clientBundle) == "" {
		client, modules = filepath.Join(testcheckout.RepositoryRoot(t), "packages", "envoy-client", "src"), ".ts"
	}
	command := exec.CommandContext(testwait.Context(t), bun, "-e", clientCalls)
	command.Dir, command.Stderr = home, t.Output()
	command.Env = []string{
		"CLIENT=" + client, "CLIENT_MODULES=" + modules, "LISTENER=" + s.listener.URL, "BOX=" + machine.box,
		"AGENT_SECRETS_URL=" + s.broker.URL, "AGENT_SECRETS_MACHINE_IDENTITY=device-login",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE=" + loginFile, "AGENT_SECRETS_PROJECTS=" + project,
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	process := &clientProcess{who: person, stdin: stdin, lines: make(chan string, 2)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(process.lines)
		for lines := bufio.NewScanner(stdout); lines.Scan(); {
			process.lines <- lines.Text()
		}
		if err := command.Wait(); err != nil {
			t.Errorf("the client of %s ended: %v", person, err)
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		testwait.ReceiveInCleanup(t, "the client of "+person+" to end", done)
	})
	return process
}

func TestTheClientOfWhoKeepsAccessIsNotRefusedOnceItsProjectIsPrivate(t *testing.T) {
	t.Parallel()
	s := newLossHTTP(t)
	project := s.publicProject(t)
	s.dispatch.AddPeople(t, "keeps@example.com", "loses@example.com")
	s.dispatch.AddPerson(t, project, "keeps@example.com")
	keeps, loses := s.startsClient(t, "keeps@example.com", project), s.startsClient(t, "loses@example.com", project)
	for _, client := range []*clientProcess{keeps, loses} {
		if line := testwait.Receive(t, client.who+"'s sessions to register", client.lines); line != "holds its tokens" {
			t.Fatalf("%s's client said %q before the switch", client.who, line)
		}
	}

	s.dispatch.MakePrivate(t, project)
	s.tellBroker(t)
	s.tellListener(t, project)
	s.advance(t, oauthwire.MaxAcceptedValidFor)

	said := map[*clientProcess]map[string]clientCall{}
	for _, client := range []*clientProcess{keeps, loses} {
		if _, err := io.WriteString(client.stdin, "switched\n"); err != nil {
			t.Fatal(err)
		}
		calls := map[string]clientCall{}
		if line := testwait.Receive(t, client.who+"'s four calls", client.lines); json.Unmarshal([]byte(line), &calls) != nil {
			t.Fatalf("%s's client said %q after the switch", client.who, line)
		}
		said[client] = calls
	}
	for _, call := range []string{"registration", "send", "publish", "role claim"} {
		if kept := said[keeps][call]; kept.Refusal != "" || !slices.Equal(kept.Answered, []int{http.StatusUnauthorized, http.StatusOK}) {
			t.Errorf("who keeps access: the %s was answered %v and refused with %q, want 401 for the ended token, then 200, and no refusal", call, kept.Answered, kept.Refusal)
		}
		lost := said[loses][call]
		if !slices.Equal(lost.Answered, []int{http.StatusUnauthorized}) || !strings.Contains(lost.Refusal, "cannot see: "+project) {
			t.Errorf("who lost access: the %s was answered %v and refused with %q, want 401 for the ended token, then the broker's refusal to give another for %s", call, lost.Answered, lost.Refusal, project)
		}
	}
}
