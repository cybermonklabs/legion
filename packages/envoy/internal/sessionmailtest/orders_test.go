package sessionmailtest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (b *bench) gaps() []native.SessionMailPageGap {
	b.t.Helper()
	return b.page(native.SessionMailRequest{}).Gaps
}

func (b *bench) confirm(gaps ...native.SessionMailPageGap) {
	b.t.Helper()
	r := native.SessionReceiptRequest{}
	for _, g := range gaps {
		r.Gaps = append(r.Gaps, g.SessionMailGap)
	}
	b.receipt(r)
}

func expectList(t *testing.T, a native.SessionCallAnswer[native.SessionListResult], status, log string, seq uint64, topics ...string) {
	t.Helper()
	if a.Result == nil {
		t.Fatalf("wanted %s; refusal %+v", status, a.Refusal)
	}
	equal(t, a.Result.Status, status)
	if seq != 0 {
		equal(t, a.Result.List.LogID, log)
		equal(t, a.Result.List.ListSeq, seq)
		equal(t, a.Result.List.Topics, topics)
	}
}

func expectUnavailable(t *testing.T, a native.SessionCallAnswer[native.SessionListResult]) {
	t.Helper()
	equal(t, a.Refusal, &native.SessionCallRefusal{Code: "unavailable", RetryAfterMs: 1000})
}

func lostThird(t *testing.T) *bench {
	b := setup(t)
	one := b.signIn()
	log := b.s.Snapshot()
	two := b.stored(native.SessionListRequest{Base: &one, Add: []string{topicB}})
	records := b.s.Snapshot()
	b.stored(native.SessionListRequest{Base: &two.SessionListBase, Add: []string{topicC}})
	b.restore(log, Log, "log-1")
	b.restore(records, Records, "records-1")
	return b
}

