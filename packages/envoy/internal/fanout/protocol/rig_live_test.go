//go:build natslive

// The helpers every logic test of the protocol core starts from: a source stream whose stored
// records the test writes, context records as the store's adapter hands them to the core, and
// readers of what a source owes. No helper starts a server or reads a clock.

package protocol_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// streamA is the identity of the source stream the tests store their records in, and controlA
// that of ENVOY_CONTROL every pass record of theirs names.
const (
	streamA  = "src-a"
	controlA = "control-a"
)

// t0 is the stored time the tests count their seconds from.
var t0 = time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)

// at is t0 and seconds.
func at(seconds int) time.Time {
	return t0.Add(time.Duration(seconds) * time.Second)
}

// ctxID is the n-th context id: 64 lowercase hexadecimal characters, the form native.ContextID
// writes.
func ctxID(n int) string {
	return fmt.Sprintf("%064x", n)
}

// scope is a context scope of projects under the scope person.
func scope(projects ...string) protocol.Scope {
	return protocol.Scope{Scope: native.ProjectScopePerson, Projects: projects}
}

// The projects the tests' visibility reader answers for: one public, one it cannot read, and every
// other one private.
const (
	publicProject  = "OPEN"
	unreadProject  = "DARK"
	privateProject = "INFRA"
)

// testVisibility is the project visibility reader the tests give the core.
type testVisibility struct{}

func (testVisibility) Visibility(_ context.Context, project string) (protocol.ProjectVisibility, error) {
	switch project {
	case publicProject:
		return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPublic}, nil
	case unreadProject:
		return protocol.ProjectVisibility{}, errors.New("the tests' visibility reader cannot read this project")
	}
	return protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate}, nil
}

// config is cfg of partition among partitions, with the contracts' native.ScopePermits, which
// production binds, and the tests' visibility reader unless cfg names its own.
func config(cfg protocol.Config, partition, partitions uint32) protocol.Config {
	cfg.Partition, cfg.Partitions = partition, partitions
	if cfg.ScopePermits == nil {
		cfg.ScopePermits = native.ScopePermits
	}
	if cfg.Visibility == nil {
		cfg.Visibility = testVisibility{}
	}
	return cfg
}

// onePartition is a core of one partition, which every session belongs to, with cfg's cut,
// recovery chain and scope predicate, native.ScopePermits when it names none.
func onePartition(t *testing.T, cfg protocol.Config) *protocol.Partition {
	t.Helper()
	p, err := protocol.New(config(cfg, 0, 1), protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return p
}

// source is a stored message of streamA, read while ENVOY_CONTROL's identity is controlA.
func source(seq uint64, subject string, storedAt time.Time) protocol.Source {
	return protocol.Source{StreamID: streamA, ControlStreamID: controlA, Seq: seq, Subject: subject, StoredAt: storedAt}
}

// contextHeads is one context's heads as the catch-up service commits them, each stored by the
// bucket's source at the head key's next revision, and handed to the core as the head-record
// adapter reads it (protocol.ContextRecord): its epoch and revision, the head, the context's scope
// and the text of each topic the head names. Each source also carries the message the source
// stores, its Nats-Stream-Source and the head's bytes, which a test may hand the store's adapter
// in the core's value's place.
type contextHeads struct {
	t        *testing.T
	sid, ctx string
	sc       protocol.Scope
	// epoch is the epoch of the source that stores the next head, and revision the head key's
	// revision the last one holds.
	epoch, revision uint64
	head            *listenerwire.CatchupContextHead
	texts           map[string]string
	changes         int
	cut             uint64
}

// newContext is sid's context ctx of scope sc, no head of which is stored yet.
func newContext(t *testing.T, sid, ctx string, sc protocol.Scope) *contextHeads {
	return &contextHeads{t: t, sid: sid, ctx: ctx, sc: sc, epoch: 1, texts: map[string]string{}}
}

// digest is topic's digest, whose text the bucket holds from then on.
func (h *contextHeads) digest(topic string) string {
	h.t.Helper()
	d, err := native.TopicDigest(topic)
	if err != nil {
		h.t.Fatalf("native.TopicDigest(%q): %v", topic, err)
	}
	h.texts[d] = topic
	return d
}

// changeID is the context's next change id.
func (h *contextHeads) changeID() string {
	h.changes++
	return fmt.Sprintf("%032x", h.changes)
}

// followed is the set of digests the context's newest head follows.
func (h *contextHeads) followed() map[string]bool {
	out := map[string]bool{}
	if h.head != nil {
		for _, d := range h.head.Follows {
			out[d] = true
		}
	}
	return out
}

// sourceHeader is the Nats-Stream-Source the bucket's source in epoch puts on the head of sid's
// context ctx at revision (nats-server v2.15.1, server/stream.go, genSourceHeader).
func sourceHeader(t *testing.T, epoch, revision uint64, sid, ctx string) string {
	t.Helper()
	origin, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil {
		t.Fatalf("native.ContextHeadKeySubject: %v", err)
	}
	keys := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken
	return store.ContextRecordsStream + ":C=" + contextstate.SourceHash(store.ContextHeadsConsumer(epoch)) + " " +
		strconv.FormatUint(revision, 10) + " " + keys + ".*.*\f" + native.ContextSyncKeySubject + " " +
		native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}\f" + native.ContextSyncSubject + " " + origin + " bucket-identity"
}

