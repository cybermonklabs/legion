//go:build natslive

// Package markcheck holds the rig cases of INFRA-9512's checks that run on the joined rig, each one
// top-level test (TestMarksV<Check><Case>), and the rig they share (Rig): fanouttest's three-server
// cluster of the module's nats-server in this process, with every store in the STORE account, the
// mark stores among them, fan-out run through service.Run with the checks' shortened settings, the
// marks-on object present, and the owner's stand-in reading its lane. A case's record run takes
// the record settings; its scaled run, built with the markcheck_scaled tag, takes the scale that
// tag's one file chooses.
package markcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// scale and scaleAllowed are the checks' scale (fanouttest.Settings): the record settings, unless
// the one file built under the markcheck_scaled tag sets a scale.
var (
	scale        fanouttest.Scale
	scaleAllowed bool
)

// Project is the project whose senders the rig runs and whose authority partition 0 reads from the
// Cipher stand-in.
const Project = "INFRA"

// SenderSession is the session of the rig's sender session (fanouttest.Senders).
const SenderSession = "ses_sender"

// joinedPlacement puts every store in STORE, as f-joined's rig does, so that catch-up's storage
// identity, which sits in STORE, reaches every store catch-up reads: ENVOY_NOTIFICATIONS,
// envoy_context_records, ENVOY_MAILBOXES, envoy_presence and ENVOY_CONTROL leave the accounts
// nativeaccounts.AccountOf gives them, and every other store is in STORE already.
var joinedPlacement = nativeaccounts.Placement{
	bus.Stream:                    nativeaccounts.StoreAccount,
	store.ContextRecordsStream:    nativeaccounts.StoreAccount,
	native.MailboxStream:          nativeaccounts.StoreAccount,
	"KV_" + native.PresenceBucket: nativeaccounts.StoreAccount,
	topology.ControlStream:        nativeaccounts.StoreAccount,
}

// RigOptions are what a case asks of its rig beyond the checks' settings.
type RigOptions struct {
	// Partitions is fan-out's partition count; 0 is 1.
	Partitions uint32
	// Sessions are the ids of the sessions whose users the rig holds, beside SenderSession.
	Sessions []string
	// Owners are the rig's owners beyond nativeaccounts.RigOwner (fanouttest.RigConfig.Owners), each
	// in an account of its own with its lane durable, and each in FanoutOptions' owner lanes.
	Owners []string
	// MarksMaxBytes, EndsMaxBytes and FanoutMaxBytes are envoy_session_marks', envoy_session_ends'
	// and envoy_fanout's byte limits (fanouttest.Options), which a case of a full mark store or of
	// the turn-on read's room (turnOnLimits) sets; 0 for none, as their fixed settings declare none.
	MarksMaxBytes, EndsMaxBytes, FanoutMaxBytes int64
	// ClientsDirectGet and ClientsLiteral are fanouttest.RigConfig's, which only a case of a forged
	// direct-get answer sets: every CLIENTS client's direct get of the held stream, and CLIENTS'
	// imports by name of each mark subject or end key a forged answer is aimed at.
	ClientsDirectGet bool
	ClientsLiteral   []string
}

// Rig is the joined rig a case runs on (StartRig).
type Rig struct {
	*fanouttest.Rig
	// Settings are the checks' settings at the build's scale.
	Settings fanouttest.MarkSettings
	// Ops are the operator's connections to member 0, and Heads the stand-in for catch-up's writes
	// of envoy_context_records.
	Ops   fanouttest.Operators
	Heads *fanouttest.Heads
	// Owner is the owner stand-in of nativeaccounts.RigOwner, reading its lane on member 1.
	Owner *fanouttest.Owner
	// Object is the marks-on object's stand-in, which reads present until a case sets it otherwise.
	Object *fanouttest.MarksObject
	// Senders are Project's senders on member 2: Dispatch, its daemon, a topic source and
	// SenderSession.
	Senders *fanouttest.Senders

	partitions  uint32
	owners      []string
	object      *marksobject.Reader
	cipherURL   string
	tokenFile   string
	fanoutTrace *fanouttest.SocketTrace

	mu        sync.Mutex
	positions map[string]*position
}

