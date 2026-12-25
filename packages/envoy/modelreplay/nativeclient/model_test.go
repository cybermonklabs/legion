package nativeclient

import (
	"fmt"
	"math/big"
	"slices"

	"github.com/sjawhar/envoy/modelreplay"
)

// The delivery-promise model's state, decoded from one ITF state into Go values, and the few
// definitions of the model's module promise that the replay reads (inForce, registrationOf, pred,
// actPoint). Each keeps the model's name and is a transcription of its Quint definition, so a
// reader can check one against the other.

// never is the model's NEVER: an activation point no read reaches.
const never = 1000

// noRestore is the model's NO_RESTORE: the restoredThrough of an identity no restore created.
const noRestore = -1

// contexts are the model's CONTEXTS in COPY_ORDER.
var contexts = []string{"O", "N", "R"}

// sessionOf is the model's sessionOf.
func sessionOf(c string) string {
	if c == "R" {
		return "s2"
	}
	return "s1"
}

// record is one record of ENVOY_NOTIFICATIONS (the model's Src) at its position, its list index
// plus one.
type record struct {
	kind, ctx, topic     string
	named, term, at, rev int
	lost                 bool
}

// mailboxItem is one message of ENVOY_MAILBOXES (the model's Item) at its mailbox sequence, its
// list index plus one.
type mailboxItem struct {
	ctx, kind string
	src       int
	cover     []int
	at        int
	expired   bool
}

// clientState is the model's Client record of one context.
type clientState struct {
	st                                                   string
	sid, restoredThrough, floor, mseq, rseq, reg, srcSeq int
	reading, gapFlag                                     bool
	accAt, offAt                                         int
	live                                                 []int
}

// fateKey is a key of the model's fate map: a session and a source position.
type fateKey struct {
	session string
	src     int
}

// modelState is one state of a trace.
type modelState struct {
	index   int
	action  string
	picks   modelreplay.Record
	profile string
	now     int
	stream  []record
	sid     int
	items   []mailboxItem
	clients map[string]clientState
	fate    map[fateKey]string
}

func decodeState(s modelreplay.State) (*modelState, error) {
	m := &modelState{index: s.Index, action: s.Action, picks: s.NondetPicks, clients: map[string]clientState{}, fate: map[fateKey]string{}}
	env, err := recordOf(s.Vars["env"], "env")
	if err != nil {
		return nil, err
	}
	if m.profile, err = stringOf(env["profile"], "env.profile"); err != nil {
		return nil, err
	}
	if m.now, err = intOf(env["now"], "env.now"); err != nil {
		return nil, err
	}
	stream, err := listOf(s.Vars["stream"], "stream")
	if err != nil {
		return nil, err
	}
	for i, v := range stream {
		r, err := decodeRecord(v, fmt.Sprintf("stream[%d]", i))
		if err != nil {
			return nil, err
		}
		m.stream = append(m.stream, r)
	}
	mailbox, err := recordOf(s.Vars["mailbox"], "mailbox")
	if err != nil {
		return nil, err
	}
	if m.sid, err = intOf(mailbox["sid"], "mailbox.sid"); err != nil {
		return nil, err
	}
	items, err := listOf(mailbox["items"], "mailbox.items")
	if err != nil {
		return nil, err
	}
	for i, v := range items {
		it, err := decodeItem(v, fmt.Sprintf("mailbox.items[%d]", i))
		if err != nil {
			return nil, err
		}
		m.items = append(m.items, it)
	}
	clients, ok := s.Vars["clients"].(modelreplay.Map)
	if !ok {
		return nil, fmt.Errorf("expected an ITF map for clients, got %v", s.Vars["clients"])
	}
	for _, e := range clients {
		c, err := stringOf(e.Key, "a clients key")
		if err != nil {
			return nil, err
		}
		k, err := decodeClient(e.Value, "clients."+c)
		if err != nil {
			return nil, err
		}
		m.clients[c] = k
	}
	for _, c := range contexts {
		if _, ok := m.clients[c]; !ok {
			return nil, fmt.Errorf("clients holds no context %s", c)
		}
	}
	fate, ok := s.Vars["fate"].(modelreplay.Map)
	if !ok {
		return nil, fmt.Errorf("expected an ITF map for fate, got %v", s.Vars["fate"])
	}
	for _, e := range fate {
		key, ok := e.Key.(modelreplay.Tuple)
		if !ok || len(key) != 2 {
			return nil, fmt.Errorf("expected a (session, position) tuple as a fate key, got %v", e.Key)
		}
		session, err := stringOf(key[0], "a fate key's session")
		if err != nil {
			return nil, err
		}
		src, err := intOf(key[1], "a fate key's position")
		if err != nil {
			return nil, err
		}
		outcome, err := stringOf(e.Value, "a fate outcome")
		if err != nil {
			return nil, err
		}
		m.fate[fateKey{session, src}] = outcome
	}
	return m, nil
}

