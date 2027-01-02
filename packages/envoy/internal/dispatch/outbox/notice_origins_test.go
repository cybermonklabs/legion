package outbox

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const originQuestion = "HiddenSessionClause"

type originQuestions struct {
	storetest.StatementArgsRecorder
	fail bool
}

func (q *originQuestions) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = q.StatementArgsRecorder.TraceQueryStart(ctx, conn, data)
	if !q.fail || !strings.Contains(data.SQL, originQuestion) {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func originOf(session string) model.ActorOrigin {
	return model.ActorOrigin{SessionTitle: "title of " + session, Cwd: "/folder/" + session, Machine: "machine-" + session}
}

func placedAgent(session string, project *string) model.Actor {
	return model.Actor{Kind: "session", ID: session, Project: project, Origin: new(originOf(session))}
}

func checkOrigin(t *testing.T, frame, session string, hidden bool) {
	t.Helper()
	if !strings.Contains(frame, `"id":"`+session+`"`) {
		t.Errorf("the frame does not name %s: %s", session, frame)
	}
	origin := originOf(session)
	for _, place := range []string{origin.SessionTitle, origin.Cwd, origin.Machine} {
		if strings.Contains(frame, place) == hidden {
			t.Errorf("the frame holds %q = %t, want %t: %s", place, !hidden, hidden, frame)
		}
	}
}

func seedOtherProject(t *testing.T, database *store.Store, visibility string, placed ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(),
		`insert into projects (key, name, default_assignee, visibility) values ('OTHER', 'Other', 'alice', $1)`, visibility); err != nil {
		t.Fatalf("create the other project: %v", err)
	}
	for _, statement := range placed {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("place an agent: %s: %v", statement, err)
		}
	}
}

