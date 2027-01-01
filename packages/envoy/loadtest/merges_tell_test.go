package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// The driver tells the fake of each merge before it publishes either of the merge's envelopes,
// with the merge's head, author, labels and time; a merge the fake refuses is not published and
// is no merge of the record, and its two envelopes count as unacknowledged, naming the refusal.
func TestTheMergesDriverTellsTheFakeOfEachMergeBeforeItPublishesIt(t *testing.T) {
	t.Parallel()
	var order []string
	var told []githubfake.Merge
	refuse := 2
	tell := func(_ context.Context, m githubfake.Merge) error {
		told = append(told, m)
		if len(told) == refuse {
			order = append(order, "refused "+strconv.Itoa(m.Number))
			return errors.New("the fake refused it")
		}
		order = append(order, "told "+strconv.Itoa(m.Number))
		return nil
	}
	msgs, captured := capturedPublishes()
	publish := func(msg *nats.Msg) (nats.PubAckFuture, error) {
		_, payload := mergePayload(t, msg)
		name := payload["number"]
		if payload["kind"] == "workflow" {
			name = payload["head_sha"]
		}
		order = append(order, "published "+payload["kind"]+" "+name)
		return captured(msg)
	}
	authors := []string{"alice", "bob"}
	driver := &mergesDriver{perDay: 86_400 * 60, seed: 7, workflowPath: ".github/workflows/deploy.yml", heads: mergeTestHeads, authors: authors, tell: tell, publish: publish, ackWait: time.Second}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	rec := driver.run(context.Background(), from, from.Add(5*time.Second), func(context.Context, time.Time) bool { return true })
	if rec.Merges < 4 || len(told) != rec.Merges+1 {
		t.Fatalf("the fake was told %d times and the record counts %d merges; want at least 4 merges published beside the one refused", len(told), rec.Merges)
	}
	var want []string
	for n, m := range told {
		head := mergeTestHeads[n%len(mergeTestHeads)]
		if m.Repository != head.Repo || m.Number != head.Number || m.Author != authors[n%len(authors)] || !slices.Equal(m.Labels, mergeLabels) || m.MergedAt.IsZero() {
			t.Errorf("merge %d told the fake %+v; want %s#%d by %s with %v at its time", n, m, head.Repo, head.Number, authors[n%len(authors)], mergeLabels)
		}
		if n+1 == refuse {
			want = append(want, "refused "+strconv.Itoa(m.Number))
			continue
		}
		want = append(want, "told "+strconv.Itoa(m.Number), "published pr "+strconv.Itoa(m.Number), "published workflow "+githubfake.MergeCommitSHA(m.Repository, m.Number))
	}
	if !slices.Equal(order, want) {
		t.Errorf("the driver told and published in the order %q; want each merge told before its two envelopes, and the refused one not published: %q", order, want)
	}
	if rec.Unacked != 2 || rec.FirstError != "the fake refused it" || len(*msgs) != 2*rec.Merges || rec.Envelopes != 2*len(told) {
		t.Errorf("the record is %+v with %d publishes; want the refused merge's two envelopes unacknowledged, naming the refusal, and every other merge's published and counted", rec, len(*msgs))
	}
}

