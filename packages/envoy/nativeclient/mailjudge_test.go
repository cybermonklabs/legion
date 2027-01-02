package nativeclient

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const judgeBody = `{"event_id":"e","source":"agent","source_event_id":"s","topic":"notifications.agent.ses_a","dedupe_key":"d","issued_at":1,"payload_summary":"text","trace_id":"t"}`

func judgeCopy(seq uint64) native.SessionMailCopy {
	c := copyOf(seq)
	c.Kind = native.SessionMailCopyKindMessage
	c.Body = judgeBody
	c.OriginSubject = "notifications.agent.ses_a"
	c.OriginProject = "ACME"
	return c
}

func judgeWithPayload(payload string) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(judgeBody), &fields)
	fields["payload"], _ = json.Marshal(payload)
	raw, _ := json.Marshal(fields)
	return string(raw)
}

func TestMailJudge_NF1_EachUnreadableCopyIsRefusedAlone(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			for _, run := range []struct {
				name   string
				change func(*native.SessionMailCopy)
				kind   string
				format uint64
			}{
				{"new format", func(c *native.SessionMailCopy) { c.Body = `{"format":3}` }, native.RefuseKindNewerFormat, 3},
				{"unknown kind", func(c *native.SessionMailCopy) { c.Kind = "future_kind" }, native.RefuseKindNewerFormat, 0},
				{"bad envelope", func(c *native.SessionMailCopy) { c.Body = "{" }, native.RefuseKindUnreadable, 0},
				{"bad copy field", func(c *native.SessionMailCopy) { c.Fault = "field has the wrong type" }, native.RefuseKindUnreadable, 0},
				{"wrong envelope field", func(c *native.SessionMailCopy) {
					c.Body = strings.Replace(judgeBody, `"issued_at":1`, `"issued_at":"one"`, 1)
				}, native.RefuseKindUnreadable, 0},
			} {
				t.Run(run.name, func(t *testing.T) {
					w := newInboxCase(t, 16)
					w.b.limits.judge = mailJudge(me, []string{"steer"})
					bad := judgeCopy(5)
					run.change(&bad)
					if live {
						w.page(pageOf(4))
						w.confirms()
						w.b.live(liveCopy{seenCopy: seenCopy{spotOf(5), nameOf(5)}, store: storeOne, before: 4, list: w.b.first}, bad, w.now)
						w.pump()
					} else {
						p := pageOf(6)
						p.Copies = []native.SessionMailCopy{bad, judgeCopy(6)}
						w.page(p)
					}
					if len(w.refusals) != 0 || w.heard[0] != "copy 5" {
						t.Fatal(w.refusals, w.heard)
					}
					w.says(5, boxHandled)
					if len(w.refusals) != 1 || w.refusals[0].Reason.Kind != run.kind || w.refusals[0].Reason.Format != run.format {
						t.Fatal(w.refusals)
					}
					w.after(5e9)
					if len(w.refusals) != 2 || len(w.heard) > 2 {
						t.Fatal("lost refusal answer does not retry alone", w.refusals, w.heard)
					}
				})
			}
		})
	}
}

func TestMailJudge_NF1_UnknownFieldsDoNotRefuseGoodCopies(t *testing.T) {
	judge := mailJudge(me, nil)
	c := judgeCopy(1)
	c.Body = strings.TrimSuffix(judgeBody, "}") + `,"a_future_field":{"anything":true}}`
	if fault := judge(c); fault != nil {
		t.Fatal(fault)
	}
}

