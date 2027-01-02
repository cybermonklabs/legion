package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest/explore"
)

// mappedStall bounds, in real time, how long a step of these tests waits for the read it moved to
// reach GitHub or return: a read that does neither waits on another read.
const mappedStall = 10 * time.Second

// Reads these tests make that the explorer's ops do not: a read of the App's scope, and a POST.
const (
	opAppRead explore.OpKind = 200 + iota
	opPostRead
)

// mappedClients is clients of one shared ConditionalReads over the explorer's fake GitHub.
type mappedClients struct {
	clients []*Client
}

func newMappedClients(t *testing.T, cfg explore.Config, reads *ConditionalReads, transport http.RoundTripper) *mappedClients {
	t.Helper()
	system := &mappedClients{}
	for _, cc := range cfg.Clients {
		client, err := NewRepositoryReader(explore.Base,
			func(context.Context, string, string) (string, int64, time.Time, error) {
				return "", 0, time.Time{}, errors.New("no token source in this test")
			},
			WithHTTPClient(&http.Client{Transport: transport}),
			WithConditionalReads(reads),
			WithRequestTimeout(time.Hour))
		if err != nil {
			t.Fatalf("build a client: %v", err)
		}
		expires := time.Now().Add(24 * time.Hour)
		tokens := make([]string, 0, len(cc.Tokens))
		for token := range cc.Tokens {
			tokens = append(tokens, token)
		}
		slices.Sort(tokens)
		for _, token := range tokens {
			client.RegisterInstallationToken(token, cc.Tokens[token], expires)
		}
		system.clients = append(system.clients, client)
	}
	return system
}

// Do runs op and renders its answer as its status and the first bytes of its body.
func (s *mappedClients) Do(ctx context.Context, op explore.Op) string {
	c := s.clients[op.Client]
	var (
		body   []byte
		status int
		err    error
	)
	switch op.Kind {
	case explore.OpRepository:
		answer, err := c.Repository(ctx, op.Token, op.Owner, op.Name)
		if err != nil {
			return "err=" + err.Error()
		}
		return fmt.Sprintf("repository id=%d branch=%s", answer.ID, answer.DefaultBranch)
	case explore.OpUser:
		answer, err := c.RepositoryAuthorityREST(ctx, UserCredential(op.Token, explore.UserID), op.Owner, op.Name)
		if err != nil {
			return "err=" + err.Error()
		}
		return fmt.Sprintf("repository id=%d", answer.ID)
	case explore.OpRead:
		body, status, _, err = c.Read(ctx, op.Token, op.Path)
	case explore.OpReadAccept:
		body, status, _, err = c.readREST(ctx, http.MethodGet, c.base+op.Path, op.Token,
			restOptions{scope: c.TokenScope(op.Token), limit: responseLimit, raw: true, accept: explore.AcceptRaw})
	case explore.OpOwnValidator:
		body, status, _, err = c.readREST(ctx, http.MethodGet, c.base+op.Path, op.Token,
			restOptions{scope: c.TokenScope(op.Token), etag: op.ETag, limit: responseLimit, raw: true})
	case explore.OpUnconditional:
		body, status, _, err = c.Read(Unconditional(ctx), op.Token, op.Path)
	case opAppRead:
		body, status, _, err = c.readREST(ctx, http.MethodGet, c.base+op.Path, op.Token,
			restOptions{scope: AppScope, limit: responseLimit, raw: true})
	case opPostRead:
		body, status, _, err = c.readREST(ctx, http.MethodPost, c.base+op.Path, op.Token,
			restOptions{scope: c.TokenScope(op.Token), limit: responseLimit, raw: true})
	default:
		return "unknown op"
	}
	if err != nil {
		return "err=" + err.Error()
	}
	return fmt.Sprintf("status=%d body=%s", status, body[:min(len(body), 16)])
}

// quietClients answers every op with "", for explore.Check where only requests are compared.
type quietClients struct{ *mappedClients }

func (q quietClients) Do(ctx context.Context, op explore.Op) string {
	q.mappedClients.Do(ctx, op)
	return ""
}

// mappedRun moves the reads of one test one at a time against the fake, which holds each request
// until the test releases it.
type mappedRun struct {
	t        *testing.T
	h        *explore.Harness
	clients  *mappedClients
	next     int
	finished bool
}

func newMappedRun(t *testing.T, cfg explore.Config, reads *ConditionalReads) *mappedRun {
	t.Helper()
	h := explore.NewHarness(explore.NewGitHub(cfg), mappedStall)
	run := &mappedRun{t: t, h: h, clients: newMappedClients(t, cfg, reads, h.Transport())}
	t.Cleanup(run.finish)
	return run
}

// finish releases every held request and waits for every read to return.
func (r *mappedRun) finish() {
	if !r.finished {
		r.finished = true
		r.h.Finish(1 << 20)
	}
}