// sourced is head, nil for a creation record, as the bucket's source stores it at seq at storedAt,
// the head key's next revision, and the record the adapter hands the core of it.
func (h *contextHeads) sourced(seq uint64, storedAt time.Time, head *listenerwire.CatchupContextHead) protocol.Source {
	h.t.Helper()
	h.revision++
	subject, err := native.ContextSubject(h.sid, h.ctx)
	if err != nil {
		h.t.Fatalf("native.ContextSubject(%q, %q): %v", h.sid, h.ctx, err)
	}
	src := source(seq, subject, storedAt)
	src.Header = map[string][]string{"Nats-Stream-Source": {sourceHeader(h.t, h.epoch, h.revision, h.sid, h.ctx)}}
	rec := protocol.ContextRecord{Epoch: h.epoch, Revision: h.revision}
	if head == nil {
		src.Data, err = listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	} else {
		stored := *head
		h.head = &stored
		src.Data, err = listenerwire.EncodeCatchup(stored)
		sc := h.sc
		rec.Head, rec.Scope, rec.Texts = &stored, &sc, h.textsOf(stored)
		rec.Resolution = h.resolution(stored)
	}
	if err != nil {
		h.t.Fatalf("encode the head at %d: %v", seq, err)
	}
	src.Context = &rec
	return src
}

func (h *contextHeads) resolution(head listenerwire.CatchupContextHead) *listenerwire.CatchupResolutionResult {
	if head.Status != listenerwire.CatchupStatusRegistered || head.Lost != "" {
		return nil
	}
	row, seq := uint64(3), h.cut
	if pair := head.Registration.ContextRetirementPair; pair != nil {
		row, seq = 2, pair.Seq
	}
	return &listenerwire.CatchupResolutionResult{Outcome: listenerwire.CatchupResolutionPair, Row: row, Pair: &native.ContextRetirementPair{Seq: seq, Stream: registrationStream(h.t, streamA)}}
}

func registrationStream(t *testing.T, identity string) string {
	t.Helper()
	stream, err := native.RegistrationStream(identity)
	if err != nil {
		t.Fatalf("native.RegistrationStream(%q): %v", identity, err)
	}
	return stream
}

// textsOf is the text of each topic head names that the bucket holds, by digest.
func (h *contextHeads) textsOf(head listenerwire.CatchupContextHead) map[string]string {
	texts := map[string]string{}
	named := slices.Concat(head.Follows, head.Registration.Accepted)
	for _, touch := range head.Change.Topics {
		named = append(named, touch.Digest)
	}
	for _, d := range named {
		if text, ok := h.texts[d]; ok {
			texts[d] = text
		}
	}
	return texts
}

// touches is a change's topics: each of topics, which the context follows after it where follow,
// and each topic it followed before that a registration's accepted set leaves out.
func (h *contextHeads) touches(topics []string, follow, registration bool) ([]listenerwire.CatchupHeadTouch, []string) {
	before := h.followed()
	after := map[string]bool{}
	if !registration {
		after = maps.Clone(before)
	}
	touches := []listenerwire.CatchupHeadTouch{}
	for _, topic := range topics {
		d := h.digest(topic)
		touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d, Follows: follow}, B: before[d]})
		if follow {
			after[d] = true
		} else {
			delete(after, d)
		}
	}
	if registration {
		for _, d := range slices.Sorted(maps.Keys(before)) {
			if !after[d] {
				touches = append(touches, listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: d}, B: true})
			}
		}
	}
	return touches, slices.Sorted(maps.Keys(after))
}

