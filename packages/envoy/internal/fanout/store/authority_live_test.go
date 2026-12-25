//go:build natslive

// Partition 0's authority writer against Cipher's real broker API, served in this process with a
// stand-in of Dispatch's read (dispatchRead), so the writer and Cipher's handler share the one
// declaration of the answer (wire.ProjectRepositoriesResponse), and against a stand-in of
// Dispatch's project records (fanouttest.ProjectRecords), whose membership answer gives each
// project's visibility; the records it stores are read back at ENVOY_NOTIFICATIONS' leader.

package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	cipherconfig "github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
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
	holds    map[string]*readHold
	inFlight int
	most     int
	held     []time.Duration
}

// readHold holds a project's reads until release closes, or each read's context ends; held
// receives once for each read it holds.
type readHold struct {
	held, release chan struct{}
}

func (d *dispatchRead) Repositories(ctx context.Context, project string) ([]string, error) {
	d.mu.Lock()
	d.inFlight++
	d.most = max(d.most, d.inFlight)
	answer, failing, hanging, hold := slices.Clone(d.answers[project]), d.failing[project], d.hanging[project], d.holds[project]
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.inFlight--
		d.mu.Unlock()
	}()
	if hold != nil {
		select {
		case hold.held <- struct{}{}:
		default:
		}
		select {
		case <-hold.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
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

// hold holds project's reads from the next read on, each until release, which the test calls
// once; held receives as each read is held.
func (d *dispatchRead) hold(project string) (held <-chan struct{}, release func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	h := &readHold{held: make(chan struct{}, 1), release: make(chan struct{})}
	d.holds[project] = h
	return h.held, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.holds, project)
		close(h.release)
	}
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
// minted by a local OIDC issuer the broker trusts for its API callers. Beside it, records stands in
// for Dispatch's project records, whose record of each of projects names it private at revision 1
// until a test sets another.
type cipherRig struct {
	url      string
	account  staticAccount
	dispatch *dispatchRead
	records  *fanouttest.ProjectRecords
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
	dispatch := &dispatchRead{answers: map[string][]string{}, failing: map[string]bool{}, hanging: map[string]bool{}, holds: map[string]*readHold{}}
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
	records := fanouttest.StartProjectRecords(t)
	for _, project := range projects {
		records.Set(project, "private", 1)
	}
	return &cipherRig{
		url:      server.URL,
		account:  staticAccount(issuer.Mint(t, key, issuer.Claims(fanoutAccount, cipherAudience))),
		dispatch: dispatch,
		records:  records,
	}
}

// authorityWriter is owner's authority writer of projects, reading c, and each project's
// visibility from c's project records as fan-out's own Dispatch account where cfg names no reader,
// with cfg's other fields.
func authorityWriter(t *testing.T, owner *store.Owner, c *cipherRig, cfg store.AuthorityConfig, projects ...string) *store.AuthorityWriter {
	t.Helper()
	cfg.Projects, cfg.CipherURL, cfg.CipherAccount = projects, c.url, c.account
	if cfg.Visibility == nil {
		cfg.Visibility = store.NewDispatchVisibility(c.records.URL, staticAccount(fanouttest.ProjectRecordsToken), nil)
	}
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

// authorityRecord is one message an authority writer stored on an authority subject, read at
// ENVOY_NOTIFICATIONS' leader: a validation record; the authority index; a key's record, as the
// changes it makes; or a pass record. names is the message a validation record, a key's record or
// a pass record names before it on its subject.
type authorityRecord struct {
	msg        *bus.SubjectMessage
	validation bool
	index      *listenerwire.CatchupAuthorityIndex
	key        string
	changes    []change
	pass       *listenerwire.CatchupPassRecord
	names      uint64
}

// authorityRecords is every message ENVOY_NOTIFICATIONS holds on an authority subject after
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
		out = append(out, decodeAuthority(t, msg))
	}
}

// decodeAuthority is msg, a message of an authority subject, as an authorityRecord.
func decodeAuthority(t *testing.T, msg bus.SubjectMessage) authorityRecord {
	t.Helper()
	validation := msg.Header[listenerwire.CatchupAuthorityValidationHeader]
	switch {
	case msg.Subject == native.AuthorityIndexSubject:
		index, err := listenerwire.DecodeCatchup[listenerwire.CatchupAuthorityIndex](msg.Data)
		if err != nil {
			t.Fatalf("the authority index at %d: %v", msg.Sequence, err)
		}
		return authorityRecord{msg: &msg, index: &index}
	case msg.Subject == native.AuthorityPassSubject:
		link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](msg.Sequence, validation, msg.Data)
		if err != nil {
			t.Fatalf("the pass subject's message at %d: %v", msg.Sequence, err)
		}
		rec := authorityRecord{msg: &msg, validation: link.Validation, names: link.Names}
		if !link.Validation {
			rec.pass = &link.Record
		}
		return rec
	}
	link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupRepositoryAuthorityRecord](msg.Sequence, validation, msg.Data)
	if err != nil {
		t.Fatalf("the authority message at %d on %s: %v", msg.Sequence, msg.Subject, err)
	}
	rec := authorityRecord{msg: &msg, validation: link.Validation, names: link.Names, key: strings.TrimPrefix(msg.Subject, native.AuthorityRecordPrefix)}
	if link.Validation {
		return rec
	}
	for _, repository := range link.Record.Repositories {
		if subject, err := native.RepositoryAuthoritySubject(repository.Owner, repository.Repo); err != nil || subject != msg.Subject {
			t.Errorf("the record at %d is on %s, but lists %s/%s, whose key's subject is %s (%v)", msg.Sequence, msg.Subject, repository.Owner, repository.Repo, subject, err)
		}
		if repository.Owner != strings.ToLower(repository.Owner) || repository.Repo != strings.ToLower(repository.Repo) {
			t.Errorf("the record at %d lists %s/%s, not in lower case", msg.Sequence, repository.Owner, repository.Repo)
		}
		rec.changes = append(rec.changes, change{repository.Owner + "." + repository.Repo, repository.Projects})
	}
	if len(rec.changes) == 0 {
		rec.changes = []change{{rec.key, []string{}}}
	}
	return rec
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

// change is a change a key's record makes as a test expects it: a repository, owner.repo, and its
// set; a record that lists no repository is its key and no set.
type change struct {
	repository string
	set        []string
}

// requirePass fails the test unless records are the changes want, in that order, each key's record
// after the validation record of its subject where it has one, then where the pass stores one the
// index of each key's newest record with a set, then one pass record whose projects are passed and
// which names that index, last. Each record, the index and the pass record carry no Nats-Msg-Id and
// fan-out's copy fence at fence as their one condition; each validation record carries no
// Nats-Msg-Id and its subject's own condition at the sequence it names. Each message of a key's
// subject or the pass subject names the one stored before it there among records. It returns the
// pass record's sequence.
func requirePass(t *testing.T, what string, records []authorityRecord, fence store.Fence, want []change, passed []listenerwire.CatchupPassProject) uint64 {
	t.Helper()
	var got []change
	var index *authorityRecord
	before := map[string]uint64{}
	newest := map[string]authorityRecord{}
	for i, rec := range records {
		header := natsgo.Header(rec.msg.Header)
		if ids := header.Values(jetstream.MsgIDHeader); len(ids) > 0 {
			t.Errorf("%s: the message on %s carries Nats-Msg-Id %q, want none", what, rec.msg.Subject, ids)
		}
		seq, subject := header.Get(jetstream.ExpectedLastSubjSeqHeader), header.Get(jetstream.ExpectedLastSubjSeqSubjHeader)
		switch {
		case rec.validation:
			if seq != native.FormatSequence(rec.names) || subject != "" {
				t.Errorf("%s: the validation record on %s expects %s at %s, want its own subject at %d", what, rec.msg.Subject, subject, seq, rec.names)
			}
		case seq != native.FormatSequence(fence.Seq) || subject != fence.Subject:
			t.Errorf("%s: the message on %s expects %s at %s, want the copy fence %s at %d", what, rec.msg.Subject, subject, seq, fence.Subject, fence.Seq)
		}
		if rec.index != nil {
			index = &records[i]
			continue
		}
		if last, ok := before[rec.msg.Subject]; ok && rec.names != last {
			t.Errorf("%s: the message at %d on %s names %d, want the one before it there, %d", what, rec.msg.Sequence, rec.msg.Subject, rec.names, last)
		}
		before[rec.msg.Subject] = rec.msg.Sequence
		if rec.key != "" && !rec.validation {
			got = append(got, rec.changes...)
			newest[rec.key] = rec
		}
	}
	if len(records) == 0 || records[len(records)-1].pass == nil || slices.ContainsFunc(records[:len(records)-1], func(r authorityRecord) bool { return r.pass != nil }) {
		t.Fatalf("%s: the records are %+v, want the changes and then one pass record last", what, records)
	}
	last := records[len(records)-1]
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s: the changes are %v, want %v, in that order", what, got, want)
	}
	if index != nil {
		if last.pass.AuthorityIndexSeq != index.msg.Sequence {
			t.Errorf("%s: the pass record names the index at %d, want the one the pass stored at %d", what, last.pass.AuthorityIndexSeq, index.msg.Sequence)
		}
		listed := map[string]uint64{}
		for _, key := range index.index.Keys {
			listed[key.Key] = key.Seq
		}
		for key, rec := range newest {
			seq, ok := listed[key]
			if noSet := len(rec.changes[0].set) == 0; noSet && ok || !noSet && seq != rec.msg.Sequence {
				t.Errorf("%s: the index lists %s at %d (%t), want its newest record at %d, none for no set", what, key, seq, ok, rec.msg.Sequence)
			}
		}
	}
	if gotPassed, wantPassed := passLines(last.pass.Projects), passLines(passed); gotPassed != wantPassed {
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

// A pass stores a change record of each repository whose set changed, each conditional on the
// owner's copy fence and carrying no Nats-Msg-Id, and then one pass record naming each project read
// and each failed. The first pass of the activation stores every set. A later one stores only the
// changes, the repository whose set only loses a project before the one that gains it, though it
// sorts after; a repository a project's answer drops leaves that project's set, and one no project
// names any more is stored with no set. A project whose read fails is named failed, with its newest
// successful pass, and its last answer stands: its repositories keep their sets.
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

// Each repository is named by its owner and name in lower case in its key's record on the key's
// subject: P02's answer names Acme/A_B, in GitHub's own case, and its record names acme/a_b. An
// answer that names a repository no project's authority state can hold, acme/a.b, whose name holds
// a dot that the state's key form refuses, is refused whole and not counted against the bound: the
// pass names P01 failed and stores none of its repositories, acme/x among them, and once P01's
// answer no longer names acme/a.b, its next pass stores them.
func TestEachRepositoryIsRecordedInLowerCaseAndAnAnswerNoRecordCanNameIsRefused(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02")
	cipher.dispatch.answer("P01", "acme/a.b", "acme/x")
	cipher.dispatch.answer("P02", "Acme/A_B")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01", "P02")

	after := w.lastSeq(t)
	pass(t, a)
	requirePass(t, "the first pass", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.a_b", []string{"P02"}}},
		[]listenerwire.CatchupPassProject{failed("P01"), read("P02")})
	if got := a.CapRefusals(); len(got) != 0 {
		t.Errorf("the refusals counted against the bound are %v, want none", got)
	}

	cipher.dispatch.answer("P01", "acme/x")
	after = w.lastSeq(t)
	pass(t, a)
	requirePass(t, "a pass in which P01's answer no longer names acme/a.b", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.x", []string{"P01"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02")})
}

