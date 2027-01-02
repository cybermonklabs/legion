package frameprojects

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

func only(project string) Reader {
	return Reader{Sees: func(asked string) bool { return asked == project }}
}

func TestACutLeavesTheTextForTheNextReader(t *testing.T) {
	t.Parallel()
	event := issueEvent("issue.updated", `"issue_key":"ACME-1",`, `{"blocked_by":["PRIV-2","ACME-3"]}`)
	data := stored(t, lane, "dispatch", event)
	twice := append(bytes.TrimSuffix(bytes.Clone(data), []byte("}")), `,"x":1,"X":2}`...)

	failing := Read(twice)
	for try := range 2 {
		if shown, err := failing.Cut(only("ACME")); !errors.Is(err, roleframe.ErrAmbiguousKey) || shown != nil {
			t.Errorf("try %d of a cut that fails: %s, %v, want no text and an ambiguous key", try+1, shown, err)
		}
	}

	text := Read(data)
	for try := range 2 {
		shown, err := text.Cut(only("ACME"))
		if err != nil || bytes.Contains(shown, []byte("PRIV-2")) || !bytes.Contains(shown, []byte("ACME-3")) {
			t.Errorf("cut %d for a reader without PRIV: %s, %v", try+1, shown, err)
		}
	}
	if shown, err := text.Cut(Reader{Sees: func(string) bool { return true }}); err != nil || !bytes.Equal(shown, data) {
		t.Errorf("a reader of every project gets %s, %v, want the text itself", shown, err)
	}
	quoted := stored(t, lane, "agent", event)
	if shown, err := Read(quoted).Cut(only("ACME")); err != nil || !bytes.Equal(shown, quoted) {
		t.Errorf("an agent's message that quotes an event is shown as %s, %v, want the text itself", shown, err)
	}
	if shown, err := Read(stored(t, lane, "dispatch", "no event")).Cut(only("ACME")); !errors.Is(err, ErrDispatchProjectUnread) || shown != nil {
		t.Errorf("a Dispatch message of no known project is shown as %s, %v, want an error", shown, err)
	}
}

func TestOnlyADispatchEventLosesTheListenersFields(t *testing.T) {
	t.Parallel()
	for _, event := range []struct{ kind, stored, shown string }{
		{"role.undelivered", `{"event_id":7,"event_projects":["PRIV"],"role":"reviewer"}`, `{"event_id":7,"role":"reviewer"}`},
		{"comment.created", `{"body":"See it.","references_changed":[{"kind":"ask","id":"a","project":"ACME"}],"project_key":"ACME"}`,
			`{"body":"See it.","references_changed":[{"kind":"ask","id":"a"}],"project_key":"ACME"}`},
		{"comment.created", `{"body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2"}]}`,
			`{"body":"See it.","references_changed":[{"kind":"issue","id":"ACME-2"}]}`},
	} {
		whole := issueEvent(event.kind, `"issue_key":"ACME-1",`, event.stored)
		want := stored(t, lane, "dispatch", issueEvent(event.kind, `"issue_key":"ACME-1",`, event.shown))
		if shown, _, err := WithoutListenerFields(stored(t, lane, "dispatch", whole)); err != nil || !bytes.Equal(shown, want) {
			t.Errorf("a %s is shown as %s, %v, want %s", event.kind, shown, err, want)
		}
		quoted := stored(t, lane, "agent", whole)
		if shown, _, err := WithoutListenerFields(quoted); err != nil || !bytes.Equal(shown, quoted) {
			t.Errorf("an agent's message that quotes a %s is shown as %s, %v, want the text itself", event.kind, shown, err)
		}
	}
}

