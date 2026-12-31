package route

import (
	"github.com/sjawhar/envoy/internal/copyform"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/visible"
)

// FirstSubjectUnknown stands in a Copy for a first name that nobody can tell.
const FirstSubjectUnknown = "unknown"

type mail struct {
	Message
	frame  copyrules.StoredFrame
	copied visible.Copy
	read   bool
	form   copyform.Form
	err    error
	whole  *built
}

type built struct {
	copy copyform.Copy
	err  error
}

func (msg *mail) load() error {
	if !msg.read {
		msg.read = true
		msg.form, msg.err = copyform.Read(copyform.Message{
			LogID: msg.LogID, Seq: msg.Seq, StoredAt: msg.StoredAt, Subject: msg.frame.Subject(), Header: msg.Header, Data: msg.frame.Data(),
		}, msg.First)
	}
	return msg.err
}

func (msg *mail) firstName() string {
	switch msg.First {
	case "":
		return FirstSubjectUnknown
	case msg.Subject:
		return ""
	}
	return msg.First
}

func (msg *mail) copyFor(id string, judge *ListEntry, cut bool, text []byte) (Copy, error) {
	if err := msg.load(); err != nil {
		return Copy{}, err
	}
	b := msg.shown(cut, text)
	if b.err != nil {
		return Copy{}, b.err
	}
	return Copy{
		Session:      id,
		Context:      judge.Rights.Context(),
		Kind:         b.copy.Kind,
		ListSeq:      firstSeq(judge),
		Change:       judge.Change,
		MessageID:    msg.form.ID(),
		FirstSubject: msg.firstName(),
		Body:         b.copy.Encoded,
	}, nil
}

func (msg *mail) shown(cut bool, text []byte) built {
	if cut {
		c, err := msg.form.Cut(text)
		return built{c, err}
	}
	if msg.whole == nil {
		c, err := msg.form.Whole()
		msg.whole = &built{c, err}
	}
	return *msg.whole
}