// StartRig starts the joined rig of o, with the checks' settings at the build's scale, fan-out's
// stores and catch-up's made, ENVOY_CONTROL keeping two thirds of ENVOY_NOTIFICATIONS' age as
// production's 48 hours are of its 72, envoy_session_positions keeping a position for the checks'
// PositionKeep, each partition's durable on ENVOY_NOTIFICATIONS made as provisioning makes it, and
// the owner stand-in reading its lane; neither fan-out nor catch-up runs until the case starts it
// (StartFanout, StartCatchup).
func StartRig(t *testing.T, o RigOptions) *Rig {
	t.Helper()
	settings := fanouttest.Settings(t, scaleAllowed, scale)
	partitions := max(o.Partitions, 1)
	var durables []string
	for p := range partitions {
		durables = append(durables, scan.Durable(p))
	}
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{
		Durables: durables, Partitions: partitions, Placement: joinedPlacement,
		Sessions: append([]string{SenderSession}, o.Sessions...), Owners: o.Owners,
		ClientsDirectGet: o.ClientsDirectGet, ClientsLiteral: o.ClientsLiteral,
	})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{
		NotificationsAge: settings.NotificationsAge, ControlAge: settings.NotificationsAge * 2 / 3, Partitions: partitions, Marks: true,
		PresenceAge: settings.PresenceAge, Owners: o.Owners, MarksMaxBytes: o.MarksMaxBytes, EndsMaxBytes: o.EndsMaxBytes, FanoutMaxBytes: o.FanoutMaxBytes,
	})
	keepPositions(t, ops, settings.PositionKeep)
	for p := range partitions {
		if _, err := ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(p)); err != nil {
			t.Fatalf("create partition %d's durable: %v", p, err)
		}
	}
	r := &Rig{
		Rig: rig, Settings: settings, Ops: ops, Heads: fanouttest.ContextHeads(t, ops),
		Owner: fanouttest.NewOwner(t, rig, 1, fanouttest.OwnerOptions{}), Object: fanouttest.NewMarksObject(t),
		Senders: rig.Senders(t, 2, Project, SenderSession), partitions: partitions, owners: o.Owners, cipherURL: startCipher(t),
		positions: map[string]*position{},
	}
	object, err := marksobject.New("gs://marks-on/stack", option.WithEndpoint(r.Object.URL()+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("the marks-on object's reader: %v", err)
	}
	t.Cleanup(func() { _ = object.Close() })
	object.Pace(clock.Real(), settings.ReWake)
	r.object = object
	r.tokenFile = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(r.tokenFile, []byte("a.projected.token"), 0o600); err != nil {
		t.Fatalf("write the projected token's file: %v", err)
	}
	r.makeCatchupStores(t)
	return r
}

// keepPositions gives envoy_session_positions keep, its age: production keeps a position for
// ENVOY_NOTIFICATIONS' age, and the checks shorten both alike.
func keepPositions(t *testing.T, ops fanouttest.Operators, keep time.Duration) {
	t.Helper()
	stream := "KV_" + native.PositionsBucket
	js := ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s's settings: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.MaxAge, cfg.Duplicates = keep, min(cfg.Duplicates, keep)
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("give %s the age %s: %v", stream, keep, err)
	}
}

