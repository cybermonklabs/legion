package route

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestDispatchLaneNamesOnlyItsDirectRecipient(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		want          []string
	}{
		{"named-session", must(native.DispatchAgentSubject("ACME", "ses_a")), []string{"ses_a"}},
		{"other-session", must(native.DispatchAgentSubject("ACME", "ses_c")), nil},
		{"missing-project", "notifications.dispatch.agent.ses_a", nil},
		{"extra-token", "notifications.dispatch.agent.ACME.ses_a.extra", nil},
		{"invalid-project", "notifications.dispatch.agent.bad.ses_a", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a")
			w.list("ses_b", "notifications.dispatch.>", "notifications.>")
			m := w.message(row.subject, envelope("notifications.team.forged"))
			v := w.apply(m)
			if got := copied(v); !slices.Equal(got, row.want) {
				t.Fatalf("Dispatch lane direct copies = %v, want %v", got, row.want)
			}
			if len(v.Copies) == 1 && bodyOf(t, v.Copies[0]).OriginSubject != row.subject {
				t.Fatalf("Dispatch lane lost its stored subject: %+v", v.Copies[0])
			}
		})
	}
}

func TestDispatchLaneFollowsTheChainAtTheLogPlace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.list("ses_a")
	w.list("ses_b")
	w.list("ses_c", "notifications.dispatch.>")
	subject := must(native.DispatchAgentSubject("ACME", "ses_a"))
	before := w.send(subject)
	if got := copied(before); !slices.Equal(got, []string{"ses_a"}) || before.Copies[0].Context != "ctx-ses_a" {
		t.Fatalf("Dispatch lane before handover: copies=%+v, want ses_a's rights", before.Copies)
	}
	w.handover("ses_a", "ses_b")
	after := w.send(subject)
	if got := copied(after); !slices.Equal(got, []string{"ses_b"}) || after.Copies[0].Context != "ctx-ses_b" || after.Copies[0].ListSeq != 2 {
		t.Fatalf("Dispatch lane did not follow handover: copies=%+v, want ses_b's rights", after.Copies)
	}
	asked := w.vis.asked[len(w.vis.asked)-1]
	if asked.Session != "ses_b" || asked.Named != "ses_a" || asked.Rights != rights("ctx-ses_b") {
		t.Fatalf("Dispatch lane used another session's rights: %+v", asked)
	}
}

func TestDispatchLaneGoesByTheRightsAtTheEndOfTheChain(t *testing.T) {
	t.Parallel()
	w := newWorld(t, judgedByRights)
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Context: "ctx-replaced", Projects: []string{"ACME"}})
	w.entry(entryText{Session: "ses_b", Kind: EntryList, Context: "ctx-end", Projects: []string{"OTHER"}})
	w.dispatchLane("project form before the handover", dispatchA, "ses_a in ctx-replaced")
	w.dispatchLane("no-project form before the handover", dispatchNoProjectA, "ses_a in ctx-replaced")
	handover := w.entry(entryText{Session: "ses_a", Kind: EntryHandover, Successor: "ses_b", Context: "ctx-replaced", Projects: []string{"ACME"}})
	if len(handover.Copies) != 0 {
		t.Fatalf("handover to fewer rights wrote %+v, want no word: the handover repeats ses_a's rights and ses_b never held ACME", handover.Copies)
	}
	w.dispatchLane("no-project form after the handover", dispatchNoProjectA, "ses_b in ctx-end")
	w.dispatchLane("project form after the handover", dispatchA, "ses_b withheld")
}

func TestDispatchLaneGoesByTheRightsOfTheListThatCounts(t *testing.T) {
	t.Parallel()
	ordinary := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t, judgedByRights)
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{ordinary}, Context: "ctx-older", Projects: []string{"ACME"}})
	w.dispatchLane("ordinary project copy under the older list", ordinary, "ses_a in ctx-older")
	w.dispatchLane("project form under the older list", dispatchA, "ses_a in ctx-older")
	w.dispatchLane("no-project form under the older list", dispatchNoProjectA, "ses_a in ctx-older")
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{ordinary}, Context: "ctx-newer", Projects: []string{"OTHER"}})
	w.dispatchLane("ordinary project copy under the newer list", ordinary, "ses_a withheld")
	w.dispatchLane("no-project form under the newer list", dispatchNoProjectA, "ses_a in ctx-newer")
	w.dispatchLane("project form under the newer list", dispatchA, "ses_a withheld")
}

