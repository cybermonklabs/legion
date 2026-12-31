//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
)

func TestLimitedPeopleNamedOnItemsAndNotRoutingOnly(t *testing.T) {
	t.Parallel()
	const named = "asked-guest@example.com"
	const subscriber = "quiet-subscriber@example.com"
	const hidden = "hidden-guest@example.com"
	const fallback = "default-recipient@example.com"
	const elsewhere = "other-project-guest@example.com"
	const nonreader = "nonreader@example.com"
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		destinations, err := outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
		for i := range destinations {
			destinations[i].Subjects = nil
		}
		return destinations, err
	}
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, person := range []string{apitest.AccessOwner, named, subscriber, hidden, fallback, elsewhere, nonreader} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "")
	visibleIssue := f.Project(t, "SEEN")
	hiddenIssue := f.Project(t, "HIDDEN")
	otherIssue := f.Project(t, "OTHER")
	list := func(project string, people ...string) {
		for _, person := range people {
			apitest.NamedPersonStatus(t, "list "+person, f.Send(t, http.MethodPut,
				"/api/v2/projects/"+project+"/access/persons/"+person, nil, apitest.AccessOwner), http.StatusOK)
		}
		f.MakePrivate(t, project)
	}
	list("SEEN", apitest.AccessRestricted, named, subscriber, hidden, fallback)
	list("HIDDEN", hidden)
	list("OTHER", apitest.AccessRestricted, elsewhere)
	root := func(issue, person string) string {
		response := f.Send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "The notes are here.", "mentions": []map[string]string{{"target": "person:" + person}},
		}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "the owner names a person on the thread", response, http.StatusCreated)
		apitest.RequireMentionPeople(t, response, person)
		return apitest.DecodeBody[model.Comment](t, response).ID
	}
	apitest.WantAccess(t, "an invite alone is not a recipient", f.Send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
		map[string]string{"assignee": named}, apitest.AccessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
	apitest.NamedPersonStatus(t, "the limited member cannot read the hidden issue",
		f.Send(t, http.MethodGet, "/api/v2/issues/"+hiddenIssue+"/events", nil, apitest.AccessRestricted), http.StatusNotFound)
	root(hiddenIssue, hidden)
	root(otherIssue, elsewhere)
	thread := root(visibleIssue, named)
	apitest.SeedExec(t, database, "subscribe without naming people on the visible thread", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
		select subscriber, $1::uuid, 'comment', 'SEEN', $2, now() - interval '1 day', now(), $1::uuid
		from unnest($3::text[]) as subscriber`, thread, visibleIssue, []string{subscriber, hidden})

	assign := func(login string) int {
		return f.Send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
			map[string]string{"assignee": login}, apitest.AccessRestricted).Code
	}
	t.Run("unproved participant stays unnamed", func(t *testing.T) {
		for _, login := range []string{subscriber, hidden, apitest.NamedPersonUnknown} {
			apitest.WantAccess(t, "outside recipient "+login, f.Send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
				map[string]string{"assignee": login}, apitest.AccessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
		}
	})
	t.Run("names stay in the project where they appear", func(t *testing.T) {
		apitest.WantAccess(t, "the other project's recipient stays unknown here", f.Send(t, http.MethodPatch, "/api/v2/issues/"+visibleIssue,
			map[string]string{"assignee": elsewhere}, apitest.AccessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
		apitest.WantAccess(t, "recipient named in the other visible project", f.Send(t, http.MethodPatch, "/api/v2/issues/"+otherIssue,
			map[string]string{"assignee": elsewhere}, apitest.AccessRestricted), http.StatusOK, apicode.Code{})
	})
	var olderReplyID int64
	for _, row := range []struct {
		login      string
		wantHidden bool
	}{
		{apitest.AccessRestricted, false}, {apitest.AccessOwner, true},
	} {
		t.Run(row.login, func(t *testing.T) {
			response := f.Send(t, http.MethodPost, "/api/v2/issues/"+visibleIssue+"/comments",
				map[string]string{"body": "Read the notes.", "reply_to": thread}, row.login)
			apitest.NamedPersonStatus(t, "reply", response, http.StatusCreated)
			reply := apitest.DecodeBody[struct {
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
				read := f.Send(t, http.MethodGet, "/api/"+version+"/issues/"+visibleIssue+"/events?limit=50", nil, row.login)
				apitest.NamedPersonStatus(t, "read reply event", read, http.StatusOK)
				type threadEvent struct {
					ID      int64 `json:"id"`
					Payload struct {
						ID           string   `json:"id"`
						ThreadLogins []string `json:"thread_logins"`
					} `json:"payload"`
				}
				var events []threadEvent
				if version == "v2" {
					events = apitest.DecodeBody[core.PageForTest[threadEvent]](t, read).Items
				} else {
					events = apitest.DecodeBody[[]threadEvent](t, read)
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
		sibling := apitest.CreatedIssue(t, "create a second readable issue in the same project",
			f.Send(t, http.MethodPost, "/api/v1/issues", map[string]string{
				"project": "SEEN", "title": "Later naming evidence", "spec": "# Later naming evidence",
			}, apitest.AccessOwner))
		v2path := fmt.Sprintf("/api/v2/issues/%s/events?ids=%d", visibleIssue, olderReplyID)
		limited := apitest.ListReadOptions{Login: apitest.AccessRestricted}
		firstTag := apitest.ListETagOf(t, testserver.ListRead(t, handler, v2path, limited), "restricted v2 event page")
		apitest.NamedPersonStatus(t, "the same response bytes match the tag",
			testserver.ListRead(t, handler, v2path, apitest.ListReadOptions{Login: apitest.AccessRestricted, Etag: firstTag}), http.StatusNotModified)
		ownerTag := apitest.ListETagOf(t, testserver.ListRead(t, handler, v2path, apitest.ListReadOptions{Login: apitest.AccessOwner}), "owner v2 event page")
		path := fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", visibleIssue, olderReplyID)
		checkOldReply := func(want bool) {
			t.Helper()
			response := f.Send(t, http.MethodGet, path, nil, apitest.AccessRestricted)
			apitest.NamedPersonStatus(t, "read the original reply", response, http.StatusOK)
			events := apitest.DecodeBody[[]struct {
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
		secondTag := apitest.ListETagOf(t, testserver.ListRead(t, handler, v2path, apitest.ListReadOptions{Login: apitest.AccessRestricted, Etag: firstTag}),
			"the old tag does not match after naming in another issue")
		apitest.NamedPersonStatus(t, "the owner keeps the original tag",
			testserver.ListRead(t, handler, v2path, apitest.ListReadOptions{Login: apitest.AccessOwner, Etag: ownerTag}), http.StatusNotModified)
		checkOldReply(true)
		apitest.NamedPersonStatus(t, "remove the mention's source", f.Send(t, http.MethodDelete, "/api/v1/comments/"+later, nil, apitest.AccessOwner), http.StatusOK)
		restoredTag := apitest.ListETagOf(t, testserver.ListRead(t, handler, v2path, apitest.ListReadOptions{Login: apitest.AccessRestricted, Etag: secondTag}),
			"the new tag does not match after deleting the source")
		if restoredTag != firstTag {
			t.Errorf("the same filtered event bytes have tag %s, want %s", restoredTag, firstTag)
		}
		checkOldReply(false)
	})
	withoutSubscriber := root(visibleIssue, named)
	response := f.Send(t, http.MethodPost, "/api/v2/issues/"+visibleIssue+"/comments",
		map[string]string{"body": "A reply with no incidental subscriber.", "reply_to": withoutSubscriber}, apitest.AccessRestricted)
	apitest.NamedPersonStatus(t, "limited reply without audience stripping", response, http.StatusCreated)
	if audience := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients; audience == nil || audience.Known || len(audience.EventIDs) == 0 {
		t.Errorf("limited reply without audience stripping: got %+v, want a write with unknown audience", audience)
	}
	if got := assign(named); got != http.StatusOK {
		t.Errorf("person explicitly named on a visible item: status %d, want 200", got)
	}

	t.Run("an ask and its answer retain separate mention authors", func(t *testing.T) {
		link := "For [@Reader](dispatch://person/" + named + ")."
		opened := f.Send(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/asks",
			map[string]string{"question": "Can you review the notes? " + link}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "mention a person in the question", opened, http.StatusCreated)
		ask := apitest.DecodeBody[model.Ask](t, opened)
		answered := f.Send(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
			map[string]any{"text": "The notes are ready. " + link, "expected_edited_at": nil}, apitest.AccessRestricted)
		apitest.NamedPersonStatus(t, "mention the same person in the answer", answered, http.StatusOK)
		var writers []string
		if err := database.Pool.QueryRow(t.Context(), `
			select array_agg(writer->>'id' order by writer->>'id')
			from item_person_mentions where ask_id = $1 and login = $2
		`, ask.ID, named).Scan(&writers); err != nil || !slices.Equal(writers, []string{apitest.AccessOwner, apitest.AccessRestricted}) {
			t.Errorf("ask mention writers: %q (%v), want both the question writer and the answer writer", writers, err)
		}
	})

	apitest.NamedPersonStatus(t, "name the project's default recipient", f.Send(t, http.MethodPut,
		"/api/v1/projects/SEEN/default-assignee", map[string]string{"assignee": fallback}, apitest.AccessOwner), http.StatusOK)
	unassigned := apitest.CreatedIssue(t, "create an unassigned issue", f.Send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "SEEN", "title": "Unassigned work", "spec": "# Unassigned work", "unassigned": true}, apitest.AccessOwner))
	opened := f.Send(t, http.MethodPost, "/api/v1/issues/"+unassigned.Key+"/asks", map[string]string{"question": "Who owns this?"}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "open a question with a fallback recipient", opened, http.StatusCreated)
	askID := apitest.DecodeBody[model.Ask](t, opened).ID
	read := f.Send(t, http.MethodGet, "/api/v2/asks/"+askID, nil, apitest.AccessRestricted)
	apitest.NamedPersonStatus(t, "read the fallback recipient", read, http.StatusOK)
	if got := apitest.DecodeBody[model.Ask](t, read).WaitingOnPerson; got != fallback {
		t.Errorf("waiting_on_person = %q, want %q", got, fallback)
	}
	if got := assign(fallback); got != http.StatusOK {
		t.Errorf("default recipient visible on the open question: assignment status %d, want 200", got)
	}

	t.Run("a mention makes a signed-in non-reader nameable without delivering to them", func(t *testing.T) {
		if got := assign(nonreader); got != http.StatusBadRequest {
			t.Errorf("before mention: assignment status %d, want 400", got)
		}
		explicit := f.Send(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/comments", map[string]any{
			"body": "The notes are ready.", "mentions": []map[string]string{{"target": "person:" + nonreader}},
		}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "quiet explicit mention of a non-reader", explicit, http.StatusCreated)
		apitest.RequireMentionPeople(t, explicit)
		if got := assign(nonreader); got != http.StatusBadRequest {
			t.Errorf("after an explicit mention not visible on the item: assignment status %d, want 400", got)
		}
		response := f.Send(t, http.MethodPost, "/api/v1/issues/"+visibleIssue+"/comments", map[string]string{
			"body": "For [@Reader](dispatch://person/" + nonreader + ").",
		}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "mention a signed-in non-reader", response, http.StatusCreated)
		apitest.RequireMentionPeople(t, response)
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
