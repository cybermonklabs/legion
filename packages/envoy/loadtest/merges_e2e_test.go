//go:build e2e

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	mergesE2ERepo     = "acme/widgets"
	mergesE2EWorkflow = ".github/workflows/deploy.yml"
	mergesE2EAuthor   = "alice"
	mergesE2EProject  = "ACME"
	mergesE2EViews    = 3
	mergesE2EMerges   = 5
	mergesE2ERest     = 4 * time.Second
)

func hubRecomputes(base string) (float64, error) {
	page, err := scrapeEnvoyMetrics(base)
	return page.series[core.DeliveryViewRecomputeMetric+"_count"], err
}

func startMergesE2EDispatch(t *testing.T, databaseURL, natsURL, github string) (string, *cmdtest.Process) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Target: "../cmd/dispatch"})
	home := t.TempDir()
	port := cmdtest.HoldPort(t)
	_, pemText := githubtest.Key(t)
	server := exec.Command(binary)
	server.Dir = home
	server.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL, "DISPATCH_AGENT_TOKEN=" + rand.Text(),
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(port.Port), "DISPATCH_WEB_DIST=" + home,
		"NATS_URLS=" + natsURL,
		"DISPATCH_APP_CLIENT_ID=Iv1.merges-e2e", "DISPATCH_APP_PEM_B64=" + pemText, "DISPATCH_GITHUB_API_BASE=" + github,
	}
	port.Pass(server, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "envoy-dispatch", server)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("envoy-dispatch's output:\n%s", process.Output.String())
		}
	})
	base := "http://" + port.Addr
	testwait.Until(t, "envoy-dispatch to answer /healthz", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatal("envoy-dispatch exited before it served")
		default:
		}
		response, err := http.Get(base + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		_ = response.Body.Close()
		return response.Status, response.StatusCode == http.StatusOK
	})
	return base, process
}

