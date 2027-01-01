package sessionmailruns

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outcome is what one run showed: the statements that did not hold, and all that happened. Missed says that the run did
// not reach its fault, which a library with random pauses can do by chance. Idle says that the fault changed nothing of
// what happens, so that the run shows no more than its script.
type Outcome struct {
	Broken []string
	Log    []string
	Missed bool
	Idle   bool
	calls  []*at
}

// Play plays run on a client that start starts, on a clock that the run moves. Where the host names no bound, the
// client's own end has bound at most.
func Play(t *testing.T, runs *Runs, run Run, bound time.Duration, start Start) (out Outcome) {
	t.Helper()
	synctest.Test(t, func(*testing.T) {
		w := &world{
			data: runs, bound: bound, run: run, make: start, rights: "full", liveWorks: true, missed: len(run.Faults) > 0,
			count: map[string]int{}, requests: map[string]string{}, stores: newStores(runs, sessionID), running: newRunning(),
			host: hostRecord{handled: map[string]bool{}, asked: map[string]int{}},
		}
		if run.Script.KeptFor > 0 {
			w.stores.kept = run.Script.KeptFor.d()
		}
		first := seconds(0)
		for _, s := range run.Script.Steps {
			first = min(first, s.At)
		}
		w.begin = time.Now().Add(-first.d())
		w.host.ListConfirmedAt = w.begin.Add(-time.Hour)
		w.newJudge()
		if run.Script.New {
			w.host.IsNew, w.stores.ownEnd = true, false
		} else {
			w.stores.take("full", nil, true)
			w.stores.fanOutList = w.stores.list.ListSeq
			w.host.List = &List{At: w.stores.list.SessionListBase, LeavesOut: map[string][]string{}}
		}
		last := time.Duration(0)
		for _, s := range run.Script.Steps {
			time.Sleep(s.At.d() - time.Since(w.begin))
			w.step(s)
			last = max(last, s.At.d()+s.For.d()+s.HostTakes.d()*time.Duration(1+max(s.Count, len(s.Kinds))/mostOpen)+time.Duration(max(s.Count, len(s.Kinds)))*s.Every.d())
		}
		for {
			w.mu.Lock()
			end := max(last, w.lastFault.Sub(w.begin), w.busyUntil.Sub(w.begin)) + runs.QuietFor.d()
			w.mu.Unlock()
			left := end - time.Since(w.begin)
			if left <= 0 {
				break
			}
			time.Sleep(left)
		}
		w.mu.Lock()
		w.judgeQuiet()
		out = Outcome{Broken: w.broken, Log: w.log, Missed: w.missed, Idle: run.changesNothing(w.log), calls: w.went}
		w.halt()
		w.mu.Unlock()
		time.Sleep(time.Second)
	})
	return out
}

// changesNothing says that log is that of the script without the fault, but for the word on the fault itself. A call that
// is taken in twice is another matter: only the service sees the second one, and it has to change nothing.
func (r Run) changesNothing(log []string) bool {
	if slices.ContainsFunc(r.Faults, func(f At) bool { return f.Fault.Name == "request_twice" }) {
		return false
	}
	isFault := func(line string) bool { return strings.HasPrefix(strings.TrimLeft(line, " -.0123456789"), "fault: ") }
	return r.asItStands != nil && slices.Equal(slices.DeleteFunc(slices.Clone(log), isFault), r.asItStands)
}

