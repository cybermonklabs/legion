package rolemailruns_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
	ending  string
	down    bool
	broke   bool
	rand    *rand.Rand
	events  int

	beatNot   time.Time
	confirmed time.Time
	began     time.Time
	upAt      time.Time
	beats     int
	beating   int
	stopping  bool
	within    time.Duration
	stopBy    time.Time
	ended     bool
	mute      bool
}

type held struct {
	c    *sample
	role rolemailruns.Role

	want, held bool
	previous   string
	force      bool
	seen       *uint64
	// meant is the epoch that its last claim by force names.
	meant *uint64
	kept  bool
	epoch uint64
	told  rolemailruns.Told

	asking  *call
	look    *call
	lookWhy string
	// lookWords is how many words the host had said when the last look beside another call went out.
	lookWords int
	hard      bool
	// softly says that its claim for a word by force goes softly, since a look found nobody. blind says that its next claim by force
	// names no epoch and goes without a look, and rounds how many of these have gone.
	softly     bool
	blind      bool
	rounds     int
	words      int
	claim      bool
	asked      bool
	claimAfter time.Time
	claims     int
	lastClaim  time.Time
	outs       []openTry
	lookedAt   time.Time
	pendings   int
	release    uint64
	releaseBy  time.Time
	handBack   bool
	lastBack   bool
	who        string
	why        string
	// deciding is the look that decides an open wish once no claim can win any more: one goes, however many refusals ask for it.
	deciding *time.Timer

	losses   int
	silent   *call
	ownSince time.Time
	ownTold  bool
	// pendsBy is when an answer last named a process or session for which the host hears pending.
	pendsBy   time.Time
	barred    bool
	noLease   bool
	reading   *call
	read      bool
	fromStart bool
	next      uint64
	started   time.Time

	page       []native.RoleMailCopy
	base       uint64
	places     map[string]uint64
	met        map[string]int
	keepsPage  bool
	droppedAt  time.Time
	drops      int
	pausesRead bool
	open       map[string]item
	run        int
	off        bool
	put        []item
	offs       int
	first      item
	last       time.Time
	leaving    bool
	toGive     bool
	waited     bool
	reread     bool
	stale      bool
	inWork     map[string]bool
	ends       map[string]*call
	newer      map[string]bool
	waits      map[string]time.Time
	gap        uint64
	gaps       []kept
	readAll    bool
	gapsOff    map[uint64]bool
	gapPage    uint64
	readsAlone bool
	// anewAt is when the host last let the role go or asked for it again after that: no missing answer counts from before it.
	anewAt time.Time
}

type openTry struct{ at, told time.Time }

// kept is a gap that the host has not saved. met is how many copies the library had met when it heard of the gap.
type kept struct {
	at, after, behind uint64
	met               int
}

type call struct {
	r      *held
	verb   string
	key    string
	rights string
	body   func() ([]byte, error)
	answer func(raw []byte) bool
	try    int
	named  bool
	idle   bool
	over   bool
	by     string
	words  int
	timer  *time.Timer
	// firstTry is when the call first went since its last answer of any kind.
	firstTry time.Time
	// behind is since when a release waits for the answers to the receipts on its connection.
	behind time.Time
	since  time.Time
	went   time.Time
}

func start(broken string) rolemailruns.Start {
	return func(w *rolemailruns.Outside, env rolemailruns.Env) rolemailruns.Client {
		c := &sample{w: w, env: env, began: time.Now(), rights: env.Rights, broken: broken, roles: map[rolemailruns.Role]*held{}, rand: rand.New(rand.NewPCG(1, 2))}
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, r := range env.Roles {
			h := c.role(r)
			h.want, h.asked, h.claim, h.previous = true, true, true, env.Previous
		}
		if !c.breaks("claims before the first heartbeat") {
			c.heartbeat()
		}
		for _, h := range c.order {
			h.step()
		}
		if c.breaks("claims before the first heartbeat") {
			c.heartbeat()
		}
		c.beat()
		return c
	}
}

const quick, slow, beside = "a quick right client", "a slow right client", "a right client that asks and releases beside open calls"

func (c *sample) breaks(how string) bool { return c.broken == how }

func (c *sample) role(r rolemailruns.Role) *held {
	h := c.roles[r]
	if h == nil {
		h = &held{c: c, role: r, gapsOff: map[uint64]bool{}, inWork: map[string]bool{}, open: map[string]item{}, places: map[string]uint64{}, met: map[string]int{}, ends: map[string]*call{}, newer: map[string]bool{}, waits: map[string]time.Time{}}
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
	switch c.broken {
	case quick:
		return d
	case slow:
		return d + d/4 - time.Millisecond
	}
	return d + time.Duration(c.rand.Float64()*float64(d)/4)
}

func doubled(d time.Duration, n int, most time.Duration) time.Duration {
	return min(d<<min(n, 10), most)
}

func (c *sample) hold(k *call, d time.Duration) {
	k.named = true
	k.timer = c.later(d, func() { c.again(k) })
}

func (c *sample) send(k *call) *call {
	if left := time.Until(k.r.waits[k.key]); left > 0 && !c.breaks("asks before a named wait is over") {
		c.hold(k, left)
		return k
	}
	k.named, k.idle = false, false
	switch {
	case k.verb == native.RoleCallVerbCatchup:
		k.r.read = false
	case k.verb == native.RoleCallVerbClaim && !k.r.force && !c.breaks("claims at once at each claim_again"):
		k.r.claim = false
	case k.verb == native.RoleCallVerbRead && k.r.who != "":
		k.r.why, k.r.who = k.r.who, ""
	}
	k.try++
	if k.went = time.Now(); k.since.IsZero() {
		k.since = k.went
	}
	if k.firstTry.IsZero() {
		if k.firstTry = k.went; k.verb == native.RoleCallVerbClaim && k.r.told == rolemailruns.ToldPending {
			c.later(c.spread(2*time.Minute), func() {
				if !k.over && k.r.told == rolemailruns.ToldPending {
					k.standsStill()
				}
			})
		}
	}
	if k.verb == native.RoleCallVerbClaim {
		k.r.outs = append(k.r.outs, openTry{at: k.went})
	}
	if k.verb == native.RoleCallVerbRead {
		c.later(5*time.Second, k.r.step)
	}
	try := k.try
	raw, err := k.body()
	if err != nil {
		panic(err)
	}
	if c.breaks("sends receipts that cannot be read") && k.verb == native.RoleCallVerbReceipt {
		raw = raw[1:]
	}
	if c.breaks("asks two thousand times") && k.verb == native.RoleCallVerbRead {
		for range 2000 {
			c.w.Call(k.verb, c.rights, raw, func([]byte) {})
		}
	}
	if k.rights == "" || !c.breaks("repeats a call under the rights of its first try") {
		k.rights = c.rights
	}
	c.w.Call(k.verb, k.rights, raw, func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.dead || k.try != try || k.over && !(k.by == "rights" && c.breaks("takes an answer for older rights")) && !(k.by == "hold" && (c.breaks("takes an answer for an older epoch") || c.breaks("takes an old superseded for the present epoch"))) {
			return
		}
		if word, retry := resultOf(raw); word == "unavailable" {
			k.timer.Stop()
			k.try, k.firstTry = 0, time.Time{}
			for i := range k.r.outs {
				if k.verb == native.RoleCallVerbClaim && k.r.outs[i].at.Equal(k.went) {
					k.r.outs[i].told = time.Now()
				}
			}
			wait := max(time.Second, c.spread(retry))
			k.r.waits[k.key] = time.Now().Add(wait)
			if k.verb == native.RoleCallVerbCatchup && (k.r.leaving || !k.r.held) {
				k.end()
				if k.r.reading == k {
					k.r.reading = nil
				}
				return
			}
			c.hold(k, wait)
			if k.verb == native.RoleCallVerbClaim && !k.r.want {
				k.r.dropWaitingClaim()
				k.r.step()
			}
			return
		}
		k.settles(raw)
		if !k.answer(raw) {
			if c.breaks("repeats an unreadable read at once") {
				c.again(k)
			}
			return
		}
		k.end()
		k.r.step()
	})
	if c.breaks("gives up a receipt without an answer") && k.verb == native.RoleCallVerbReceipt {
		k.timer = c.later(0, func() {})
		return k
	}
	k.timer = c.later(c.spread(doubled(5*time.Second, try-1, 5*time.Minute)), func() {
		k.standsStill()
		c.again(k)
	})
	return k
}

// standsStill says once that the role of a call without an answer stands still, two minutes after its first try. To a host that has heard
// pending the last answer that named the other process explains it, unless the call has had no answer at all since.
func (k *call) standsStill() {
	h := k.r
	since := k.since
	if since.Before(h.anewAt) {
		since = h.anewAt
	}
	if h.told == rolemailruns.ToldPending && since.Before(h.pendsBy) {
		if since = h.pendsBy; !k.firstTry.IsZero() && k.firstTry.Before(since) {
			since = k.firstTry
		}
	}
	if (h.silent == nil || h.silent.over) && (time.Since(since) >= 2*time.Minute || h.c.breaks("says at once that an answer is missing")) {
		h.silent = k
		if !h.c.breaks("never says that an answer is missing") {
			h.c.w.Tell(h.role, rolemailruns.ToldSilent)
		}
	}
}