// publicProjects is a project visibility reader that answers public for each project it holds and
// private for every other.
type publicProjects []string

func (p publicProjects) Visibility(_ context.Context, project string) (protocol.ProjectVisibility, error) {
	if slices.Contains(p, project) {
		return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPublic}, nil
	}
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// (m14) acme/site_io belongs to public project A and is listed; acme/site.io is private and in no
// project's answer, and both publish their events on notifications.github.acme.site_io. A's answer
// names site_io in GitHub's own case, and the key's record on the key's subject names it in lower
// case with A's set, after the validation record it names; no record names site.io. Of four
// events stored on that subject - site_io's, site.io's, one that names no repository and one whose
// payload holds repo only under "__proto__" - the protocol core, stepping the stored records and
// events, copies site_io's alone into the mailbox of the context whose public scope permits A, and
// withholds the rest, not_in_project or prototype_key, from it and from B's context; neither
// mailbox holds a marker.
func TestAKeysRecordNamesItsRepositoryAndEachEventIsDecidedByItsOwn(t *testing.T) {
	const projectA, projectB = "OPEN", project
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	cipher := startCipher(t, projectA, projectB)
	cipher.dispatch.answer(projectA, "Acme/Site_IO")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, projectA, projectB)

	topic := contracts.GithubRepositoryPrefix("acme", "site.io") + ".>"
	sidA, sidB, ctxA, ctxB := sid(0), sid(1), ctxN(1), ctxN(2)
	regA, regB := registrationOf(topic), registrationOf(topic)
	regA.Scope = &protocol.Scope{Scope: native.ProjectScopePublic}
	regB.Scope = &protocol.Scope{Scope: native.ProjectScopePerson, Projects: []string{projectB}}
	stored := []protocol.Source{w.contextRecord(t, sidA, ctxA, regA), w.contextRecord(t, sidB, ctxB, regB)}

	after := w.lastSeq(t)
	pass(t, a)
	records := w.authorityRecords(t, after)
	requirePass(t, "the pass", records, owner.CopyFence(),
		[]change{{"acme.site_io", []string{projectA}}},
		[]listenerwire.CatchupPassProject{read(projectB), read(projectA)})
	if records[0].msg.Subject != native.AuthorityPassSubject || !records[0].validation {
		t.Fatalf("the pass's first message is on %s, a validation record: %t; want the term's validation record on the pass subject, which its takeover stores first", records[0].msg.Subject, records[0].validation)
	}
	if records[1].msg.Subject != native.AuthorityRecordPrefix+"acme.site_io" || !records[1].validation {
		t.Fatalf("the pass's second message is on %s, a validation record: %t; want the validation record on the key's subject", records[1].msg.Subject, records[1].validation)
	}
	rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](records[2].msg.Data)
	want := listenerwire.CatchupRepositoryAuthorityRecord{PredecessorSeq: records[1].msg.Sequence, Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "site_io", Projects: []string{projectA}}}}
	if err != nil || records[2].msg.Subject != native.AuthorityRecordPrefix+"acme.site_io" || fmt.Sprint(rec) != fmt.Sprint(want) {
		t.Fatalf("the key's record is %+v on %s (%v), want %+v on the key's subject", rec, records[2].msg.Subject, err, want)
	}
	for _, record := range records {
		stored = append(stored, w.storedSource(t, record.msg.Sequence))
	}

	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits, Visibility: publicProjects{projectA}}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	for _, src := range stored {
		if result, err := core.Step(src); err != nil || result.Pending != nil || result.Unreadable != nil {
			t.Fatalf("Step(%d %s): %+v, %v", src.Seq, src.Subject, result, err)
		}
	}
	subject := contracts.GithubSubject("acme", "site.io", "pr")
	withheldFromBoth := func(reason protocol.WithheldReason) map[string]protocol.WithheldReason {
		return map[string]protocol.WithheldReason{sidA: reason, sidB: reason}
	}
	events := []struct {
		name, payload string
		// copied are the sessions whose context the event is copied to, and withheld the reason it
		// is withheld from each other session's context.
		copied   []string
		withheld map[string]protocol.WithheldReason
	}{
		{name: "site_io", payload: fanouttest.RepositoryPayload("acme/site_io"), copied: []string{sidA}, withheld: map[string]protocol.WithheldReason{sidB: protocol.WithheldOutsideProjects}},
		{name: "site.io", payload: fanouttest.RepositoryPayload("acme/site.io"), withheld: withheldFromBoth(protocol.WithheldNotInProject)},
		{name: "no repository", payload: `{"kind":"pr"}`, withheld: withheldFromBoth(protocol.WithheldNotInProject)},
		{name: "__proto__", payload: `{"kind":"pr","__proto__":{"repo":"acme/site_io"}}`, withheld: withheldFromBoth(protocol.WithheldPrototypeKey)},
	}
	copies := map[string][]uint64{}
	for _, e := range events {
		src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, e.payload)}))
		result, err := core.Step(src)
		if err != nil || result.Pending != nil {
			t.Fatalf("Step(the %s event): %+v, %v", e.name, result, err)
		}
		withheld := map[string]protocol.WithheldReason{}
		for _, held := range result.Withheld {
			withheld[held.Session] = held.Reason
		}
		if !maps.Equal(withheld, e.withheld) {
			t.Errorf("the %s event is withheld %v, want %v", e.name, withheld, e.withheld)
		}
		var copied []string
		for _, write := range result.Writes {
			switch write.Kind {
			case protocol.WriteCopy:
				copied = append(copied, write.Session)
				copies[write.Mailbox] = append(copies[write.Mailbox], storeOne(t, cw, write, src))
			case protocol.WriteMarker:
				t.Errorf("the %s event owes a %s marker in %s's context, want none", e.name, write.Marker, write.Session)
			}
		}
		if !slices.Equal(copied, e.copied) {
			t.Errorf("the %s event is copied to %v, want %v", e.name, copied, e.copied)
		}
	}
	mailboxA, mailboxB := mailboxOf(t, sidA, ctxA), mailboxOf(t, sidB, ctxB)
	if len(copies[mailboxA]) != 1 {
		t.Fatalf("A's context was given copies at %v, want site_io's alone", copies[mailboxA])
	}
	w.requireOneMessage(t, mailboxA, copies[mailboxA][0])
	if got := w.messagesOn(t, native.MailboxStream, mailboxB); len(got) != 0 {
		t.Errorf("B's context's mailbox holds %d messages, want none", len(got))
	}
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

func TestAnAuthorityPassRetriesCipherWithinItsBoundAndFailsOnlyTheUnreadableProject(t *testing.T) {
	w := startWorld(t)
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	cfg := config(0, holderA)
	cfg.Clock = fake
	owner, _, _ := w.acquire(t, 0, cfg)
	cipher := startCipher(t, "P01", "P02", "P03")
	cipher.dispatch.answer("P01", "acme/one")
	cipher.dispatch.answer("P02", "acme/two")
	cipher.dispatch.answer("P03", "acme/three")
	target, err := url.Parse(cipher.url)
	if err != nil {
		t.Fatal(err)
	}
	broker := httputil.NewSingleHostReverseProxy(target)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	broker.Transport = transport
	t.Cleanup(transport.CloseIdleConnections)
	outage := unreadablekeysettest.Read(t).JSONRoute
	var phase atomic.Int32
	var finalReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		switch phase.Load() {
		case 1:
			if project == "P01" && fake.Now().Before(start.Add(time.Second)) {
				outage.Asking("1").Write(w)
				return
			}
		case 2:
			finalReads.Add(1)
			if project == "P02" {
				outage.Asking("10").Write(w)
				return
			}
		}
		broker.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	proxied := *cipher
	proxied.url = server.URL
	a := authorityWriter(t, owner, &proxied, store.AuthorityConfig{}, "P01", "P02", "P03")
	after := w.lastSeq(t)
	pass(t, a)
	requirePass(t, "the initial authority", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.one", []string{"P01"}}, {"acme.three", []string{"P03"}}, {"acme.two", []string{"P02"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})

	cipher.dispatch.answer("P01", "acme/new-one")
	cipher.dispatch.answer("P03", "acme/new-three")
	phase.Store(1)
	after = w.lastSeq(t)
	done := make(chan error, 1)
	go func() { done <- a.Pass(testnats.Context(t)) }()
	testwait.UntilBeforeAnswer(t, "Cipher's one-second retry wait", "the authority pass", done, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.Contains(armed, start.Add(time.Second))
	})
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the authority pass after Cipher recovers", done); err != nil {
		t.Fatal(err)
	}
	second := requirePass(t, "the authority after the key-set wait", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.one", nil}, {"acme.three", nil}, {"acme.new-one", []string{"P01"}}, {"acme.new-three", []string{"P03"}}},
		[]listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})

	cipher.dispatch.answer("P01", "acme/recovered")
	cipher.dispatch.answer("P02", "acme/forbidden-until-read")
	phase.Store(2)
	after = w.lastSeq(t)
	go func() { done <- a.Pass(testnats.Context(t)) }()
	testwait.UntilBeforeAnswer(t, "Cipher's wait past the authority read bound", "the authority pass", done, func() ([]time.Time, bool) {
		armed := fake.Armed()
		bounds := 0
		for _, at := range armed {
			if at.Equal(start.Add(6 * time.Second)) {
				bounds++
			}
		}
		return armed, finalReads.Load() == 3 && slices.Contains(armed, start.Add(11*time.Second)) && bounds == 1
	})
	fake.Set(start.Add(6 * time.Second))
	if err := testwait.Receive(t, "the authority pass at the unreadable project's bound", done); err != nil {
		t.Fatal(err)
	}
	requirePass(t, "the bounded key-set outage beside successful projects", w.authorityRecords(t, after), owner.CopyFence(),
		[]change{{"acme.new-one", nil}, {"acme.recovered", []string{"P01"}}},
		[]listenerwire.CatchupPassProject{read("P01"), failedSince("P02", second), read("P03")})
}