func TestOrders(t *testing.T) {
	t.Parallel()
	orders := []struct {
		Name, Reason string
		Play         func(*testing.T)
	}{
		{"a copy lost after a confirmed restore gap has a gap of its own", "Each loss is a gap of its own, also where an older one of the same mailbox is still open: a receipt ends the one that it names, and none is shown twice.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			empty := b.s.Snapshot()
			b.restore(empty, "mailboxes", "mailbox-2")
			p := b.page(native.SessionMailRequest{})
			equal(t, p.Gaps, []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-2", false)})
			b.receipt(native.SessionReceiptRequest{MailboxID: "mailbox-2", Gaps: []native.SessionMailGap{p.Gaps[0].SessionMailGap}})
			b.copy(1)
			must(t, b.s.SetLost(session, 1, true))
			p = b.page(native.SessionMailRequest{})
			equal(t, p.Gaps, []native.SessionMailPageGap{lost(unknownSince, 1, "mailbox-2", true)})
			equal(t, len(p.Copies), 0)
			equal(t, p.Through[session], pos(1, 2))
		}},
		{"open gaps keep distinct names when the newest two are joined", "Only where a 33rd comes, the service joins the two lost ones of one mailbox that it noted last: the joined one has a since one millisecond before the earlier one.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			for range 33 {
				_, err := b.s.NoteGap(session, lost(uint64(start), 0, "mailbox-1", false))
				must(t, err)
			}
			gaps := b.gaps()
			equal(t, len(gaps), 32)
			equal(t, gaps[31], lost(1799999999999, 0, "mailbox-1", false))
			names := map[uint64]bool{}
			for _, g := range gaps {
				names[g.Since] = true
			}
			equal(t, len(names), 32)
			b.confirm(lost(1800000000031, 0, "mailbox-1", false), lost(1800000000032, 0, "mailbox-1", false))
			equal(t, len(b.gaps()), 32)
			b.confirm(lost(1800000000030, 0, "mailbox-1", false))
			equal(t, len(b.gaps()), 31)
		}},
		{"a base above a short log answers no_list before any list repair", "no_list at once. The gap is noted, the older list stays in force, and mail goes on giving pages by it. Only the whole list hears unavailable until the log has grown. If the log has lost that older list too, no_list still comes at once, and mail waits until the list is written back.", func(t *testing.T) {
			t.Run("older list retained", func(t *testing.T) {
				b := setup(t)
				one := b.signIn()
				b.copy(1)
				older := b.s.Snapshot()
				b.stored(native.SessionListRequest{Base: &one, Add: []string{topicB}})
				b.restore(older, Log, "log-1")
				b.restore(older, Records, "records-1")
				base := native.SessionListBase{LogID: "log-1", ListSeq: 3}
				expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "no_list", "", 0)
				equal(t, b.s.LogLast(), uint64(2))
				page := b.page(native.SessionMailRequest{})
				equal(t, page.Gaps, []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-1", true)})
				equal(t, len(page.Copies), 1)
				equal(t, page.Copies[0].ListSeq, uint64(1))
				equal(t, page.Copies[0].Body, `{"text":"m1"}`)
				mail := b.beat(true).Mail
				equal(t, mail.State, "known")
				equal(t, *mail.ListSeq, uint64(1))
				whole := native.SessionListRequest{Start: true, Whole: true, Base: &base, Add: []string{topicA, topicB}}
				expectUnavailable(t, b.list(whole))
				equal(t, b.s.LogLast(), uint64(2))
				equal(t, b.page(native.SessionMailRequest{}).Copies, page.Copies)
				must(t, b.s.GrowLog(3))
				expectList(t, b.list(whole), "stored", "log-1", 4, topicA, topicB)
			})
			t.Run("older list lost", func(t *testing.T) {
				b := lostThird(t)
				must(t, b.s.GrowLog(2))
				must(t, b.s.Fanout())
				base := native.SessionListBase{LogID: "log-1", ListSeq: 3}
				expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "no_list", "", 0)
				gaps := b.s.records.Sessions[session].Gaps
				equal(t, len(gaps), 1)
				equal(t, pageGap(gaps[0]), lost(unknownSince, 0, "mailbox-1", true))
				whole := native.SessionListRequest{Start: true, Whole: true, Base: &base, Add: []string{topicA, topicB, topicC}}
				expectUnavailable(t, b.list(whole))
				request := native.SessionMailRequest{RequestID: b.id()}
				raw, err := native.EncodeSessionMailRequest(request)
				answer, err := native.DecodeSessionMailAnswer(b.ask("mail", raw, err))
				must(t, err)
				equal(t, answer.Refusal, &native.SessionCallRefusal{Code: "unavailable", RetryAfterMs: 1000})
				equal(t, b.s.LogLast(), uint64(2))
				equal(t, b.beat(true).Mail, &native.HeartbeatMail{State: "unknown", RetryAfterMs: 1000})
				equal(t, b.s.records.Sessions[session].Gaps, gaps)
				must(t, b.s.GrowLog(3))
				equal(t, len(b.page(native.SessionMailRequest{}).Copies), 0)
				equal(t, b.s.LogLast(), uint64(4))
				expectList(t, b.list(whole), "changed", "log-1", 4, topicA, topicB)
			})
			t.Run("only the base still has its number", func(t *testing.T) {
				b := setup(t)
				empty := b.s.Snapshot()
				b.signIn()
				b.restore(b.s.Snapshot(), Log, "log-2")
				b.restore(empty, Records, "records-2")
				base := native.SessionListBase{LogID: "log-2", ListSeq: 3}
				expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "no_list", "", 0)
				whole := native.SessionListRequest{Start: true, Whole: true, Base: &base, Add: []string{topicA, topicB}}
				expectUnavailable(t, b.list(whole))
				gaps := b.gaps()
				equal(t, len(gaps), 1)
				expectUnavailable(t, b.list(whole))
				equal(t, b.gaps(), gaps)
				equal(t, b.s.LogLast(), uint64(1))
				must(t, b.s.GrowLog(3))
				expectList(t, b.list(whole), "stored", "log-2", 4, topicA, topicB)
			})
			t.Run("fanout has not reached the missing older list", func(t *testing.T) {
				b := lostThird(t)
				must(t, b.s.GrowLog(2))
				page := b.page(native.SessionMailRequest{})
				equal(t, len(page.Copies), 0)
				equal(t, len(page.Gaps), 0)
				equal(t, b.s.LogLast(), uint64(2))
				equal(t, *b.beat(true).Mail.ListSeq, uint64(2))
				must(t, b.s.Fanout())
				page = b.page(native.SessionMailRequest{})
				equal(t, page.Gaps, []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-1", true)})
				equal(t, b.s.LogLast(), uint64(3))
				equal(t, *b.beat(true).Mail.ListSeq, uint64(3))
				equal(t, b.page(native.SessionMailRequest{}).Gaps, page.Gaps)
				equal(t, b.s.LogLast(), uint64(3))
			})
		}},
		{"copies after records alone go back use the newer log list before any call", "after a loss of the records alone fan-out copies by the newer list of the log before any call", func(t *testing.T) {
			for _, producer := range []string{"Copy", "Fanout"} {
				t.Run(producer, func(t *testing.T) {
					for _, placed := range []bool{false, true} {
						t.Run(fmt.Sprintf("newer list read=%t", placed), func(t *testing.T) {
							b := setup(t)
							base := b.signIn()
							must(t, b.s.Fanout())
							older := b.s.Snapshot()
							b.stored(native.SessionListRequest{Base: &base, Remove: []string{topicA}, Add: []string{topicB}})
							if placed {
								must(t, b.s.Fanout())
							}
							b.restore(older, Records, "records-2")
							restored := b.s.Snapshot()
							switch producer {
							case "Copy":
								equal(t, b.copy(2), uint64(1))
							case "Fanout":
								b.s.Publish("notifications.dispatch.ACME-1.changed", message(1))
								b.s.Publish("notifications.dispatch.ACME-2.changed", message(2))
								must(t, b.s.Fanout())
							}
							frames := b.s.Live()
							equal(t, len(frames), 1)
							live, err := native.DecodeSessionLiveCopy(session, frames[0].Headers, frames[0].Body)
							must(t, err)
							equal(t, live.ListSeq, uint64(2))
							equal(t, live.Body, `{"text":"m2"}`)
							equal(t, live.Seq, uint64(1))
							equal(t, b.s.Snapshot().stores[Records], restored.stores[Records])
							page := b.page(native.SessionMailRequest{})
							equal(t, len(page.Copies), 1)
							equal(t, page.Copies[0].ListSeq, uint64(2))
							equal(t, page.Copies[0].Body, `{"text":"m2"}`)
						})
					}
				})
			}
		}},
		{"a recovery that cannot write its gap keeps the proof that the record is missing", "A new one goes in with the gap that it causes, in one write.", func(t *testing.T) {
			b := setup(t)
			empty := b.s.Snapshot()
			b.signIn()
			b.restore(empty, "records", "records-2")
			b.s.ForbidGaps(true)
			equal(t, b.beat(true).Mail, &native.HeartbeatMail{State: "unknown", RetryAfterMs: 1000})
			b.s.ForbidGaps(false)
			m := b.beat(true).Mail
			equal(t, m.State, "known")
			equal(t, m.Gaps, true)
			equal(t, m.ReplacesWanted, true)
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-1", true)})
		}},
		{"a hidden later-kind copy has no live body but its reduced name still comes on the page", "What the service itself cannot read it gives out by its name and kind alone: a stored copy of a kind that is newer than the service, or one whose body is damaged.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			c := message(1)
			c.Kind = "a_later_kind"
			c.OriginProject = "OTHER"
			c.Body = "hidden-body"
			_, err := b.s.Copy(session, c)
			must(t, err)
			frames := b.s.Live()
			equal(t, len(frames), 0)
			p := b.page(native.SessionMailRequest{})
			equal(t, len(p.Copies), 1)
			equal(t, p.Copies[0].Kind, "a_later_kind")
			equal(t, p.Copies[0].Body, "")
			equal(t, p.Copies[0].MessageID, fmt.Sprintf("%064x", 1))
			equal(t, p.Through[session], pos(1, 2))
		}},
		{"a gap entry without a log number keeps the log id of the number that it inherits", "Behind a gap entry of fan-out log_seq is the last_lost_log_seq of that entry, or stays as it was if the entry has none.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			b.copy(1)
			b.restore(b.s.Snapshot(), "log", "log-2")
			equal(t, b.beat(true).Mail.State, "known")
			_, err := b.s.Copy(session, native.SessionMailCopy{Kind: native.SessionLiveGap})
			must(t, err)
			p := b.page(native.SessionMailRequest{})
			equal(t, p.Through[session], pos(2, 2))
		}},
		{"a change that names more than 64000 bytes of topics is refused whatever becomes of them", "A request that names more topics than that is refused in the same way.", func(t *testing.T) {
			b := setup(t)
			base := b.signIn()
			var names []string
			for i := range 70 {
				topic := fmt.Sprintf("notifications.dispatch.%d-%s", i, strings.Repeat("x", 1000))
				names = append(names, topic)
				b.s.Topic(mailrules.TopicVerdict{Topic: topic, Reason: "no_right"})
			}
			a := b.list(native.SessionListRequest{Base: &base, Add: names})
			equal(t, a.Refusal, &native.SessionCallRefusal{Code: "list_too_large"})
			expectList(t, b.list(native.SessionListRequest{}), "changed", "log-1", 1, topicA)
		}},
		{"both stores from before the session record still ask for the whole list", "After a restore of both stores a base that is null or counts under another log_id gets no_list too, until a program has stored a list.", func(t *testing.T) {
			b := setup(t)
			empty := b.s.Snapshot()
			base := b.signIn()
			old := b.s.Snapshot()
			b.stored(native.SessionListRequest{Base: &base, Add: []string{topicB}})
			b.restore(old, "log", "log-2")
			b.restore(empty, "records", "records-2")
			expectList(t, b.list(native.SessionListRequest{}), "no_list", "", 0)
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-1", true)})
		}},
		{"at the same running number the finished copy counts not the log entry", "At the same number the one that the service's copy holds as finished counts.", func(t *testing.T) {
			b := setup(t)
			base := b.signIn()
			initial := b.s.Snapshot()
			b.stored(native.SessionListRequest{Base: &base, Add: []string{topicB}})
			saved := b.s.Snapshot()
			b.restore(initial, Log, "log-1")
			b.restore(initial, Records, "records-1")
			b.stored(native.SessionListRequest{Base: &base, Add: []string{topicC}})
			b.restore(saved, Records, "records-1")
			equal(t, b.beat(true).Mail.State, "known")
			expectList(t, b.list(native.SessionListRequest{}), "changed", "log-1", 2, topicA, topicB)
		}},
		{"every written list describes its own omissions and follows no refused topic", "leaves_out says what a followed topic does not bring, for each topic of the list that leaves something out.", func(t *testing.T) {
			b := setup(t)
			b.s.Topic(mailrules.TopicVerdict{Topic: topicA, LeavesOut: []string{"private_projects"}})
			b.signIn()
			a := b.list(native.SessionListRequest{})
			equal(t, a.Result.List.LeavesOut, []native.SessionTopicGap{{Topic: topicA, What: []string{"private_projects"}}})
			b.s.Topic(mailrules.TopicVerdict{Topic: topicA, Reason: "private_project"})
			equal(t, b.beat(true).Mail.TakenOff, map[string][]string{"private_project": {topicA}})
			a = b.list(native.SessionListRequest{})
			equal(t, len(a.Result.List.Topics), 0)
			equal(t, len(a.Result.List.LeavesOut), 0)
			other := setup(t)
			base := other.signIn(topicA, topicB)
			other.s.Topic(mailrules.TopicVerdict{Topic: topicB, Reason: "no_right"})
			a = other.list(native.SessionListRequest{Base: &base, Add: []string{topicB}})
			expectList(t, a, "stored", "log-1", 2, topicA)
			equal(t, a.Result.Refused, []native.SessionTopicRefusal{{Topic: topicB, Reason: "no_right"}})
		}},
		{"stored origin and publisher reach the session in page and live", "The body of a live copy is a JSON object with the other fields of a page's copy, under the same names.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			b.page(native.SessionMailRequest{})
			c := message(1)
			c.Publisher = "daemon"
			c.OriginSubject = "notifications.legion.acme.input.v1." + session + ".instruction"
			_, err := b.s.Copy(session, c)
			must(t, err)
			frames := b.s.Live()
			equal(t, len(frames), 1)
			live, err := native.DecodeSessionLiveCopy(session, frames[0].Headers, frames[0].Body)
			must(t, err)
			equal(t, live.Publisher, "daemon")
			equal(t, live.OriginSubject, c.OriginSubject)
			p := b.page(native.SessionMailRequest{})
			equal(t, p.Copies[0].Publisher, "daemon")
			equal(t, p.Copies[0].OriginSubject, c.OriginSubject)
		}},
		{"a refused whole list repairs the copy above its lost base before answering changed", "The log takes the write only under that condition, so the number is right for each entry that stands.", func(t *testing.T) {
			b := lostThird(t)
			must(t, b.s.GrowLog(3))
			base := native.SessionListBase{LogID: "log-1", ListSeq: 3}
			expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "no_list", "", 0)
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-1", true)})
			whole := native.SessionListRequest{Start: true, Whole: true, Base: &base, Add: []string{topicA, topicB, topicC}}
			expectUnavailable(t, b.list(whole))
			expectList(t, b.list(whole), "changed", "log-1", 4, topicA, topicB)
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(1799740799999, 0, "mailbox-1", true)})
		}},
		{"a base that met a short log holds a heartbeat repair until the log reaches it", "Under the same log_id no entry goes in before the log's last number has reached fan-out's place and each number that the copy, the row or a base names for this session.", func(t *testing.T) {
			b := lostThird(t)
			must(t, b.s.GrowLog(2))
			must(t, b.s.Fanout())
			base := native.SessionListBase{LogID: "log-1", ListSeq: 3}
			expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "no_list", "", 0)
			b.now += 1000
			equal(t, b.beat(true).Mail, &native.HeartbeatMail{State: "unknown", RetryAfterMs: 1000})
			equal(t, b.s.LogLast(), uint64(2))
			must(t, b.s.GrowLog(3))
			equal(t, b.beat(true).Mail.State, "known")
			expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "changed", "log-1", 4, topicA, topicB)
			whole := native.SessionListRequest{Start: true, Whole: true, Base: &base, Add: []string{topicA, topicB, topicC}}
			expectList(t, b.list(whole), "changed", "log-1", 4, topicA, topicB)
		}},
		{"a retained list adopts the new log identity after its record gap", "It changes alone where the log has a new identity and the entry still stands at its number, by its id: first the gap goes into the session's record, then the copy takes the new identity.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			b.restore(b.s.Snapshot(), "log", "log-2")
			m := b.beat(true).Mail
			equal(t, m.LogID, "log-2")
			equal(t, *m.ListSeq, uint64(1))
			equal(t, m.Gaps, true)
			a := b.list(native.SessionListRequest{})
			expectList(t, a, "changed", "log-2", 1, topicA)
			base := native.SessionListBase{LogID: "log-2", ListSeq: 1}
			l := b.stored(native.SessionListRequest{Start: true, Base: &base})
			equal(t, l.LogID, "log-2")
			equal(t, l.ListSeq, uint64(2))
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(uint64(start), 0, "mailbox-1", false)})
		}},
		{"an implausible start base notes one lost gap before answering changed", "At a call with start and without whole a gap is noted then, unless the record holds an open lost gap already.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			base := native.SessionListBase{LogID: "log-1", ListSeq: 1000002}
			for range 2 {
				expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "changed", "log-1", 1, topicA)
				equal(t, b.gaps(), []native.SessionMailPageGap{lost(unknownSince, 0, "mailbox-1", true)})
			}
			b.confirm(b.gaps()...)
			b.now++
			expectList(t, b.list(native.SessionListRequest{Start: true, Base: &base}), "changed", "log-1", 1, topicA)
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(1799740800001, 0, "mailbox-1", true)})
		}},
		{"noting another gap cannot restate a session after records were lost", "A receipt, a renewal and our own write of unfinished keep it.", func(t *testing.T) {
			b := setup(t)
			empty := b.s.Snapshot()
			base := b.signIn()
			b.restore(empty, "records", "records-2")
			_, err := b.s.NoteGap(session, lost(unknownSince, 0, "mailbox-1", true))
			must(t, err)
			m := b.beat(true).Mail
			equal(t, m.Gaps, true)
			equal(t, m.ReplacesWanted, true)
			b.stored(native.SessionListRequest{Start: true, Base: &base})
			equal(t, b.beat(true).Mail.ReplacesWanted, false)
		}},
		{"a copy found between two losses gets a separate gap for its second loss", "Each loss is a gap of its own, also where an older one of the same mailbox is still open.", func(t *testing.T) {
			b := setup(t)
			b.signIn()
			b.copy(1)
			must(t, b.s.SetLost(session, 1, true))
			first := b.gaps()
			equal(t, first, []native.SessionMailPageGap{lost(unknownSince, 1, "mailbox-1", true)})
			b.confirm(first...)
			b.now += 1000
			must(t, b.s.SetLost(session, 1, false))
			equal(t, b.page(native.SessionMailRequest{}).Copies[0].Seq, uint64(1))
			b.now += 1000
			must(t, b.s.SetLost(session, 1, true))
			equal(t, b.gaps(), []native.SessionMailPageGap{lost(1799740802000, 1, "mailbox-1", true)})
			b.confirm(first...)
			equal(t, len(b.gaps()), 1)
		}},
	}
	for _, order := range orders {
		t.Run(order.Name, func(t *testing.T) {
			t.Parallel()
			t.Log("the calls say: " + order.Reason)
			order.Play(t)
		})
	}
}