func TestMailJudge_NF3_OnlyTheOwnDaemonInstructionGoesOn(t *testing.T) {
	own, err := native.AgentInputSubject("acme", me, native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := native.AgentInputSubject("acme", "ses_b", native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	for _, live := range []bool{false, true} {
		for _, run := range []struct{ name, subject, project, want string }{
			{"own", own, "ACME", ""},
			{"other session", foreign, "ACME", native.AgentInputRefusalOtherSession},
			{"other project", own, "OTHER", native.AgentInputRefusalProjectMismatch},
			{"malformed", own + ".extra", "ACME", native.AgentInputRefusalMalformed},
			{"new instruction version", strings.Replace(own, ".v1.", ".v9.", 1), "ACME", native.AgentInputRefusalUnsupportedVersionOrKind},
		} {
			t.Run(fmt.Sprint(live, "/", run.name), func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.b.limits.judge = mailJudge(me, nil)
				c := judgeCopy(2)
				c.OriginSubject, c.OriginProject = run.subject, run.project
				if live {
					w.page(pageOf(0))
					w.b.live(liveCopy{seenCopy: seenCopy{spotOf(1), nameOf(1)}, store: storeOne, list: w.b.first}, judgeCopy(1), w.now)
					w.pump()
					w.b.live(liveCopy{seenCopy: seenCopy{spotOf(2), nameOf(2)}, store: storeOne, before: 1, list: w.b.first}, c, w.now)
					w.pump()
					w.b.live(liveCopy{seenCopy: seenCopy{spotOf(3), nameOf(3)}, store: storeOne, before: 2, list: w.b.first}, judgeCopy(3), w.now)
					w.pump()
				} else {
					p := pageOf(3)
					p.Copies = []native.SessionMailCopy{judgeCopy(1), c, judgeCopy(3)}
					w.page(p)
				}
				want := "copy 1; copy 2; copy 3"
				if run.want != "" {
					want = "copy 1; copy 3"
					if len(w.refusals) != 1 || w.refusals[0].Reason.Kind != native.AgentInputRefused || w.refusals[0].Reason.Case != run.want {
						t.Fatal(w.refusals)
					}
				}
				if strings.Join(w.heard, "; ") != want {
					t.Fatal(w.heard)
				}
				w.says(1, boxHandled)
				w.says(3, boxHandled)
				if run.want != "" {
					w.endsRefusal(2)
					if w.receipt != nil && w.receipt.Places[me].Seq < 3 {
						w.confirms()
					}
					if w.receipt == nil || w.receipt.Places[me].Seq != 3 {
						t.Fatal(w.receipt)
					}
				}
			})
		}
	}
}

func TestMailJudge_NF5_TooLargeIsAnOrdinaryMessage(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.b.limits.judge = mailJudge(me, nil)
			c := judgeCopy(6)
			c.Kind = native.SessionMailCopyKindTooLarge
			if live {
				w.page(pageOf(5))
				w.confirms()
				w.b.live(liveCopy{seenCopy: seenCopy{spotOf(6), nameOf(6)}, store: storeOne, before: 5, list: w.b.first}, c, w.now)
				w.pump()
				w.judges(judgeCopy(7))
			} else {
				p := pageOf(7)
				p.Copies = []native.SessionMailCopy{c, judgeCopy(7)}
				w.page(p)
			}
			if len(w.refusals) != 0 || w.heard[0] != "copy 6" {
				t.Fatal(w.refusals, w.heard)
			}
			w.says(6, boxHandled)
			if w.receipt.Places[me].Seq != 6 {
				t.Fatal(w.receipt)
			}
			if strings.Join(w.heard, "; ") != "copy 6; copy 7" {
				t.Fatal(w.heard)
			}
		})
	}
}

func TestMailJudge_NF6_TheLibraryRefusesAnUnsupportedModeOnlyIfItComesLive(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			for _, payload := range []string{`{"delivery":{"mode":"btw"}}`, `{"delivery":{"mode":5}}`, `{"delivery":null}`, `{"delivery":{}}`, `{"delivery":{"mode":null}}`, `{"delivery":{"mode":"bogus"}}`, `{"delivery":{"mode":"steer","Mode":"btw"}}`, `{"delivery":{"mode":"steer"},"Delivery":{}}`} {
				w := newInboxCase(t, 16)
				w.b.limits.judge = mailJudge(me, []string{"steer"})
				c := judgeCopy(1)
				c.Body = judgeWithPayload(payload)
				if live {
					w.page(pageOf(0))
					w.b.live(liveCopy{seenCopy: seenCopy{spotOf(1), nameOf(1)}, store: storeOne, list: w.b.first}, c, w.now)
					w.pump()
				} else {
					p := pageOf(2)
					p.Copies = []native.SessionMailCopy{c, judgeCopy(2)}
					w.page(p)
				}
				if !live {
					if len(w.refusals) != 0 {
						t.Fatal(payload, w.refusals)
					}
					w.says(1, boxNever)
				}
				if len(w.refusals) != 1 || w.refusals[0].Reason.Kind != native.RefuseKindHostRefused || slices.Contains(w.heard, "copy 1") == live {
					t.Fatal(payload, w.refusals, w.heard)
				}
			}
			for _, payload := range []string{"", `{}`, `not json`, `{"delivery":{"mode":"steer"}}`} {
				c := judgeCopy(1)
				c.Body = judgeWithPayload(payload)
				if r := mailJudge(me, []string{"steer"})(c); r != nil {
					t.Fatal(payload, r)
				}
			}
		})
	}
}