func (w *world) step(s Step) {
	switch s.Do {
	case "start":
		w.start()
		return
	case "break":
		w.breakConnection()
		return
	case "rights":
		w.mu.Lock()
		w.say("== the rights are %s", s.Rights)
		w.mu.Unlock()
		w.setRights(s.Rights)
		return
	case "crash":
		w.mu.Lock()
		o := w.out
		w.mu.Unlock()
		w.crash(o)
		return
	}
	w.mu.Lock()
	client, runs := w.client, w.out != nil
	after := func() {}
	w.say("== %s %s", s.Do, strings.Join(slices.Concat(s.Kinds, s.Topics, s.Follow, s.Unfollow, []string{s.Topic, s.Store, s.To, s.Name, s.Message}), " "))
	switch s.Do {
	case "store":
		n := max(s.Count, 1) * len(s.Kinds)
		for i := range n {
			project := ""
			if len(s.Projects) > 0 {
				project = s.Projects[i%len(s.Projects)]
			}
			if s.Every == 0 {
				w.stored(s, s.Kinds[i%len(s.Kinds)], project)
				continue
			}
			w.locked(time.Duration(i)*s.Every.d(), func() { w.stored(s, s.Kinds[i%len(s.Kinds)], project) })
		}
	case "live":
		w.liveWorks = s.Works
	case "moment":
		w.stores.moments[s.Name] = w.stores.snapshot()
	case "restore":
		w.stores.restore(s.Store, s.To, s.Identity == "new", s.Identity == "unnoticed")
		if s.Store == "log" || s.Store == "lists" {
			w.losesTheLog()
		}
	case "stop", "end":
		if w.stopping || w.ending {
			w.say("the host has stopped the program already")
			break
		}
		w.stops(s.Do == "stop", s.Within.d())
		after = func() {
			if s.Do == "stop" {
				client.Stop(s.Within.d())
			} else {
				client.End(s.Within.d())
			}
		}
	case "follow", "unfollow":
		var changes []Change
		for _, topic := range w.data.topics(slices.Concat(s.Topics, nonEmpty(s.Topic))) {
			changes = append(changes, w.host.wish(topic, s.Do == "unfollow"))
		}
		w.judgeWishes(changes)
		after = func() { client.Change(changes...) }
	case "other_program":
		var topics []string
		rights := cmp.Or(s.Rights, "full")
		if list := w.stores.list; list != nil {
			gone := w.data.topics(s.Unfollow)
			topics = slices.DeleteFunc(slices.Clone(list.topics), func(topic string) bool { return slices.Contains(gone, topic) })
			rights = cmp.Or(s.Rights, list.rights)
		}
		for _, topic := range w.data.topics(s.Follow) {
			if !slices.Contains(topics, topic) {
				topics = append(topics, topic)
			}
		}
		w.stores.take(rights, topics, w.stores.list == nil)
		for _, topic := range w.data.topics(slices.Concat(s.Follow, s.Unfollow)) {
			delete(w.stores.list.takenOff, topic)
		}
		if s.Others {
			w.stores.list.others, w.stores.lacked[""] = true, w.stores.list.ListSeq
		}
	case "host_has":
		w.host.ListWasAsked, w.host.notKnown = s.Mark || w.out != nil && w.host.ListWasAsked, s.NotKnown
		if s.NoList {
			w.host.List = nil
		}
		if s.ListSeq > 0 {
			w.host.List.At.ListSeq = s.ListSeq
		}
		for _, topic := range w.data.topics(s.FollowedBy) {
			w.host.wish(topic, false)
			w.host.Changes[len(w.host.Changes)-1].WasFollowed = true
		}
	case "host_forgets":
		w.host.List = nil
		w.host.follows = append(w.host.follows, w.data.topics(s.Topics)...)
	case "lose", "find":
		m := w.message(s.Message)
		for i := range w.stores.box.copies {
			if c := &w.stores.box.copies[i]; c.message == m {
				c.missing = s.Do == "lose"
			}
		}
	case "lag":
		w.stores.view = w.stores.box.last - uint64(s.Copies)
		w.locked(s.For.d(), func() { w.stores.view = 0 })
	case "copy_again":
		for _, c := range w.stores.copyAgain(max(s.Copies, 1)) {
			w.sendLive(c, false)
		}
	case "later":
		w.stores.laterUntil, w.stores.laterWait = time.Now().Add(s.For.d()), cmp.Or(s.Within.d(), w.data.World.LaterWait.d())
	case "other_receipt":
		m := w.message(s.Message)
		for _, c := range w.stores.box.copies {
			if c.message == m {
				w.stores.record.place = native.SessionPlace{Seq: c.seq, LogID: c.logID, LogSeq: c.logSeq}
			}
		}
		w.judgeOtherReceipt()
	case "taken_off":
		topic := w.data.World.Topics[s.Topic].Topic
		if l := w.stores.list; l != nil {
			w.stores.take(l.rights, slices.DeleteFunc(slices.Clone(l.topics), func(x string) bool { return x == topic }), false)
			w.stores.list.takenOff[topic] = native.SessionTopicReasonPrivateProject
			w.stores.movedIn = slices.DeleteFunc(slices.Clone(w.stores.movedIn), func(x string) bool { return x == topic })
		}
	case "unknown":
		w.unknownUntil, w.unknownWait = time.Now().Add(s.For.d()), cmp.Or(s.Within.d(), w.data.World.Unavailable.d())
	case "changes_find_no_list":
		w.changesFindNone = time.Now().Add(s.For.d())
	case "mail_no_list":
		w.noListUntil = time.Now().Add(s.For.d())
	case "ask":
		after = func() { w.judgeAsked(client.Status(), *s.Says) }
	case "list_says_ended":
		w.listEndedUntil = time.Now().Add(s.For.d())
	case "removals_stay":
		w.stores.removalsStay = time.Now().Add(s.For.d())
	case "list_waits":
		w.listWaitsUntil = time.Now().Add(s.For.d())
	case "place_stays":
		w.stores.placeStays = time.Now().Add(s.For.d())
	case "mail_says_more":
		w.stores.saysMore = time.Now().Add(s.For.d())
	case "mail_known_again":
		w.stores.knownAgain = time.Now().Add(s.For.d())
	case "mail_names_none":
		w.stores.namesNone = time.Now().Add(s.For.d())
	case "servers_differ":
		w.stores.differ = time.Now().Add(s.For.d())
	case "answers_late":
		w.lateUntil, w.lateFor = time.Now().Add(s.For.d()), s.Within.d()
	case "live_waits":
		w.liveWaitsUntil, w.liveWaits = time.Now().Add(s.For.d()), s.Within.d()
	case "page_stays":
		w.stores.pageStays = time.Now().Add(s.For.d())
	case "moved_in":
		w.stores.movedIn = w.data.topics([]string{s.Topic})
	case "mail_waits":
		w.mailWaitsUntil = time.Now().Add(s.For.d())
	case "heartbeat_waits":
		w.beatWait = s.Within.d()
	case "long_wait":
		w.longWait = cmp.Or(s.Within.d(), 30*longestWait)
	case "page_waits":
		w.stores.pageWaits = s.Within.d()
	case "note_gap":
		w.stores.addGap(s.Name, uint64(time.Now().UnixMilli()), uint64(s.Count), false)
	case "slow_saves":
		w.savesSlowUntil, w.savesTake = time.Now().Add(s.For.d()), s.Within.d()
	case "slow":
		w.slowUntil, w.slowFor = time.Now().Add(s.For.d()), s.Within.d()
	case "away":
		w.awayUntil = time.Now().Add(s.For.d())
	case "wait_before":
		if c := w.copyOfMessage(w.message(s.Message)); c != nil {
			c.judgedFrom = time.Now().Add(s.For.d())
		}
	default:
		panic("no such step: " + s.Do)
	}
	w.mu.Unlock()
	if runs {
		after()
	}
}

