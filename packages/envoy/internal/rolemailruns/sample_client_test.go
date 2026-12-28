package rolemailruns_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sample is the least client that keeps the rules of role mail. It stands in for the library, to
// prove that the runs find a client that breaks one: broken names the rule it breaks.
type sample struct {
	mu      sync.Mutex
	w       *rolemailruns.Outside
	env     rolemailruns.Env
	rights  string
	changed time.Time
	broken  string
	roles   map[rolemailruns.Role]*held
	order   []*held
	dead    bool
	ending  string // what is giving calls up now
	down    bool
	rand    *rand.Rand
	events  int

	confirmed time.Time // the last heartbeat that stands
	beats     int       // tries since then
	beating   int
	stopping  bool
	stopBy    time.Time
	ended     bool
}

type held struct {
	c    *sample
	role rolemailruns.Role

	want, held bool
	previous   string // the session of this process before, until the role is held
	force      bool   // the host asks for the role from anybody
	seen       *uint64
	epoch      uint64
	told       rolemailruns.Told

	asking     *call // the open claim, read or release
	claim      bool
	claimAfter time.Time
	claims     int // of its own accord, since the last quiet minute
	lastClaim  time.Time
	pendings   int
	release    uint64
	releaseBy  time.Time
	handBack   bool
	who        string // why it has to ask who holds the role: "lost", "heartbeat", "barred", "force"
	why        string // the same of the last read that went out

	losses    int
	heard     time.Time // the last answer, or the first call since nothing was open
	silent    bool
	barred    bool // the present rights do not allow the role
	noLease   bool // claim_again: nothing is read before the next hold
	reading   *call
	read      bool // a read is wanted
	fromStart bool
	next      uint64
	started   time.Time // the last read from the start

	page     []native.RoleMailCopy
	open     map[uint64]bool // the calls that the host has, by place
	gapOpen  bool
	run      int  // counts what rule 9 ends: a hold, a connection, a set of rights
	off      bool // the host said not now
	put      []item
	offs     int    // how many "not now"s it has taken in
	first    uint64 // the place of the first that the host put off
	last     time.Time
	furthest uint64
	leaving  bool // the host gave the role up, and calls or receipts are still open
	reread   bool // what the host put off comes by a new read alone
	inWork   map[string]bool
	ends     map[string]*call
	newer    map[string]bool
	waits    map[string]time.Time
	gap      uint64
	gapDone  uint64
	gapPage  uint64
}

type call struct {
	r      *held
	verb   string
	key    string // what a named wait is for: the kind of call, and its copy
	body   func() ([]byte, error)
	answer func(raw []byte) bool // false: cannot be read
	try    int
	named  bool // waits out an interval that the service named
	idle   bool // waits for the claim that claim_again asked for
	over   bool
	by     string // what gave it up: "rights", "hold"
	timer  *time.Timer
}

func start(broken string) rolemailruns.Start {
	return func(w *rolemailruns.Outside, env rolemailruns.Env) rolemailruns.Client {
		c := &sample{w: w, env: env, rights: env.Rights, broken: broken, roles: map[rolemailruns.Role]*held{}, rand: rand.New(rand.NewPCG(seed(), 2))}
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, r := range env.Roles {
			h := c.role(r)
			h.want, h.claim, h.previous = true, true, env.Previous
		}
		if !c.breaks("K1") {
			c.heartbeat()
		}
		for _, h := range c.order {
			h.step()
		}
		if c.breaks("K1") {
			c.heartbeat()
		}
		c.beat()
		return c
	}
}

func (c *sample) breaks(rule string) bool { return c.broken == rule }

func (c *sample) role(r rolemailruns.Role) *held {
	h := c.roles[r]
	if h == nil {
		h = &held{c: c, role: r, inWork: map[string]bool{}, open: map[uint64]bool{}, ends: map[string]*call{}, newer: map[string]bool{}, waits: map[string]time.Time{}}
		c.roles[r] = h
		c.order = append(c.order, h)
	}
	return h
}

