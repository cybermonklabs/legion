package sessionmailruns

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Answer is the host's answer to an item.
type Answer string

// The answers of a host. NotNow and Never both put off a gap, and a message that cannot be read.
const (
	Handled Answer = "handled"
	NotNow  Answer = "not now"
	Never   Answer = "never"
)

// Item is one thing that the library gives its host. Exactly one field is set.
type Item struct {
	Mail       *native.SessionMailCopy
	Unreadable *Unreadable
	Gap        *Gap
}

// Unreadable is a message that this release cannot read. Newer says that a later one can, and Format is the number
// that the text names, 0 if it names none.
type Unreadable struct {
	MessageID string
	Newer     bool
	Format    float64
}

// Gap is a gap as the service names it. FollowsSlept says that the topics brought nothing in that time.
type Gap struct {
	native.SessionMailPageGap
	FollowsSlept bool
}

// Change is one wish of the host's agent: to follow Topic, or with Ends to follow it no more.
type Change struct {
	ID, Topic         string
	Ends, WasFollowed bool
}

// List is a list of the service as the host saves it.
type List struct {
	At        native.SessionListBase
	Topics    []string
	LeavesOut map[string][]string
}

// TopicWord is a topic that changed without the host, or that is refused, with the reason and what to follow instead.
type TopicWord struct{ Topic, Reason, Instead string }

// News is what the host saves in one write. An empty field is no news.
type News struct {
	Answered                   []string
	List                       *List
	Changes                    []Change
	Refused, TakenOff, TakenOn []TopicWord
	FollowsGone                bool
	ListWasAsked               bool
	ListAskIsOver              bool
	PathChangeSaved            string
	Missing                    []Missing
	ProjectRecord              string
}

// Missing is a time in which mail of Project can be missing, or of projects that nobody can name where it is empty.
type Missing struct {
	Project      string
	Since, Until time.Time
}

// Saved is what the host has saved, and gives a client at its start.
type Saved struct {
	Changes         []Change
	List            *List
	ListConfirmedAt time.Time
	PathChangeSaved string
	ListWasAsked    bool
	ProjectRecord   string
	IsNew           bool
}

// ToldKind is the kind of a word that the host only hears.
type ToldKind string

// What a host is told.
const (
	ToldLastHandled     ToldKind = "the last message that was handled"
	ToldMailSilent      ToldKind = "the mail stands still"
	ToldMailAnswers     ToldKind = "the mail moves again"
	ToldChangesSilent   ToldKind = "changes have no answer"
	ToldChangesAnswered ToldKind = "the changes have an answer"
	ToldCallUnfit       ToldKind = "a call is malformed"
)

// Told is a word of the library to its host.
type Told struct {
	Kind      ToldKind
	Since     time.Time
	Topics    []string
	Call      string
	MessageID string
}

type hostRecord struct {
	Saved
	follows   []string
	notKnown  bool
	handled   map[string]bool
	gaps      []native.SessionMailPageGap
	changes   int
	failUntil time.Time
	asked     map[string]int
	toldOff   map[string]string
	toldMoves map[string]bool
}

func (h *hostRecord) saved() Saved {
	s := h.Saved
	s.Changes = slices.Clone(h.Changes)
	if h.List != nil {
		l := *h.List
		s.List = &l
	}
	s.IsNew = h.IsNew && h.List == nil
	return s
}

func (h *hostRecord) wish(topic string, ends bool) Change {
	h.changes++
	c := Change{ID: fmt.Sprintf("change-%d", h.changes), Topic: topic, Ends: ends}
	waiting := slices.DeleteFunc(slices.Clone(h.Changes), func(x Change) bool { return x.Topic != topic })
	switch {
	case ends:
	case len(waiting) > 0:
		last := waiting[len(waiting)-1]
		c.WasFollowed = !last.Ends && last.WasFollowed
	default:
		c.WasFollowed = h.List != nil && slices.Contains(h.List.Topics, topic)
	}
	h.Changes = append(h.Changes, c)
	h.settle()
	return c
}

func (h *hostRecord) settle() {
	if h.List != nil {
		h.follows = slices.Clone(h.List.Topics)
	}
	for _, c := range h.Changes {
		h.follows = slices.DeleteFunc(h.follows, func(topic string) bool { return topic == c.Topic })
		if !c.Ends {
			h.follows = append(h.follows, c.Topic)
		}
	}
}

// endsWithAFollow says that the newest word on the topic that waits is a follow.
func (h *hostRecord) endsWithAFollow(topic string) bool {
	follows := false
	for _, c := range h.Changes {
		if c.Topic == topic {
			follows = !c.Ends
		}
	}
	return follows
}