// startCipher starts the stand-in of Cipher, which answers each project of
// GET /v1/project-repositories with no repository and every other path, Dispatch's membership
// answer among them, 404, and answers its base URL.
func startCipher(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.ProjectRepositoriesResponse{Project: r.URL.Query().Get("project"), Repositories: []string{}})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// FanoutOptions are holder's service options on the rig: the rig's partition count, a Batch of 16
// and a context cap of 8, ENVOY_FANOUT_MARKS on with each of the rig's owners declared, partition 0's
// authority writer reading Project from the Cipher stand-in each half second, a quarter-second
// contention, the copies' Nats-TTL, the absence bound and the mark work's times at the checks'
// settings, the fence refresh and the authority rewrite at a third of ENVOY_NOTIFICATIONS' age, as
// production's 24 hours are of its 72, so neither the copy fence nor an authority key's newest
// record ages out of the shortened stream, the marks-on object's stand-in, and each other time at
// the spec's constant.
func (r *Rig) FanoutOptions(holder string) service.Options {
	return service.Options{
		Settings: service.Values{
			Holder:            holder,
			Partitions:        r.partitions,
			Batch:             16,
			ContextCap:        catchupContextCap,
			Projects:          []string{Project},
			CipherURL:         r.cipherURL,
			CipherTokenFile:   r.tokenFile,
			DispatchURL:       r.cipherURL,
			DispatchTokenFile: r.tokenFile,
			DrainLimit:        30 * time.Second,
			Marks:             true,
			OwnerLanes:        append([]string{nativeaccounts.RigOwner}, r.owners...),
		},
		CopyTTL:               r.Settings.CopyTTL,
		CheckpointEvery:       store.CheckpointEvery,
		LivenessEvery:         store.LivenessEvery,
		ContendEvery:          250 * time.Millisecond,
		FenceRefreshEvery:     r.Settings.NotificationsAge / 3,
		AuthorityPassEvery:    500 * time.Millisecond,
		AuthorityRewriteEvery: r.Settings.NotificationsAge / 3,
		AbsenceBound:          r.Settings.AbsenceBound,
		Marks: &service.MarksOptions{
			Object:               r.object,
			RewakeInterval:       r.Settings.ReWake,
			EndKeyKeep:           r.Settings.EndKeyKeep,
			EndedStreamAge:       r.Settings.NotificationsAge,
			TombstoneKeep:        r.Settings.TombstoneKeep,
			UnreadablePurgeAfter: r.Settings.IdentityPurge,
			RestoredRecordWindow: r.Settings.RestoredWindow,
		},
	}
}

// Fanout is one running replica of fan-out on the rig, on a storage connection to its member
// dialled as a deployment dials it and a pinned connection, both through Proxy.
type Fanout struct {
	*service.Service
	Holder string
	Proxy  *testnats.Proxy
	conn   *natsgo.Conn
	once   sync.Once

	mu     sync.Mutex
	owners map[uint32]*scan.Partition
}

// StartFanout runs the service of opts on member until the test ends or the case stops it. Each of
// its owners' turns records that owner's partition (Owner) before opts' own Turn hook runs. Each of
// prepare runs on the replica's proxy before the service starts, so a rule it sets meets the
// replica's first request.
func (r *Rig) StartFanout(t *testing.T, member int, opts service.Options, prepare ...func(*testnats.Proxy)) *Fanout {
	t.Helper()
	var conn *natsgo.Conn
	var proxy *testnats.Proxy
	if r.fanoutTrace == nil {
		conn, proxy = r.DialStorage(t, member)
	} else {
		conn, proxy = r.ConnectFanout(t, member,
			func(options *natsgo.Options) error { options.AllowReconnect = true; return nil },
			natsgo.MaxReconnects(-1), natsgo.ReconnectWait(time.Second), natsgo.CustomInboxPrefix(store.InboxPrefix),
			r.fanoutTrace.DialerFor("storage:"+opts.Settings.Holder))
	}
	for _, p := range prepare {
		p(proxy)
	}
	if r.fanoutTrace == nil {
		opts.Pinned = r.KeepPinned(t, proxy.URL())
	} else {
		opts.Pinned = r.KeepPinnedTraced(t, r.fanoutTrace, proxy.URL())
	}
	f := &Fanout{Holder: opts.Settings.Holder, Proxy: proxy, conn: conn, owners: map[uint32]*scan.Partition{}}
	turn := opts.HoldHooks.Turn
	opts.HoldHooks.Turn = func(ctx context.Context, partition uint32, p *scan.Partition) {
		f.mu.Lock()
		f.owners[partition] = p
		f.mu.Unlock()
		if turn != nil {
			turn(ctx, partition, p)
		}
	}
	s, err := service.Run(conn, opts)
	if err != nil {
		t.Fatalf("run fan-out's service of %s: %v", opts.Settings.Holder, err)
	}
	f.Service = s
	t.Cleanup(func() { f.Stop(t) })
	return f
}

// Owner is the owner of partition whose turn ran last on f; nil before any.
func (f *Fanout) Owner(partition uint32) *scan.Partition {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owners[partition]
}

// Stop drains the replica, as a deployment's stop does, once.
func (f *Fanout) Stop(t *testing.T) {
	t.Helper()
	f.once.Do(func() {
		f.Proxy.Restore()
		if err := f.Drain(testnats.Context(t)); err != nil {
			t.Errorf("drain fan-out's service of %s: %v", f.Holder, err)
		}
		f.conn.Close()
	})
}