// start starts op as a new read and returns once its request is at GitHub or it returned.
func (r *mappedRun) start(op explore.Op) int {
	read := r.next
	r.next++
	r.h.Start(read, func(ctx context.Context) string { return r.clients.Do(ctx, op) })
	return read
}

// sent is the requests read sent so far.
func (r *mappedRun) sent(read int) []explore.Request {
	var sent []explore.Request
	for _, request := range r.h.Requests() {
		if request.Actor == read {
			sent = append(sent, request)
		}
	}
	return sent
}

// complete answers read's requests until it returns, and returns its requests and its answer.
func (r *mappedRun) complete(read int) ([]explore.Request, string) {
	for range 8 {
		if !r.h.Release(read) {
			break
		}
	}
	answer, _ := r.h.Verdict(read)
	return r.sent(read), answer
}

// read runs op to its answer and returns its one request.
func (r *mappedRun) read(op explore.Op) (explore.Request, string) {
	r.t.Helper()
	sent, answer := r.complete(r.start(op))
	if len(sent) != 1 {
		r.t.Fatalf("%s sent %d requests, want 1: %v", op, len(sent), sent)
	}
	return sent[0], answer
}

// apply changes the fake by event kind on its first repository.
func (r *mappedRun) apply(kind explore.EventKind) { r.h.Apply(explore.Event{Kind: kind}) }

// mappedConfig is one client of installations 7 and 9 over three repositories and fillers of
// installation 7.
func mappedConfig(fillers int) explore.Config {
	cfg := explore.Config{Role: explore.RoleAPI, Clients: []explore.ClientConfig{explore.StandardClient(0)},
		Repos: []explore.RepoConfig{
			{ID: 7, Owner: "acme", Name: "widgets", DefaultBranch: "main"},
			{ID: 8, Owner: "acme", Name: "gadgets", DefaultBranch: "trunk"},
			{ID: 11, Owner: "acme", Name: "gizmos", DefaultBranch: "main"},
		}}
	for i := range fillers {
		cfg.Fillers = append(cfg.Fillers, explore.FillerConfig{Owner: "acme", Name: "f" + strconv.Itoa(i)})
	}
	return cfg
}

func repositoryRead(installation int64, name string) explore.Op {
	return explore.Op{Kind: explore.OpRepository, Token: explore.Token(installation, 0, "a"), Owner: "acme", Name: name}
}

func fillerRead(i int) explore.Op {
	return explore.Op{Kind: explore.OpRead, Token: explore.Token(7, 0, "a"),
		Path: explore.FillerConfig{Owner: "acme", Name: "f" + strconv.Itoa(i)}.Path()}
}

// keyOf is the cache key of a request an installation's token sent.
func keyOf(installation int64, request explore.Request) string {
	return conditionalKey(InstallationScope(installation), request.Accept, request.URL)
}

// mappedReads is a cache whose least-recently-used part holds limit bytes, with the repository map.
func mappedReads(limit int64) *ConditionalReads {
	reads := newConditionalReads(limit)
	reads.repositories = newRepositoryStore()
	return reads
}

// oneAnswerBound is a bound of the least-recently-used cache that holds one of cfg's answers and
// not two, measured on the cache itself.
func oneAnswerBound(t *testing.T, cfg explore.Config) int64 {
	t.Helper()
	measure := newConditionalReads(1 << 30)
	run := newMappedRun(t, cfg, measure)
	run.read(fillerRead(0))
	run.finish()
	measure.mu.Lock()
	defer measure.mu.Unlock()
	held := measure.kept.Held()
	return held + held/2
}

// mapped is the repository map's entries and bytes.
func mapped(reads *ConditionalReads) (int, int64) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	return reads.repositories.Len(), reads.repositories.Held()
}

// mappedEntry is the repository map's answer under key.
func mappedEntry(t *testing.T, reads *ConditionalReads, key string) keptAnswer {
	t.Helper()
	reads.mu.Lock()
	value, found := reads.repositories.Get(key)
	reads.mu.Unlock()
	if !found {
		t.Fatalf("the repository map holds no entry for %q", key)
	}
	answer, decoded := decodeAnswer(value)
	if !decoded {
		t.Fatalf("the repository map's entry for %q does not decode", key)
	}
	return answer
}

