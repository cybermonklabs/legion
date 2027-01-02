//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestAWriterReadsItsRefusedSendToALegionRoleAsFailed has an outsider mention in a comment, and write a message to, the reviewer of
// HIDDEN-1, a Legion role of the private project that the outsider does not see, which a hidden agent holds; the reviewer of
// NOSUCH-1, a role of a project that nobody made and nobody holds; and a role of the post's own issue whose project part names a
// project that nobody made and whose name is none of Legion's six, which no daemon recorded. Dispatch refuses the first before it asks
// who holds the role, and refuses the other two, which are no Legion role it holds, once the listener answers that nobody holds
// them. After all three are settled, the outsider and an agent of the outsider read each attempt as failed with the listener's
// no-holder text, and not as kept for the role: in the answer to the write sent again under its key, in each read of the two posts,
// and in the failed mention of the comment's node in the issue's conversation tree. The three roles read alike, byte for byte but for
// names, ids and times, in each of those answers. Control: a restricted member, another person who reads neither the private project
// nor a project that nobody made, reads each attempt as kept for the role, with no reason, and no failed mention in the tree.
func TestAWriterReadsItsRefusedSendToALegionRoleAsFailed(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	const hiddenRole, noneRole = "legion-hidden-hidden-1-reviewer", "legion-nosuch-nosuch-1-reviewer"
	w.roles.Hold(hiddenRole, agentOfHidden)
	writer, writersAgent := personReader(t, apitest.SightOutsider), sessionReader(t, w.SightFixture, uuid.NewString(), w.Seen.Key)
	other := personReader(t, apitest.SightRestricted)
	unnamed := func(session any) bool { return session == nil || session == "" }

	type sent struct {
		issue, comment, message, role string
		recipients                    map[string]model.WriteRecipients
	}
	send := func(roleOf func(key string) string) sent {
		t.Helper()
		key := apitest.CreatedIssue(t, "file an issue of its own", w.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": w.Seen.Key, "title": "Who takes this?", "force": true})).Key
		role := roleOf(key)
		onIssue := "/api/v1/issues/" + key
		mention := map[string]any{"body": "A word to who holds it.", "mentions": []map[string]any{{"target": "role:" + role}}, "delivery": "btw"}
		note := map[string]any{"body": "A word to who holds it.", "target": "role:" + role, "delivery": "btw"}
		ofMention, ofNote := uuid.NewString(), uuid.NewString()
		write := func(what, path, requestKey string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, path, body, apitest.SightOutsider, requestKey)
			apitest.RequireTaken(t, what+" to "+role, response, http.StatusCreated)
			return response
		}
		id := func(response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
		}
		posted := sent{issue: key, role: role}
		posted.comment = id(write("a comment", onIssue+"/comments", ofMention, mention))
		posted.message = id(write("a message", onIssue+"/messages", ofNote, note))
		testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, posted.comment, posted.message)
		apitest.SeedExec(t, w.Rig.Database, "place the comment in the issue's conversation", `insert into graph_tuples
			(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'part_of', $3, $4, statement_timestamp(), $5::jsonb, 0, true)`,
			graphstore.KindComment, posted.comment, graphstore.KindIssue, key, `{"kind":"session","id":"conversation-agent"}`)
		testserver.SettleServed(t, w.Rig.Served)
		posted.recipients = map[string]model.WriteRecipients{
			"the comment sent again": recipientsOf(t, write("the comment again", onIssue+"/comments", ofMention, mention)),
			"the message sent again": recipientsOf(t, write("the message again", onIssue+"/messages", ofNote, note)),
		}
		return posted
	}
	reads := func(reader eventReader, posted sent) map[string]string {
		t.Helper()
		told := map[string]string{}
		for _, base := range []string{"/api/v1", "/api/v2"} {
			for name, path := range map[string]string{
				"the comment": "/comments/" + posted.comment, "the message": "/messages/" + posted.message,
				"the issue's comments": "/issues/" + posted.issue + "/comments", "the issue's messages": "/issues/" + posted.issue + "/messages",
			} {
				response := readEventList(t, w.SightFixture, base+path, reader)
				apitest.RequireTaken(t, "GET "+base+path+" as "+reader.name, response, http.StatusOK)
				told["GET "+base+" "+name] = response.Body.String()
			}
		}
		return told
	}
	tree := func(reader eventReader, posted sent) string {
		t.Helper()
		path := "/api/v2/issues/" + posted.issue + "/tree?view=conversation"
		response := readEventList(t, w.SightFixture, path, reader)
		apitest.RequireTaken(t, "GET "+path+" as "+reader.name, response, http.StatusOK)
		return response.Body.String()
	}

	roles := []struct {
		name string
		of   func(key string) string
	}{
		{"the role of the private project", func(string) string { return hiddenRole }},
		{"the role of a project that nobody made", func(string) string { return noneRole }},
		{"an unrecorded role of the post's own issue", func(key string) string { return "legion-nosuch-" + strings.ToLower(key) + "-unrecordedrole" }},
	}
	told := map[string]map[string]string{}
	for _, named := range roles {
		posted := send(named.of)
		role := posted.role
		target, refused := "role:"+role, listenerwire.NoRoleHolderError(role)
		for what, recipients := range posted.recipients {
			var attempts []model.WriteRecipientAttempt
			for _, item := range recipients.Items {
				if item.Kind == "role" && item.ID == role {
					attempts = append(attempts, item.Attempts...)
				}
			}
			if len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || attempts[0].Kept || attempts[0].SessionID != nil {
				t.Errorf("%s to %s names the role's attempts %s, want one failed, not kept, with no session", what, target, asJSON(t, recipients))
			}
		}
		for _, reader := range []eventReader{writer, writersAgent} {
			for what, body := range reads(reader, posted) {
				attempts := answeredRoleAttempts(t, body, target)
				failed := len(attempts) > 0
				for _, attempt := range attempts {
					failed = failed && attempt["state"] == model.DeliveryStateFailed && attempt["error"] == refused && unnamed(attempt["session_id"])
				}
				if !failed {
					t.Errorf("%s as %s holds the attempts %v to %s, want each failed with %q and no session", what, reader.name, attempts, target, refused)
				}
			}
		}
		for what, body := range reads(other, posted) {
			attempts := answeredRoleAttempts(t, body, target)
			kept := len(attempts) > 0
			for _, attempt := range attempts {
				kept = kept && attempt["state"] == model.DeliveryStateQueued && attempt["error"] == nil && attempt["resolve_error"] == nil
			}
			if !kept || strings.Contains(body, refused) {
				t.Errorf("%s as %s holds the attempts %v to %s, want each kept for the role with no reason", what, other.name, attempts, target)
			}
		}
		ownTree, othersTree := tree(writer, posted), tree(other, posted)
		if !strings.Contains(ownTree, posted.comment) || !strings.Contains(othersTree, posted.comment) {
			t.Errorf("the conversation tree of %s lists the comment to %s to its writer: %t, and to %s: %t; want it to both",
				posted.issue, target, strings.Contains(ownTree, posted.comment), other.name, strings.Contains(othersTree, posted.comment))
		}
		if !strings.Contains(ownTree, refused) || strings.Contains(othersTree, refused) {
			t.Errorf("the conversation tree of %s names the failed mention of %s to its writer: %t, and to %s: %t; want it to the writer alone",
				posted.issue, target, strings.Contains(ownTree, refused), other.name, strings.Contains(othersTree, refused))
		}

		names := strings.NewReplacer(role, "the-role", posted.issue, "the-issue")
		alike := func(text string) string {
			return ownNumber.ReplaceAllString(ownOfEachAnswer.ReplaceAllString(rowID.ReplaceAllString(names.Replace(text), "an-id"), "..."), "a-number")
		}
		told[named.name] = map[string]string{"GET the conversation tree": alike(ownTree)}
		for what, body := range reads(writer, posted) {
			told[named.name][what] = alike(body)
		}
		for what, recipients := range posted.recipients {
			told[named.name][what] = alike(asJSON(t, recipients))
		}
	}
	for _, named := range []string{roles[0].name, roles[2].name} {
		for what, got := range told[named] {
			if want := told[roles[1].name][what]; got != want {
				t.Errorf("the outsider reads %s to %s as\n%s\nwant what it reads to %s:\n%s", what, named, got, roles[1].name, want)
			}
		}
	}
}