// AwaitMarksOn waits until f runs every partition of the rig, marks-reconciled in envoy_fanout
// names the current identities of envoy_session_marks and envoy_fanout, which partition 0 writes
// once every owner key records a current gate, and each partition's marks gate answers On, which
// its reconcile's next pass after that write opens: a mark stored before then gets no answer until
// the owner's retry, and the rig's marks are each published once (Mark).
func (r *Rig) AwaitMarksOn(t *testing.T, f *Fanout) {
	t.Helper()
	want := make([]uint32, r.partitions)
	for p := range want {
		want[p] = uint32(p)
	}
	testwait.Until(t, f.Holder+" to run every partition", func() ([]uint32, bool) {
		owned := f.Owned()
		return owned, slices.Equal(owned, want)
	})
	marks, fanout := r.StreamIdentity(t, "KV_"+native.MarksBucket), r.StreamIdentity(t, "KV_"+native.FanoutBucket)
	testwait.Until(t, "marks-reconciled to name envoy_session_marks' "+marks+" and envoy_fanout's "+fanout, func() (native.MarksReconciled, bool) {
		msg, err := r.Ops.Leader("KV_"+native.FanoutBucket).LastBySubject(testnats.Context(t), "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+native.MarksReconciledKey)
		if err != nil || natsgo.Header(msg.Header).Get("KV-Operation") != "" {
			return native.MarksReconciled{}, false
		}
		rec, err := native.DecodeMarksReconciled(msg.Data)
		return rec, err == nil && rec.MarksStreamID == marks && rec.FanoutStreamID == fanout
	})
	testwait.Until(t, f.Holder+"'s marks gate to answer On in every partition", func() (map[uint32]scan.GateAnswer, bool) {
		answers := map[uint32]scan.GateAnswer{}
		on := true
		for _, p := range want {
			owner := f.Owner(p)
			if owner == nil {
				on = false
				continue
			}
			answers[p] = owner.MarksGate().MarksOn(testnats.Context(t))
			_, open := answers[p].(scan.On)
			on = on && open
		}
		return answers, on
	})
}

// AwaitRuns waits until f runs partition and the partition's marks gate there answers On, as after
// a takeover: f's reconcile opens the gate at its next pass once the owner key records its gate.
func (r *Rig) AwaitRuns(t *testing.T, f *Fanout, partition uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to run partition %d with its marks gate On", f.Holder, partition), func() (scan.GateAnswer, bool) {
		owner := f.Owner(partition)
		if owner == nil || !slices.Contains(f.Owned(), partition) {
			return nil, false
		}
		answer := owner.MarksGate().MarksOn(testnats.Context(t))
		_, on := answer.(scan.On)
		return answer, on
	})
}

// StreamIdentity is stream's identity, read at its leader.
func (r *Rig) StreamIdentity(t *testing.T, stream string) string {
	t.Helper()
	status, err := r.Ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
	if err != nil || status.ID == "" {
		t.Fatalf("read %s's identity: %q, %v", stream, status.ID, err)
	}
	return status.ID
}

// SessionIn is a session id of prefix in partition of the rig's partitions.
func (r *Rig) SessionIn(t *testing.T, prefix string, partition uint32) string {
	t.Helper()
	for n := range 10000 {
		sid := prefix + "_" + strconv.Itoa(n)
		if native.FanoutPartition(sid, r.partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session id of prefix %s falls in partition %d of %d", prefix, partition, r.partitions)
	return ""
}

// Context is session sid's context n, not yet registered: its token answer's authority is a
// person's scope over Project and, past n 1, project P<n> too, naming the rig's owner at binding.
func (r *Rig) Context(sid string, n int, binding uint64) *fanouttest.HeadContext {
	projects := []string{Project}
	if n > 1 {
		projects = append(projects, "P"+strconv.Itoa(n))
	}
	return r.Heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, projects, nativeaccounts.RigOwner, binding))
}

// Mark publishes the owner's mark of sid at n of binding on its mark subject, from the owner
// stand-in's connection, under a fresh publication id, its one header, and answers the id and the
// mark's sequence in ENVOY_NOTIFICATIONS, its P.
func (r *Rig) Mark(t *testing.T, sid string, binding, n uint64) (string, uint64) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	id := hex.EncodeToString(b[:])
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding})
	if err != nil {
		t.Fatalf("encode the mark of %s at N %d: %v", sid, n, err)
	}
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	js, err := jetstream.New(r.Owner.Conn())
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
	if err != nil || ack.Stream != bus.Stream || ack.Duplicate {
		t.Fatalf("store the mark of %s at N %d: %+v, %v", sid, n, ack, err)
	}
	return id, ack.Sequence
}