// requireVisibilities fails the test unless records end in a pass record whose lines name each
// project's visibility and its revision as want writes them: each project, then its visibility and
// "at" the revision, or (none) for a line that names neither, then "; ".
func requireVisibilities(t *testing.T, what string, records []authorityRecord, want string) {
	t.Helper()
	if len(records) == 0 || records[len(records)-1].pass == nil {
		t.Fatalf("%s: the records are %+v, want a pass record last", what, records)
	}
	got := ""
	for _, line := range records[len(records)-1].pass.Projects {
		got += line.Project + " "
		switch {
		case line.Visibility == native.ProjectVisibilityUnknown && line.VisibilityRevision == nil:
			got += "(none)"
		case line.VisibilityRevision == nil:
			got += string(line.Visibility) + " at no revision"
		default:
			got += fmt.Sprintf("%s at %d", line.Visibility, *line.VisibilityRevision)
		}
		got += "; "
	}
	if got != want {
		t.Errorf("%s: the pass record names the visibilities %s, want %s", what, got, want)
	}
}

// Dispatch's membership answer gives a project's visibility and the revision of the record that set
// it (store.DispatchVisibility), read as fan-out's own account: public and private as they are,
// closing, and a word the reader does not know, as private. A 503, a project Dispatch does not hold
// and an account Dispatch refuses are each the read's error.
func TestDispatchsMembershipAnswerGivesEachProjectsVisibilityAndItsRevision(t *testing.T) {
	records := fanouttest.StartProjectRecords(t)
	records.Set("PUB", "public", 3)
	records.Set("PRIV", "private", 5)
	records.Set("CLOSING", "closing", 8)
	records.Set("ODD", "secret", 13)
	records.Set("DOWN", "public", 21)
	records.Fail("DOWN")
	reader := store.NewDispatchVisibility(records.URL, staticAccount(fanouttest.ProjectRecordsToken), nil)
	for _, row := range []struct {
		project string
		want    protocol.ProjectVisibility
	}{
		{"PUB", protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPublic, Revision: 3}},
		{"PRIV", protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate, Revision: 5}},
		{"CLOSING", protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate, Revision: 8}},
		{"ODD", protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate, Revision: 13}},
	} {
		if got, err := reader.Visibility(testwait.Context(t), row.project); err != nil || got != row.want {
			t.Errorf("the read of %s = %+v, %v; want %+v", row.project, got, err, row.want)
		}
	}
	for _, project := range []string{"DOWN", "NONE"} {
		if got, err := reader.Visibility(testwait.Context(t), project); err == nil {
			t.Errorf("the read of %s = %+v; want its error", project, got)
		}
	}
	stranger := store.NewDispatchVisibility(records.URL, staticAccount("another-account"), nil)
	if got, err := stranger.Visibility(testwait.Context(t), "PUB"); err == nil {
		t.Errorf("the read of PUB as an account Dispatch refuses = %+v; want its error", got)
	}
}

// A project whose record Dispatch names closing, while its switch to private runs, is named private
// at its record's revision in its line of the pass, beside a public project named public.
func TestAClosingProjectIsNamedPrivateInItsPassLine(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02")
	cipher.dispatch.answer("P01", "acme/one")
	cipher.dispatch.answer("P02", "acme/two")
	cipher.records.Set("P01", "closing", 9)
	cipher.records.Set("P02", "public", 2)
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01", "P02")

	after := w.lastSeq(t)
	pass(t, a)
	requireVisibilities(t, "the pass while P01 is closing", w.authorityRecords(t, after), "P01 private at 9; P02 public at 2; ")
}

// Each pass reads each project's visibility from Dispatch's project record and names it in the
// project's line of the pass record, at the revision of the record that set it: P01 public at 3, P02
// private at 5 and P03 public at 1. A project whose read of Dispatch is answered 503, P01, and one
// whose read reaches the writer's bound, P02, fail their own visibility alone: the next pass is
// stored, each project's read of Cipher succeeds, and their lines name no visibility and no revision
// while P03's names private at 2, as Dispatch's record now gives it. Once Dispatch answers again,
// giving P01 private at 4 and P02 public at 6, the pass after names them so.
func TestAPassRecordNamesEachProjectsVisibilityAndAFailedReadFailsOnlyIt(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02", "P03")
	cipher.dispatch.answer("P01", "acme/one")
	cipher.dispatch.answer("P02", "acme/two")
	cipher.dispatch.answer("P03", "acme/three")
	cipher.records.Set("P01", "public", 3)
	cipher.records.Set("P02", "private", 5)
	cipher.records.Set("P03", "public", 1)
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{ReadTimeout: time.Second}, "P01", "P02", "P03")
	after := w.lastSeq(t)
	pass(t, a)
	requireVisibilities(t, "the first pass", w.authorityRecords(t, after), "P01 public at 3; P02 private at 5; P03 public at 1; ")

	cipher.records.Fail("P01")
	cipher.records.Hang("P02")
	cipher.records.Set("P03", "private", 2)
	after = w.lastSeq(t)
	pass(t, a)
	records := w.authorityRecords(t, after)
	requirePass(t, "a pass in which P01's visibility read fails and P02's hangs", records, owner.CopyFence(),
		nil, []listenerwire.CatchupPassProject{read("P01"), read("P02"), read("P03")})
	requireVisibilities(t, "a pass in which P01's visibility read fails and P02's hangs", records, "P01 (none); P02 (none); P03 private at 2; ")

	cipher.records.Set("P01", "private", 4)
	cipher.records.Set("P02", "public", 6)
	after = w.lastSeq(t)
	pass(t, a)
	requireVisibilities(t, "the pass once Dispatch answers again", w.authorityRecords(t, after), "P01 private at 4; P02 public at 6; P03 private at 2; ")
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

// A write the stream refuses discards the whole pass: the key's record before it stands, and
// neither the record after it nor the pass record is stored. The next pass stores what the
// discarded one still owed, and then its pass record.
func TestARefusedWriteDiscardsTheWholePass(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	many := make([]string, 10)
	for i := range many {
		many[i] = fmt.Sprintf("P%02d", i+1)
	}
	cipher := startCipher(t, many...)
	// acme/b...'s record is the large one: the longest repository name, and ten projects.
	long := "b" + strings.Repeat("x", 99)
	for _, project := range many {
		cipher.dispatch.answer(project, "acme/"+long)
	}
	cipher.dispatch.answer("P01", "acme/a", "acme/"+long, "acme/c")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, many...)
	record := func(repo string, projects ...string) []byte {
		return mustCatchup(t, listenerwire.CatchupRepositoryAuthorityRecord{PredecessorSeq: 10, Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: repo, Projects: projects}}})
	}
	big, small := record(long, many...), record("a", "P01")
	// The stream takes acme/a's record, and each validation record, and refuses acme/b...'s. A
	// message's size is its body and its header, the 177 bytes of the copy fence's condition at a
	// sequence of two digits.
	restore := w.limitMessageSize(t, bus.Stream, int32((len(big)+len(small))/2+177))

	after := w.lastSeq(t)
	err := a.Pass(testnats.Context(t))
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) {
		t.Fatalf("a pass with a key's record past the stream's message size: %v, want the stream's refusal", err)
	}
	var got []change
	for _, rec := range w.authorityRecords(t, after) {
		if rec.pass != nil || rec.index != nil {
			t.Fatalf("the discarded pass stored its index or pass record at %d", rec.msg.Sequence)
		}
		got = append(got, rec.changes...)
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
// listenerwire.FanoutAuthorityStateMaxBytes keeps its last authority, as the last record of its key
// that an earlier activation stored proves it: the refusal is counted under the project, the pass
// stores that set again and none of the answer's repositories, and names the project failed. So
// its authority goes stale, and the next GitHub source of its repository, decided by the protocol
// core from the stored records, is withheld from a context of the project with
// repository_withheld, whose marker the copy writer stores in the context's mailbox.
func TestAProjectPastItsAuthorityStateBoundKeepsItsLastAuthorityAndIsWithheld(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	cipher := startCipher(t, project)
	// An answer whose repositories each write 12 bytes into the body and into the project's
	// authority state ("o000000/r", or "o000000.r" as the state holds it, quoted and a comma): ten
	// more than the state's bound holds, so the state of all its repositories passes the bound, while
	// the body stays inside the reader's 1 MiB.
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
	cipher.dispatch.answer(project, "acme/pub")
	pass(t, authorityWriter(t, owner, cipher, store.AuthorityConfig{}, project))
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

	push := contracts.GithubSubject("acme", "pub", "pr")
	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: push, Data: fanouttest.GitHubEvent(t, push, fanouttest.RepositoryPayload("acme/pub"))}))
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits, Visibility: privateProjects{}},
		protocol.State{Authority: stored})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	next := []protocol.Source{registration}
	for _, record := range records {
		next = append(next, w.storedSource(t, record.msg.Sequence))
	}
	for _, next := range next {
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

// A validation record precedes a term's first record on each authority subject and on the pass
// subject, naming the subject's last message, none at first; the term's first record names it, and
// each later record names the record before it, as its acknowledgement gave it. A new owner's read
// of a subject's last message that answers an older message, as a deposed leader does, makes its
// validation record's expectation fail: the owner reads again, and stores the validation record
// expecting the message stored last there, which its first record then names.
func TestEachAuthoritySubjectsFirstRecordInATermNamesTheValidationRecordBeforeIt(t *testing.T) {
	w := startWorld(t)
	a, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	writerA := authorityWriter(t, a, cipher, store.AuthorityConfig{}, "P01")
	after := w.lastSeq(t)
	pass(t, writerA)
	first := w.authorityRecords(t, after)
	requirePass(t, "the term's first pass", first, a.CopyFence(), []change{{"acme.pub", []string{"P01"}}}, []listenerwire.CatchupPassProject{read("P01")})
	pub := native.AuthorityRecordPrefix + "acme.pub"
	if len(first) != 5 || !first[0].validation || first[0].msg.Subject != native.AuthorityPassSubject || first[0].names != 0 ||
		!first[1].validation || first[1].msg.Subject != pub || first[1].names != 0 || first[2].names != first[1].msg.Sequence || first[4].names != first[0].msg.Sequence {
		t.Fatalf("the term's first pass stored %+v, want the pass subject's validation record naming none, which its takeover stores first, acme.pub's validation record naming none, its record naming that, the index, and the pass record naming the pass subject's validation record", first)
	}

	cipher.dispatch.answer("P01", "acme/pub", "acme/two")
	after = w.lastSeq(t)
	pass(t, writerA)
	second := w.authorityRecords(t, after)
	requirePass(t, "the term's second pass", second, a.CopyFence(), []change{{"acme.two", []string{"P01"}}}, []listenerwire.CatchupPassProject{read("P01")})
	if last := second[len(second)-1]; len(second) != 4 || !second[0].validation || second[1].names != second[0].msg.Sequence || last.names != first[4].msg.Sequence {
		t.Fatalf("the term's second pass stored %+v, want acme.two's validation record and record, the index, and a pass record naming the pass record at %d", second, first[4].msg.Sequence)
	}

	b, js, proxy := w.acquire(t, 1, config(0, holderB))
	get := fanouttest.MessageGet(bus.Stream)
	recorded := proxy.RecordAnswers(get, fanouttest.LastRead(pub))
	if _, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(testnats.Context(t), bus.Stream, pub); err != nil {
		t.Fatalf("read acme.pub's last message: %v", err)
	}
	older := recorded.Answers()
	if len(older) != 1 {
		t.Fatalf("recorded %d answers to the read of acme.pub's last message, want one", len(older))
	}
	newer := w.publishMsg(t, &natsgo.Msg{Subject: pub, Data: mustCatchup(t, listenerwire.CatchupRepositoryAuthorityRecord{
		PredecessorSeq: first[2].msg.Sequence, Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "pub", Projects: []string{"P01"}}},
	})})
	stale := proxy.StaleAnswers(get, fanouttest.LastRead(pub), 1, older[0])
	writerB := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01")
	after = w.lastSeq(t)
	pass(t, writerB)
	fanouttest.RequireReplaced(t, "the stale answer to the read of acme.pub's last message", stale)
	records := w.authorityRecords(t, after)
	requirePass(t, "the new owner's first pass", records, b.CopyFence(),
		[]change{{"acme.pub", []string{"P01"}}, {"acme.two", []string{"P01"}}}, []listenerwire.CatchupPassProject{read("P01")})
	var validations []authorityRecord
	for _, rec := range records {
		if rec.validation && rec.msg.Subject == pub {
			validations = append(validations, rec)
		}
	}
	if len(validations) != 1 || validations[0].names != newer {
		t.Fatalf("acme.pub's validation records of the new term are %+v, want one naming the message stored last there, %d", validations, newer)
	}
}