func TestANoticeLeavesWithoutTheOriginOfAnAgentOfAPrivateProject(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, visibility string
		fail, byLookup   bool
		hidden           []string
		questions        int
	}{
		{name: "while a project is private", visibility: "private", hidden: []string{"several", "none", "visitor"}, questions: 1},
		{name: "while a project is private, with no recorded recipient", visibility: "private", byLookup: true, hidden: []string{"several", "none", "visitor"}, questions: 1},
		{name: "while the question fails", visibility: "private", fail: true, hidden: []string{"several", "none", "elsewhere", "visitor", "member"}, questions: 1},
		{name: "while no project is private", visibility: "public"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "TT-1", nil)
			seedOtherProject(t, database, test.visibility,
				`insert into agent_sessions (id, target_project_keys) values ('several', '{TT,OTHER}')`,
				`insert into session_projects (session_id, project_key) values ('none', 'OTHER'), ('visitor', 'OTHER'), ('member', 'OTHER'), ('member', 'TT'), ('elsewhere', 'TT')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
				 values ('OTHER-1', 'OTHER', 1, 'Other issue', '{"kind":"user","id":"alice"}', 'U')`)
			several, none, elsewhere := placedAgent("several", nil), placedAgent("none", nil), placedAgent("elsewhere", nil)
			visitor, member := placedAgent("visitor", new("TT")), placedAgent("member", new("OTHER"))
			released := func(issue string, holder model.Actor) model.Event {
				return model.Event{IssueKey: &issue, Type: "issue.released", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueClaimEventPayload{
					Key: issue, Reason: "forced", Previous: &model.IssueClaim{Actor: holder, At: fixtureTime},
				}}
			}
			broker := events.NewBroker()
			if test.byLookup {
				broker.LeaveRecipients()
			}
			written := appendEvents(t, database, broker,
				released("TT-1", several),
				model.Event{IssueKey: new("TT-1"), Type: "issue.claimed", Actor: none, Payload: model.IssueClaimEventPayload{
					Key: "TT-1", Reason: "takeover",
					Claim:    &model.IssueClaim{Actor: none, At: fixtureTime},
					Previous: &model.IssueClaim{Actor: elsewhere, At: fixtureTime},
				}},
				model.Event{IssueKey: new("TT-1"), Type: "issue.claimed", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueClaimEventPayload{
					Key: "TT-1", Reason: "takeover",
					Claim:    &model.IssueClaim{Actor: none, At: fixtureTime},
					Previous: &model.IssueClaim{Actor: elsewhere, At: fixtureTime},
				}},
				released("TT-1", elsewhere), released("TT-1", visitor), released("TT-1", member), released("OTHER-1", none),
				model.Event{IssueKey: new("TT-1"), Type: "issue.claimed", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueClaimEventPayload{
					Key: "TT-1", Reason: "takeover",
					Claim:    &model.IssueClaim{Actor: elsewhere, At: fixtureTime},
					Previous: &model.IssueClaim{Actor: none, At: fixtureTime},
				}},
			)
			fromNone := written[len(written)-1].ID
			var recorded bool
			if err := database.Pool.QueryRow(t.Context(),
				`select exists (select from event_recipients where event_id = $1 and addressee = 'none' and at_commit)`, fromNone).Scan(&recorded); err != nil {
				t.Fatalf("read the recipients that the write recorded: %v", err)
			}
			if recorded == test.byLookup {
				t.Fatalf("the write recorded the session whose claim ended as a recipient = %t, want %t", recorded, !test.byLookup)
			}
			agents := [][]string{{"several"}, {"none", "elsewhere"}, {"none", "elsewhere"}, {"elsewhere"}, {"visitor"}, {"member"}, {"none"}, {"elsewhere", "none"}}

			questions := &originQuestions{fail: test.fail}
			publisher := &recordingPublisher{}
			deps := Deps{Store: tracedStore(t, database, questions), Publisher: publisher, OwnSubjectEvents: wholeOwnSubjects}
			batch, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance)
			if err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			if batch.published != len(written) {
				t.Errorf("the batch published %d events, want %d", batch.published, len(written))
			}
			if asked := len(questions.Matching(originQuestion)); asked != test.questions {
				t.Errorf("the batch asked %d times which agents work in a private project, want %d", asked, test.questions)
			}

			frames, asked, reachedNone := map[string][]string{}, map[string]string{}, false
			for _, item := range publisher.all() {
				if strings.HasPrefix(item.Topic, contracts.DispatchIssueSubject("TT", "TT-1", "")) || strings.HasPrefix(item.Topic, contracts.DispatchIssueSubject("OTHER", "OTHER-1", "")) {
					asked[item.SourceEventID] = item.Payload
					continue
				}
				frames[item.SourceEventID] = append(frames[item.SourceEventID], item.Payload)
				reachedNone = reachedNone || item.SourceEventID == strconv.FormatInt(fromNone, 10) && item.Topic == contracts.LegacyAgentSubject("none")
			}
			if !reachedNone {
				t.Errorf("the session whose claim event %d ends got no copy of it", fromNone)
			}
			ids := make([]int64, len(written))
			for index, event := range written {
				ids[index] = event.ID
			}
			stored, err := readEvents(t.Context(), Deps{Store: database}, ids)
			if err != nil {
				t.Fatalf("read the stored events: %v", err)
			}
			for index, event := range stored {
				sent := frames[strconv.FormatInt(event.event.ID, 10)]
				if len(sent) == 0 {
					t.Errorf("event %d reached nobody", event.event.ID)
				}
				whole, err := envelope(event.event, event.slug, nil)
				if err != nil {
					t.Fatalf("build the envelope of event %d: %v", event.event.ID, err)
				}
				if onItsIssue := asked[strconv.FormatInt(event.event.ID, 10)]; onItsIssue != whole.Payload {
					t.Errorf("for the subject of its issue, the server was asked what to tell of event %d as\n%s\nwant the whole event\n%s", event.event.ID, onItsIssue, whole.Payload)
				}
				cut := false
				for _, session := range agents[index] {
					hidden := slices.Contains(test.hidden, session) && (test.fail || event.event.Project != "OTHER")
					cut = cut || hidden
					for _, frame := range sent {
						checkOrigin(t, frame, session, hidden)
					}
					checkOrigin(t, whole.Payload, session, false)
				}
				for _, frame := range sent {
					if want := event.protected.AddTo(whole.Payload); !cut && frame != want {
						t.Errorf("event %d went out as\n%s\nwant the whole event\n%s", event.event.ID, frame, want)
					}
				}
			}
		})
	}
}

func TestACopyKeptAgainIsCutAndNamesTheHiddenProjectsOfItsOwnMoment(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "notice-origins"
	seedIssue(t, rig.database, "TT-1", new("role:"+role))
	event := appendEvents(t, rig.database, rig.broker, model.Event{
		IssueKey: new("TT-1"), Type: "issue.claimed", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueClaimEventPayload{
			Key: "TT-1", Reason: "takeover", Claim: &model.IssueClaim{Actor: placedAgent("kept", nil), At: fixtureTime},
		},
	})[0]
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	first := newestCopyOf(t, rig, role, event.ID)
	whole := envelopeOf(t, first).Payload
	checkOrigin(t, whole, "kept", false)
	if strings.Contains(whole, "protected_projects") {
		t.Errorf("the first copy names hidden projects while every project is public: %s", whole)
	}

	seedOtherProject(t, rig.database, "private",
		`insert into session_projects (session_id, project_key) values ('kept', 'OTHER')`)
	setStoredEvent(t, rig.database, event.ID, `target_project_keys = '{OTHER}', copied_project_keys = '{}'`)
	expire(t, rig.client, role, first)
	outbox.passKeptExpiries(t.Context(), unfenced{})
	again := newestCopyOf(t, rig, role, event.ID)
	if again.Sequence == first.Sequence {
		t.Fatalf("role %s's kept lane holds no copy after the one at %d", role, first.Sequence)
	}
	cut := envelopeOf(t, again).Payload
	checkOrigin(t, cut, "kept", true)
	if !strings.HasSuffix(cut, `,"protected_projects":["OTHER"]}`) {
		t.Errorf("the copy kept again is %s, want it to name the project OTHER as its last member", cut)
	}
}
