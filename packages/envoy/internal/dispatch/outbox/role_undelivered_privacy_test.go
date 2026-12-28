<<<<<<< 03e62f6613eb067f5eb15a605e656e5dcf9534c6
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestUndeliveredNotesKeepCopiedSourcePrivateAcrossRetries(t *testing.T) {
	rig := newRoleRig(t)
	ctx := t.Context()
	const role = "private-undelivered-window"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	public := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility, owner)
		 values ('SECRET', 'Source project', 'alice', 'private', 'alice')`,
		`insert into people (email, member_kind) values ('alice', 'restricted'), ('bob', 'restricted')
		 on conflict (email) do update set member_kind = excluded.member_kind`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
		 values ('TT', 'person', 'alice', '{"kind":"user","id":"alice"}'),
		        ('TT', 'person', 'bob', '{"kind":"user","id":"alice"}'),
		        ('SECRET', 'person', 'alice', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var sourceID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, target, body)
		values ('{"kind":"session","id":"private-writer","project":"SECRET"}', 'session:private-recipient', 'Private source work')
		returning id::text
	`).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	private := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: sourceID, Body: "Private source work"},
	})
	var ordinary string
	if err := rig.database.Pool.QueryRow(ctx, `insert into messages (issue_key, author, body)
		values ('T-1', '{"kind":"user","id":"alice"}', 'Ordinary issue work') returning id::text`).Scan(&ordinary); err != nil {
		t.Fatal(err)
	}
	deps, handler := rig.withIssueMessageAPI(t, rig.deps())
	post := deps.PostIssueMessage
	lost := true
	deps.PostIssueMessage = func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
		id, err := post(ctx, actor, message)
		if err == nil && lost {
			lost = false
			return "", errors.New("the committed post's answer was lost")
		}
		return id, err
	}
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, public.ID)
	expireToTheBound(t, rig, outbox, role, private.ID)
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	if lost {
		t.Fatal("the real system-message writer did not commit a post")
	}
	posted := systemMessages(t, rig.database, "T-1")
	visible, hidden := noticesOf(t, posted, public, private)
	var unmarked int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes
		where role = $1 and posted_at is null and message_id is null`, role).Scan(&unmarked); err != nil || unmarked != 1 {
		t.Fatalf("commit-before-marker left %d unmarked notes (%v), want one", unmarked, err)
	}
	assertUndeliveredMessageVisibility(t, handler, "alice", hidden.id, true, ordinary, visible.id)
	assertUndeliveredMessageVisibility(t, handler, "bob", hidden.id, false, ordinary, visible.id)
	if _, err := rig.database.Pool.Exec(ctx, `
		update outbox_role_undelivered_notes set next_attempt_at = now() where role = $1
	`, role); err != nil {
		t.Fatal(err)
	}
	restarted(t, deps).passKeptExpiries(ctx, unfenced{})
	var pending, settled int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) filter (where posted_at is null), 
		       count(*) filter (where event_id = $2 and message_id = $3::uuid or event_id = $4 and message_id = $5::uuid)
		from outbox_role_undelivered_notes where role = $1
	`, role, public.ID, visible.id, private.ID, hidden.id).Scan(&pending, &settled); err != nil || pending != 0 || settled != 2 {
		t.Fatalf("retry left %d pending notes and %d attached to their messages (%v), want zero and two", pending, settled, err)
	}
	if messages := systemMessages(t, rig.database, "T-1"); !slices.Equal(messages, posted) {
		t.Fatalf("retry changed the committed messages: %+v, want %+v", messages, posted)
	}
	assertUndeliveredMessageVisibility(t, handler, "alice", hidden.id, true, ordinary, visible.id)
	assertUndeliveredMessageVisibility(t, handler, "bob", hidden.id, false, ordinary, visible.id)
}

// noticesOf is the message that names first alone and the one that names second alone.
func noticesOf(t *testing.T, posted []systemMessage, first, second model.Event) (firstNotice, secondNotice systemMessage) {
	t.Helper()
	names := func(message systemMessage, event model.Event) bool {
		return strings.Contains(message.body, fmt.Sprintf("event %d (", event.ID))
	}
	for _, message := range posted {
		switch {
		case names(message, first) && !names(message, second):
			firstNotice = message
		case names(message, second) && !names(message, first):
			secondNotice = message
		}
	}
	if len(posted) != 2 || firstNotice.id == "" || secondNotice.id == "" {
		t.Fatalf("the notices are %+v, want one that names event %d and one that names event %d", posted, first.ID, second.ID)
	}
	return firstNotice, secondNotice
}