func decodeRecord(v modelreplay.Value, where string) (record, error) {
	rec, err := recordOf(v, where)
	if err != nil {
		return record{}, err
	}
	var r record
	for _, f := range []struct {
		name string
		dst  *string
	}{{"kind", &r.kind}, {"ctx", &r.ctx}, {"topic", &r.topic}} {
		if *f.dst, err = stringOf(rec[f.name], where+"."+f.name); err != nil {
			return record{}, err
		}
	}
	for _, f := range []struct {
		name string
		dst  *int
	}{{"named", &r.named}, {"term", &r.term}, {"at", &r.at}, {"rev", &r.rev}} {
		if *f.dst, err = intOf(rec[f.name], where+"."+f.name); err != nil {
			return record{}, err
		}
	}
	if r.lost, err = boolOf(rec["lost"], where+".lost"); err != nil {
		return record{}, err
	}
	return r, nil
}

func decodeItem(v modelreplay.Value, where string) (mailboxItem, error) {
	rec, err := recordOf(v, where)
	if err != nil {
		return mailboxItem{}, err
	}
	var it mailboxItem
	if it.ctx, err = stringOf(rec["ctx"], where+".ctx"); err != nil {
		return mailboxItem{}, err
	}
	if it.kind, err = stringOf(rec["kind"], where+".kind"); err != nil {
		return mailboxItem{}, err
	}
	if it.src, err = intOf(rec["src"], where+".src"); err != nil {
		return mailboxItem{}, err
	}
	if it.at, err = intOf(rec["at"], where+".at"); err != nil {
		return mailboxItem{}, err
	}
	if it.expired, err = boolOf(rec["expired"], where+".expired"); err != nil {
		return mailboxItem{}, err
	}
	cover, ok := rec["cover"].(modelreplay.Set)
	if !ok {
		return mailboxItem{}, fmt.Errorf("expected an ITF set for %s.cover, got %v", where, rec["cover"])
	}
	for _, c := range cover {
		i, err := intOf(c, where+".cover")
		if err != nil {
			return mailboxItem{}, err
		}
		it.cover = append(it.cover, i)
	}
	slices.Sort(it.cover)
	return it, nil
}

func decodeClient(v modelreplay.Value, where string) (clientState, error) {
	rec, err := recordOf(v, where)
	if err != nil {
		return clientState{}, err
	}
	var k clientState
	if k.st, err = stringOf(rec["st"], where+".st"); err != nil {
		return clientState{}, err
	}
	for _, f := range []struct {
		name string
		dst  *int
	}{{"sid", &k.sid}, {"restoredThrough", &k.restoredThrough}, {"floor", &k.floor}, {"mseq", &k.mseq}, {"rseq", &k.rseq}, {"reg", &k.reg}, {"srcSeq", &k.srcSeq}, {"accAt", &k.accAt}, {"offAt", &k.offAt}} {
		if *f.dst, err = intOf(rec[f.name], where+"."+f.name); err != nil {
			return clientState{}, err
		}
	}
	if k.reading, err = boolOf(rec["reading"], where+".reading"); err != nil {
		return clientState{}, err
	}
	if k.gapFlag, err = boolOf(rec["gapFlag"], where+".gapFlag"); err != nil {
		return clientState{}, err
	}
	live, err := listOf(rec["live"], where+".live")
	if err != nil {
		return clientState{}, err
	}
	for _, q := range live {
		i, err := intOf(q, where+".live")
		if err != nil {
			return clientState{}, err
		}
		k.live = append(k.live, i)
	}
	return k, nil
}

func recordOf(v modelreplay.Value, where string) (modelreplay.Record, error) {
	r, ok := v.(modelreplay.Record)
	if !ok {
		return nil, fmt.Errorf("expected an ITF record for %s, got %v", where, v)
	}
	return r, nil
}

func listOf(v modelreplay.Value, where string) (modelreplay.List, error) {
	l, ok := v.(modelreplay.List)
	if !ok {
		return nil, fmt.Errorf("expected an ITF list for %s, got %v", where, v)
	}
	return l, nil
}