func TestARepositoryKeyIsTheRepositoryReadOrItsRedirect(t *testing.T) {
	t.Parallel()
	const base = "https://api.github.com"
	installation := InstallationScope(7)
	for _, row := range []struct {
		scope, url string
		want       bool
	}{
		{installation, base + "/repos/o/r", true},
		{installation, "https://ghe.example/api/v3/repos/o/r", true},
		{installation, base + "/repositories/123", true},
		{installation, base + "/repos/repos/r", true},
		{installation, base + "/repos/o/r/pulls", false},
		{installation, base + "/repos/o", false},
		{installation, base + "/orgs/o/repos", false},
		{installation, base + "/repos/o/r?per_page=1", false},
		{installation, base + "/repos/o/r?", false},
		{installation, base + "/repos/o/r#readme", false},
		{installation, base + "/repos/o/r/", false},
		{installation, base + "/repositories/abc", false},
		{installation, base + "/repositories/123/pulls", false},
		{installation, base + "/repos/repos/r/pulls", false},
		{installation, base + "/repos/o/r/contents/repos/a/b", false},
		{UserScope(42), base + "/repos/o/r", false},
		{UserScope(42), base + "/repositories/123", false},
		{AppScope, base + "/repos/o/r", false},
		{AppIDScope(5), base + "/repos/o/r", false},
		{"", base + "/repos/o/r", false},
	} {
		key := conditionalKey(row.scope, "application/vnd.github+json", row.url)
		if got := repositoryKey(key); got != row.want {
			t.Errorf("repositoryKey of %q is %t, want %t", key, got, row.want)
		}
	}
	if repositoryKey(installation + " " + base + "/repos/o/r") {
		t.Errorf("repositoryKey of a key with no scope separator is true, want false")
	}
}

func TestARepositoryAnswerOutlivesEveryOtherAnswer(t *testing.T) {
	t.Parallel()
	const others = 50
	cfg := mappedConfig(others)
	bound := oneAnswerBound(t, cfg)
	reads := mappedReads(bound)
	run := newMappedRun(t, cfg, reads)
	repositories := []explore.Op{repositoryRead(7, "widgets"), repositoryRead(7, "gadgets")}
	etags := map[string]string{}
	for _, op := range repositories {
		sent, _ := run.read(op)
		if sent.Validator != "" || sent.Status != http.StatusOK || sent.ETag == "" {
			t.Fatalf("the first read of acme/%s: %s, want a 200 with an ETag and no If-None-Match", op.Name, sent)
		}
		etags[op.Name] = sent.ETag
	}
	for i := range others {
		if sent, _ := run.read(fillerRead(i)); sent.Validator != "" {
			t.Fatalf("the first read of filler %d carried If-None-Match %q", i, sent.Validator)
		}
	}
	if sent, _ := run.read(fillerRead(0)); sent.Validator != "" {
		t.Fatalf("the reread of the first of %d other answers carried If-None-Match %q: the cache held more than its bound of %d bytes",
			others, sent.Validator, bound)
	}
	for _, op := range repositories {
		sent, _ := run.read(op)
		if sent.Validator != etags[op.Name] || sent.Status != http.StatusNotModified {
			t.Errorf("the repository read after %d other answers carried If-None-Match %q, want %q (acme/%s answered %d)",
				others+1, sent.Validator, etags[op.Name], op.Name, sent.Status)
		}
	}
	if entries, _ := mapped(reads); entries != len(repositories) {
		t.Errorf("the repository map holds %d entries, want %d", entries, len(repositories))
	}
	reads.mu.Lock()
	held := reads.kept.Held()
	reads.mu.Unlock()
	if held > bound {
		t.Errorf("the cache holds %d bytes, past its bound of %d", held, bound)
	}
}

func TestANotModifiedRepositoryAnswerPersistsItsNewETag(t *testing.T) {
	t.Parallel()
	reads := mappedReads(1 << 30)
	run := newMappedRun(t, mappedConfig(0), reads)
	widgets := repositoryRead(7, "widgets")
	first, _ := run.read(widgets)
	key := keyOf(7, first)
	strong, weak := first.ETag, "W/"+first.ETag

	run.apply(explore.Header)
	if sent, _ := run.read(widgets); sent.Validator != strong || sent.Status != http.StatusNotModified {
		t.Fatalf("the read after a header change: %s, want a 304 to If-None-Match %q", sent, strong)
	}
	if got := mappedEntry(t, reads, key).header.Get("X-Explore-Hdr"); got != "1" {
		t.Errorf("after a 304 that changed X-Explore-Hdr to 1, the map's entry carries X-Explore-Hdr %q", got)
	}

	run.apply(explore.FlipWeak)
	if sent, _ := run.read(widgets); sent.Status != http.StatusNotModified || sent.ETag != weak {
		t.Fatalf("the read after the ETag turned weak: %s, want a 304 naming %q", sent, weak)
	}
	if next, _ := run.read(widgets); next.Validator != weak {
		t.Errorf("after a 304 that named ETag %q, the next read sent If-None-Match %q", weak, next.Validator)
	}

	// A strong ETag does not match a held weak one (etagMatchesHeld): the entry keeps the weak ETag,
	// as main's cache does.
	run.apply(explore.FlipWeak)
	if sent, _ := run.read(widgets); sent.Status != http.StatusNotModified || sent.ETag != strong {
		t.Fatalf("the read after the ETag turned strong: %s, want a 304 naming %q", sent, strong)
	}
	if next, _ := run.read(widgets); next.Validator != weak {
		t.Errorf("after a 304 that named strong ETag %q against the held %q, the next read sent If-None-Match %q, want %q as main's cache",
			strong, weak, next.Validator, weak)
	}
}