func TestAnUndeliveredNoticeSaysNothingOfAnEventThatFewerReadersSee(t *testing.T) {
	t.Parallel()
	const role = "undelivered-beside-a-hidden-event"
	run := func(t *testing.T, other bool, change string) (posted []systemMessage, first, second model.Event) {
		t.Helper()
		ctx := t.Context()
		rig := newRoleRig(t)
		rig.silent(t, contracts.RoleTopicPrefix+role)
		if _, err := rig.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, owner)
			values ('CHILD', 'Another project', 'alice', 'alice')`); err != nil {
			t.Fatal(err)
		}
		alice := model.Actor{Kind: "user", ID: "alice"}
		first = rig.routedEvent(t, "T-1", role, alice)
		var source string
		if err := rig.database.Pool.QueryRow(ctx, `insert into messages (author, target, body)
			values ('{"kind":"session","id":"writer","project":"CHILD"}', 'session:recipient', 'Work of the other project')
			returning id::text`).Scan(&source); err != nil {
			t.Fatal(err)
		}
		if other {
			second = appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: alice,
				Payload: model.Message{ID: source, Body: "Work of the other project"},
			})
		}
		outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
		outbox.scan(ctx, unfenced{})
		expireToTheBound(t, rig, outbox, role, first.ID)
		if other {
			expireToTheBound(t, rig, outbox, role, second.ID)
		}
		if change != "" {
			if _, err := rig.database.Pool.Exec(ctx, change); err != nil {
				t.Fatal(err)
			}
		}
		endWindows(t, rig.database, role)
		outbox.passKeptExpiries(ctx, unfenced{})
		return systemMessages(t, rig.database, "T-1"), first, second
	}
	alone, first, _ := run(t, false, "")
	if len(alone) != 1 {
		t.Fatalf("one undelivered event has the notices %+v, want one", alone)
	}
	prepare := func(state string) string {
		return `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			values ('CHILD', 1, 'preparing', 'alice', now()), ('CHILD', 2, '` + state + `', 'alice', now())`
	}
	for _, world := range []struct {
		name, change string
		one          bool
	}{
		{"the other project is private", `update projects set visibility = 'private' where key = 'CHILD'`, false},
		{"the other project is being made private", prepare("preparing"), false},
		{"its preparation was cancelled", prepare("cancelled"), true},
		{"every project is public", "", true},
	} {
		t.Run(world.name, func(t *testing.T) {
			posted, visible, other := run(t, true, world.change)
			if world.one {
				if len(posted) != 1 || !strings.Contains(posted[0].body, fmt.Sprintf("event %d (", visible.ID)) ||
					!strings.Contains(posted[0].body, fmt.Sprintf("event %d (", other.ID)) {
					t.Fatalf("the notices are %+v, want one that names both events", posted)
				}
				return
			}
			notice, _ := noticesOf(t, posted, visible, other)
			want := strings.ReplaceAll(alone[0].body, fmt.Sprintf("event %d (", first.ID), fmt.Sprintf("event %d (", visible.ID))
			if notice.body != want {
				t.Errorf("the notice of the visible event is\n%s\nwant what it is with no other event\n%s", notice.body, want)
			}
		})
	}
}

func assertUndeliveredMessageVisibility(t *testing.T, handler http.Handler, login, id string, visible bool, ordinary ...string) {
	t.Helper()
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", login)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	response := read("/api/v2/issues/T-1/messages?limit=200")
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads the visible destination's messages: %d %s", login, response.Code, response.Body)
	}
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	want := len(ordinary)
	if visible {
		want++
	}
	if page.Total != want || len(page.Items) != want {
		t.Fatalf("%s's message count = %d, items = %d, want %d: %s", login, page.Total, len(page.Items), want, response.Body)
	}
	found := make(map[string]bool, len(page.Items))
	for _, item := range page.Items {
		found[item.ID] = true
	}
	if found[id] != visible {
		t.Fatalf("%s receives system message %s = %t, want %t", login, id, found[id], visible)
	}
	for _, ordinaryID := range ordinary {
		if !found[ordinaryID] {
			t.Fatalf("%s lost ordinary message %s: %s", login, ordinaryID, response.Body)
		}
	}
	response = read(fmt.Sprintf("/api/v2/messages/%s", id))
	wantStatus := http.StatusNotFound
	if visible {
		wantStatus = http.StatusOK
	}
	if response.Code != wantStatus {
		t.Fatalf("%s reads the system message: %d %s, want %d", login, response.Code, response.Body, wantStatus)
	}
}
||||||| d39cb60cff
=======
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestUndeliveredNotesKeepCopiedSourcePrivateAcrossRetries(t *testing.T) {
	rig := newRoleRig(t)
	ctx := t.Context()
	const role = "private-undelivered-window"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	public := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility, owner)
		 values ('SECRET', 'Source project', 'alice', 'private', 'alice')`,
		`insert into people (email, member_kind) values ('alice', 'restricted'), ('bob', 'restricted')
		 on conflict (email) do update set member_kind = excluded.member_kind`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
		 values ('TT', 'person', 'alice', '{"kind":"user","id":"alice"}'),
		        ('TT', 'person', 'bob', '{"kind":"user","id":"alice"}'),
		        ('SECRET', 'person', 'alice', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var sourceID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, target, body)
		values ('{"kind":"session","id":"private-writer","project":"SECRET"}', 'session:private-recipient', 'Private source work')
		returning id::text
	`).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	private := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: sourceID, Body: "Private source work"},
	})
	var ordinary string
	if err := rig.database.Pool.QueryRow(ctx, `insert into messages (issue_key, author, body)
		values ('T-1', '{"kind":"user","id":"alice"}', 'Ordinary issue work') returning id::text`).Scan(&ordinary); err != nil {
		t.Fatal(err)
	}
	deps, handler := rig.withIssueMessageAPI(t, rig.deps())
	post := deps.PostIssueMessage
	lost := true
	deps.PostIssueMessage = func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error) {
		id, err := post(ctx, actor, message)
		if err == nil && lost {
			lost = false
			return "", errors.New("the committed post's answer was lost")
		}
		return id, err
	}
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, public.ID)
	expireToTheBound(t, rig, outbox, role, private.ID)
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	if lost {
		t.Fatal("the real system-message writer did not commit a post")
	}
	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("committed messages = %d, want one while its outbox acknowledgement waits", len(posted))
	}
	var unmarked int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes
		where role = $1 and posted_at is null and message_id is null`, role).Scan(&unmarked); err != nil || unmarked != 2 {
		t.Fatalf("commit-before-marker left %d unmarked notes (%v), want two", unmarked, err)
	}
	for _, login := range []string{"alice", "bob"} {
		assertUndeliveredMessageVisibility(t, handler, login, posted[0].id, login == "alice", ordinary)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update outbox_role_undelivered_notes set next_attempt_at = now() where role = $1
	`, role); err != nil {
		t.Fatal(err)
	}
	restarted(t, deps).passKeptExpiries(ctx, unfenced{})
	var pending, settled int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) filter (where posted_at is null), count(*) filter (where message_id = $2::uuid)
		from outbox_role_undelivered_notes where role = $1
	`, role, posted[0].id).Scan(&pending, &settled); err != nil || pending != 0 || settled != 2 {
		t.Fatalf("retry left %d pending notes and %d attached to the message (%v), want zero and two", pending, settled, err)
	}
	if messages := systemMessages(t, rig.database, "T-1"); len(messages) != 1 || messages[0].id != posted[0].id {
		t.Fatalf("retry changed the committed message: %+v", messages)
	}
	for _, login := range []string{"alice", "bob"} {
		assertUndeliveredMessageVisibility(t, handler, login, posted[0].id, login == "alice", ordinary)
	}
}

