package api_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func newRecipientPrivacyFixture(t *testing.T) *recipientFixture {
	t.Helper()
	f := newRecipientFixture(t)
	f.write(t, "/api/v1/projects", map[string]any{"key": "HIDDEN", "name": "Hidden identities", "default_assignee": "bob"}, false)
	if _, err := f.db.Pool.Exec(t.Context(), `update projects set owner = case when key = 'RECIP' then 'alice' else 'bob' end
		where key in ('RECIP', 'HIDDEN')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys)
		values ('recipient', 'bob', 'RECIP', true, array['RECIP']),
		       ('readable-subscriber', 'bob', 'RECIP', true, array['RECIP', 'HIDDEN']),
		       ('hidden-subscriber', 'alice', 'HIDDEN', true, array['RECIP']),
		       ('hidden-route', 'alice', 'HIDDEN', true, array['RECIP'])
		on conflict (id) do update set person = excluded.person, project_key = excluded.project_key,
			placed_by_broker = excluded.placed_by_broker, target_project_keys = excluded.target_project_keys`); err != nil {
		t.Fatal(err)
	}
	return f
}

func requireRecipientIdentity(t *testing.T, answer model.WriteRecipients, kind, id string, want bool) {
	t.Helper()
	found := slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == kind && item.ID == id })
	if found != want {
		t.Fatalf("audience contains %s %s = %t, want %t: %+v", kind, id, found, want, answer)
	}
}

func requireRecipientIdentityAbsent(t *testing.T, answer model.WriteRecipients, ids ...string) {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if strings.Contains(string(encoded), id) {
			t.Fatalf("audience exposes unreadable identity %s: %s", id, encoded)
		}
	}
}

