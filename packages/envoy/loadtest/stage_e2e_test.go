//go:build e2e

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/githubfake"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	stageE2EMembers = 2
	stageE2ERunTime = 5 * time.Second
)

func stageE2EHeads(t *testing.T) []githubfake.Head {
	t.Helper()
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	var heads []githubfake.Head
	for number := 1; len(heads) < stageE2EMembers; number++ {
		sha := githubfake.HeadSHA(mergesE2ERepo, number)
		if reviews := githubfake.ReviewCount(sha); reviews >= 1 && reviews <= 20 && sample.CheckRunCount(sha) > 0 {
			heads = append(heads, githubfake.Head{Repository: mergesE2ERepo, Number: number, SHA: sha, State: "open"})
		}
	}
	return heads
}

// No listener runs here to record the heads' checks, and Dispatch's own CI pass leaves a head to the
// listener for ten minutes after its last event.
func recordStageE2EChecks(t *testing.T, natsURL string, heads []githubfake.Head) {
	t.Helper()
	conn := bustest.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	records := listenertest.OpenCIStore(t, conn)
	for _, head := range heads {
		owner, name, _ := strings.Cut(head.Repository, "/")
		if err := records.Record(t.Context(), contracts.CIObservation{
			Owner: owner, Repo: name, Number: strconv.Itoa(head.Number), SHA: head.SHA, AppID: contracts.GithubActionsAppID,
			CheckName: contracts.CIJob, CheckRunID: uint64(head.Number), Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatalf("record the checks of #%d: %v", head.Number, err)
		}
	}
}

func openedPullRequest(t *testing.T, head githubfake.Head) []contracts.Envelope {
	t.Helper()
	owner, name, _ := strings.Cut(head.Repository, "/")
	repo := map[string]any{"full_name": head.Repository, "name": name, "owner": map[string]any{"login": owner}}
	raw, err := json.Marshal(map[string]any{
		"action": "opened", "number": head.Number, "repository": repo,
		"pull_request": map[string]any{
			"number": head.Number, "state": "open", "title": fmt.Sprintf("Pull request %d", head.Number), "body": "", "updated_at": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
			"user": map[string]any{"login": mergesE2EAuthor},
			"head": map[string]any{"sha": head.SHA, "ref": fmt.Sprintf("feature-%d", head.Number), "repo": repo},
			"base": map[string]any{"ref": "main", "sha": strings.Repeat("0", 40), "repo": repo},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("stage-e2e-%d", head.Number)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "pull_request", Delivery: id, EventID: id, TraceID: id, Body: body}, "@legion")
	if len(envelopes) == 0 {
		t.Fatalf("no envelope for #%d opened", head.Number)
	}
	return envelopes
}

// The copy's Dispatch in production's merge bot mode, stage, takes a group to a verdict on the
// stand-ins alone: it opens its session at the broker's stand-in, over https with the kept
// certificate and an identity token of the identity stand-in's IAM Credentials, and is served each of
// the bot's profiles through the airlock proxy; it builds and pushes the group at the worker's
// stand-in; it reads the staged commit's run at the GitHub fake; and it records the group passed no
// sooner than the fake's stated time after the push. The fake answers every request it makes.
//
//nolint:paralleltest // it sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes.
func TestTheCopysMergeBotStagesAGroupToAVerdict(t *testing.T) {
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	quiet := log.New(io.Discard, "", 0)
	heads := stageE2EHeads(t)
	recordStageE2EChecks(t, natsURL, heads)
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{mergesE2ERepo}, Heads: heads, Latency: githubfake.LatencyNone, StagingRunTime: stageE2ERunTime})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	fakeURL, err := url.Parse(github.URL)
	if err != nil {
		t.Fatal(err)
	}
	worker := httptest.NewServer(&stubMergeWindow{github: github.URL, client: github.Client(), lg: quiet})
	t.Cleanup(worker.Close)

	brokerDir, rootsDir := t.TempDir(), t.TempDir()
	brokerCertificate, err := standInKeptCertificate(brokerDir, []string{"127.0.0.1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	broker := (&stubBroker{token: rand.Text(), github: fakeURL, lg: quiet}).handler()
	brokerAddr := serveStandInTLS(t, brokerCertificate, broker)
	brokerProxy := httptest.NewServer(broker)
	t.Cleanup(brokerProxy.Close)

	googleCertificate, googlePEM, err := standInCertificate([]string{"accounts.google.com", "iamcredentials.googleapis.com"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootsDir, "google.pem"), googlePEM, 0o644); err != nil {
		t.Fatal(err)
	}
	identity := newStubIdentity(stubIdentityGoogleIssuer, testSignInClient, testSignInSecret, testSignInDomain, mustStandInKey(t, jose.RS256))
	google := serveStandInTLS(t, googleCertificate, identity)
	var to atomic.Pointer[string]
	to.Store(&google)
	metadata := httptest.NewServer(http.HandlerFunc(identity.metadata))
	t.Cleanup(metadata.Close)

	_, process := startMergesE2EDispatch(t, database.Pool.Config().ConnString(), natsURL, github.URL,
		"DISPATCH_MERGE_WINDOW_REPOS="+mergesE2ERepo, "DISPATCH_MERGE_WINDOW_WORKER_URL="+worker.URL,
		"DISPATCH_MERGE_BOT_MODES="+mergesE2ERepo+"=stage", "DISPATCH_MERGE_BOT_GROUP_SIZES="+mergesE2ERepo+"=8",
		"DISPATCH_BROKER_URL=https://"+brokerAddr, "DISPATCH_BROKER_PROXY_URL="+brokerProxy.URL, "DISPATCH_BROKER_CA_FILE="+filepath.Join(brokerDir, "cert.pem"),
		"GCE_METADATA_HOST="+strings.TrimPrefix(metadata.URL, "http://"), "HTTPS_PROXY="+serveGoogleTunnel(t, &to), "SSL_CERT_DIR="+rootsDir+":"+brokerDir,
		"DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_MERGE_BOT_FAST=1", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s")
	testwait.Until(t, "Dispatch to be served each of the bot's profiles", func() ([]string, bool) {
		out := process.Output.String()
		unserved := slices.DeleteFunc(slices.Clone(brokertokens.Profiles), func(profile string) bool {
			return slices.ContainsFunc(strings.Split(out, "\n"), func(line string) bool {
				return strings.Contains(line, "dispatch: merge bot profile served") && slices.Contains(strings.Fields(line), "profile="+profile)
			})
		})
		return unserved, len(unserved) == 0
	})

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
	for _, head := range heads {
		for _, envelope := range openedPullRequest(t, head) {
			if _, err := observer.PublishAckWithin(t.Context(), envelope); err != nil {
				t.Fatalf("publish #%d opened: %v", head.Number, err)
			}
		}
	}

	type staging struct {
		sha, verdict, leftOut string
		members               int
		took                  time.Duration
	}
	ended := testwait.Until(t, "a staging of both pull requests to end", func() (staging, bool) {
		var s staging
		err := database.Pool.QueryRow(context.Background(), `select sha, verdict, jsonb_array_length(members), ended_at - started_at from merge_bot_stagings
			where repo = $1 and ended_at is not null and jsonb_array_length(members) = $2 order by started_at limit 1`, mergesE2ERepo, stageE2EMembers).
			Scan(&s.sha, &s.verdict, &s.members, &s.took)
		if err != nil {
			_ = database.Pool.QueryRow(context.Background(), `select left_out::text from merge_bot_groups where repo = $1 order by judgement desc, pass_at desc, id desc limit 1`, mergesE2ERepo).Scan(&s.leftOut)
		}
		return s, err == nil
	})
	if ended.verdict != "passed" || ended.took < stageE2ERunTime {
		t.Errorf("the staging ended %+v; want it passed, no sooner than the staged run's %s", ended, stageE2ERunTime)
	}
	if runs := stagedBranches(t, github, ended.sha); len(runs) != 1 || !strings.HasPrefix(runs[0], conflicts.GitHubStagingRefs) {
		t.Errorf("the fake ran ci.yaml on %q at the staged commit %s; want one push under %s", runs, ended.sha, conflicts.GitHubStagingRefs)
	}
	if counts := fake.Counts(); counts.Unhandled != 0 {
		t.Errorf("the fake counted %d requests it does not answer: %+v", counts.Unhandled, counts.Requests)
	}
}