func (h *hostRecord) save(news News) {
	var gone []string
	h.Changes = slices.DeleteFunc(slices.Clone(h.Changes), func(c Change) bool { return slices.Contains(news.Answered, c.ID) })
	for _, c := range slices.Backward(news.Changes) {
		if !slices.ContainsFunc(h.Changes, func(x Change) bool { return x.ID == c.ID }) {
			h.Changes = append([]Change{c}, h.Changes...)
		}
	}
	for _, off := range news.TakenOff {
		if off.Reason != changedElsewhere {
			h.Changes = slices.DeleteFunc(h.Changes, func(c Change) bool { return c.Topic == off.Topic && !c.Ends && c.WasFollowed })
			gone = append(gone, off.Topic)
			if h.toldOff == nil {
				h.toldOff = map[string]string{}
			}
			h.toldOff[off.Topic] = off.Reason
			delete(h.toldMoves, off.Topic)
		}
	}
	for _, on := range news.TakenOn {
		if on.Reason == "move" {
			if h.toldMoves == nil {
				h.toldMoves = map[string]bool{}
			}
			h.toldMoves[on.Topic] = true
		}
		for i := range h.Changes {
			if h.Changes[i].Topic == on.Topic {
				h.Changes[i].WasFollowed = false
			}
		}
	}
	if news.List != nil {
		l := *news.List
		h.List = &l
	}
	h.follows = slices.DeleteFunc(slices.Clone(h.follows), func(topic string) bool { return slices.Contains(gone, topic) })
	if h.List != nil && len(gone) > 0 {
		l := *h.List
		l.Topics = slices.DeleteFunc(slices.Clone(l.Topics), func(topic string) bool { return slices.Contains(gone, topic) })
		l.LeavesOut = maps.Clone(l.LeavesOut)
		maps.DeleteFunc(l.LeavesOut, func(topic string, _ []string) bool { return slices.Contains(gone, topic) })
		h.List = &l

	}
	if news.FollowsGone && h.List != nil {
		h.List = &List{At: h.List.At, LeavesOut: map[string][]string{}}
	}
	if news.FollowsGone {
		h.follows, h.notKnown = nil, false
	}
	if news.ListWasAsked {
		h.ListWasAsked = true
	}
	if news.ListAskIsOver {
		h.ListWasAsked = false
	}
	h.PathChangeSaved = cmp.Or(news.PathChangeSaved, h.PathChangeSaved)
	h.ProjectRecord = cmp.Or(news.ProjectRecord, h.ProjectRecord)
	h.settle()
}

type order struct {
	mailbox int
	seq     uint64
	gap     bool
	turn    int
}

func (a order) compare(b order) int {
	if a.mailbox == b.mailbox && !a.gap && !b.gap {
		return cmp.Or(cmp.Compare(a.seq, b.seq), cmp.Compare(a.turn, b.turn))
	}
	return cmp.Compare(a.turn, b.turn)
}

type hostCall struct {
	name    string
	message *message
	unread  *Unreadable
	gap     *Gap
	order   order
	box     string
	stale   bool
	answer  func(Answer) int
	at      *at
}

type running struct {
	open   []*hostCall
	back   int
	turns  int
	saving bool
}

func newRunning() running { return running{} }

// Give gives the host one item. The call carries number, how many "not now"s the library had taken in when it
// started, and answer gives that count back. It returns false where the giving itself fails: the host has nothing,
// answer is not called, and the library counts a "not now".
func (o *Outside) Give(item Item, number int, answer func(Answer) int) bool {
	taken, stops := o.world.give(o, item, number, answer)
	if stops != "" {
		o.world.mu.Lock()
		client := o.client
		o.world.mu.Unlock()
		if stops == "host_ends" {
			client.End(0)
		} else {
			client.Stop(0)
		}
	}
	return taken
}