func TestNoReaderIsShownWhichProjectsProtectAnEvent(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name string
		with func(fields string) string
	}{
		{"an event", func(fields string) string { return issueEvent("comment.created", fields, `{"body":"See it."}`) }},
		{"an event beside its delivery", directMessage},
	} {
		of := func(source, member string) []byte {
			return stored(t, lane, source, form.with(`"issue_key":"ACME-1",`+member))
		}
		for list, unread := range map[string]error{
			`["HIDE","PRIV"]`: nil, `[]`: nil, `["login:CORE"]`: nil, `["login:"]`: nil, `["HIDE","login:CORE,OPEN"]`: nil,
			`null`: ErrProtectedProjectsUnread, `"PRIV"`: ErrProtectedProjectsUnread, `["PRIV","priv"]`: ErrProtectedProjectsUnread, `{"projects":["PRIV"]}`: ErrProtectedProjectsUnread,
			`["login:core"]`: ErrProtectedProjectsUnread, `["login:CORE","login:OPEN"]`: ErrProtectedProjectsUnread,
		} {
			member := `"protected_projects":` + list + `,`
			want := of("dispatch", "")
			if unread != nil {
				want = nil
			}
			if shown, _, err := WithoutListenerFields(of("dispatch", member)); !errors.Is(err, unread) || !bytes.Equal(shown, want) {
				t.Errorf("%s with the list %s is shown as %s, %v, want %s, %v", form.name, list, shown, err, want, unread)
			}
			if shown, _, err := WithoutListenerFields(of("agent", member)); err != nil || !bytes.Equal(shown, of("agent", member)) {
				t.Errorf("an agent's message that quotes %s with the list %s is shown as %s, %v, want the text itself", form.name, list, shown, err)
			}
		}
	}
}

func TestNoShapeOfAFieldStopsTheCutOrTakesAServersFieldThrough(t *testing.T) {
	t.Parallel()
	const agent = `{"kind":"session","id":"ses_secret","project":"PRIV"}`
	shapes := []string{
		`null`, `7`, `true`, `"PRIV-1"`, `""`, `[]`, `{}`, `[null]`, `[null,{}]`, `[7]`, `["PRIV-1"]`, `[[]]`, `[[null,` + agent + `]]`, `[` + agent + `,[null,null,` + agent + `]]`,
		`{"project":"PRIV"}`, `[{"project":"PRIV"}]`, `[null,{"kind":"issue","id":"PRIV-1","project":"PRIV"}]`, `[{"kind":null,"id":7,"project":{}}]`, agent,
		`{"authors":[[null,` + agent + `]],"versions":[null,7,{"authors":` + agent + `}]}`, `{"node":7,"text":null}`, `{"PRIV":` + agent + `}`,
	}
	members := []string{
		"references_changed", "references_changed_truncated", "references_changed_truncated_kinds", "references_changed_truncated_projects", "result_sources", "event_projects",
		"results", "roles", "ask_sessions", "session_id", "session", "previous_session", "holders", "previous_holders", "approval_followers", "deliveries", "mentions",
		"suppressed_route", "suppressed_route_session_id", "error", "authors", "author", "artifact", "version", "reply_block", "reply_block_projects", "body", "tasks",
		"parent_issue_key", "parent", "ancestors", "blocked_by", "needs", "cause", "forced",
	}
	kinds := []string{
		"issue.updated", "issue.role_holders_changed", "comment.created", "comment.delivery", "message.created", "message.accepted", "ask.opened", "ask.follower_added",
		"artifact.created", "artifact.approved", "artifact.version", "plan.recorded", "step.recorded", "project.controller_changed", "check.state_changed", "role.undelivered",
		"subscription.removed", "references.published",
	}
	for _, kind := range kinds {
		for _, member := range members {
			for _, shape := range shapes {
				data := stored(t, lane, "dispatch", issueEvent(kind, `"id":7,"issue_key":"ACME-1",`, `{"`+member+`":`+shape+`,"result_sources":[{"project":"PRIV"}]}`))
				if member == "result_sources" {
					data = stored(t, lane, "dispatch", issueEvent(kind, `"id":7,"issue_key":"ACME-1",`, `{"`+member+`":`+shape+`}`))
				}
				whole, _, wholeErr := WithoutListenerFields(data)
				cut, cutErr := Read(data).Cut(Reader{Session: "ses_v", Sees: func(project string) bool { return project == "ACME" }})
				if cutErr == nil {
					cut, _, cutErr = WithoutListenerFields(cut)
				}
				for step, got := range map[string]struct {
					shown []byte
					err   error
				}{"the last step alone": {whole, wholeErr}, "both steps": {cut, cutErr}} {
					if _, failed := errors.AsType[*Failure](got.err); failed {
						t.Errorf("%s of a %s whose %s is %s: %v", step, kind, member, shape, got.err)
					}
					if got.err != nil {
						continue
					}
					var payload map[string]json.RawMessage
					if err := json.Unmarshal(Read(got.shown).Event["payload"], &payload); err != nil {
						t.Fatal(err)
					}
					for name := range payload {
						if slices.Contains(append(contracts.ListenerFields(), contracts.StoredOnlyFields()...), name) {
							t.Errorf("%s of a %s whose %s is %s: the session gets %s", step, kind, member, shape, name)
						}
					}
					if bytes.Contains(payload["references_changed"], []byte(`"project"`)) {
						t.Errorf("%s of a %s whose %s is %s: the session gets the project of an item: %s", step, kind, member, shape, payload["references_changed"])
					}
				}
			}
		}
	}
}

