package route

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/copyform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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
			LogID: msg.LogID, Seq: msg.Seq, StoredAt: msg.StoredAt, Header: msg.Header, Frame: msg.frame,
		}, msg.First)
	}
	return msg.err
}

func (msg *mail) firstName() string {
	switch msg.First {
	case "":
		return native.FirstSubjectUnknown
	case msg.Subject:
		return ""
	}
	return msg.First
}

// checkFirstName finds out here what the writer would find out too late: a name that the header of no copy
// holds. The other fields are only ones that the header takes, so its answer is about the name alone.
func (msg *mail) checkFirstName() error {
	if msg.firstName() == "" {
		return nil
	}
	header := native.CopyHeader{
		MailboxID: "mailbox", LogID: "log", LogSeq: 1, ListSeq: 1, LogTime: 1,
		MessageID: native.PublicationDigest{}.String(), Kind: KindMessage, FirstSubject: msg.firstName(),
	}
	if _, err := header.Encode(); err != nil {
		return fmt.Errorf("route: the first name of the message at %d: %w", msg.Seq, err)
	}
	return nil
}

func (msg *mail) copyFor(id string, r recipient, judged visible.Verdict) (Copy, error) {
	if err := msg.load(); err != nil {
		return Copy{}, err
	}
	if err := msg.checkFirstName(); err != nil {
		return Copy{}, err
	}
	b := msg.shown(r.named != "" && r.named != id, judged)
	if b.err != nil {
		return Copy{}, b.err
	}
	return Copy{
		Session:      id,
		Context:      r.judge.Rights.Context(),
		Kind:         b.copy.Kind,
		ListSeq:      firstSeq(r.judge),
		Change:       r.judge.Change,
		MessageID:    msg.form.ID(),
		FirstSubject: msg.firstName(),
		Body:         b.copy.Encoded,
	}, nil
}

func (msg *mail) shown(successor bool, judged visible.Verdict) built {
	cut := judged.Answer == Cut
	if successor {
		if !cut {
			judged = visible.Verdict{Data: msg.frame.Data()}
		}
		var err error
		if judged.Data, err = copyrules.SenderByIDAlone(judged.Data); err != nil {
			return built{err: err}
		}
		cut = true
	}
	if cut {
		c, err := msg.form.Cut(judged.Data, judged.SourceProjects)
		return built{c, err}
	}
	if msg.whole == nil {
		c, err := msg.form.Whole()
		msg.whole = &built{c, err}
	}
	return *msg.whole
}
