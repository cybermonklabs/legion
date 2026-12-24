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

const (
	dispatchLogin      = "headadds-person"
	dispatchKeptRole   = "headadds-kept"
	dispatchDelivery   = "delivery-events"
	dispatchAgentToken = "headadds-agent-token"
)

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

func requireDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL names no Postgres server, and this program's run keeps its records in a database there")
	}
}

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