func TestAPanicOfTheCutNamesItsEventAndShowsNothing(t *testing.T) {
	t.Parallel()
	for _, event := range []struct{ kind, id, wantID, wantKind string }{
		{"issue.updated", "7", "7", "issue.updated"},
		{"issue.updated", "7316529480137.25", "not-a-number", "issue.updated"},
		{"issue.updated", `"41"`, "not-a-number", "issue.updated"},
		{"issue.updated", "null", "not-a-number", "issue.updated"},
		{"issue.reworded", "7", "7", "not-a-known-type"},
	} {
		data := stored(t, lane, "dispatch", issueEvent(event.kind, `"id":`+event.id+`,"issue_key":"ACME-1",`, `{"blocked_by":["PRIV-2"]}`))
		shown, err := Read(data).Cut(Reader{Sees: func(string) bool { panic("no answer") }})
		failure, failed := errors.AsType[*Failure](err)
		if !failed || shown != nil || failure.EventID != event.wantID || failure.Kind != event.wantKind || len(failure.Stack) == 0 {
			t.Errorf("the cut of the event %s, %s, gives %s and %#v, want no text and the failure of the event %s, %s", event.id, event.kind, shown, err, event.wantID, event.wantKind)
		}
	}
}

func TestACutShowsWhatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	const (
		issue    = `"issue_key":"ACME-1",`
		reply    = `"reply_block":{"node":"comment/1","block_id":"b2","removed":false,"text":"PRIV-2 waits","quote":"PRIV-2 waits"}`
		repaired = `"author":{"kind":"system","id":"parent-status-rule"},"body":"Dispatch's parent status rule (R24): PRIV-2 is done"`
		delivery = `"delivery":{"attempt":1,"mode":"steer","comment_id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","target":"session:ses_v"}`
	)
	updated := func(owner, payload string) []byte {
		return stored(t, lane, "dispatch", issueEvent("comment.updated", owner, "{"+payload+"}"))
	}
	beside := func(field string, data []byte) []byte {
		return bytes.Replace(data, []byte(`"source":`), []byte(field+`,"source":`), 1)
	}
	for _, row := range []struct {
		name             string
		data             []byte
		seesUnknownReply func() bool
		part, summary    string
		err              error
	}{
		{"a source that stands twice", beside(`"source":"agent"`, updated(issue, reply)), nil, "", "", roleframe.ErrAmbiguousKey},
		{"a doubled key in the event's payload", updated(issue, `"body":"look","Body":"PRIV-2 waits"`), nil, "", "", roleframe.ErrAmbiguousKey},
		{"a quoted reply that cannot be read", updated(issue, `"reply_block":"PRIV-2 waits"`), nil, "", "", ErrDispatchProjectUnread},
		{"a quoted reply of an unknown project", updated(issue, reply), nil,
			`"reply_block":{"node":"comment/1","block_id":"b2","removed":false,"text":""}`, "", nil},
		{"a quoted reply of an unknown project, for a reader who may see it", updated(issue, reply), func() bool { return true }, reply, "", nil},
		{"the summary of an issue's comment", beside(`"payload_summary":"ACME-1 comment updated: PRIV-2 is done"`, updated(issue, repaired)), nil,
			`"body":"Dispatch changed this issue because of an issue."`, "ACME-1 comment updated: Dispatch changed this issue because of an issue.", nil},
		{"the summary of a document's comment", beside(`"payload_summary":"ACME/spec comment updated: PRIV-2 is done"`, updated(`"issue_key":null,"project":"ACME",`, `"artifact_slug":"spec",`+repaired)), nil,
			`"body":"Dispatch changed this issue because of an issue."`, "ACME/spec comment updated: Dispatch changed this issue because of an issue.", nil},
		{"the delivery beside a cut event", stored(t, lane, "dispatch", `{"event":`+issueEvent("comment.created", issue,
			`{"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":"ACME-1","artifact_id":null,"artifact_name":"","reply_to":null,"ask_id":null,"author":{"kind":"user","id":"alice"},`+
				`"body":"look","created_at":"2026-11-23T20:00:00Z","mentions":[],"deliveries":[],`+reply+`}`)+`,`+delivery+`}`), nil,
			`,` + delivery + `}`, "", nil},
	} {
		shown, err := Read(row.data).Cut(Reader{Sees: only("ACME").Sees, SeesUnknownQuote: row.seesUnknownReply})
		var got struct {
			Payload string `json:"payload"`
			Summary string `json:"payload_summary"`
		}
		if shown != nil && json.Unmarshal(shown, &got) != nil {
			t.Errorf("%s: %s is no message", row.name, shown)
		}
		if (shown == nil) != (row.err != nil) || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
			t.Errorf("%s: %s, %v, want %v", row.name, shown, err, row.err)
		}
		if !strings.Contains(got.Payload, row.part) || got.Summary != row.summary || bytes.Contains(shown, []byte("PRIV-2")) != strings.Contains(row.part, "PRIV-2") {
			t.Errorf("%s: %s, want %s in the payload and the summary %q", row.name, shown, row.part, row.summary)
		}
	}
}