// bucketOrigin is the stream identity of envoy_context_records each commit of the tests' heads
// names as its origin (listenerwire.CatchupHeadIdentity), and watermarkMailboxes the identity of
// ENVOY_MAILBOXES each registration's watermark names.
const (
	bucketOrigin       = "bucket-identity"
	watermarkMailboxes = "mailboxes-identity"
)

// register is the commit of a registration accepting topics, activating transfer where it is not
// nil, stored at seq at storedAt.
func (h *contextHeads) registerAt(seq uint64, storedAt time.Time, transfer *listenerwire.CatchupHeadTransfer, topics ...string) protocol.Source {
	h.t.Helper()
	touches, follows := h.touches(topics, true, true)
	before := listenerwire.CatchupStatusUnknown
	if h.head != nil && h.head.Lost == "" {
		before = h.head.Status
	}
	id := h.changeID()
	h.cut = seq
	identity := listenerwire.CatchupHeadIdentity{Origin: bucketOrigin}
	return h.sourced(seq, storedAt, &listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: before,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: id, Identity: identity, Accepted: follows, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: watermarkMailboxes, ContextWatermark: native.ContextWatermark{At: storedAt}}, Transfer: transfer,
		},
		Follows: follows,
		Change:  listenerwire.CatchupHeadChange{ID: id, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touches},
		Parts:   1,
	})
}

// register is the commit of a registration accepting topics, stored at seq.
func (h *contextHeads) register(seq uint64, topics ...string) protocol.Source {
	h.t.Helper()
	return h.registerAt(seq, at(int(seq)), nil, topics...)
}

// change is a commit of kind of topics, following them where follow, stored at seq.
func (h *contextHeads) change(seq uint64, kind listenerwire.CatchupContextChangeKind, follow bool, topics ...string) protocol.Source {
	h.t.Helper()
	touches, follows := h.touches(topics, follow, false)
	head := *h.head
	head.StatusBefore, head.Follows, head.Collect = head.Status, follows, nil
	head.Change = listenerwire.CatchupHeadChange{ID: h.changeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: bucketOrigin}, Kind: kind, Topics: touches}
	return h.sourced(seq, at(int(seq)), &head)
}

// follow is a commit of a follow of topics, stored at seq.
func (h *contextHeads) follow(seq uint64, topics ...string) protocol.Source {
	h.t.Helper()
	return h.change(seq, listenerwire.CatchupChangeFollow, true, topics...)
}

// unfollow is a commit of an unfollow of topics, stored at seq.
func (h *contextHeads) unfollow(seq uint64, topics ...string) protocol.Source {
	h.t.Helper()
	return h.change(seq, listenerwire.CatchupChangeUnfollow, false, topics...)
}

// retire is the commit of the context's retirement, stored at seq.
func (h *contextHeads) retire(seq uint64) protocol.Source {
	h.t.Helper()
	head := *h.head
	head.StatusBefore, head.Status, head.Collect = head.Status, listenerwire.CatchupStatusRetired, nil
	head.Change = listenerwire.CatchupHeadChange{ID: h.changeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: bucketOrigin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	return h.sourced(seq, at(int(seq)), &head)
}

// confirm is the confirmation of the registration in force, whose commit landed at cut, stored at
// seq: the same head with the commit's position.
func (h *contextHeads) confirm(seq, cut uint64) protocol.Source {
	h.t.Helper()
	head := *h.head
	head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: strings.Repeat("5", 64)}
	return h.sourced(seq, at(int(seq)), &head)
}

// collect is the collection record of the newest head, stored at seq.
func (h *contextHeads) collect(seq uint64) protocol.Source {
	h.t.Helper()
	head := *h.head
	head.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
	return h.sourced(seq, at(int(seq)), &head)
}

// again is the newest head stored again, at seq, as a restore stores the head key's value again.
func (h *contextHeads) again(seq uint64) protocol.Source {
	h.t.Helper()
	head := *h.head
	return h.sourced(seq, at(int(seq)), &head)
}

