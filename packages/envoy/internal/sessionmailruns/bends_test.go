package sessionmailruns_test

import (
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"

	runs "github.com/cybermonklabs/legion/packages/envoy/internal/sessionmailruns"
)

const (
	topic1 = "notifications.dispatch.issue.ACME.ACME-1.>"
	topic3 = "notifications.dispatch.issue.ACME.ACME-3.>"

	aThirdSession = "01a2a80a-e8ad-7241-9081-1218b905fe77"
)

func never(verb string, when func(c *sample) bool) bend {
	return bend{call: func(c *sample, called string, _ *int, _ *string) bool {
		return called != verb || when != nil && !when(c)
	}}
}

func ownPlace(r *native.SessionReceiptRequest, change func(at *native.SessionPlace)) {
	for session, at := range r.Places {
		change(&at)
		r.Places[session] = at
	}
}

func untold(kind runs.ToldKind) bend {
	return bend{tell: func(_ *sample, word *runs.Told) bool { return word.Kind != kind }}
}

func tells(word runs.Told) bend {
	return bend{later: func(c *sample) {
		word.Since = time.Now()
		c.o.Tell(word)
	}}
}

func saves(news runs.News) bend {
	return bend{later: func(c *sample) { c.queue(news, nil) }}
}

var bentFlaws = []flaw{
	{name: "calls on a connection that is gone", statement: "first answer", says: "is the present one", script: "one after the other", bend: bend{call: func(_ *sample, verb string, conn *int, _ *string) bool {
		if verb == native.SessionCallVerbReceipt {
			*conn--
		}
		return true
	}}},
	{name: "states other rights", statement: "rights", says: "states the rights", script: "one after the other", bend: bend{call: func(_ *sample, verb string, _ *int, rights *string) bool {
		if verb == native.SessionCallVerbMail {
			*rights = "narrow"
		}
		return true
	}}},
	{name: repeatsMalformedCalls, statement: "waits", says: "the service called it malformed", script: "one after the other", call: "mail 1", fault: "answer_malformed"},
	{name: "ends the list unasked", statement: "stop", says: "the host has not ended the session", script: "one after the other", bend: bend{later: func(c *sample) { c.endList() }}},
	{name: "ends another list", statement: "end for good", says: "names another list than", script: "the session ends for good", bend: bend{later: func(c *sample) { c.listID = "s.99" }}},
	{name: "says goodbye unasked", statement: "stop", says: "the presence ends, and the host has not said so", script: "one after the other", bend: bend{later: func(c *sample) {
		c.endBy = time.Now().Add(time.Second)
		c.sayGoodbye()
	}}},
	{name: beatsAfterTheEnd, statement: "end for good", says: "a heartbeat goes out after the end", script: "the session ends for good"},
	{name: "never confirms a gap", statement: "gap", says: "no receipt confirms", script: "a gap behind a full row", bend: bend{receipt: func(_ *sample, r *native.SessionReceiptRequest) { r.Gaps = nil }}},
	{name: "leaves a gap to the end", statement: "gap", says: "that nobody confirmed", script: "a gap behind a full row", bend: bend{receipt: func(_ *sample, r *native.SessionReceiptRequest) { r.Gaps = nil }}},
	{name: "never sends a receipt", statement: "place", says: "no receipt names the place", script: "one after the other", bend: never(native.SessionCallVerbReceipt, nil)},
	{name: "leaves the place behind to the end", statement: "place", says: "in the end, and the last copy is", script: "one after the other", bend: never(native.SessionCallVerbReceipt, nil)},
	{name: "names the oldest place again", statement: "place", says: "names an older place than", script: "one after the other", bend: bend{receipt: func(c *sample, r *native.SessionReceiptRequest) {
		ownPlace(r, func(at *native.SessionPlace) {
			if c.oldest == nil {
				c.oldest = &native.SessionPlace{Seq: at.Seq, LogID: at.LogID, LogSeq: at.LogSeq}
			}
			*at = *c.oldest
		})
	}}},
	{name: "gives a place another number of the log", statement: "place", says: "beside it, and that copy has", script: "one after the other", bend: bend{receipt: func(_ *sample, r *native.SessionReceiptRequest) {
		ownPlace(r, func(at *native.SessionPlace) { at.LogSeq++ })
	}}},
	{name: "never sends a wish", statement: "wish", says: "no call carries", script: "topics", bend: never(native.SessionCallVerbList, func(c *sample) bool { return len(c.changes) > 0 })},
	{name: "leaves a wish to the end", statement: "wish", says: "has no answer in the end", script: "topics", bend: never(native.SessionCallVerbList, func(c *sample) bool { return len(c.changes) > 0 })},
	{name: "never sends the whole list", statement: "whole list", says: "no whole list goes out", script: "no list is left", bend: never(native.SessionCallVerbList, func(c *sample) bool { return c.noList })},
	{name: "leaves the service without a list", statement: "list in the end", says: "the service has no list in the end", script: "no list is left", bend: never(native.SessionCallVerbList, func(c *sample) bool { return c.noList })},
	{name: "saves a list without its last topic", statement: "list in the end", says: "and the host follows", script: "topics", bend: bend{save: func(_ *sample, news *runs.News) bool {
		if news.List != nil && len(news.List.Topics) > 0 {
			news.List.Topics = news.List.Topics[:len(news.List.Topics)-1]
		}
		return true
	}}},
	{name: "saves a list with one topic more", statement: "save", says: ", and it has [", script: "topics", bend: bend{save: func(_ *sample, news *runs.News) bool {
		if news.List != nil {
			news.List.Topics = append(news.List.Topics, "notifications.dispatch.issue.ACME.ACME-99.>")
		}
		return true
	}}},
	{name: "says no start", statement: "sign-in", says: "and a sign-in is owed", script: "one after the other", bend: bend{list: func(_ *sample, r *native.SessionListRequest) { r.Start, r.Presence = false, nil }}},
	{name: "calls an old session new", statement: "sign-in", says: "says new session", script: "one after the other", bend: bend{list: func(_ *sample, r *native.SessionListRequest) { r.NewSession = true }}},
	{name: "forgets its base", statement: "sign-in", says: "and the host has saved one", script: "one after the other", bend: bend{list: func(_ *sample, r *native.SessionListRequest) { r.Base = nil }}},
	{name: "names another base", statement: "sign-in", says: "has the base", script: "one after the other", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		r.Base = &native.SessionListBase{LogID: r.Base.LogID, ListSeq: r.Base.ListSeq - 1, Write: r.Base.Write}
	}}},
	{name: changesOverOtherRights, statement: "sign-in", says: "carries a change over a list with other rights", script: "a list with other rights"},
	{name: neverRestates, statement: "sign-in", says: "the own rights are not stated over", script: "a list with other rights"},
	{name: neverReconciles, statement: "sign-in", says: "no call asks for the list whose number", script: "two programs that change nothing"},
	{name: goesOnBeforeTheNames, statement: "add back", says: "before the host has named its topics", script: "a mark without a list"},
	{name: neverAsksTheHost, statement: "add back", says: "the host is not asked for its topics", script: "a mark without a list"},
	{name: "says that the host saved what it did not", statement: "told", says: "and none stands that it has saved", script: "topics", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		if !r.Start {
			r.Saved = append(r.Saved, topic1)
		}
	}}},
	{name: keepsASavedWord, statement: "told", says: "no call says that the host has saved", script: "the service takes a topic off"},
	{name: "follows a topic unasked", statement: "wish", says: "and no word of the host waits for that", script: "topics", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		if len(r.Add) > 0 && !r.Whole {
			r.Add = append(r.Add, topic3)
		}
	}}},
	{name: "turns a wish round", statement: "wish", says: "against the newest word of the host", script: "topics", bend: bend{list: func(_ *sample, r *native.SessionListRequest) { r.Add, r.Remove = r.Remove, r.Add }}},
	{name: asksTooSoon, statement: "waits", says: "before the service can judge it", script: "topics that the service does not take"},
	{name: "answers no_list with an ordinary list", statement: "whole list", says: "is no whole list, and the service has none", script: "no list is left", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		if r.Whole {
			r.Whole, r.Add = false, []string{}
		}
	}}},
	{name: "says in a whole list that the host saved what it did not", statement: "told", says: "and none stands that it has saved", script: "no list is left", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		if r.Whole {
			r.Saved = append(r.Saved, topic1)
		}
	}}},
	{name: "adds a topic to the remembered list", statement: "whole list", says: "and the list of its base has", script: "no list is left", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		if r.Whole {
			r.Add = append(r.Add, topic3)
		}
	}}},
	{name: "leaves out a topic that the host named", statement: "whole list", says: "and the host has named", script: "the whole list does not fit", bend: bend{list: func(_ *sample, r *native.SessionListRequest) {
		if r.Whole {
			r.Add = r.Add[1:]
		}
	}}},
	{name: sendsAWholeListUnnamed, statement: "whole list", says: "and the host has not named its topics", script: "nobody has a list"},
	{name: emptiesTooSoon, statement: "whole list", says: "before the host has saved that its follows are gone", script: "nobody has a list"},
	{name: asksTheHostTwice, statement: "whole list", says: "again, and it has answered", script: "nobody has a list"},
	{name: asksBeforeTheMark, statement: "whole list", says: "before it has saved that the list was asked for", script: "nobody has a list"},
	{name: "asks the host needlessly", statement: "whole list", says: "and nothing needs them", script: "one after the other", bend: bend{later: func(c *sample) { c.askHost(func([]string, bool) {}) }}},
	{name: "says that its mail came live", statement: "told", says: "the library says of its mail", script: "the live way is dead", bend: bend{status: func(s *runs.Status) {
		s.Mail.CameLive, s.Mail.CameByPage = s.Mail.CameByPage, s.Mail.CameLive
	}}},
	{name: "repeats a refusal of a gone mailbox in another session's name", statement: "refusal", says: "is for a mailbox that is gone, and no such refusal has gone out before", script: "a refusal goes away with its mailbox", bend: bend{refuse: func(c *sample, r *native.SessionRefuseRequest) {
		if c.bentOnce {
			return
		}
		c.bentOnce = true
		again := *r
		time.AfterFunc(16*time.Second, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			again.RequestID, again.Session = c.nextID(), aThirdSession
			body, err := native.EncodeSessionRefuseRequest(again)
			if err != nil {
				panic(err)
			}
			c.o.Call(c.conn, native.SessionCallVerbRefuse, c.o.ContextID(c.rights), body, func([]byte) {})
		})
	}}},
	{name: "says that a removal is saved before it is", statement: "told", says: "and none stands that it has saved", script: "a topic is taken off twice", call: "save 7", fault: "save_waits", bend: bend{list: func(c *sample, r *native.SessionListRequest) {
		for topic, x := range c.heardOff {
			if !x.savedAt.IsZero() {
				c.bentAt = append(c.bentAt, topic)
			} else if r.End == "" && slices.Contains(c.bentAt, topic) && !slices.Contains(r.Saved, topic) {
				r.Saved = append(r.Saved, topic)
			}
		}
	}}},
	{name: "says another time of the list", statement: "told", says: "that its list was confirmed at", script: "one after the other", bend: bend{status: func(s *runs.Status) { s.ListConfirmedAt = s.ListConfirmedAt.Add(-time.Second) }}},
	{name: "says another time of the mail", statement: "told", says: "that nothing was missing at", script: "one after the other", bend: bend{status: func(s *runs.Status) { s.NothingMissingAt = s.NothingMissingAt.Add(-time.Second) }}},
	{name: "turns the word on topics that slept round", statement: "the mark", says: "with follows slept", script: "a gap behind a full row", bend: bend{give: func(_ *sample, item *runs.Item) {
		if item.Gap != nil {
			item.Gap = &runs.Gap{SessionMailPageGap: item.Gap.SessionMailPageGap, FollowsSlept: !item.Gap.FollowsSlept}
		}
	}}},
	{name: savesAgainAtOnce, statement: "save", says: "before the 5 seconds after a failed one", script: "one after the other", call: "save 1", fault: "save_fails"},
	{name: "marks without a word of the service", statement: "the mark", says: "and the service has not said that it has none", script: "one after the other", bend: saves(runs.News{ListWasAsked: true})},
	{name: "says unasked that the follows are gone", statement: "whole list", says: "follows are gone, and it has not said so", script: "one after the other", bend: saves(runs.News{FollowsGone: true})},
	{name: "strikes a wish that has no answer", statement: "save", says: ", which has no answer", script: "one after the other", bend: saves(runs.News{Answered: []string{"change-99"}})},
	{name: "saves a list twice", statement: "save", says: "has not taken in or has saved already", script: "one after the other", bend: bend{later: func(c *sample) {
		c.queue(runs.News{List: &runs.List{At: *c.base, Topics: c.topics}}, nil)
	}}},
	{name: "is silent about a refused topic", statement: "told", says: "the host saves the refusals", script: "topics that the service does not take", bend: bend{save: func(_ *sample, news *runs.News) bool {
		news.Refused = nil
		return true
	}}},
	{name: "is silent about a topic that waits", statement: "save", says: "saves changes of the library for", script: "a remembered topic has to wait", bend: bend{save: func(_ *sample, news *runs.News) bool {
		news.Changes = nil
		return true
	}}},
	{name: "tells a topic twice in one save", statement: "told", says: "twice in one save", script: "the service takes a topic off", bend: bend{save: func(_ *sample, news *runs.News) bool {
		news.TakenOff = slices.Concat(news.TakenOff, news.TakenOff)
		return true
	}}},
	{name: "tells a topic as taken off beside taking it on", statement: "told", says: "as taken off, want map[]", script: "a topic that was ended and followed again is added back", call: "list 3", fault: "answer_lost", bend: bend{save: func(_ *sample, news *runs.News) bool {
		news.TakenOff = slices.Concat(news.TakenOff, news.TakenOn)
		return true
	}}},
	{name: "never saves the mark", statement: "the mark", says: "does not save that the service has no list", script: "no list is left", bend: bend{save: func(_ *sample, news *runs.News) bool { return !news.ListWasAsked }}},
	{name: "never saves that the follows are gone", statement: "whole list", says: "does not save that its follows are gone", script: "nobody has a list", bend: bend{save: func(_ *sample, news *runs.News) bool { return !news.FollowsGone }}},
	{name: "leaves the mark to the end", statement: "the mark", says: "the mark still stands in the end", script: "no list is left", bend: bend{save: func(_ *sample, news *runs.News) bool { return !news.ListAskIsOver }}},
	{name: readsAfterStop, statement: "stop", says: "goes out after the host's word to stop", script: "the program stops"},
	{name: readsAhead, statement: "read", says: "while the host has not got", script: "a page of fifty"},
	{name: readsWithAFullRow, statement: "read", says: "goes out while the host has 16 open", script: "more live copies than fit"},
	{name: readsBeforeTheWait, statement: "waits", says: "before the wait of the last page is over", script: "a copy that cannot be judged now"},
	{name: "asks from above its number", statement: "after", says: "the last number that the library has", script: "a live copy is lost", bend: bend{mail: func(_ *sample, r *native.SessionMailRequest) {
		for session := range r.After {
			r.After[session]++
		}
	}}},
	{name: "counts reach under another mailbox", statement: "reach", says: "counts under the mailbox", script: "a live copy is lost", bend: bend{mail: func(_ *sample, r *native.SessionMailRequest) {
		if r.Reach > 0 {
			r.MailboxID = "m.99"
		}
	}}},
	{name: "names a reach that it never heard of", statement: "reach", says: "is above", script: "a live copy is lost", bend: bend{mail: func(_ *sample, r *native.SessionMailRequest) {
		if r.Reach > 0 {
			r.Reach += 5
		}
	}}},
	{name: refusesAtOnce, statement: "first page", says: "refuses before the first page", script: "refused for good"},
	{name: "refuses with another reason", statement: "refusal", says: ", want {", script: "orders and modes", bend: bend{refuse: func(_ *sample, r *native.SessionRefuseRequest) {
		r.Reason = native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindUnreadable}}
	}}},
	{name: "says late which message was handled last", statement: "handled", says: "before it hears which message was handled last", script: "the program starts again with mail at its host", bend: untold(runs.ToldLastHandled)},
	{name: "never says which message was handled last", statement: "handled", says: "the host does not hear which message was handled last", script: "the program stops", bend: untold(runs.ToldLastHandled)},
	{name: "names a message as the last one unasked", statement: "handled", says: "and no page said so", script: "one after the other", bend: tells(runs.Told{Kind: runs.ToldLastHandled, MessageID: "none"})},
	{name: givesTooMany, statement: "order", says: "and has 16 open", script: "a page of fifty"},
	{name: "tells of a gap that nobody named", statement: "gap", says: "which no page has brought", script: "one after the other", bend: bend{later: func(c *sample) {
		c.o.Give(runs.Item{Gap: &runs.Gap{SessionMailPageGap: native.SessionMailPageGap{GapID: "none", Kind: native.SessionMailGapKindLost, Session: c.env.Session, MailboxID: "m.1", Since: 1}}}, c.putOffs, func(runs.Answer) int { return 0 })
	}}},
	{name: "names another format", statement: "as it is", says: "that it is newer", script: "what cannot be read", bend: bend{give: func(_ *sample, item *runs.Item) {
		if item.Unreadable != nil {
			item.Unreadable = &runs.Unreadable{MessageID: item.Unreadable.MessageID, Newer: item.Unreadable.Newer, Format: 9}
		}
	}}},
	{name: "changes a text", statement: "as it is", says: "with another text", script: "one after the other", bend: bend{give: func(_ *sample, item *runs.Item) {
		if item.Mail != nil {
			copied := *item.Mail
			copied.Body += " "
			item.Mail = &copied
		}
	}}},
	{name: "calls a word of fan-out a message", statement: "as it is", says: " as message", script: "what cannot be read", bend: bend{give: func(_ *sample, item *runs.Item) {
		if item.Mail != nil {
			copied := *item.Mail
			copied.Kind = native.SessionMailCopyKindMessage
			item.Mail = &copied
		}
	}}},
	{name: "counts its copies under another mailbox", statement: "heartbeat", says: "counts under the mailbox", script: "one after the other", bend: bend{heartbeat: func(_ *sample, r *native.HeartbeatRequest) {
		if r.Mail.MailboxID != "" {
			r.Mail.MailboxID = "m.99"
		}
	}}},
	{name: "leaves the mail part out", statement: "heartbeat", says: "has no mail part", script: "one after the other", bend: bend{heartbeat: func(_ *sample, r *native.HeartbeatRequest) { r.Mail = nil }}},
	{name: "never says that the mail moves again", statement: "standstill", says: "does not hear that the mail moves again", script: "the service is away", bend: untold(runs.ToldMailAnswers)},
	{name: "never says that a wish waits long", statement: "standstill", says: "has had no answer", script: "a topic that cannot be judged for long", bend: untold(runs.ToldChangesSilent)},
	{name: "never says that a wish has its answer at last", statement: "standstill", says: "the host does not hear that later has an answer", script: "a topic that cannot be judged for long", bend: untold(runs.ToldChangesAnswered)},
	{name: "never says that a call is malformed", statement: "standstill", says: "the host does not hear that the service called", script: "one after the other", call: "mail 1", fault: "answer_malformed", bend: untold(runs.ToldCallUnfit)},
	{name: "tells of a standstill twice", statement: "standstill", says: "hears again that the mail stands still", script: "the service is away", bend: bend{tell: func(c *sample, word *runs.Told) bool {
		if word.Kind == runs.ToldMailSilent {
			c.o.Tell(*word)
		}
		return true
	}}},
	{name: "says another time since when a wish waits", statement: "standstill", says: "that a change has had no answer since", script: "a topic that cannot be judged for long", bend: bend{tell: func(_ *sample, word *runs.Told) bool {
		word.Since = word.Since.Add(time.Minute)
		return true
	}}},
	{name: "names no time since when a wish waits", statement: "standstill", says: "that a change has had no answer since", script: "a topic that cannot be judged for long", bend: bend{tell: func(_ *sample, word *runs.Told) bool {
		if word.Kind == runs.ToldChangesSilent {
			word.Since = time.Time{}
		}
		return true
	}}},
	{name: "keeps to itself what a topic leaves out", statement: "save", says: "left out, and it leaves out", script: "topics", bend: bend{save: func(_ *sample, news *runs.News) bool {
		if news.List != nil {
			news.List.LeavesOut = nil
		}
		return true
	}}},
	{name: "says another time of a standstill", statement: "standstill", says: "stands still since", script: "the service is away", bend: bend{tell: func(_ *sample, word *runs.Told) bool {
		word.Since = word.Since.Add(time.Minute)
		return true
	}}},
	{name: "tells of a standstill that is none", statement: "standstill", says: "and that is no two minutes ago", script: "one after the other", bend: tells(runs.Told{Kind: runs.ToldMailSilent})},
	{name: "says unasked that the mail moves", statement: "standstill", says: "hears that the mail moves again", script: "one after the other", bend: tells(runs.Told{Kind: runs.ToldMailAnswers})},
	{name: "says unasked that a wish waits long", statement: "standstill", says: "has had no answer for two minutes", script: "one after the other", bend: tells(runs.Told{Kind: runs.ToldChangesSilent, Topics: []string{topic1}})},
	{name: "says unasked that a wish has its answer", statement: "standstill", says: "has an answer: it still waits", script: "one after the other", bend: tells(runs.Told{Kind: runs.ToldChangesAnswered, Topics: []string{topic1}})},
	{name: "calls a call malformed unasked", statement: "standstill", says: "and the service has not said so or it was told", script: "one after the other", bend: tells(runs.Told{Kind: runs.ToldCallUnfit, Call: native.SessionCallVerbMail})},
	{name: "tells a word that nobody knows", statement: "standstill", says: "which is no word of this file", script: "one after the other", bend: tells(runs.Told{Kind: "nonsense"})},
	{name: "saves an end of a remembered topic that has to wait", statement: "save", says: "as a change of the library, and a topic that waits has to be followed", script: "a remembered topic has to wait", bend: bend{save: func(c *sample, news *runs.News) bool {
		news.Changes = slices.Clone(news.Changes)
		for i, own := range news.Changes {
			news.Changes[i].Ends = true
			for j := range c.changes {
				c.changes[j].Ends = c.changes[j].Ends || c.changes[j].ID == own.ID
			}
		}
		return true
	}}},
	{name: "strikes a wish before its refusal is saved", statement: "save", says: "before it saves the answer to it", script: "topics that the service does not take", bend: bend{save: func(c *sample, news *runs.News) bool {
		if len(news.Answered) > 0 && news.List != nil && len(news.Refused) > 0 {
			rest := *news
			rest.Answered = nil
			*news = runs.News{Answered: news.Answered}
			c.saves = slices.Insert(c.saves, 1, &saving{news: rest})
		}
		return true
	}}},
	{name: "ends the presence of another process", statement: "stop", says: "names the process", script: "the session ends for good", bend: bend{heartbeat: func(c *sample, _ *native.HeartbeatRequest) { c.env.Process = "another-process" }}},
	{name: "names another session in a refusal", statement: "refusal", says: "refuses a copy of the session", script: "what cannot be read", bend: bend{refuse: func(_ *sample, r *native.SessionRefuseRequest) { r.Session = aThirdSession }}},
	{name: "tells a gap from a day too early", statement: "gap", says: ", and the page said", script: "a live copy is handled while a read is out", bend: bend{give: func(_ *sample, item *runs.Item) {
		if item.Gap != nil {
			early := *item.Gap
			early.Since -= 1000
			item.Gap = &early
		}
	}}},
	{name: "gives a gap another kind", statement: "gap", says: ", and the page said", script: "a live copy is handled while a read is out", bend: bend{give: func(_ *sample, item *runs.Item) {
		if item.Gap != nil {
			other := *item.Gap
			other.Kind = "invented"
			item.Gap = &other
		}
	}}},
	{name: "says that a standstill began an hour earlier", statement: "standstill", says: "since", script: "no connection stands for ten seconds", bend: bend{tell: func(_ *sample, word *runs.Told) bool {
		if word.Kind == runs.ToldMailSilent {
			word.Since = word.Since.Add(-time.Hour)
		}
		return true
	}}},
}