// A merge the driver publishes is one the server's intake completes: its pr envelope names an
// author of the population (intake skips any other before it reads GitHub), and the server's read
// of the pull request through the fake the driver told (delivery.FetchPullRequest) finds it merged
// at the envelope's time and commit, by that author, and a member of the population by the
// server's own rule (delivery.IsPopulationPR), which is what intake checks before it completes it.
func TestAMergeTheDriverPublishesIsOneTheServersIntakeCompletes(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	var open []prHead
	var heads []githubfake.Head
	for number := 101; number <= 400; number++ {
		sha := githubfake.HeadSHA("production/"+repo, number)
		open = append(open, prHead{Repo: repo, Number: number, SHA: sha, State: "open"})
		heads = append(heads, githubfake.Head{Repository: repo, Number: number, SHA: sha, State: "open"})
	}
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{repo}, Latency: githubfake.LatencyNone, Heads: heads})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ID: 4242, ClientID: "Iv1.merges", PEM: pemText}, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	settings := delivery.DeliverySettings{DeployRepo: repo, DeployWorkflowPath: ".github/workflows/deploy.yml", PopulationAuthors: []string{"alice", "bob"}}
	msgs, publish := capturedPublishes()
	driver := &mergesDriver{
		perDay: 86_400, seed: 3, workflowPath: settings.DeployWorkflowPath, heads: open, authors: settings.PopulationAuthors,
		tell: func(ctx context.Context, m githubfake.Merge) error {
			return githubfake.TellMerge(ctx, server.Client(), server.URL, m)
		},
		publish: publish, ackWait: time.Second,
	}
	from := time.Now().Add(-time.Hour).Truncate(time.Second)
	rec := driver.run(t.Context(), from, from.Add(time.Minute), func(context.Context, time.Time) bool { return true })
	if rec.Merges == 0 || rec.Unacked != 0 {
		t.Fatalf("the driver's record is %+v; want merges, every envelope acknowledged", rec)
	}
	for i := 0; i < len(*msgs); i += 2 {
		_, payload := mergePayload(t, (*msgs)[i])
		if !slices.Contains(settings.PopulationAuthors, payload["author"]) {
			t.Errorf("merge %s#%s names the author %q, whom intake skips: want one of the population %v", payload["repo"], payload["number"], payload["author"], settings.PopulationAuthors)
		}
		number, err := strconv.Atoi(payload["number"])
		if err != nil {
			t.Fatal(err)
		}
		fetched, err := delivery.FetchPullRequest(t.Context(), clock.Real(), client, "acme", "widgets", number)
		if err != nil {
			t.Fatalf("the server's read of #%d through the fake: %v", number, err)
		}
		mergedAt, err := time.Parse(time.RFC3339, payload["merged_at"])
		if err != nil {
			t.Fatal(err)
		}
		if fetched.MergedAt == nil || !fetched.MergedAt.Equal(mergedAt) || fetched.MergeCommitSHA == nil || *fetched.MergeCommitSHA != payload["merge_commit_sha"] {
			t.Errorf("the server read #%d merged at %v at %v; want merged at the envelope's %s at %s", number, fetched.MergedAt, fetched.MergeCommitSHA, mergedAt, payload["merge_commit_sha"])
			continue
		}
		raw := delivery.RawPullRequest{Repo: repo, Number: number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
		if member, err := delivery.IsPopulationPR(raw, settings); err != nil || !member {
			t.Errorf("the server's population rule read #%d by %q with labels %v as a member %t, %v; want a member", number, fetched.Author, fetched.Labels, member, err)
		}
	}
}