func (c *sample) later(d time.Duration, f func()) *time.Timer {
	c.events += 2
	return time.AfterFunc(d+time.Duration(c.events+1), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if !c.dead {
			f()
		}
	})
}

func (c *sample) spread(d time.Duration) time.Duration {
	return d + time.Duration(c.rand.Float64()*float64(d)/4)
}

func doubled(d time.Duration, n int, most time.Duration) time.Duration {
	return min(d<<min(n, 10), most)
}

// hold keeps a call back until a wait that the service named is over.
func (c *sample) hold(k *call, d time.Duration) {
	k.named = true
	k.timer = c.later(d, func() { c.again(k) })
}

func (c *sample) send(k *call) *call {
	if left := time.Until(k.r.waits[k.key]); left > 0 && !c.breaks("P4") {
		c.hold(k, left)
		return k
	}
	k.named, k.idle = false, false
	switch { // what goes now covers every earlier wish for it
	case k.verb == native.RoleCallVerbCatchup:
		k.r.read = false
	case k.verb == native.RoleCallVerbClaim && !k.r.force && !c.breaks("C4"):
		k.r.claim = false
	case k.verb == native.RoleCallVerbRead && k.r.who != "":
		k.r.why, k.r.who = k.r.who, ""
	}
	k.try++
	try := k.try
	if k.r.asking == nil && k.r.reading == nil && len(k.r.ends) <= 1 && try == 1 {
		k.r.heard = time.Now()
	}
	raw, err := k.body()
	if err != nil {
		panic(err)
	}
	c.w.Call(k.verb, c.rights, raw, func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.dead || k.try != try || k.over && !(k.by == "rights" && c.breaks("A6")) && !(k.by == "hold" && c.breaks("K6")) {
			return
		}
		k.r.heard, k.r.silent = time.Now(), false
		if word, retry := resultOf(raw); word == "unavailable" {
			k.timer.Stop()
			k.try = 0
			wait := max(time.Second, c.spread(retry))
			k.r.waits[k.key] = time.Now().Add(wait)
			c.hold(k, wait)
			return
		}
		if !k.answer(raw) {
			if c.breaks("R4") {
				c.again(k)
			}
			return
		}
		k.end()
		k.r.step()
	})
	if c.breaks("C2") && k.verb == native.RoleCallVerbReceipt {
		k.timer = c.later(0, func() {})
		return k
	}
	k.timer = c.later(c.spread(doubled(5*time.Second, try-1, 5*time.Minute)), func() {
		if since := time.Since(k.r.heard); !k.r.silent && (since >= 2*time.Minute || c.breaks("P11")) {
			k.r.silent = true
			c.w.Tell(k.r.role, rolemailruns.ToldSilent)
		}
		c.again(k)
	})
	return k
}

func (c *sample) again(k *call) {
	if k.over {
		return
	}
	k.timer.Stop()
	c.send(k)
}

func (k *call) end() {
	k.over = true
	if k.timer != nil {
		k.timer.Stop()
	}
}

func resultOf(raw []byte) (string, time.Duration) {
	var a struct {
		Result string
		Retry  uint64 `json:"retry_after_ms"`
	}
	_ = json.Unmarshal(raw, &a)
	return a.Result, time.Duration(a.Retry) * time.Millisecond
}

func (h *held) named() native.HeldRole {
	return native.HeldRole{Role: h.role.Name, Project: h.role.Project, HolderEpoch: h.epoch}
}

func (h *held) tell(t rolemailruns.Told) {
	if h.told != t {
		h.told = t
		h.c.w.Tell(h.role, t)
	}
}

// step does what the role can do now.
func (h *held) step() {
	c := h.c
	if c.dead || c.down || c.ended || c.stopping && !c.breaks("E1 releases") {
		return
	}
	if h.asking == nil || c.breaks("K5") {
		switch {
		case h.who != "":
			h.askWho()
		case h.release != 0 && (len(h.ends)+len(h.open) == 0 || !time.Now().Before(h.releaseBy) || c.breaks("E3")):
			h.sendRelease()
		case h.claim && h.want && c.mayClaim() && !time.Now().Before(h.claimAfter) && (h.release == 0 || c.breaks("K5")):
			h.sendClaim()
		}
	}
	if h.held && h.read && !h.noLease && (h.reading == nil || c.breaks("P2")) && (len(h.page) == 0 || h.fromStart) {
		h.sendRead()
	}
	h.give()
}