// lose is the loss mark a restore of the bucket writes, stored at seq: the newest head, or head
// where it is not nil, with lost set to mark.
func (h *contextHeads) lose(seq uint64, mark listenerwire.CatchupContextLossMark, head *listenerwire.CatchupContextHead) protocol.Source {
	h.t.Helper()
	if head == nil {
		head = h.head
	}
	marked := *head
	marked.Lost = mark
	return h.sourced(seq, at(int(seq)), &marked)
}

// create is the creation record of a head key that holds no value, stored at seq.
func (h *contextHeads) create(seq uint64) protocol.Source {
	h.t.Helper()
	return h.sourced(seq, at(int(seq)), nil)
}

// registration is the commit of a registration of sid's context ctx at seq, of scope sc, accepting
// topics.
func registration(t *testing.T, seq uint64, sid, ctx string, sc protocol.Scope, topics ...string) protocol.Source {
	t.Helper()
	return newContext(t, sid, ctx, sc).register(seq, topics...)
}

// step decides src and fails the test on an error.
func step(t *testing.T, p *protocol.Partition, src protocol.Source) protocol.Result {
	t.Helper()
	result, err := p.Step(src)
	if err != nil {
		t.Fatalf("Step(%d %s): %v", src.Seq, src.Subject, err)
	}
	return result
}

// mailbox is the session mailbox of sid's context ctx.
func mailbox(t *testing.T, sid, ctx string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("native.SessionMailboxSubject(%q, %q): %v", sid, ctx, err)
	}
	return subject
}

// writesOf are the writes of kind among writes.
func writesOf(writes []protocol.Write, kind protocol.WriteKind) []protocol.Write {
	var out []protocol.Write
	for _, w := range writes {
		if w.Kind == kind {
			out = append(out, w)
		}
	}
	return out
}

// copiedTo names each context a copy goes to, as session/context-number, in the order owed;
// ctxNames maps each context id the test used back to its short name.
func copiedTo(writes []protocol.Write, names map[string]string) []string {
	var out []string
	for _, w := range writesOf(writes, protocol.WriteCopy) {
		out = append(out, w.Session+"/"+nameOf(w.Context, names))
	}
	return out
}

func nameOf(ctx string, names map[string]string) string {
	if name, ok := names[ctx]; ok {
		return name
	}
	return ctx
}

// markersIn names each marker as kind@session/context.
func markersIn(writes []protocol.Write, names map[string]string) []string {
	var out []string
	for _, w := range writesOf(writes, protocol.WriteMarker) {
		out = append(out, w.Marker+"@"+w.Session+"/"+nameOf(w.Context, names))
	}
	return out
}

// authorityChange is partition 0's record of the key of owner/repo, whose one repository's set is
// projects, none for no set, naming the repository in lower case on its key's subject and no
// message before it: a record a test steps alone, whose chain no read walks.
func authorityChange(t *testing.T, seq uint64, storedAt time.Time, owner, repo string, projects ...string) protocol.Source {
	t.Helper()
	return keyRecordSource(t, seq, 0, storedAt, owner, repo, projects...)
}

// keyRecordSource is partition 0's record of the key of owner/repo at seq naming the message at
// predecessor before it, whose one repository's set is projects, none for no set.
func keyRecordSource(t *testing.T, seq, predecessor uint64, storedAt time.Time, owner, repo string, projects ...string) protocol.Source {
	t.Helper()
	subject, err := native.RepositoryAuthoritySubject(owner, repo)
	if err != nil {
		t.Fatalf("native.RepositoryAuthoritySubject: %v", err)
	}
	rec := listenerwire.CatchupRepositoryAuthorityRecord{PredecessorSeq: predecessor, Repositories: []listenerwire.CatchupAuthorityRepository{}}
	if len(projects) > 0 {
		rec.Repositories = append(rec.Repositories, listenerwire.CatchupAuthorityRepository{
			Owner: strings.ToLower(owner), Repo: strings.ToLower(repo), Projects: slices.Sorted(slices.Values(projects)),
		})
	}
	data, err := listenerwire.EncodeCatchup(rec)
	if err != nil {
		t.Fatalf("EncodeCatchup(an authority record): %v", err)
	}
	src := source(seq, subject, storedAt)
	src.Data = data
	return src
}

