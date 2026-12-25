package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestUndeliveredDocumentNoticeRetainsTheCopiedDocumentProject(t *testing.T) {
	rig := newRoleRig(t)
	ctx := t.Context()
	const role = "private-document-notice"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seed := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	for _, statement := range []string{
		`update events set published_at = now()`,
		`insert into projects (key, name, default_assignee, visibility, owner)
		 values ('SECRET', 'Document source', 'alice', 'private', 'alice')`,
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
	var document string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('T-1', 'SECRET', 'private-notes', 'Private notes', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		ArtifactID: &document, Type: "artifact.human_edited", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: document, Name: "Private notes", FromVersion: 1, ToVersion: 2, Editors: []string{"alice"}},
	})
	deps, handler := rig.withIssueMessageAPI(t, rig.deps())
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, event.ID)
	if _, err := rig.database.Pool.Exec(ctx, `update artifacts set project_key = 'TT' where id = $1`, document); err != nil {
		t.Fatal(err)
	}
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("document window wrote %d messages, want one (seed event %d)", len(posted), seed.ID)
	}
	for _, login := range []string{"alice", "bob"} {
		assertUndeliveredMessageVisibility(t, handler, login, posted[0].id, login == "alice")
	}
}