// mayClaim: no claim waits for a heartbeat.
func (c *sample) mayClaim() bool {
	return !c.breaks("P7") || !c.confirmed.IsZero() && time.Since(c.confirmed) < 300*time.Second
}

// heartbeat sends one now, and goes on until one stands.
func (c *sample) heartbeat() {
	if c.ended && !c.breaks("E1") {
		return
	}
	c.beating++
	try := c.beating
	again := func(after time.Duration) {
		c.later(after, func() {
			if c.beating == try && !c.down {
				c.heartbeat()
			}
		})
	}
	wait := c.spread(doubled(time.Second, c.beats, 24*time.Second))
	c.beats++
	again(wait)
	c.w.Heartbeat(false, func(b rolemailruns.Beat, _ time.Duration) {
		defer c.lock()()
		if c.dead || c.beating != try {
			return
		}
		switch b {
		case rolemailruns.Stands:
			c.beating++
			c.beats = 0
			c.confirmed = time.Now()
			for _, h := range c.order {
				h.step()
			}
		case rolemailruns.Refused:
			c.beating++ // the next regular one goes all the same
		}
	})
}

func (h *held) before() string {
	if h.c.breaks("K8") {
		return ""
	}
	return h.previous
}

func (h *held) sendClaim() {
	c := h.c
	if h.force && h.seen == nil && !c.breaks("K4") {
		h.who = "force"
		h.askWho()
		return
	}
	mode, seen := native.RoleClaimModeSoft, h.seen
	if h.force {
		mode = native.RoleClaimModeHard
	}
	h.force, h.seen = false, nil
	h.claim = false
	h.lastClaim = time.Now()
	h.asking = c.send(&call{r: h, verb: native.RoleCallVerbClaim, key: native.RoleCallVerbClaim,
		body: func() ([]byte, error) {
			h.lastClaim = time.Now()
			return native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: h.role.Name, Project: h.role.Project, ClientInstanceID: c.env.Process, Mode: mode, IfEpoch: seen, PreviousSessionID: h.before()})
		},
		answer: func(raw []byte) bool {
			a, err := native.DecodeRoleClaimAnswer(raw)
			if err != nil {
				return false
			}
			h.asking = nil
			switch {
			case a.Result == native.RoleClaimResultHeld:
				h.gotHold(a.HolderEpoch)
			case a.Reason == native.RoleClaimRefusalNotAllowed:
				h.notAllowed()
			case a.Holder != nil && a.Holder.ClientInstanceID != c.env.Process && a.Holder.Session == c.env.Session && !c.breaks("K2"):
				h.drop()
				h.tell(rolemailruns.ToldPending)
				h.claimIn(h.c.spread(doubled(5*time.Second, h.pendings, time.Minute)))
				h.pendings++
			default:
				h.drop()
				h.tell(rolemailruns.ToldLost)
			}
			return true
		}})
}

func (h *held) claimIn(d time.Duration) {
	h.claim, h.claimAfter = true, time.Now().Add(d)
	h.c.later(d, h.step)
}

// claimAgain claims after a word of the service that the role has no lease.
func (h *held) claimAgain() {
	if !h.c.breaks("C4") && (h.claim || h.asking != nil && h.asking.verb == native.RoleCallVerbClaim) || !h.want && !h.c.breaks("K12") {
		return
	}
	h.want = h.want || h.c.breaks("K12")
	if h.c.breaks("C4") {
		h.sendClaim()
		return
	}
	if h.c.breaks("K10") || time.Since(h.lastClaim) >= time.Minute {
		h.claims = 0
		h.claimIn(0)
		return
	}
	h.claimIn(h.c.spread(doubled(5*time.Second, h.claims, time.Minute)))
	h.claims++
}