// validationRecord is a validation record at seq on subject, a key's authority subject or the pass
// subject, naming the message at named.
func validationRecord(seq, named uint64, subject string, storedAt time.Time) protocol.Source {
	src := source(seq, subject, storedAt)
	src.Header = map[string][]string{listenerwire.CatchupAuthorityValidationHeader: {native.FormatSequence(named)}}
	return src
}

// authorityLog is partition 0's authority records as its writer stores them in a test's stream:
// each key's record names the message before it on its key's subject, each pass record the one
// before it, and each pass record is stored right after the index of each key's newest record with
// a set, which it names. sources is each message it stored, in stored order.
type authorityLog struct {
	t       *testing.T
	tips    map[string]uint64
	entries map[string]uint64
	sources []protocol.Source
}

func newAuthorityLog(t *testing.T) *authorityLog {
	return &authorityLog{t: t, tips: map[string]uint64{}, entries: map[string]uint64{}}
}

// change stores at seq the record of owner/repo's key, whose one repository's set is projects,
// none for no set.
func (l *authorityLog) change(seq uint64, storedAt time.Time, owner, repo string, projects ...string) protocol.Source {
	l.t.Helper()
	subject, err := native.RepositoryAuthoritySubject(owner, repo)
	if err != nil {
		l.t.Fatalf("native.RepositoryAuthoritySubject: %v", err)
	}
	src := keyRecordSource(l.t, seq, l.tips[subject], storedAt, owner, repo, projects...)
	key := strings.TrimPrefix(subject, native.AuthorityRecordPrefix)
	l.tips[subject] = seq
	if len(projects) == 0 {
		delete(l.entries, key)
	} else {
		l.entries[key] = seq
	}
	l.sources = append(l.sources, src)
	return src
}

// changeShared stores at seq the record of the one key that owner's repositories, the keys of sets,
// share, since their names give one subject's tokens: each repository's set is the one project
// sets names for it.
func (l *authorityLog) changeShared(seq uint64, storedAt time.Time, owner string, sets map[string]string) protocol.Source {
	l.t.Helper()
	var subject string
	rec := listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{}}
	for _, repo := range slices.Sorted(maps.Keys(sets)) {
		own, err := native.RepositoryAuthoritySubject(owner, repo)
		if err != nil {
			l.t.Fatalf("native.RepositoryAuthoritySubject: %v", err)
		}
		if subject != "" && own != subject {
			l.t.Fatalf("%s/%s's key is %s, not the %s the others share", owner, repo, own, subject)
		}
		subject = own
		rec.Repositories = append(rec.Repositories, listenerwire.CatchupAuthorityRepository{
			Owner: strings.ToLower(owner), Repo: strings.ToLower(repo), Projects: []string{sets[repo]},
		})
	}
	rec.PredecessorSeq = l.tips[subject]
	data, err := listenerwire.EncodeCatchup(rec)
	if err != nil {
		l.t.Fatalf("EncodeCatchup(an authority record): %v", err)
	}
	src := source(seq, subject, storedAt)
	src.Data = data
	l.tips[subject] = seq
	l.entries[strings.TrimPrefix(subject, native.AuthorityRecordPrefix)] = seq
	l.sources = append(l.sources, src)
	return src
}

// pass stores at seq the index of each key's newest record with a set, and at seq+1 the pass
// record naming it, of read projects as succeeded and failed ones as failed. It answers both, the
// index first.
func (l *authorityLog) pass(seq uint64, storedAt time.Time, read, failed []string) []protocol.Source {
	l.t.Helper()
	return l.passShaped(seq, storedAt, read, failed, nil)
}

