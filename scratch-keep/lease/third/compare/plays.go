package main

import (
	"encoding/json"
	"fmt"
	"io"

	model "thirdcomparison/compare/model"
)

// play is one sequence with what the copies of both judges know after each event. The fidelity tests play it through the
// judges themselves.
type play struct {
	Events []playedEvent
}

type playedEvent struct {
	At                       int64
	Goes, Mail               bool
	ID                       int
	Verb, Result             string
	Epoch                    int
	Holder                   string
	Library, Leaving, Tester string
}

func (j *judge) all() string {
	return fmt.Sprintf("%d own=%t over=%t %s/%s gone=%t passed=%t restored=%d", j.top, j.own, j.over, j.who.session, j.who.process, j.gone, j.passed, j.restored)
}

func (k *known) all() string {
	return fmt.Sprintf("%d over=%t %s either=%t released=%t", k.top, k.over, k.holder, k.either, k.released)
}

type sampler struct {
	every int
	seen  int
	to    *json.Encoder
}

func newSampler(every int, to io.Writer) *sampler {
	return &sampler{every: every, to: json.NewEncoder(to)}
}

func (s *sampler) takes(p *path) {
	if s.seen++; s.seen%s.every != 0 {
		return
	}
	sys, out := newSystem(), play{}
	verbs := map[int]string{}
	for _, e := range p.events[:p.n] {
		sys.take(e)
		x := playedEvent{At: e.Time, Goes: e.Kind == model.CallOut, Mail: e.Kind == model.MailEnd, ID: e.ID, Epoch: e.Epoch}
		x.Library, x.Leaving, x.Tester = sys.library.all(), sys.leaving.all(), sys.tester.all()
		if x.Goes {
			verbs[e.ID] = verbText(e.Op)
		} else {
			x.Result = answerText(e.Result)
			x.Holder = [...]string{"", "self", "twin", e.Holder.Name, "", ""}[e.Holder.Kind]
		}
		if x.Verb = verbs[e.ID]; x.Mail {
			x.Verb = "catchup"
		}
		out.Events = append(out.Events, x)
	}
	if err := s.to.Encode(out); err != nil {
		panic(err)
	}
}
