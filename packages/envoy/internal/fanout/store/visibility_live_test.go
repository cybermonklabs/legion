//go:build natslive

// Partition 0's authority writer's visibility lines against a stand-in of Dispatch's membership
// answer as it gives visibility, closing and visibility_revision (membership), and Cipher's real
// handler served in process (startCipher); each pass record is read back at ENVOY_NOTIFICATIONS'
// leader through catch-up's decoder (listenerwire.DecodeCatchupChained).

package store_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type membership struct {
	url string

	mu      sync.Mutex
	records map[string]membershipRecord
	failing map[string]bool
}

type membershipRecord struct {
	visibility string
	closing    bool
	revision   uint64
}

func startMembership(t *testing.T) *membership {
	t.Helper()
	m := &membership{records: map[string]membershipRecord{}, failing: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects/{key}/membership", m.serve)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	m.url = server.URL
	return m
}

// set makes project's answer visibility, closing and revision from the next read on, and ends its
// failure.
func (m *membership) set(project, visibility string, closing bool, revision uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[project] = membershipRecord{visibility: visibility, closing: closing, revision: revision}
	delete(m.failing, project)
}

// fail makes project's reads answer 503 from the next read on.
func (m *membership) fail(project string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failing[project] = true
}

func (m *membership) serve(w http.ResponseWriter, req *http.Request) {
	project := req.PathValue("key")
	m.mu.Lock()
	record, held := m.records[project]
	failing := m.failing[project]
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case req.Header.Get("Authorization") != "Bearer "+fanouttest.ProjectRecordsToken:
		w.WriteHeader(http.StatusUnauthorized)
		return
	case failing:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	case !held:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"project": project, "visibility": record.visibility, "closing": record.closing, "visibility_revision": record.revision,
		"owner": "owner@example.com", "person": "", "member_kind": "none", "visible": record.visibility == "public",
		"holder": false, "slack_channels": []string{}, "slack_channels_changed_at": nil,
	})
}

// writer is owner's authority writer of projects, reading c and each project's visibility from m
// as fan-out's own Dispatch account, with cfg's other fields.
func (m *membership) writer(t *testing.T, owner *store.Owner, c *cipherRig, cfg store.AuthorityConfig, projects ...string) *store.AuthorityWriter {
	t.Helper()
	cfg.Visibility = store.NewDispatchVisibility(m.url, staticAccount(fanouttest.ProjectRecordsToken), nil)
	return authorityWriter(t, owner, c, cfg, projects...)
}

// visibilityPass runs one pass of a, which must store its pass record, and answers that record's
// sequence and its lines by project, as ENVOY_NOTIFICATIONS' leader holds them and catch-up's
// decoder takes them.
func (w *world) visibilityPass(t *testing.T, what string, a *store.AuthorityWriter) (uint64, map[string]listenerwire.CatchupPassProject) {
	t.Helper()
	after := w.lastSeq(t)
	if err := a.Pass(testnats.Context(t)); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	records := w.authorityRecords(t, after)
	if len(records) == 0 || records[len(records)-1].pass == nil {
		t.Fatalf("%s: the records are %+v, want a pass record last", what, records)
	}
	last := records[len(records)-1]
	lines := map[string]listenerwire.CatchupPassProject{}
	for _, line := range last.pass.Projects {
		lines[line.Project] = line
	}
	return last.msg.Sequence, lines
}

// visibilityOf is line's visibility, its revision and the revision every partition applies as a
// test compares them: "private at 5", "private at 5, applied 3", or "none" for a line that names
// none of the three.
func visibilityOf(line listenerwire.CatchupPassProject) string {
	out := "none"
	if line.Visibility != native.ProjectVisibilityUnknown || line.VisibilityRevision != nil {
		out = string(line.Visibility) + " at "
		if line.VisibilityRevision != nil {
			out += fmt.Sprint(*line.VisibilityRevision)
		}
	}
	if line.FanoutAppliedRevision != nil {
		out += fmt.Sprintf(", applied %d", *line.FanoutAppliedRevision)
	}
	return out
}