// LaneMessage is one message on an owner's lane, with the sequence and the stored time of its
// message in ENVOY_NOTIFICATIONS.
type LaneMessage struct {
	native.LaneMessage
	Seq  uint64
	Time time.Time
}

// Lane is every message on owner's lane, in the order stored.
func (r *Rig) Lane(t *testing.T, owner string) []LaneMessage {
	t.Helper()
	var out []LaneMessage
	for _, msg := range r.Messages(t, bus.Stream, native.OwnerWakePrefix+owner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("the message on %s's lane at %d does not decode: %v", owner, msg.Sequence, err)
		}
		out = append(out, LaneMessage{LaneMessage: m, Seq: msg.Sequence, Time: msg.Time})
	}
	return out
}

// LaneAnswer is one mark answer on an owner's lane, with the sequence and the stored time of its
// message in ENVOY_NOTIFICATIONS.
type LaneAnswer struct {
	native.MarkAnswer
	Seq  uint64
	Time time.Time
}

// AnswersTo is every answer on the rig owner's lane to sid's mark under publication id id, in the
// order stored.
func (r *Rig) AnswersTo(t *testing.T, sid, id string) []LaneAnswer {
	t.Helper()
	var out []LaneAnswer
	for _, a := range r.AnswersOf(t, nativeaccounts.RigOwner, sid) {
		if a.Echo.PublicationID == id {
			out = append(out, a)
		}
	}
	return out
}

// AnswersOf is every mark answer on owner's lane to a mark of sid, in the order stored.
func (r *Rig) AnswersOf(t *testing.T, owner, sid string) []LaneAnswer {
	t.Helper()
	var out []LaneAnswer
	for _, m := range r.Lane(t, owner) {
		if a := m.MarkAnswer; a != nil && a.Session == sid {
			out = append(out, LaneAnswer{MarkAnswer: *a, Seq: m.Seq, Time: m.Time})
		}
	}
	return out
}

// LaneEnd is one end answer on an owner's lane, with the sequence and the stored time of its
// message in ENVOY_NOTIFICATIONS.
type LaneEnd struct {
	native.EndAnswer
	Seq  uint64
	Time time.Time
}

// EndAnswersOf is every end answer on owner's lane to an end of sid, in the order stored.
func (r *Rig) EndAnswersOf(t *testing.T, owner, sid string) []LaneEnd {
	t.Helper()
	var out []LaneEnd
	for _, m := range r.Lane(t, owner) {
		if a := m.EndAnswer; a != nil && a.Session == sid {
			out = append(out, LaneEnd{EndAnswer: *a, Seq: m.Seq, Time: m.Time})
		}
	}
	return out
}

// AwaitAnswer waits for the rig owner's answer to sid's mark under publication id id, its first.
func (r *Rig) AwaitAnswer(t *testing.T, sid, id string) LaneAnswer {
	t.Helper()
	return testwait.Until(t, "the answer to "+sid+"'s mark under "+id, func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, sid, id)
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
}

// RetirementRequests are the retirement requests fan-out's owners stored for sid's contexts on its
// partition's retire subject in ENVOY_NOTIFICATIONS, in the order stored: catch-up commits each, so
// a case that runs no catch-up reads fan-out's requests themselves.
func (r *Rig) RetirementRequests(t *testing.T, sid string) []listenerwire.CatchupOwnerRetirementRequest {
	t.Helper()
	var out []listenerwire.CatchupOwnerRetirementRequest
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(uint64(native.FanoutPartition(sid, r.partitions)))) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("the retirement request at %d does not decode: %v", msg.Sequence, err)
		}
		if req.SessionID == sid {
			out = append(out, req)
		}
	}
	return out
}

// WakesOf are the stored times of the wakes of sid on owner's lane, in the order stored.
func (r *Rig) WakesOf(t *testing.T, owner, sid string) []time.Time {
	t.Helper()
	var out []time.Time
	for _, m := range r.Lane(t, owner) {
		if w := m.MarkedMail; w != nil && w.Session == sid {
			out = append(out, m.Time)
		}
	}
	return out
}

