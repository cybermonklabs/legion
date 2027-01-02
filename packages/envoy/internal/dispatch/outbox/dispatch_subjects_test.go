//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestEveryDispatchSubjectParsesUnderAContractsRow holds every subject Dispatch writes to a row
// of contracts.SubjectProject whose family contracts.SubjectProjectFamilies declares, read as the
// project Dispatch wrote it for, and to no empty token: the owner subjects of every event type
// (contracts.DispatchEventTypes) on an issue, a document and a
// project (Envelope, ownerSubjects), a record type's on its issue and that issue's project, which
// every record row names (readBatchSQL reads it off the issue's row, whose project_key is never
// null), the subject of a role route and of a session route (addRoute), Dispatch's form of a session's
// copy with and without a project (native.DispatchAgentSubject), the copy Dispatch's API queues for a
// session (contracts.AgentSendEnvelope), and Dispatch's start announcement (startup.Subject).
func TestEveryDispatchSubjectParsesUnderAContractsRow(t *testing.T) {
	t.Parallel()
	const project, session, role = "ACME", "s-subjects", "legion-acme-acme-1-tester"
	families := contracts.SubjectProjectFamilies()
	build := func(what, project string, subjects ...string) {
		t.Helper()
		for _, subject := range subjects {
			if !slices.ContainsFunc(families, func(family string) bool { return underFamily(subject, family) }) {
				t.Errorf("%s is %s, under no family of contracts.SubjectProjectFamilies()", what, subject)
				continue
			}
			if slices.Contains(strings.Split(subject, "."), "") {
				t.Errorf("%s is %s, which holds an empty token", what, subject)
			}
			if read, _, ok := contracts.SubjectProject(subject); !ok || read != project {
				t.Errorf("%s is %s, which contracts.SubjectProject reads as project %q (parsed %t), want %q", what, subject, read, ok, project)
			}
		}
	}
	owners := []struct {
		name  string
		event model.Event
	}{
		{name: "an issue", event: model.Event{IssueKey: new("ACME-7"), Project: project}},
		{name: "a document", event: model.Event{ArtifactID: new("00000000-0000-0000-0000-000000000040"), Project: project}},
		{name: "a project", event: model.Event{Project: project}},
	}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, owner := range owners {
			if slices.Contains(model.RecordEventTypes, eventType) && owner.event.IssueKey == nil {
				continue
			}
			event := owner.event
			event.ID, event.Type, event.CreatedAt = 1, eventType, fixtureTime
			event.Payload = map[string]any{"id": "00000000-0000-0000-0000-000000000030", "issue": "ACME-7"}
			_, subjects, err := Envelope(event, "spec")
			if err != nil {
				t.Fatalf("the envelope of a %s on %s: %v", eventType, owner.name, err)
			}
			build("one of the owner subjects of "+eventType+" on "+owner.name, project, subjects...)
		}
	}
	routed := &destinations{seen: map[string]struct{}{}}
	routeProjects := map[string]string{"role:" + role: project, "session:" + session: contracts.NoProject}
	for _, route := range []string{"role:" + role, "session:" + session} {
		if err := addRoute(routed, &route); err != nil {
			t.Fatalf("add route %s: %v", route, err)
		}
	}
	if len(routed.list) != 2 {
		t.Fatalf("the two routes added %d destinations, want 2", len(routed.list))
	}
	for _, dest := range routed.list {
		build("the destination of route "+dest.id, routeProjects[dest.id], dest.subject)
	}
	for _, formProject := range []string{project, contracts.NoProject} {
		form, err := native.DispatchAgentSubject(formProject, session)
		if err != nil {
			t.Fatalf("Dispatch's form of %s under %s: %v", session, formProject, err)
		}
		build("Dispatch's form of a session's copy", formProject, form)
	}
	build("the copy Dispatch's API queues for a session", contracts.NoProject,
		contracts.AgentSendEnvelope(session, "k", contracts.Message{Source: "dispatch", Text: "m"}).Topic)
	build("Dispatch's start announcement", contracts.NoProject, startup.Subject)
}

func TestPublishedSubjectsKeepTheirRecordedNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event model.Event
		slug  string
		want  []string
	}{
		{
			name:  "issue",
			event: model.Event{IssueKey: new("ACME-7"), Project: "ACME", Type: "comment.created"},
			want:  []string{"notifications.dispatch.issue.ACME.ACME-7.comment.created"},
		},
		{
			name:  "document",
			event: model.Event{ArtifactID: new("00000000-0000-0000-0000-000000000040"), Project: "ACME", Type: "artifact.version"},
			slug:  "spec",
			want:  []string{"notifications.dispatch.document.ACME.spec.artifact.version"},
		},
		{
			name:  "project",
			event: model.Event{Project: "ACME", Type: "project.updated"},
			want:  []string{"notifications.dispatch.project.ACME.project.updated"},
		},
		{
			name:  "record",
			event: model.Event{IssueKey: new("ACME-7"), Project: "ACME", Type: "step.recorded"},
			want:  []string{"notifications.dispatch.record.ACME.ACME-7.step.recorded"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.event.ID, row.event.CreatedAt = 1, fixtureTime
			_, got, err := Envelope(row.event, row.slug)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("%s published subjects = %q, recorded %q", row.event.Type, got, row.want)
			}
		})
	}
	for _, row := range []struct{ route, want string }{
		{"session:s-subjects", "notifications.agent.s-subjects"},
		{"role:legion-acme-controller", "notifications.role.ACME.legion-acme-controller"},
	} {
		d := &destinations{seen: map[string]struct{}{}}
		if err := addRoute(d, &row.route); err != nil {
			t.Fatal(err)
		}
		if len(d.list) != 1 {
			t.Fatalf("%s added %d destinations, want one", row.route, len(d.list))
		}
		if got := d.list[0].subject; got != row.want {
			t.Errorf("%s subject = %q, recorded %q", row.route, got, row.want)
		}
	}
	for _, row := range []struct{ target, holder, want string }{
		{"role:legion-acme-controller", "", "notifications.role.legion-acme-controller"},
		{"role:legion-acme-controller", "s-subjects", "notifications.agent.s-subjects"},
		{"session:s-subjects", "", "notifications.agent.s-subjects"},
	} {
		if got := intentKey(model.DeliveryIntent{Target: row.target, Addressee: "s-subjects"}, row.holder); got != row.want {
			t.Errorf("%s intent key with holder %q = %q, recorded %q", row.target, row.holder, got, row.want)
		}
	}
	if keptExpiryNotices != "notifications.envoy.kept.expired.>" {
		t.Errorf("kept expiry filter = %q, not its recorded name", keptExpiryNotices)
	}
	if startup.Subject != "notifications.dispatch.server.started" {
		t.Errorf("server announcement = %q, recorded notifications.dispatch.server.started", startup.Subject)
	}
}