var dispatchNoProjectA = must(native.DispatchAgentSubject(contracts.NoProject, "ses_a"))

type rightsJudge struct{}

func (rightsJudge) Judge(j Judgement) visible.Verdict {
	for _, project := range contracts.SubjectProjects(j.Subject) {
		if !slices.Contains(j.Rights.Projects(), project) {
			return visible.Verdict{Answer: Withheld}
		}
	}
	return visible.Verdict{Answer: Whole}
}

func judgedByRights(s *State) { s.visible = rightsJudge{} }

func (w *world) dispatchLane(step, subject, want string) {
	w.t.Helper()
	w.goesTo("Dispatch lane, "+step, w.message(subject, envelope(subject)), want)
}

func (w *world) goesTo(step string, m Message, want string) {
	w.t.Helper()
	v := w.apply(m)
	var got []string
	for _, c := range v.Copies {
		got = append(got, c.Session+" in "+c.Context)
	}
	for _, d := range v.Dropped {
		got = append(got, d.Session+" "+d.Reason)
	}
	if !slices.Equal(got, []string{want}) {
		w.t.Fatalf("%s: got %v, want [%s]", step, got, want)
	}
}

func TestTheOtherSessionLanesGoOnceToTheNamedSessionByTheListThatCounts(t *testing.T) {
	t.Parallel()
	for _, lane := range []directLane{
		{"notice lane", noticeA, laneBlock("notice.kept." + nonce)},
		{"merge-state lane", mergeA, nil},
		{"broker-wake lane", wakeA, laneBlock("brokerwake." + nonce)},
	} {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_b")
			w.list("ses_c", lane.subject, "notifications.>")
			send := func(step, want string) {
				t.Helper()
				m := w.message(lane.subject, envelope(lane.subject))
				m.HeaderBlock = lane.block
				w.goesTo(lane.name+", "+step, m, want)
			}
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Context: "ctx-older"})
			send("under the older list", "ses_a in ctx-older")
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Context: "ctx-newer"})
			send("under the newer list", "ses_a in ctx-newer")
			w.handover("ses_a", "ses_b")
			send("after the handover", "ses_b in ctx-ses_b")
			if asked := w.vis.asked[len(w.vis.asked)-1]; asked.Named != "ses_a" || asked.Rights != rights("ctx-ses_b") {
				t.Fatalf("%s after the handover was judged as %+v, want mail named to ses_a by ses_b's rights", lane.name, asked)
			}
		})
	}
}

func TestRecipientCutPrecedesTheSizeDecision(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	cut := envelope(subject, "payload", `{"text":"visible"}`)
	w.vis.answers["ses_a"], w.vis.cut["ses_a"] = Cut, cut
	v := w.apply(w.message(subject, paddedTo(t, subject, maxFinishedBody+1)))
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
		t.Fatalf("recipient cut became too_large: %+v", v.Copies)
	}
	body, err := native.DecodeCopyBody(v.Copies[0].Kind, v.Copies[0].Body)
	if err != nil || body.Body != string(cut) || body.OriginProject != "ACME" {
		t.Fatalf("recipient cut was not kept in stored copy: %+v, %v", body, err)
	}
}

type quoteJudge struct{}

func (quoteJudge) Judge(j Judgement) visible.Verdict {
	text, err := copyrules.Cut(frameprojects.Read(j.Data), frameprojects.Reader{Session: j.Session, Sees: func(project string) bool { return slices.Contains(j.Rights.Projects(), project) }})
	switch {
	case err != nil:
		return visible.Verdict{Answer: Withheld, Err: err}
	case text == nil:
		return visible.Verdict{Answer: Whole}
	}
	return visible.Verdict{Answer: Cut, Data: text}
}