// requireVisibility fails the test unless project's line among lines names want (visibilityOf).
func requireVisibility(t *testing.T, what string, lines map[string]listenerwire.CatchupPassProject, project, want string) {
	t.Helper()
	line, ok := lines[project]
	if !ok {
		t.Fatalf("%s: the pass record has no line of %s", what, project)
	}
	if got := visibilityOf(line); got != want {
		t.Errorf("%s: %s's line names %s, want %s", what, project, got, want)
	}
}

// (case 1) A project Dispatch answers closing, its visibility kept public while its switch to
// private closes, is written private at its revision: F1's line names private at 7. A GitHub event
// of F1's repository, decided by the protocol core from the stored records, which takes F1's
// visibility from that line, is copied to the context whose token lists F1, and to no context
// whose token does not list it: a public scope's.
func TestAClosingProjectIsWrittenPrivateAtItsRevisionAndCopiesNothingToAnUnlistedContext(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	cipher := startCipher(t, "F1")
	cipher.dispatch.answer("F1", "acme/f1")
	m := startMembership(t)
	m.set("F1", "public", true, 7)
	a := m.writer(t, owner, cipher, store.AuthorityConfig{}, "F1")

	topic := contracts.GithubRepositoryPrefix("acme", "f1") + ".>"
	sidUnlisted, sidListed, ctxUnlisted, ctxListed := sid(0), sid(1), ctxN(1), ctxN(2)
	unlisted, listed := registrationOf(topic), registrationOf(topic)
	unlisted.Scope = &protocol.Scope{Scope: native.ProjectScopePublic}
	listed.Scope = &protocol.Scope{Scope: native.ProjectScopePerson, Projects: []string{"F1"}}
	stored := []protocol.Source{w.contextRecord(t, sidUnlisted, ctxUnlisted, unlisted), w.contextRecord(t, sidListed, ctxListed, listed)}

	after := w.lastSeq(t)
	_, lines := w.visibilityPass(t, "the pass while F1's switch to private closes", a)
	requireVisibility(t, "the pass while F1's switch to private closes", lines, "F1", "private at 7")
	for _, rec := range w.authorityRecords(t, after) {
		stored = append(stored, w.storedSource(t, rec.msg.Sequence))
	}

	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: 1, ScopePermits: native.ScopePermits}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	for _, src := range stored {
		if result, err := core.Step(src); err != nil || result.Pending != nil || result.Unreadable != nil {
			t.Fatalf("Step(%d %s): %+v, %v", src.Seq, src.Subject, result, err)
		}
	}
	subject := contracts.GithubSubject("acme", "f1", "pr")
	src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/f1"))}))
	result, err := core.Step(src)
	if err != nil || result.Pending != nil {
		t.Fatalf("Step(F1's GitHub event): %+v, %v", result, err)
	}
	var copied []string
	for _, write := range result.Writes {
		if write.Kind == protocol.WriteCopy {
			copied = append(copied, write.Session)
			storeOne(t, cw, write, src)
		}
	}
	if !slices.Equal(copied, []string{sidListed}) {
		t.Errorf("F1's GitHub event is copied to %v, want the context whose token lists F1 alone, %s", copied, sidListed)
	}
	if got := w.messagesOn(t, native.MailboxStream, mailboxOf(t, sidUnlisted, ctxUnlisted)); len(got) != 0 {
		t.Errorf("the mailbox of the context whose token does not list F1 holds %d messages, want none", len(got))
	}
}

// appliedOf is each line's revision every partition applies, in the order of lines, as a test
// compares them: the revision, or "absent".
func appliedOf(lines ...listenerwire.CatchupPassProject) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = "absent"
		if line.FanoutAppliedRevision != nil {
			out[i] = fmt.Sprint(*line.FanoutAppliedRevision)
		}
	}
	return out
}