func TestTheRepositoryMapKeysByAcceptAsMainDoes(t *testing.T) {
	t.Parallel()
	reads := mappedReads(1 << 30)
	run := newMappedRun(t, mappedConfig(0), reads)
	token := explore.Token(7, 0, "a")
	asJSON := explore.Op{Kind: explore.OpRead, Token: token, Path: "/repos/acme/widgets"}
	asRaw := explore.Op{Kind: explore.OpReadAccept, Token: token, Path: "/repos/acme/widgets"}

	first, _ := run.read(asJSON)
	raw, _ := run.read(asRaw)
	if raw.Validator != "" {
		t.Errorf("the raw read of acme/widgets after its JSON read carried If-None-Match %q: one entry answers both media types", raw.Validator)
	}
	if entries, _ := mapped(reads); entries != 2 {
		t.Errorf("the repository map holds %d entries after a JSON read and a raw read of one repository, want 2", entries)
	}
	again, answer := run.read(asJSON)
	if again.Validator != first.ETag || again.Status != http.StatusNotModified {
		t.Errorf("the second JSON read: %s, want a 304 to If-None-Match %q", again, first.ETag)
	}
	if !strings.HasPrefix(answer, "status=200 body={") {
		t.Errorf("the second JSON read of acme/widgets answered %s, want the JSON body", answer)
	}
	rawAgain, rawAnswer := run.read(asRaw)
	if rawAgain.Validator != raw.ETag || rawAgain.Status != http.StatusNotModified {
		t.Errorf("the second raw read: %s, want a 304 to If-None-Match %q", rawAgain, raw.ETag)
	}
	if !strings.HasPrefix(rawAnswer, "status=200 body=raw:") {
		t.Errorf("the second raw read of acme/widgets answered %s, want the raw body", rawAnswer)
	}
}

func TestTheLaterLandingWritesTheRepositoryEntry(t *testing.T) {
	t.Parallel()
	widgets := repositoryRead(7, "widgets")
	t.Run("two answers", func(t *testing.T) {
		t.Parallel()
		run := newMappedRun(t, mappedConfig(0), mappedReads(1<<30))
		one, two := run.start(widgets), run.start(widgets)
		run.h.Release(one)
		run.apply(explore.Bump)
		sent, _ := run.complete(two)
		later := sent[0].ETag
		if after, _ := run.read(widgets); after.Validator != later {
			t.Errorf("after the later landing of ETag %q, the next read sent If-None-Match %q", later, after.Validator)
		}
	})
	t.Run("a 304 against a replaced entry", func(t *testing.T) {
		t.Parallel()
		reads := mappedReads(1 << 30)
		run := newMappedRun(t, mappedConfig(0), reads)
		first, _ := run.read(widgets)
		key, weak := keyOf(7, first), "W/"+first.ETag
		one := run.start(widgets)
		run.apply(explore.FlipWeak)
		two := run.start(widgets)
		run.complete(two)
		run.apply(explore.Header)
		run.complete(one)
		entry := mappedEntry(t, reads, key)
		if entry.etag != weak || entry.header.Get("X-Explore-Hdr") != "0" {
			t.Errorf("read 1's 304, sent against the entry that read 2's 304 replaced, left ETag %q X-Explore-Hdr %q, want read 2's %q and %q",
				entry.etag, entry.header.Get("X-Explore-Hdr"), weak, "0")
		}
		if after, _ := run.read(widgets); after.Validator != weak {
			t.Errorf("after both 304s landed, the next read sent If-None-Match %q, want %q", after.Validator, weak)
		}
	})
}

func TestTwoReadsOfOneRepositoryAtOnceEachSendTheirOwnRequest(t *testing.T) {
	t.Parallel()
	widgets := repositoryRead(7, "widgets")
	for _, primed := range []bool{false, true} {
		t.Run(fmt.Sprintf("primed=%t", primed), func(t *testing.T) {
			t.Parallel()
			run := newMappedRun(t, mappedConfig(0), mappedReads(1<<30))
			want := ""
			if primed {
				first, _ := run.read(widgets)
				want = first.ETag
			}
			one := run.start(widgets)
			two := run.start(widgets)
			if !run.h.Holds(two) {
				t.Fatalf("read 2 sent no request of its own while read 1's request was at GitHub")
			}
			if sent := run.sent(two); len(sent) != 1 || sent[0].Validator != want {
				t.Errorf("read 2 sent validator %q, want the map's %q at its send (%v)", sent[0].Validator, want, sent)
			}
			run.complete(one)
			run.complete(two)
		})
	}
}