func TestACopyIsStoredWithoutTheTextItQuotesOfAnotherProject(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	event := `{"type":"comment.created","project":"ACME","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":{"id":"1","body":"A reply","reply_block_projects":["PRIV"],"reply_block":{"text":"Private words","node":"comment/2#b2","quote":"words","block_id":"b2"}}}`
	w := newWorld(t, func(s *State) { s.visible = quoteJudge{} })
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{subject}, Projects: []string{"ACME"}})
	w.entry(entryText{Session: "ses_b", Kind: EntryList, Topics: []string{subject}, Projects: []string{"ACME", "PRIV"}})
	v := w.apply(w.message(subject, envelope(subject, "source", "dispatch", "payload", event)))
	if got := copied(v); !slices.Equal(got, []string{"ses_a", "ses_b"}) {
		t.Fatalf("copies for %v, want one for each follower of ACME", got)
	}
	cut, whole := bodyOf(t, v.Copies[0]).Body, bodyOf(t, v.Copies[1]).Body
	if strings.Contains(cut, "Private words") {
		t.Fatalf("the copy of a session without PRIV holds PRIV's text: %s", cut)
	}
	if !strings.Contains(cut, "A reply") || !strings.Contains(whole, "Private words") {
		t.Fatalf("the cut took more than PRIV's text: cut %s, whole %s", cut, whole)
	}
}

func TestACopyHoldsNothingThatItsReadersCutTookOut(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	event := func(pad int) string {
		return `{"type":"comment.created","project":"ACME","issue_key":"ACME-1","actor":{"kind":"session","id":"ses_hidden","project":"PRIV"},"payload":{"id":"1","body":"` + strings.Repeat("x", pad) + `"}}`
	}
	for kind, pad := range map[string]int{KindMessage: 10, KindTooLarge: 1_100_000} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, func(s *State) { s.visible = quoteJudge{} })
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{subject}, Projects: []string{"ACME"}})
			v := w.apply(w.message(subject, envelope(subject, "source", "dispatch", "payload", event(pad), "source_session", "ses_hidden",
				"mention_dedupe_keys", map[string]string{"ses_a": "key-of-a", "ses_b": "key-of-b"})))
			if len(v.Copies) != 1 || v.Copies[0].Kind != kind {
				t.Fatalf("copies %+v, want one %s", v.Copies, kind)
			}
			body := bodyOf(t, v.Copies[0])
			for _, hidden := range []string{"ses_hidden", "ses_b", "key-of-b"} {
				if strings.Contains(string(v.Copies[0].Body), hidden) {
					t.Errorf("the %s copy of ses_a holds %q, which its cut takes out", kind, hidden)
				}
			}
			if !maps.Equal(body.MentionDedupeKeys, map[string]string{"ses_a": "key-of-a"}) {
				t.Errorf("the %s copy's mention keys: %v, want the reader's own", kind, body.MentionDedupeKeys)
			}
		})
	}
}

func TestACopyHoldsNothingThatDispatchStoresForItsServersAlone(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	const event = `{"type":"comment.created",%s"project":"ACME","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":%s}`
	w := newWorld(t, withList(privates))
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{subject}, Projects: []string{"ACME"}})
	w.entry(entryText{Session: "ses_b", Kind: EntryList, Topics: []string{subject}, Projects: []string{"ACME", "PRIV"}})
	stored := `{"id":"1","body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2","project":"ACME"},{"kind":"issue","id":"PRIV-2","project":"PRIV"},{"kind":"ask","id":"a1","artifact_id":"d1","project":"ACME"}],"references_changed_truncated_projects":["HIDDEN"]}`
	v := w.apply(w.message(subject, envelope(subject, "source", "dispatch", "payload", fmt.Sprintf(event, `"protected_projects":["ACME"],`, stored))))
	if got := copied(v); !slices.Equal(got, []string{"ses_a", "ses_b"}) {
		t.Fatalf("copies for %v, want one for each follower of ACME", got)
	}
	for i, payload := range []string{
		`{"id":"1","body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2"},{"kind":"ask","id":"a1","artifact_id":"d1"}]}`,
		`{"id":"1","body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2"},{"kind":"issue","id":"PRIV-2"},{"kind":"ask","id":"a1","artifact_id":"d1"}]}`,
	} {
		want := string(envelope(subject, "source", "dispatch", "payload", fmt.Sprintf(event, "", payload)))
		got := bodyOf(t, v.Copies[i])
		if got.Body != want {
			t.Errorf("the copy of %s holds\n%s\nwant\n%s", v.Copies[i].Session, got.Body, want)
		}
		if !slices.Equal(got.ProtectedProjects, []string{"ACME"}) {
			t.Errorf("the copy of %s names the protecting projects %q beside its text, want ACME", v.Copies[i].Session, got.ProtectedProjects)
		}
		if !slices.Equal(got.SourceProjects, []string{"ACME"}) {
			t.Errorf("the copy of %s names the projects %q that its text speaks of, want ACME", v.Copies[i].Session, got.SourceProjects)
		}
	}
}