// Each term of partition 0's authority writer proves, before its first index, the last record of
// each key its standing or its sets in force name and the stream's newest index lists, with one
// validation record on each key's subject and one on the pass subject: at most K + 1. It takes each
// key's sets, each project's repositories and each entry of that index from those records, never
// from the state its activation recovered or from what it held before the term.
//
// In the takeover rows, the former owner stores a record of acme/two after the state batch the new
// owner recovers, and P01's read fails in the new owner's first pass, which stores every set in
// force again:
//   - where that record adds acme/two to P01, which the recovered state does not name, the new
//     owner's first index lists acme/two at its own record of P01's set, which names the
//     validation record that proves the former owner's record acme/two's last;
//   - where that record holds no set, and the recovered state still names acme/two for P01, the
//     validation record on acme/two's subject proves that record, and the new owner stores no set
//     of acme/two and its index lists none.
//
// In the hold row, P01 drops acme/one, the writer's one key, and the writer stores acme/one's record
// with no set; then a writer hold restores ENVOY_NOTIFICATIONS under a new identity from a snapshot
// whose newest index lists acme/one and whose acme/one record names P01. The pass the hold comes in
// is discarded (store.ErrComputedUnderEarlierIdentity), and the next pass begins a term: it proves
// acme/one's restored record and stores acme/one's record with no set again.
// That row keeps its stores on disk: its claim rests on a snapshot and restore.
func TestATakeoverProvesEachListedKeysLastRecordWithAtMostOneValidationRecordEach(t *testing.T) {
	for _, row := range []struct {
		name string
		// first and later are P01's answers in the former owner's passes before and after the state
		// batch the new owner recovers, which names recovered for P01 and acme.three for P02.
		first, later, recovered []string
		// changes are the new owner's first pass's records, and listed the keys its index lists.
		changes []change
		listed  []string
	}{
		{
			name:  "a record the former owner stored after its last state batch",
			first: []string{"acme/one"}, later: []string{"acme/one", "acme/two"}, recovered: []string{"acme.one"},
			changes: []change{{"acme.one", []string{"P01"}}, {"acme.three", []string{"P02"}}, {"acme.two", []string{"P01"}}},
			listed:  []string{"acme.one", "acme.three", "acme.two"},
		},
		{
			name:  "a failed project's key",
			first: []string{"acme/one", "acme/two"}, later: []string{"acme/one"}, recovered: []string{"acme.one", "acme.two"},
			changes: []change{{"acme.one", []string{"P01"}}, {"acme.three", []string{"P02"}}},
			listed:  []string{"acme.one", "acme.three"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			a, _, _ := w.acquire(t, 0, config(0, holderA))
			cipher := startCipher(t, "P01", "P02")
			cipher.dispatch.answer("P01", row.first...)
			cipher.dispatch.answer("P02", "acme/three")
			writerA := authorityWriter(t, a, cipher, store.AuthorityConfig{}, "P01", "P02")
			pass(t, writerA)
			cipher.dispatch.answer("P01", row.later...)
			pass(t, writerA)
			last := lastOfEachKey(w.authorityRecords(t, 0))

			b, _, _ := w.acquire(t, 1, config(0, holderB))
			cipher.dispatch.fail("P01")
			recovered := map[string]listenerwire.FanoutAuthorityState{
				"P01": {Project: "P01", Keys: row.recovered},
				"P02": {Project: "P02", Keys: []string{"acme.three"}},
			}
			writerB := authorityWriter(t, b, cipher, store.AuthorityConfig{Stored: recovered}, "P01", "P02")
			after := w.lastSeq(t)
			pass(t, writerB)
			records := w.authorityRecords(t, after)
			requirePass(t, "the new owner's first pass", records, b.CopyFence(), row.changes, []listenerwire.CatchupPassProject{failed("P01"), read("P02")})
			requireProof(t, "the new owner's first pass", records, last, row.listed)
		})
	}

	t.Run("a writer hold that gives ENVOY_NOTIFICATIONS a new identity", func(t *testing.T) {
		w := startWorldOf(t, snapshotWorld)
		r := &restoreRig{world: w}
		owner, conn, proxy := w.acquireReconnecting(t, 0, config(0, holderA))
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/one")
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		last := lastOfEachKey(w.authorityRecords(t, 0))
		snap := r.snapshot(t, bus.Stream)
		cipher.dispatch.answer("P01")
		pass(t, a)

		held, release := cipher.dispatch.hold("P01")
		ran := make(chan error, 1)
		go func() { ran <- passUndeadlined(a) }()
		requireHeldBefore(t, "the read of Cipher of the pass the hold comes in", held, ran)
		reconnects := conn.Stats().Reconnects
		proxy.Cut()
		testwait.Until(t, "the storage connection to drop", func() (natsgo.Status, bool) {
			status := conn.Status()
			return status, status != natsgo.CONNECTED
		})
		r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications-restored")
		proxy.Restore()
		testwait.Until(t, "the storage connection to come back after the hold", func() (uint64, bool) {
			return conn.Stats().Reconnects, conn.Stats().Reconnects > reconnects && conn.IsConnected()
		})
		release()
		if err := testwait.Receive(t, "the pass the hold came in", ran); !errors.Is(err, store.ErrComputedUnderEarlierIdentity) || owner.Err() != nil {
			t.Fatalf("the pass the hold came in = %v, owner's stop %v; want it discarded (%v) with the owner running", err, owner.Err(), store.ErrComputedUnderEarlierIdentity)
		}

		after := w.lastSeq(t)
		pass(t, a)
		records := w.authorityRecords(t, after)
		requirePass(t, "the first pass after the hold", records, owner.CopyFence(), []change{{"acme.one", []string{}}}, []listenerwire.CatchupPassProject{read("P01")})
		requireProof(t, "the first pass after the hold", records, last, nil)
	})
}

// lastOfEachKey is the sequence of the last message on each key's subject among records.
func lastOfEachKey(records []authorityRecord) map[string]uint64 {
	last := map[string]uint64{}
	for _, rec := range records {
		if rec.key != "" {
			last[rec.key] = rec.msg.Sequence
		}
	}
	return last
}

// requireProof fails the test unless records, a term's first pass, hold at most one validation
// record on the subject of each key of last and one on the pass subject, each key's naming the
// key's last message before the term, at last, and an index that lists listed.
func requireProof(t *testing.T, what string, records []authorityRecord, last map[string]uint64, listed []string) {
	t.Helper()
	proved := map[string]uint64{}
	validations := 0
	var index *listenerwire.CatchupAuthorityIndex
	for _, rec := range records {
		switch {
		case rec.validation:
			validations++
			if rec.key != "" {
				proved[rec.key] = rec.names
			}
		case rec.index != nil:
			index = rec.index
		}
	}
	if want := len(last) + 1; validations > want {
		t.Errorf("%s stored %d validation records, want at most %d: one for each of the %d keys and one for the pass subject", what, validations, want, len(last))
	}
	if !maps.Equal(proved, last) {
		t.Errorf("%s's validation records name %v, want each key's last message before the term, %v", what, proved, last)
	}
	if index == nil {
		t.Fatalf("%s stored no index", what)
	}
	var got []string
	for _, key := range index.Keys {
		got = append(got, key.Key)
	}
	if !slices.Equal(got, listed) {
		t.Errorf("%s's index lists %q, want %q", what, got, listed)
	}
}