// TestAWriterReadsItsSendToAnAcceptedAliasOfALegionRoleAsSent has an outsider, who reads SEEN, mention in a comment, and write a
// message to, the reviewer of an issue of SEEN spelt with e2elegion, a project part that names no project Dispatch holds. SEEN names
// no Legion daemon, so Dispatch checks no project part of its roles and takes the spelling for a role of SEEN's. An agent of SEEN
// holds the role, and each attempt is sent to it. The outsider reads each attempt sent to that agent, in each read of the two posts
// and in the answer to each write sent again under its key, and reads each receipt of what became of a delivery in the event
// history as the store holds it, in the event log, in the issue's event lists and on an open socket (requireRoleEventsRead).
// Controls, from the same outsider on the same issue, with the same agent holding each role: the role spelt with SEEN's key reads
// sent, and a role of the same alias whose name is none of Legion's six and which no daemon recorded, which Dispatch does not take
// for a role of SEEN's, reads kept for the role, though it was sent too, with no receipt of it in the log or on the socket and a row
// that tells nothing in its place in the issue's lists.
func TestAWriterReadsItsSendToAnAcceptedAliasOfALegionRoleAsSent(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	server := httptest.NewServer(w.Rig.Handler)
	testcleanup.Add(t, server.Close)
	writer := personReader(t, apitest.SightOutsider)
	unnamed := func(session any) bool { return session == nil || session == "" }
	key := apitest.CreatedIssue(t, "file an issue of its own", w.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": w.Seen.Key, "title": "Who takes this?", "force": true})).Key
	onIssue, issuePart := "/api/v1/issues/"+key, strings.ToLower(key)
	for index, row := range []struct {
		name, role string
		shown      bool
	}{
		{"the role spelt with SEEN's key", "legion-" + strings.ToLower(w.Seen.Key) + "-" + issuePart + "-reviewer", true},
		{"a role of the alias that Dispatch does not take for SEEN's", "legion-e2elegion-" + issuePart + "-unrecordedrole", false},
		{"the role spelt with the alias", "legion-e2elegion-" + issuePart + "-reviewer", true},
	} {
		target := "role:" + row.role
		after := apitest.EventHead(t, w.Rig.Database)
		var seq int
		if err := w.Rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
			t.Fatalf("read the event sequence of %s: %v", key, err)
		}
		w.roles.Hold(row.role, agentOfSeen)
		mention := map[string]any{"body": "A word to who holds it.", "mentions": []map[string]any{{"target": target}}, "delivery": "btw"}
		note := map[string]any{"body": "A word to who holds it.", "target": target, "delivery": "btw"}
		ofMention, ofNote := uuid.NewString(), uuid.NewString()
		write := func(what, path, requestKey string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			response := apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, path, body, apitest.SightOutsider, requestKey)
			apitest.RequireTaken(t, what+" to "+row.role, response, http.StatusCreated)
			return response
		}
		id := func(response *httptest.ResponseRecorder) string {
			return apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
		}
		comment := id(write("a comment", onIssue+"/comments", ofMention, mention))
		message := id(write("a message", onIssue+"/messages", ofNote, note))
		testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, comment, message)
		testserver.SettleServed(t, w.Rig.Served)
		stored, mentioned := testserver.SettledMessageDelivery(t, w.Rig.Database, message, 1), testserver.SettledCommentDeliveries(t, w.Rig.Database, comment)
		if stored.State != model.DeliveryStateSent || stored.SessionID != agentOfSeen || len(mentioned) != 1 ||
			mentioned[0].State != model.DeliveryStateSent || mentioned[0].SessionID == nil || *mentioned[0].SessionID != agentOfSeen {
			t.Fatalf("control: %s: the message's attempt is %+v and the mention's %+v, want each sent to %s", row.name, stored, mentioned, agentOfSeen)
		}

		for _, base := range []string{"/api/v1", "/api/v2"} {
			for name, path := range map[string]string{"the comment": "/comments/" + comment, "the message": "/messages/" + message} {
				response := readEventList(t, w.SightFixture, base+path, writer)
				apitest.RequireTaken(t, "GET "+base+path+" as "+writer.name, response, http.StatusOK)
				attempts := answeredRoleAttempts(t, response.Body.String(), target)
				sent, kept := len(attempts) > 0, len(attempts) > 0
				for _, attempt := range attempts {
					sent = sent && attempt["state"] == model.DeliveryStateSent && attempt["session_id"] == agentOfSeen
					kept = kept && attempt["state"] == model.DeliveryStateQueued && unnamed(attempt["session_id"])
				}
				if row.shown && !sent || !row.shown && !kept {
					t.Errorf("%s: GET %s %s as %s holds the attempts %v, want each sent to %s: %t, or kept for the role: %t",
						row.name, base, name, writer.name, attempts, agentOfSeen, row.shown, !row.shown)
				}
			}
		}
		for what, recipients := range map[string]model.WriteRecipients{
			"the comment sent again": recipientsOf(t, write("the comment again", onIssue+"/comments", ofMention, mention)),
			"the message sent again": recipientsOf(t, write("the message again", onIssue+"/messages", ofNote, note)),
		} {
			var attempts []model.WriteRecipientAttempt
			for _, item := range recipients.Items {
				if item.Kind == "role" && item.ID == row.role {
					attempts = append(attempts, item.Attempts...)
				}
			}
			sent := len(attempts) == 1 && attempts[0].State == model.DeliveryStateSent && !attempts[0].Kept &&
				attempts[0].SessionID != nil && *attempts[0].SessionID == agentOfSeen
			kept := len(attempts) == 1 && attempts[0].State == model.DeliveryStateQueued && attempts[0].Kept && attempts[0].SessionID == nil
			if row.shown && !sent || !row.shown && !kept {
				t.Errorf("%s: %s names the role's attempts %s, want one sent to %s: %t, or kept for the role: %t",
					row.name, what, asJSON(t, recipients), agentOfSeen, row.shown, !row.shown)
			}
		}
		marker := []plantedEvent{{name: "an event after the posts to " + row.role, issue: key, kind: "issue.updated", seq: 9000 + index, payload: map[string]any{}}}
		plantEvents(t, w.SightFixture, marker)
		requireRoleEventsRead(t, w, server, writer, roleEventsRead{
			name: row.name, issue: key, target: target, after: after, seq: seq, marker: marker[0], shown: row.shown,
		})
	}
}

