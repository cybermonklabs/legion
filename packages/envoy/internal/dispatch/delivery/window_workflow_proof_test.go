package delivery

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/testnatsstream"
)

const windowProofRepo = "acme/widgets"

var (
	windowProofTip     = strings.Repeat("5", 40)
	windowProofNextTip = strings.Repeat("6", 40)
	windowProofZero    = strings.Repeat("0", 40)
)

// TestMergeWindowWorkflowProof runs the listener, JetStream, intake and reconciler and logs both the stored rows and GitHub requests.
func TestMergeWindowWorkflowProof(t *testing.T) {
	rows := []struct {
		name   string
		bodies bool
		run    func(*windowProof)
	}{
		{"01_ordinary_marker", true, func(p *windowProof) { p.marker("false") }},
		{"02_forced_marker", true, func(p *windowProof) { p.marker("true") }},
		{"03_deleted_base_marker", true, (*windowProof).deletion},
		{"04_lost_force_push", true, (*windowProof).lost},
		{"05_parked_force_push", true, (*windowProof).parked},
		{"06_uncertain_after_rewrite", false, (*windowProof).uncertain},
		{"06_uncertain_after_rewrite_projected", true, (*windowProof).uncertain},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			p := newWindowProof(t, row.bodies)
			row.run(p)
		})
	}
}

type windowProof struct {
	t        *testing.T
	r        *WindowReconcile
	g        *codeOwnersGitHub
	client   *envoybustest.Client
	listener *httptest.Server
	pushTime time.Time
	bodies   bool
}

func newWindowProof(t *testing.T, bodies bool) *windowProof {
	t.Helper()
	g := &codeOwnersGitHub{
		rules:      []any{codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})},
		codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @alice\n"},
		files:      map[int][]any{7: {file("skills/x/SKILL.md", "")}, 8: {file("README.md", "")}},
	}
	r := newCodeOwnersReconcile(t, g)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	capHeadWriteDeliveriesAt(t, 2)
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, r.pool, deliveryTestLeases(t, r.pool), r.github,
		events.NewBroker(), loadedSettingsCache(t, t.Context(), r.pool), NewAttributor())
	in.windowRepos = []string{windowProofRepo}
	startIntake(t, in)
	awaitBoundDurable(t, client)
	r.WithEventFeed(NewWindowEventFeed(client))
	if err := r.Repair(t.Context()); err != nil {
		t.Fatalf("cold start with the real JetStream feed: %v", err)
	}
	budget := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
	mux := http.NewServeMux()
	mux.Handle("/webhook/github", webhook.GitHubHandler("test-webhook", "@legion", "", client, nil, budget, webhook.WithBodies(bodies)))
	listener := httptest.NewServer(mux)
	t.Cleanup(listener.Close)
	p := &windowProof{t: t, r: r, g: g, client: client, listener: listener, pushTime: time.Now().UTC().Add(-time.Minute).Truncate(time.Second), bodies: bodies}
	before := p.state("cold_start")
	if before.base != "base" || len(before.marks) != 0 || !slices.Equal(before.current, []int{7, 8}) || before.fileReads != [2]int{1, 1} {
		t.Fatalf("cold-start control did not observe base, lists and both GitHub file requests: %+v", before)
	}
	return p
}

func (p *windowProof) exec(sql string, args ...any) {
	p.t.Helper()
	if _, err := p.r.pool.Exec(p.t.Context(), sql, args...); err != nil {
		p.t.Fatal(err)
	}
}

func (p *windowProof) spend() {
	p.t.Helper()
	p.exec(`insert into merge_window_file_bootstrap_budget (singleton, used, last_admitted_at) values (true, 360, clock_timestamp())
		on conflict (singleton) do update set used = excluded.used, last_admitted_at = excluded.last_admitted_at`)
}

func (p *windowProof) githubBase(tip, comparison string) {
	p.g.mu.Lock()
	defer p.g.mu.Unlock()
	p.g.base, p.g.comparison = tip, comparison
}