func (w *world) give(o *Outside, item Item, number int, answer func(Answer) int) (taken bool, stops string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true, ""
	}
	c := &hostCall{answer: answer}
	w.turns++
	c.order, c.box = order{mailbox: w.stores.ids["m"], turn: w.turns}, w.box
	id := ""
	switch {
	case item.Gap != nil:
		c.gap, c.order.gap, c.name = item.Gap, true, gapName(item.Gap.GapID)
	case item.Unreadable != nil:
		c.unread, id = item.Unreadable, item.Unreadable.MessageID
	case item.Mail != nil:
		id, c.order.seq = item.Mail.MessageID, item.Mail.Seq
	}
	if c.gap == nil {
		i := slices.IndexFunc(w.messages, func(m *message) bool { return m.id == id })
		if i < 0 {
			w.fail("as it is", "the host gets a message that nobody stored: %q", id)
			return true, ""
		}
		c.message = w.messages[i]
		c.name = c.message.name
	}
	w.say("host gets %s with %d", c.name, number)
	c.at = w.fault(callGive)
	c.stale = number < w.back
	c.at.waitsNo, c.at.unlike = c.stale || c.message != nil && c.message.hostTakes >= w.data.World.SaveWaits.d(), c.gap != nil || c.unread != nil
	if c.at.due == "host_not_given" || c.at.due == "host_stops" || c.at.due == "host_ends" || c.at.due == "host_waits" && !c.stale {
		w.takes(c.at)
	}
	highest := w.highest
	w.judgeGiven(c, item)
	if c.at.due == "host_not_given" {
		w.highest, w.mayBeHighest = highest, max(w.mayBeHighest, w.highest)
		w.say("the host does not get %s", c.name)
		w.judgeAnswered(c, NotNow)
		return false, ""
	}
	w.open = append(w.open, c)
	takes := w.data.World.HostTakes.d()
	switch {
	case c.at.due == "host_waits":
		takes = max(takes, w.data.World.SaveWaits.d())
		if c.message != nil {
			takes = max(takes, c.message.hostTakes)
		}
	case c.message != nil && c.message.hostTakes > 0:
		takes = c.message.hostTakes
	}
	if c.stale {
		takes = 0
	}
	w.busyUntil = latest(w.busyUntil, time.Now().Add(takes))
	w.later(takes, func() { w.decide(o, c) })
	if c.at.due == "host_stops" || c.at.due == "host_ends" {
		stops = c.at.due
		w.stops(stops == "host_stops", 0)
	}
	return true, stops
}

func gapName(id string) string { return "gap " + id }

func (w *world) decide(o *Outside, c *hostCall) {
	status := w.status(o)
	w.mu.Lock()
	if o != w.out || !slices.Contains(w.open, c) {
		w.mu.Unlock()
		return
	}
	h, a := &w.host, Handled
	known := c.message != nil && h.handled[c.message.id]
	offs := 0
	if c.message != nil && (c.message.kind == kindOffOnce || c.message.kind == kindOffLate) {
		offs = 1
	}
	if c.message != nil && c.message.kind == kindNeverReady && time.Since(c.message.at) < c.message.readyAfter {
		offs = h.asked[c.name] + 1
	}
	switch {
	case c.stale, h.asked[c.name] < offs && !known, c.at.due == "host_not_now":
		a = NotNow
	case c.at.due == "host_never":
		a = Never
	case c.message != nil && c.unread == nil && (c.message.kind == kindNever || c.message.kind == kindNeverLate || c.message.isInAnotherMode() && !known):
		a = Never
	}
	if a == NotNow || a == Never && c.at.unlike {
		if c.at.due == "host_not_now" || c.at.due == "host_never" {
			w.takes(c.at)
		}
		off := []*hostCall{c}
		for _, x := range w.open {
			if x != c && x.order.compare(c.order) > 0 {
				off = append(off, x)
			}
		}
		slices.SortFunc(off, func(x, y *hostCall) int { return y.order.compare(x.order) })
		for _, x := range off {
			h.asked[x.name]++
		}
		w.mu.Unlock()
		for _, x := range off {
			if x == c {
				w.answers(o, x, a)
			} else {
				w.answers(o, x, NotNow)
			}
		}
		return
	}
	c.at.written = true
	if c.at.due == "crash_before_save" || c.at.due == "crash_after_save" {
		w.takes(c.at)
	}
	if c.at.due == "crash_before_save" {
		w.mu.Unlock()
		w.crash(o)
		return
	}
	switch {
	case c.gap != nil:
		h.gaps = append(h.gaps, c.gap.SessionMailPageGap)
	case c.unread == nil && a == Handled:
		h.handled[c.message.id] = true
	}
	if status.ListConfirmedAt.After(h.ListConfirmedAt) {
		h.ListConfirmedAt = status.ListConfirmedAt
	}
	crash := c.at.due == "crash_after_save"
	w.mu.Unlock()
	if crash {
		w.crash(o)
		return
	}
	w.answers(o, c, a)
}

func (w *world) status(o *Outside) Status {
	w.mu.Lock()
	client, runs := w.client, o == w.out
	w.mu.Unlock()
	if !runs {
		return Status{}
	}
	return client.Status()
}