func stringOf(v modelreplay.Value, where string) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("expected a string for %s, got %v", where, v)
	}
	return s, nil
}

func boolOf(v modelreplay.Value, where string) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("expected a bool for %s, got %v", where, v)
	}
	return b, nil
}

func intOf(v modelreplay.Value, where string) (int, error) {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() || n.Int64() < -never || n.Int64() > 1<<31 {
		return 0, fmt.Errorf("expected a small integer for %s, got %v", where, v)
	}
	return int(n.Int64()), nil
}

// pick is the value of the nondeterministic pick name, which the state's action took.
func (m *modelState) pick(name string) (modelreplay.Value, bool) {
	v, ok := m.picks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		return nil, false
	}
	return v.Value, true
}

// pickedContext is the context a client action took, its pick c.
func (m *modelState) pickedContext() (string, error) {
	v, ok := m.pick("c")
	if !ok {
		return "", fmt.Errorf("action %s picked no context", m.action)
	}
	c, err := stringOf(v, "pick c")
	if err != nil || !slices.Contains(contexts, c) {
		return "", fmt.Errorf("action %s picked %v, no context of the model", m.action, v)
	}
	return c, nil
}

// initialTopics is the model's initialTopics(profile, c): the topics a profile starts context c
// with, as the source subjects a registration of the context names.
func initialTopics(profile, c string) []string {
	switch {
	case profile == "window" && c != "N":
		return []string{originSubject("A")}
	case profile == "authority" && c == "R":
		return []string{originSubject("G")}
	case profile != "window" && profile != "authority" && c == "O":
		return []string{originSubject("A")}
	}
	return nil
}

// initiallyRegistered is the model's initialTopics(profile, c) != Set(): the contexts a profile
// starts with, registered at the start.
func (m *modelState) initiallyRegistered(c string) bool {
	return len(initialTopics(m.profile, c)) > 0
}

func isContextRecord(r record) bool {
	return r.kind == "register" || r.kind == "follow" || r.kind == "retire"
}

// inForce is the model's inForce(everything, c, before): the record in force on c's context
// subject among the records below position before, with its position.
func (m *modelState) inForce(c string, before int) (string, int) {
	kind, pos, last := "none", 0, 0
	if m.initiallyRegistered(c) {
		kind = "init"
	}
	for j := 1; j < before && j <= len(m.stream); j++ {
		r := m.stream[j-1]
		switch {
		case r.ctx != c || !isContextRecord(r):
		case r.kind == "retire" && r.term > 0 && r.named != last:
			last = j
		default:
			kind, pos, last = r.kind, j, j
		}
	}
	return kind, pos
}

// retirement is the position of the retirement record in force on c's context subject, 0 when
// the record in force is no retirement (the model's retiredInForce).
func (m *modelState) retirement(c string) int {
	kind, pos := m.inForce(c, len(m.stream)+1)
	if kind != "retire" {
		return 0
	}
	return pos
}

// registrationOf is the model's registrationOf: the position of c's newest registration record.
func (m *modelState) registrationOf(c string) int {
	g := 0
	for j, r := range m.stream {
		if r.kind == "register" && r.ctx == c {
			g = j + 1
		}
	}
	return g
}

// pred is the model's pred: the sequence of the message before q in c's own mailbox, or 0.
func (m *modelState) pred(c string, q int) int {
	p := 0
	for a := 0; a+1 < q && a < len(m.items); a++ {
		if m.items[a].ctx == c {
			p = a + 1
		}
	}
	return p
}

// nextOwn is the sequence of the first message of c's own mailbox after sequence q that has not
// expired, or 0.
func (m *modelState) nextOwn(c string, q int) int {
	for a := q; a < len(m.items); a++ {
		if it := m.items[a]; it.ctx == c && !it.expired {
			return a + 1
		}
	}
	return 0
}

// actPoint is the model's actPoint.
func (m *modelState) actPoint(c string) int {
	k := m.clients[c]
	bound := max(k.restoredThrough, k.floor)
	if bound == noRestore && k.reg == 0 {
		return 0
	}
	regMark := never
	for a, it := range m.items {
		if it.ctx == c && it.kind == "register" && it.src == k.reg && a+1 > bound {
			regMark = min(regMark, a+1)
		}
	}
	return regMark
}

// activated is the model's activated.
func (m *modelState) activated(c string) bool {
	k := m.clients[c]
	return k.sid == m.sid && k.rseq >= m.actPoint(c)
}
