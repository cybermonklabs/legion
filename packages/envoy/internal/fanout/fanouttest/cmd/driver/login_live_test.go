//go:build natslive

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/driver"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startsAuth starts the auth service for the servers of s and gives each program of the test its token. It answers the
// process and the file with the token of a service that may write the topics of Dispatch and of the agents.
func (s *servers) startsAuth(keys testnats.CalloutKeys, settings ...string) (process *cmdtest.Process, dispatch string) {
	s.t.Helper()
	const (
		hubAudience       = "envoy-nats"
		registerAudience  = "https://auth.example"
		exchangeAudience  = registerAudience + "/exchange"
		mailAccount       = "system:serviceaccount:example-ns:example-mail"
		podAccount        = "system:serviceaccount:example-ns:example-driver"
		registrarAccount  = "system:serviceaccount:example-ns:example-registrar"
		writerAccount     = "system:serviceaccount:example-ns:example-writer"
		dispatchAccount   = "system:serviceaccount:example-ns:example-dispatch"
		signInIssuer      = "https://signin.example"
		machineLoginPage  = "https://dispatch.example/credentials/machine"
		workflowsAudience = registerAudience + "/ci"
	)
	dir := s.t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			s.t.Fatal(err)
		}
		return path
	}
	cluster, github := oidctest.New(s.t), oidctest.New(s.t)
	key := cluster.PublishKey(s.t, "cluster-key")
	github.PublishKey(s.t, "github-key")
	token := func(account, pod string, audiences ...string) string {
		claims := cluster.Claims(account, "")
		claims["aud"] = audiences
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod, "name": "example-pod"}}
		return cluster.Mint(s.t, key, claims)
	}
	s.givesToken(token(mailAccount, "6a1f0c52-98c1-4f5e-8b0d-2d7c5e9a1b03", hubAudience))

	cmd := exec.Command(cmdtest.BuildCommand(s.t, cmdtest.Command{Name: "cipherd", Target: "github.com/sjawhar/envoy/cmd/cipherd"}))
	cmd.Env = append(os.Environ(),
		"KUBERNETES_SERVICE_HOST=",
		"BROKER_DATABASE_URL="+storetest.URL(s.t),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_DRAIN_SECONDS=0",
		"BROKER_MACHINE_LOGIN_URL="+machineLoginPage,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_SECRETS_PREFIX=example/",
		"BROKER_MEMORY_SECRETS_FILE="+file("secrets.json", `{"secrets": []}`),
		"BROKER_SIGNIN_ISSUER="+signInIssuer,
		"BROKER_SIGNIN_CLIENT_ID=example-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE="+file("sign-in", "example"),
		"BROKER_SIGNIN_DOMAIN=example.com",
		"BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For",
		"BROKER_K8S_OIDC_ISSUER="+cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE="+registerAudience,
		"BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"=DEMO=driver@example.com",
		"BROKER_EXCHANGE_GITHUB_ISSUER="+github.URL(),
		"BROKER_EXCHANGE_GITHUB_AUDIENCE="+workflowsAudience,
		"BROKER_SERVICE_LOGINS=example-registrar="+registrarAccount,
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+podAccount,
		"BROKER_NATS_URLS="+strings.Join(s.urls, ","),
		"BROKER_NATS_SEED_FILE="+file("service.seed", keys.ServiceSeed),
		"BROKER_NATS_ISSUER_SEED_FILE="+file("issuer.seed", keys.IssuerSeed),
		"BROKER_NATS_XKEY_SEED_FILE="+file("xkey.seed", keys.XKeySeed),
		"BROKER_NATS_K8S_AUDIENCE="+hubAudience,
		"BROKER_NATS_LEGION_PROJECTS=DEMO",
		"BROKER_NATS_LISTENER_MACHINE_IDS=example-hub",
		"BROKER_NATS_SERVICES=fanout/-/*="+mailAccount+" fanout-answer/-/*="+mailAccount+" catchup-store/-/*="+mailAccount+" catchup-answer/-/*="+mailAccount+" listener/example-hub/*="+writerAccount+" dispatch/example-hub/*="+dispatchAccount,
		"BROKER_NATS_SESSION_PROFILES=legacy,native",
		"BROKER_NATS_NEW_SESSION_PATH=native",
		"BROKER_NATS_NATIVE_INSTALL=example-host 1.2.3",
	)
	cmd.Env = append(cmd.Env, settings...)
	process = cmdtest.Start(s.t, "the auth service", cmd)
	says := func(message string) (line struct{ Message, Addr string }) {
		s.t.Helper()
		testwait.Until(s.t, fmt.Sprintf("the auth service to say %q", message), func() (string, bool) {
			select {
			case <-process.Exited:
				s.t.Fatalf("the auth service has stopped:\n%s", process.Output)
			default:
			}
			said := process.Output.String()
			for each := range strings.Lines(said) {
				if json.Unmarshal([]byte(each), &line) == nil && line.Message == message {
					return "", true
				}
			}
			return said, false
		})
		return line
	}
	address := says("broker listening").Addr
	says("broker: the NATS auth service is answering")
	s.login = []string{"-auth=http://" + address, "-auth-proxy-header=X-Forwarded-For",
		"-pod-token=" + file("pod", token(podAccount, "0b3c9f0e-5d0a-4a1e-9a55-3f0f4b5f8c11", registerAudience, exchangeAudience)),
		"-registrar-token=" + file("registrar", token(registrarAccount, "c4d2e7a8-1b6f-4c3d-a7e9-5f8b0a2c6d14", registerAudience)),
		"-log-token=" + file("writer", token(writerAccount, "e91b7c30-4f2d-4b8a-9c65-7a1d3e5f0b28", hubAudience))}
	return process, file("dispatch", token(dispatchAccount, "5d3a9c71-2e4b-4f6d-8a10-c7b2e4f6a8d0", hubAudience))
}