func TestWriteRecipientsHideUnreadableSessionIdentities(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			f := newRecipientPrivacyFixture(t)
			if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'session:hidden-route' where key = $1`, f.issue); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.interests = map[string][]string{
				"hidden-subscriber":   {"notifications.dispatch.issue." + f.issue + ".>"},
				"readable-subscriber": {"notifications.dispatch.issue.RECIP.>"},
			}
			f.mu.Unlock()
			path := "/api/" + version + "/issues/" + f.issue + "/comments"
			body := map[string]any{"body": "A routing snapshot with project-owned identities."}
			key := uuid.NewString()
			public := audienceOf(t, f.request(t, http.MethodPost, path, body, false, key, false))
			if !public.Known || len(public.Items) != 3 {
				t.Fatalf("all-public audience is incomplete: %+v", public)
			}
			for _, id := range []string{"hidden-route", "hidden-subscriber", "readable-subscriber"} {
				requireRecipientIdentity(t, public, "session", id, true)
			}
			if _, err := f.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'HIDDEN'`); err != nil {
				t.Fatal(err)
			}
			replayed := f.request(t, http.MethodPost, path, body, false, key, false)
			private := audienceOf(t, replayed)
			if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || !slices.Equal(public.EventIDs, private.EventIDs) {
				t.Fatalf("write was not replayed: headers=%v audience=%+v", replayed.Header(), private)
			}
			if !private.Known {
				t.Fatalf("leaving out hidden sessions changed whether the replayed audience is complete: %+v", private)
			}
			requireRecipientIdentityAbsent(t, private, "hidden-route", "hidden-subscriber")
			requireRecipientIdentity(t, private, "session", "readable-subscriber", true)
			owner := audienceOf(t, f.request(t, http.MethodPost, path, body, false, uuid.NewString(), false, "bob"))
			if !owner.Known || len(owner.Items) != 3 {
				t.Fatalf("reader of every project lost the complete routing snapshot: %+v", owner)
			}
			for _, id := range []string{"hidden-route", "hidden-subscriber", "readable-subscriber"} {
				requireRecipientIdentity(t, owner, "session", id, true)
			}
			if _, err := f.db.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = 'alice'`); err != nil {
				t.Fatal(err)
			}
			limited := audienceOf(t, f.request(t, http.MethodPost, path, body, false, uuid.NewString(), false))
			if limited.Known {
				t.Fatalf("limited audience claims completeness: %+v", limited)
			}
			requireRecipientIdentityAbsent(t, limited, "hidden-route", "hidden-subscriber")
			requireRecipientIdentity(t, limited, "session", "readable-subscriber", true)
		})
	}
}

func TestWriteRecipientsHideUnreadableRolesAndAttemptHolders(t *testing.T) {
	t.Parallel()
	f := newRecipientPrivacyFixture(t)
	if _, err := f.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'HIDDEN'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('role', 'hidden-role', 'held_by', 'session', 'hidden-route', now(), '{"kind":"user","id":"bob"}', 0, true),
		       ('role', 'legion-hidden-reviewer', 'held_by', 'session', 'recipient', now(), '{"kind":"user","id":"bob"}', 0, true),
		       ('role', 'mixed-role', 'held_by', 'session', 'hidden-route', now(), '{"kind":"user","id":"bob"}', 0, true),
		       ('role', 'mixed-role', 'held_by', 'session', 'recipient', now(), '{"kind":"user","id":"bob"}', 0, true),
		       ('role', 'readable-role', 'held_by', 'session', 'recipient', now(), '{"kind":"user","id":"bob"}', 0, true)`); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.beforeResolve = func() {
		if _, err := f.db.Pool.Exec(t.Context(), `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select c.id, recorded.target, recorded.attempt, 'btw', recorded.session_id, 'sent'
			from comments c cross join (values
				('role:hidden-role', 1, 'recipient'),
				('role:legion-hidden-reviewer', 1, 'recipient'),
				('role:mixed-role', 1, 'hidden-route'),
				('role:mixed-role', 2, 'recipient'),
				('role:readable-role', 1, 'recipient'),
				('session:hidden-subscriber', 1, 'hidden-subscriber')
			) as recorded(target, attempt, session_id)
			where c.issue_key = $1 and c.body = $2`, f.issue, "Recorded role-holder attempts."); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Unlock()
	path := "/api/v2/issues/" + f.issue + "/comments"
	body := map[string]any{"body": "Recorded role-holder attempts."}
	key := uuid.NewString()
	response := f.request(t, http.MethodPost, path, body, false, key, false)
	answer := audienceOf(t, response)
	if answer.Known {
		t.Fatalf("scrubbed holders claim a complete audience: %+v", answer)
	}
	requireRecipientIdentityAbsent(t, answer, "legion-hidden-reviewer", "hidden-route", "hidden-subscriber")
	for _, id := range []string{"hidden-role", "mixed-role", "readable-role"} {
		requireRecipientIdentity(t, answer, "role", id, true)
	}
	mixed := answer.Items[slices.IndexFunc(answer.Items, func(item model.WriteRecipient) bool { return item.Kind == "role" && item.ID == "mixed-role" })]
	if mixed.SessionID != nil || len(mixed.Attempts) != 2 || mixed.Attempts[0].SessionID != nil ||
		mixed.Attempts[1].SessionID == nil || *mixed.Attempts[1].SessionID != "recipient" {
		t.Fatalf("mixed role lost the readable holder or exposed the hidden one: %+v", mixed)
	}
	for _, attempt := range mixed.Attempts {
		if attempt.Target != "role:mixed-role" || attempt.State != "sent" || attempt.Delivery != "btw" {
			t.Fatalf("scrubbing changed a routing attempt: %+v", attempt)
		}
	}
	if _, err := f.db.Pool.Exec(t.Context(), `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('HIDDEN', 'person', 'alice', '{"kind":"user","id":"bob"}')`); err != nil {
		t.Fatal(err)
	}
	authorized := audienceOf(t, f.request(t, http.MethodPost, path, body, false, key, false))
	for _, id := range []string{"hidden-role", "legion-hidden-reviewer", "mixed-role", "readable-role"} {
		requireRecipientIdentity(t, authorized, "role", id, true)
	}
	hiddenHolder := authorized.Items[slices.IndexFunc(authorized.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "role" && item.ID == "mixed-role"
	})]
	if hiddenHolder.SessionID == nil || *hiddenHolder.SessionID != "hidden-route" || len(hiddenHolder.Attempts) != 2 ||
		hiddenHolder.Attempts[0].SessionID == nil || *hiddenHolder.Attempts[0].SessionID != "hidden-route" {
		t.Fatalf("authorized replay lost the recorded holder: %+v", hiddenHolder)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `delete from project_access where project_key = 'HIDDEN' and principal_kind = 'person' and principal = 'alice'`); err != nil {
		t.Fatal(err)
	}
	replayed := audienceOf(t, f.request(t, http.MethodPost, path, body, false, key, false))
	requireRecipientIdentityAbsent(t, replayed, "legion-hidden-reviewer", "hidden-route", "hidden-subscriber")
	for _, id := range []string{"hidden-role", "mixed-role"} {
		requireRecipientIdentity(t, replayed, "role", id, true)
	}
}

func TestWriteRecipientsAnswerAHiddenOnlyAudienceAsKnownNobody(t *testing.T) {
	t.Parallel()
	f := newRecipientPrivacyFixture(t)
	if _, err := f.db.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'HIDDEN'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'session:hidden-route' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	answer := audienceOf(t, f.request(t, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments",
		map[string]any{"body": "Only a hidden route."}, false, uuid.NewString(), false))
	if !answer.Known || len(answer.Items) != 0 || len(answer.EventIDs) == 0 {
		t.Fatalf("an audience of hidden sessions alone is %+v, want the known empty audience of an issue with no route", answer)
	}
}