func TestAnUntaggedOrOversizedRepositoryAnswerIsDroppedAsMainDropsIt(t *testing.T) {
	t.Parallel()
	widgets := repositoryRead(7, "widgets")
	for _, event := range []struct {
		name string
		kind explore.EventKind
	}{{"untagged", explore.Untagged}, {"oversized", explore.Oversize}} {
		t.Run(event.name, func(t *testing.T) {
			t.Parallel()
			reads := mappedReads(1 << 30)
			run := newMappedRun(t, mappedConfig(0), reads)
			first, _ := run.read(widgets)
			run.apply(explore.Bump)
			run.apply(event.kind)
			if sent, _ := run.read(widgets); sent.Validator != first.ETag || sent.Status != http.StatusOK {
				t.Fatalf("the %s read: %s, want a 200 to If-None-Match %q", event.name, sent, first.ETag)
			}
			if entries, held := mapped(reads); entries != 0 || held != 0 {
				t.Errorf("after an %s answer the repository map holds %d entries of %d bytes, want none: it kept what main drops", event.name, entries, held)
			}
			run.apply(event.kind)
			if sent, _ := run.read(widgets); sent.Validator != "" {
				t.Errorf("the read after an %s answer carried If-None-Match %q, want none", event.name, sent.Validator)
			}
		})
	}
}

// s2Schedule is the review's schedule S2 on a one-answer cache: X and then the repository R fill
// the cache; X is read and held; Y evicts; X lands; two reads of X at once.
func s2Schedule(cfg explore.Config) explore.Schedule {
	x, y := fillerRead(0), fillerRead(1)
	b := explore.NewBuilder(cfg)
	b.Release(b.Start(x))
	b.Release(b.Start(repositoryRead(7, "widgets")))
	held := b.Start(x)
	b.Release(b.Start(y))
	b.Release(held)
	first, second := b.Start(x), b.Start(x)
	b.Release(first)
	b.Release(second)
	return b.Schedule()
}

// requestDifference is the first request where got and want differ, or "".
func requestDifference(got, want []explore.Request) string {
	for i := range max(len(got), len(want)) {
		if i >= len(got) || i >= len(want) {
			return fmt.Sprintf("%d requests, want %d", len(got), len(want))
		}
		g, w := got[i], want[i]
		if g.Actor != w.Actor || g.Hop != w.Hop || g.Step != w.Step || g.Method != w.Method || g.URL != w.URL || g.Accept != w.Accept ||
			g.Validator != w.Validator || g.Credential != w.Credential || g.Status != w.Status {
			return fmt.Sprintf("request %d: %s, want %s", i, g, w)
		}
	}
	return ""
}

func TestAWorkerCacheSendsWhatMainSends(t *testing.T) {
	t.Parallel()
	cfg := mappedConfig(2)
	cfg.Role = explore.RoleWorker
	cfg.Limit = oneAnswerBound(t, cfg)
	s := s2Schedule(cfg)

	worker := NewConditionalReads()
	if worker.KeepsRepositories() {
		t.Fatalf("NewConditionalReads keeps repository answers apart: a worker's cache is not main's")
	}
	worker.kept = bytelru.New[string, []byte](cfg.Limit)
	built := newConditionalReads(cfg.Limit)
	run := func(reads *ConditionalReads) explore.Run {
		return explore.RunSystem(s, func(transport http.RoundTripper) explore.System {
			return newMappedClients(t, cfg, reads, transport)
		}, mappedStall)
	}
	workerRun, builtRun := run(worker), run(built)
	model := explore.RunModel(s, false)
	if difference := requestDifference(workerRun.Requests, model.Requests); difference != "" {
		t.Errorf("a worker cache sent what main's does not: %s", difference)
	}
	if difference := requestDifference(workerRun.Requests, builtRun.Requests); difference != "" {
		t.Errorf("a worker cache sent what a cache of main's constructor does not: %s", difference)
	}
	worker.mu.Lock()
	workerHeld := worker.kept.Held()
	worker.mu.Unlock()
	built.mu.Lock()
	builtHeld := built.kept.Held()
	built.mu.Unlock()
	if workerHeld != builtHeld || workerHeld != model.Held {
		t.Errorf("a worker cache holds %d bytes, a cache of main's constructor %d, main's model %d", workerHeld, builtHeld, model.Held)
	}
}

// repositoryLog is a log a test reads while reads write it.
type repositoryLog struct {
	mu      sync.Mutex
	written bytes.Buffer
}

func (l *repositoryLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.written.Write(p)
}

