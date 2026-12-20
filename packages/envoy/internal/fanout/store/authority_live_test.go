//go:build natslive

// Partition 0's authority writer against Cipher's real broker API, served in this process with a
// stand-in of Dispatch's read (dispatchRead), so the writer and Cipher's handler share the one
// declaration of the answer (wire.ProjectRepositoriesResponse); the records it stores are read back
// at ENVOY_NOTIFICATIONS' leader.

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/api"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// fanoutAccount is the ServiceAccount fan-out runs as, and cipherAudience the audience of the
	// projected token it presents to Cipher.
	fanoutAccount  = "system:serviceaccount:example-ns:example-fanout"
	cipherAudience = "legion-broker-api"
)

// dispatchRead stands in for Dispatch's answer to which repositories a project's issues resolve
// to (api.ProjectRepositoriesReader), as Cipher reads it: each project's list, an error for a
// failing project, and, for a hanging one, no answer until the read's context ends. It holds how
// many reads are in flight, the most at once, and how long each hanging read was held.
type dispatchRead struct {
	mu       sync.Mutex
	answers  map[string][]string
	failing  map[string]bool
	hanging  map[string]bool
	inFlight int
	most     int
	held     []time.Duration
}

func (d *dispatchRead) Repositories(ctx context.Context, project string) ([]string, error) {
	d.mu.Lock()
	d.inFlight++
	d.most = max(d.most, d.inFlight)
	answer, failing, hanging := slices.Clone(d.answers[project]), d.failing[project], d.hanging[project]
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.inFlight--
		d.mu.Unlock()
	}()
	switch {
	case hanging:
		start := time.Now()
		<-ctx.Done()
		d.mu.Lock()
		d.held = append(d.held, time.Since(start))
		d.mu.Unlock()
		return nil, ctx.Err()
	case failing:
		return nil, errors.New("the stand-in of Dispatch fails this project's read")
	case answer == nil:
		return []string{}, nil
	}
	return answer, nil
}

// answer makes project's answer repositories from the next read on, and ends its failure or hang.
func (d *dispatchRead) answer(project string, repositories ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[project] = repositories
	delete(d.failing, project)
	delete(d.hanging, project)
}

// fail makes project's reads fail from the next read on.
func (d *dispatchRead) fail(project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failing[project] = true
}

// hang makes project's reads hang from the next read on.
func (d *dispatchRead) hang(project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.hanging[project] = true
}

// reads is how many reads are in flight and the most there were at once.
func (d *dispatchRead) reads() (inFlight, most int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inFlight, d.most
}

// cipherRig is Cipher's real broker API in this process (api.Register), which serves GET
// /v1/project-repositories to fan-out as an edge-listener entry of BROKER_NATS_SERVICES that lists
// projects, read as the broker's start reads one (cipherconfig.ParseNATSServices), with Dispatch's read
// stood in for, and the account fan-out presents to it: its own projected ServiceAccount token,
// minted by a local OIDC issuer the broker trusts for its API callers.
type cipherRig struct {
	url      string
	account  staticAccount
	dispatch *dispatchRead
}

// staticAccount is fan-out's account as ciphertoken.Account reads it: one token.
type staticAccount string

func (a staticAccount) Read() (string, error) { return string(a), nil }