// The index lists at most listenerwire.CatchupAuthorityIndexKeysMax keys. P01's answer of that many
// repositories, each a key of its own, is taken whole, and the index lists each. P02's answer then
// adds one more key: its addition is refused by name and counted under P02, whose read still
// succeeded, and the pass stores no record of it, no new index, and a pass record that names the
// index of the bound's keys.
func TestTheIndexListsAtMostItsBoundOfKeysAndAnAdditionPastItIsRefusedByName(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01", "P02")
	repositories := make([]string, listenerwire.CatchupAuthorityIndexKeysMax)
	for i := range repositories {
		repositories[i] = fmt.Sprintf("acme/r%03d", i)
	}
	cipher.dispatch.answer("P01", repositories...)
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01", "P02")
	after := w.lastSeq(t)
	pass(t, a)
	var full *authorityRecord
	for _, rec := range w.authorityRecords(t, after) {
		if rec.index != nil {
			full = &rec
		}
	}
	if full == nil || len(full.index.Keys) != listenerwire.CatchupAuthorityIndexKeysMax || len(a.IndexRefusals()) != 0 {
		t.Fatalf("the pass of %d keys stored the index %+v with refusals %v, want every key listed and none refused", listenerwire.CatchupAuthorityIndexKeysMax, full, a.IndexRefusals())
	}

	cipher.dispatch.answer("P02", fmt.Sprintf("acme/r%03d", listenerwire.CatchupAuthorityIndexKeysMax))
	after = w.lastSeq(t)
	pass(t, a)
	records := w.authorityRecords(t, after)
	requirePass(t, "the pass whose addition would pass the bound", records, owner.CopyFence(), nil, []listenerwire.CatchupPassProject{read("P01"), read("P02")})
	if last := records[len(records)-1]; last.pass.AuthorityIndexSeq != full.msg.Sequence {
		t.Errorf("the pass record names the index at %d, want the one of the bound's keys at %d", last.pass.AuthorityIndexSeq, full.msg.Sequence)
	}
	if got := a.IndexRefusals(); !maps.Equal(got, map[string]uint64{"P02": 1}) {
		t.Errorf("the index's refusals are %v, want one under P02", got)
	}
}

// Partition 0's authority writer's tip read before a validation record is a leader read whose "no
// message" answer starts a write expecting the subject to hold nothing, so it follows the guard's
// reader rule: after a "no message", the subject is read in its stream's index and again
// (bus.ReadSubjectMessage). On ENVOY_NOTIFICATIONS' pass subject, on an authority subject that an
// earlier pass wrote and on ENVOY_CONTROL's pass subject, whose tip a new writer's takeover reads
// before its validation record there, each a subject the rig's proxy keeps listed while it answers
// "no message" to every get of its last message, a writer that holds no tip there answers its pass
// unavailable (store.ErrKeyUnavailable) with no validation record published there, counted once
// under writer fanout in that stream's series, and the owner goes on.
func TestAValidationRecordOverAListedUnreadableTipAnswersUnavailable(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	cfg, registry := guarded(0, holderA)
	conn, _, proxy := w.fanout(t, 0)
	owner, err := store.Acquire(ctx, conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition 0: %v", err)
	}
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	pass(t, authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01"))
	key, err := native.RepositoryAuthoritySubject("acme", "pub")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, stream, subject string
		// counted is the stream's guard series once the row's read answers unavailable.
		counted int64
	}{
		{"the pass subject", bus.Stream, native.AuthorityPassSubject, 1},
		{"an authority subject", bus.Stream, key, 2},
		{"ENVOY_CONTROL's pass subject", topology.ControlStream, store.ControlPassSubject, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := proxy.NoMessageAnswers(t, fanouttest.MessageGet(row.stream), lastBySubject(row.subject), testnats.UntilReleased)
			defer read.Release()
			proxy.TakeSubjects(t)
			// A writer of its own holds no tip, so its first record on each subject needs a validation
			// record there.
			err := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01").Pass(ctx)
			requireUnavailable(t, "the validation record on "+row.subject, err, registry, row.stream, row.counted, proxy, row.subject)
			if err := owner.Err(); err != nil {
				t.Fatalf("the owner stopped at a subject its leader cannot read: %v", err)
			}
		})
	}
}

// The authority writer's test hook (AuthorityConfig.AfterValidation) runs between the term's
// validation record on the pass subject and its first pass record there, and holds the pass record
// back while it blocks: the pass subject's last message is that validation record until the hook
// returns, and then the pass record, naming it, is published.
func TestTheAuthorityWritersTestHookHoldsTheTermsFirstPassRecordBack(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	validated := make(chan uint64, 1)
	release := make(chan struct{})
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{AfterValidation: func(ctx context.Context, subject string, validation uint64) error {
		if subject != native.AuthorityPassSubject {
			return nil
		}
		validated <- validation
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}, "P01")
	done := make(chan error, 1)
	go func() { done <- a.Pass(ctx) }()
	validation := testwait.Receive(t, "the hook after the pass subject's validation record", validated)
	if last := decodeAuthority(t, fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.AuthorityPassSubject)); last.msg.Sequence != validation || !last.validation {
		t.Fatalf("the pass subject's last message while the hook blocks is at %d (validation record %t), want the validation record at %d", last.msg.Sequence, last.validation, validation)
	}
	select {
	case err := <-done:
		t.Fatalf("the pass ended while the hook held it: %v", err)
	default:
	}
	close(release)
	if err := testwait.Receive(t, "the pass once the hook returned", done); err != nil {
		t.Fatalf("the pass once the hook returned: %v", err)
	}
	if last := decodeAuthority(t, fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.AuthorityPassSubject)); last.pass == nil || last.names != validation {
		t.Fatalf("the pass subject's last message once the hook returned is %+v, want the pass record naming the validation record at %d", last, validation)
	}
}

// A control record under the copy fence that the stream answers as a wrong last sequence decides
// nothing by itself: the owner reads the copy fence at ENVOY_NOTIFICATIONS' leader before it acts.
// While the fence holds the owner's version, a write of a pass, a key's record, the index or the
// pass record, whose answer, 10071 here, came for a write the stream stored, is an earlier attempt
// whose answer was lost: its outcome is unknown, so the owner sends it once and reads the fence
// once, sends it no more and stops (store.ErrUnanswered), and the next owner proves the chain over
// the record that landed, which the subject holds once: its validation record on a key's subject
// or the pass subject names that record, and its pass record names its own index after the index
// that landed. A definite refusal before the copy, a key's record above the stream's largest
// message, still discards the pass with the owner running, and its next pass stores. Once another
// term's version holds the fence, the first refusal's read finds it and the owner stops
// (store.ErrFenceRefused).
func TestAControlRecordRefusedAsAWrongLastSequenceReadsTheCopyFenceFirst(t *testing.T) {
	ctx := testnats.Context(t)
	fence := native.CopyFenceSubject(0)
	key := native.AuthorityRecordPrefix + "acme.pub"

	t.Run("the copy fence still the owner's", func(t *testing.T) {
		for _, row := range []struct {
			name, subject, contains string
		}{
			{"a key's record", key, `"repositories"`},
			{"the index", native.AuthorityIndexSubject, `"keys"`},
			{"the pass record", native.AuthorityPassSubject, `"projects"`},
		} {
			t.Run(row.name, func(t *testing.T) {
				w := startWorld(t)
				owner, _, proxy := w.acquire(t, 0, config(0, holderA))
				cipher := startCipher(t, "P01")
				cipher.dispatch.answer("P01", "acme/pub")
				a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
				refused := refuseWrites(proxy, row.subject, row.contains)
				reads := proxy.RecordAnswers(fanouttest.StreamInfo(bus.Stream), filterOf(fence))
				// A build that keeps its term sends a pass record again each retry interval, so the
				// pass is bounded to fail it by this row's reads rather than the test's deadline.
				bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
				err := a.Pass(bounded)
				cancel()
				refused.release()
				requireStop(t, "a pass whose write on "+row.subject+" the stream stored and answered as a wrong last sequence under the owner's fence", err, store.ErrUnanswered)
				if sent, read := refused.sent(), len(reads.Answers()); sent != 1 || read != 1 {
					t.Fatalf("the owner sent its write on %s %d times and read the copy fence %d times, want one send, answered by one read", row.subject, sent, read)
				}
				landed, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, row.subject)
				if err != nil {
					t.Fatalf("read the write that landed on %s: %v", row.subject, err)
				}

				b, _, _ := w.acquire(t, 1, config(0, holderB))
				after := w.lastSeq(t)
				pass(t, authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01"))
				records := w.authorityRecords(t, after)
				switch row.subject {
				case native.AuthorityIndexSubject:
					last := records[len(records)-1]
					if last.pass == nil || last.pass.AuthorityIndexSeq <= landed.Sequence {
						t.Fatalf("the next owner's pass stored last %+v, want its pass record naming its own index after the one that landed at %d", last, landed.Sequence)
					}
				default:
					first := slices.IndexFunc(records, func(rec authorityRecord) bool { return rec.validation && rec.msg.Subject == row.subject })
					if first < 0 || records[first].names != landed.Sequence {
						t.Fatalf("the next owner's pass stored %+v, want a validation record on %s naming the record that landed at %d", records, row.subject, landed.Sequence)
					}
				}
				copies := 0
				for _, rec := range w.authorityRecords(t, 0) {
					if rec.msg.Subject == row.subject && bytes.Equal(rec.msg.Data, landed.Data) {
						copies++
					}
				}
				if copies != 1 {
					t.Fatalf("%s holds the record that landed %d times, want once", row.subject, copies)
				}
				if err := b.Err(); err != nil {
					t.Fatalf("the next owner stopped: %v", err)
				}
			})
		}
	})

	t.Run("a definite refusal before the copy", func(t *testing.T) {
		w := startWorld(t)
		owner, _, _ := w.acquire(t, 0, config(0, holderA))
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		copies := len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes())
		after := w.lastSeq(t)
		cipher.dispatch.answer("P01", "acme/pub", "acme/two")
		restore := w.limitMessageSize(t, bus.Stream, 128)
		if err := a.Pass(ctx); err == nil || owner.Err() != nil {
			t.Fatalf("a pass whose key's record the stream refuses definitely = %v, owner's stop %v; want its refusal and no stop", err, owner.Err())
		}
		restore()
		if records, got := w.authorityRecords(t, after), len(fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()); len(records) != 0 || got != copies {
			t.Fatalf("the discarded pass stored %+v and %d copies, want nothing and the %d copies before it", records, got, copies)
		}
		pass(t, a)
		if records := w.authorityRecords(t, after); !slices.ContainsFunc(records, func(rec authorityRecord) bool { return rec.key == "acme.two" && !rec.validation }) {
			t.Fatalf("the next pass stored %+v, want acme/two's record", records)
		}
	})

	t.Run("the copy fence moved", func(t *testing.T) {
		w := startWorld(t)
		owner, _, proxy := w.acquire(t, 0, config(0, holderA))
		cipher := startCipher(t, "P01")
		cipher.dispatch.answer("P01", "acme/pub")
		a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
		pass(t, a)
		b, _, _ := w.contender(t, 1, config(0, holderB))
		defer b.Close()
		takeKey(t, b)
		if err := b.InstallCopyFence(ctx); err != nil {
			t.Fatalf("B's copy fence: %v", err)
		}
		reads := proxy.RecordAnswers(fanouttest.StreamInfo(bus.Stream), filterOf(fence))
		cipher.dispatch.answer("P01", "acme/pub", "acme/two")
		requireStop(t, "a pass under the copy fence another term holds", a.Pass(ctx), store.ErrFenceRefused)
		if read := len(reads.Answers()); read != 1 {
			t.Fatalf("the owner read the copy fence %d times before it stopped, want 1", read)
		}
	})
}