// lines is every "github conditional reads" line so far.
func (l *repositoryLog) lines(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	written := l.written.String()
	l.mu.Unlock()
	var lines []map[string]any
	for line := range strings.Lines(written) {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("a line of the log is no JSON object: %q: %v", line, err)
		}
		if decoded["msg"] == "github conditional reads" {
			lines = append(lines, decoded)
		}
	}
	return lines
}

// rewindLog moves the cache's last log line past the once-a-minute gate.
func rewindLog(reads *ConditionalReads) {
	reads.mu.Lock()
	reads.logged = reads.logged.Add(-2 * conditionalReadsLogEvery)
	reads.mu.Unlock()
}

func TestTheRepositoryMapLogsItsEntriesAndBytes(t *testing.T) {
	t.Parallel()
	t.Run("map on", func(t *testing.T) {
		t.Parallel()
		log := &repositoryLog{}
		reads := mappedReads(1 << 30)
		reads.logTo = slog.New(slog.NewJSONHandler(log, nil))
		run := newMappedRun(t, mappedConfig(0), reads)
		lineIs := func(when string, lines, entries int, held int64) {
			t.Helper()
			got := log.lines(t)
			if len(got) != lines {
				t.Fatalf("%s: %d log lines, want %d: %v", when, len(got), lines, got)
			}
			last := got[len(got)-1]
			if last["repository_entries"] != float64(entries) || last["repository_bytes"] != float64(held) {
				t.Errorf("%s: the log line %v, want repository_entries %d and repository_bytes %d", when, last, entries, held)
			}
		}
		first, _ := run.read(repositoryRead(7, "widgets"))
		entries, held := mapped(reads)
		if entries != 1 {
			t.Fatalf("the repository map holds %d entries after one repository answer, want 1", entries)
		}
		lineIs("after the first repository answer", 1, entries, held)

		// Within the minute a change writes no line: the last line keeps the first answer's values.
		run.read(repositoryRead(7, "gadgets"))
		lineIs("after a second repository answer within the minute", 1, entries, held)

		// Past the minute the change logs, and a call with no change after it logs nothing.
		rewindLog(reads)
		reads.note(false)
		entries, held = mapped(reads)
		lineIs("past the minute after the second repository answer", 2, entries, held)
		rewindLog(reads)
		reads.note(false)
		lineIs("past the minute with no change", 2, entries, held)

		// Past the minute, a change in the map's entries alone logs: main's values and the map's
		// bytes are unchanged.
		rewindLog(reads)
		reads.mu.Lock()
		reads.repositories.Replace("installation:7\x00\x00https://example.invalid/repos/acme/empty", nil, 0)
		reads.mu.Unlock()
		reads.note(false)
		lineIs("after a change in the map's entries alone", 3, entries+1, held)

		// Past the minute, a change in the map's bytes alone logs, with its entries.
		rewindLog(reads)
		key := keyOf(7, first)
		reads.mu.Lock()
		value, _ := reads.repositories.Get(key)
		reads.repositories.Replace(key, value, reads.repositories.entries[key].size+1)
		reads.mu.Unlock()
		reads.note(false)
		lineIs("after a change in the map's bytes alone", 4, entries+1, held+1)
	})
	t.Run("map off", func(t *testing.T) {
		t.Parallel()
		log := &repositoryLog{}
		reads := newConditionalReads(1 << 30)
		reads.logTo = slog.New(slog.NewJSONHandler(log, nil))
		run := newMappedRun(t, mappedConfig(0), reads)
		run.read(repositoryRead(7, "widgets"))
		lines := log.lines(t)
		if len(lines) != 1 {
			t.Fatalf("a cache without the map logged %d lines after one answer, want 1: %v", len(lines), lines)
		}
		for _, field := range []string{"repository_entries", "repository_bytes"} {
			if _, found := lines[0][field]; found {
				t.Errorf("a cache without the map logged %s: %v", field, lines[0])
			}
		}
		if _, found := lines[0]["kept_bytes"]; !found {
			t.Errorf("a cache without the map logged no kept_bytes: %v", lines[0])
		}
	})
}

