package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestControllerCopiesReachTheNearestArchitect(t *testing.T) {
	t.Parallel()
	const (
		controller = "ses_old_controller"
		external   = "ses_other_writer"
		root       = "ses_root_architect"
		parent     = "ses_parent_architect"
		child      = "ses_child_architect"
		claimant   = "ses_claimant"
		role       = "legion-tt-controller"
	)
	person := model.Actor{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		name         string
		kind         string
		issue        string
		credit       string
		parentRoute  string
		parentHolder string
		childHolder  string
		rootHolder   string
		activeRole   bool
		anchored     bool
		claimed      bool
		workingChild bool
		crossProject string
		want         []string
	}{
		{name: "primary spec comment with no route or claimant", kind: "comment.created", issue: "TT-3", credit: controller, childHolder: child, rootHolder: root, want: []string{controller, child}},
		{name: "anchored comment reaches the architect by its document credit", kind: "comment.created", issue: "TT-3", credit: controller, childHolder: child, anchored: true, want: []string{controller, child}},
		{name: "current controller's anchored credit reaches only the architect", kind: "comment.created", issue: "TT-3", credit: controller, childHolder: child, activeRole: true, anchored: true, want: []string{child}},
		{name: "claimant displaces a controller's anchored credit", kind: "comment.created", issue: "TT-3", credit: controller, childHolder: child, anchored: true, claimed: true, want: []string{claimant}},
		{name: "document edit adds the current architect", kind: "artifact.human_edited", issue: "TT-3", credit: controller, childHolder: child, rootHolder: root, want: []string{controller, child}},
		{name: "current controller's document edit credit reaches only the architect", kind: "artifact.human_edited", issue: "TT-3", credit: controller, childHolder: child, activeRole: true, want: []string{child}},
		{name: "document edit does not duplicate an architect already credited", kind: "artifact.human_edited", issue: "TT-3", credit: controller, childHolder: external, rootHolder: root, want: []string{controller, external}},
		{name: "child status goes to the parent architect", kind: "child.status", issue: "TT-2", parentRoute: "role:" + role, parentHolder: parent, childHolder: child, rootHolder: root, want: []string{parent}},
		{name: "child added goes to the parent architect", kind: "child.added", issue: "TT-2", parentRoute: "session:" + controller, parentHolder: parent, childHolder: child, rootHolder: root, want: []string{controller, parent}},
		{name: "child added with current controller's session route goes only to parent architect", kind: "child.added", issue: "TT-2", parentRoute: "session:" + controller, parentHolder: parent, activeRole: true, want: []string{parent}},
		{name: "child removed goes to the parent architect", kind: "child.removed", issue: "TT-2", parentRoute: "role:" + role, parentHolder: parent, childHolder: child, rootHolder: root, want: []string{parent}},
		{name: "child status reaches the parent architect, not the live controller", kind: "child.status", issue: "TT-2", parentRoute: "role:" + role, parentHolder: parent, activeRole: true, want: []string{parent}},
		{name: "unclaimed child falls back to its root architect", kind: "comment.created", issue: "TT-3", credit: controller, rootHolder: root, want: []string{controller, root}},
		{name: "the nearer parent architect wins over the root", kind: "comment.created", issue: "TT-3", credit: controller, parentHolder: parent, rootHolder: root, want: []string{controller, parent}},
		{name: "the architect working the step wins over a newer holder", kind: "comment.created", issue: "TT-3", credit: controller, childHolder: external, workingChild: true, want: []string{controller, child}},
		{name: "public child can reach an architect across projects", kind: "comment.created", issue: "TT-3", credit: controller, rootHolder: root, crossProject: "public", want: []string{controller, root}},
		{name: "private child cannot reach an architect across projects", kind: "comment.created", issue: "TT-3", credit: controller, rootHolder: root, crossProject: "private", want: []string{controller}},
		{name: "private child reaches neither current controller nor foreign architect", kind: "comment.created", issue: "TT-3", credit: controller, rootHolder: root, activeRole: true, crossProject: "private", want: nil},
		{name: "no architect adds no destination", kind: "comment.created", issue: "TT-3", credit: controller, want: []string{controller}},
		{name: "a non-controller credit adds no architect", kind: "comment.created", issue: "TT-3", credit: external, childHolder: child, rootHolder: root, want: []string{external}},
		{name: "role claim identifies a controller without a Dispatch binding", kind: "comment.created", issue: "TT-3", credit: controller, childHolder: child, activeRole: true, want: []string{child}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "TT-1", nil)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := rig.database.Pool.Exec(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			var route *string
			if tc.parentRoute != "" {
				route = &tc.parentRoute
			}
			exec(`insert into issues (key, project_key, number, title, parent_key, route, created_by, rank)
			      values ('TT-2', 'TT', 2, 'Parent', 'TT-1', $1, '{"kind":"user","id":"alice"}', 'V'),
			             ('TT-3', 'TT', 3, 'Child', 'TT-2', null, '{"kind":"session","id":"ses_old_controller"}', 'W')`, route)
			rootKey := "TT-1"
			if tc.crossProject != "" {
				exec(`update projects set visibility = $1 where key = 'TT'`, tc.crossProject)
				exec(`insert into projects (key, name, default_assignee) values ('ZZ', 'Other project', 'alice')`)
				exec(`insert into issues (key, project_key, number, title, created_by, rank)
				      values ('ZZ-1', 'ZZ', 1, 'Root', '{"kind":"user","id":"alice"}', 'X')`)
				exec(`update issues set parent_key = 'ZZ-1' where key = 'TT-2'`)
				rootKey = "ZZ-1"
			}
			for key, holder := range map[string]string{rootKey: tc.rootHolder, "TT-2": tc.parentHolder, "TT-3": tc.childHolder} {
				if holder != "" {
					exec(`insert into issue_role_holders (issue_key, role, session) values ($1, 'architect', $2)`, key, holder)
				}
			}
			if tc.workingChild {
				exec(`insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
				      values ('TT-3', 'architect', $1, 'working-claim', true, now() - interval '1 minute')`, child)
			}
			if tc.claimed {
				claimIssue(t, rig.database, tc.issue, model.Actor{Kind: "session", ID: claimant})
			}
			if tc.activeRole {
				rig.claim(t, role, controller, session.SessionEntry{Delivery: session.DeliveryConsumer})
			} else {
				exec(`insert into project_controllers (project_key, publication_revision) values ('TT', 2)`)
				appendEvent(t, rig.database, rig.broker, model.Event{
					ProjectKey: new("TT"), Type: "project.controller_changed", Actor: person,
					Payload: map[string]any{"previous_session": controller, "session": nil},
				})
				if rig.roleClaim(t, role).HolderSessionID != "" {
					t.Fatal("controller role must be unclaimed")
				}
			}

			payload := map[string]any{"child_key": "TT-3", "from": "todo", "to": "in_progress"}
			actor := model.Actor{Kind: "session", ID: "ses_child_worker"}
			var event model.Event
			if tc.credit != "" {
				actor = person
				writer := model.Actor{Kind: "session", ID: tc.credit}
				if tc.kind == "comment.created" {
					spec := seedDocument(t, rig.database, &tc.issue, "spec", writer, []model.Actor{writer})
					if !tc.anchored {
						exec(`update artifacts set is_primary = true where id = $1`, spec)
					}
					payload = map[string]any{"id": "00000000-0000-0000-0000-000000000001", "body": "Review the spec."}
					if tc.anchored {
						payload["anchor"] = anchorOn(spec)
					}
				} else {
					credited := []model.Actor{writer}
					if tc.childHolder == external {
						credited = append(credited, model.Actor{Kind: "session", ID: external})
					}
					spec := seedDocument(t, rig.database, &tc.issue, "spec", person, credited, []model.Actor{person})
					event = sweepCreditedEdit(t, rig, spec, person)
				}
			}
			if event.ID == 0 {
				event = appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: &tc.issue, Type: tc.kind, Actor: actor, Payload: payload})
			}
			deps := rig.deps()
			outbox := holding(t, deps)
			outbox.scan(t.Context(), unfenced{})
			outbox.scan(t.Context(), unfenced{})
			if publishedAt(t, rig.database, event.ID) == nil {
				attempts, failure, _ := eventState(t, rig.database, event.ID)
				t.Fatalf("event %d not published: %d attempts, %s", event.ID, attempts, publishFailure(failure))
			}
			for _, id := range []string{root, parent, child, controller, external, claimant} {
				want := uint64(0)
				if slices.Contains(tc.want, id) {
					want = 1
				}
				subject := contracts.LegacyAgentSubject(id)
				if got := storedCopies(t, rig.client, subject); got != want {
					t.Errorf("%s got %d copies, want %d", subject, got, want)
					continue
				}
				if want == 0 {
					continue
				}
				msg, err := rig.client.JS().GetLastMsg(bus.Stream, subject)
				if err != nil {
					t.Fatal(err)
				}
				var item contracts.Envelope
				if err := json.Unmarshal(msg.Data, &item); err != nil {
					t.Fatal(err)
				}
				if item.SourceEventID != fmt.Sprint(event.ID) {
					t.Errorf("%s got event %s, want %d", subject, item.SourceEventID, event.ID)
				}
			}
			if tc.parentRoute == "role:"+role {
				if kept := keptCopies(t, rig.client, role); len(kept) != 0 {
					t.Errorf("controller role kept %+v, want no child copies", kept)
				}
			}
			answers, err := SelectWriteDestinations(t.Context(), deps, []int64{event.ID})
			if err != nil {
				t.Fatal(err)
			}
			var recipients []string
			for _, recipient := range answers[0].Items {
				if recipient.Kind != "session" {
					t.Errorf("unexpected recipient: %+v", recipient)
					continue
				}
				recipients = append(recipients, recipient.ID)
				if recipient.ID == root && tc.crossProject == "public" && recipient.VisibilityProject != "ZZ" {
					t.Errorf("cross-project architect recipient = %+v, want visibility project ZZ", recipient)
				}
			}
			slices.Sort(recipients)
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(recipients, want) {
				t.Errorf("write answer session recipients = %v, want %v", recipients, want)
			}
		})
	}
}