// A validation record the stream answers as a wrong last sequence, 10164, may still be stored: the
// writer reads the subject again, finds a validation record expecting the sequence it expected, and
// takes it as the subject's tip, storing no second validation record. The proxy answers 10164 to
// the pass subject's validation record while the stream stores it: the pass subject holds that one
// validation record and then the pass record naming it.
func TestAValidationRecordRefusedAsAWrongLastSequenceTakesItsOwnStoredRecord(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	refused := proxy.StaleAnswers(native.AuthorityPassSubject, listenerwire.CatchupAuthorityValidationHeader, 1, wrongLastSequence(10164))
	after := w.lastSeq(t)
	pass(t, a)
	fanouttest.RequireReplaced(t, "the answer to the pass subject's validation record", refused)
	var onPass []authorityRecord
	for _, rec := range w.authorityRecords(t, after) {
		if rec.msg.Subject == native.AuthorityPassSubject {
			onPass = append(onPass, rec)
		}
	}
	if len(onPass) != 2 || !onPass[0].validation || onPass[1].pass == nil || onPass[1].names != onPass[0].msg.Sequence {
		t.Fatalf("the pass subject holds %+v, want one validation record and then the pass record naming it", onPass)
	}
}

// expecting is a validation record on subject that expects q. The test stores it as the writer
// with the validation header alone, so it lands wherever the test puts it: one that expects 0
// over a record, as a deposed owner stores one over a record its server's check could not read,
// which a store that carried the expectation over a record the leader reads would be refused.
func expecting(subject string, q uint64) *natsgo.Msg {
	return &natsgo.Msg{Subject: subject, Header: natsgo.Header{listenerwire.CatchupAuthorityValidationHeader: {native.FormatSequence(q)}}}
}

// scansOf records each scan of subject a validation record's check makes through proxy: a
// next_by_subj read from sequence 0.
func scansOf(proxy *testnats.Proxy, subject string) *testnats.RecordedAnswers {
	return proxy.RecordAnswers(fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(0, subject))
}

// readingsOf records each STREAM.INFO of ENVOY_NOTIFICATIONS filtered to subject that goes through
// proxy: a validation record's check reads the stream's settings, and a scan's count, from one.
func readingsOf(proxy *testnats.Proxy, subject string) *testnats.RecordedAnswers {
	return proxy.RecordAnswers(fanouttest.StreamInfo(bus.Stream), filterOf(subject))
}

// unreadableNext has proxy answer every next_by_subj read of subject no message until released, as
// a leader answers one that meets a record it cannot load.
func unreadableNext(t *testing.T, proxy *testnats.Proxy, subject string) *testnats.ReplacedAnswers {
	return proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), `"next_by_subj":"`+subject+`"`, testnats.UntilReleased)
}

// passRecord stores, as the writer, an authority index that lists no key and then a pass record
// naming names, the message before it on the pass subject, and that index, as partition 0's
// authority writer stores a pass, and returns the pass record's sequence.
func (w *world) passRecord(t *testing.T, names uint64) uint64 {
	t.Helper()
	index := w.publishMsg(t, &natsgo.Msg{Subject: native.AuthorityIndexSubject, Data: mustCatchup(t, listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}})})
	return w.publishMsg(t, &natsgo.Msg{Subject: native.AuthorityPassSubject, Data: mustCatchup(t, fanouttest.NamedPass(t, w.ops, listenerwire.CatchupPassRecord{
		PredecessorSeq: names, AuthorityIndexSeq: index, Projects: []listenerwire.CatchupPassProject{read(project)},
	}))})
}

// passPending is a pass the core holds a source at after for (protocol.PendingPass), waiting for
// no key, under notifications, ENVOY_NOTIFICATIONS' identity.
func passPending(notifications string, after uint64) protocol.Pending {
	return protocol.Pending{Kind: protocol.PendingPass, Source: protocol.Position{StreamID: notifications, Seq: after}, After: after}
}

// replica is one replica's owners of partitions, as holder, which share the replica's checks of
// validation records (store.Config.ValidationClaims), each on a connection of its own as fan-out's
// storage user, so the proxy of each, which proxies holds in the same order, shows its own reads.
func (w *world) replica(t *testing.T, holder string, partitions ...uint32) ([]*store.Owner, []*testnats.Proxy) {
	t.Helper()
	claims := &store.ValidationClaims{}
	owners, proxies := make([]*store.Owner, len(partitions)), make([]*testnats.Proxy, len(partitions))
	for i, partition := range partitions {
		cfg := config(partition, holder)
		cfg.ValidationClaims = claims
		owners[i], _, proxies[i] = w.acquire(t, i, cfg)
	}
	return owners, proxies
}

// requireRaceWrite fails the test unless err is nil and got, a read of a pass, takes exactly the
// validation record at race as a race write, whose subject's last real message before it is at
// before.
func requireRaceWrite(t *testing.T, what string, got protocol.Read, err error, race, before uint64) {
	t.Helper()
	if want := map[uint64]uint64{race: before}; err != nil || !maps.Equal(got.RaceWrites, want) {
		t.Fatalf("%s = race writes %v, %v; want %v: the validation record at %d stored over the message at %d", what, got.RaceWrites, err, want, race, before)
	}
}

// A validation record whose expected predecessor is not the message before it is a race write.
// Owner A's term stores acme/pub's record S, which its index names; then a validation record that
// expects 0 lands on acme.pub above S, as a deposed owner's does under the server's fault. B takes
// partition 0, and P01's read fails, so B's standing is what its proof reaches. While the rig's
// proxy answers every read of acme.pub's next message no message, JetStream's 10037, the check of
// that record is never complete and B's pass answers store.ErrClaimUnavailable, storing nothing
// past its own validation record there. Once the reads are answered, the proof walks past the race
// write to S: B's pass stores acme/pub's set again and its index lists acme.pub. Its one scan is of
// acme.pub, for the record that expects 0; its validation record on the pass subject, which its
// takeover stores before its first pass, expects A's last pass record, which stands as stored on
// this stream, which denies deletes, purges and per-message TTLs: one reading of the stream
// filtered to the pass subject over both passes, and no scan of it.
func TestAValidationRecordWhoseExpectedPredecessorIsNotTheMessageBeforeItIsARaceWrite(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	a, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	pass(t, authorityWriter(t, a, cipher, store.AuthorityConfig{}, "P01"))
	pub := native.AuthorityRecordPrefix + "acme.pub"
	race := w.publishMsg(t, expecting(pub, 0))

	b, _, proxy := w.acquire(t, 1, config(0, holderB))
	cipher.dispatch.fail("P01")
	writerB := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01")
	unanswered := unreadableNext(t, proxy, pub)
	passScans, passReadings := scansOf(proxy, native.AuthorityPassSubject), readingsOf(proxy, native.AuthorityPassSubject)
	after := w.lastSeq(t)
	err := writerB.Pass(ctx)
	unanswered.Release()
	if !errors.Is(err, store.ErrClaimUnavailable) || b.Err() != nil {
		t.Fatalf("B's pass while acme.pub's scans answer no message = %v, owner's stop %v; want store.ErrClaimUnavailable and no stop", err, b.Err())
	}
	if records := w.authorityRecords(t, after); len(records) != 2 || !takeoverValidation(records[0]) || !records[1].validation || records[1].msg.Subject != pub || records[1].names != race {
		t.Fatalf("B's unavailable pass stored %+v, want its takeover's validation record on the pass subject and then only its validation record on acme.pub, naming the race write at %d", records, race)
	}

	pubScans := scansOf(proxy, pub)
	after = w.lastSeq(t)
	pass(t, writerB)
	requirePass(t, "B's pass over the race write", w.authorityRecords(t, after), b.CopyFence(),
		[]change{{"acme.pub", []string{"P01"}}}, []listenerwire.CatchupPassProject{failed("P01")})
	if n := len(pubScans.Answers()); n != 1 {
		t.Errorf("B's pass scanned acme.pub %d times, want once, for the race write", n)
	}
	if n := len(passScans.Answers()); n != 0 {
		t.Errorf("B's pass scanned the pass subject %d times, want none: its validation record there expects A's last pass record", n)
	}
	if n := len(passReadings.Answers()); n != 1 {
		t.Errorf("B's passes read the stream filtered to the pass subject %d times, want once, for its validation record there", n)
	}
}