func TestMissingListIsWrittenBackUnderNewLog(t *testing.T) {
	t.Parallel()
	b := setup(t)
	b.s.Publish("notifications.unfollowed.changed", message(1))
	beforeList := b.s.Snapshot()
	b.signIn()
	b.restore(beforeList, "log", "log-2")
	m := b.beat(true).Mail
	equal(t, m.State, "known")
	equal(t, m.LogID, "log-2")
	equal(t, *m.ListSeq, uint64(2))
	expectList(t, b.list(native.SessionListRequest{}), "changed", "log-2", 2, topicA)
	equal(t, b.gaps(), []native.SessionMailPageGap{lost(uint64(start), 0, "mailbox-1", false)})
}

func TestJoinedGapKeepsKnownLastLost(t *testing.T) {
	t.Parallel()
	for _, numbers := range [][2]uint64{{9, 0}, {0, 9}, {7, 9}} {
		t.Run(fmt.Sprint(numbers), func(t *testing.T) {
			b := setup(t)
			b.signIn()
			for range 31 {
				_, err := b.s.NoteGap(session, native.SessionMailPageGap{SessionMailGap: native.SessionMailGap{Kind: "went_back", Since: uint64(start)}})
				must(t, err)
			}
			for _, n := range numbers {
				_, err := b.s.NoteGap(session, lost(uint64(start), n, "mailbox-1", false))
				must(t, err)
			}
			gaps := b.gaps()
			equal(t, len(gaps), 32)
			equal(t, gaps[31].LastLost, uint64(9))
		})
	}
}

