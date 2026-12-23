package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func TestLimitedPeopleNamedOnItemsAndNotRoutingOnly(t *testing.T) {
	t.Parallel()
	const named = "asked-guest@example.com"
	const subscriber = "quiet-subscriber@example.com"
	const hidden = "hidden-guest@example.com"
	const fallback = "default-recipient@example.com"
	const elsewhere = "other-project-guest@example.com"
	const nonreader = "nonreader@example.com"
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		destinations, err := outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: database}, ids)
		// This fixture has no Envoy process. The issue topic has no session subscribers.
		for i := range destinations {
			destinations[i].Subjects = nil
		}
		return destinations, err
	}
	f := accessFixture{handler: handler, database: database, deps: deps}
	for _, person := range []string{accessOwner, named, subscriber, hidden, fallback, elsewhere, nonreader} {
		seedMember(t, database, deps, person, "full", "")
	}
	seedMember(t, database, deps, accessRestricted, "restricted", "")
	visibleIssue := f.project(t, "SEEN")
	hiddenIssue := f.project(t, "HIDDEN")
	otherIssue := f.project(t, "OTHER")
	list := func(project string, people ...string) {
		for _, person := range people {
			namedPersonStatus(t, "list "+person, f.send(t, http.MethodPut,
				"/api/v2/projects/"+project+"/access/persons/"+person, nil, accessOwner), http.StatusOK)
		}
		f.makePrivate(t, project)
	}
	list("SEEN", accessRestricted, named, subscriber, hidden, fallback)
	list("HIDDEN", hidden)
	list("OTHER", accessRestricted, elsewhere)
	root := func(issue, person string) string {
		response := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "The notes are here.", "mentions": []map[string]string{{"target": "person:" + person}},
		}, accessOwner)
		namedPersonStatus(t, "the owner names a person on the thread", response, http.StatusCreated)
		requireMentionPeople(t, response, person)
		return decodeBody[model.Comment](t, response).ID
	}
	wantAccess(t, "an invite alone is not a recipient", f.send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
		map[string]string{"assignee": named}, accessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
	namedPersonStatus(t, "the limited member cannot read the hidden issue",
		f.send(t, http.MethodGet, "/api/v2/issues/"+hiddenIssue+"/events", nil, accessRestricted), http.StatusNotFound)
	root(hiddenIssue, hidden)
	root(otherIssue, elsewhere)
	// Use a separate visible root for the reply. The naming proof and the routing subscription
	// are intentionally different records.
	thread := root(visibleIssue, named)
	seedExec(t, database, "subscribe without naming people on the visible thread", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
		select subscriber, $1::uuid, 'comment', 'SEEN', $2, now() - interval '1 day', now(), $1::uuid
		from unnest($3::text[]) as subscriber`, thread, visibleIssue, []string{subscriber, hidden})

	assign := func(login string) int {
		return f.send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
			map[string]string{"assignee": login}, accessRestricted).Code
	}
	t.Run("unproved participant stays unnamed", func(t *testing.T) {
		for _, login := range []string{subscriber, hidden, namedPersonUnknown} {
			wantAccess(t, "outside recipient "+login, f.send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
				map[string]string{"assignee": login}, accessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
		}
	})
	t.Run("names stay in the project where they appear", func(t *testing.T) {
		wantAccess(t, "the other project's recipient stays unknown here", f.send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
			map[string]string{"assignee": elsewhere}, accessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
		wantAccess(t, "recipient named in the other visible project", f.send(t, http.MethodPatch, "/api/v2/issues/"+otherIssue,
			map[string]string{"assignee": elsewhere}, accessRestricted), http.StatusOK, apicode.Code{})
	})
	var olderReplyID int64
	for _, row := range []struct {
		login      string
		wantHidden bool
	}{
		{accessRestricted, false}, {accessOwner, true},
	} {
		t.Run(row.login, func(t *testing.T) {
			response := f.send(t, http.MethodPost, "/api/v2/issues/"+visibleIssue+"/comments",
				map[string]string{"body": "Read the notes.", "reply_to": thread}, row.login)
			namedPersonStatus(t, "reply", response, http.StatusCreated)
			reply := decodeBody[struct {
				ID         string                `json:"id"`
				Recipients model.WriteRecipients `json:"write_recipients"`
			}](t, response)
			var recipients []string
			if reply.Recipients.Known != row.wantHidden {
				t.Errorf("write audience completeness as %s: got %t, want %t", row.login, reply.Recipients.Known, row.wantHidden)
			}
			for _, recipient := range reply.Recipients.Items {
				if recipient.Kind == "person" {
					recipients = append(recipients, recipient.ID)
				}
			}
			assertAudience := func(surface string, people []string) {
				t.Helper()
				if !slices.Contains(people, named) || slices.Contains(people, subscriber) != row.wantHidden || slices.Contains(people, hidden) != row.wantHidden {
					t.Errorf("%s as %s: people %q, want explicit mention and incidental subscribers visible=%t", surface, row.login, people, row.wantHidden)
				}
			}
			assertAudience("write_recipients", recipients)
			for _, version := range []string{"v1", "v2"} {
				read := f.send(t, http.MethodGet, "/api/"+version+"/issues/"+visibleIssue+"/events?limit=50", nil, row.login)
				namedPersonStatus(t, "read reply event", read, http.StatusOK)
				type threadEvent struct {
					ID      int64 `json:"id"`
					Payload struct {
						ID           string   `json:"id"`
						ThreadLogins []string `json:"thread_logins"`
					} `json:"payload"`
				}
				var events []threadEvent
				if version == "v2" {
					events = decodeBody[page[threadEvent]](t, read).Items
				} else {
					events = decodeBody[[]threadEvent](t, read)
				}
				at := slices.IndexFunc(events, func(event threadEvent) bool { return event.Payload.ID == reply.ID })
				if at < 0 {
					t.Fatalf("reply event missing from %s: %s", version, read.Body.String())
				}
				assertAudience(version+" thread_logins", events[at].Payload.ThreadLogins)
				if version == "v1" && !row.wantHidden {
					olderReplyID = events[at].ID
				}
			}
		})
	}
	t.Run("older event pages use current naming evidence", func(t *testing.T) {
		if olderReplyID == 0 {
			t.Fatal("the fixture did not capture the original restricted reply event")
		}
		sibling := createdIssue(t, "create a second readable issue in the same project",
			f.send(t, http.MethodPost, "/api/v1/issues", map[string]string{
				"project": "SEEN", "title": "Later naming evidence", "spec": "# Later naming evidence",
			}, accessOwner))
		v2path := fmt.Sprintf("/api/v2/issues/%s/events?ids=%d", visibleIssue, olderReplyID)
		limited := listReadOptions{login: accessRestricted}
		firstTag := listETagOf(t, listRead(t, handler, v2path, limited), "restricted v2 event page")
		namedPersonStatus(t, "the same response bytes match the tag",
			listRead(t, handler, v2path, listReadOptions{login: accessRestricted, etag: firstTag}), http.StatusNotModified)
		ownerTag := listETagOf(t, listRead(t, handler, v2path, listReadOptions{login: accessOwner}), "owner v2 event page")
		path := fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", visibleIssue, olderReplyID)
		checkOldReply := func(want bool) {
			t.Helper()
			response := f.send(t, http.MethodGet, path, nil, accessRestricted)
			namedPersonStatus(t, "read the original reply", response, http.StatusOK)
			events := decodeBody[[]struct {
				Payload struct {
					ThreadLogins []string `json:"thread_logins"`
				} `json:"payload"`
			}](t, response)
			if len(events) != 1 || slices.Contains(events[0].Payload.ThreadLogins, subscriber) != want {
				t.Errorf("original event after visibility change: %s, subscriber visible=%t wanted", response.Body.String(), want)
			}
		}
		checkOldReply(false)
		later := root(sibling.Key, subscriber)
		secondTag := listETagOf(t, listRead(t, handler, v2path, listReadOptions{login: accessRestricted, etag: firstTag}),
			"the old tag does not match after naming in another issue")
		namedPersonStatus(t, "the owner keeps the original tag",
			listRead(t, handler, v2path, listReadOptions{login: accessOwner, etag: ownerTag}), http.StatusNotModified)
		checkOldReply(true)
		namedPersonStatus(t, "remove the mention's source", f.send(t, http.MethodDelete, "/api/v1/comments/"+later, nil, accessOwner), http.StatusOK)
		restoredTag := listETagOf(t, listRead(t, handler, v2path, listReadOptions{login: accessRestricted, etag: secondTag}),
			"the new tag does not match after deleting the source")
		if restoredTag != firstTag {
			t.Errorf("the same filtered event bytes have tag %s, want %s", restoredTag, firstTag)
		}
		checkOldReply(false)
	})
	withoutSubscriber := root(visibleIssue, named)
	response := f.send(t, http.MethodPost, "/api/v2/issues/"+visibleIssue+"/comments",
		map[string]string{"body": "A reply with no incidental subscriber.", "reply_to": withoutSubscriber}, accessRestricted)
	namedPersonStatus(t, "limited reply without audience stripping", response, http.StatusCreated)
	if audience := decodeBody[writeRecipientFields](t, response).Recipients; audience == nil || audience.Known || len(audience.EventIDs) == 0 {
		t.Errorf("limited reply without audience stripping: got %+v, want a write with unknown audience", audience)
	}
	if got := assign(named); got != http.StatusOK {
		t.Errorf("person explicitly named on a visible item: status %d, want 200", got)
	}

	t.Run("an ask and its answer retain separate mention authors", func(t *testing.T) {
		link := "For [@Reader](dispatch://person/" + named + ")."
		opened := f.send(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/asks",
			map[string]string{"question": "Can you review the notes? " + link}, accessOwner)
		namedPersonStatus(t, "mention a person in the question", opened, http.StatusCreated)
		ask := decodeBody[model.Ask](t, opened)
		answered := f.send(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
			map[string]any{"text": "The notes are ready. " + link, "expected_edited_at": nil}, accessRestricted)
		namedPersonStatus(t, "mention the same person in the answer", answered, http.StatusOK)
		var writers []string
		if err := database.Pool.QueryRow(t.Context(), `
			select array_agg(writer->>'id' order by writer->>'id')
			from item_person_mentions where ask_id = $1 and login = $2
		`, ask.ID, named).Scan(&writers); err != nil || !slices.Equal(writers, []string{accessOwner, accessRestricted}) {
			t.Errorf("ask mention writers: %q (%v), want both the question writer and the answer writer", writers, err)
		}
	})

	namedPersonStatus(t, "name the project's default recipient", f.send(t, http.MethodPut,
		"/api/v1/projects/SEEN/default-assignee", map[string]string{"assignee": fallback}, accessOwner), http.StatusOK)
	unassigned := createdIssue(t, "create an unassigned issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "SEEN", "title": "Unassigned work", "spec": "# Unassigned work", "unassigned": true}, accessOwner))
	opened := f.send(t, http.MethodPost, "/api/v1/issues/"+unassigned.Key+"/asks", map[string]string{"question": "Who owns this?"}, accessOwner)
	namedPersonStatus(t, "open a question with a fallback recipient", opened, http.StatusCreated)
	askID := decodeBody[model.Ask](t, opened).ID
	read := f.send(t, http.MethodGet, "/api/v2/asks/"+askID, nil, accessRestricted)
	namedPersonStatus(t, "read the fallback recipient", read, http.StatusOK)
	if got := decodeBody[model.Ask](t, read).WaitingOnPerson; got != fallback {
		t.Errorf("waiting_on_person = %q, want %q", got, fallback)
	}
	if got := assign(fallback); got != http.StatusOK {
		t.Errorf("default recipient visible on the open question: assignment status %d, want 200", got)
	}

	t.Run("a mention makes a signed-in non-reader nameable without delivering to them", func(t *testing.T) {
		if got := assign(nonreader); got != http.StatusBadRequest {
			t.Errorf("before mention: assignment status %d, want 400", got)
		}
		explicit := f.send(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/comments", map[string]any{
			"body": "The notes are ready.", "mentions": []map[string]string{{"target": "person:" + nonreader}},
		}, accessOwner)
		namedPersonStatus(t, "quiet explicit mention of a non-reader", explicit, http.StatusCreated)
		requireMentionPeople(t, explicit)
		if got := assign(nonreader); got != http.StatusBadRequest {
			t.Errorf("after an explicit mention not visible on the item: assignment status %d, want 400", got)
		}
		response := f.send(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/comments", map[string]string{
			"body": "For [@Reader](dispatch://person/" + nonreader + ").",
		}, accessOwner)
		namedPersonStatus(t, "mention a signed-in non-reader", response, http.StatusCreated)
		requireMentionPeople(t, response)
		var subscribed bool
		if err := database.Pool.QueryRow(t.Context(), `select exists(select from user_threads where login = $1)`,
			nonreader).Scan(&subscribed); err != nil || subscribed {
			t.Fatalf("a mention enrolled a person who cannot read the project: %v (%v)", subscribed, err)
		}
		if got := assign(nonreader); got != http.StatusOK {
			t.Errorf("after mention: assignment status %d, want 200", got)
		}
	})
}