func (w *inboxCase) judges(copies ...native.SessionMailCopy) {
	w.t.Helper()
	for _, c := range copies {
		w.b.live(liveCopy{seenCopy: seenCopy{spot{Seq: c.Seq, LogID: c.LogID, LogSeq: c.LogSeq}, c.MessageID}, store: w.b.store, before: c.Seq - 1, list: w.b.first}, c, w.now)
		w.pump()
	}
}

func (w *inboxCase) endsRefusal(seq uint64) {
	w.t.Helper()
	r := w.b.refusals[nameOf(seq)]
	if r == nil || r.number == 0 {
		w.t.Fatalf("no refusal of %d is open", seq)
	}
	w.b.refusalAnswered(nameOf(seq), r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.pump()
}

func TestMailJudge_NF1_BadFiveAndSixDoNotHoldSeven(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.b.limits.judge = mailJudge(me, nil)
			five, six, seven := judgeCopy(5), judgeCopy(6), judgeCopy(7)
			five.Body = `{"format":3}`
			six.Body = "{"
			if live {
				w.page(pageOf(4))
				w.confirms()
				w.judges(five, six, seven)
			} else {
				p := pageOf(7)
				p.Copies = []native.SessionMailCopy{five, six, seven}
				w.page(p)
			}
			if strings.Join(w.heard, "; ") != "copy 5; copy 6; copy 7" || len(w.refusals) != 0 {
				t.Fatal(w.heard, w.refusals)
			}
			if w.b.items[0].fault.format != 3 || w.b.items[1].fault.reason.Kind != native.RefuseKindUnreadable {
				t.Fatal("the notices lack their reasons")
			}
			w.says(5, boxHandled)
			w.says(6, boxHandled)
			w.says(7, boxHandled)
			if len(w.refusals) != 2 {
				t.Fatal(w.refusals)
			}
			if w.refusals[0].Reason.Kind != native.RefuseKindNewerFormat || w.refusals[0].Reason.Format != 3 || w.refusals[1].Reason.Kind != native.RefuseKindUnreadable {
				t.Fatal(w.refusals)
			}
			w.endsRefusal(6)
			if w.receipt != nil {
				w.confirms()
			}
			if at, _ := w.b.place(); at.Seq > 4 {
				t.Fatal("the unanswered refusal was passed", at)
			}
			w.after(5 * time.Second)
			if len(w.refusals) != 3 || w.refusals[2].Seq != 5 || len(w.heard) != 3 {
				t.Fatal(w.refusals, w.heard)
			}
			w.endsRefusal(5)
			if w.receipt != nil && w.receipt.Places[me].Seq < 7 {
				w.confirms()
			}
			if w.receipt == nil || w.receipt.Places[me].Seq != 7 {
				t.Fatal(w.receipt)
			}
		})
	}
}

func TestMailJudge_NF1_OneWrongFieldDoesNotSpoilFourCopies(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, nil)
	p := pageOf(4)
	p.Copies = []native.SessionMailCopy{judgeCopy(1), judgeCopy(2), judgeCopy(3), judgeCopy(4)}
	p.Copies[1].Fault = "publisher is not a string"
	p.Copies[2].Body = strings.TrimSuffix(judgeBody, "}") + `,"future":{"kept":true}}`
	w.page(p)
	if strings.Join(w.heard, "; ") != "copy 1; copy 2; copy 3; copy 4" {
		t.Fatal(w.heard)
	}
	for n := uint64(1); n <= 4; n++ {
		w.says(n, boxHandled)
	}
	if len(w.refusals) != 1 || w.refusals[0].Seq != 2 || w.refusals[0].Reason.Kind != native.RefuseKindUnreadable {
		t.Fatal(w.refusals)
	}
}