func TestASessionWithoutAListInFanoutGetsNoCopy(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		begin func(b *bench)
	}{
		{"it never had one", func(*bench) {}},
		{"the log has lost it", func(b *bench) {
			empty := b.s.Snapshot()
			b.signIn()
			b.restore(empty, Log, "log-1")
		}},
		{"it has ended", func(b *bench) {
			base := b.signIn()
			list := b.stored(native.SessionListRequest{Start: true, Base: &base})
			equal(b.t, b.list(native.SessionListRequest{End: list.ListID}).Result.Status, "ended")
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			b := setup(t)
			run.begin(b)
			last := b.s.LogLast()
			if seq, err := b.s.Copy(session, message(1)); err == nil {
				t.Fatalf("the copy got the number %d", seq)
			}
			equal(t, b.s.LogLast(), last)
			equal(t, len(b.s.Live()), 0)
		})
	}
}

func TestCopyAfterRecordsLoseTheSessionList(t *testing.T) {
	t.Parallel()
	b := setup(t)
	empty := b.s.Snapshot()
	b.signIn()
	b.restore(empty, Records, "records-2")
	restored := b.s.Snapshot()
	equal(t, b.copy(1), uint64(1))
	frames := b.s.Live()
	equal(t, len(frames), 1)
	live, err := native.DecodeSessionLiveCopy(session, frames[0].Headers, frames[0].Body)
	must(t, err)
	equal(t, live.ListSeq, uint64(1))
	equal(t, live.Body, `{"text":"m1"}`)
	equal(t, b.s.Snapshot().stores[Records], restored.stores[Records])
}
