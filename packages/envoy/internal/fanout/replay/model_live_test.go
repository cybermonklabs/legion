//go:build natslive

package replay_test

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/modelreplay"
)

// modelSrc is one record of the model's ENVOY_NOTIFICATIONS (promise's Src): kind "msg" with a
// topic, "follow", "register" with its topics, "retire" naming the record its writer read, or
// "pass"; rev is a registration's revision of its head, its own position where it was committed
// and the lost one's where the source landed it again after a restore; term is the fan-out term
// that wrote it under the copy fence, 0 for a record catch-up or a producer stores; at is the
// epoch a repository source or a pass was stored in; a pass's ok, covered and nid are its decided
// fields (passFields); lost marks a record a restore of the stream lost.
type modelSrc struct {
	kind, ctx, topic string
	topics           []string
	rev, named       int
	ok               bool
	term             int
	at, covered, nid int
	lost             bool
}

// passFields are a pass's decided fields as the model keeps them, which its copy in ENVOY_CONTROL
// carries too (promise's decided): whether it names P read, the epoch of the newest record it
// covered, BEFORE_RUN for one before the run, and the identity of ENVOY_NOTIFICATIONS it names, 1
// before the run's restore of it and 2 after.
type passFields struct {
	ok           bool
	covered, nid int
}

func (s modelSrc) fields() passFields { return passFields{ok: s.ok, covered: s.covered, nid: s.nid} }

// beforeRun is the model's BEFORE_RUN: the epoch of the pass that put the authority profile's set
// in force, stored before the run's first record.
const beforeRun = -1

// modelItem is one message of the model's ENVOY_MAILBOXES (promise's Item); nid is the identity
// of ENVOY_NOTIFICATIONS fan-out read a repository source under, on its copy or
// repository_withheld marker, and 0 on any other message.
type modelItem struct {
	ctx, kind string
	src       int
	term, nid int
	expired   bool
}

// modelProc is one fan-out process of a term (promise's Proc).
type modelProc struct {
	role      string
	cur, orev int
}

// modelFence is a fence's term and the length of its stream when that term installed it.
type modelFence struct{ term, at int }

// modelFanout is the model's fanout record, with the mailbox fence in force, which the model keeps
// in ENVOY_MAILBOXES (promise's mboxFence); control is ENVOY_CONTROL's pass copies, oldest first,
// and passing the term whose writer holds a pass between its copy and its pass record, 0 for none.
type modelFanout struct {
	ownerTerm            int
	ownerPhase           string
	ownerRev             int
	cpSeq                int
	copyFence, mboxFence modelFence
	procs                map[int]modelProc
	acked                int
	copied               []int
	rebuildAt, rebuildTo int
	control              []modelSrc
	passing              int
}

// modelState is one state of a trace as the replay reads it: the action that led to it and the
// nondeterministic values it picked, the base profile of the run, the clock, both streams and the
// fanout record.
type modelState struct {
	index   int
	action  string
	picks   modelreplay.Record
	profile string
	now     int
	stream  []modelSrc
	sid     int
	items   []modelItem
	fanout  modelFanout
}

// decodeState reads a trace state of the model.
func decodeState(s modelreplay.State) (modelState, error) {
	d := decoder{}
	st := modelState{index: s.Index, action: s.Action, picks: s.NondetPicks}
	env := d.record(s.Vars["env"], "env")
	st.profile = baseProfile(d.str(env["profile"], "env.profile"))
	st.now = d.int(env["now"], "env.now")
	for i, v := range d.list(s.Vars["stream"], "stream") {
		st.stream = append(st.stream, d.src(v, fmt.Sprintf("stream[%d]", i)))
	}
	mailbox := d.record(s.Vars["mailbox"], "mailbox")
	st.sid = d.int(mailbox["sid"], "mailbox.sid")
	st.fanout.mboxFence = modelFence{term: 0, at: -1}
	for _, v := range d.list(mailbox["fences"], "mailbox.fences") {
		r := d.record(v, "mailbox fence")
		st.fanout.mboxFence = modelFence{term: d.int(r["term"], "fence.term"), at: d.int(r["at"], "fence.at")}
	}
	for i, v := range d.list(mailbox["items"], "mailbox.items") {
		r := d.record(v, fmt.Sprintf("items[%d]", i))
		st.items = append(st.items, modelItem{
			ctx: d.str(r["ctx"], "ctx"), kind: d.str(r["kind"], "kind"), src: d.int(r["src"], "src"),
			term: d.int(r["term"], "term"), nid: d.int(r["nid"], "nid"), expired: d.bool(r["expired"], "expired"),
		})
	}
	f := d.record(s.Vars["fanout"], "fanout")
	owner := d.record(f["owner"], "fanout.owner")
	cp := d.record(f["cp"], "fanout.cp")
	fence := func(v modelreplay.Value, what string) modelFence {
		r := d.record(v, what)
		return modelFence{term: d.int(r["term"], what+".term"), at: d.int(r["at"], what+".at")}
	}
	copyFence := modelFence{term: 0, at: -1}
	for _, v := range d.list(f["copyFences"], "copyFences") {
		copyFence = fence(v, "copy fence")
	}
	st.fanout = modelFanout{
		ownerTerm: d.int(owner["term"], "owner.term"), ownerPhase: d.str(owner["phase"], "owner.phase"),
		ownerRev: d.int(owner["rev"], "owner.rev"), cpSeq: d.int(cp["seq"], "cp.seq"),
		copyFence: copyFence, mboxFence: st.fanout.mboxFence,
		procs: map[int]modelProc{}, acked: d.int(f["acked"], "acked"),
		rebuildAt: d.int(f["rebuildAt"], "rebuildAt"), rebuildTo: d.int(f["rebuildTo"], "rebuildTo"),
		passing: d.int(d.record(f["passing"], "fanout.passing")["term"], "passing.term"),
	}
	for i, v := range d.list(f["control"], "fanout.control") {
		st.fanout.control = append(st.fanout.control, d.src(v, fmt.Sprintf("control[%d]", i)))
	}
	for _, e := range d.mapOf(f["procs"], "procs") {
		r := d.record(e.Value, "proc")
		st.fanout.procs[d.int(e.Key, "proc term")] = modelProc{
			role: d.str(r["role"], "role"), cur: d.int(r["cur"], "cur"), orev: d.int(r["orev"], "orev"),
		}
	}
	for _, v := range d.set(f["copied"], "copied") {
		st.fanout.copied = append(st.fanout.copied, d.int(v, "copied"))
	}
	slices.Sort(st.fanout.copied)
	return st, d.err
}