func TestACopyNamesTheProjectsThatProtectItsMessageOrIsNotMade(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	for kind, pad := range map[string]int{KindMessage: 10, KindTooLarge: 1_100_000} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			hidden := []string{"HIDE", "PRIV"}
			w := newWorld(t, withList(visible.PrivateList{State: visible.ListWhole, Projects: hidden}))
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{subject}, Projects: append([]string{"ACME"}, hidden...)})
			w.entry(entryText{Session: "ses_b", Kind: EntryList, Topics: []string{subject}, Projects: hidden})
			send := func(protected string) Verdict {
				return w.apply(w.message(subject, envelope(subject, "source", "dispatch", "payload", `{"type":"comment.created","protected_projects":`+protected+
					`,"project":"ACME","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":{"id":"1","body":"`+strings.Repeat("x", pad)+`"}}`)))
			}
			v := send(`["HIDE","PRIV","login:ACME,CORE"]`)
			if got := copied(v); !slices.Equal(got, []string{"ses_a"}) || v.Copies[0].Kind != kind {
				t.Fatalf("copies for %v, want one %s for ses_a alone, whose login names ACME", got, kind)
			}
			if !slices.Equal(v.Dropped, []Drop{{Session: "ses_b", Reason: DropWithheld}}) {
				t.Errorf("the drops of a %s %v, want ses_b, whose login names neither ACME nor CORE, as %s", kind, v.Dropped, DropWithheld)
			}
			body := bodyOf(t, v.Copies[0])
			if !slices.Equal(body.ProtectedProjects, []string{"HIDE", "PRIV", "login:ACME,CORE"}) {
				t.Errorf("the %s copy names the protecting projects %q, want HIDE, PRIV and login:ACME,CORE", kind, body.ProtectedProjects)
			}
			if strings.Contains(body.Body, "HIDE") || strings.Contains(body.Body, "PRIV") || strings.Contains(body.Body, "login:") {
				t.Errorf("the text of the %s copy names a protecting project: %.900s", kind, body.Body)
			}
			for _, broken := range []string{`"HIDE"`, `["login:ACME,"]`} {
				v := send(broken)
				if len(v.Copies) != 0 || len(v.Dropped) != 2 || slices.ContainsFunc(v.Dropped, func(d Drop) bool { return d.Reason != DropWithheld }) {
					t.Errorf("a %s with the unreadable list of protecting projects %s got %d copies and the drops %v, want none and both sessions as %s", kind, broken, len(v.Copies), v.Dropped, DropWithheld)
				}
			}
		})
	}
}

func TestStoredCopyKeepsTheFullBodyBoundBesidesItsOtherFields(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	data := paddedTo(t, subject, maxFinishedBody, "mention_dedupe_keys", map[string]string{"ses_b": "mention-b"})
	v := w.apply(w.message(subject, data))
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
		t.Fatalf("full-bound body became too_large: %+v", v.Copies)
	}
	copy := v.Copies[0]
	body, err := native.DecodeCopyBody(copy.Kind, copy.Body)
	if err != nil || body.Body != string(data) || body.OriginProject != "ACME" || body.MentionDedupeKeys["ses_b"] != "mention-b" || len(copy.Body) <= int(maxFinishedBody) {
		t.Fatalf("full-bound stored body lost fields: bytes=%d body-bytes=%d origin=%q mentions=%v error=%v", len(copy.Body), len(body.Body), body.OriginProject, body.MentionDedupeKeys, err)
	}
	encoded, err := body.Encode(copy.Kind)
	if err != nil || !bytes.Equal(encoded, copy.Body) {
		t.Fatalf("stored full-bound body changed on round trip: %v", err)
	}
}

func TestWaitingMessageKeepsSinceAndTopics(t *testing.T) {
	t.Parallel()
	assertStoredPayload(t, `{"type":"waiting","since":1798000000456,"topics":["notifications.team.alpha","notifications.team.beta"]}`, `"since":1798000000456`, `"topics":["notifications.team.alpha","notifications.team.beta"]`)
}