func TestTheRepositoryMapKeysByScopeAndURL(t *testing.T) {
	t.Parallel()
	cfg := mappedConfig(1)
	reads := mappedReads(oneAnswerBound(t, cfg))
	run := newMappedRun(t, cfg, reads)

	seven, _ := run.read(repositoryRead(7, "widgets"))
	nine, _ := run.read(repositoryRead(9, "widgets"))
	if nine.Validator != "" {
		t.Errorf("installation 9's first read of acme/widgets carried If-None-Match %q from installation 7's entry", nine.Validator)
	}
	if again, _ := run.read(repositoryRead(9, "widgets")); again.Validator != nine.ETag || again.Status != http.StatusNotModified {
		t.Errorf("installation 9's second read of acme/widgets: %s, want a 304 to its own If-None-Match %q", again, nine.ETag)
	}
	if again, _ := run.read(repositoryRead(7, "widgets")); again.Validator != seven.ETag || again.Status != http.StatusNotModified {
		t.Errorf("installation 7's second read of acme/widgets: %s, want a 304 to its own If-None-Match %q", again, seven.ETag)
	}
	if entries, _ := mapped(reads); entries != 2 {
		t.Errorf("the repository map holds %d entries after two installations read one repository, want 2", entries)
	}

	// A user's read and the App's read of the same URL stay in the least-recently-used cache: an
	// eviction drops them, as it does in main's.
	for _, other := range []struct {
		name string
		op   explore.Op
	}{
		{"user", explore.Op{Kind: explore.OpUser, Token: explore.UserToken, Owner: "acme", Name: "widgets"}},
		{"App", explore.Op{Kind: opAppRead, Token: "app-jwt", Path: "/repos/acme/widgets"}},
	} {
		if sent, _ := run.read(other.op); sent.Validator != "" || sent.Status != http.StatusOK {
			t.Fatalf("the %s's first read of acme/widgets: %s, want a 200 to no If-None-Match", other.name, sent)
		}
		if entries, _ := mapped(reads); entries != 2 {
			t.Errorf("after the %s's read of acme/widgets the repository map holds %d entries, want 2: the read is in the map", other.name, entries)
		}
		run.read(fillerRead(0))
		if reread, _ := run.read(other.op); reread.Validator != "" {
			t.Errorf("the %s's reread of acme/widgets after the cache dropped its answer carried If-None-Match %q: its answer outlived the cache's bound",
				other.name, reread.Validator)
		}
	}
}

func TestBypassesSkipTheRepositoryMapAsTheyDoTheCache(t *testing.T) {
	t.Parallel()
	reads := mappedReads(1 << 30)
	run := newMappedRun(t, mappedConfig(0), reads)
	token := explore.Token(7, 0, "a")
	path := "/repos/acme/widgets"
	first, _ := run.read(repositoryRead(7, "widgets"))
	key := keyOf(7, first)
	// The cache takes the repository answer too, as main's does; a bypass writes neither store.
	reads.mu.Lock()
	keptBefore := reads.kept.Held()
	reads.mu.Unlock()
	if keptBefore == 0 {
		t.Fatalf("the cache holds no bytes after the first repository answer: it did not take the answer as main's cache does")
	}
	run.apply(explore.Bump)
	for _, bypass := range []struct {
		name      string
		op        explore.Op
		validator string
	}{
		{"a POST", explore.Op{Kind: opPostRead, Token: token, Path: path}, ""},
		{"a read with no scope", explore.Op{Kind: explore.OpRead, Token: explore.UnscopedToken, Path: path}, ""},
		{"a read with its own If-None-Match", explore.Op{Kind: explore.OpOwnValidator, Token: token, Path: path, ETag: `"own"`}, `"own"`},
		{"an Unconditional read", explore.Op{Kind: explore.OpUnconditional, Token: token, Path: path}, ""},
	} {
		sent, _ := run.read(bypass.op)
		if sent.Validator != bypass.validator || sent.Status != http.StatusOK {
			t.Errorf("%s: %s, want a 200 to If-None-Match %q", bypass.name, sent, bypass.validator)
		}
		if entries, _ := mapped(reads); entries != 1 {
			t.Errorf("after %s the repository map holds %d entries, want 1", bypass.name, entries)
		}
		if etag := mappedEntry(t, reads, key).etag; etag != first.ETag {
			t.Errorf("after %s the map's entry for acme/widgets has ETag %q, want %q: the bypass wrote it", bypass.name, etag, first.ETag)
		}
		reads.mu.Lock()
		held := reads.kept.Held()
		reads.mu.Unlock()
		if held != keptBefore {
			t.Errorf("after %s the cache holds %d bytes, want the %d it held before: the bypass wrote it", bypass.name, held, keptBefore)
		}
	}
	if last, _ := run.read(repositoryRead(7, "widgets")); last.Validator != first.ETag {
		t.Errorf("the read after the bypasses carried If-None-Match %q, want the map's %q", last.Validator, first.ETag)
	}
}