func (c *sample) again(k *call) {
	if k.over || c.breaks("gives a claim up after three tries") && k.verb == native.RoleCallVerbClaim && k.try >= 3 {
		return
	}
	k.timer.Stop()
	if k == k.r.look && !c.stopping {
		k.r.endLook()
		return
	}
	if h := k.r; k.verb == native.RoleCallVerbClaim && h.hard && h.asking == k && k.words != h.words && !c.breaks("repeats a claim by force after another word of the host") && !c.breaks("repeats a claim by force after a softer word") {
		k.end()
		h.asking = nil
		h.step()
		return
	}
	if k.verb == native.RoleCallVerbClaim && c.stopping && !c.breaks("claims after the program was told to end") {
		return
	}
	if k.verb == native.RoleCallVerbClaim && k.r.look != nil && !c.breaks("repeats its claim beside its own look") {
		k.timer = c.later(100*time.Millisecond, func() { c.again(k) })
		return
	}
	if h := k.r; k.verb == native.RoleCallVerbClaim && h.hard && h.asking == k && h.meant == nil && !c.breaks("repeats a claim by force without an epoch") {
		k.end()
		h.asking, h.force, h.claim = nil, true, true
		h.step()
		return
	}
	c.send(k)
}

func (k *call) settles(raw []byte) {
	isClaim, decides := k.verb == native.RoleCallVerbClaim, false
	switch k.verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(raw)
		if err != nil {
			return
		}
		decides = a.Reason == native.RoleClaimRefusalHeldByOther
	case native.RoleCallVerbRead:
		if _, err := native.DecodeRoleLeaseRead(raw); err != nil {
			return
		}
		decides = true
	}
	k.r.outs = slices.DeleteFunc(k.r.outs, func(o openTry) bool {
		return isClaim && o.at.Equal(k.went) || decides && (k.went.Sub(o.at) >= 5*time.Second || !o.told.IsZero() && !k.went.Before(o.told))
	})
}

func (h *held) decidesLater() {
	words, rest := h.words, time.Duration(0)
	for _, o := range h.outs {
		if o.told.IsZero() {
			rest = max(rest, time.Until(o.at.Add(5*time.Second)))
		}
	}
	if h.deciding != nil {
		h.deciding.Stop()
	}
	h.deciding = h.c.later(rest, func() {
		if h.words == words && h.asked && !h.claim {
			h.who = "decides"
			h.step()
		}
	})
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
	if !h.want && t != rolemailruns.ToldNotAllowed && !h.c.breaks("says held after the host gave the role up") && !h.c.breaks("says lost after the host gave the role up") {
		return
	}
	if t == rolemailruns.ToldLost && (!h.asked || h.c.breaks("ends the host's claim with the word lost")) && !h.c.breaks("claims a role that it has just lost") {
		h.asked, h.claim = false, false
		h.dropWaitingClaim()
	}
	if first := h.told == ""; h.told != t {
		h.told = t
		if first && t == rolemailruns.ToldLost && h.c.breaks("says nothing of a first claim that is refused") ||
			first && t == rolemailruns.ToldPending && h.c.breaks("says nothing of a role that is pending from the start") {
			return
		}
		if t == rolemailruns.ToldLost && h.c.breaks("says not allowed for a lost role") {
			t = rolemailruns.ToldNotAllowed
		} else if t == rolemailruns.ToldLost && h.c.breaks("says pending for a lost role") {
			t = rolemailruns.ToldPending
		}
		h.c.w.Tell(h.role, t)
		if h.c.breaks("says each word twice") {
			h.c.w.Tell(h.role, t)
		}
	}
}

// releasesAgain sends a release once more on a new connection, behind the receipts and refusals that go again there: it waits for their
// answers, for 5 seconds at most.
func (h *held) releasesAgain(k *call) {
	c, at := h.c, time.Now()
	if !h.hasOpenEnds() || c.breaks("sends its release beside its receipts on a new connection") {
		c.again(k)
		return
	}
	k.timer.Stop()
	k.behind = at
	c.later(5*time.Second, func() {
		if k.behind.Equal(at) && !c.down {
			k.behind = time.Time{}
			c.again(k)
		}
	})
}

func (h *held) hasOpenEnds() bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(h.ends)), func(k *call) bool { return !k.named })
}

func (h *held) step() {
	c := h.c
	if k := h.asking; k != nil && !k.behind.IsZero() && !c.down && !h.hasOpenEnds() {
		k.behind = time.Time{}
		c.again(k)
	}
	if c.dead || c.down || c.ended || c.stopping && !c.breaks("releases its roles at the program's end") && !c.breaks("gives on after the stop") {
		return
	}
	due := h.release != 0 && (len(h.ends)+len(h.open) == 0 || !time.Now().Before(h.releaseBy) && !c.breaks("waits without end with a release") || c.breaks("releases before the open calls end"))
	if k := h.asking; k != nil && k.verb == native.RoleCallVerbRead && due && time.Since(k.since) >= 5*time.Second && !c.breaks("lets its release wait behind a read") {
		k.end()
		h.sendRelease()
		h.who = h.why
	}
	if h.asking == nil || c.breaks("claims while its release is open") {
		switch {
		case h.look != nil && h.lookWhy == "waits":
		case h.who != "":
			h.askWho()
		case due:
			h.sendRelease()
		case h.claim && h.want && c.mayClaim() && !time.Now().Before(h.claimAfter) && (h.release == 0 || c.breaks("claims while its release is open")):
			h.sendClaim()
		}
	}
	if h.held && h.read && (!h.leaving || c.breaks("reads on after the host gave the role up")) && !h.noLease && (h.reading == nil || c.breaks("reads twice at one time")) && h.readsOn() {
		h.sendRead()
	}
	h.give()
}

func (c *sample) mayClaim() bool {
	return !c.breaks("claims only after an answered heartbeat") || !c.confirmed.IsZero() && time.Since(c.confirmed) < 300*time.Second
}

func (c *sample) heartbeat() {
	if c.mute || c.broke && c.breaks("sends no heartbeat after its first connection") {
		return
	}
	if c.ended && !c.breaks("sends a heartbeat after the last one") {
		return
	}
	c.beating++
	try := c.beating
	again := func(after time.Duration) {
		last := c.beating
		c.later(after, func() {
			if c.beating == last && !c.down {
				c.heartbeat()
			}
		})
	}
	wait := c.spread(doubled(time.Second, c.beats, 24*time.Second))
	if c.broken == slow {
		wait = 29900 * time.Millisecond
	}
	c.beats++
	if !c.breaks("does not repeat a heartbeat without an answer") {
		again(10*time.Second + wait)
	}
	if c.breaks("sends heartbeats in a burst") {
		for range 3 {
			c.w.Heartbeat(false, func(rolemailruns.Beat, time.Duration) {})
		}
	}
	c.w.Heartbeat(false, func(b rolemailruns.Beat, named time.Duration) {
		defer c.lock()()
		if c.dead || c.beating != try && !(b == rolemailruns.Stands && c.breaks("takes an old heartbeat's answer for the newest one's")) {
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
		case rolemailruns.Unavailable:
			c.beating++
			if c.breaks("does not wait as long as a heartbeat's answer says") {
				named = 0
			} else if !c.breaks("waits for more than 30 seconds with a heartbeat") {
				named = min(named, 30*time.Second)
			}
			c.beatNot = time.Now().Add(named)
			again(max(wait, named))
		case rolemailruns.Refused:
			c.beating++
			c.mute = c.breaks("sends no heartbeat after a refused one")
		}
	})
}

func (h *held) before() string {
	if h.c.breaks("leaves out the session that it replaces") {
		return ""
	}
	return h.previous
}