// baseProfiles are the model's profiles that are no split of another (promise's PROFILES less
// SPLITS).
var baseProfiles = []string{
	"window", "takeover", "move", "restore", "notificationsRestore", "restartRestore", "restartFanoutRestore",
	"authority", "notificationsRestoreAuthority", "absence",
}

// baseProfile is the profile split p is of, the one every rule but the menu and the restore's
// limits reads (promise's baseOf): each split's name begins with its base's, so it is the longest
// base profile p begins with, and p where none does.
func baseProfile(p string) string {
	base := p
	for _, b := range baseProfiles {
		if strings.HasPrefix(p, b) && (base == p || len(b) > len(base)) {
			base = b
		}
	}
	return base
}

// pick is the value a state's action picked for name, which Quint records as Some(value).
func (s modelState) pick(name string) (modelreplay.Value, error) {
	v, ok := s.picks[name]
	if !ok {
		return nil, fmt.Errorf("the action %s picked no %s", s.action, name)
	}
	if some, ok := v.(modelreplay.Variant); ok {
		if some.Tag != "Some" {
			return nil, fmt.Errorf("the action %s picked %s %s", s.action, some.Tag, name)
		}
		return some.Value, nil
	}
	return v, nil
}

// pickInt is the integer the state's action picked for name.
func (s modelState) pickInt(name string) (int, error) {
	v, err := s.pick(name)
	if err != nil {
		return 0, err
	}
	d := decoder{}
	n := d.int(v, name)
	return n, d.err
}

// decoder reads ITF values of the shapes the model declares, keeping the first mismatch.
type decoder struct{ err error }

func (d *decoder) fail(what string, v modelreplay.Value) {
	if d.err == nil {
		d.err = fmt.Errorf("model state: %s is %T %v, not of the model's shape", what, v, v)
	}
}

func (d *decoder) record(v modelreplay.Value, what string) modelreplay.Record {
	r, ok := v.(modelreplay.Record)
	if !ok {
		d.fail(what, v)
	}
	return r
}

// src reads a record of the model's ENVOY_NOTIFICATIONS, or a copy of ENVOY_CONTROL, which has its
// shape.
func (d *decoder) src(v modelreplay.Value, what string) modelSrc {
	r := d.record(v, what)
	src := modelSrc{
		kind: d.str(r["kind"], what+".kind"), ctx: d.str(r["ctx"], what+".ctx"), topic: d.str(r["topic"], what+".topic"),
		rev: d.int(r["rev"], what+".rev"), named: d.int(r["named"], what+".named"), ok: d.bool(r["ok"], what+".ok"),
		term: d.int(r["term"], what+".term"), at: d.int(r["at"], what+".at"), covered: d.int(r["covered"], what+".covered"),
		nid: d.int(r["nid"], what+".nid"), lost: d.bool(r["lost"], what+".lost"),
	}
	for _, topic := range d.set(r["topics"], what+".topics") {
		src.topics = append(src.topics, d.str(topic, what+".topic"))
	}
	slices.Sort(src.topics)
	return src
}

func (d *decoder) list(v modelreplay.Value, what string) modelreplay.List {
	l, ok := v.(modelreplay.List)
	if !ok {
		d.fail(what, v)
	}
	return l
}

func (d *decoder) set(v modelreplay.Value, what string) modelreplay.Set {
	s, ok := v.(modelreplay.Set)
	if !ok {
		d.fail(what, v)
	}
	return s
}

func (d *decoder) mapOf(v modelreplay.Value, what string) modelreplay.Map {
	m, ok := v.(modelreplay.Map)
	if !ok {
		d.fail(what, v)
	}
	return m
}

func (d *decoder) str(v modelreplay.Value, what string) string {
	s, ok := v.(string)
	if !ok {
		d.fail(what, v)
	}
	return s
}

func (d *decoder) bool(v modelreplay.Value, what string) bool {
	b, ok := v.(bool)
	if !ok {
		d.fail(what, v)
	}
	return b
}

func (d *decoder) int(v modelreplay.Value, what string) int {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() {
		d.fail(what, v)
		return 0
	}
	return int(n.Int64())
}