// MarkSources are the seqs in ENVOY_NOTIFICATIONS of owner's marks of sid, by publication id: each
// mark's P.
func (r *Rig) MarkSources(t *testing.T, owner, sid string) map[string]uint64 {
	t.Helper()
	subject, err := native.MarkSubject(owner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	out := map[string]uint64{}
	for _, msg := range r.Messages(t, bus.Stream, subject) {
		out[natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader)] = msg.Sequence
	}
	return out
}

// Messages are stream's messages on subject, read at its leader, in sequence order.
func (r *Rig) Messages(t *testing.T, stream, subject string) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := r.Ops.Leader(stream).NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

// Mailbox is c's mailbox in ENVOY_MAILBOXES, its copies and markers, without the term markers that
// fan-out's mailbox fence writes.
func (r *Rig) Mailbox(t *testing.T, c *fanouttest.HeadContext) []bus.SubjectMessage {
	t.Helper()
	subject, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the mailbox subject of %s/%s: %v", c.SID, c.Ctx, err)
	}
	return fanouttest.ApplicationMailboxItems(t, r.Messages(t, native.MailboxStream, subject))
}

// Items are c's mailbox's items in order: each marker by its kind and each copy as "copy <the
// source's sequence>".
func (r *Rig) Items(t *testing.T, c *fanouttest.HeadContext) []string {
	t.Helper()
	var out []string
	for _, msg := range r.Mailbox(t, c) {
		header := natsgo.Header(msg.Header)
		if marker := header.Get(native.HeaderMarker); marker != "" {
			out = append(out, marker)
			continue
		}
		out = append(out, CopyOf(header.Get(native.HeaderSourceSeq)))
	}
	return out
}

// CopyOf is the item of a copy of the source at seq (Items).
func CopyOf[S uint64 | string](seq S) string { return fmt.Sprint("copy ", seq) }

// AwaitItems waits until c's mailbox holds exactly want.
func (r *Rig) AwaitItems(t *testing.T, what string, c *fanouttest.HeadContext, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: %s's mailbox in its context %s to hold %v", what, c.SID, c.Ctx, want), func() ([]string, bool) {
		got := r.Items(t, c)
		return got, slices.Equal(got, want)
	})
}

// Checkpoint is partition's checkpoint in envoy_fanout, the source it records itself past; 0 for
// none.
func (r *Rig) Checkpoint(t *testing.T, partition uint32) uint64 {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint.SourceSeq
}

// ContextValue is c's value in envoy_fanout, false for none.
func (r *Rig) ContextValue(t *testing.T, c *fanouttest.HeadContext) (listenerwire.FanoutContextState, bool) {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+store.ContextPrefix(native.FanoutPartition(c.SID, r.partitions))+c.SID+"."+c.Ctx
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutContextState{}, false
	}
	if err != nil {
		t.Fatalf("read the value of %s/%s at the leader: %v", c.SID, c.Ctx, err)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
	if err != nil {
		t.Fatalf("decode the value of %s/%s: %v", c.SID, c.Ctx, err)
	}
	return value, true
}

// Record is sid's record in envoy_session_marks, read at its leader; false for none.
func (r *Rig) Record(t *testing.T, sid string) (native.MarkRecord, bool) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	if errors.Is(err, bus.ErrNoMessage) || err == nil && natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return native.MarkRecord{}, false
	}
	if err != nil {
		t.Fatalf("read the record of %s at the leader: %v", sid, err)
	}
	rec, err := native.DecodeMarkRecord(msg.Data)
	if err != nil {
		t.Fatalf("decode the record of %s: %v", sid, err)
	}
	return rec, true
}

// position is what the stand-in of a session's library wrote of one context's position: its
// writer and each handled mailbox sequence with the time its write began.
type position struct {
	writer  *fanouttest.PositionWriter
	handled []handledAt
}

type handledAt struct {
	seq uint64
	at  time.Time
}