func assertStoredPayload(t *testing.T, payload string, fields ...string) {
	t.Helper()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	data := envelope(subject, "payload", payload)
	v := w.apply(w.message(subject, data))
	if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
		t.Fatalf("named-field copy: copies %+v, want one message", v.Copies)
	}
	body := bodyOf(t, v.Copies[0])
	if body.OriginProject != "ACME" || body.Body != string(data) {
		t.Fatalf("named-field copy lost origin_project or stored text: origin=%q body=%s", body.OriginProject, body.Body)
	}
	var stored struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal([]byte(body.Body), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Payload != payload {
		t.Fatalf("stored copy changed payload: %s, want %s", stored.Payload, payload)
	}
	for _, field := range fields {
		if !strings.Contains(stored.Payload, field) {
			t.Fatalf("stored copy lost field %s: %s", field, stored.Payload)
		}
	}
}

func TestCopyCodecRefusesMissingOrMalformedOriginProject(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	w := newWorld(t)
	w.list("ses_a", subject)
	v := w.apply(w.message(subject, envelope(subject)))
	for _, raw := range []string{
		strings.Replace(string(v.Copies[0].Body), `"origin_project":"ACME"`, `"origin_project":"acme"`, 1),
		strings.Replace(string(v.Copies[0].Body), `,"origin_project":"ACME"`, "", 1),
	} {
		if _, err := native.DecodeCopyBody(KindMessage, []byte(raw)); err == nil {
			t.Fatalf("copy body accepted malformed origin_project: %s", raw)
		}
	}
}

func TestCopyCodecHoldsTheFullBodyBoundAndNoMore(t *testing.T) {
	t.Parallel()
	digest := strings.Repeat("a", 64)
	body := native.CopyBody{FirstAt: 1, PublicationDigest: digest, Publisher: native.CopyPublisherAgent, MentionDedupeKeys: map[string]string{}, OriginSubject: "notifications.team.alpha", OriginProject: "", Body: strings.Repeat("x", maxFinishedBody-2)}
	encoded, err := body.Encode(KindMessage)
	if err != nil || len(encoded) <= maxFinishedBody {
		t.Fatalf("copy codec refused the full body bound beside its other fields: bytes=%d err=%v", len(encoded), err)
	}
	body.Body += "x"
	if _, err := body.Encode(KindMessage); err == nil {
		t.Fatal("copy codec accepted a JSON-string body one byte past the bound")
	}
}

func TestGapCodecUsesOnlyItsLostNumberAndRequiresItsHeaders(t *testing.T) {
	t.Parallel()
	gap := native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: 50, Since: 123}
	body, err := gap.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"reason":"list_chain_broken","last_lost_log_seq":"50","since":123}` {
		t.Fatalf("gap number field = %s", body)
	}
	for _, raw := range []string{
		`{"reason":"list_chain_broken","last_lost_log_seq":"50","since":"123"}`,
		`{"reason":"list_chain_broken","last_lost_log_seq":"50"}`,
		`{"reason":"list_chain_broken","last_lost_log_seq":50,"since":123}`,
		`{"reason":"subagent_mail_before_list","last_lost_log_seq":"50","since":123}`,
	} {
		if _, err := native.DecodeFanoutGap([]byte(raw)); err == nil {
			t.Fatalf("gap codec accepted an invalid numeric or source field: %s", raw)
		}
	}
	for _, number := range []uint64{0, 50} {
		header := native.CopyHeader{MailboxID: "mailbox", LogID: "log", Change: 2, MessageID: strings.Repeat("a", 64), Kind: KindGap}
		lines, err := header.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := native.ParseCopyHeader(lines); err != nil || got != header {
			t.Fatalf("gap headers at lost number %d: %+v, %v", number, got, err)
		}
		for _, field := range []string{native.HeaderChange, native.HeaderLogID} {
			values := lines[field]
			delete(lines, field)
			if _, err := native.ParseCopyHeader(lines); err == nil {
				t.Fatalf("gap at lost number %d accepted missing %s", number, field)
			}
			lines[field] = []string{"bad value"}
			if _, err := native.ParseCopyHeader(lines); err == nil {
				t.Fatalf("gap at lost number %d accepted malformed %s", number, field)
			}
			lines[field] = values
		}
		gap.LastLostLogSeq = number
		encoded, err := gap.Encode()
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["last_lost_log_seq"]; present != (number != 0) {
			t.Fatalf("gap lost number presence = %t for %d", present, number)
		}
	}
}