func TestTheSessionsSignInAtTheAuthService(t *testing.T) {
	s, keys := startHub(t, 64<<20, "$JS.>", "$KV.>", "notifications.dispatch.>")
	s.startsAuth(keys)
	s.startsFanout()
	s.startsReadService()
	here := []string{"stays", "changes", "ends"}
	sessions := len(here) * sets
	d := startDrivers(t, s, 1, sessions+sets)

	d.tell(driver.AskCome)
	d.waits("the sessions to sign in", func(state driver.State) bool { return state.SignedIn == int64(sessions) })
	for _, name := range here {
		d.lists("the first list", name, follows("DEMO"))
	}
	d.dispatches("DEMO", here...)
	d.haveAll()

	d.tell(driver.AskLeave)
	d.dispatches("DEMO", here...)
	d.tell(driver.AskSend)
	for _, line := range d.table(driver.SentFile) {
		if !strings.HasPrefix(line[0], "comes-") {
			d.owed[mail{line[0], d.number(line[1])}] = true
		}
	}
	d.tell(driver.AskCome)
	d.haveAll()

	d.tell(driver.AskLeave)
	d.tell(driver.AskForget)
	d.dispatches("DEMO", here...)
	d.tell(driver.AskCome)
	d.haveAll()

	d.tell("-began="+time.Now().Format(time.RFC3339Nano), driver.AskPlay)
	d.lists("the other topic alone", "changes", follows("OTHER"))
	d.lists("the first list", "comes", follows("DEMO"))
	d.lists("the own end", "ends", hasEnded)
	d.ends()
	if words := d.words(); words["not ended"]+words["topics gone"]+words["no login"]+words["no rights"] != 0 {
		t.Errorf("the record's words are %v, want each session to sign in and to have its topics back", words)
	}
}

func TestTopicsThatNobodyKnowsAreGone(t *testing.T) {
	s := startServers(t, 64<<20)
	s.startsFanout()
	sessions := 3 * sets
	d := startDrivers(t, s, 1, sessions+sets)
	d.tell(driver.AskCome)
	d.tell(driver.AskLeave)
	d.tell(driver.AskForget)
	s.startsReadService()
	d.tell(driver.AskCome)
	testwait.UntilPolling(t, 500*time.Millisecond, "each session to hear that its topics are gone", func() (map[string]int, bool) {
		d.tell(driver.AskState)
		words := d.words()
		return words, words["topics gone"] >= sessions
	})
	d.ends()
	if words := d.words(); words["topics gone"] != sessions {
		t.Errorf("the record's words are %v, want %q once for each of %d sessions", words, "topics gone", sessions)
	}
}
