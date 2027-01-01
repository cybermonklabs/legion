package typescript_test

import (
	"cmp"
	"time"

	runs "github.com/sjawhar/envoy/internal/sessionmailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var words = map[runs.Answer]string{runs.Handled: "handled", runs.NotNow: "not-now", runs.Never: "never"}

// reads names each reason of the library as the player does. The library doesn't tell a first read of a connection
// from one that begins its reading anew.
var reads = map[string]string{
	"from-place": "first page", "reach": "higher number", "page": "more", "gaps": "gap", "mailbox": "again", "dropped": "again", "recovery": "again",
}

func bound(within time.Duration) *float64 {
	if within == 0 {
		return nil
	}
	ms := float64(within) / float64(time.Millisecond)
	return &ms
}

func scopeOf(a native.ContextAuthority) *scope {
	projects := a.Projects()
	if projects == nil {
		projects = []string{}
	}
	return &scope{
		Scope: a.Scope(), ReadOnly: a.ReadOnly(), Projects: projects, Owner: a.Owner(), BindingGeneration: a.BindingGeneration(), OnBehalfOf: a.OnBehalfOf(),
	}
}

func changesTo(all []runs.Change) []change {
	out := []change{}
	for _, c := range all {
		kind := "follow"
		if c.Ends {
			kind = "unfollow"
		}
		out = append(out, change{ID: c.ID, Topic: c.Topic, Kind: kind, WasFollowed: c.WasFollowed})
	}
	return out
}

func (c *client) savedWords(s runs.Saved) *savedWords {
	out := &savedWords{
		Changes: changesTo(s.Changes), ListConfirmedAt: c.millis(s.ListConfirmedAt), IsNew: s.IsNew, ListWasAsked: s.ListWasAsked,
		ProjectRecord: s.ProjectRecord, PathChangeSaved: s.PathChangeSaved,
	}
	if s.IsNew {
		out.ProjectRecord = cmp.Or(s.ProjectRecord, "none")
	}
	if s.List != nil {
		out.SavedList = &savedList{Topics: append([]string{}, s.List.Topics...), At: listAt{LogID: s.List.At.LogID, ListSeq: s.List.At.ListSeq, Write: s.List.At.Write}}
	}
	return out
}

func (c *client) itemFrom(i item) runs.Item {
	switch {
	case i.Kind == "message" && i.Mail != nil:
		m := i.Mail
		return runs.Item{Mail: &native.SessionMailCopy{
			Session: m.Session, Seq: m.Seq, Before: m.Before, LogID: m.LogID, LogSeq: m.LogSeq, ListSeq: m.ListSeq, MessageID: m.MessageID, Kind: m.Kind,
			HandledElsewhere: m.HandledElsewhere, FirstAt: m.FirstAt, PublicationDigest: m.PublicationDigest, Publisher: m.Publisher,
			MentionDedupeKeys: m.MentionDedupeKeys, OriginSubject: m.OriginSubject, OriginProject: m.OriginProject, Body: m.Body,
		}}
	case i.Kind == "unreadable" && i.Reason != nil:
		return runs.Item{Unreadable: &runs.Unreadable{MessageID: i.MessageID, Newer: i.Reason.Kind == "newer_format", Format: i.Reason.Format}}
	case i.Kind == "gap" && i.Gap != nil:
		g := i.Gap
		return runs.Item{Gap: &runs.Gap{FollowsSlept: g.FollowsSlept, SessionMailPageGap: native.SessionMailPageGap{
			GapID: g.GapID, Kind: g.Kind, Session: g.Session, MailboxID: g.MailboxID, LastLost: g.LastLost, Since: g.Since, To: g.To, OpenStart: g.OpenStart,
		}}}
	}
	c.broken("the library gives an item of the kind %q", i.Kind)
	return runs.Item{}
}

func topicWords(all []topicWord) []runs.TopicWord {
	var out []runs.TopicWord
	for _, w := range all {
		out = append(out, runs.TopicWord{Topic: w.Topic, Reason: w.Reason, Instead: w.Instead})
	}
	return out
}

func (c *client) newsFrom(n news) runs.News {
	out := runs.News{
		Answered: n.Answered, Refused: topicWords(n.Refused), TakenOff: topicWords(n.TakenOff), TakenOn: topicWords(n.TakenOn), FollowsGone: n.FollowsGone,
		ListWasAsked: n.ListWasAsked, ListAskIsOver: n.ListAskIsOver, PathChangeSaved: n.PathChangeSaved, ProjectRecord: n.ProjectRecord,
	}
	for _, x := range n.Changes {
		out.Changes = append(out.Changes, runs.Change{ID: x.ID, Topic: x.Topic, Ends: x.Kind == "unfollow", WasFollowed: x.WasFollowed})
	}
	if l := n.List; l != nil {
		out.List = &runs.List{
			At: native.SessionListBase{LogID: l.At.LogID, ListSeq: l.At.ListSeq, Write: l.At.Write}, Topics: l.Topics, LeavesOut: map[string][]string{},
		}
		for _, x := range l.LeavesOut {
			out.List.LeavesOut[x.Topic] = x.What
		}
	}
	for _, x := range n.Notices {
		if x.Since == nil || x.Until == nil || (x.Kind == "project-back") != (x.Project != "") {
			c.broken("the library saves the notice %q of the project %q without its times", x.Kind, x.Project)
			continue
		}
		out.Missing = append(out.Missing, runs.Missing{Project: x.Project, Since: c.timeOf(*x.Since), Until: c.timeOf(*x.Until)})
	}
	return out
}

// hears passes a word on. The library tells of mail that doesn't come and of receipts without an answer apart, and
// the player has one word for both: it stands still from the first of them until the last is over.
func (c *client) hears(n notice) {
	told := runs.Told{Since: c.timeOf(n.Since), Topics: n.Topics, Call: n.Call, MessageID: n.MessageID}
	before := len(c.stands)
	switch n.Kind {
	case "last-handled":
		told.Kind = runs.ToldLastHandled
	case "changes-silent":
		told.Kind = runs.ToldChangesSilent
	case "changes-answered":
		told.Kind = runs.ToldChangesAnswered
	case "call-unfit":
		told.Kind = runs.ToldCallUnfit
	case "mail-silent", "receipts-silent":
		c.stands[n.Kind[:4]] = true
		if before > 0 {
			return
		}
		told.Kind = runs.ToldMailSilent
	case "mail-answers", "receipts-answered":
		delete(c.stands, n.Kind[:4])
		if before > 0 && len(c.stands) > 0 {
			return
		}
		told.Kind = runs.ToldMailAnswers
	case "presence-refused":
		if n.Code != "bad_request" {
			c.broken("the service refuses a presence with %q, and the player has no word for it", n.Code)
			return
		}
		told.Kind, told.Call = runs.ToldCallUnfit, "heartbeat"
	case "presence-silent", "presence-answers":
		return
	default:
		c.broken("the library tells %+v, and the player has no word for it", n)
		return
	}
	c.out.Tell(told)
}

func (c *client) statusFrom(s status) runs.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := func(ms *float64) time.Time {
		if ms == nil {
			return time.Time{}
		}
		return c.timeOf(*ms)
	}
	out := runs.Status{ListConfirmedAt: at(s.ListConfirmedAt), DroppedLive: s.Dropped, Mail: runs.MailStatus{
		Number: s.Number.Seq, Reach: max(s.Number.Seq, s.Reach), AnsweredMovedAt: at(s.MovedAt), OldestOpenSince: at(s.OldestOpen), HandledAbove: s.HandledAbove,
		CameLive: s.Live, CameByPage: s.Page, Reads: map[string]uint64{},
	}}
	if s.Answered != nil {
		out.Mail.Answered = s.Answered.Seq
	}
	if ms, ok := s.NothingMissingAt[c.env.Session]; ok {
		out.NothingMissingAt = c.timeOf(ms)
	}
	for why, count := range s.Reads {
		name, ok := reads[why]
		if !ok {
			c.broken("the library reads for the reason %q", why)
		}
		out.Mail.Reads[name] += count
	}
	return out
}