// (case 2) Each line's fanout_applied_revision is absent until every partition's committed
// checkpoint, read at envoy_fanout's leader, is at or above a pass record that names F1 at its
// revision, then names that revision, and never falls across the pass records of the stream's
// identity. F1 is private at 5 in pass 1. Partition 0's checkpoint passes pass 1 while partition
// 1's owner holds its own behind it: pass 2 names no applied revision. Once partition 1's checkpoint
// passes pass 1, pass 3 names 5. Dispatch raises F1 to 7: pass 4 names private at 7 and still
// applies 5, the checkpoints being where they were, and once both pass pass 4, pass 5 names 7. A
// new owner of partition 0, whose first pass 6 finds both checkpoints behind pass 5, still names
// 7, the value of the pass record before it.
func TestTheAppliedRevisionWaitsForEveryPartitionAndNeverFalls(t *testing.T) {
	w := startWorld(t)
	owner0, _, _ := w.acquire(t, 0, config(0, holderA))
	owner1, _, _ := w.acquire(t, 1, config(1, holderA))
	cipher := startCipher(t, "F1")
	cipher.dispatch.answer("F1", "acme/f1")
	m := startMembership(t)
	m.set("F1", "private", false, 5)
	a := m.writer(t, owner0, cipher, store.AuthorityConfig{Partitions: 2}, "F1")
	before := w.source(t, 1)
	w.advanceTo(t, owner0, nil, before)
	w.advanceTo(t, owner1, nil, before)

	var lines []listenerwire.CatchupPassProject
	passed := func(what string, writer *store.AuthorityWriter, want string) uint64 {
		t.Helper()
		seq, got := w.visibilityPass(t, what, writer)
		requireVisibility(t, what, got, "F1", want)
		lines = append(lines, got["F1"])
		return seq
	}
	first := passed("pass 1", a, "private at 5")
	w.advanceTo(t, owner0, nil, first)
	passed("pass 2, partition 1's checkpoint held behind pass 1", a, "private at 5")
	w.advanceTo(t, owner1, nil, first)
	passed("pass 3, both checkpoints at pass 1", a, "private at 5, applied 5")
	m.set("F1", "private", false, 7)
	fourth := passed("pass 4, F1 raised to 7", a, "private at 7, applied 5")
	w.advanceTo(t, owner0, nil, fourth)
	w.advanceTo(t, owner1, nil, fourth)
	passed("pass 5, both checkpoints at pass 4", a, "private at 7, applied 7")

	next, _, _ := w.acquire(t, 2, config(0, holderB))
	b := m.writer(t, next, cipher, store.AuthorityConfig{Partitions: 2}, "F1")
	passed("pass 6, the new owner's first", b, "private at 7, applied 7")

	got := appliedOf(lines...)
	if want := []string{"absent", "absent", "5", "5", "7", "7"}; !slices.Equal(got, want) {
		t.Errorf("F1's applied revisions across the passes are %v, want %v", got, want)
	}
}

