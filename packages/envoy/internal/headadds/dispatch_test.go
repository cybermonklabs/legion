//go:build headadds

package headadds

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The Dispatch run's caller and role: the person whose header every call carries, and the role its
// issue is routed to, which no session holds, so the comment's role route keeps its copy.
const (
	dispatchLogin      = "headadds-person"
	dispatchKeptRole   = "headadds-kept"
	dispatchDelivery   = "delivery-events"
	dispatchAgentToken = "headadds-agent-token"
)

// dispatchRunAtLeast is how long each Dispatch run holds Dispatch once it serves, so the work it
// does on timers of its own falls into each run alike.
const dispatchRunAtLeast = 30 * time.Second

func dispatchProgram() program {
	return program{
		name: "dispatch", module: "packages/envoy", pkg: "./cmd/dispatch",
		provision: func(t *testing.T, r *run) {
			listenertest.Provision(t, r.uri, nil)
			bustest.ProvisionStream(t, []string{r.uri}, testnatsstream.Settings{})
		},
		drive: driveDispatch,
	}
}

// requireDatabase fails the test when DISPATCH_TEST_DATABASE_URL names no server: the run of a
// program that keeps a database is no run without one.
func requireDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL names no Postgres server, and this program's run keeps its records in a database there")
	}
}

// driveDispatch starts Dispatch on an empty database of its own, which it migrates at its start as
// a deployment's first start does, and on a loopback port the test holds, and drives the run's
// traffic: an issue routed to a role no session holds, a comment on it, whose role route keeps the
// role's copy on its kept lane, and a GitHub delivery its delivery intake takes and acknowledges.
// Its GitHub App's calls reach a stand-in that answers each 404: without an App key the delivery
// intakes are idle, and the review the traffic sends makes no call.
func driveDispatch(t *testing.T, r *run, binary string) (*process, string) {
	t.Helper()
	requireDatabase(t)
	database := storetest.Empty(t)
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	base := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	_, appKey := githubtest.Key(t)
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
	cmd := exec.Command(binary)
	cmd.Dir = home
	cmd.Env = r.env(
		"HOME="+home, "XDG_CONFIG_HOME="+home, "XDG_DATA_HOME="+home,
		"DATABASE_URL="+database,
		"DISPATCH_AGENT_TOKEN="+dispatchAgentToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT="+strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST="+home,
		"DISPATCH_APP_CLIENT_ID=Iv1.headadds",
		"DISPATCH_APP_PEM_B64="+appKey,
		"DISPATCH_GITHUB_API_BASE="+github,
		"NATS_URLS="+r.proxy.URL(),
	)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	p := startProcess(t, "Dispatch", cmd)
	p.awaitHealthy(t, base+"/healthz", "")
	started := time.Now()

	dispatchCall(t, base, http.MethodPost, "/api/v1/projects", `{"key":"`+runProject+`","name":"Head adds"}`, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	created := dispatchCall(t, base, http.MethodPost, "/api/v1/issues", `{"project":"`+runProject+`","title":"What the head adds","spec":"A spec.","force":true}`, http.StatusCreated)
	if err := json.Unmarshal([]byte(created), &issue); err != nil || issue.Key == "" {
		t.Fatalf("read the issue Dispatch created: %v: %s", err, created)
	}
	dispatchCall(t, base, http.MethodPatch, "/api/v1/issues/"+issue.Key, `{"route":"role:`+dispatchKeptRole+`"}`, http.StatusOK)
	dispatchCall(t, base, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", `{"body":"A comment on the routed issue, so the role is a destination.","mentions":[]}`, http.StatusCreated)
	testwait.Until(t, "Dispatch's kept copy on the kept lane of "+dispatchKeptRole, func() (string, bool) {
		p.running(t)
		_, err := r.js.GetLastMsg(bus.Stream, bus.KeptRoleSubject(dispatchKeptRole), natsgo.Context(testwait.Context(t)))
		return fmt.Sprint(err), err == nil
	})

	// A review is no delivery fact: the intake routes it to no handler and acknowledges it.
	review := envelope(contracts.GithubTopicPrefix+"headadds.widgets.review", "a review of a repository no project names")
	review.Source, review.Payload = "github", `{"kind":"review","repo":"headadds/widgets"}`
	data, err := json.Marshal(review)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.js.Publish(review.Topic, data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the GitHub delivery: %v", err)
	}
	testwait.Until(t, "Dispatch's delivery intake to acknowledge the GitHub delivery", func() (string, bool) {
		p.running(t)
		info, err := r.js.ConsumerInfo(bus.Stream, dispatchDelivery, natsgo.Context(testwait.Context(t)))
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return "no " + dispatchDelivery + " yet", false
		}
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("acknowledged through %d, pending %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= ack.Sequence
	})

	p.holdUntil(t, started.Add(dispatchRunAtLeast))
	return p, base + "/metrics"
}

// dispatchCall makes one call of Dispatch's API as dispatchLogin and fails the test unless it
// answers want; it answers the body.
func dispatchCall(t *testing.T, base, method, path, body string, want int) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dispatchLogin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != want {
		t.Fatalf("%s %s answered %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
	return string(answer)
}