func TestTheRepositoryMapCountsItsBytesAsTheCacheCountsAnEntry(t *testing.T) {
	t.Parallel()
	t.Run("replace and delete", func(t *testing.T) {
		t.Parallel()
		store, cache := newRepositoryStore(), bytelru.New[string, []byte](1<<30)
		for i, step := range []struct {
			key     string
			value   []byte
			size    int64
			delete  bool
			entries int
		}{
			{key: "a", value: make([]byte, 10, 16), size: 3, entries: 1},
			{key: "b", value: make([]byte, 5), size: 100, entries: 2},
			{key: "a", value: make([]byte, 2), size: 40, entries: 2},
			{key: "b", delete: true, entries: 1},
			{key: "absent", delete: true, entries: 1},
			{key: "a", value: make([]byte, 7), size: 0, entries: 1},
		} {
			if step.delete {
				store.Delete(step.key)
				cache.Delete(step.key)
			} else {
				store.Replace(step.key, step.value, step.size)
				cache.Replace(step.key, step.value, step.size)
			}
			if store.Held() != cache.Held() || store.Len() != step.entries {
				t.Errorf("step %d: the map holds %d bytes in %d entries, the cache %d bytes, want %d entries", i, store.Held(), store.Len(), cache.Held(), step.entries)
			}
		}
	})
	t.Run("answers", func(t *testing.T) {
		t.Parallel()
		reads := mappedReads(1 << 30)
		run := newMappedRun(t, mappedConfig(0), reads)
		token := explore.Token(7, 0, "a")
		run.read(repositoryRead(7, "widgets"))
		run.read(explore.Op{Kind: explore.OpReadAccept, Token: token, Path: "/repos/acme/widgets"})
		run.read(repositoryRead(7, "gadgets"))
		run.read(repositoryRead(9, "widgets"))
		run.apply(explore.Header)
		run.read(repositoryRead(7, "widgets"))
		reads.mu.Lock()
		var sum int64
		for key, entry := range reads.repositories.entries {
			sum += max(conditionalEntrySize(key, entry.value), int64(len(entry.value)))
		}
		held, entries := reads.repositories.Held(), reads.repositories.Len()
		reads.mu.Unlock()
		if entries != 4 || held != sum {
			t.Errorf("the map holds %d entries counted %d bytes, want 4 entries counted %d bytes, each as conditionalEntrySize counts it", entries, held, sum)
		}
	})
}

func TestAVanishedRepositoryEntryIsNotRestoredByA304(t *testing.T) {
	t.Parallel()
	cfg := mappedConfig(1)
	cfg.Limit = oneAnswerBound(t, cfg)
	widgets := repositoryRead(7, "widgets")
	// The review's schedule S2m: R's first read is held and will land untagged; a second read
	// primes R; X evicts R from main's one-answer cache only; a read of R is held (304 here, 200
	// in main's); the untagged answer lands and drops R in both; the held answer lands, and only
	// main's 200 stores R again; two reads of R at once follow.
	b := explore.NewBuilder(cfg)
	untagged := b.Start(widgets)
	b.Release(b.Start(widgets))
	b.Release(b.Start(fillerRead(0)))
	held := b.Start(widgets)
	b.Apply(explore.Event{Kind: explore.Untagged})
	b.Release(untagged)
	b.Apply(explore.Event{Kind: explore.Untagged})
	b.Release(held)
	f, g := b.Start(widgets), b.Start(widgets)
	b.Release(f)
	b.Release(g)
	s := b.Schedule()

	reads := mappedReads(cfg.Limit)
	head := explore.RunSystem(s, func(transport http.RoundTripper) explore.System {
		return quietClients{newMappedClients(t, cfg, reads, transport)}
	}, mappedStall)
	main, design := explore.RunModel(s, false), explore.RunModel(s, true)
	failures, tally := explore.Check(s, head, main, design, func(explore.Op, explore.View) string { return "" })
	for _, failure := range failures {
		t.Errorf("%s", failure)
	}
	headStatuses, mainStatuses := explore.Statuses(head), explore.Statuses(main)
	if headStatuses[held] != "304" || mainStatuses[held] != "200" {
		t.Errorf("the held read: %s here and %s in main's, want 304 and 200", headStatuses[held], mainStatuses[held])
	}
	// The held 304 restores nothing in the map, whose entry the drop removed; the
	// least-recently-used cache stores its answer as main's stores main's 200, so the reads after
	// it revalidate as main's do.
	if entries, _ := mapped(reads); entries != 0 {
		t.Errorf("the repository map holds %d entries after the drop and the held 304, want 0: a 304 restored the entry a drop removed", entries)
	}
	for _, read := range []int{f, g} {
		if headStatuses[read] != "304" || mainStatuses[read] != "304" {
			t.Errorf("read %d after the held 304 landed: %s here and %s in main's, want 304 on both: the cache did not take the held answer as main's takes its 200",
				read, headStatuses[read], mainStatuses[read])
		}
	}
	if got, want := explore.Counts(head)["installation:7"], "4/6"; got != want {
		t.Errorf("charged/total here %s, want %s", got, want)
	}
	if got, want := explore.Counts(main)["installation:7"], "4/6"; got != want {
		t.Errorf("charged/total in main's %s, want %s", got, want)
	}
	if tally.Matched[explore.ClassS2] != 0 {
		t.Errorf("the excess matched %v, want none", tally.Matched)
	}
}