func TestMailJudge_NF6_TwoRefusalsThenAMessageWithoutAMode(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.b.limits.judge = mailJudge(me, []string{"steer"})
			one, two, three := judgeCopy(1), judgeCopy(2), judgeCopy(3)
			one.Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
			two.Body = judgeWithPayload(`{"delivery":{"mode":5}}`)
			if live {
				w.page(pageOf(0))
				w.judges(one, two, three)
			} else {
				p := pageOf(3)
				p.Copies = []native.SessionMailCopy{one, two, three}
				w.page(p)
			}
			want := "copy 3"
			if !live {
				want = "copy 1; copy 2; copy 3"
				w.says(1, boxNever)
				w.says(2, boxNever)
			}
			if strings.Join(w.heard, "; ") != want || len(w.refusals) != 2 {
				t.Fatal(w.heard, w.refusals)
			}
			w.says(3, boxHandled)
			w.endsRefusal(1)
			w.endsRefusal(2)
			if w.receipt != nil && w.receipt.Places[me].Seq < 3 {
				w.confirms()
			}
			if w.receipt == nil || w.receipt.Places[me].Seq != 3 {
				t.Fatal(w.receipt)
			}
		})
	}
}

func TestMailJudge_NF6_OnlyDirectMailChecksTheHostsModes(t *testing.T) {
	for _, run := range []struct {
		name    string
		subject string
		direct  bool
	}{
		{"topic", "notifications.github.acme.repo.issue.created", false},
		{"team topic", "notifications.team.builds", false},
		{"event of a private project", "private.ACME.notifications.github.acme.repo.issue.created", false},
		{"legacy direct", "notifications.agent.ses_a", true},
		{"project direct", "notifications.agent.ACME.ses_a", true},
		{"direct without a project", "notifications.agent._.ses_a", true},
		{"own subagent", "notifications.agent.subagent~ses_a~child", true},
		{"dispatch direct", "notifications.dispatch.agent.ACME.ses_a", true},
		{"legacy predecessor", "notifications.agent.ses_b", true},
		{"project predecessor", "notifications.agent.ACME.ses_b", true},
		{"dispatch predecessor", "notifications.dispatch.agent.ACME.ses_b", true},
		{"invalid dispatch subject", "notifications.dispatch.agent.ACME.ses_a.event", false},
	} {
		for _, payload := range []string{`{"delivery":"abc"}`, `{"delivery":{"mode":"btw"}}`} {
			for _, live := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/live %t", run.name, payload, live), func(t *testing.T) {
					w := newInboxCase(t, 16)
					w.b.limits.judge = mailJudge(me, []string{"steer"})
					c := judgeCopy(1)
					c.OriginSubject, c.Body = run.subject, judgeWithPayload(payload)
					if live {
						w.page(pageOf(0))
						w.judges(c)
					} else {
						p := pageOf(1)
						p.Copies = []native.SessionMailCopy{c}
						w.page(p)
					}
					if run.direct && live {
						if len(w.heard) != 0 || len(w.refusals) != 1 || w.refusals[0].Reason.Kind != native.RefuseKindHostRefused {
							t.Fatalf("host heard %q, refusals %+v", w.heard, w.refusals)
						}
					} else if !slices.Equal(w.heard, []string{"copy 1"}) || len(w.refusals) != 0 {
						t.Fatalf("host heard %q, refusals %+v", w.heard, w.refusals)
					} else if got := w.b.items[0].copy.OriginSubject; got != run.subject {
						t.Fatalf("the host is given the subject %q, want %q", got, run.subject)
					}
				})
			}
		}
	}
}

func TestInbox_LV9_AnUnknownLiveKindIsToldBeforeRefusal(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, nil)
	w.page(pageOf(0))
	unknown := judgeCopy(1)
	unknown.Kind = "a_future_kind"
	w.judges(unknown, judgeCopy(2))
	w.sees("mail after=map[] reach=0", "copy 1; copy 2")
	if len(w.refusals) != 0 {
		t.Fatal("the unreadable-copy notice has not been saved", w.refusals)
	}
	if len(w.b.items) != 2 || w.b.items[0].fault == nil || w.b.items[0].fault.reason.Kind != native.RefuseKindNewerFormat || w.b.items[0].fault.format != 0 {
		t.Fatal("the first host call is not a newer-kind notice without a format number")
	}
	w.says(1, boxHandled)
	w.says(2, boxHandled)
	if len(w.refusals) != 1 || w.refusals[0].Seq != 1 || w.refusals[0].Reason.Kind != native.RefuseKindNewerFormat || w.refusals[0].Reason.Format != 0 {
		t.Fatal(w.refusals)
	}
	w.endsRefusal(1)
	if w.receipt != nil && w.receipt.Places[me].Seq < 2 {
		w.confirms()
	}
	w.sees("mail after=map[] reach=0; refuse 1 newer_format; receipt 0 gaps=0; receipt 2 gaps=0", "copy 1; copy 2")
}