func (h *held) sendClaim() {
	c := h.c
	if h.force && h.seen == nil && !h.blind && !c.breaks("repeats a claim by force without an epoch") {
		h.who = "force"
		h.askWho()
		return
	}
	if !h.force && h.asked && time.Since(h.lookedAt) > time.Second && c.breaks("asks who has the role before a soft claim, and lets its wish go by the answer") {
		h.who = "decides"
		h.askWho()
		return
	}
	mode, seen := native.RoleClaimModeSoft, h.seen
	if h.force || h.told == rolemailruns.ToldPending && h.pendings > 0 && c.breaks("takes a pending role by force") {
		mode = native.RoleClaimModeHard
	} else {
		seen = nil
	}
	h.hard = mode == native.RoleClaimModeHard
	h.force, h.seen, h.meant = false, nil, seen
	tries := 0
	if h.blind {
		h.blind, tries = false, h.rounds
		h.rounds++
	}
	h.claim = false
	h.lastClaim = time.Now()
	h.asking = c.send(&call{r: h, verb: native.RoleCallVerbClaim, key: native.RoleCallVerbClaim, words: h.words, try: tries,
		body: func() ([]byte, error) {
			if !h.lastClaim.Equal(time.Now()) && c.breaks("goes over to force when its claim has no answer") {
				mode = native.RoleClaimModeHard
			}
			h.lastClaim = time.Now()
			return native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: h.role.Name, Project: h.role.Project, ClientInstanceID: c.process(), Mode: mode, IfEpoch: seen, PreviousSessionID: h.before()})
		},
		answer: func(raw []byte) bool {
			a, err := native.DecodeRoleClaimAnswer(raw)
			if err != nil {
				return false
			}
			h.asking = nil
			asked, lost := h.asked, h.told == rolemailruns.ToldLost && !h.asked && !c.breaks("takes a lost role back with a late claim")
			h.asked = h.asked && h.force
			own := a.Holder != nil && a.Holder.ClientInstanceID == c.env.Process && a.Holder.Session == c.env.Session
			if !own || lost {
				h.ownSince, h.ownTold = time.Time{}, false
			}
			h.hearsOf(a.Holder)
			switch {
			case own && !lost && !c.breaks("takes a refusal in its own name for a loss"):
				h.asked = asked
				h.refusedAsItself()
			case a.Result == native.RoleClaimResultHeld:
				h.gotHold(a.HolderEpoch, h.want && !lost)
			case a.Reason == native.RoleClaimRefusalNotAllowed:
				h.notAllowed()
			case a.Holder != nil && a.Holder.ClientInstanceID != c.env.Process && a.Holder.Session == c.env.Session && !c.breaks("takes another process of its session for a stranger"):
				h.drop()
				h.tell(rolemailruns.ToldPending)
				h.claimIn(h.c.spread(doubled(5*time.Second, h.pendings, time.Minute)))
				h.pendings++
			default:
				if asked && !lost && a.Holder == nil && h.softly && !c.breaks("ends its wish by force at a refusal that names nobody") {
					h.asked, h.force, h.blind, h.claim = true, true, true, true
					return true
				}
				if a.Holder != nil && !lost && mode == native.RoleClaimModeSoft && c.breaks("takes a refused role by force") {
					h.force, h.seen, h.claim = true, nil, true
					return true
				}
				if hard := mode == native.RoleClaimModeHard; hard && a.Holder != nil && !lost && (a.Holder.HolderState != native.HolderLive || a.Holder.HandedBack) && !c.breaks("takes a holder that has gone for one that keeps the role") {
					h.asked, h.claim = true, true
					h.c.later(0, h.step)
					return true
				}
				if asked && !lost && a.Holder != nil && a.Holder.HandedBack && a.Holder.HolderState == native.HolderLive && !c.breaks("takes a role that is being given up for a lost one") {
					if h.drop(); h.told == rolemailruns.ToldHeld && !c.breaks("says nothing of a hold that is over before pending") {
						h.tell(rolemailruns.ToldLost)
						if c.breaks("takes the end of an old hold for the end of its wish") {
							return true
						}
					}
					h.asked = asked
					if !c.breaks("does not say that a role is being given up") {
						h.tell(rolemailruns.ToldPending)
					}
					pause := h.c.spread(doubled(5*time.Second, h.pendings, time.Minute))
					if h.pendings == 0 && c.breaks("claims once more at once where a role is being given up") {
						pause = 0
					}
					h.claimIn(pause)
					h.pendings++
					return true
				}
				if asked && !lost && len(h.outs) > 0 && !c.breaks("ends its wish by the newest refusal") {
					if h.drop(); h.told == rolemailruns.ToldHeld {
						h.tell(rolemailruns.ToldLost)
					}
					h.asked = asked
					h.decidesLater()
					return true
				}
				h.drop()
				if h.told == rolemailruns.ToldPending && c.breaks("leaves a role at pending that its session has taken again") {
					return true
				}
				if asked && c.broken == slow && h.told == rolemailruns.ToldLost {
					h.told = ""
				}
				h.tell(rolemailruns.ToldLost)
			}
			return true
		}})
	if c.breaks("asks who holds the role beside any claim") {
		h.lookBeside("lost")
	}
	if h.hard && c.breaks("asks beside a claim by force that nothing has superseded") {
		h.lookBeside("lost")
	}
}

func (c *sample) process() string {
	if c.breaks("claims under the name of another process") {
		return "another process"
	}
	return c.env.Process
}

func (h *held) refusedAsItself() {
	if h.ownSince.IsZero() {
		if h.ownSince = time.Now(); h.told == rolemailruns.ToldPending && !h.pendsBy.IsZero() {
			h.ownSince = h.pendsBy
		}
		h.c.later(time.Until(h.ownSince.Add(2*time.Minute)), h.standsStill)
	}
	h.standsStill()
	h.claimAgain()
}

// hearsOf takes in whom an answer names. While that explains the word pending that the host has heard, the role does not stand still.
func (h *held) hearsOf(x *native.RoleLeaseHolder) {
	isOtherProcess := x != nil && x.Session == h.c.env.Session && x.ClientInstanceID != h.c.env.Process
	hasHandedBack := x != nil && x.Session != h.c.env.Session && x.HandedBack && x.HolderState == native.HolderLive
	if !isOtherProcess && !hasHandedBack {
		return
	}
	if h.pendsBy.IsZero() || !h.c.breaks("counts a standstill from the first answer that named the other process") {
		h.pendsBy = time.Now()
	}
	if h.told == rolemailruns.ToldPending {
		h.ownSince, h.ownTold = time.Time{}, false
	}
	at := h.pendsBy
	h.c.later(h.c.spread(2*time.Minute), func() {
		if k := h.asking; h.pendsBy.Equal(at) && h.told == rolemailruns.ToldPending && k != nil && k.verb == native.RoleCallVerbClaim && !h.c.breaks("says nothing of claims that have to wait after pending") {
			k.standsStill()
		}
	})
	if k := h.asking; k != nil && h.c.breaks("counts a claim without an answer anew from each look at the other process") {
		k.since, k.firstTry = time.Time{}, time.Time{}
	}
}

func (h *held) standsStill() {
	if h.ownSince.IsZero() || h.ownTold || !h.want || h.told == rolemailruns.ToldPending && h.c.breaks("says nothing of a standstill once the host has heard pending") || time.Since(h.ownSince) < 2*time.Minute || h.c.breaks("says nothing while its own name refuses it") {
		return
	}
	h.ownTold = true
	h.c.w.Tell(h.role, rolemailruns.ToldSilent)
}

func (h *held) claimIn(d time.Duration) {
	h.claim, h.claimAfter = true, time.Now().Add(d)
	h.c.later(d, h.step)
}

func (h *held) claimAgain() {
	if h.c.breaks("never claims again") {
		return
	}
	if h.told == rolemailruns.ToldLost && !h.asked && !h.c.breaks("claims a role that it has just lost") {
		return
	}
	if !h.c.breaks("claims at once at each claim_again") && (h.claim || h.asking != nil && h.asking.verb == native.RoleCallVerbClaim) || !h.want && !h.c.breaks("claims a role that the host gave up") {
		return
	}
	h.want = h.want || h.c.breaks("claims a role that the host gave up")
	if h.c.breaks("claims at once at each claim_again") {
		h.sendClaim()
		return
	}
	if h.c.breaks("claims again without a pause") || h.c.broke && h.c.breaks("forgets the pauses of its claims at a new connection") || time.Since(h.lastClaim) >= time.Minute {
		h.claims = 0
		h.claimIn(0)
		return
	}
	h.claimIn(h.c.spread(doubled(5*time.Second, h.claims, time.Minute)))
	h.claims++
}

func (h *held) gotHold(epoch uint64, wanted bool) {
	if h.look != nil {
		h.endLook()
		h.who = ""
	}
	h.pendings = 0
	h.previous, h.noLease = "", false
	if !wanted && !h.c.breaks("keeps a role that nobody wants") {
		handBack := h.lastBack && !h.c.breaks("frees at a late hold what the host handed back")
		if !h.leaving || h.epoch != epoch {
			if h.c.breaks("releases a new epoch without its receipts") {
				h.drop()
			} else if !h.c.breaks("keeps the receipts of a role that it gives up at the old epoch") {
				h.epoch = epoch
				h.sendEnds()
			}
			h.held, h.leaving, h.read = true, true, false
		}
		by := h.releaseBy
		again := h.release != 0
		h.releaseEpoch(epoch, handBack)
		if again {
			h.releaseBy = by
		}
		return
	}
	if h.held && h.epoch == epoch {
		if h.leaving && !h.c.breaks("releases a role that the host has asked for again") {
			h.release, h.leaving = 0, false
			if h.reading != nil {
				h.reading.end()
				h.reading = nil
			}
			h.readStart()
			h.tell(rolemailruns.ToldHeld)
		}
		return
	}
	if h.c.breaks("goes on with the old epoch") && h.epoch != 0 {
		epoch = h.epoch
	}
	h.held, h.epoch = true, epoch
	if h.release != epoch {
		h.release, h.leaving = 0, false
	}
	h.c.ending = "hold"
	h.fresh()
	h.c.ending = ""
	if c := h.c; c.breaks("does not say that a role is held") {
	} else if c.breaks("says late that a role is held") {
		c.later(3*time.Second, func() { h.tell(rolemailruns.ToldHeld) })
	} else {
		h.tell(rolemailruns.ToldHeld)
	}
	h.sendEnds()
	h.readStart()
}