func assertUndeliveredMessageVisibility(t *testing.T, handler http.Handler, login, id string, visible bool, ordinary ...string) {
	t.Helper()
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", login)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	response := read("/api/v2/issues/T-1/messages?limit=200")
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads the visible destination's messages: %d %s", login, response.Code, response.Body)
	}
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	want := len(ordinary)
	if visible {
		want++
	}
	if page.Total != want || len(page.Items) != want {
		t.Fatalf("%s's message count = %d, items = %d, want %d: %s", login, page.Total, len(page.Items), want, response.Body)
	}
	found := make(map[string]bool, len(page.Items))
	for _, item := range page.Items {
		found[item.ID] = true
	}
	if found[id] != visible {
		t.Fatalf("%s receives system message %s = %t, want %t", login, id, found[id], visible)
	}
	for _, ordinaryID := range ordinary {
		if !found[ordinaryID] {
			t.Fatalf("%s lost ordinary message %s: %s", login, ordinaryID, response.Body)
		}
	}
	response = read(fmt.Sprintf("/api/v2/messages/%s", id))
	wantStatus := http.StatusNotFound
	if visible {
		wantStatus = http.StatusOK
	}
	if response.Code != wantStatus {
		t.Fatalf("%s reads the system message: %d %s, want %d", login, response.Code, response.Body, wantStatus)
	}
}
>>>>>>> refs/scratch/i20now