func underFamily(subject, family string) bool {
	prefix, wildcard := strings.CutSuffix(family, ">")
	if !wildcard {
		return subject == family
	}
	return len(subject) > len(prefix) && strings.HasPrefix(subject, prefix)
}

func TestEveryRoleTopicDispatchWritesSaysTheRolesProject(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	type recordedWay struct {
		name, topic string
		write       func(t *testing.T, rig *roleRig) model.Event
	}
	recorded := []recordedWay{{"the controller feed", "notifications.role.TT.legion-tt-controller", func(t *testing.T, rig *roleRig) model.Event {
		seedProject(t, rig.database)
		return appendFeedCopy(t, rig, alice)
	}}}
	for _, named := range []struct{ role, topic string }{
		{"legion-infra-infra-9-planner", "notifications.role.INFRA.legion-infra-infra-9-planner"},
		{"lead-reviewer", "notifications.role._.lead-reviewer"},
	} {
		recorded = append(recorded,
			recordedWay{"an event's route to " + named.role, named.topic, func(t *testing.T, rig *roleRig) model.Event {
				return rig.routedEvent(t, "T-1", named.role, alice)
			}},
			recordedWay{"an answer that names " + named.role, named.topic, func(t *testing.T, rig *roleRig) model.Event {
				seedIssue(t, rig.database, "T-1", nil)
				const question = "Who reviews it?"
				ask := model.Ask{
					ID:       seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, question),
					IssueKey: new("T-1"), Question: question, State: "answered",
					Answer: &model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("The role does."), At: fixtureTime},
				}
				return appendEvent(t, rig.database, rig.broker, model.Event{
					IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
					Payload: model.AskAnsweredEventPayload{
						AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""),
						NamedTargets:    []string{"role:" + named.role},
					},
				})
			}},
		)
		t.Run("a message kept again for "+named.role, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			rig.routedEvent(t, "T-1", named.role, alice)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, named.role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies after the scan, want one", named.role, len(lane))
			}
			expire(t, rig.client, named.role, lane[0])
			outbox.passKeptExpiries(ctx, unfenced{})
			if got, want := topicsOf(keptCopies(t, rig.client, named.role)), []string{named.topic, named.topic}; !slices.Equal(got, want) {
				t.Fatalf("role %s's kept lane holds copies on %v, want the first keep and the keep again on %v", named.role, got, want)
			}
		})
		t.Run("the listener's publish route for "+named.role, func(t *testing.T) {
			t.Parallel()
			if got := publishedRoleTopic(t, named.role); got != named.topic {
				t.Fatalf("Dispatch's publish for role %s names %s, want %s", named.role, got, named.topic)
			}
		})
	}
	for _, way := range recorded {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, refused %t", way.name, refused), func(t *testing.T) {
				t.Parallel()
				rig := &roleRig{database: storetest.Open(t), broker: events.NewBroker()}
				event := way.write(t, rig)
				publisher := &refusingPublisher{attempts: map[string]int{}}
				wantReached, wantRefused := []string{way.topic}, []string{}
				if refused {
					publisher.refuse = way.topic
					wantReached, wantRefused = wantRefused, wantReached
				}

				holding(t, withHeldRoles(Deps{Store: rig.database, Publisher: publisher, Broker: rig.broker})).scan(context.Background(), unfenced{})

				attempts, _ := publisher.snapshot()
				if got := roleTopicsAmong(maps.Keys(attempts)); !slices.Equal(got, []string{way.topic}) {
					t.Errorf("the role's envelope went on %v, want %s alone", got, way.topic)
				}
				row := readRefusedRow(t, rig.database, event.ID)
				if got := roleTopicsAmong(slices.Values(row.destinations)); !slices.Equal(got, wantReached) {
					t.Errorf("published_destinations hold the role topics %v, want %v", got, wantReached)
				}
				if got := roleTopicsAmong(maps.Keys(row.refused)); !slices.Equal(got, wantRefused) {
					t.Errorf("refused_destinations hold the role topics %v, want %v", got, wantRefused)
				}
			})
		}
	}
}

func roleTopicsAmong(subjects iter.Seq[string]) []string {
	var topics []string
	for subject := range subjects {
		if strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
			topics = append(topics, subject)
		}
	}
	return topics
}