func (h *held) gotHold(epoch uint64) {
	h.pendings = 0
	h.previous, h.noLease = "", false
	if !h.want && !h.c.breaks("K11") {
		h.releaseEpoch(epoch, false)
		return
	}
	if h.held && h.epoch == epoch {
		return
	}
	if h.c.breaks("K7") && h.epoch != 0 {
		epoch = h.epoch
	}
	h.held, h.epoch = true, epoch
	h.c.ending = "hold"
	h.fresh()
	h.c.ending = ""
	h.tell(rolemailruns.ToldHeld)
	for _, id := range slices.Sorted(maps.Keys(h.ends)) {
		k := h.ends[id]
		if !k.named {
			h.c.again(k)
		}
	}
	h.readStart()
}

// fresh drops what an earlier hold, or earlier rights, had read.
func (h *held) fresh() {
	if h.c.breaks("rule 9") {
		return
	}
	h.page, h.next = nil, 0
	h.run++
	h.put = nil
	if h.c.breaks("C10") {
		h.offs = 0
	}
	if h.reading != nil {
		h.reading.by = h.c.ending
		h.reading.end()
		h.reading = nil
	}
}

func (h *held) readStart() { h.read, h.fromStart, h.reread = true, true, false }

// drop ends the hold, before anything else is told or sent.
func (h *held) drop() {
	h.held, h.noLease = false, false
	h.read = false
	h.fresh()
	for _, id := range slices.Sorted(maps.Keys(h.ends)) {
		k := h.ends[id]
		k.end()
		delete(h.ends, id)
	}
	clear(h.inWork)
	clear(h.newer)
}

func (h *held) notAllowed() {
	was := h.held
	epoch := h.epoch
	h.drop()
	h.claim = false
	if h.asking != nil && h.asking.named && h.asking.verb == native.RoleCallVerbClaim {
		h.asking.end()
		h.asking = nil
	}
	if !h.barred && !h.c.breaks("A8") {
		h.barred, h.who = true, "barred" // an earlier claim can have won
	}
	h.tell(rolemailruns.ToldNotAllowed)
	if was {
		h.releaseEpoch(epoch, false)
	}
	if h.c.breaks("A1") {
		h.claimIn(time.Minute)
	}
}

func (h *held) releaseEpoch(epoch uint64, handBack bool) {
	h.release, h.handBack = epoch, handBack
	h.releaseBy = time.Now().Add(20 * time.Second)
	h.c.later(20*time.Second, h.step)
}

func (h *held) sendRelease() {
	epoch, mode := h.release, native.RoleReleaseModeRelease
	if h.handBack {
		mode = native.RoleReleaseModeHandBack
	}
	if h.leaving {
		h.leaving = false
		h.drop()
	}
	h.asking = h.c.send(&call{r: h, verb: native.RoleCallVerbRelease, key: native.RoleCallVerbRelease,
		body: func() ([]byte, error) {
			n := h.named()
			n.HolderEpoch = epoch
			return native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{HeldRole: n, Mode: mode})
		},
		answer: func(raw []byte) bool {
			if _, err := native.DecodeRoleEndAnswer(raw); err != nil {
				return false
			}
			h.asking = nil
			if h.release == epoch {
				h.release = 0
			}
			return true
		}})
	if h.c.breaks("E2") {
		h.asking.over = true
		h.asking, h.release = nil, 0
	}
	if h.c.breaks("K5") {
		h.release = 0
	}
}

func (h *held) askWho() {
	h.asking = h.c.send(&call{r: h, verb: native.RoleCallVerbRead, key: native.RoleCallVerbRead,
		body: func() ([]byte, error) {
			return native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: h.role.Name, Project: h.role.Project})
		},
		answer: func(raw []byte) bool {
			a, err := native.DecodeRoleLeaseRead(raw)
			if err != nil {
				return false
			}
			h.asking = nil
			why := h.why
			if h.force {
				why = "force"
			}
			h.learnWho(why, a)
			return true
		}})
}

