package sessionmailruns

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	toldWithin = 10 * time.Second
	sinceSlack = givenUpAfter + time.Second
)

type toldKnown struct {
	unknownSince time.Time
	offSince     map[string]time.Time
	silent       bool
	wishSince    map[string]time.Time
	wishesSilent map[string]bool
	unfit        map[string]bool
	unfitTold    map[string]bool
}

func newToldKnown() toldKnown {
	return toldKnown{offSince: map[string]time.Time{}, wishSince: map[string]time.Time{}, wishesSilent: map[string]bool{}, unfit: map[string]bool{}, unfitTold: map[string]bool{}}
}

func (w *world) standsSince() (time.Time, string) {
	var since time.Time
	why := ""
	first := func(at time.Time, text string) {
		if !at.IsZero() && (since.IsZero() || at.Before(since)) {
			since, why = at, text
		}
	}
	for key, p := range w.pace {
		if verb, _, _ := strings.Cut(key, " "); verb != callHeartbeat && verb != native.SessionCallVerbList {
			first(p.since, key+" has no answer")
		}
	}
	first(w.unknownSince, "the service does not know the mail")
	for name, at := range w.offSince {
		first(at, name+" is put off")
	}
	return since, why
}

func (w *world) owesWords() []debt {
	var out []debt
	if w.stopping || w.ending {
		return nil
	}
	if w.mayHearHandled != "" {
		out = append(out, debt{key: "last handled", statement: "handled", text: "the host does not hear which message was handled last", within: atOnce})
	}
	since, why := w.standsSince()
	if !w.silent && !since.IsZero() {
		out = append(out, debt{key: "silent " + since.String(), statement: "standstill", text: "the host does not hear that the mail stands still: " + why, from: since.Add(silentAfter), within: toldWithin})
	}
	if w.silent && since.IsZero() {
		out = append(out, debt{key: "moves", statement: "standstill", text: "the host does not hear that the mail moves again", within: atOnce})
	}
	for topic, at := range w.wishSince {
		if !w.wishesSilent[topic] {
			out = append(out, debt{key: "wish silent " + topic, statement: "standstill", text: fmt.Sprintf("the host does not hear that %s has had no answer", w.data.shortTopic(topic)), from: at.Add(silentAfter), within: toldWithin})
		}
	}
	for topic := range w.wishesSilent {
		if _, waits := w.wishSince[topic]; !waits {
			out = append(out, debt{key: "wish answered " + topic, statement: "standstill", text: fmt.Sprintf("the host does not hear that %s has an answer", w.data.shortTopic(topic)), within: atOnce})
		}
	}
	for verb := range w.unfit {
		if !w.unfitTold[verb] {
			out = append(out, debt{key: "unfit " + verb, statement: "standstill", text: "the host does not hear that the service called " + verb + " malformed", within: atOnce})
		}
	}
	return out
}

func (w *world) watchWishes() {
	for _, c := range w.host.Changes {
		if _, ok := w.wishSince[c.Topic]; !ok && !w.settled[c.ID] {
			w.wishSince[c.Topic] = time.Now()
		}
	}
	for topic := range w.wishSince {
		if len(w.waiting(topic)) == 0 {
			delete(w.wishSince, topic)
		}
	}
}

func (w *world) judgeTold(t Told) {
	defer w.check()
	now := time.Now()
	switch t.Kind {
	case ToldLastHandled:
		if t.MessageID != w.mayHearHandled {
			w.fail("handled", "the host hears that %s was handled last, and no page said so", w.nameOf(t.MessageID))
		}
		w.mayHearHandled = ""
	case ToldMailSilent:
		since, _ := w.standsSince()
		switch {
		case w.silent:
			w.fail("standstill", "the host hears again that the mail stands still")
		case since.IsZero() || now.Sub(since) < silentAfter:
			w.fail("standstill", "the host hears that the mail stands still, and it has moved")
		case t.Since.Sub(since).Abs() > sinceSlack:
			w.fail("standstill", "the host hears that the mail stands still since %s, and it was %s", t.Since.Sub(w.begin), since.Sub(w.begin))
		}
		w.silent = true
	case ToldMailAnswers:
		if since, why := w.standsSince(); !w.silent || !since.IsZero() {
			w.fail("standstill", "the host hears that the mail moves again: it was told of a standstill %v, and still %s", w.silent, why)
		}
		w.silent = false
	case ToldChangesSilent:
		for _, topic := range t.Topics {
			at, waits := w.wishSince[topic]
			if !waits || w.wishesSilent[topic] || now.Sub(at) < silentAfter {
				w.fail("standstill", "the host hears that %s has had no answer for two minutes: it waits %v, heard before %v", w.data.shortTopic(topic), waits, w.wishesSilent[topic])
			}
			w.wishesSilent[topic] = true
		}
	case ToldChangesAnswered:
		for _, topic := range t.Topics {
			if _, waits := w.wishSince[topic]; waits || !w.wishesSilent[topic] {
				w.fail("standstill", "the host hears that %s has an answer: it still waits %v", w.data.shortTopic(topic), waits)
			}
			delete(w.wishesSilent, topic)
		}
	case ToldCallUnfit:
		if !w.unfit[t.Call] || w.unfitTold[t.Call] {
			w.fail("standstill", "the host hears that %s is malformed, and the service has not said so or it was told", t.Call)
		}
		w.unfitTold[t.Call] = true
	default:
		w.fail("standstill", "the host hears %q, which is no word of this file", t.Kind)
	}
}

func (w *world) hearsUnfit(c call) {
	p := w.paceOf(c.key())
	p.open, p.unfit, p.free = nil, true, false
	if slices.Contains(calls5[1:], c.verb) {
		w.unfit[c.verb] = true
	}
}

func (w *world) hearsFit(c call) {
	delete(w.unfit, c.verb)
	delete(w.unfitTold, c.verb)
}