// positionOf is c's position as the stand-in of its session's library writes it, made at its first
// write.
func (r *Rig) positionOf(t *testing.T, c *fanouttest.HeadContext) *position {
	t.Helper()
	key := c.SID + "/" + c.Ctx
	r.mu.Lock()
	p := r.positions[key]
	r.mu.Unlock()
	if p != nil {
		return p
	}
	mailbox, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the mailbox subject of %s/%s: %v", c.SID, c.Ctx, err)
	}
	writer := fanouttest.NewPositionWriter(t, r.Ops, c.SID, c.Ctx, mailbox, r.StreamIdentity(t, native.MailboxStream), r.StreamIdentity(t, bus.Stream))
	r.mu.Lock()
	defer r.mu.Unlock()
	if p = r.positions[key]; p == nil {
		p = &position{writer: writer}
		r.positions[key] = p
	}
	return p
}

// Registered writes c's position in envoy_session_positions as registered, as the session's library
// writes it once its registration took effect, and returns the write's sequence.
func (r *Rig) Registered(t *testing.T, c *fanouttest.HeadContext) uint64 {
	t.Helper()
	return r.positionOf(t, c).writer.Write(t, func(*native.NativePosition) {})
}

// Handle writes c's position in envoy_session_positions as handled through msg, a copy in c's
// mailbox, as the session's library writes it once its agent handled the copy.
func (r *Rig) Handle(t *testing.T, c *fanouttest.HeadContext, msg bus.SubjectMessage) {
	t.Helper()
	source, err := strconv.ParseUint(natsgo.Header(msg.Header).Get(native.HeaderSourceSeq), 10, 64)
	if err != nil {
		t.Fatalf("the message at %d in %s/%s's mailbox names no source: %v", msg.Sequence, c.SID, c.Ctx, err)
	}
	notifications := r.StreamIdentity(t, bus.Stream)
	p := r.positionOf(t, c)
	r.mu.Lock()
	p.handled = append(p.handled, handledAt{seq: msg.Sequence, at: time.Now()})
	r.mu.Unlock()
	p.writer.Write(t, func(np *native.NativePosition) {
		np.Outcome, np.ReadSeq, np.MailboxSeq, np.SourceStreamID, np.SourceSeq = native.OutcomeHandled, msg.Sequence, msg.Sequence, notifications, source
	})
}

// PositionKey is c's position key in envoy_session_positions, read at its leader: its last message,
// false where the bucket holds none, or its last message removes it.
func (r *Rig) PositionKey(t *testing.T, c *fanouttest.HeadContext) (bus.SubjectMessage, bool) {
	t.Helper()
	key, err := native.NativePositionKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the position key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	stream := "KV_" + native.PositionsBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.PositionsBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatalf("read the position key of %s/%s at the leader: %v", c.SID, c.Ctx, err)
	}
	return msg, natsgo.Header(msg.Header).Get("KV-Operation") == ""
}

// HandledBy is the highest mailbox sequence whose write as c's handled position (Handle) began at
// or before at: no reader can have read a higher one by then. 0 for none.
func (r *Rig) HandledBy(c *fanouttest.HeadContext, at time.Time) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var seq uint64
	if p := r.positions[c.SID+"/"+c.Ctx]; p != nil {
		for _, h := range p.handled {
			if !h.at.After(at) {
				seq = max(seq, h.seq)
			}
		}
	}
	return seq
}

// Copies are c's mailbox's copies, without its markers.
func (r *Rig) Copies(t *testing.T, c *fanouttest.HeadContext) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for _, msg := range r.Mailbox(t, c) {
		if natsgo.Header(msg.Header).Get(native.HeaderMarker) == "" {
			out = append(out, msg)
		}
	}
	return out
}

// Kept reports whether c's value in envoy_fanout holds it registered, with no retirement in force.
func (r *Rig) Kept(t *testing.T, c *fanouttest.HeadContext) (listenerwire.FanoutContextState, bool) {
	t.Helper()
	value, ok := r.ContextValue(t, c)
	return value, ok && value.Status == listenerwire.FanoutContextStatusRegistered && value.RetiredSeq == nil
}

// Scrape is f's /metrics: each sample's value by its name and labels as the exposition text spells
// them, `name` or `name{label="value"}`.
func (f *Fanout) Scrape(t *testing.T) map[string]float64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	f.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s's /metrics answered %d", f.Holder, recorder.Code)
	}
	out := map[string]float64{}
	for line := range strings.Lines(recorder.Body.String()) {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatalf("%s's /metrics line %q holds no value: %v", f.Holder, line, err)
		}
		out[fields[0]] = value
	}
	return out
}