func (h *held) learnWho(why string, a native.RoleLeaseRead) {
	c := h.c
	own := a.Holder != nil && a.Holder.Session == c.env.Session && !a.Holder.HandedBack
	mine := own && a.Holder.ClientInstanceID == c.env.Process
	if why == "force" {
		h.seen = new(uint64)
		if a.Result != native.LeaseResultLease {
			h.force, h.seen = false, nil
		} else {
			*h.seen = a.HolderEpoch
		}
		h.claim = true
		return
	}
	switch {
	case a.Result == native.LeaseResultNotAllowed:
		if h.held || why == "lost" {
			h.notAllowed()
		}
	case mine && h.held && a.HolderEpoch == h.epoch:
	case mine && h.want && !h.barred:
		h.claimIn(0)
	case mine:
		h.releaseEpoch(a.HolderEpoch, false)
	case !h.held && (why == "heartbeat" || why == "barred"):
	case own:
		h.drop()
		h.tell(rolemailruns.ToldPending)
		h.claimIn(h.c.spread(5 * time.Second))
	case a.Result == native.LeaseResultNoLease && h.held:
		if c.breaks("K3") {
			h.drop()
			h.tell(rolemailruns.ToldLost)
			return
		}
		h.claimAgain()
	default:
		h.drop()
		h.tell(rolemailruns.ToldLost)
	}
}

func (h *held) superseded(epoch uint64) {
	if (!h.held || h.epoch != epoch) && !h.c.breaks("K6") {
		return
	}
	if h.release == epoch {
		h.release, h.leaving = 0, false
	}
	h.drop()
	h.who = "lost"
	h.losses++
	loss := h.losses
	h.c.later(5*time.Second, func() {
		if h.losses == loss && !h.held && h.told == rolemailruns.ToldHeld && !h.c.breaks("rule 8") {
			h.tell(rolemailruns.ToldLost)
		}
	})
	if h.c.breaks("C6") {
		h.who = ""
		h.tell(rolemailruns.ToldLost)
	}
}

func (h *held) sendRead() {
	c := h.c
	after := h.next
	if h.fromStart {
		after = 0
		h.started = time.Now()
	}
	h.read, h.fromStart = false, false
	epoch := h.epoch
	h.reading = c.send(&call{r: h, verb: native.RoleCallVerbCatchup, key: native.RoleCallVerbCatchup,
		body: func() ([]byte, error) {
			n := h.named()
			n.HolderEpoch = epoch
			return native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: n, After: after})
		},
		answer: func(raw []byte) bool {
			a, err := native.DecodeRoleCatchupAnswer(raw)
			if err != nil || a.More && a.Next <= after {
				return false
			}
			h.reading = nil
			switch a.Result {
			case native.RoleCatchupResultSuperseded:
				h.superseded(epoch)
			case native.RoleCatchupResultClaimAgain:
				h.noLease = true
				h.claimAgain()
			case native.RoleCatchupResultNotAllowed:
				h.notAllowed()
			default:
				h.next = a.Next
				if after == 0 && !c.breaks("rule 9") {
					h.page = nil
				}
				h.page = append(h.page, a.Copies...)
				if a.More && !c.breaks("R1") && !(c.breaks("R3") && len(a.Copies) == 0) {
					h.read = true
				}
				if a.GapAt > h.gap && !(c.breaks("G2") && h.gap != 0) {
					h.gap = a.GapAt
				}
			}
			return true
		}})
}

// item is a message or a gap that goes to the host, and its place in the role's order.
type item struct {
	copy  native.RoleMailCopy
	gap   uint64
	place uint64
	run   int
}

