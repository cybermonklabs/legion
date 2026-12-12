package nativeclient

import (
	"fmt"
	"reflect"

	client "github.com/sjawhar/envoy/nativeclient"
)

// A trace holds only the actions the model took, so a machine that takes more than the model
// allows could still follow every trace. After each step the probes give a copy of each
// session's machine, rebuilt from the inputs it took, two frames the model refuses to handle: a
// live frame whose predecessor is not the context's mailbox_seq (the model's handleLive starts
// catch-up for it), and a catch-up frame of no read in flight (the model's readNext reads only
// while its client reads). Neither may reach the host or move the position. The rebuilt copy
// must show the views of the machine itself first: the machine is pure, so the same inputs give
// the same state.

func (r *replay) probe() error {
	for _, s := range r.sessions {
		for _, c := range contexts {
			k := r.post.clients[c]
			if sessionOf(c) != s.id || (k.st != "up" && k.st != "waiting") {
				continue
			}
			if err := r.probeContext(s, c); err != nil {
				return fmt.Errorf("probe of context %s: %w", c, err)
			}
		}
	}
	return nil
}

// rebuild is a machine of s's configuration that took every input s's machine took.
func (s *sessionRig) rebuild() (*client.Machine, error) {
	cfg := s.cfg
	ids := 0
	cfg.NewRequestID = func() string {
		ids++
		return fmt.Sprintf("%032x", ids)
	}
	m, err := client.NewMachine(cfg)
	if err != nil {
		return nil, err
	}
	for _, in := range s.log {
		m.Step(in)
	}
	return m, nil
}

func (r *replay) probeContext(s *sessionRig, c string) error {
	m, err := s.rebuild()
	if err != nil {
		return err
	}
	for _, other := range contexts {
		got, gotOK := m.View(r.ids[other])
		want, wantOK := s.m.View(r.ids[other])
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			return fmt.Errorf("the same inputs gave context %s the view %+v, and the machine shows %+v", other, got, want)
		}
	}
	id := r.ids[c]
	before, _ := m.View(id)
	stream := before.Held
	if stream == "" {
		stream = streamName(r.post.sid)
	}
	// A copy past the mailbox's tail and past the context's position, which after a restore can
	// name the replaced stream's longer history, of a source past the stream's, so its
	// predecessor, the sequence before it, is no message the context handled.
	seq := max(uint64(len(r.post.items)), before.MailboxSeq, before.ReadSeq) + 2
	src := len(r.post.stream) + 1
	stored, err := copyHeader(r.mailbox[c], stream, src, "A", r.sessionContexts(s.id))
	if err != nil {
		return err
	}
	body, err := envelopeBody(src, "A")
	if err != nil {
		return err
	}
	live, err := republished(stored, r.mailbox[c], seq, seq-1, storedAt(r.post.now, seq))
	if err != nil {
		return err
	}
	stale, err := catchupFrame(stored, r.mailbox[c], seq+1, storedAt(r.post.now, seq+1), stream, "ffffffffffffffffffffffffffffffff", seq)
	if err != nil {
		return err
	}
	for _, p := range []struct {
		what   string
		header map[string][]string
	}{
		{"a live frame whose predecessor is not mailbox_seq", live},
		{"a catch-up frame of no read in flight", stale},
	} {
		for _, e := range m.Step(client.LiveMessage{Now: r.clock, Context: id, Header: p.header, Data: body}) {
			switch e := e.(type) {
			case client.Deliver, client.ReportGap, client.WritePosition:
				return fmt.Errorf("the model refuses to handle %s, and the machine called for %+v", p.what, e)
			}
		}
		after, _ := m.View(id)
		if after.MailboxSeq != before.MailboxSeq || after.ReadSeq != before.ReadSeq || after.SourceSeq != before.SourceSeq {
			return fmt.Errorf("the model refuses to handle %s, and the machine moved its position from %+v to %+v", p.what, before, after)
		}
	}
	return nil
}