// The writer's validation record on the empty pass subject, which expects 0, lands; the stream's
// acknowledgement names a validation record that expects 0 stored after it, as the writer of a
// race write stored over a message its server's check could not read hears its own. The scan of
// the pass subject finds the writer's real record before it, so the writer takes the record it
// was told of as a race write: it stores no record naming it, reads the subject's last message
// again and stores a second validation record expecting that race write, which its pass record
// names.
func TestAValidationRecordExpectingNothingOverAnotherMessageIsARaceWriteItsWriterValidatesAgain(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	var raced atomic.Uint64
	acks := proxy.RewriteAnswers(native.AuthorityPassSubject, listenerwire.CatchupAuthorityValidationHeader, func(answer testnats.Answer) testnats.Answer {
		if raced.Load() != 0 {
			return answer
		}
		var ack map[string]json.RawMessage
		if err := json.Unmarshal(answer.Data, &ack); err != nil {
			t.Errorf("decode the validation record's acknowledgement %q: %v", answer.Data, err)
			return answer
		}
		stored, err := w.writer.PublishMsg(testnats.Context(t), expecting(native.AuthorityPassSubject, 0))
		if err != nil {
			t.Errorf("store a validation record expecting nothing on the pass subject: %v", err)
			return answer
		}
		ack["seq"] = json.RawMessage(strconv.FormatUint(stored.Sequence, 10))
		data, err := json.Marshal(ack)
		if err != nil {
			t.Errorf("encode the acknowledgement: %v", err)
			return answer
		}
		raced.Store(stored.Sequence)
		return testnats.Answer{Header: answer.Header, Data: data}
	})
	scans := scansOf(proxy, native.AuthorityPassSubject)
	after := w.lastSeq(t)
	pass(t, a)
	acks.Release()
	race := raced.Load()
	var onPass []authorityRecord
	for _, rec := range w.authorityRecords(t, after) {
		if rec.msg.Subject == native.AuthorityPassSubject {
			onPass = append(onPass, rec)
		}
	}
	if len(onPass) != 4 || !onPass[0].validation || onPass[0].names != 0 || onPass[1].msg.Sequence != race ||
		!onPass[2].validation || onPass[2].names != race || onPass[3].pass == nil || onPass[3].names != onPass[2].msg.Sequence {
		t.Fatalf("the pass subject holds %+v; want the writer's validation record expecting nothing, the race write at %d, "+
			"a second validation record expecting it, and the pass record naming that one", onPass, race)
	}
	if n := len(scans.Answers()); n == 0 {
		t.Errorf("the writer never scanned the pass subject for its record expecting nothing")
	}
}

// The writer's first validation record on acme.pub expects 0, and every read of acme.pub's next
// message answers no message, as a leader that meets a record it cannot load does: the check's
// scan is not complete three times in a row and answers store.ErrClaimUnavailable, counted once on
// the unreadable series of ENVOY_NOTIFICATIONS under writer fanout. The pass stores nothing past
// that validation record, the owner goes on, and once the reads are answered the next pass stores.
func TestAValidationRecordExpectingNothingWhoseScanFallsShortStoresNothingOverIt(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	cfg, registry := guarded(0, holderA)
	conn, _, proxy := w.fanout(t, 0)
	owner, err := store.Acquire(ctx, conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition 0: %v", err)
	}
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	pub := native.AuthorityRecordPrefix + "acme.pub"
	unanswered := unreadableNext(t, proxy, pub)
	after := w.lastSeq(t)
	err = a.Pass(ctx)
	unanswered.Release()
	if !errors.Is(err, store.ErrClaimUnavailable) || owner.Err() != nil {
		t.Fatalf("a pass whose record expecting nothing cannot be checked = %v, owner's stop %v; want store.ErrClaimUnavailable and no stop", err, owner.Err())
	}
	if records := w.authorityRecords(t, after); len(records) != 2 || !takeoverValidation(records[0]) || !records[1].validation || records[1].msg.Subject != pub || records[1].names != 0 {
		t.Fatalf("the unavailable pass stored %+v, want its takeover's validation record on the pass subject and then only its validation record on acme.pub, expecting nothing", records)
	}
	if count, _ := guardSeries(t, registry, bus.Stream); count != 1 {
		t.Fatalf("the unreadable series of %s under writer %s is %d, want 1", bus.Stream, guardWriter, count)
	}
	pass(t, a)
}

// takeoverValidation reports whether rec is the validation record a takeover stores on the pass
// subject before its term's first pass.
func takeoverValidation(rec authorityRecord) bool {
	return rec.validation && rec.msg.Subject == native.AuthorityPassSubject
}

// A scan lets messages age out at its front. On a stream whose age is 8 s, the pass subject holds
// W, a pass record, and, half an age later, a validation record X that expects 0, stored over W,
// and a pass record naming X; the core holds a source at W for a pass. The rig's proxy holds the
// reading after the read's scan of the pass subject until W has aged out: that reading no longer
// counts W, and the read by sequence that finds the front answers no message for W, so the front
// is X and the scan is complete as it stands. The read takes X as a race write over W, from that
// one scan; a scan that counted W against the reading would fall short and read again.
func TestAScanWhoseFrontAgesOutCompletes(t *testing.T) {
	const age = 8 * time.Second
	w := startWorldOf(t, fanouttest.Options{NotificationsAge: age})
	ctx := testnats.Context(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	front := w.passRecord(t, 0)
	stored, err := w.ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, front)
	if err != nil {
		t.Fatalf("read W at %d: %v", front, err)
	}
	// X lands half an age after W, so it is still stored, with the pass record that names it, for
	// half an age once W has aged out.
	time.Sleep(time.Until(stored.Time.Add(age / 2)))
	race := w.publishMsg(t, expecting(native.AuthorityPassSubject, 0))
	w.passRecord(t, race)
	pending := passPending(w.streamID(t, bus.Stream), front)
	scans := scansOf(proxy, native.AuthorityPassSubject)
	reading := proxy.Withhold(fanouttest.StreamInfo(bus.Stream), filterOf(native.AuthorityPassSubject))
	type answer struct {
		read protocol.Read
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		got, err := owner.ReadPass(ctx, pending)
		done <- answer{got, err}
	}()
	testwait.Receive(t, "the reading after the scan of the pass subject", reading.Held())
	testwait.Until(t, "W to age out", func() (string, bool) {
		_, err := w.ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, front)
		return fmt.Sprint(err), errors.Is(err, bus.ErrNoMessage)
	})
	reading.Release()
	got := testwait.Receive(t, "the read of the pass", done)
	requireRaceWrite(t, "the read of the pass whose scan's front aged out", got.read, got.err, race, front)
	if n := len(scans.Answers()); n != 1 {
		t.Fatalf("the read scanned the pass subject %d times, want once", n)
	}
}

// A scan that skips a message above its front is not complete. The pass subject holds F and Y,
// pass records, then a validation record X that expects 0, stored over Y, and a pass record naming
// X; the core holds a source between Y and X for a pass. The rig's proxy answers the scan's read of
// the next message after F with X once, as a leader whose load of Y failed passes over it: that
// scan reads F, X and the pass record, one short of the reading's count from its front F, so the
// read scans again, finds Y, and takes X as a race write over Y. A read that took the first scan
// would go on from F and hide Y.
func TestAScanThatSkipsAMessageAboveTheFrontIsIncomplete(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	front := w.passRecord(t, 0)
	skipped := w.passRecord(t, front)
	after := w.source(t, 1)
	race := w.publishMsg(t, expecting(native.AuthorityPassSubject, 0))
	w.passRecord(t, race)
	pastY, err := w.ops.Conn(bus.Stream).RequestWithContext(ctx, fanouttest.MessageGet(bus.Stream), []byte(fanouttest.NextRead(skipped+1, native.AuthorityPassSubject)))
	if err != nil {
		t.Fatalf("read the pass subject's next message after Y: %v", err)
	}
	var skips atomic.Int32
	skip := proxy.RewriteAnswers(fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(front+1, native.AuthorityPassSubject), func(answer testnats.Answer) testnats.Answer {
		if skips.Add(1) > 1 {
			return answer
		}
		return testnats.Answer{Data: pastY.Data}
	})
	defer skip.Release()
	scans := scansOf(proxy, native.AuthorityPassSubject)
	got, err := owner.ReadPass(ctx, passPending(w.streamID(t, bus.Stream), after))
	requireRaceWrite(t, "the read of the pass whose first scan skipped Y", got, err, race, skipped)
	if n := len(scans.Answers()); n != 2 {
		t.Fatalf("the read scanned the pass subject %d times, want twice: the scan that skipped Y and the one that read it", n)
	}
}

// A no-message answer to the read by sequence that finds a scan's front may be a load error, not
// an age-out. The pass subject holds Y, a pass record, then a validation record X that expects 0,
// stored over Y, and a pass record naming X; the core holds a source between Y and X for a pass.
// The rig's proxy answers the first read of Y by sequence no message, JetStream's 10037, as a
// leader whose load of Y failed does: the front moves past Y, one short of the reading's count, so
// the read scans again, finds the front at Y, and takes X as a race write over Y.
func TestAFrontReadThatMeetsALoadErrorReadsAgain(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	front := w.passRecord(t, 0)
	after := w.source(t, 1)
	race := w.publishMsg(t, expecting(native.AuthorityPassSubject, 0))
	w.passRecord(t, race)
	loadError := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), fanouttest.SeqRead(front), 1)
	scans := scansOf(proxy, native.AuthorityPassSubject)
	got, err := owner.ReadPass(testnats.Context(t), passPending(w.streamID(t, bus.Stream), after))
	fanouttest.RequireReplaced(t, "the no-message answer to the read of the front", loadError)
	requireRaceWrite(t, "the read of the pass whose front read met a load error", got, err, race, front)
	if n := len(scans.Answers()); n != 2 {
		t.Fatalf("the read scanned the pass subject %d times, want twice: the scan whose front read failed and the one after it", n)
	}
}

// claimRead is a read of a pass whose walk meets one validation record on the pass subject, with
// the scans of the pass subject and the readings of the stream filtered to it that the read made.
type claimRead struct {
	read            protocol.Read
	err             error
	scans, readings int
}

// readOverValidation is, on a world whose streams options set, partition 0's owner's read of a
// pass the core holds a source for, stored before a validation record on the pass subject and the
// pass record naming it. The record expects the pass record stored before the source where
// expectsMessage, and otherwise 0, as the pass subject's first message.
func readOverValidation(t *testing.T, options fanouttest.Options, expectsMessage bool) claimRead {
	t.Helper()
	w := startWorldOf(t, options)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	var expected uint64
	if expectsMessage {
		expected = w.passRecord(t, 0)
	}
	after := w.source(t, 1)
	validation := w.publishMsg(t, expecting(native.AuthorityPassSubject, expected))
	w.passRecord(t, validation)
	scans, readings := scansOf(proxy, native.AuthorityPassSubject), readingsOf(proxy, native.AuthorityPassSubject)
	got, err := owner.ReadPass(testnats.Context(t), passPending(w.streamID(t, bus.Stream), after))
	return claimRead{read: got, err: err, scans: len(scans.Answers()), readings: len(readings.Answers())}
}