func (w *world) stops(stop bool, within time.Duration) {
	w.stopping, w.ending = stop, !stop
	w.judgeStops(within)
}

func nonEmpty(word string) []string {
	if word == "" {
		return nil
	}
	return []string{word}
}

func (w *world) copyOfMessage(m *message) *stored {
	for i := range w.stores.box.copies {
		if c := &w.stores.box.copies[i]; c.message == m {
			return c
		}
	}
	return nil
}

func (w *world) stored(s Step, kind, project string) {
	if project == "" && slices.Contains([]string{kindOwnOrder, kindForeign, kindElsewhere, kindMisshapen, kindLaterOrder}, kind) {
		project = "ACME"
	}
	n := len(w.messages) + 1
	name := fmt.Sprintf("m%d", n)
	sum := sha256.Sum256([]byte(name))
	m := &message{name: name, kind: kind, project: project, id: hex.EncodeToString(sum[:]), at: time.Now(), bad: s.Bad}
	if s.Topic != "" {
		m.topic, m.project = w.data.World.Topics[s.Topic].Topic, w.data.World.Topics[s.Topic].Project
	}
	switch kind {
	case kindSlow, kindOffLate, kindNeverLate:
		m.hostTakes = s.HostTakes.d()
	case kindNeverReady:
		m.readyAfter = s.HostTakes.d()
	case kindKnown:
		w.host.handled[m.id] = true
	}
	w.messages = append(w.messages, m)
	if kind == kindOtherOwner {
		w.sendLive(&stored{message: m, seq: w.stores.box.last + 1, before: w.stores.box.last, logID: w.stores.log.id, logSeq: w.stores.next(), listSeq: w.stores.fanOutList, at: m.at, rights: w.connRights}, false)
		return
	}
	w.stores.fansOut()
	c := w.stores.publish(m)
	if c == nil {
		w.say("%s is stored (%s), and nobody follows %s", name, kind, s.Topic)
		return
	}
	w.say("%s is stored (%s) as %d", name, kind, c.seq)
	w.sendLive(c, s.OldList)
}