func TestAPlanCutKeepsMemberOrderOfVisibleNeeds(t *testing.T) {
	t.Parallel()
	const visibleNeed = `{"issue":"ACME-2","reference":"dispatch://ACME-2"}`
	const hiddenNeed = `{"reference":"dispatch://PRIV-3","issue":"PRIV-3"}`
	const visibleInput = `{"revision":"visible","issue":"ACME-2"}`
	const hiddenInput = `{"issue":"PRIV-3","revision":"hidden"}`
	const visibleRef = `"dispatch:\/\/ACME-2"`
	const lists = `"needs":[` + visibleRef + `],"qualified_needs":[` + visibleNeed + `],"dependency_inputs":[` + visibleInput + `]`
	const untouched = `{"id":"untouched","child_issue":"ACME-2",` + lists + `}`
	const mixed = `{"id":"mixed","needs":["dispatch://PRIV-3",` + visibleRef + `],"qualified_needs":[` + hiddenNeed + `,` + visibleNeed +
		`],"dependency_inputs":[` + hiddenInput + `,` + visibleInput + `]}`
	event := issueEvent("plan.recorded", `"project":"ACME","issue_key":"ACME-1",`, `{"tasks":[`+mixed+`,`+untouched+`]}`)
	data := stored(t, lane, "dispatch", event)
	shown, err := Read(data).Cut(only("ACME"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"tasks":[{"id":"mixed",` + lists + `},` + untouched + `]}`
	if got := Read(shown).Event["payload"]; string(got) != want {
		t.Fatalf("the frame payload is %s, want %s", got, want)
	}
	if all, err := Read(data).Cut(Reader{Sees: func(string) bool { return true }}); err != nil || !bytes.Equal(all, data) {
		t.Fatalf("a reader of every project gets %s, %v, want the original frame", all, err)
	}
}

func TestACutKeepsOnlyTheReadersSettledMentionKey(t *testing.T) {
	t.Parallel()
	const reader, other = "ses_reader", "ses_other"
	for _, payload := range []string{`{"title":"unchanged"}`, `{"parent":"PRIV-1"}`} {
		event := issueEvent("issue.updated", `"project":"ACME","issue_key":"ACME-1",`, payload)
		item := contracts.Envelope{
			Source: "dispatch", Topic: lane, Payload: event, DedupeKey: "dispatch-41",
			MentionDedupeKeys: map[string]string{
				reader: contracts.AgentSendDedupeKey(reader, "comment:role:reviewer:steer"),
				other:  contracts.AgentSendDedupeKey(other, "comment:role:tester:steer"),
			},
		}
		item.DedupeKey = contracts.RoleForwardDedupeKey(item, reader)
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		shown := data
		for range 2 {
			shown, err = Read(shown).Cut(Reader{Session: reader, Sees: func(project string) bool { return project == "ACME" }})
			if err != nil {
				t.Fatal(err)
			}
			var got contracts.Envelope
			if err := json.Unmarshal(shown, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.MentionDedupeKeys) != 1 || got.MentionDedupeKeys[reader] != "agent.ses_reader.comment:role:reviewer:steer" ||
				got.DedupeKey != "agent.ses_reader.comment:role:reviewer:steer" || bytes.Contains(shown, []byte(other)) {
				t.Fatalf("the reader received another session's routing metadata: %s", shown)
			}
		}
		if public, err := Read(data).Cut(Reader{Session: reader, Sees: func(string) bool { return true }, SeesUnplaced: func() bool { return true }}); err != nil || !bytes.Equal(public, data) {
			t.Fatalf("the public frame changed: %v: %s", err, public)
		}
	}
}

func TestACutAsksForMentionKeysOnlyWhereAnotherSessionHasOne(t *testing.T) {
	t.Parallel()
	const own, another = `"ses_reader":"agent.ses_reader.k"`, `"ses_other":"agent.ses_other.k"`
	event := issueEvent("issue.updated", `"project":"ACME","issue_key":"ACME-1",`, `{"title":"unchanged"}`)
	plain := stored(t, lane, "dispatch", event)
	with := func(keys string) []byte {
		return append(bytes.TrimSuffix(bytes.Clone(plain), []byte("}")), `,"mention_dedupe_keys":`+keys+`}`...)
	}
	for _, row := range []struct {
		name        string
		data, shown []byte
		asked       int
		fails       bool
	}{
		{"no keys", plain, plain, 0, false},
		{"null", with(`null`), with(`null`), 0, false},
		{"an empty list", with(`{}`), with(`{}`), 0, false},
		{"the reader's own", with(`{` + own + `}`), with(`{` + own + `}`), 0, false},
		{"another's", with(`{` + another + `}`), plain, 1, false},
		{"both", with(`{` + own + `,` + another + `}`), with(`{` + own + `}`), 1, false},
		{"a shape that nobody writes", with(`[]`), nil, 1, true},
	} {
		for _, public := range []bool{false, true} {
			asked := 0
			shown, err := Read(row.data).Cut(Reader{Session: "ses_reader", Sees: func(string) bool { return true }, SeesUnplaced: func() bool {
				asked++
				return public
			}})
			want, fails := row.shown, row.fails
			if public {
				want, fails = row.data, false
			}
			if (err != nil) != fails || !bytes.Equal(shown, want) || asked != row.asked {
				t.Errorf("%s, to a reader who sees every session %t: %s, %v after %d questions, want %s after %d, an error %t",
					row.name, public, shown, err, asked, want, row.asked, fails)
			}
		}
	}
}

func TestACutHidesHistoricalSuppressedAuthors(t *testing.T) {
	t.Parallel()
	event := issueEvent("comment.created", `"project":"ACME","issue_key":"ACME-1",`,
		`{"id":"4e52e310-39c8-410b-b83d-ba9aa9d8755a","body":"@reviewer","mentions":[{"target":"role:reviewer","delivery":"steer","session_id":"ses_other"}],"suppressed_authors":["ses_other","ses_reader"]}`)
	data := stored(t, lane, "dispatch", event)
	reader := Reader{Session: "ses_reader", Sees: func(project string) bool { return project == "ACME" }}
	shown := data
	for range 2 {
		var err error
		shown, err = Read(shown).Cut(reader)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(shown, []byte("ses_other")) || !bytes.Contains(Read(shown).Event["payload"], []byte(`"suppressed_authors":["ses_reader"]`)) {
			t.Fatalf("the old comment names another resolved recipient: %s", shown)
		}
	}
	if public, err := Read(data).Cut(Reader{Sees: func(string) bool { return true }, SeesUnplaced: func() bool { return true }}); err != nil || !bytes.Equal(public, data) {
		t.Fatalf("the public historical frame changed: %v: %s", err, public)
	}
}

func TestADeliveryToARoleOfAHiddenProjectReadsAsKept(t *testing.T) {
	t.Parallel()
	const (
		became = `,"attempt":2,"state":"failed","session_id":"ses_v","title":"Builds PRIV-2","duplicate":true,"envelope_id":"env-7","error":"PRIV-2 has ended","resolve_error":"no holder","reply_id":"c9","accepted_at":"2026-12-31T20:00:00Z","accepted_as":"steer","first_tried_at":"2026-12-31T19:00:00Z","stopped_at":"2026-12-31T20:00:00Z","withdrawn_at":"2026-12-31T20:00:00Z","of_a_later_build":"ses_v"}`
		kept   = `,"attempt":2,"state":"queued","session_id":null,"duplicate":false,"envelope_id":null,"error":null,"resolve_error":null,"reply_id":null}`
		own    = `,"attempt":2,"state":"sent","session_id":"ses_reader","envelope_id":"env-7","reply_id":"c9"}`

		waiting = `{"message_id":"m1","attempt":1,"state":"queued","session_id":"","envelope_id":null,"error":null}`
		hidden  = `{"comment_id":"c1","target":"role:legion-priv-tester"`
		seen    = `{"comment_id":"c1","target":"role:legion-acme-tester"`

		holder   = `,"delivery":"steer","session_id":"ses_v"}`
		nobody   = `,"delivery":"steer","session_id":null}`
		ofHidden = `{"target":"role:legion-priv-tester"`
		ofOthers = `{"target":"role:legion-acme-tester"` + holder + `,{"target":"session:ses_v"` + holder
	)
	const (
		ofAnother      = `{"target":"session:ses_others","attempt":1,`
		failed         = `"state":"failed","session_id":"ses_others","envelope_id":"env-7","title":"Another","error":"no live session","resolve_error":"no live session","first_tried_at":"now","stopped_at":"now"}`
		failedToNobody = `"state":"failed","session_id":null,"envelope_id":null,"title":"","error":"` + contracts.HiddenDeliveryCause + `","resolve_error":null,"stopped_at":"now"}`
		sent           = `"state":"sent","session_id":"ses_others","envelope_id":"env-7","title":"","error":null}`
	)
	reads := func(target, session, _ string) bool {
		return !strings.Contains(target, "-priv-") || session == "ses_reader"
	}
	owns := func(session string) bool { return session != "ses_others" }
	for _, row := range []struct {
		name, kind, target, member, entries, want string
		changed                                   bool
	}{
		{"a comment's mentions", "comment.created", "", "deliveries", hidden + became + "," + seen + became, hidden + kept + "," + seen + became, true},
		{"a mention that reached the reader", "comment.created", "", "deliveries", hidden + own, hidden + own, false},
		{"a message that reached a session", "message.created", "role:legion-priv-tester", "deliveries", `{"message_id":"m1","attempt":1,"state":"sent","session_id":"ses_v","envelope_id":"env-7","error":null}`, waiting, true},
		{"a message that nobody took", "message.created", "role:legion-priv-tester", "deliveries", `{"message_id":"m1","attempt":1,"state":"failed","session_id":"","envelope_id":null,"error":"no holder"}`, waiting, true},
		{"a message that waits", "message.created", "role:legion-priv-tester", "deliveries", waiting, waiting, false},
		{"the session that a mentioned role was resolved to", "comment.created", "", "mentions", ofHidden + holder + "," + ofOthers, ofHidden + nobody + "," + ofOthers, true},
		{"a mentioned role that was not resolved", "comment.created", "", "mentions", ofHidden + nobody, ofHidden + nobody, false},
		{"a mention that failed for somebody else's agent", "comment.created", "", "deliveries", ofAnother + failed, ofAnother + failedToNobody, true},
		{"a mention that reached somebody else's agent", "comment.created", "", "deliveries", ofAnother + sent, ofAnother + sent, false},
	} {
		payload := map[string]json.RawMessage{"target": json.RawMessage(strconv.Quote(row.target)), row.member: json.RawMessage("[" + row.entries + "]")}
		changed, err := HideSessions(row.kind, payload, only("ACME").Sees, func(string) bool { return true }, owns, true, reads)
		if err != nil || changed != row.changed || string(payload[row.member]) != "["+row.want+"]" {
			t.Errorf("%s: changed %t, %v, and the %s are\n%s\nwant %t and\n[%s]", row.name, changed, err, row.member, payload[row.member], row.changed, row.want)
		}
	}
}

func TestARefusalOfARoleByAHiddenSessionReadsAsOfARoleThatNobodyHolds(t *testing.T) {
	t.Parallel()
	const (
		role     = `"target":"role:reviewer","attempt":1,"delivery":"steer",`
		unheld   = `"no holder for role reviewer"`
		refusal  = `"session ses_v (Builds PRIV-2) does not advertise steer"`
		lapse    = `"role reviewer holder ses_v lapsed; claim retained (last seen 42)"`
		attempt  = `{"comment_id":"c1",` + role + `"envelope_id":null,"state":"failed",`
		kept     = `{"comment_id":"c1",` + role + `"envelope_id":null,"state":"queued","session_id":null,"error":null,"resolve_error":null}`
		receipt  = `{"comment_id":"c1","ask_id":null,` + role + `"reply_id":null,"state":"failed",`
		keptRow  = `{"comment_id":"c1","ask_id":null,` + role + `"reply_id":null,"state":"queued","session_id":null}`
		message  = `{"message_id":"m1",` + role + `"state":"failed",`
		keptPost = `{"message_id":"m1",` + role + `"state":"queued","session_id":"","title":""}`
	)
	nobody, holder := `"session_id":null,`, `"session_id":"ses_v",`
	failedFor := func(reason string) string { return `"error":` + reason + `,"resolve_error":` + reason + `}` }
	type row struct{ name, kind, payload, kept, refused string }
	var rows []row
	for what, reason := range map[string]string{"a mode that it does not take": refusal, "a lapsed hold": lapse} {
		for named, session := range map[string]string{"names nobody": nobody, "names the session": holder} {
			name := what + ", " + named + ": "
			ofMessage := strings.Replace(session, "null", `""`, 1)
			rows = append(rows,
				row{name + "a comment with its attempt", "comment.created", `{"deliveries":[` + attempt + session + failedFor(reason) + `]}`,
					`{"deliveries":[` + kept + `]}`, `{"deliveries":[` + attempt + nobody + failedFor(unheld) + `]}`},
				row{name + "the receipt of a comment", "comment.delivery", receipt + session + `"error":` + reason + `}`,
					keptRow, receipt + nobody + `"error":` + unheld + `}`},
				row{name + "the receipt of a message", "message.delivery", message + ofMessage + `"title":"","error":` + reason + `}`,
					keptPost, message + `"session_id":"","title":"","error":` + unheld + `}`},
			)
		}
	}
	for _, row := range rows {
		for _, reads := range []struct {
			name         string
			hidden, kept bool
			want         string
		}{
			{"out of sight, where the role service serves the roles", true, true, row.kept},
			{"out of sight, where the listener does", true, false, row.refused},
			{"in sight", false, false, row.payload},
		} {
			var payload, wanted map[string]json.RawMessage
			if err := errors.Join(json.Unmarshal([]byte(row.payload), &payload), json.Unmarshal([]byte(reads.want), &wanted)); err != nil {
				t.Fatal(err)
			}
			_, err := HideSessions(row.kind, payload, only("ACME").Sees, func(string) bool { return !reads.hidden }, func(string) bool { return true }, reads.kept,
				func(string, string, string) bool { return true })
			got, _ := json.Marshal(payload)
			if expected, _ := json.Marshal(wanted); err != nil || !jsonEqual(t, got, expected) {
				t.Errorf("%s, the holder %s: %v\n%s\nwant\n%s", row.name, reads.name, err, got, expected)
			}
		}
	}
}

func jsonEqual(t *testing.T, left, right []byte) bool {
	t.Helper()
	var one, other any
	if err := errors.Join(json.Unmarshal(left, &one), json.Unmarshal(right, &other)); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(one, other)
}