type roleEventsRead struct {
	name, issue, target string
	after               int64
	seq                 int
	marker              plantedEvent
	shown               bool
}

// requireRoleEventsRead requires of reader each event after read.after that tells what became of a delivery to read.target (a
// receipt), in the event log, in the issue's event lists (after its event sequence number read.seq, with and without the rows that
// tell nothing) and on an open socket through read.marker. Where read.shown, reader reads each receipt as the store holds it: of its
// type, for the target and the session that the store holds. Where not, it reads none in the log or on the socket, and a row that
// tells nothing in its place in the issue's list. It fails where the store holds no receipt of a delivery to the target, so it
// cannot pass on an empty set.
func requireRoleEventsRead(t *testing.T, w *recipientWorld, server *httptest.Server, reader eventReader, read roleEventsRead) {
	t.Helper()
	type storedReceipt struct{ kind, session string }
	rows, err := w.Rig.Database.Pool.Query(t.Context(), `
		select e.id, e.type, coalesce(e.payload->>'session_id', '') from events e
		where e.id > $1 and e.type = any($2::text[]) and e.payload->>'target' = $3`,
		read.after, contracts.DispatchReceiptEventTypes(), read.target)
	if err != nil {
		t.Fatalf("%s: read the stored receipts of the deliveries to %s: %v", read.name, read.target, err)
	}
	held := map[int64]storedReceipt{}
	for rows.Next() {
		var id int64
		var receipt storedReceipt
		if err := rows.Scan(&id, &receipt.kind, &receipt.session); err != nil {
			t.Fatalf("%s: scan a stored receipt of the deliveries to %s: %v", read.name, read.target, err)
		}
		held[id] = receipt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the stored receipts of the deliveries to %s: %v", read.name, read.target, err)
	}
	if len(held) == 0 {
		t.Fatalf("control: %s: the store holds no receipt of a delivery to %s, want some", read.name, read.target)
	}
	check := func(where string, given map[int64]string, withheld bool) {
		t.Helper()
		for id, stored := range held {
			row, present := given[id]
			var event struct {
				Type    string `json:"type"`
				Payload struct {
					Target  string  `json:"target"`
					Session *string `json:"session_id"`
				} `json:"payload"`
			}
			if present {
				if err := json.Unmarshal([]byte(row), &event); err != nil {
					t.Fatalf("%s: %s as %s gives event %d as %s: %v", read.name, where, reader.name, id, row, err)
				}
			}
			session := ""
			if event.Payload.Session != nil {
				session = *event.Payload.Session
			}
			switch {
			case read.shown && (!present || event.Type != stored.kind || event.Payload.Target != read.target || session != stored.session):
				t.Errorf("%s: %s as %s gives the %s %d as %q, want it whole", read.name, where, reader.name, stored.kind, id, row)
			case !read.shown && withheld && (!present || event.Type != contracts.DispatchWithheldEvent):
				t.Errorf("%s: %s as %s gives the %s %d as %q, want a row that tells nothing", read.name, where, reader.name, stored.kind, id, row)
			case !read.shown && !withheld && present:
				t.Errorf("%s: %s as %s gives the %s %d as %s, want none", read.name, where, reader.name, stored.kind, id, row)
			}
		}
	}
	for _, path := range []string{fmt.Sprintf("/api/v1/events/log?after=%d", read.after), fmt.Sprintf("/api/v2/events?after=%d", read.after)} {
		_, given := eventRows(t, w.SightFixture, path, reader)
		check("GET "+path, given, false)
	}
	for _, base := range []string{"/api/v1", "/api/v2"} {
		path := fmt.Sprintf("%s/issues/%s/events?after=%d", base, read.issue, read.seq)
		_, given := eventRows(t, w.SightFixture, path, reader)
		check("GET "+path, given, true)
		path += "&exclude_types=" + contracts.DispatchWithheldEvent
		_, given = eventRows(t, w.SightFixture, path, reader)
		check("GET "+path, given, false)
	}
	socket := openEventSocket(t, w.SightFixture, server, reader)
	since := read.after
	testserver.SubscribeEvents(t, socket.SocketClient, "events", &since)
	check(socket.reader, socket.rowsThrough(t, read.marker), false)
}

func answeredRoleAttempts(t *testing.T, body, target string) []map[string]any {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	var found []map[string]any
	var walk func(any, any)
	walk = func(value, held any) {
		switch value := value.(type) {
		case map[string]any:
			if own, named := value["target"]; named {
				held = own
			}
			if _, numbered := value["attempt"].(float64); numbered && held == target {
				found = append(found, value)
			}
			for _, member := range value {
				walk(member, held)
			}
		case []any:
			for _, member := range value {
				walk(member, held)
			}
		}
	}
	walk(answer, nil)
	return found
}