func (h *held) sendEnds() {
	for _, id := range slices.Sorted(maps.Keys(h.ends)) {
		if k := h.ends[id]; !k.named {
			h.c.again(k)
		}
	}
}

func (h *held) fresh() {
	if h.c.breaks("gives again from memory after a loss") {
		return
	}
	h.page, h.next, h.readAll = nil, 0, false
	h.places, h.keepsPage, h.pausesRead = map[string]uint64{}, false, false
	for i, x := range h.gaps {
		h.gaps[i].after = h.base | max(x.after&(1<<40-1), x.behind)
	}
	if h.c.breaks("takes an open gap for a later one once the connection has broken") {
		const number = 1<<41 - 1
		h.first.place &= number
		for what, x := range h.open {
			x.place &= number
			h.open[what] = x
		}
	}
	h.run++
	h.put = nil
	if h.c.breaks("counts the not nows anew at a new hold") {
		h.offs = 0
	}
	if h.reading != nil {
		h.reading.by = h.c.ending
		h.reading.end()
		h.reading = nil
	}
}

func (h *held) savedGap(at uint64) {
	h.gaps = slices.DeleteFunc(h.gaps, func(x kept) bool { return x.at == at })
}

func (h *held) isGapOpen(at uint64) bool { _, is := h.open[item{gap: at}.key()]; return is }

// keptGap is the first gap that the host has neither saved nor open: an open one holds back nothing that is later.
func (h *held) keptGap() (first *kept, may bool) {
	i := slices.IndexFunc(h.gaps, func(x kept) bool { return !h.isGapOpen(x.at) })
	if i < 0 || i > 0 && h.c.breaks("gives a gap only once the host has saved the older one") {
		return &kept{}, false
	}
	first = &h.gaps[i]
	return first, (h.base|h.next >= first.after || h.readAll || h.c.breaks("gives a kept gap before the new read has come so far")) && (len(h.page) == 0 || h.place(h.page[0])/2 > first.after)
}

func (h *held) readsOn() bool {
	if h.pausesRead || h.fromStart && h.c.breaks(slow) && len(h.put) > 0 {
		return false
	}
	return h.fromStart || len(h.page) == 0 && h.gave()
}

func (h *held) place(m native.RoleMailCopy) uint64 {
	if at, known := h.places[m.Copy]; known {
		return at
	}
	if h.c.breaks("sorts by number across a loss of the mail") {
		return 2 * m.Seq
	}
	return 2 * (h.base | m.Seq)
}

func (h *held) isOpen(m native.RoleMailCopy) bool { _, is := h.open[item{copy: m}.key()]; return is }

// compare sorts by the place, and two gaps at one place by their time.
func (x item) compare(y item) int {
	return cmp.Or(cmp.Compare(x.place, y.place), cmp.Compare(x.gap, y.gap))
}

func (x item) key() string { return x.copy.Copy + strconv.FormatUint(x.gap, 10) }

func (h *held) takesPage(copies []native.RoleMailCopy) {
	for _, m := range copies {
		if _, known := h.met[m.Copy]; !known {
			h.met[m.Copy] = len(h.met)
		}
		for i, x := range h.gaps {
			// A copy from after the gap with a number from before it: the mailbox was lost, and its numbers began anew.
			if h.met[m.Copy] >= x.met && h.base|m.Seq <= x.after {
				h.gaps[i].after, h.gaps[i].behind = h.base, 0
			}
		}
		if slices.ContainsFunc(h.page, func(x native.RoleMailCopy) bool { return x.Copy == m.Copy }) {
			continue
		}
		if _, known := h.places[m.Copy]; !known {
			h.places[m.Copy] = h.place(m)
		}
		h.page = append(h.page, m)
	}
	if h.c.breaks("sorts by number across a loss of the mail") {
		slices.SortStableFunc(h.page, func(x, y native.RoleMailCopy) int { return cmp.Compare(x.Seq, y.Seq) })
	}
}

func (h *held) dropsPage(at, after uint64) {
	c := h.c
	if c.breaks("forgets a put-off gap when a newer one comes") {
		h.put = slices.DeleteFunc(h.put, func(x item) bool { return x.gap != 0 })
		h.gaps = nil
	}
	if h.gap != at {
		h.gaps = append(h.gaps, kept{at: at, after: h.base | after, met: len(h.met)})
	}
	h.gap = at
	h.base += 1 << 40
	h.next, h.readAll, h.keepsPage = 0, false, true
	if c.breaks("leaves out a page with a new gap and reads on from there") {
		h.next, h.read = after, true
		return
	}
	if c.breaks("leaves out a page with a new gap and waits for the next push") {
		h.read = false
		return
	}
	isAgain := !h.droppedAt.IsZero() && (c.breaks(quick) || time.Since(h.droppedAt) < time.Minute)
	h.droppedAt = time.Now()
	if !isAgain || c.breaks("reads from the start at once after a second dropped page") {
		h.drops, h.read, h.fromStart = 0, true, true
		return
	}
	h.drops++
	h.pausesRead = true
	run := h.run
	c.later(c.spread(doubled(5*time.Second, h.drops-1, time.Minute)), func() {
		if h.run == run && h.pausesRead {
			h.pausesRead, h.read, h.fromStart = false, true, true
			h.step()
		}
	})
}

func (h *held) readStart() {
	h.read, h.fromStart, h.reread = true, !h.c.breaks("reads on from its last place at a new hold"), false
	if h.fromStart {
		h.next, h.readAll = 0, false
	}
}

func (h *held) drop() {
	if h.c.breaks("gives a gap after a loss") && h.gap != 0 {
		gap, offs := h.gap, h.offs
		h.c.later(6*time.Second, func() { h.c.w.Gap(h.role, gap, offs, func(rolemailruns.Answer) int { return offs }) })
	}
	h.held, h.noLease = false, false
	h.read = false
	h.fresh()
	if h.c.breaks("forgets its gaps with the role") {
		h.gaps = nil
	}
	if !h.c.breaks("keeps its receipts after a loss") {
		h.leavesEnds()
	}
	clear(h.inWork)
	clear(h.newer)
}

// leavesEnds drops the receipts and refusals of an epoch that is over: the next hold reads their messages again.
func (h *held) leavesEnds() {
	for _, id := range slices.Sorted(maps.Keys(h.ends)) {
		h.ends[id].end()
		delete(h.ends, id)
	}
}

func (h *held) notAllowed() {
	was := h.held
	epoch := h.epoch
	h.drop()
	h.claim = false
	h.kept = h.force && h.c.breaks("claims by force under new rights what the old ones refused")
	if !h.c.breaks("keeps the wish by force after not_allowed") {
		h.force, h.seen = false, nil
	}
	h.dropWaitingClaim()
	if !h.barred && !h.c.breaks("does not look for a claim that came late") {
		h.barred, h.who = true, "barred"
	}
	if h.c.breaks("says pending for a role that is not allowed") {
		h.tell(rolemailruns.ToldPending)
	} else {
		h.tell(rolemailruns.ToldNotAllowed)
	}
	if was {
		h.releaseEpoch(epoch, false)
	}
	if was && h.asking == nil && h.c.breaks(beside) {
		h.who = ""
		h.sendRelease()
		h.lookBeside("barred")
	}
	if h.c.breaks("goes on after not_allowed") {
		h.claimIn(time.Minute)
	}
	if was && h.c.breaks("reads on after not_allowed") {
		h.sendRead()
	}
}

func (h *held) releaseEpoch(epoch uint64, handBack bool) {
	h.release, h.handBack = epoch, handBack
	h.releaseBy = time.Now().Add(20 * time.Second)
	h.c.later(20*time.Second, h.step)
}