func (w *world) answers(o *Outside, c *hostCall, a Answer) {
	w.mu.Lock()
	if o != w.out || !slices.Contains(w.open, c) {
		w.mu.Unlock()
		return
	}
	w.say("host answers %s: %s", c.name, a)
	w.open = slices.DeleteFunc(slices.Clone(w.open), func(x *hostCall) bool { return x == c })
	w.judgeAnswered(c, a)
	w.mu.Unlock()
	number := c.answer(a)
	w.mu.Lock()
	defer w.mu.Unlock()
	if o == w.out {
		w.back = max(w.back, number)
	}
}

var errSave = errors.New("the host cannot write")

// Save has the host save news in one write. With an error nothing is saved.
func (o *Outside) Save(news News, stored func(error)) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	w.say("save %s", w.newsText(news))
	f := w.fault(callSave)
	w.takes(f)
	if w.saving {
		w.fail("save", "a second save goes to the host while one is out")
	}
	w.saving = true
	w.judgeSave(news)
	after := w.saveTakes()
	switch f.due {
	case "save_waits":
		after = w.data.World.SaveWaits.d()
	case "save_fails":
		w.host.failUntil = time.Now().Add(after)
	case "save_fails_long":
		w.host.failUntil = time.Now().Add(w.data.World.SaveWaits.d())
	}
	fails := !time.Now().Add(after).After(w.host.failUntil)
	w.later(after, func() {
		w.mu.Lock()
		if o != w.out {
			w.mu.Unlock()
			return
		}
		if f.due == "crash_before_save" {
			w.mu.Unlock()
			w.crash(o)
			return
		}
		w.saving = false
		var err error
		if fails {
			err = errSave
			w.say("     the host cannot save it")
		} else {
			w.host.save(news)
			w.say("     it is saved")
		}
		w.judgeSaved(news, err)
		w.mu.Unlock()
		if f.due == "crash_after_save" {
			w.crash(o)
			return
		}
		stored(err)
	})
}

// WholeList asks the host for every topic that its agent follows. The host saves each as a change without an answer,
// and then answers with these. Known is false where the host does not know them.
func (o *Outside) WholeList(answer func(changes []Change, known bool)) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	w.say("the host is asked for its whole list")
	f := w.fault(callWhole)
	w.takes(f)
	w.judgeHostAsked()
	after := w.saveTakes()
	if f.due == "save_waits" {
		after = w.data.World.SaveWaits.d()
	}
	w.later(after, func() {
		w.mu.Lock()
		if o != w.out {
			w.mu.Unlock()
			return
		}
		if f.due == "crash_before_save" {
			w.mu.Unlock()
			w.crash(o)
			return
		}
		var out []Change
		known := !w.host.notKnown
		if known {
			for _, topic := range slices.Clone(w.host.follows) {
				if i := slices.IndexFunc(w.host.Changes, func(c Change) bool { return c.Topic == topic && !c.Ends }); i >= 0 {
					out = append(out, w.host.Changes[i])
					continue
				}
				out = append(out, w.host.wish(topic, false))
			}
		}
		w.say("     the host names %d topics, known %v", len(out), known)
		w.judgeNamed(out, known)
		w.mu.Unlock()
		if f.due == "crash_after_save" {
			w.crash(o)
			return
		}
		answer(out, known)
	})
}

// Tell is a word of the library that its host only hears.
func (o *Outside) Tell(t Told) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return
	}
	w.say("host is told: %s %s", t.Kind, t.Call)
	w.judgeTold(t)
}

func (w *world) newsText(n News) string {
	text := ""
	add := func(format string, args ...any) { text += " " + fmt.Sprintf(format, args...) }
	if n.List != nil {
		add("list %d %v", n.List.At.ListSeq, w.short(n.List.Topics))
	}
	if len(n.Answered) > 0 {
		add("answered %v", n.Answered)
	}
	for kind, words := range map[string][]TopicWord{"refused": n.Refused, "taken off": n.TakenOff, "taken on": n.TakenOn} {
		for _, word := range words {
			add("%s %s (%s)", kind, w.data.shortTopic(word.Topic), word.Reason)
		}
	}
	for _, c := range n.Changes {
		add("change %s %s", c.ID, w.data.shortTopic(c.Topic))
	}
	for word, on := range map[string]bool{"follows gone": n.FollowsGone, "list was asked": n.ListWasAsked, "list ask is over": n.ListAskIsOver} {
		if on {
			add("%s", word)
		}
	}
	for _, m := range n.Missing {
		add("missing %s", m.Project)
	}
	return text
}

func (w *world) saveTakes() time.Duration {
	if time.Now().Before(w.savesSlowUntil) {
		return w.savesTake
	}
	return w.data.World.SaveAfter.d()
}