// give gives the host what waits, in order, while fewer than 16 calls of the role are open.
func (h *held) give() {
	c := h.c
	most := 16
	if c.breaks("R16") {
		most = 1
	}
	if c.breaks("limit") {
		most = 17
	}
	for !c.stopping && !h.leaving && h.held && len(h.open) < most {
		if h.off && !c.breaks("R12") {
			return
		}
		gap := h.gap > h.gapDone || c.breaks("R8") && h.gap != 0 && len(h.page) > 0 && h.gapPage != h.next
		if len(h.put) > 0 {
			x := h.put[0]
			h.put = h.put[1:]
			h.start(x)
			continue
		}
		if gap && !h.gapOpen {
			h.gapPage = h.next
			h.start(item{gap: h.gap, place: 2*h.furthest + 1})
			continue
		}
		if len(h.page) == 0 {
			break
		}
		m := h.page[0]
		if kind := formatOf(m.Body); kind == "broken" && c.breaks("R10") {
			return
		} else if kind == "newer" && !c.breaks("R9") {
			if !h.newer[m.Copy] {
				h.newer[m.Copy] = true
				c.w.Tell(h.role, rolemailruns.ToldNewer)
			}
		} else if h.open[2*m.Seq] && !c.breaks("C7") {
		} else if h.inWork[m.Copy] && !c.breaks("R5") && !(c.breaks("C7") && h.open[2*m.Seq]) {
		} else if kind != "" {
			h.inWork[m.Copy] = true
			h.finish(m, native.RoleCallVerbRefuse)
		} else {
			h.page = h.page[1:]
			h.start(item{copy: m, place: 2 * m.Seq})
			continue
		}
		h.page = h.page[1:]
	}
	if h.held && !h.leaving && h.read && h.reading == nil && !h.noLease && (len(h.page) == 0 || h.fromStart) {
		h.sendRead()
	}
}

func formatOf(body string) string {
	if strings.HasPrefix(body, `{"format":2`) {
		return "newer"
	}
	if !json.Valid([]byte(body)) {
		return "broken"
	}
	return ""
}

// start gives the host one item, with the number of "not now"s that the library has taken in.
func (h *held) start(x item) {
	c := h.c
	x.run = h.run
	h.open[x.place] = true
	h.furthest = max(h.furthest, x.place/2)
	number := h.offs
	if c.breaks("R19") {
		number = h.offs + 1
	}
	if x.gap != 0 {
		h.gapOpen = true
		if !c.w.Gap(h.role, x.gap, number, func(a rolemailruns.Answer) int {
			defer c.lock()()
			return h.answered(x, a, func() { h.gapDone = max(h.gapDone, x.gap) })
		}) {
			h.answered(x, rolemailruns.NotNow, nil)
		}
		return
	}
	h.inWork[x.copy.Copy] = true
	if c.breaks("C1") {
		h.finish(x.copy, native.RoleCallVerbReceipt)
	}
	if !c.w.Handle(h.role, x.copy, number, func(a rolemailruns.Answer) int {
		defer c.lock()()
		return h.answered(x, a, func() {
			switch {
			case !h.held && !c.breaks("C5"):
				delete(h.inWork, x.copy.Copy)
			case a == rolemailruns.Never && !c.breaks("R15"):
				h.finish(x.copy, native.RoleCallVerbRefuse)
			case !(c.breaks("R6") && a == rolemailruns.HandledBefore):
				h.finish(x.copy, native.RoleCallVerbReceipt)
			}
		})
	}) {
		h.answered(x, rolemailruns.NotNow, nil)
	}
}

// answered takes in the host's answer to x and gives the number back.
func (h *held) answered(x item, a rolemailruns.Answer, done func()) int {
	c := h.c
	if c.dead || c.ended {
		return h.offs
	}
	delete(h.open, x.place)
	if x.gap != 0 {
		h.gapOpen = false
	}
	if a == rolemailruns.NotNow {
		h.offs++
		if c.breaks("G1") && x.gap != 0 {
			h.gapDone = x.gap
			return h.offs
		}
		delete(h.inWork, x.copy.Copy)
		if !h.off || x.place < h.first {
			h.first = x.place
		}
		h.off = true
		switch {
		case x.run == h.run || c.breaks("rule 9"):
			i, _ := slices.BinarySearchFunc(h.put, x, func(x, y item) int { return cmp.Compare(x.place, y.place) })
			h.put = slices.Insert(h.put, i, x)
		default:
			h.reread = true // another session may have handled it meanwhile
			if c.breaks("P12") {
				h.reread, h.read, h.fromStart = false, true, true // and what comes later comes from memory
			}
		}
	} else {
		done()
	}
	if h.off && (a == rolemailruns.NotNow || x.place > h.first) {
		h.last = time.Now()
	}
	h.rest()
	h.step()
	return h.offs
}