func TestMailJudge_NF6_ANonModeCapabilityDoesNotMakeADeliveryMode(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, []string{"role-mail", "steer"})
	c := judgeCopy(1)
	c.Body = judgeWithPayload(`{"delivery":{"mode":"role-mail"}}`)
	w.page(pageOf(0))
	w.judges(c, judgeCopy(2))
	w.hears("copy 2")
	if len(w.refusals) != 1 || w.refusals[0].Seq != 1 || w.refusals[0].Reason.Kind != native.RefuseKindHostRefused {
		t.Fatalf("the refusals are %+v, want copy 1 refused as host_refused because role-mail is no delivery mode", w.refusals)
	}
}

func TestMailJudge_NF6_EachOwnAddressTakesASupportedModeAndNone(t *testing.T) {
	for _, subject := range []string{"notifications.agent.ses_a", "notifications.agent.ACME.ses_a", "notifications.agent._.ses_a", "notifications.agent.subagent~ses_a~child"} {
		for _, payload := range []string{`{}`, `{"delivery":{"mode":"steer"}}`} {
			c := judgeCopy(1)
			c.OriginSubject, c.Body = subject, judgeWithPayload(payload)
			if fault := mailJudge(me, []string{"steer"})(c); fault != nil {
				t.Errorf("%s with %s is refused: %+v", subject, payload, fault)
			}
		}
	}
}

func TestMailJudge_NF1_TheRefusalNamesOnlyAFormatThatTheCallCanWrite(t *testing.T) {
	const most = native.JSONSequenceMax
	for _, run := range []struct {
		body     string
		reported float64
		wire     uint64
	}{{"2", 2, 2}, {"9007199254740991", most, most}, {"9007199254740992", most + 1, 0}, {"1e30", 1e30, 0}} {
		for _, live := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, live %t", run.body, live), func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.b.limits.judge = mailJudge(me, nil)
				newer := judgeCopy(1)
				newer.Body = `{"format":` + run.body + `}`
				if live {
					w.page(pageOf(0))
					w.judges(newer, judgeCopy(2))
				} else {
					p := pageOf(2)
					p.Copies = []native.SessionMailCopy{newer, judgeCopy(2)}
					w.page(p)
				}
				w.hears("copy 1; copy 2")
				if told := w.b.items[0].fault.format; told != run.reported {
					t.Errorf("the host is told of format %g, want %g as the reader gave it", told, run.reported)
				}
				w.says(1, boxHandled)
				w.says(2, boxHandled)
				if len(w.refusals) != 1 || w.refusals[0].Reason.Kind != native.RefuseKindNewerFormat || w.refusals[0].Reason.Format != run.wire {
					t.Fatalf("the refusals are %+v, want one of a newer format with the number %d", w.refusals, run.wire)
				}
				call := w.refusals[0]
				call.Session = "01a2679b-d3f9-7552-956c-c99340dccb93"
				if _, err := native.EncodeSessionRefuseRequest(call); err != nil {
					t.Errorf("the refusal cannot be written: %v", err)
				}
				if at, _ := w.b.place(); at.Seq != 0 {
					t.Errorf("the place is %d before the refusal is answered", at.Seq)
				}
				w.endsRefusal(1)
				if at, _ := w.b.place(); at != spotOf(2) {
					t.Errorf("the place is %+v after the refusal is answered, want 2", at)
				}
			})
		}
	}
}

func TestMailJudge_NF1_NoFormatIsRoundedOrCutOnTheWire(t *testing.T) {
	for format, want := range map[float64]uint64{1: 1, 1.5: 0, 0.5: 0, 0: 0, -3: 0, 2.0000001: 0} {
		if got := wireFormat(format); got != want {
			t.Errorf("the format %g goes out as %d, want %d", format, got, want)
		}
	}
}

func TestMailJudge_NF1_AFractionIsNoNewerFormat(t *testing.T) {
	t.Parallel()
	c := judgeCopy(1)
	c.Body = `{"format":1.5}`
	if f := mailJudge(me, nil)(c); f == nil || f.reason.Kind != native.RefuseKindUnreadable || f.silent {
		t.Fatalf("the format 1.5 is judged %+v, want %s", f, native.RefuseKindUnreadable)
	}
}