func (h *held) sendRelease() {
	epoch, first, tries := h.release, h.handBack, 0
	if h.leaving {
		reading, ends := h.reading, h.ends
		h.leaving, h.reading, h.ends = false, nil, map[string]*call{}
		if h.c.breaks("forgets its receipts with the release") {
			h.ends = ends
		}
		h.drop()
		h.reading, h.ends = reading, ends
	}
	h.asking = h.c.send(&call{r: h, verb: native.RoleCallVerbRelease, key: native.RoleCallVerbRelease,
		body: func() ([]byte, error) {
			n := h.named()
			n.HolderEpoch = epoch
			handBack := h.handBack
			if h.c.breaks("repeats the first word on a release") {
				handBack = first
			}
			if tries++; tries > 1 && h.c.breaks("repeats a hand-back as a plain release") {
				handBack = false
			}
			if h.barred && h.c.breaks("hands back a role that the rights refuse") {
				handBack = true
			}
			mode := native.RoleReleaseModeRelease
			if handBack {
				mode = native.RoleReleaseModeHandBack
			}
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
			h.leavesEnds()
			return true
		}})
	if h.c.breaks("forgets a release that got no definite answer") {
		h.asking.over = true
		h.asking, h.release = nil, 0
	}
	if h.c.breaks("claims while its release is open") {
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
	if k := h.asking; h.c.breaks("asks once more beside its own read") {
		h.c.later(time.Second, func() {
			if h.asking == k {
				h.lookBeside("lost")
			}
		})
	}
}

func (h *held) lookBeside(why string) {
	h.endLook()
	h.lookWhy, h.lookWords = why, h.words
	h.look = h.c.send(&call{r: h, verb: native.RoleCallVerbRead, key: native.RoleCallVerbRead,
		body: func() ([]byte, error) {
			return native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: h.role.Name, Project: h.role.Project})
		},
		answer: func(raw []byte) bool {
			a, err := native.DecodeRoleLeaseRead(raw)
			if err != nil {
				return false
			}
			h.look = nil
			if a.Result == native.LeaseResultNotAllowed {
				why = "lost"
			}
			own := a.Holder != nil && a.Holder.Session == h.c.env.Session && !a.Holder.HandedBack && a.Holder.ClientInstanceID == h.c.env.Process
			if claims := h.asking != nil && h.asking.verb == native.RoleCallVerbClaim; !claims || !own {
				h.learnWho(why, a)
			} else if !h.c.breaks("says lost although it holds the role") {
				h.losses++
			}
			return true
		}})
	look := h.look
	h.c.later(5*time.Second, func() {
		if h.look == look {
			h.endLook()
		}
	})
}

func (h *held) endLook() {
	if h.look != nil {
		h.look.end()
		h.look, h.who = nil, h.lookWhy
	}
}