// A copy of production names real repositories, and its log may hold counts, kinds and ids only. So
// with made-up delivery settings no line of the merges driver's start or of delivery-settings, and no
// error of either, names the deploy repository or its workflow's file.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient, through the tell startMerges gives the driver), whose idle connections another test's httptest.Server.Close closes.
func TestTheMergesDriverAndTheDeliverySettingsNameNoRepository(t *testing.T) {
	const repo, elsewhere = "plover-works/ledger", "plover-works/teams"
	const settings = `{"deploy_repo":"` + repo + `","deploy_workflow_path":".github/workflows/plover.yaml","population_authors":["alice","bob"]`
	holdsNone := func(what, text string) {
		t.Helper()
		for _, word := range []string{"plover", mergesDeliverySettings.DeployRepo, mergesDeliverySettings.DeployWorkflowPath} {
			if strings.Contains(text, word) {
				t.Errorf("%s: %q names %q", what, text, word)
			}
		}
	}
	held, put := settings+"}", http.StatusOK
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(put)
			return
		}
		_, _ = io.WriteString(w, held)
	}))
	t.Cleanup(dispatch.Close)
	a := newAPI(dispatch.URL, "token", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	head := prHead{Repo: elsewhere, Number: 7, SHA: githubfake.HeadSHA(repo, 7), State: "open"}
	var logged strings.Builder
	st := &step{cfg: runConfig{rngSeed: 1, merges: mergesConfig{perDay: 100, headsPath: "seeded-heads.json", heads: []prHead{head}}}, lg: log.New(&logged, "", 0)}
	if _, err := st.startMerges(t.Context(), a); err == nil || !strings.Contains(err.Error(), "none of the 1 heads of -merge-heads seeded-heads.json is an open one of the deploy repository") {
		t.Errorf("the driver with no head of the deploy repository answered %v, want a refusal that counts the heads", err)
	} else {
		holdsNone("the driver with no head of the deploy repository", err.Error())
	}

	head.Repo = repo
	st.cfg.merges.heads = []prHead{head}
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{repo}, Latency: githubfake.LatencyNone,
		Heads: []githubfake.Head{{Repository: repo, Number: head.Number, SHA: head.SHA, State: head.State}}})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	_, natsURL := testnats.Start(t)
	js, err := testnats.Connect(t, natsURL).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "MERGES_NAMES", Subjects: []string{contracts.GithubTopicPrefix + ">"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	st.cfg.githubFake, st.cfg.ep.dispatch, st.cfg.ep.nats = github.URL, dispatch.URL, natsURL
	run, err := st.startMerges(t.Context(), a)
	if err != nil {
		t.Fatalf("the driver did not start: %v", err)
	}
	run.stop()
	if got, want := logged.String(), "merges: 100 a day of the deploy repository's 1 open heads by 2 population authors, 0 delivery views, 0 copies of each\n"; got != want {
		t.Errorf("the driver's start logged %q, want %q", got, want)
	}
	holdsNone("the driver's start", logged.String())

	for _, row := range []struct {
		what, held string
		put        int
		refused    bool
	}{
		{"settings of the copy's own", settings + `,"updated_by":{"kind":"user","id":"alice"}}`, http.StatusOK, false},
		{"settings that the load test gave", settings + `,"updated_by":{"kind":"session","id":"` + deliverySettingsSession + `"}}`, http.StatusOK, false},
		{"no settings", "null", http.StatusOK, false},
		{"no settings and a refused write", "null", http.StatusConflict, true},
	} {
		held, put = row.held, row.put
		logged.Reset()
		err := giveDeliverySettings(t.Context(), a, filepath.Join(t.TempDir(), "delivery-settings.json"), log.New(&logged, "", 0))
		if (err != nil) != row.refused || (logged.Len() == 0) != row.refused {
			t.Errorf("delivery-settings on a copy with %s answered %v and logged %q, want an error %t and else a line", row.what, err, logged.String(), row.refused)
		}
		holdsNone("delivery-settings on a copy with "+row.what, fmt.Sprint(logged.String(), err))
	}
}

// A request that failed below HTTP is recorded by its failure alone: its URL can hold an owner, a
// repository, a branch or a file.
func TestATransportErrorIsToldWithoutItsURL(t *testing.T) {
	t.Parallel()
	a := newAPI("http://127.0.0.1:1", "token", 1)
	res := a.call(t.Context(), http.MethodGet, "/api/v2/repositories/plover-works/ledger/forward-merge?base=plover", who{}, nil)
	if res.err == nil || !strings.Contains(res.err.Error(), "plover") {
		t.Fatalf("a request to a closed port answered %v, want net/http's error with the URL", res.err)
	}
	if text := transportErrorText(res.err); !strings.Contains(text, "connection refused") || strings.Contains(text, "plover") {
		t.Errorf("the failure is told as %q, want it without the URL", text)
	}
}