func putMergesE2ESettings(t *testing.T, base string) {
	t.Helper()
	settings, err := json.Marshal(map[string]any{
		"deploy_repo": mergesE2ERepo, "deploy_workflow_path": mergesE2EWorkflow,
		"production_job_names": []string{"release / release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{mergesE2EAuthor},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPut, base+"/api/v1/settings/delivery", bytes.NewReader(settings))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", mergeActor)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("save the delivery settings: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		var body bytes.Buffer
		_, _ = body.ReadFrom(response.Body)
		t.Fatalf("save the delivery settings: %s %s", response.Status, body.String())
	}
}

func mergesE2EHeads() []prHead {
	heads := make([]prHead, mergesE2EMerges)
	for i := range heads {
		heads[i] = prHead{Repo: mergesE2ERepo, Number: i + 1, SHA: githubfake.HeadSHA(mergesE2ERepo, i+1), State: "open", IssueKey: fmt.Sprintf("%s-%d", mergesE2EProject, i+1)}
	}
	return heads
}

func createMergesE2EIssues(t *testing.T, a *api, heads []prHead) {
	t.Helper()
	post := func(path string, body map[string]any) []byte {
		res := a.call(t.Context(), http.MethodPost, path, who{person: mergeActor}, body)
		if res.err != nil || res.status != http.StatusCreated {
			t.Fatalf("POST %s: status %d %s: %v", path, res.status, trunc(res.body), res.err)
		}
		return res.body
	}
	post("/api/v1/projects", map[string]any{"key": mergesE2EProject, "name": "Merges"})
	for _, head := range heads {
		var made struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(post("/api/v1/issues", map[string]any{"project": mergesE2EProject, "title": "the issue of " + head.IssueKey, "repo": mergesE2ERepo}), &made); err != nil || made.Key != head.IssueKey {
			t.Fatalf("the created issue is %q, %v; want %s", made.Key, err, head.IssueKey)
		}
	}
}

//nolint:paralleltest // it sends on http.DefaultTransport (http.Get, http.DefaultClient, shortClient in scrapeEnvoyMetrics), whose idle connections another test's httptest.Server.Close closes.
func TestTheMergesCompleteAndTheirViewersReadTheirIssues(t *testing.T) {
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	heads := mergesE2EHeads()
	served := make([]githubfake.Head, len(heads))
	for i, head := range heads {
		served[i] = githubfake.Head{Repository: head.Repo, Number: head.Number, SHA: head.SHA, State: head.State, IssueKey: head.IssueKey}
	}
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{mergesE2ERepo}, Latency: githubfake.LatencyNone, Heads: served})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	base, process := startMergesE2EDispatch(t, database.Pool.Config().ConnString(), natsURL, github.URL)
	putMergesE2ESettings(t, base)
	a := newAPI(base, "", 1)
	createMergesE2EIssues(t, a, heads)

	observer, err := bus.Connect([]string{natsURL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Close)
	testwait.Until(t, "Dispatch to bind its delivery intake", func() (string, bool) {
		info, err := observer.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("push bound: %t", info.PushBound), info.PushBound
	})

	ctx, cancel := context.WithCancel(context.Background())
	viewed, err := viewedIssues(ctx, a, heads, mergesE2EViews)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	views, err := openIssueViews(ctx, base, viewed, mergesE2EViews)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); views.done.Wait() })
	testwait.Until(t, "each issue view to be answered its snapshot", func() (int64, bool) {
		answered := views.answered.Load()
		return answered, answered == mergesE2EViews
	})

	publish, _, closeNATS, err := jetStreamPublisher(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeNATS)
	run := time.Now().Unix()
	for n := range mergesE2EMerges {
		merge := mergeOf{head: heads[n], author: mergesE2EAuthor, workflowPath: mergesE2EWorkflow, at: time.Now(), n: n, run: run}
		if err := githubfake.TellMerge(context.Background(), http.DefaultClient, github.URL, merge.told()); err != nil {
			t.Fatalf("tell the fake of merge %d: %v", n, err)
		}
		for _, m := range mergeEnvelopes(merge) {
			msg, err := m.natsMsg()
			if err != nil {
				t.Fatal(err)
			}
			future, err := publish(msg)
			if err != nil {
				t.Fatalf("publish merge %d's %s: %v", n, m.subject, err)
			}
			select {
			case <-future.Ok():
			case err := <-future.Err():
				t.Fatalf("the stream refused merge %d's %s: %v", n, m.subject, err)
			}
		}
	}
	testwait.Eventually(t, fmt.Sprintf("delivery_pull_requests to hold each of the %d merges complete", mergesE2EMerges), func() bool {
		var complete int
		err := database.Pool.QueryRow(context.Background(), `select count(*) from delivery_pull_requests
			where repo = $1 and number between 1 and $2 and not partial and author = $3 and merged_at is not null`,
			mergesE2ERepo, mergesE2EMerges, mergesE2EAuthor).Scan(&complete)
		return err == nil && complete == mergesE2EMerges
	})

	var before float64
	restedSince := time.Now()
	testwait.Eventually(t, fmt.Sprintf("%s_count on /metrics to rest, past the recompute of each view that the hub's first LISTEN owes", core.DeliveryViewRecomputeMetric), func() bool {
		recomputes, err := hubRecomputes(base)
		if err != nil || recomputes != before {
			before, restedSince = recomputes, time.Now()
		}
		return time.Since(restedSince) > mergesE2ERest
	})
	if err := legion.NotifyRead(t.Context(), database.Pool, mergesE2EProject); err != nil {
		t.Fatal(err)
	}
	want := before + float64(len(viewed))
	testwait.Eventually(t, fmt.Sprintf("%s_count on /metrics to reach %g, a recompute of each of the %d issues' views after a report of %s's Legion daemon", core.DeliveryViewRecomputeMetric, want, len(viewed), mergesE2EProject), func() bool {
		select {
		case <-process.Exited:
			t.Fatal("envoy-dispatch exited")
		default:
		}
		recomputes, err := hubRecomputes(base)
		return err == nil && recomputes >= want
	})
}
