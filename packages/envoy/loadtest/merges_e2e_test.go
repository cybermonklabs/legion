//go:build e2e

package main

// TestTheMergesDriverMovesTheHubsSeries is the live proof of the live hub's two series: it starts
// envoy-dispatch built from this checkout on a database of its own, with a NATS of its own that
// holds the notification stream, and this branch's GitHub fake as the server's GitHub under a
// throwaway App; saves the delivery settings; opens three delivery views of the deploy repository
// as the run's views do (openDeliveryViews); publishes five merges, each the driver's own messages
// (mergeEnvelopes); and reads the server's /metrics.
//
// It runs from packages/envoy, with DISPATCH_TEST_DATABASE_URL naming the Postgres server the test
// makes its database on (storetest.Open):
//
//	go test -tags e2e -count=1 -run '^TestTheMergesDriverMovesTheHubsSeries$' ./loadtest/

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
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The deploy repository and workflow of the test's delivery settings, and the views it opens and
// the merges it publishes.
const (
	mergesE2ERepo     = "acme/widgets"
	mergesE2EWorkflow = ".github/workflows/deploy.yml"
	mergesE2EViews    = 3
	mergesE2EMerges   = 5
)

// hubSeriesCounts are the counts of the hub's two series on the /metrics of the server at base.
func hubSeriesCounts(base string) (dirty, recompute float64, err error) {
	series, err := scrapeEnvoyMetrics(base)
	if err != nil {
		return 0, 0, err
	}
	return series[dispatchapi.DeliveryViewDirtyAgeMetric+"_count"], series[dispatchapi.DeliveryViewRecomputeMetric+"_count"], nil
}

// startMergesE2EDispatch starts envoy-dispatch built from this checkout on databaseURL, NATS at
// natsURL and the GitHub at github, on a loopback port the test holds, and answers its base URL
// once /healthz answers 200.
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

// putMergesE2ESettings saves the delivery settings whose deploy repository and workflow the merges
// name, as mergeActor.
func putMergesE2ESettings(t *testing.T, base string) {
	t.Helper()
	settings, err := json.Marshal(map[string]any{
		"deploy_repo": mergesE2ERepo, "deploy_workflow_path": mergesE2EWorkflow,
		"production_job_names": []string{"release / release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{mergeActor},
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

func TestTheMergesDriverMovesTheHubsSeries(t *testing.T) {
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{mergesE2ERepo}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	base, process := startMergesE2EDispatch(t, database.Pool.Config().ConnString(), natsURL, github.URL)
	putMergesE2ESettings(t, base)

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
	views, err := openDeliveryViews(ctx, base, mergesE2ERepo, mergesE2EViews, time.Now())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); views.done.Wait() })
	testwait.Until(t, "each delivery view to be answered its snapshot", func() (int64, bool) {
		answered := views.answered.Load()
		return answered, answered == mergesE2EViews
	})

	publish, closeNATS, err := jetStreamPublisher(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeNATS)
	run := time.Now().Unix()
	for n := range mergesE2EMerges {
		_, before, err := hubSeriesCounts(base)
		if err != nil {
			t.Fatalf("read /metrics before merge %d: %v", n, err)
		}
		head := prHead{Repo: mergesE2ERepo, Number: n + 1, SHA: githubfake.HeadSHA(mergesE2ERepo, n+1), State: "open"}
		for _, m := range mergeEnvelopes(mergeOf{head: head, workflowPath: mergesE2EWorkflow, at: time.Now(), n: n, run: run}) {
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
		// A recompute comes within viewMaxWait of the merge, so a series that has not moved within
		// Eventually's minute is one the server does not observe, and the wait names it.
		last := ""
		testwait.Eventually(t, fmt.Sprintf("%s_count on /metrics to pass %g, a recompute of a delivery view after merge %d", dispatchapi.DeliveryViewRecomputeMetric, before, n), func() bool {
			select {
			case <-process.Exited:
				t.Fatal("envoy-dispatch exited")
			default:
			}
			_, recomputes, err := hubSeriesCounts(base)
			reading := fmt.Sprintf("%g recomputes", recomputes)
			if err != nil {
				reading = err.Error()
			}
			if reading != last {
				t.Logf("after merge %d /metrics reads %s", n, reading)
				last = reading
			}
			return err == nil && recomputes > before
		})
	}

	dirty, recompute, err := hubSeriesCounts(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("after %d merges on %d views /metrics counts %g dirty ages and %g recompute times", mergesE2EMerges, mergesE2EViews, dirty, recompute)
	if dirty < mergesE2EMerges || recompute < mergesE2EMerges {
		t.Errorf("after %d merges /metrics counts %g dirty ages and %g recompute times, want at least %d each", mergesE2EMerges, dirty, recompute, mergesE2EMerges)
	}
}