func startCipher(t *testing.T, projects ...string) *cipherRig {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "signing-key")
	pods, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}}})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	services, err := cipherconfig.ParseNATSServices(fmt.Sprintf("edge-listener/fanout/%s=%s", strings.Join(projects, ","), fanoutAccount), boot.Settings{})
	if err != nil {
		t.Fatalf("parse fan-out's entry of BROKER_NATS_SERVICES: %v", err)
	}
	dispatch := &dispatchRead{answers: map[string][]string{}, failing: map[string]bool{}, hanging: map[string]bool{}}
	mux := http.NewServeMux()
	api.Register(mux, api.Deps{
		Callers: []identity.CallerVerifier{pods.CallerVerifier([]string{cipherAudience})},
		// The token check allows its lifetime the deployment's proof skew beyond the hour.
		Proof:               &proof.Verifier{Skew: time.Minute},
		EdgeListeners:       cipherconfig.NATSCallout{Services: services}.EdgeListeners(),
		ProjectRepositories: dispatch,
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &cipherRig{
		url:      server.URL,
		account:  staticAccount(issuer.Mint(t, key, issuer.Claims(fanoutAccount, cipherAudience))),
		dispatch: dispatch,
	}
}

// authorityWriter is owner's authority writer of projects, reading c, with cfg's other fields.
func authorityWriter(t *testing.T, owner *store.Owner, c *cipherRig, cfg store.AuthorityConfig, projects ...string) *store.AuthorityWriter {
	t.Helper()
	cfg.Projects, cfg.CipherURL, cfg.CipherAccount = projects, c.url, c.account
	a, err := owner.AuthorityWriter(cfg)
	if err != nil {
		t.Fatalf("partition 0's authority writer: %v", err)
	}
	return a
}

// pass runs one pass of a, which must store its pass record.
func pass(t *testing.T, a *store.AuthorityWriter) {
	t.Helper()
	if err := a.Pass(testnats.Context(t)); err != nil {
		t.Fatalf("an authority pass: %v", err)
	}
}

// authorityRecord is one record an authority writer stored, read at ENVOY_NOTIFICATIONS' leader:
// a change record's key and set, or a pass record's projects.
type authorityRecord struct {
	msg    *bus.SubjectMessage
	key    string
	set    []string
	pass   bool
	passed []listenerwire.CatchupPassProject
}

// authorityRecords is every authority change and pass record ENVOY_NOTIFICATIONS holds after
// sequence after, in stored order, each read at the stream's leader.
func (w *world) authorityRecords(t *testing.T, after uint64) []authorityRecord {
	t.Helper()
	var out []authorityRecord
	for next := after + 1; ; {
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, "notifications.envoy.authority.>", next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read the authority records after %d: %v", next, err)
		}
		next = msg.Sequence + 1
		if msg.Subject == native.AuthorityPassSubject {
			rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](msg.Data)
			if err != nil {
				t.Fatalf("the pass record at %d: %v", msg.Sequence, err)
			}
			out = append(out, authorityRecord{msg: &msg, pass: true, passed: rec.Projects})
			continue
		}
		rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](msg.Data)
		if err != nil {
			t.Fatalf("the change record at %d on %s: %v", msg.Sequence, msg.Subject, err)
		}
		if want := native.AuthorityRecordPrefix + rec.Owner + "." + rec.Repo; msg.Subject != want {
			t.Errorf("the change record at %d is on %s, but names %s/%s, whose subject is %s", msg.Sequence, msg.Subject, rec.Owner, rec.Repo, want)
		}
		out = append(out, authorityRecord{msg: &msg, key: rec.Owner + "." + rec.Repo, set: rec.Projects})
	}
}

// lastSeq is ENVOY_NOTIFICATIONS' last sequence, as the operator reads it.
func (w *world) lastSeq(t *testing.T) uint64 {
	t.Helper()
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	return s.CachedInfo().State.LastSeq
}

// change is a change record as a test expects it: its key and set.
type change struct {
	key string
	set []string
}

// requirePass fails the test unless records are the changes want, in that order, then one pass
// record whose projects are passed, each change and the pass record carrying no Nats-Msg-Id and
// fan-out's copy fence at fence as its one condition. It returns the pass record's sequence.
func requirePass(t *testing.T, what string, records []authorityRecord, fence store.Fence, want []change, passed []listenerwire.CatchupPassProject) uint64 {
	t.Helper()
	var got []change
	for _, rec := range records {
		if !rec.pass {
			got = append(got, change{rec.key, rec.set})
		}
		header := natsgo.Header(rec.msg.Header)
		if ids := header.Values(jetstream.MsgIDHeader); len(ids) > 0 {
			t.Errorf("%s: the record on %s carries Nats-Msg-Id %q, want none", what, rec.msg.Subject, ids)
		}
		if seq, subject := header.Get(jetstream.ExpectedLastSubjSeqHeader), header.Get(jetstream.ExpectedLastSubjSeqSubjHeader); seq != native.FormatSequence(fence.Seq) || subject != fence.Subject {
			t.Errorf("%s: the record on %s expects %s at %s, want the copy fence %s at %d", what, rec.msg.Subject, subject, seq, fence.Subject, fence.Seq)
		}
	}
	if len(records) == 0 || !records[len(records)-1].pass || slices.ContainsFunc(records[:len(records)-1], func(r authorityRecord) bool { return r.pass }) {
		t.Fatalf("%s: the records are %+v, want the changes and then one pass record last", what, records)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: the changes are %v, want %v, in that order", what, got, want)
	}
	last := records[len(records)-1]
	if gotPassed, wantPassed := passLines(last.passed), passLines(passed); gotPassed != wantPassed {
		t.Errorf("%s: the pass record names %s, want %s", what, gotPassed, wantPassed)
	}
	return last.msg.Sequence
}