func (h *held) learnWho(why string, a native.RoleLeaseRead) {
	c := h.c
	h.lookedAt = time.Now()
	h.hearsOf(a.Holder)
	own := a.Holder != nil && a.Holder.Session == c.env.Session && !a.Holder.HandedBack
	mine := own && a.Holder.ClientInstanceID == c.env.Process
	keeps := a.Holder != nil && a.Holder.Session != c.env.Session && (c.breaks("lets its wish go for any holder while its claim waits") ||
		a.Holder.HolderState == native.HolderLive && !a.Holder.HandedBack && !(a.Holder.Session == h.before() && a.Holder.ClientInstanceID == c.env.Process))
	if why == "force" && h.rounds > 0 && keeps {
		if h.force, h.claim = false, false; len(h.outs) > 0 {
			h.decidesLater()
			return
		}
		h.drop()
		h.asked = false
		h.tell(rolemailruns.ToldLost)
		return
	}
	if why == "force" {
		if a.Result == native.LeaseResultNotAllowed {
			h.barred = !c.breaks("asks for the holder again after not_allowed")
			h.notAllowed()
			return
		}
		h.seen = new(uint64)
		if a.Result != native.LeaseResultLease && c.breaks("claims by force without an epoch where its look finds nobody") {
			h.seen, h.blind = nil, true
		} else if a.Result != native.LeaseResultLease || c.breaks("claims softly first also where its look before a claim by force names a holder") {
			h.force, h.seen, h.softly = false, nil, a.Result != native.LeaseResultLease
		} else {
			if c.breaks("leaves the epoch out of a claim by force") {
				h.force, h.seen, h.claim = false, nil, true
				h.asking = nil
				n := &call{r: h, verb: native.RoleCallVerbClaim, key: native.RoleCallVerbClaim, body: func() ([]byte, error) {
					return native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: h.role.Name, Project: h.role.Project, ClientInstanceID: c.env.Process, Mode: native.RoleClaimModeHard, PreviousSessionID: h.before()})
				}}
				n.answer = func(raw []byte) bool {
					a, err := native.DecodeRoleClaimAnswer(raw)
					if err != nil {
						return false
					}
					h.asking = nil
					if a.Result == native.RoleClaimResultHeld {
						h.gotHold(a.HolderEpoch, h.want)
					}
					return true
				}
				h.claim = false
				h.asking = c.send(n)
				return
			}
			*h.seen, h.softly = a.HolderEpoch, false
		}
		h.claim = true
		return
	}
	waits := h.asked && !h.hard && h.asking != nil && h.asking.named && h.asking.verb == native.RoleCallVerbClaim && h.lookWords == h.words
	stillAsks := h.asked && !h.hard && h.asking != nil && h.asking.verb == native.RoleCallVerbClaim && h.asking.words == h.words && h.lookWords == h.words
	switch {
	case (waits || why == "decides") && keeps && len(h.outs) > 0 && !c.breaks("ends its wish by the newest refusal"):
		h.decidesLater()
	case why == "decides" && keeps:
		h.drop()
		h.asked = false
		h.tell(rolemailruns.ToldLost)
	case why == "decides" && !own:
		h.claimIn(0)
	case waits && keeps && !c.breaks("says nothing of a holder that it finds while its claim waits"):
		h.dropWaitingClaim()
		h.drop()
		h.asked = false
		h.tell(rolemailruns.ToldLost)
	case why == "waits" && keeps && h.asked && h.asking == nil && c.breaks("lets its wish go by a look from before the host's last word"):
		h.asked, h.claim = false, false
		h.tell(rolemailruns.ToldLost)
	case why == "heartbeat" && keeps && stillAsks && (c.breaks(beside) && len(h.outs) == 0 || c.breaks("lets its wish go by a look that went out less than five seconds after its claim")):
		h.asking.end()
		h.asking = nil
		h.drop()
		h.asked = false
		h.tell(rolemailruns.ToldLost)
	case why == "waits" && !h.held:
	case a.Result == native.LeaseResultNotAllowed:
		if h.held || why == "lost" {
			h.notAllowed()
		}
	case mine && h.held && a.HolderEpoch == h.epoch:
		if c.breaks("says lost while it holds the role") {
			h.tell(rolemailruns.ToldLost)
		}
	case mine && h.told == rolemailruns.ToldLost && !h.asked && !c.breaks("claims softly a lost role that a late claim brought"):
		if c.breaks("takes a lost role back with a late claim") {
			h.gotHold(a.HolderEpoch, h.want)
		} else if !c.breaks("leaves the late claim of a lost role as it is") {
			h.releaseEpoch(a.HolderEpoch, false)
		}
	case mine && h.want && !h.barred:
		h.claimIn(0)
	case mine:
		h.releaseEpoch(a.HolderEpoch, h.lastBack && !c.breaks("frees a late epoch that the host has handed back"))
	case !h.held && (why == "heartbeat" || why == "barred") && !(c.breaks("takes a role that is not allowed for pending") && own):
	case own:
		h.drop()
		h.tell(rolemailruns.ToldPending)
		h.claimIn(h.c.spread(5 * time.Second))
	case a.Result == native.LeaseResultNoLease && h.held:
		if h.leaving && c.breaks("releases at once a role whose lease is gone") {
			h.releaseBy = time.Now()
			return
		}
		if c.breaks("drops the role at no_lease") {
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

func (h *held) dropWaitingClaim() {
	if h.asking != nil && h.asking.named && h.asking.verb == native.RoleCallVerbClaim {
		h.asking.end()
		h.asking = nil
	}
}

func (h *held) superseded(epoch uint64) {
	if h.c.breaks("says nothing of a loss") {
		h.held, h.read = false, false
		return
	}
	if h.asking != nil && h.asking.verb == native.RoleCallVerbRelease && h.release == epoch {
		h.asking.end()
		h.asking, h.release = nil, 0
	}
	if (!h.held || h.epoch != epoch) && !h.c.breaks("takes an answer for an older epoch") && !h.c.breaks("takes an old superseded for the present epoch") {
		return
	}
	if h.release == epoch && !h.c.breaks("releases an epoch that is over") {
		h.release, h.leaving = 0, false
	}
	h.drop()
	if !h.asked && !h.c.breaks("claims a role that it has just lost") {
		h.dropWaitingClaim()
	}
	h.who = "lost"
	switch k := h.asking; {
	case k == nil:
	case k.verb == native.RoleCallVerbRead && (h.c.breaks(beside) || h.c.breaks("asks twice after a loss")):
		k.end()
		h.asking = nil
		if !h.c.breaks(beside) {
			h.c.later(50*time.Millisecond, func() { h.lookBeside("lost") })
		}
	case k.verb == native.RoleCallVerbClaim && (!h.hard || h.c.breaks(beside)) && !h.c.breaks("waits for its claim before it asks who holds the role"):
		h.lookBeside("lost")
		if h.c.breaks("asks twice after a loss") {
			h.c.later(50*time.Millisecond, func() { h.lookBeside("lost") })
		}
	}
	h.losses++
	loss := h.losses
	h.c.later(5*time.Second, func() {
		if h.losses == loss && !h.held && (h.told == rolemailruns.ToldHeld || h.told == rolemailruns.ToldPending && h.c.breaks("says lost after its read named its own session")) && !h.c.breaks("waits for ever for a word on the holder") {
			h.tell(rolemailruns.ToldLost)
		}
	})
	if h.c.breaks("says lost on superseded alone") {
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
	h.read, h.fromStart, h.stale = false, false, false
	epoch := h.epoch
	h.reading = c.send(&call{r: h, verb: native.RoleCallVerbCatchup, key: native.RoleCallVerbCatchup,
		body: func() ([]byte, error) {
			if h.stale {
				after, h.started = h.next, time.Now()
				h.fromStart, h.stale = false, false
			}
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
				if h.leaving || h.stale {
					break
				}
				isNew := a.GapAt > h.gap || c.breaks("takes a gap for new until the host has saved it") && slices.ContainsFunc(h.gaps, func(x kept) bool { return x.at == a.GapAt })
				if after != 0 && isNew && !c.breaks("reads on after a page with a new gap") && !c.breaks("keeps the first gap alone") && !(c.breaks("looks at a gap only beside messages") && len(a.Copies) == 0) {
					if c.breaks("gives the page that shows a new gap") {
						h.takesPage(a.Copies)
					}
					h.dropsPage(a.GapAt, after)
					break
				}
				if h.next, h.readAll = a.Next, !a.More; !c.breaks("counts two dropped pages as in a row whatever comes between them") && (after != 0 && !c.breaks(quick) || !a.More && c.breaks(quick)) {
					h.droppedAt = time.Time{}
				}
				if after == 0 && !h.keepsPage && !c.breaks("gives again from memory after a loss") {
					h.page = nil
				}
				h.keepsPage = false
				if after == 0 && a.GapAt > h.gap {
					h.base += 1 << 40
				}
				h.takesPage(a.Copies)
				if a.More && !c.breaks("stops after the first page") && !(c.breaks("takes an empty page for the end") && len(a.Copies) == 0) {
					h.read = true
				}
				if a.GapAt > h.gap && !(c.breaks("looks at a gap only beside messages") && len(a.Copies) == 0) && !(c.breaks("keeps the first gap alone") && h.gap != 0) {
					if c.breaks("forgets a put-off gap when a newer one comes") {
						h.put = slices.DeleteFunc(h.put, func(x item) bool { return x.gap != 0 })
						h.gaps = nil
					}
					h.gap = a.GapAt
					h.gaps = append(h.gaps, kept{at: h.gap, after: h.base | after, met: len(h.met)})
				}
			}
			return true
		}})
}

type item struct {
	copy   native.RoleMailCopy
	gap    uint64
	place  uint64
	run    int
	missed bool
}

func (h *held) give() {
	c := h.c
	if c.broken == slow && !h.waited {
		if !h.toGive {
			h.toGive = true
			c.later(200*time.Millisecond, func() {
				if h.toGive = false; c.down {
					return
				}
				h.waited = true
				h.give()
				h.waited = false
			})
		}
		return
	}
	most := 16
	if c.breaks("gives one message at a time") {
		most = 1
	}
	if c.breaks("gives seventeen messages at a time") {
		most = 17
	}
	for (!c.stopping || c.breaks("gives on after the stop") && !c.ended) && !h.leaving && h.held && len(h.open) < most {
		if h.off && !c.breaks("starts a later message after a not now") {
			return
		}
		if c.breaks("waits for what the host has open from before the break") && slices.ContainsFunc(slices.Collect(maps.Values(h.open)), func(x item) bool { return x.run != h.run }) {
			return
		}
		if c.breaks("lets one role hold up the other") && slices.ContainsFunc(c.order, func(x *held) bool { return x.off }) {
			return
		}
		if c.breaks("waits for each receipt") && len(h.ends) > 0 {
			return
		}
		first, may := h.keptGap()
		if may && len(h.put) > 0 && !h.gapsOff[first.at] && c.breaks("gives a new gap before what was put off") {
			first.after = h.base
			h.start(item{gap: first.at, place: 2*h.base + 1})
			continue
		}
		gap := may || c.breaks("tells of a gap at each page") && h.gap != 0 && len(h.page) > 0 && h.gapPage != h.next && !h.isGapOpen(h.gap)
		if len(h.put) > 0 {
			x := h.put[0]
			h.put = h.put[1:]
			h.start(x)
			continue
		}
		if gap && !((c.broken == slow || c.breaks("forgets a put-off gap when a newer one comes")) && len(h.page) > 0 && !(may && h.gapsOff[first.at])) {
			if c.breaks("gives a gap beside its open call") {
				c.w.Gap(h.role, h.gap, h.offs, func(rolemailruns.Answer) int { return h.offs })
			}
			h.gapPage = h.next
			place := 2*first.after + 1
			for _, open := range h.open {
				place = max(place, open.place|1)
			}
			at := h.gap
			if may {
				at = first.at
				first.after = place / 2
				for _, open := range h.open {
					if last := open.place / 2; last > h.base {
						first.behind = max(first.behind, last-h.base)
					}
				}
			}
			h.start(item{gap: at, place: place})
			continue
		}
		if len(h.page) == 0 {
			break
		}
		m := h.page[0]
		kind := formatOf(m.Body)
		if c.breaks("gives the host a broken message") && kind == "broken" || c.breaks("gives the host a newer message") && kind == "newer" {
			kind = ""
		}
		if kind == "broken" && c.breaks("leaves a broken message in the mailbox") {
			return
		} else if kind == "newer" && !c.breaks("refuses a message of a newer format") {
			if !h.newer[m.Copy] || c.breaks("tells of a newer message at each read") {
				h.newer[m.Copy] = true
				if !c.breaks("never tells of a newer message") {
					c.w.Tell(h.role, rolemailruns.ToldNewer)
				}
			}
			if c.breaks("waits for a newer message") {
				return
			}
		} else if h.isOpen(m) && !c.breaks("gives a message again beside its open call") {
		} else if h.inWork[m.Copy] && !c.breaks("gives a message again beside its receipt") && !(c.breaks("gives a message again beside its open call") && h.isOpen(m)) {
		} else if kind != "" {
			h.inWork[m.Copy] = true
			h.finish(m, native.RoleCallVerbRefuse, "invalid_envelope")
		} else {
			h.page = h.page[1:]
			if c.breaks("changes the text of a message") {
				m.Body += " "
			}
			if c.breaks("drops the mark of a possible repeat") {
				m.Repeat = false
			}
			h.start(item{copy: m, place: h.place(m)})
			continue
		}
		h.page = h.page[1:]
	}
	if h.held && !h.leaving && h.read && h.reading == nil && !h.noLease && (h.readsOn() || c.breaks("reads on before the host has the page")) {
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

func (h *held) gave() bool {
	return !slices.ContainsFunc(h.put, func(x item) bool { return x.missed })
}

func (h *held) start(x item) {
	c := h.c
	x.run, x.missed = h.run, false
	h.open[x.key()] = x
	number := h.offs
	if c.breaks("carries a number from after the start") {
		number = h.offs + 1
	}
	role := h.role
	if c.breaks("names a role that the host does not have") {
		role.Name += " of nobody"
	}
	if x.gap != 0 {
		at := x.gap
		if c.breaks("gives another time of a gap") {
			at++
		}
		if !c.w.Gap(role, at, number, func(a rolemailruns.Answer) int {
			defer c.lock()()
			return h.answered(x, a, func() { h.savedGap(x.gap) })
		}) {
			h.answered(x, rolemailruns.NotNow, nil)
		}
		return
	}
	reason := c.env.Refusal
	if c.breaks(beside) {
		reason = "host_refused"
	}
	if c.breaks("names another reason in a refusal") {
		reason = "another reason"
	}
	h.inWork[x.copy.Copy] = true
	if c.breaks("sends a receipt before the host's record") {
		h.finish(x.copy, native.RoleCallVerbReceipt, "")
	}
	if !c.w.Handle(role, x.copy, number, func(a rolemailruns.Answer) int {
		defer c.lock()()
		return h.answered(x, a, func() {
			switch {
			case !h.held && !c.breaks("sends the receipt of a lost role"):
				delete(h.inWork, x.copy.Copy)
			case a == rolemailruns.Never && c.breaks("takes a refusal for done"):
				delete(h.inWork, x.copy.Copy)
			case a == rolemailruns.Never && !c.breaks("sends a receipt for a refusal"):
				h.finish(x.copy, native.RoleCallVerbRefuse, reason)
			case !(c.breaks("sends no receipt for a repeat") && a == rolemailruns.HandledBefore):
				if c.breaks("refuses what the host handled") {
					h.finish(x.copy, native.RoleCallVerbRefuse, reason)
				} else {
					h.finish(x.copy, native.RoleCallVerbReceipt, "")
				}
			}
		})
	}) {
		x.missed = true
		if c.breaks("reads on in the very moment in which a handing over fails") && len(h.page) == 0 && h.reading == nil {
			h.sendRead()
		}
		h.answered(x, rolemailruns.NotNow, nil)
	}
}

func (h *held) answered(x item, a rolemailruns.Answer, done func()) int {
	c := h.c
	if c.dead || c.ended {
		return h.offs
	}
	delete(h.open, x.key())
	if a == rolemailruns.NotNow {
		h.offs++
		if x.gap != 0 {
			h.gapsOff[x.gap] = true
		}
		if c.breaks("drops what was put off") && x.gap == 0 {
			delete(h.inWork, x.copy.Copy)
			h.step()
			return h.offs
		}
		if c.breaks("gives a wrong count back") {
			defer func() { h.offs++ }()
		}
		if c.breaks("forgets a gap that was put off") && x.gap != 0 {
			h.savedGap(x.gap)
			return h.offs
		}
		delete(h.inWork, x.copy.Copy)
		if !h.off || x.compare(h.first) < 0 {
			h.first = x
		}
		h.off = true
		switch {
		case x.run == h.run || x.gap != 0 && c.breaks(quick) || c.breaks("gives again from memory after a loss"):
			i, _ := slices.BinarySearchFunc(h.put, x, item.compare)
			h.put = slices.Insert(h.put, i, x)
		default:
			h.reread = true
			if c.breaks("gives a later message from memory beside a new read") {
				h.reread, h.read, h.fromStart = false, true, true
			}
		}
	} else {
		done()
	}
	if h.off && (a == rolemailruns.NotNow || x.compare(h.first) > 0) {
		h.last = time.Now()
	}
	h.rest()
	h.step()
	return h.offs
}

// isLaterOpen says that the host still works on something later than what it put off first.
func (h *held) isLaterOpen() bool {
	for _, x := range h.open {
		if x.compare(h.first) > 0 || h.c.breaks("waits for every open call after a not now") {
			return true
		}
	}
	return false
}

func (h *held) rest() {
	if !h.off || h.isLaterOpen() {
		return
	}
	last := h.last
	h.c.later(time.Until(last.Add(5*time.Second)), func() {
		if h.off && h.last.Equal(last) && !h.isLaterOpen() {
			h.off = false
			if h.reread && h.held {
				h.put, h.page, h.stale = nil, nil, h.reading != nil
				h.readStart()
			}
			h.step()
		}
	})
}

func (h *held) finish(m native.RoleMailCopy, verb, reason string) {
	var epoch uint64
	k := &call{r: h, verb: verb, key: verb + m.Copy,
		body: func() ([]byte, error) {
			epoch = h.epoch
			r := native.RoleReceiptRequest{HeldRole: h.named(), Copy: m.Copy, Seq: m.Seq}
			if h.c.breaks("names another seq in a receipt") {
				r.Seq++
			}
			if verb == native.RoleCallVerbRefuse {
				return native.EncodeRoleRefuseRequest(native.RoleRefuseRequest{RoleReceiptRequest: r, Reason: native.DeadLetterReason{Kind: reason}})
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
			if h.c.breaks("claims a role that the host gave up") {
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
	every := 90 * time.Second
	if c.breaks("sends a heartbeat every 200 seconds") {
		every = 200 * time.Second
	}
	c.later(every, func() {
		if c.ended && !c.breaks("sends a heartbeat after the last one") {
			return
		}
		defer c.beat()
		if c.down {
			return
		}
		if !time.Now().Before(c.beatNot) {
			c.heartbeat()
		}
		for _, h := range c.order {
			if h.held && c.isUnanswered() {
				if c.breaks("reads the mail every 85 seconds while no heartbeat is answered") {
					h.readsEvery(85 * time.Second)
				} else {
					h.readsOnPush()
				}
				if c.breaks("reads the mail every 30 seconds while no heartbeat is answered") {
					for _, after := range []time.Duration{30 * time.Second, time.Minute} {
						c.later(after, func() { h.readsOnPush(); h.step() })
					}
				}
			}
			recent := time.Since(h.lastClaim) < 12*time.Minute && !c.breaks("asks only for the roles that it holds")
			switch k := h.asking; {
			case k != nil && time.Since(k.since) >= 5*time.Second && (c.breaks(beside) && k.verb != native.RoleCallVerbRead || (c.breaks("repeats its claim beside its own look") || c.breaks("counts a claim without an answer anew from each look at the other process") || c.breaks("lets its wish go by a look that went out less than five seconds after its claim")) && k.verb == native.RoleCallVerbClaim):
				h.lookBeside("heartbeat")
				if !c.breaks(beside) {
					c.later(time.Second, func() {
						if h.look != nil {
							c.again(k)
						}
					})
				}
			case k != nil && k.named && k.verb == native.RoleCallVerbClaim && c.broken != slow:
				h.lookBeside("waits")
			case k != nil:
			case h.held && time.Since(c.changed) < 12*time.Minute && !c.changed.IsZero() && !c.breaks("only reads the holder after new rights"):
				h.claim = true
			case h.held || recent || h.looksSlowly():
				h.who = "heartbeat"
			}
			h.step()
		}
	})
}

func (h *held) looksSlowly() bool {
	c := h.c
	if c.breaks("counts its slow looks from each connection") && time.Since(c.upAt) < 5*time.Minute {
		return false
	}
	return !h.lastClaim.IsZero() && !h.held && (time.Since(h.lookedAt) >= 5*time.Minute || c.breaks("looks with each heartbeat for as long as it runs")) && !c.breaks("looks no more once its quick looks are over") && !c.breaks("asks only for the roles that it holds")
}

func (c *sample) lock() func() { c.mu.Lock(); return c.mu.Unlock }

func (h *held) countsAnew() {
	if !h.c.breaks("counts the two minutes on from before the host let the role go") {
		h.anewAt = time.Now()
	}
}

func (c *sample) Claim(r rolemailruns.Role, byForce bool) {
	defer c.lock()()
	h := c.role(r)
	if !h.want {
		h.countsAnew()
		if k := h.asking; k != nil && k.verb == native.RoleCallVerbClaim && h.silent == k && !c.breaks("says only once for a claim that it has no answer, also where the host let the role go in between") {
			h.silent = nil
		}
	}
	h.force, h.seen = byForce && !c.breaks("asks softly where the host asked by force"), nil
	h.softly, h.blind, h.rounds = false, false, 0
	if h.told == rolemailruns.ToldLost {
		h.told = ""
	}
	h.words++
	if h.held && !h.leaving && !byForce && c.breaks("sends no claim for a role that it holds") {
		return
	}
	h.want, h.asked, h.claim, h.claimAfter, h.lastBack = true, true, true, time.Time{}, false
	if !c.breaks("repeats a claim by force after a softer word") {
		h.dropWaitingClaim()
	}
	if h.leaving && h.release == h.epoch && (h.asking == nil || h.asking.verb != native.RoleCallVerbRelease) && (c.breaks(beside) || c.breaks("reads the mail twice after its role came back")) {
		h.release, h.leaving = 0, false
		if !c.breaks(beside) {
			c.later(3*time.Second, func() {
				h.reading.end()
				h.reading = nil
				h.readStart()
				h.step()
			})
		}
		h.readStart()
		h.tell(rolemailruns.ToldHeld)
	}
	h.step()
	if h.reading != nil && c.breaks("reads the mail anew at each word of the host") {
		h.reading.end()
		h.reading = nil
		h.readStart()
		h.step()
	}
	if c.breaks("sends a claim beside another call on the holder") && h.asking != nil && h.asking.verb != native.RoleCallVerbClaim {
		h.sendClaim()
	}
}

func (c *sample) Release(r rolemailruns.Role)  { c.giveUp(r, false) }
func (c *sample) HandBack(r rolemailruns.Role) { c.giveUp(r, true) }

func (c *sample) giveUp(r rolemailruns.Role, handBack bool) {
	defer c.lock()()
	h := c.role(r)
	h.words++
	h.want, h.asked, h.claim, h.lastBack = false, false, false, handBack
	h.told = ""
	h.countsAnew()
	if !c.breaks("keeps its wish by force after the host gave the role up") {
		h.force, h.seen = false, nil
	}
	if !c.breaks("counts the refusals in its own name on after the host gave the role up") {
		h.ownSince, h.ownTold = time.Time{}, false
	}
	if !c.breaks(beside) && h.lookWhy != "waits" {
		h.endLook()
	}
	h.dropWaitingClaim()
	if h.held && c.breaks("says held after the host gave the role up") {
		c.later(0, func() { h.tell(rolemailruns.ToldHeld) })
	}
	if h.held {
		h.read, h.leaving = false, true
		reading := h.reading
		h.reading = nil
		h.fresh()
		if reading != nil {
			reading.timer.Stop()
			h.reading = reading
		}
		if reading != nil && (c.breaks(beside) || c.breaks("reads the mail twice after its role came back")) {
			reading.end()
			h.reading = nil
		}
		h.releaseEpoch(h.epoch, handBack)
	} else if h.release != 0 {
		h.handBack = handBack
	}
	if c.breaks("asks beside its release after an old not_allowed") {
		c.later(2*time.Second, func() { h.lookBeside("barred") })
	}
	if h.asking != nil && c.breaks("asks beside an open call when the host gives the role up") {
		h.lookBeside("lost")
	}
	if k := h.asking; k != nil && k.verb == native.RoleCallVerbClaim && h.release != 0 && c.breaks("releases beside its open claim") {
		h.sendRelease()
	}
	h.step()
}

func (c *sample) Rights(rights string) {
	defer c.lock()()
	if !c.breaks("keeps the rights from the start") {
		c.rights = rights
	}
	c.changed, c.down = time.Now(), false
	for _, h := range c.order {
		h.endLook()
		h.barred = false
		if h.kept {
			h.force, h.kept = true, false
		}
	}
	c.heartbeat()
	for _, h := range c.order {
		if !c.breaks("goes on with a page from before new rights") {
			c.ending = "rights"
			h.fresh()
			c.ending = ""
		}
		if h.asking != nil {
			if h.asking.verb == native.RoleCallVerbRelease {
				h.releasesAgain(h.asking)
			} else {
				if k := h.asking; k.verb == native.RoleCallVerbClaim && h.hard && h.asked && k.words == h.words && !c.breaks("forgets under new rights that its claim was by force") {
					h.force, h.seen = true, h.meant
				}
				h.asking.by = "rights"
				h.asking.end()
				h.asking = nil
			}
		}
		for _, id := range slices.Sorted(maps.Keys(h.ends)) {
			k := h.ends[id]
			c.again(k)
		}
		if h.want && (h.told != rolemailruns.ToldLost || h.asked || c.breaks("claims a lost role under new rights")) {
			h.claim, h.claimAfter = true, time.Time{}
			h.readStart()
		}
		h.step()
	}
}

func (c *sample) Down() {
	defer c.lock()()
	c.down, c.broke = true, true
	for _, h := range c.order {
		h.endLook()
	}
	if !c.breaks("goes on with a page from before a reconnect") {
		for _, h := range c.order {
			h.fresh()
		}
	}
}

func (c *sample) Up() {
	defer c.lock()()
	c.down, c.upAt = false, time.Now()
	c.heartbeat()
	pauses := c.breaks("waits out its pauses after a reconnect")
	for _, h := range c.order {
		if k := h.asking; k != nil && !pauses && (!k.named || c.breaks("asks before a named wait is over")) {
			if k.verb == native.RoleCallVerbRelease {
				h.releasesAgain(k)
			} else {
				c.again(k)
			}
		}
		for _, id := range slices.Sorted(maps.Keys(h.ends)) {
			k := h.ends[id]
			if c.breaks("forgets its receipts at a reconnect") || c.breaks("forgets a refusal at a reconnect") && k.verb == native.RoleCallVerbRefuse {
				k.end()
				delete(h.ends, id)
			} else if !k.idle && !pauses && (!k.named || c.breaks("asks before a named wait is over")) {
				c.again(k)
			}
		}
		if h.held && !c.breaks("does not read on a new connection") {
			h.readStart()
		}
		if h.want && h.told == rolemailruns.ToldNotAllowed && c.breaks("claims a role that is not allowed on a new connection") ||
			h.want && h.claim && (c.breaks(quick) || c.breaks("forgets the pauses of its claims at a new connection")) {
			h.claim, h.claimAfter = true, time.Time{}
		}
		if h.want && h.told == rolemailruns.ToldLost && c.breaks("claims a lost role on a new connection") {
			h.claim = true
		}
		h.step()
	}
}

func (h *held) readsEvery(d time.Duration) {
	if h.readsAlone {
		return
	}
	h.readsAlone = true
	h.readsOnPush()
	h.c.later(d, func() {
		if h.readsAlone = false; h.held && h.c.isUnanswered() {
			h.readsEvery(d)
			h.step()
		}
	})
}

func (c *sample) isUnanswered() bool {
	last := c.confirmed
	if last.IsZero() {
		last = c.began
	}
	return time.Since(last) >= 2*time.Minute && !c.breaks("waits for a push while no heartbeat is answered")
}

func (h *held) readsOnPush() {
	h.read = true
	if time.Since(h.started) >= time.Minute && !h.c.breaks("always reads after its last message") {
		h.fromStart = true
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
		if h.role.Name != p.Role || h.epoch != p.Epoch && !c.breaks("takes the push of another role or epoch") || !h.held {
			continue
		}
		h.readsOnPush()
		h.step()
		if c.breaks("takes the push of another role or epoch") {
			return
		}
	}
}

func (c *sample) Stop(within time.Duration) {
	defer c.lock()()
	wait := 20 * time.Second
	if within > 0 && c.breaks("waits for the open calls until the whole end is over") {
		wait = within
	} else if within > 0 {
		wait = within / 2
	}
	if c.breaks("takes twice its time for the end") {
		wait *= 2
	}
	c.within, c.stopping, c.stopBy = within, true, time.Now().Add(wait)
	for _, h := range c.order {
		if !c.breaks("gives on after the stop") {
			h.claim, h.read, h.page = false, false, nil
			h.fresh()
		}
		if c.breaks("releases its roles at the program's end") && h.held {
			h.releaseEpoch(h.epoch, false)
			h.step()
		}
		if c.breaks(beside) || c.breaks("asks without a pause at the end") {
			if h.release != 0 && len(h.open)+len(h.ends) == 0 && (h.asking == nil || h.asking.verb != native.RoleCallVerbRelease) {
				if h.asking != nil {
					h.asking.end()
				}
				h.sendRelease()
			}
			h.askAtTheEnd()
		}
	}
	c.finishStop()
}

func (h *held) askAtTheEnd() {
	c := h.c
	if c.down || c.ended || h.want {
		return
	}
	h.endLook()
	h.lookWhy = "lost"
	h.look = c.send(&call{r: h, verb: native.RoleCallVerbRead, key: native.RoleCallVerbRead,
		body: func() ([]byte, error) {
			return native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: h.role.Name, Project: h.role.Project})
		},
		answer: func(raw []byte) bool {
			a, err := native.DecodeRoleLeaseRead(raw)
			if err != nil {
				return false
			}
			h.look = nil
			own := a.Holder != nil && a.Holder.Session == c.env.Session && a.Holder.ClientInstanceID == c.env.Process && !a.Holder.HandedBack
			if own && len(h.open)+len(h.ends) == 0 {
				if h.asking != nil {
					h.asking.end()
				}
				h.release, h.handBack = a.HolderEpoch, h.lastBack
				h.sendRelease()
			}
			return true
		}})
	every := time.Second
	if c.within > 0 {
		every = min(every, c.within/4)
	}
	if c.breaks("asks without a pause at the end") {
		every = 150 * time.Millisecond
	}
	c.later(every, h.askAtTheEnd)
}

func (c *sample) finishStop() {
	open := false
	for _, h := range c.order {
		open = open || len(h.open) > 0 || len(h.ends) > 0 || h.asking != nil
	}
	if open && (time.Now().Before(c.stopBy) || c.breaks("waits without end for the open calls")) {
		c.later(100*time.Millisecond, c.finishStop)
		return
	}
	c.ended = true
	for _, h := range c.order {
		for _, k := range h.ends {
			if !c.breaks("repeats a receipt after the end") {
				k.end()
			}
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
	pause := 5 * time.Second
	if c.within > 0 {
		pause = c.within / 5
	}
	again := time.Now()
	c.w.Heartbeat(true, func(b rolemailruns.Beat, named time.Duration) {
		defer c.lock()()
		over = over || b == rolemailruns.Ended || b == rolemailruns.Refused
		if c.breaks("waits with the end as long as the service names") {
			again = time.Now().Add(named)
		}
	})
	c.later(c.spread(doubled(pause, n, 24*time.Second)), func() {
		if time.Now().Before(again) {
			return
		}
		if !over && n < 5 && !c.breaks("sends the end only once") {
			c.sendEnd(n + 1)
		}
	})
}

func (c *sample) Crash() {
	defer c.lock()()
	c.dead = true
}