// The merges driver starts on a copy of the seed as tenfold --seed --merges-per-day's pre-window
// phase starts it, once loadgen pr-heads has written the copy's heads as github_fake_start writes
// them and loadgen delivery-settings has given the copy its delivery settings through the route of
// a Dispatch whose GitHub is the fake: the copy's delivery settings name a deploy repository whose
// open heads seeded-heads.json lists and the fake serves, each source head with its replica's for
// the phase's copies, the driver reads them as the load test's by delivery-settings' record
// (merges.json's settings_given), the delivery views are each answered their snapshot, and a merge
// the driver tells the fake of, by an author of the settings' population, is one the server's
// intake completes. The log of pr-heads names no repository. Before delivery-settings the copy holds no delivery settings, and the driver is
// refused, naming them. The phase's start publishes nothing, and the measured run's start publishes
// the two envelopes of the merge before the warm-up.
//
//nolint:paralleltest // it sends on http.DefaultTransport (shortClient, through the tell startMerges gives the driver), whose idle connections another test's httptest.Server.Close closes.
func TestTheMergesDriverStartsOnACopyOfTheSeed(t *testing.T) {
	database, handler, start, end := seedTestDatabase(t)
	ctx := context.Background()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	dispatch := httptest.NewServer(handler)
	t.Cleanup(dispatch.Close)
	a := newAPI(dispatch.URL, mixAgentToken, 4)
	_, natsURL := testnats.Start(t)
	const views = 2
	st := &step{cfg: runConfig{rngSeed: 1, merges: mergesConfig{perDay: mergesPerDayTenfold, views: views}}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.dispatch, st.cfg.ep.nats = dispatch.URL, natsURL
	st.mix = &mixRun{setup: &mixSetup{opt: mixReplayOptions{phaseCopies: 2}, copy: *rec}}
	if _, err := st.startMerges(ctx, a); err == nil || !strings.Contains(err.Error(), "the copy has no delivery settings") {
		t.Fatalf("the merges driver on a seed's copy before delivery-settings answered %v, want the refusal of a copy with no delivery settings", err)
	}

	dir := t.TempDir()
	if err := writeCopyRecordFile(dir, rec); err != nil {
		t.Fatal(err)
	}
	pg := isolatedTestDatabaseURL(t, ctx, database)
	st.cfg.merges.headsPath = filepath.Join(dir, "seeded-heads.json")
	printed, err := os.Create(filepath.Join(dir, "pr-heads.log"))
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = printed
	err = runPRHeads([]string{"-pg-file", writeSecretFile(t, dir, "pg-url", []byte(pg)), "-copy", filepath.Join(dir, copyRecordFile),
		"-out", st.cfg.merges.headsPath, "-seed-repos", "cybermonklabs/legion,theorem-labs/agent-infra"})
	os.Stderr = stderr
	if err != nil {
		t.Fatalf("pr-heads on the seed's copy: %v", err)
	}
	if text, err := os.ReadFile(printed.Name()); err != nil || !strings.Contains(string(text), " clone heads in 2 repositories\n") ||
		strings.Contains(string(text), "cybermonklabs/") || strings.Contains(string(text), "theorem-labs/") {
		t.Errorf("pr-heads on the seed's copy logged %q (%v), want the number of its repositories and no name of one", text, err)
	}
	if st.cfg.merges.heads, err = readMergeHeads(st.cfg.merges.headsPath); err != nil {
		t.Fatal(err)
	}
	heads, err := githubfake.ReadHeads(ctx, pg)
	if err != nil {
		t.Fatal(err)
	}
	var repos []string
	for _, h := range heads {
		if !slices.Contains(repos, h.Repository) {
			repos = append(repos, h.Repository)
		}
	}
	fake, err := githubfake.New(githubfake.Options{Repositories: repos, Latency: githubfake.LatencyNone, Heads: heads})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	st.cfg.githubFake = github.URL
	_, pemText := githubtest.Key(t)
	app := &auth.AppConfig{ID: 4242, ClientID: "Iv1.merges", PEM: pemText}
	withApp := httptest.NewServer(newAgentTestServerWith(t, database, func(in *dispatchapi.DepsInput) {
		in.App, in.GitHubAPIBase = app, github.URL
	}))
	t.Cleanup(withApp.Close)
	record := filepath.Join(dir, "delivery-settings.json")
	var owner string
	if err := database.Pool.QueryRow(ctx, `select email from people order by email limit 1`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	personal, err := newMixOpaqueToken("dsp_")
	if err != nil {
		t.Fatal(err)
	}
	if err := storeMixPersonalToken(ctx, database.Pool, owner, personal); err != nil {
		t.Fatal(err)
	}
	if err := runDeliverySettings([]string{"-url", withApp.URL, "-token-file", writeSecretFile(t, dir, "token", []byte(personal)), "-out", record}); err != nil {
		t.Fatalf("delivery-settings on the seed's copy: %v", err)
	}
	if st.cfg.merges.settingsGiven, err = readMergeSettings(record); err != nil {
		t.Fatal(err)
	}

	js, err := testnats.Connect(t, natsURL).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	const stream = "MERGES_START"
	if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{contracts.GithubTopicPrefix + ">"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	published := func() uint64 {
		t.Helper()
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Msgs
	}
	run, err := st.startMerges(ctx, a)
	if err != nil {
		t.Fatalf("the merges driver did not start on the seed's copy: %v", err)
	}
	if n := published(); n != 0 {
		t.Errorf("the start of the phase's merges published %d messages, want none", n)
	}
	t.Cleanup(run.stop)
	if !run.driver.settingsGiven {
		t.Error("the merges driver read the settings delivery-settings gave the copy as the copy's own; want them read as given, which merges.json records")
	}
	testwait.Until(t, "each delivery view to be answered its snapshot", func() (int64, bool) {
		answered := run.views.answered.Load()
		return answered, answered == views
	})
	settings, err := delivery.GetSettings(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	client, err := githubapp.New(app, github.URL)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	merges := run.driver.mergesOf(0, at, at.Unix())
	if len(merges) != 2 {
		t.Fatalf("the phase's first arrival makes %d merges, want one of each of its 2 copies", len(merges))
	}
	for _, m := range merges {
		if m.head.Repo != settings.DeployRepo || m.head.State != "open" {
			t.Errorf("merge %d closes %s#%d (%s), want an open head of %s, the deploy repository", m.n, m.head.Repo, m.head.Number, m.head.State, settings.DeployRepo)
		}
		if err := run.driver.tell(ctx, m.told()); err != nil {
			t.Fatalf("the fake refused merge %d of %s#%d: %v", m.n, m.head.Repo, m.head.Number, err)
		}
		owner, name, _ := strings.Cut(m.head.Repo, "/")
		fetched, err := delivery.FetchPullRequest(ctx, clock.Real(), client, owner, name, m.head.Number)
		if err != nil {
			t.Fatalf("the server's read of %s#%d through the fake: %v", m.head.Repo, m.head.Number, err)
		}
		if fetched.MergedAt == nil {
			t.Fatalf("the server read %s#%d unmerged after the driver told the fake of its merge", m.head.Repo, m.head.Number)
		}
		raw := delivery.RawPullRequest{Repo: m.head.Repo, Number: m.head.Number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
		if member, err := delivery.IsPopulationPR(raw, settings); err != nil || !member {
			t.Errorf("the server's population rule read %s#%d by %q as a member %t, %v; want a member of the seed's copy's population %v",
				m.head.Repo, m.head.Number, fetched.Author, member, err, settings.PopulationAuthors)
		}
	}

	st.mix = nil
	measured, err := st.startMerges(ctx, a)
	if err != nil {
		t.Fatalf("the measured run's merges did not start on the seed's copy: %v", err)
	}
	t.Cleanup(measured.stop)
	if n := published(); n != 2 {
		t.Errorf("the start of the measured run's merges published %d messages, want the two envelopes of one merge", n)
	}
}