// passLines is a pass record's projects as a test compares them.
func passLines(lines []listenerwire.CatchupPassProject) string {
	out := ""
	for _, line := range lines {
		out += fmt.Sprintf("%s %s", line.Project, line.Outcome)
		if line.LastSucceededSeq != nil {
			out += fmt.Sprintf(" (last succeeded at %d)", *line.LastSucceededSeq)
		}
		out += "; "
	}
	return out
}

// read, failed and failedSince are a pass record's lines: a project read, failed with no
// successful pass, and failed whose newest successful pass is at seq.
func read(project string) listenerwire.CatchupPassProject {
	return listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded}
}

func failed(project string) listenerwire.CatchupPassProject {
	return listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassFailed}
}

func failedSince(project string, seq uint64) listenerwire.CatchupPassProject {
	return listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassFailed, LastSucceededSeq: &seq}
}

// A pass stores a change record of each key whose set changed, each conditional on the owner's copy
// fence and carrying no Nats-Msg-Id, and then one pass record naming each project read and each
// failed. The first pass of the activation stores every set. A later one stores only the changes,
// the key whose set only loses a project before the key that gains one, though its key sorts after;
// a repository a project's answer drops leaves the key's set, and a key no project names any more is
// stored with no set. A project whose read fails is named failed, with its newest successful pass,
// and its last answer stands: its keys keep their sets.
func TestAPassWritesChangesThenOnePassRecordUnderTheCopyFence(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02", "P03")
	cipher.dispatch.answer("P01", "acme/pub", "acme/two")
	cipher.dispatch.answer("P02", "acme/pub", "acme/zed")
	cipher.dispatch.answer("P03")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01", "P02", "P03")

	after := w.lastSeq(t)
	pass(t, a)
	first := requirePass(t, "the first pass", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.pub", []string{"P01", "P02"}}, {"acme.two", []string{"P01"}}, {"acme.zed", []string{"P02"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})

	cipher.dispatch.answer("P01", "acme/new", "acme/pub", "acme/two")
	cipher.dispatch.answer("P02", "acme/pub")
	after = w.lastSeq(t)
	pass(t, a)
	second := requirePass(t, "a pass in which P02 drops acme/zed and P01 adds acme/new", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.zed", []string{}}, {"acme.new", []string{"P01"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})
	if second <= first {
		t.Fatalf("the second pass record is at %d, before the first at %d", second, first)
	}

	cipher.dispatch.fail("P02")
	after = w.lastSeq(t)
	pass(t, a)
	requirePass(t, "a pass in which P02's read fails", w.authorityRecords(t, after), owner.CopyFence(),
		nil, []listenerwire.CatchupPassProject{read("P01"), failedSince("P02", second), read("P03")})
}

// Repositories that share a key, acme/a.b and acme/a_b, which a GitHub producer writes on one
// subject, get the intersection of their sets: the projects whose answer names every one of them.
// A key whose repositories no one project names all of has no set, and gets no change record; and
// a key whose intersection empties gets a change record with no set.
func TestRepositoriesThatShareAKeyGetTheIntersection(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02", "P03")
	cipher.dispatch.answer("P01", "acme/a.b", "acme/c.d", "acme/x")
	cipher.dispatch.answer("P02", "acme/a_b", "acme/c_d")
	cipher.dispatch.answer("P03", "Acme/A.b", "acme/a_b")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01", "P02", "P03")

	after := w.lastSeq(t)
	pass(t, a)
	requirePass(t, "the first pass", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.a_b", []string{"P03"}}, {"acme.x", []string{"P01"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})

	cipher.dispatch.answer("P03", "acme/a.b")
	after = w.lastSeq(t)
	pass(t, a)
	requirePass(t, "a pass in which P03 drops acme/a_b", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.a_b", []string{}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})
}

// Each project is read on its own: a project whose read Cipher answers 503, and one whose read
// hangs past the writer's bound, fail only themselves. The pass names both failed, each with its
// newest successful pass, and their last answers stand, while the project read beside them has its
// change stored.
func TestAFailedAndAHangingProjectReadFailOnlyThemselves(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02", "P03")
	cipher.dispatch.answer("P01", "acme/one")
	cipher.dispatch.answer("P02", "acme/two")
	cipher.dispatch.answer("P03", "acme/three")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{ReadTimeout: time.Second}, "P01", "P02", "P03")
	after := w.lastSeq(t)
	pass(t, a)
	first := requirePass(t, "the first pass", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.one", []string{"P01"}}, {"acme.three", []string{"P03"}}, {"acme.two", []string{"P02"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})

	cipher.dispatch.fail("P01")
	cipher.dispatch.hang("P02")
	cipher.dispatch.answer("P03", "acme/pub", "acme/three")
	after = w.lastSeq(t)
	pass(t, a)
	requirePass(t, "a pass in which P01's read fails and P02's hangs", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.pub", []string{"P03"}}},
		[]listenerwire.CatchupPassProject{failedSince("P01", first), failedSince("P02", first), read("P03")})
}

// A pass reads its projects at most eight at once, each bounded by five seconds: twelve projects
// whose reads all hang are read eight at once, never nine, each held for the bound, which then
// fails it, and the pass ends, naming every one failed, once the last four have been held as long.
func TestAtMostEightReadsRunAtOnceEachBoundedByFiveSeconds(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	projects := make([]string, 12)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%02d", i+1)
	}
	cipher := startCipher(t, projects...)
	for _, project := range projects {
		cipher.dispatch.hang(project)
	}
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, projects...)

	after := w.lastSeq(t)
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- a.Pass(testnats.Context(t)) }()
	testwait.Until(t, "eight project reads in flight at once", func() (int, bool) {
		inFlight, _ := cipher.dispatch.reads()
		return inFlight, inFlight == 8
	})
	if err := testwait.Receive(t, "the pass's end", done); err != nil {
		t.Fatalf("the pass of twelve hanging reads: %v", err)
	}
	took := time.Since(started)
	if _, most := cipher.dispatch.reads(); most != 8 {
		t.Errorf("the pass ran %d reads at once at most, want 8", most)
	}
	cipher.dispatch.mu.Lock()
	held := slices.Clone(cipher.dispatch.held)
	cipher.dispatch.mu.Unlock()
	if len(held) != len(projects) {
		t.Fatalf("%d reads were held, want %d", len(held), len(projects))
	}
	// Each read is held from the moment Cipher's handler takes it, which is a little after the
	// writer's bound starts, so each is held a little less than the bound, and never far less.
	for _, d := range held {
		if d < store.AuthorityReadTimeout-time.Second {
			t.Errorf("a hanging read was held %s, want about the bound, %s", d, store.AuthorityReadTimeout)
		}
	}
	if limit := 3 * store.AuthorityReadTimeout; took >= limit {
		t.Errorf("the pass of two rounds of hanging reads took %s, want less than %s", took, limit)
	}
	var lines []listenerwire.CatchupPassProject
	for _, project := range projects {
		lines = append(lines, failed(project))
	}
	requirePass(t, "the pass of twelve hanging reads", w.authorityRecords(t, after), owner.CopyFence(), nil, lines)
}

// Every key with a set in force is stored again at once after taking partition 0 and at least
// once in each 24 hours, on the owner's clock, while a pass in between stores only its pass record.
// A new owner of partition 0, whose stored authority holds the same sets, stores every set again at
// its first pass, though none changed.
func TestEverySetIsRewrittenWithin24HoursAndAtTakeover(t *testing.T) {
	w := startWorld(t)
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	cfgA := config(0, holderA)
	cfgA.Clock = fake
	owner, _, _ := w.acquire(t, 0, cfgA)
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub", "acme/two")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{PassEvery: time.Hour}, "P01")
	sets := []change{{"acme.pub", []string{"P01"}}, {"acme.two", []string{"P01"}}}

	ctx, cancel := context.WithCancel(testnats.Context(t))
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()
	after := w.lastSeq(t)
	fake.AwaitArmedAt(t, "the pass after the first", start.Add(time.Hour))
	requirePass(t, "the first pass after taking partition 0", w.authorityRecords(t, after), owner.CopyFence(), sets, []listenerwire.CatchupPassProject{read("P01")})

	rewrittenAt := time.Duration(0)
	for hour := 1; hour <= 24 && rewrittenAt == 0; hour++ {
		after = w.lastSeq(t)
		fake.Set(start.Add(time.Duration(hour) * time.Hour))
		fake.AwaitArmedAt(t, fmt.Sprintf("the pass after the one at hour %d", hour), start.Add(time.Duration(hour+1)*time.Hour))
		records := w.authorityRecords(t, after)
		if len(records) > 1 {
			requirePass(t, fmt.Sprintf("the pass at hour %d, which stores every set again", hour), records, owner.CopyFence(), sets, []listenerwire.CatchupPassProject{read("P01")})
			rewrittenAt = time.Duration(hour) * time.Hour
			continue
		}
		requirePass(t, fmt.Sprintf("the pass at hour %d", hour), records, owner.CopyFence(), nil, []listenerwire.CatchupPassProject{read("P01")})
	}
	if rewrittenAt == 0 || rewrittenAt > protocol.AuthorityRewriteInterval {
		t.Fatalf("no pass in the %s after the first stored every set again", protocol.AuthorityRewriteInterval)
	}
	cancel()
	if err := testwait.Receive(t, "the writer's end", ran); !errors.Is(err, context.Canceled) {
		t.Fatalf("the writer ended with %v, want its context's end", err)
	}

	b, _, _ := w.acquire(t, 1, config(0, holderB))
	stored := map[string]listenerwire.FanoutAuthorityState{"P01": {Project: "P01", Keys: []string{"acme.pub", "acme.two"}}}
	takeover := authorityWriter(t, b, cipher, store.AuthorityConfig{Stored: stored}, "P01")
	after = w.lastSeq(t)
	pass(t, takeover)
	requirePass(t, "the first pass of partition 0's new owner", w.authorityRecords(t, after), b.CopyFence(), sets, []listenerwire.CatchupPassProject{read("P01")})
}

// A write the stream refuses discards the whole pass: the change record before it stands, and
// neither the change record after it nor the pass record is stored. The next pass stores what the
// discarded one still owed, and then its pass record.
func TestARefusedWriteDiscardsTheWholePass(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	many := make([]string, 10)
	for i := range many {
		many[i] = fmt.Sprintf("P%02d", i+1)
	}
	cipher := startCipher(t, many...)
	// acme/b...'s change record is the large one: a long repository name, and ten projects.
	long := "b" + strings.Repeat("x", 149)
	for _, project := range many {
		cipher.dispatch.answer(project, "acme/"+long)
	}
	cipher.dispatch.answer("P01", "acme/a", "acme/"+long, "acme/c")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, many...)
	big := mustCatchup(t, listenerwire.CatchupRepositoryAuthorityRecord{Owner: "acme", Repo: long, Projects: many})
	small := mustCatchup(t, listenerwire.CatchupRepositoryAuthorityRecord{Owner: "acme", Repo: "a", Projects: []string{"P01"}})
	// The stream takes acme/a's change record and refuses acme/b...'s. A message's size is its body
	// and its header, the 177 bytes of the copy fence's condition at a sequence of two digits.
	restore := w.limitMessageSize(t, bus.Stream, int32((len(big)+len(small))/2+177))

	after := w.lastSeq(t)
	err := a.Pass(testnats.Context(t))
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) {
		t.Fatalf("a pass with a change record past the stream's message size: %v, want the stream's refusal", err)
	}
	var got []change
	for _, rec := range w.authorityRecords(t, after) {
		if rec.pass {
			t.Fatalf("the discarded pass stored its pass record at %d", rec.msg.Sequence)
		}
		got = append(got, change{rec.key, rec.set})
	}
	if want := []change{{"acme.a", []string{"P01"}}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the discarded pass stored %v, want %v alone: the record before the refused one", got, want)
	}

	restore()
	after = w.lastSeq(t)
	pass(t, a)
	var lines []listenerwire.CatchupPassProject
	for _, project := range many {
		lines = append(lines, read(project))
	}
	requirePass(t, "the pass after the discarded one", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.a", []string{"P01"}}, {"acme." + long, many}, {"acme.c", []string{"P01"}}}, lines)
}