// A line names fanout_applied_revision r only once every partition has decided a source after the
// first pass record that names r by that record's line, and committed a checkpoint past it. Each
// partition's core decides from the stored records, with each project's visibility from the pass
// lines alone, and has one context that lists F1 and one whose public scope lists G1 alone, each
// following F1's issue topic. Pass 1 names F1 public at 4, and each partition copies the topic's
// next source to both contexts and commits past it. Dispatch makes F1 private at 5, which pass 2
// names, applying 4. Partition 0 decides the topic's next source by that line, copying it to its
// listed context alone, and commits past it. Partition 1 decides it the same way, but the rig's
// proxy holds its copy, so its checkpoint stays behind pass 2: pass 3 still applies 4, and neither
// of partition 1's mailboxes holds a copy of that source. Once the proxy lets the copy through and
// partition 1 commits past the source, pass 4 applies 5, and partition 1's public context still
// holds no copy of it. TestTheAppliedRevisionWaitsForEveryPartitionAndNeverFalls moves each
// checkpoint itself and decides no source, so it shows the writer's rule and not this premise.
func TestAConfirmationNamesARevisionOnlyAfterEveryPartitionDecidedASourceByALineAtOrAboveIt(t *testing.T) {
	const partitions = 2
	const topic, subject = "notifications.dispatch.>", "notifications.dispatch.issue.F1.F1-1.updated"
	w := startWorld(t)
	type partitionRig struct {
		owner *store.Owner
		proxy *testnats.Proxy
		core  *protocol.Partition
		cw    *store.CopyWriter
		sid   string
	}
	sessionOf := func(partition uint32) string {
		for n := range uint32(10000) {
			if candidate := sid(n); native.FanoutPartition(candidate, partitions) == partition {
				return candidate
			}
		}
		t.Fatalf("no fixture session belongs to partition %d", partition)
		return ""
	}
	rigs := make([]partitionRig, partitions)
	for p := range uint32(partitions) {
		owner, _, proxy := w.acquire(t, int(p), config(p, holderA))
		core, err := protocol.New(protocol.Config{Partition: p, Partitions: partitions, ScopePermits: native.ScopePermits}, protocol.State{})
		if err != nil {
			t.Fatalf("protocol.New(partition %d): %v", p, err)
		}
		rigs[p] = partitionRig{owner: owner, proxy: proxy, core: core, cw: writerOf(t, owner, 0), sid: sessionOf(p)}
	}
	cipher := startCipher(t, "F1")
	cipher.dispatch.answer("F1", "acme/f1")
	m := startMembership(t)
	m.set("F1", "public", false, 4)
	a := m.writer(t, rigs[0].owner, cipher, store.AuthorityConfig{Partitions: partitions}, "F1")

	listedCtx, publicCtx := ctxN(1), ctxN(2)
	var first []protocol.Source
	for _, r := range rigs {
		listed, public := registrationOf(topic), registrationOf(topic)
		listed.Scope = &protocol.Scope{Scope: native.ProjectScopePerson, Projects: []string{"F1"}}
		public.Scope = &protocol.Scope{Scope: native.ProjectScopePublic, Projects: []string{"G1"}}
		first = append(first, w.contextRecord(t, r.sid, listedCtx, listed), w.contextRecord(t, r.sid, publicCtx, public))
	}
	pass := func(what, want string) []protocol.Source {
		t.Helper()
		after := w.lastSeq(t)
		_, lines := w.visibilityPass(t, what, a)
		requireVisibility(t, what, lines, "F1", want)
		var records []protocol.Source
		for _, rec := range w.authorityRecords(t, after) {
			records = append(records, w.storedSource(t, rec.msg.Sequence))
		}
		return records
	}
	topicSource := func() protocol.Source {
		t.Helper()
		return w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"F1's issue"}`)}))
	}
	type owed struct {
		write protocol.Write
		src   protocol.Source
	}
	decide := func(r partitionRig, sources []protocol.Source) []owed {
		t.Helper()
		var copies []owed
		for _, src := range sources {
			for _, write := range mailboxWrites(t, r.core, src) {
				if write.Kind == protocol.WriteCopy {
					copies = append(copies, owed{write: write, src: src})
				}
			}
		}
		return copies
	}
	requireCopies := func(what string, r partitionRig, listed, public []uint64) {
		t.Helper()
		for _, c := range []struct {
			name, ctx string
			want      []uint64
		}{{"listed", listedCtx, listed}, {"public", publicCtx, public}} {
			if got := w.copiedSources(t, &fanouttest.HeadContext{SID: r.sid, Ctx: c.ctx}); !slices.Equal(got, c.want) {
				t.Errorf("%s: %s's %s context holds copies of the sources %v, want %v", what, r.sid, c.name, got, c.want)
			}
		}
	}

	first = append(first, pass("pass 1, F1 public at 4", "public at 4")...)
	publicSource := topicSource()
	first = append(first, publicSource)
	for p, r := range rigs {
		for _, o := range decide(r, first) {
			storeOne(t, r.cw, o.write, o.src)
		}
		w.advanceTo(t, r.owner, r.cw, publicSource.Seq)
		requireCopies(fmt.Sprintf("partition %d, the source after pass 1", p), r, []uint64{publicSource.Seq}, []uint64{publicSource.Seq})
	}

	m.set("F1", "private", false, 5)
	second := pass("pass 2, F1 private at 5", "private at 5, applied 4")
	privateSource := topicSource()
	second = append(second, privateSource)
	for _, o := range decide(rigs[0], second) {
		storeOne(t, rigs[0].cw, o.write, o.src)
	}
	w.advanceTo(t, rigs[0].owner, rigs[0].cw, privateSource.Seq)
	requireCopies("partition 0, the source after pass 2", rigs[0], []uint64{publicSource.Seq, privateSource.Seq}, []uint64{publicSource.Seq})

	held := rigs[1]
	hold := held.proxy.Withhold(mailboxOf(t, held.sid, listedCtx), "")
	t.Cleanup(hold.Release)
	copies := decide(held, second)
	if len(copies) != 1 || copies[0].write.Context != listedCtx || copies[0].src.Seq != privateSource.Seq {
		t.Fatalf("partition 1 owes the copies %+v after pass 2, want one copy of the source at %d to its listed context", copies, privateSource.Seq)
	}
	stored := make(chan error, 1)
	go func() {
		_, err := held.cw.Store(testnats.Context(t), copies[0].write, copies[0].src)
		stored <- err
	}()
	testwait.Receive(t, "partition 1's copy of the source after pass 2 to reach the proxy", hold.Held())
	pass("pass 3, partition 1's copy held", "private at 5, applied 4")
	requireCopies("partition 1, its copy held", held, []uint64{publicSource.Seq}, []uint64{publicSource.Seq})

	hold.Release()
	if err := testwait.Receive(t, "partition 1's held copy to be stored", stored); err != nil {
		t.Fatalf("store partition 1's copy of the source at %d: %v", privateSource.Seq, err)
	}
	w.advanceTo(t, held.owner, held.cw, privateSource.Seq)
	pass("pass 4, both partitions past pass 2", "private at 5, applied 5")
	requireCopies("partition 1, past the source after pass 2", held, []uint64{publicSource.Seq, privateSource.Seq}, []uint64{publicSource.Seq})
}

// (case 3) Where the writer's last line for a project is public and Dispatch answers it private or
// closing at a lower revision, the writer writes the line with no visibility, no revision and no
// applied revision, in that pass and each later one, until Dispatch answers at or above the line's
// revision; any other lower answer keeps the last line. Pass 1 writes G1 and G2 public at 10, H1
// private at 10 and L1 public at 3, and partition 0's checkpoint passes it, so each revision is
// applied. Dispatch then answers G1 private at 8, G2 closing at 8, H1 public at 8, and fails L1's
// read: passes 2 and 3 empty G1's and G2's lines, keep H1 private at 10, applying 10, and name
// nothing for L1, each line as catch-up's decoder takes it. Once Dispatch answers G1 private at 10,
// G2 closing at 12 and L1 public at 3 again, pass 4 writes G1 private at 10 and G2 private at 12,
// each applying 10, and L1 public at 3, applying 3.
func TestALowerPrivateAnswerEmptiesAPublicLineUntilTheRevisionReturns(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	projects := []string{"G1", "G2", "H1", "L1"}
	cipher := startCipher(t, projects...)
	for _, project := range projects {
		cipher.dispatch.answer(project, "acme/"+strings.ToLower(project))
	}
	m := startMembership(t)
	m.set("G1", "public", false, 10)
	m.set("G2", "public", false, 10)
	m.set("H1", "private", false, 10)
	m.set("L1", "public", false, 3)
	a := m.writer(t, owner, cipher, store.AuthorityConfig{Partitions: 1}, projects...)

	first, lines := w.visibilityPass(t, "pass 1", a)
	for project, want := range map[string]string{"G1": "public at 10", "G2": "public at 10", "H1": "private at 10", "L1": "public at 3"} {
		requireVisibility(t, "pass 1", lines, project, want)
	}
	w.advanceTo(t, owner, nil, first)

	m.set("G1", "private", false, 8)
	m.set("G2", "public", true, 8)
	m.set("H1", "public", false, 8)
	m.fail("L1")
	for _, what := range []string{"pass 2, the first lower answers", "pass 3, the lower answers again"} {
		_, lines = w.visibilityPass(t, what, a)
		for project, want := range map[string]string{"G1": "none", "G2": "none", "H1": "private at 10, applied 10", "L1": "none"} {
			requireVisibility(t, what, lines, project, want)
		}
	}

	m.set("G1", "private", false, 10)
	m.set("G2", "public", true, 12)
	m.set("L1", "public", false, 3)
	_, lines = w.visibilityPass(t, "pass 4, answers at or above the lines' revisions", a)
	for project, want := range map[string]string{"G1": "private at 10, applied 10", "G2": "private at 12, applied 10", "H1": "private at 10, applied 10", "L1": "public at 3, applied 3"} {
		requireVisibility(t, "pass 4, answers at or above the lines' revisions", lines, project, want)
	}
}

func (w *world) storedAuthority(t *testing.T, projects ...string) map[string]listenerwire.FanoutAuthorityState {
	t.Helper()
	stored := map[string]listenerwire.FanoutAuthorityState{}
	for _, project := range projects {
		raw, _, ok := w.stateAt(t, store.AuthorityKey(0, project))
		if !ok {
			continue
		}
		state, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](raw)
		if err != nil {
			t.Fatalf("partition 0's authority state of %s: %v", project, err)
		}
		stored[project] = state
	}
	return stored
}

func floorOf(state listenerwire.FanoutAuthorityState) string {
	if state.FloorRevision == nil {
		return "none"
	}
	out := fmt.Sprintf("%s at %d", state.FloorVisibility, *state.FloorRevision)
	if state.EmptiedRevision != nil {
		out += fmt.Sprintf(", emptied at %d", *state.EmptiedRevision)
	}
	return out
}

// Partition 0's authority writer stores each project's floor in the project's authority state,
// authority.0.<project> of envoy_fanout, by the time its pass record is stored: the highest line it
// wrote with its visibility, and the revision of a public line its lagging rule empties. Pass 1
// stores G1 public at 10 and H1 private at 10. Dispatch then answers G1 private at 8 and fails
// H1's read: pass 2 stores G1's floor public at 10, emptied at 10, and keeps H1's. Once Dispatch
// answers G1 private at 11, pass 3 stores G1 private at 11, no longer emptied.
func TestTheWriterStoresEachProjectsFloorBeforeItsPassRecord(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	projects := []string{"G1", "H1"}
	cipher := startCipher(t, projects...)
	for _, project := range projects {
		cipher.dispatch.answer(project, "acme/"+strings.ToLower(project))
	}
	m := startMembership(t)
	m.set("G1", "public", false, 10)
	m.set("H1", "private", false, 10)
	a := m.writer(t, owner, cipher, store.AuthorityConfig{}, projects...)
	floors := func(what string, want map[string]string) {
		t.Helper()
		w.visibilityPass(t, what, a)
		stored := w.storedAuthority(t, projects...)
		for project, floor := range want {
			if got := floorOf(stored[project]); got != floor {
				t.Errorf("%s: %s's authority state holds the floor %s, want %s", what, project, got, floor)
			}
		}
	}
	floors("pass 1", map[string]string{"G1": "public at 10", "H1": "private at 10"})
	m.set("G1", "private", false, 8)
	m.fail("H1")
	floors("pass 2, which empties G1's line and fails H1's read", map[string]string{"G1": "public at 10, emptied at 10", "H1": "private at 10"})
	m.set("G1", "private", false, 11)
	floors("pass 3, Dispatch's answer of G1 at 11", map[string]string{"G1": "private at 11", "H1": "private at 10"})
}

// A state batch of partition 0's owner carries the floor its authority writer last stored, so the
// batch never overwrites it: a pass stores G1's floor public at 10, and then the owner advances to a
// checkpoint whose state holds G1's authority state as the protocol core read it from the stored
// records, with its keys and its last pass and no floor, and commits it. G1's authority state then
// holds those keys and that pass, and the floor public at 10.
func TestAStateBatchCarriesTheFloorTheWriterLastStored(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "G1")
	cipher.dispatch.answer("G1", "acme/g1")
	m := startMembership(t)
	m.set("G1", "public", false, 10)
	a := m.writer(t, owner, cipher, store.AuthorityConfig{}, "G1")
	seq, _ := w.visibilityPass(t, "the pass", a)

	passAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	core, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: "G1", Keys: []string{"acme.g1"}, PassSeq: &seq, PassAt: passAt})
	if err != nil {
		t.Fatalf("encode the core's authority state of G1: %v", err)
	}
	if err := owner.Advance(testnats.Context(t), w.checkpointAt(t, owner, nil, seq), map[string][]byte{store.AuthorityKey(0, "G1"): core}); err != nil {
		t.Fatalf("advance to the pass: %v", err)
	}
	if err := owner.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("commit the state batch: %v", err)
	}
	state := w.storedAuthority(t, "G1")["G1"]
	if got := floorOf(state); got != "public at 10" {
		t.Errorf("G1's authority state after the state batch holds the floor %s, want public at 10", got)
	}
	if !slices.Equal(state.Keys, []string{"acme.g1"}) || state.PassSeq == nil || *state.PassSeq != seq || !state.PassAt.Equal(passAt) {
		t.Errorf("G1's authority state after the state batch is %+v, want the core's keys and its pass at %d", state, seq)
	}
}

// (case 4) A new owner of partition 0 takes each project's floor from its authority state, as its
// activation recovered it, and, for a project with no floor, the line of the newest trusted pass
// record that names the project's visibility, and writes no line below it. Pass 1 writes G1 public
// at 10, H1 private at 10 and J1 public at 5, envoy_fanout having been snapshotted before it. The
// owner changes three times between two passes: after a pass in which Dispatch answers H1 public
// at 8, which keeps H1 private at 10, the new owner keeps H1 private at 10; after a pass that
// empties G1's line, Dispatch answering it private at 8, the next keeps G1's line empty, though
// Dispatch answers G1 public at 9, until Dispatch answers G1 at 10; and right after a pass whose read
// of J1 failed and a restore of envoy_fanout from the snapshot, which holds no floor, the last
// writes J1 public at 5, the line of the newest record that read J1, though Dispatch answers J1
// public at 3.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestANewPartitionZeroOwnerKeepsEachProjectsFloor(t *testing.T) {
	w := startWorldOf(t, snapshotWorld)
	r := &restoreRig{world: w}
	projects := []string{"G1", "H1", "J1"}
	cipher := startCipher(t, projects...)
	for _, project := range projects {
		cipher.dispatch.answer(project, "acme/"+strings.ToLower(project))
	}
	m := startMembership(t)
	m.set("G1", "public", false, 10)
	m.set("H1", "private", false, 10)
	m.set("J1", "public", false, 5)
	writerAt := func(member int, holder string) *store.AuthorityWriter {
		owner, _, _ := w.acquire(t, member, config(0, holder))
		return m.writer(t, owner, cipher, store.AuthorityConfig{Stored: w.storedAuthority(t, projects...)}, projects...)
	}
	passed := func(what string, a *store.AuthorityWriter, want map[string]string) {
		t.Helper()
		_, lines := w.visibilityPass(t, what, a)
		for project, line := range want {
			requireVisibility(t, what, lines, project, line)
		}
	}

	a := writerAt(0, holderA)
	snap := r.snapshot(t, stateStream)
	passed("pass 1", a, map[string]string{"G1": "public at 10", "H1": "private at 10", "J1": "public at 5"})
	m.set("H1", "public", false, 8)
	passed("the pass of H1's lagging answer", a, map[string]string{"H1": "private at 10"})
	b := writerAt(1, holderB)
	passed("the first pass of the owner after H1's lagging answer", b, map[string]string{"H1": "private at 10"})

	m.set("G1", "private", false, 8)
	passed("the pass that empties G1's line", b, map[string]string{"G1": "none"})
	m.set("G1", "public", false, 9)
	c := writerAt(2, holderC)
	passed("the first pass of the owner after G1's line was emptied", c, map[string]string{"G1": "none"})
	m.set("G1", "private", false, 10)
	passed("the pass of G1's answer at 10", c, map[string]string{"G1": "private at 10"})

	m.fail("J1")
	passed("the pass whose read of J1 fails", c, map[string]string{"J1": "none"})
	m.set("J1", "public", false, 3)
	r.restore(t, stateStream, snap, "fanout-state-restored", "restore-state-1")
	d := writerAt(0, holderA)
	passed("the first pass of the owner after J1's failed read and envoy_fanout's restore", d, map[string]string{"J1": "public at 5"})
}

// (case 5) A restore of ENVOY_NOTIFICATIONS rolls no project's line back. Pass 1 writes K1 private
// at 5; ENVOY_NOTIFICATIONS is snapshotted; pass 2 raises K1 to private at 9; the stream is
// restored from the snapshot, which holds pass 1 alone, and Dispatch then answers K1 private at 6,
// below the raised revision. Where partition 0's arm adopts the restored stream
// (store.AuthorityWriter.Forget, as the arm's recovery in place does), the next pass stores a record
// of each key, acme/k1's and acme/m1's, and writes K1 private at 9. Where a new owner takes
// partition 0 after the restore, it takes K1's floor from its authority state and writes K1
// private at 9 too.
// It keeps its stores on disk: its claim rests on a snapshot and restore.
func TestARestoreOfNotificationsKeepsTheFloorAndStoresEveryRepositorySetAgain(t *testing.T) {
	start := func(t *testing.T) (*world, *store.Owner, *cipherRig, *membership, *store.AuthorityWriter) {
		t.Helper()
		w := startWorldOf(t, snapshotWorld)
		r := &restoreRig{world: w}
		owner, _, _ := w.acquire(t, 0, config(0, holderA))
		cipher := startCipher(t, "K1", "M1")
		cipher.dispatch.answer("K1", "acme/k1")
		cipher.dispatch.answer("M1", "acme/m1")
		m := startMembership(t)
		m.set("K1", "private", false, 5)
		m.set("M1", "public", false, 1)
		a := m.writer(t, owner, cipher, store.AuthorityConfig{}, "K1", "M1")
		_, lines := w.visibilityPass(t, "pass 1", a)
		requireVisibility(t, "pass 1", lines, "K1", "private at 5")
		snap := r.snapshot(t, bus.Stream)
		m.set("K1", "private", false, 9)
		_, lines = w.visibilityPass(t, "pass 2, which raises K1", a)
		requireVisibility(t, "pass 2, which raises K1", lines, "K1", "private at 9")
		r.restore(t, bus.Stream, snap, "notifications-restored", "restore-notifications")
		m.set("K1", "private", false, 6)
		return w, owner, cipher, m, a
	}
	t.Run("adopted in place", func(t *testing.T) {
		w, owner, _, _, a := start(t)
		a.Forget()
		after := w.lastSeq(t)
		pass(t, a)
		records := w.authorityRecords(t, after)
		requirePass(t, "the first pass after the restore", records, owner.CopyFence(),
			[]change{{"acme.k1", []string{"K1"}}, {"acme.m1", []string{"M1"}}},
			[]listenerwire.CatchupPassProject{read("K1"), read("M1")})
		requireVisibilities(t, "the first pass after the restore", records, "K1 private at 9; M1 public at 1; ")
	})
	t.Run("a new owner after the restore", func(t *testing.T) {
		w, _, cipher, m, _ := start(t)
		next, _, _ := w.acquire(t, 1, config(0, holderB))
		b := m.writer(t, next, cipher, store.AuthorityConfig{Stored: w.storedAuthority(t, "K1", "M1")}, "K1", "M1")
		_, lines := w.visibilityPass(t, "the new owner's first pass after the restore", b)
		requireVisibility(t, "the new owner's first pass after the restore", lines, "K1", "private at 9")
	})
}

// The authority writer starts with a list of 256 projects, the most a pass record names
// (store.CheckAuthorityProjects passes it), and refuses one of 257, naming the count, as the check
// does.
func TestTheAuthorityWriterRefusesAProjectListAboveTwoHundredFiftySix(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	projects := make([]string, 257)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%03d", i+1)
	}
	cfg := func(projects []string) store.AuthorityConfig {
		return store.AuthorityConfig{Projects: projects, CipherURL: "http://cipher.invalid", CipherAccount: staticAccount("token"), Visibility: privateProjects{}}
	}
	if err := store.CheckAuthorityProjects(projects[:256]); err != nil {
		t.Errorf("CheckAuthorityProjects(256 projects): %v, want none", err)
	}
	if _, err := owner.AuthorityWriter(cfg(projects[:256])); err != nil {
		t.Errorf("the authority writer of 256 projects: %v, want it to start", err)
	}
	if err := store.CheckAuthorityProjects(projects); err == nil || !strings.Contains(err.Error(), "257") {
		t.Errorf("CheckAuthorityProjects(257 projects): %v, want a refusal naming 257", err)
	}
	if _, err := owner.AuthorityWriter(cfg(projects)); err == nil || !strings.Contains(err.Error(), "257") {
		t.Errorf("the authority writer of 257 projects: %v, want a refusal naming 257", err)
	}
}