func (p *windowProof) push(branch, before, after, forced string, large bool) {
	p.t.Helper()
	raw, err := os.ReadFile(pushFixture)
	if err != nil {
		p.t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(raw, &fixture); err != nil {
		p.t.Fatal(err)
	}
	fixture["ref"], fixture["before"], fixture["after"] = "refs/heads/"+branch, before, after
	fixture["created"], fixture["deleted"] = false, after == windowProofZero
	if forced != "" {
		fixture["forced"] = forced == "true"
	}
	fixture["repository"] = map[string]any{
		"name": "widgets", "full_name": windowProofRepo, "owner": map[string]any{"login": "acme"},
		"default_branch": "main", "pushed_at": p.pushTime.Unix(),
	}
	p.pushTime = p.pushTime.Add(time.Second)
	if large {
		limit, known := p.client.MaxPayload(p.t.Context())
		if !known || limit <= 0 || limit >= 16<<20 {
			p.t.Fatalf("cannot exercise the projected body bound with JetStream max payload %d (known %t)", limit, known)
		}
		paths := make([]string, int(limit/120)+1)
		for i := range paths {
			paths[i] = fmt.Sprintf("fixtures/%06d/%s.txt", i, strings.Repeat("x", 120))
		}
		fixture["commits"].([]any)[0].(map[string]any)["modified"] = paths
	}
	body, err := json.Marshal(fixture)
	if err != nil {
		p.t.Fatal(err)
	}
	delivery := testID(p.t)
	req, err := http.NewRequestWithContext(p.t.Context(), http.MethodPost, p.listener.URL+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte("test-webhook"))
	mac.Write(body)
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
	res, err := p.listener.Client().Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		p.t.Fatalf("POST /webhook/github delivery=%s returned %d", delivery, res.StatusCode)
	}
	topic := contracts.GithubPushSubject("acme", "widgets", "branch", branch)
	msg, err := p.client.JS().GetLastMsg(testnatsstream.NotificationsStream, topic)
	if err != nil {
		p.t.Fatalf("read listener publication on %s: %v", topic, err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		p.t.Fatal(err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		p.t.Fatal(err)
	}
	marker := envelope.GithubBodyOmitted != nil
	markerHead := ""
	if marker {
		markerHead = envelope.GithubBodyOmitted.HeadSha
	}
	p.t.Logf("webhook HTTP=%d NATS stream_seq=%d branch=%s marker=%t projected=%t body_bytes=%d marker_after=%q payload_after=%q forced=%q",
		res.StatusCode, msg.Sequence, branch, marker, envelope.GithubBody != "", len(body), markerHead, payload["after"], payload["forced"])
	if envelope.SourceEventID != delivery || marker != large || (envelope.GithubBody != "") != (p.bodies && !large) ||
		payload["forced"] != forced || payload["after"] != after {
		p.t.Fatalf("the stored envelope did not carry this input: source_event_id=%q expected=%q payload=%s", envelope.SourceEventID, delivery, envelope.Payload)
	}
	var info *natsgo.ConsumerInfo
	waitFor(p.t, func() bool {
		info, err = p.client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= msg.Sequence && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("intake did not acknowledge stream sequence %d: %v, %v", msg.Sequence, info, err)
	})
	p.t.Logf("intake ack_floor=%d pending=%d", info.AckFloor.Stream, info.NumAckPending)
}

type windowProofState struct {
	base           string
	marks          []string
	owed, gaps     int
	saved, current []int
	budget         int
	fileReads      [2]int
	comparisons    []string
}

func (p *windowProof) state(stage string) windowProofState {
	p.t.Helper()
	var s windowProofState
	if err := p.r.pool.QueryRow(p.t.Context(), `select base_sha,
		array(select base_ref || ':uncertain=' || uncertain::text from merge_window_base_force_pushes where repo = $1 order by base_ref),
		(select count(*) from merge_window_base_moves_owed where repo = $1),
		(select count(*) from merge_window_event_gaps where repo = $1),
		array(select number from pull_request_window_files where repo = $1 order by number),
		array(select number from merge_window_current_file_lists where repo = $1 order by number),
		coalesce((select used from merge_window_file_bootstrap_budget where singleton), 0)
		from merge_window_repositories where repo = $1`, windowProofRepo).
		Scan(&s.base, &s.marks, &s.owed, &s.gaps, &s.saved, &s.current, &s.budget); err != nil {
		p.t.Fatal(err)
	}
	p.g.mu.Lock()
	s.fileReads = [2]int{p.g.fileReads[7], p.g.fileReads[8]}
	s.comparisons = slices.Clone(p.g.comparisons)
	comparison := p.g.comparison
	p.g.mu.Unlock()
	p.t.Logf("%s DB base=%q force_pushes=%v owed=%d gaps=%d saved=%v current=%v budget_used=%d; GitHub GET /pulls/{7,8}/files=%v GET /compare=%v compare_response=%q",
		stage, s.base, s.marks, s.owed, s.gaps, s.saved, s.current, s.budget, s.fileReads, s.comparisons, comparison)
	return s
}

func (p *windowProof) repair() windowProofState {
	p.t.Helper()
	if err := callPastPageRetries(p.t, p.r, func() error { return p.r.Repair(p.t.Context()) }); err != nil {
		p.t.Fatalf("WindowReconcile.Repair: %v", err)
	}
	return p.state("after_repair")
}

func (p *windowProof) marker(forced string) {
	p.t.Helper()
	p.spend()
	p.push("main", "base", windowProofTip, forced, true)
	after := p.state("after_marker")
	p.githubBase(windowProofTip, "behind")
	repaired := p.repair()
	if forced == "false" {
		if after.base != windowProofTip || len(after.marks) != 0 || !slices.Equal(after.current, []int{7, 8}) || repaired.fileReads != [2]int{1, 1} {
			p.t.Error("ordinary marker must move the base and keep both lists current without file requests")
		}
		return
	}
	if after.base != windowProofTip || !slices.Equal(after.marks, []string{"main:uncertain=false"}) || len(after.current) != 0 || !slices.Equal(after.saved, []int{7, 8}) ||
		repaired.budget != 360 || repaired.fileReads != [2]int{2, 2} || !slices.Equal(repaired.current, []int{7, 8}) {
		p.t.Error("force marker must record a confirmed rewrite and refresh both lists with the catch-up allowance spent")
	}
}

func (p *windowProof) deletion() {
	p.t.Helper()
	seedWindowHead(p.t, p.t.Context(), p.r.pool, windowProofRepo, 9, "release")
	p.exec(`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ($1, 9, 'head-9', 'release', '{release.md}', '', clock_timestamp())`, windowProofRepo)
	if before := p.state("before_deletion"); !slices.Equal(before.current, []int{7, 8, 9}) {
		p.t.Fatalf("the deletion control could not see release's saved list: %+v", before)
	}
	p.push("release", strings.Repeat("4", 40), windowProofZero, "false", true)
	s := p.state("after_deletion")
	if s.base != "base" || !slices.Equal(s.marks, []string{"release:uncertain=false"}) || !slices.Equal(s.current, []int{7, 8}) {
		p.t.Error("the release branch's deletion marker must invalidate #9 while keeping #7 and #8 current")
	}
}

func (p *windowProof) lost() {
	p.t.Helper()
	p.spend()
	seq := streamLastSeq(p.t, p.client)
	p.githubBase(windowProofTip, "diverged")
	s := p.repair()
	last := streamLastSeq(p.t, p.client)
	p.t.Logf("lost push NATS before_seq=%d after_seq=%d", seq, last)
	if last != seq || !slices.Equal(s.comparisons, []string{windowProofTip + "...base"}) || s.base != windowProofTip ||
		!slices.Equal(s.marks, []string{"main:uncertain=false"}) || s.budget != 360 || s.fileReads != [2]int{2, 2} || !slices.Equal(s.current, []int{7, 8}) {
		p.t.Error("the diverged comparison must confirm the missing push and refresh both lists with the catch-up allowance spent")
	}
}

func (p *windowProof) parked() {
	p.t.Helper()
	p.spend()
	p.exec(`alter table merge_window_base_force_pushes add constraint proof_blocked check (base_ref <> 'main')`)
	p.push("main", "base", windowProofTip, "true", false)
	s := p.state("after_check_constraint_park")
	if s.base != "base" || len(s.marks) != 0 || s.owed != 1 || s.gaps != 1 || !slices.Equal(s.current, []int{7, 8}) {
		p.t.Fatalf("the blocked intake did not park the push: %+v", s)
	}
	p.exec(`alter table merge_window_base_force_pushes drop constraint proof_blocked`)
	p.githubBase(windowProofTip, "behind")
	s = p.repair()
	if s.base != windowProofTip || s.owed != 0 || !slices.Equal(s.marks, []string{"main:uncertain=false"}) || s.budget != 360 ||
		!slices.Equal(s.comparisons, []string{windowProofTip + "...base"}) ||
		s.fileReads != [2]int{2, 2} || !slices.Equal(s.current, []int{7, 8}) {
		p.t.Error("the repair of a parked force push must confirm it and refresh both lists with the catch-up allowance spent")
	}
}

func (p *windowProof) uncertain() {
	p.t.Helper()
	p.spend()
	p.push("main", "base", windowProofTip, "true", false)
	s := p.state("after_confirmed_rewrite")
	if !slices.Equal(s.marks, []string{"main:uncertain=false"}) || len(s.current) != 0 {
		p.t.Fatalf("confirmed rewrite did not invalidate the cold-start lists: %+v", s)
	}
	p.githubBase(windowProofTip, "behind")
	repo, err := settingRepo(windowProofRepo)
	if err != nil {
		p.t.Fatal(err)
	}
	var postpone []windowFileBatch
	if err := p.r.readApprovedFiles(p.t.Context(), repo, []int{8}, &postpone, &windowPassCost{}); err != nil {
		p.t.Fatal(err)
	}
	s = p.state("after_targeted_approval_read_8")
	if s.fileReads != [2]int{1, 2} || !slices.Equal(s.current, []int{8}) {
		p.t.Fatalf("targeted approval refresh did not create a post-rewrite list for #8 alone: %+v", s)
	}
	p.push("main", windowProofTip, windowProofNextTip, "", false)
	p.githubBase(windowProofNextTip, "behind")
	s = p.state("after_missing_force_flag")
	if s.base != windowProofNextTip || !slices.Equal(s.marks, []string{"main:uncertain=true"}) || len(s.current) != 0 {
		p.t.Error("push without a force flag must record an uncertain move and leave both lists stale before repair")
	}
	s = p.repair()
	if s.budget != 360 || s.fileReads != [2]int{2, 2} || !slices.Equal(s.current, []int{7}) {
		p.t.Error("repair must refresh the older list #7 while the later list #8 waits for catch-up allowance")
	}
}