// mustCatchup is v's encoding.
func mustCatchup[T listenerwire.CatchupWireType](t *testing.T, v T) []byte {
	t.Helper()
	raw, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return raw
}

// A project whose answer would bring its authority state past
// listenerwire.FanoutAuthorityStateMaxBytes keeps its last stored authority: the refusal is counted
// under the project, the pass stores its stored set again and none of the answer's keys, and names
// the project failed. So its authority goes stale, and the next GitHub source of its repository,
// decided by the protocol core from the stored records, is withheld from a context of the project
// with repository_withheld, whose marker the copy writer stores in the context's mailbox.
func TestAProjectPastItsAuthorityStateBoundKeepsItsLastAuthorityAndIsWithheld(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	cipher := startCipher(t, project)
	// An answer whose repositories each write 12 bytes into the body and into the project's
	// authority state ("o000000/r", or the key "o000000.r", quoted and a comma): ten more than the
	// state's bound holds, so the state of every one of its keys passes the bound, while the body
	// stays inside the reader's 1 MiB.
	count := listenerwire.FanoutAuthorityStateMaxBytes/12 + 10
	repositories, keys := make([]string, count), make([]string, count)
	for i := range count {
		repositories[i], keys[i] = fmt.Sprintf("o%06d/r", i), fmt.Sprintf("o%06d.r", i)
	}
	seq := uint64(native.JSONSequenceMax)
	if _, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: project, Keys: keys, PassSeq: &seq, PassAt: time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)}); err == nil {
		t.Fatalf("UNKNOWN: the authority state of the answer's %d keys encodes within its bound", count)
	}
	if body, _ := json.Marshal(wire.ProjectRepositoriesResponse{Project: project, Repositories: repositories}); len(body)+1 > 1<<20 {
		t.Fatalf("UNKNOWN: the answer's body is %d bytes, past the reader's 1 MiB, so it never reaches the bound", len(body)+1)
	}
	cipher.dispatch.answer(project, repositories...)

	// The context of the project that follows acme/pub registers before the pass.
	sidA, ctxA := sid(0), ctxN(1)
	registration := w.contextRecord(t, sidA, ctxA, registrationOf(contracts.GithubRepositoryPrefix("acme", "pub")+".>"))
	stored := map[string]listenerwire.FanoutAuthorityState{project: {Project: project, Keys: []string{"acme.pub"}}}
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{Stored: stored}, project)
	after := w.lastSeq(t)
	pass(t, a)
	records := w.authorityRecords(t, after)
	requirePass(t, "a pass whose answer passes the bound", records, owner.CopyFence(),
		[]change{{"acme.pub", []string{project}}}, []listenerwire.CatchupPassProject{failed(project)})
	if got := a.CapRefusals(); got[project] != 1 || len(got) != 1 {
		t.Errorf("the refusals counted are %v, want one under %s", got, project)
	}

	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: contracts.GithubSubject("acme", "pub", "pr"), Data: []byte(`{"kind":"pr"}`)}))
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits, Visibility: privateProjects{}},
		protocol.State{Authority: stored})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	for _, next := range append([]protocol.Source{registration}, w.storedSource(t, records[0].msg.Sequence), w.storedSource(t, records[1].msg.Sequence)) {
		if result, err := core.Step(next); err != nil || result.Pending != nil {
			t.Fatalf("Step(%d %s): %+v, %v", next.Seq, next.Subject, result, err)
		}
	}
	result, err := core.Step(src)
	if err != nil {
		t.Fatalf("Step(the GitHub source): %v", err)
	}
	wantWithheld := []protocol.Withheld{{Source: src.Position(), Session: sidA, Context: ctxA, Reason: protocol.WithheldStale}}
	if !slices.Equal(result.Withheld, wantWithheld) || len(result.Writes) != 1 || result.Writes[0].Marker != native.GapKindRepositoryWithheld {
		t.Fatalf("the GitHub source after the pass is decided %+v, want it withheld with repository_withheld and its marker alone", result)
	}
	mailbox := mailboxOf(t, sidA, ctxA)
	marker := w.requireOneMessage(t, mailbox, storeOne(t, cw, result.Writes[0], src))
	wantID := native.FanoutMsgIDPrefix + markerIDOf(t, native.FanoutMarker{
		Kind: native.GapKindRepositoryWithheld, MailboxSubject: mailbox, GapStreamID: src.StreamID, GapFirstSeq: src.Seq,
	})
	if got := natsgo.Header(marker.Header).Get(jetstream.MsgIDHeader); got != wantID {
		t.Errorf("the context's mailbox holds %s, want the repository_withheld marker of the source at %d, %s", got, src.Seq, wantID)
	}
}