// passShaped is pass with shape applied to the pass record before it is encoded, where it is set.
func (l *authorityLog) passShaped(seq uint64, storedAt time.Time, read, failed []string, shape func(*listenerwire.CatchupPassRecord)) []protocol.Source {
	l.t.Helper()
	index := listenerwire.CatchupAuthorityIndex{Keys: []listenerwire.CatchupAuthorityIndexKey{}}
	for _, key := range slices.Sorted(maps.Keys(l.entries)) {
		index.Keys = append(index.Keys, listenerwire.CatchupAuthorityIndexKey{Key: key, Seq: l.entries[key]})
	}
	data, err := listenerwire.EncodeCatchup(index)
	if err != nil {
		l.t.Fatalf("EncodeCatchup(an authority index): %v", err)
	}
	indexed := source(seq, native.AuthorityIndexSubject, storedAt)
	indexed.Data = data
	pass := passRecordShaped(l.t, seq+1, l.tips[native.AuthorityPassSubject], seq, storedAt, read, failed, shape)
	l.tips[native.AuthorityPassSubject] = seq + 1
	l.sources = append(l.sources, indexed, pass)
	return []protocol.Source{indexed, pass}
}

// githubEvent is a GitHub event stored at seq on subject, whose payload is payload
// (fanouttest.GitHubEvent).
func githubEvent(t *testing.T, seq uint64, subject string, storedAt time.Time, payload string) protocol.Source {
	t.Helper()
	src := source(seq, subject, storedAt)
	src.Data = fanouttest.GitHubEvent(t, subject, payload)
	return src
}

// widgetPush is a push event of acme/widget stored at seq, on its subject and naming it.
func widgetPush(t *testing.T, seq uint64, storedAt time.Time) protocol.Source {
	t.Helper()
	return githubEvent(t, seq, "notifications.github.acme.widget.push", storedAt, fanouttest.RepositoryPayload("acme/widget"))
}

// passRecord is partition 0's pass record naming read projects as succeeded and failed ones as
// failed, no pass before it, and an index the test does not store: a record a test steps alone,
// which no read decides by.
func passRecord(t *testing.T, seq uint64, storedAt time.Time, read, failed []string) protocol.Source {
	t.Helper()
	return passRecordNaming(t, seq, 0, 1, storedAt, read, failed)
}

// passRecordNaming is partition 0's pass record at seq naming the pass record at predecessor and
// the index at index, and read projects as succeeded and failed ones as failed. It names streamA
// and controlA as the identities it was computed under, and covers the message just before it,
// stored at storedAt, as a pass whose reads of Cipher took no time does.
func passRecordNaming(t *testing.T, seq, predecessor, index uint64, storedAt time.Time, read, failed []string) protocol.Source {
	t.Helper()
	return passRecordShaped(t, seq, predecessor, index, storedAt, read, failed, nil)
}

// passRecordShaped is passRecordNaming's pass record with shape applied to it before it is
// encoded, where shape is set: a pass that names another identity or covers an older position.
func passRecordShaped(t *testing.T, seq, predecessor, index uint64, storedAt time.Time, read, failed []string, shape func(*listenerwire.CatchupPassRecord)) protocol.Source {
	t.Helper()
	lines := []listenerwire.CatchupPassProject{}
	for _, project := range read {
		lines = append(lines, listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded})
	}
	for _, project := range failed {
		lines = append(lines, listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassFailed})
	}
	slices.SortFunc(lines, func(a, b listenerwire.CatchupPassProject) int { return strings.Compare(a.Project, b.Project) })
	rec := listenerwire.CatchupPassRecord{
		PredecessorSeq: predecessor, AuthorityIndexSeq: index, Projects: lines,
		ControlStreamID: controlA, NotificationsStreamID: streamA, CoveredSeq: max(seq, 2) - 1, CoveredAt: storedAt,
	}
	if shape != nil {
		shape(&rec)
	}
	data, err := listenerwire.EncodeCatchup(rec)
	if err != nil {
		t.Fatalf("EncodeCatchup(a pass record): %v", err)
	}
	src := source(seq, native.AuthorityPassSubject, storedAt)
	src.Data = data
	return src
}

// agentInput is the daemon's family subject of token's project for sid.
func agentInput(t *testing.T, token, sid string) string {
	t.Helper()
	subject, err := native.AgentInputSubject(token, sid, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("native.AgentInputSubject: %v", err)
	}
	return subject
}

// testWrittenChain is ENVOY_NOTIFICATIONS' chain at identity of links, the recovery records the
// test writes.
func testWrittenChain(t *testing.T, identity string, links ...listenerwire.RecoveryLink) listenerwire.RecoveryChain {
	t.Helper()
	chain, err := listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", identity, links...)
	if err != nil {
		t.Fatalf("the test-written chain at %s: %v", identity, err)
	}
	return chain
}