// rest: nothing more starts until every later call than the first that was put off has ended, and then
// for 5 seconds. A new hold, connection or set of rights does not end this.
func (h *held) rest() {
	if !h.off {
		return
	}
	for place := range h.open {
		if place > h.first || h.c.breaks("R17") {
			return
		}
	}
	last := h.last
	h.c.later(time.Until(last.Add(5*time.Second)), func() {
		if h.off && h.last.Equal(last) {
			h.off = false
			if h.reread && h.held {
				h.put, h.page = nil, nil
				h.readStart()
			}
			h.step()
		}
	})
}

// finish sends the receipt or the refusal of a copy until the service has answered it.
func (h *held) finish(m native.RoleMailCopy, verb string) {
	var epoch uint64
	k := &call{r: h, verb: verb, key: verb + m.Copy,
		body: func() ([]byte, error) {
			epoch = h.epoch
			r := native.RoleReceiptRequest{HeldRole: h.named(), Copy: m.Copy, Seq: m.Seq}
			if verb == native.RoleCallVerbRefuse {
				return native.EncodeRoleRefuseRequest(native.RoleRefuseRequest{RoleReceiptRequest: r, Reason: native.DeadLetterReason{Kind: "invalid_envelope"}})
			}
			return native.EncodeRoleReceiptRequest(r)
		}}
	k.answer = func(raw []byte) bool {
		a, err := native.DecodeRoleEndAnswer(raw)
		if err != nil {
			return false
		}
		switch a.Result {
		case native.RoleEndResultClaimAgain:
			if h.want && h.release == 0 {
				k.idle = true
				k.timer.Stop()
				h.claimAgain()
				h.step()
				return false
			}
			if h.c.breaks("K12") {
				h.claimAgain()
			}
		case native.RoleEndResultSuperseded:
			h.superseded(epoch)
		}
		delete(h.ends, m.Copy)
		delete(h.inWork, m.Copy)
		return true
	}
	h.ends[m.Copy], h.inWork[m.Copy] = k, true
	h.c.send(k)
}

func (c *sample) beat() {
	c.later(90*time.Second, func() {
		if c.ended && !c.breaks("E1") {
			return
		}
		defer c.beat()
		if c.down {
			return
		}
		c.heartbeat()
		for _, h := range c.order {
			recent := time.Since(h.lastClaim) < 11*time.Minute && !c.breaks("K9")
			switch {
			case h.asking != nil:
			case h.held && time.Since(c.changed) < 11*time.Minute && !c.changed.IsZero() && !c.breaks("A7"):
				h.claim = true
			case h.held || recent:
				h.who = "heartbeat"
			}
			h.step()
		}
	})
}

func (c *sample) lock() func() { c.mu.Lock(); return c.mu.Unlock }

func (c *sample) Claim(r rolemailruns.Role, byForce bool) {
	defer c.lock()()
	h := c.role(r)
	h.force, h.seen = byForce, nil
	h.want, h.claim, h.claimAfter = true, true, time.Time{}
	h.step()
	if c.breaks("K13") && h.asking != nil && h.asking.verb != native.RoleCallVerbClaim {
		h.sendClaim()
	}
}

func (c *sample) Release(r rolemailruns.Role)  { c.giveUp(r, false) }
func (c *sample) HandBack(r rolemailruns.Role) { c.giveUp(r, true) }

func (c *sample) giveUp(r rolemailruns.Role, handBack bool) {
	defer c.lock()()
	h := c.role(r)
	h.want, h.claim = false, false
	h.told = ""
	if h.asking != nil && h.asking.named && h.asking.verb == native.RoleCallVerbClaim {
		h.asking.end()
		h.asking = nil
	}
	if h.held {
		h.read, h.leaving = false, true
		h.fresh()
		h.releaseEpoch(h.epoch, handBack)
	}
	h.step()
}