func sweepCreditedEdit(t *testing.T, rig *roleRig, spec string, person model.Actor) model.Event {
	t.Helper()
	ctx := t.Context()
	actor, err := json.Marshal(person)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update artifact_versions set markdown = 'New text.' where artifact_id = $1 and number = 2
	`, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
		values ($1, 1, 2, jsonb_build_array($2::text), $3, now())
	`, spec, person.ID, actor); err != nil {
		t.Fatal(err)
	}
	events, unsubscribe := rig.broker.Subscribe()
	defer unsubscribe()
	leases := storetest.Leases(t, rig.database.Pool)
	service := docs.New(docs.Deps{Store: rig.database, Events: rig.broker})
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		defer close(done)
		service.RunEditNotices(ctx, leases, nil)
	}()
	defer func() {
		cancel()
		<-done
		if err := service.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut down the edit sweep's document service: %v", err)
		}
	}()
	event := testwait.Receive(t, "the settled edit event", events)
	edit, ok := event.Payload.(model.ArtifactHumanEditedEventPayload)
	if event.Type != "artifact.human_edited" || !ok || edit.ArtifactID != spec || edit.FromVersion != 1 || edit.ToVersion != 2 || !strings.Contains(edit.Diff, "+New text.") {
		t.Fatalf("edit notice does not carry the changed spec: %#v", event.Payload)
	}
	return event
}