// A scan's front proves a subject whole only where a message leaves it by age alone: on a stream
// that allows deletes, a read whose walk meets a validation record that expects 0 answers
// store.ErrClaimUnavailable, though the record is its subject's first message.
func TestAReadingWhoseSettingsAllowDeletesAnswersUnavailable(t *testing.T) {
	if got := readOverValidation(t, fanouttest.Options{NotificationsAllowDeletes: true}, false); !errors.Is(got.err, store.ErrClaimUnavailable) {
		t.Fatalf("a read over a validation record expecting nothing on a stream that allows deletes = %v, want store.ErrClaimUnavailable", got.err)
	}
}

// As TestAReadingWhoseSettingsAllowDeletesAnswersUnavailable, on a stream that allows a per-message
// TTL (Nats-TTL).
func TestAReadingWhoseSettingsAllowPerMessageTTLsAnswersUnavailable(t *testing.T) {
	if got := readOverValidation(t, fanouttest.Options{NotificationsAllowMsgTTL: true}, false); !errors.Is(got.err, store.ErrClaimUnavailable) {
		t.Fatalf("a read over a validation record expecting nothing on a stream that allows per-message TTLs = %v, want store.ErrClaimUnavailable", got.err)
	}
}

// On a stream that denies deletes, purges and per-message TTLs, a validation record that expects a
// message stands as stored: the read takes its claim from one reading of the stream filtered to
// its subject, and scans nothing.
func TestAValidationRecordExpectingANonZeroSequenceMakesNoScan(t *testing.T) {
	if got := readOverValidation(t, fanouttest.Options{}, true); got.err != nil || len(got.read.RaceWrites) != 0 || got.scans != 0 || got.readings != 1 {
		t.Fatalf("a read over a validation record expecting a message = race writes %v, %v after %d scans and %d readings; want its claim taken, after no scan and one reading",
			got.read.RaceWrites, got.err, got.scans, got.readings)
	}
}

// Where a message can leave a subject other than by age, the server can take an older message for
// the subject's last with no error, so a validation record that expects a message does not stand as
// stored: on a stream that allows deletes, a read whose walk meets one reads the stream filtered to
// its subject and answers store.ErrClaimUnavailable.
func TestARecordExpectingANonZeroSequenceOnAStreamThatAllowsDeletesIsChecked(t *testing.T) {
	if got := readOverValidation(t, fanouttest.Options{NotificationsAllowDeletes: true}, true); !errors.Is(got.err, store.ErrClaimUnavailable) || got.readings != 1 {
		t.Fatalf("a read over a validation record expecting a message on a stream that allows deletes = %v after %d readings, want store.ErrClaimUnavailable after one",
			got.err, got.readings)
	}
}

// A takeover of partition 0 on a stream that lets a message leave a subject other than by age
// takes no claim of its validation record. The pass subject holds an earlier term's pass record,
// which the takeover's validation record there expects, and the check answers
// store.ErrClaimUnavailable, though a scan of this sound subject would come out complete: a
// delete, a purge or a per-message TTL can take a message other than by age, which no scan tells
// from one never stored. The pass stores nothing past that validation record, in
// ENVOY_NOTIFICATIONS or as its copy in ENVOY_CONTROL, whose pass subject ends with the takeover's
// validation record there, and the owner goes on.
func TestATakeoverOnAStreamThatLetsAMessageLeaveElsewhereStoresNothingPastItsValidationRecord(t *testing.T) {
	for _, row := range []struct {
		name    string
		options fanouttest.Options
	}{
		{"deletes allowed", fanouttest.Options{NotificationsAllowDeletes: true}},
		{"purges allowed", fanouttest.Options{NotificationsAllowPurges: true}},
		{"per-message TTLs allowed", fanouttest.Options{NotificationsAllowMsgTTL: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorldOf(t, row.options)
			earlier := w.passRecord(t, 0)
			owner, _, _ := w.acquire(t, 0, config(0, holderA))
			cipher := startCipher(t, "P01")
			writer := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
			after := w.lastSeq(t)
			if err := writer.Pass(testnats.Context(t)); !errors.Is(err, store.ErrClaimUnavailable) || owner.Err() != nil {
				t.Fatalf("the takeover's pass = %v, owner's stop %v; want store.ErrClaimUnavailable and no stop", err, owner.Err())
			}
			if records := w.authorityRecords(t, after); len(records) != 1 || !takeoverValidation(records[0]) || records[0].names != earlier {
				t.Fatalf("the takeover's pass stored %+v, want only its validation record on the pass subject, naming the earlier pass record at %d", records, earlier)
			}
			last := fanouttest.LastOn(t, w.ops.Leader(topology.ControlStream), topology.ControlStream, store.ControlPassSubject)
			proof, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](last.Sequence, last.Header[listenerwire.CatchupAuthorityValidationHeader], last.Data)
			if err != nil || !proof.Validation || proof.Names != 0 {
				t.Fatalf("ENVOY_CONTROL's pass subject ends with %+v (%v), want the takeover's validation record there, expecting nothing, and no copy", proof, err)
			}
		})
	}
}

// A replica checks each validation record once: its owners share their checks
// (store.Config.ValidationClaims). The pass subject holds Y, a pass record, then a validation
// record X that expects 0, stored over Y, and a pass record naming X. Partition 1's owner's read
// of a pass the core holds a source between Y and X for scans the pass subject once and takes X as
// a race write over Y; partition 0's owner's read of the same pass, in the same replica, takes the
// same with no scan.
func TestASecondReadOfAValidationRecordMakesNoSecondScan(t *testing.T) {
	w := startWorld(t)
	partitions := []uint32{1, 0}
	owners, proxies := w.replica(t, holderA, partitions...)
	front := w.passRecord(t, 0)
	after := w.source(t, 1)
	race := w.publishMsg(t, expecting(native.AuthorityPassSubject, 0))
	w.passRecord(t, race)
	pending := passPending(w.streamID(t, bus.Stream), after)
	scans := []*testnats.RecordedAnswers{scansOf(proxies[0], native.AuthorityPassSubject), scansOf(proxies[1], native.AuthorityPassSubject)}
	for i, owner := range owners {
		got, err := owner.ReadPass(testnats.Context(t), pending)
		requireRaceWrite(t, fmt.Sprintf("partition %d's read of the pass", partitions[i]), got, err, race, front)
		if n := len(scans[i].Answers()); n != 1-i {
			t.Fatalf("partition %d's read scanned the pass subject %d times, want %d", partitions[i], n, 1-i)
		}
	}
}

// A check is kept under the stream identity it read. The pass subject holds a validation record X
// that expects 0, its first message, and a pass record naming X: the owner's first read of a pass
// the core holds a source before X for scans the pass subject, and its second makes no scan.
// ENVOY_NOTIFICATIONS is then made again under a new identity (bus.StreamIDMetadataKey), holding
// the same messages at the same sequences: the next read scans X again, and the one after it makes
// no scan.
func TestANewStreamIdentityScansTheValidationRecordAgain(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	scans := scansOf(proxy, native.AuthorityPassSubject)
	after := w.lastSeq(t)
	layout := func() uint64 {
		validation := w.publishMsg(t, expecting(native.AuthorityPassSubject, 0))
		w.passRecord(t, validation)
		return validation
	}
	reads := func(identity string, want int) {
		t.Helper()
		for range 2 {
			got, err := owner.ReadPass(testnats.Context(t), passPending(identity, after))
			if err != nil || len(got.RaceWrites) != 0 {
				t.Fatalf("a read of the pass under %s = race writes %v, %v; want the claim held", identity, got.RaceWrites, err)
			}
			if n := len(scans.Answers()); n != want {
				t.Fatalf("after a read of the pass under %s, the owner scanned the pass subject %d times, want %d", identity, n, want)
			}
		}
	}
	x := layout()
	reads(w.streamID(t, bus.Stream), 1)
	w.recreateAs(t, bus.Stream, "notifications-made-again")
	for w.lastSeq(t) < after {
		w.source(t, 1)
	}
	if again := layout(); again != x {
		t.Fatalf("the validation record of the stream made again is at %d, want %d", again, x)
	}
	reads(w.streamID(t, bus.Stream), 2)
}

// A read that needs a validation record's claim while the replica's check of it is under way
// answers store.ErrClaimUnavailable and makes no scan of its own. The pass subject holds a
// validation record that expects 0, its first message, and a pass record naming it. The rig's
// proxy holds the first read of the scan that partition 1's owner's read of a pass makes; partition
// 0's owner's read of the same pass, in the same replica, answers unavailable, and once the held
// read goes on, partition 1's read takes the claim.
func TestAReadThatNeedsAClaimWhoseScanIsRunningAnswersUnavailable(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	owners, proxies := w.replica(t, holderA, 1, 0)
	after := w.lastSeq(t)
	validation := w.publishMsg(t, expecting(native.AuthorityPassSubject, 0))
	w.passRecord(t, validation)
	pending := passPending(w.streamID(t, bus.Stream), after)
	scan := proxies[0].Withhold(fanouttest.MessageGet(bus.Stream), fanouttest.NextRead(0, native.AuthorityPassSubject))
	done := make(chan error, 1)
	go func() {
		_, err := owners[0].ReadPass(ctx, pending)
		done <- err
	}()
	testwait.Receive(t, "partition 1's scan of the pass subject", scan.Held())
	scans := scansOf(proxies[1], native.AuthorityPassSubject)
	if _, err := owners[1].ReadPass(ctx, pending); !errors.Is(err, store.ErrClaimUnavailable) || len(scans.Answers()) != 0 {
		t.Fatalf("partition 0's read while partition 1's check is under way = %v after %d scans, want store.ErrClaimUnavailable after none", err, len(scans.Answers()))
	}
	scan.Release()
	if err := testwait.Receive(t, "partition 1's read of the pass", done); err != nil {
		t.Fatalf("partition 1's read of the pass once its scan went on: %v", err)
	}
}