func (c *sample) Rights(rights string) {
	defer c.lock()()
	if !c.breaks("A4") {
		c.rights = rights
	}
	c.changed, c.down = time.Now(), false
	for _, h := range c.order {
		h.barred = false
	}
	c.heartbeat()
	for _, h := range c.order {
		if !c.breaks("A3") {
			c.ending = "rights"
			h.fresh()
			c.ending = ""
		}
		if h.asking != nil {
			if h.asking.verb == native.RoleCallVerbRelease {
				c.again(h.asking)
			} else {
				h.asking.by = "rights"
				h.asking.end()
				h.asking = nil
			}
		}
		for _, id := range slices.Sorted(maps.Keys(h.ends)) {
			k := h.ends[id]
			c.again(k)
		}
		if h.want {
			h.claim, h.claimAfter = true, time.Time{}
			h.readStart()
		}
		h.step()
	}
}

func (c *sample) Down() {
	defer c.lock()()
	c.down = true
	if !c.breaks("P6") {
		for _, h := range c.order {
			h.fresh()
		}
	}
}

func (c *sample) Up() {
	defer c.lock()()
	c.down = false
	c.heartbeat()
	for _, h := range c.order {
		if h.asking != nil && (!h.asking.named || c.breaks("P4")) {
			c.again(h.asking)
		}
		for _, id := range slices.Sorted(maps.Keys(h.ends)) {
			k := h.ends[id]
			if c.breaks("C8") {
				k.end()
				delete(h.ends, id)
			} else if !k.idle && (!k.named || c.breaks("P4")) {
				c.again(k)
			}
		}
		if h.held {
			h.readStart()
		}
		h.step()
	}
}

func (c *sample) Push(body []byte) {
	defer c.lock()()
	var p struct {
		Role  string `json:"role"`
		Epoch uint64 `json:"holder_epoch"`
	}
	if json.Unmarshal(body, &p) != nil {
		return
	}
	for _, h := range c.order {
		if h.role.Name != p.Role || h.epoch != p.Epoch && !c.breaks("P1") || !h.held {
			continue
		}
		h.read = true
		if time.Since(h.started) >= time.Minute && !c.breaks("R2") {
			h.fromStart = true
		}
		h.step()
		if c.breaks("P1") {
			return
		}
	}
}

// Stop waits for the open host calls and their receipts, for 20 seconds at most.
func (c *sample) Stop() {
	defer c.lock()()
	c.stopping, c.stopBy = true, time.Now().Add(20*time.Second)
	for _, h := range c.order {
		h.claim, h.read, h.page = false, false, nil
		h.fresh()
		if c.breaks("E1 releases") && h.held {
			h.releaseEpoch(h.epoch, false)
			h.step()
		}
	}
	c.finishStop()
}

func (c *sample) finishStop() {
	open := false
	for _, h := range c.order {
		open = open || len(h.open) > 0 || len(h.ends) > 0 || h.asking != nil
	}
	if open && time.Now().Before(c.stopBy) {
		c.later(100*time.Millisecond, c.finishStop)
		return
	}
	c.ended = true
	for _, h := range c.order {
		for _, k := range h.ends {
			k.end()
		}
		if h.asking != nil {
			h.asking.end()
		}
		if h.reading != nil {
			h.reading.end()
		}
	}
	c.sendEnd(0)
}

func (c *sample) sendEnd(n int) {
	over := false
	c.w.Heartbeat(true, func(b rolemailruns.Beat, _ time.Duration) {
		defer c.lock()()
		over = over || b == rolemailruns.Ended || b == rolemailruns.Refused
	})
	c.later(c.spread(doubled(5*time.Second, n, 24*time.Second)), func() {
		if !over && n < 5 {
			c.sendEnd(n + 1)
		}
	})
}

func (c *sample) Crash() {
	defer c.lock()()
	c.dead = true
}

func seed() uint64 {
	n, _ := strconv.ParseUint(os.Getenv("SEED"), 10, 64)
	return n + 1
}
