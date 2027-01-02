package outbox

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	limitedPerson = `insert into people (email, member_kind) values ('limited', 'restricted')`
	commentBlocks = `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
		select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', '', body, 1, created_at from comments`
)

func quotedComment(t *testing.T, database *store.Store, author model.Actor) *model.ReplyBlock {
	t.Helper()
	return &model.ReplyBlock{Node: "comment/" + seedThreadComment(t, database, "T-1", "", author, nil) + "#b1", BlockID: "b1", Text: "In the thread."}
}

func TestACopyOfALimitedMembersEventGoesOnlyToLoginsThatNameItsProject(t *testing.T) {
	t.Parallel()
	const (
		otherPrivate = `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`
		ofTheLogin   = `,"protected_projects":["login:TT"]`
	)
	alice, limited := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "Limited"}
	dispatch := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	agentOf := func(owner *string) model.Actor {
		return model.Actor{Kind: "session", ID: "the-writer", Owner: owner}
	}
	const asker = "the-asker"
	ofLimited := model.Actor{Kind: "session", ID: asker, Owner: new("limited")}
	for _, test := range []struct {
		name            string
		actor           model.Actor
		states          []string
		small, recorded bool
		askedFor        string
		answer          string
		replaced        string
		resolves        *model.Actor
		quotes          *model.Actor
		askerGets       bool
		everyoneFull    bool
		onTopic, direct string
	}{
		{name: "a full member", actor: alice},
		{name: "a full member, and the write recorded who gets a copy", actor: alice, recorded: true},
		{name: "a limited member", actor: limited, onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a limited member, and only a small copy fits", actor: limited, small: true, onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a limited member, and the write recorded who gets a copy", actor: limited, recorded: true, onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a limited member, and both projects are private", actor: limited, states: []string{projectClosed, otherPrivate},
			onTopic: ofTheLogin, direct: `,"protected_projects":["OTHER","TT","login:TT"]`},
		{name: "an agent of a full member", actor: agentOf(new("alice"))},
		{name: "an agent of a limited member", actor: agentOf(new("limited")), onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "an agent of nobody known", actor: agentOf(nil)},
		{name: "Dispatch after a full member's write", actor: dispatch.After(alice)},
		{name: "Dispatch after a limited member's write", actor: dispatch.After(limited), onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "Dispatch after a write of a limited member's agent", actor: dispatch.After(agentOf(new("limited"))), onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "Dispatch after nobody's write", actor: dispatch},
		{name: "a limited member, about a question of their agent", actor: limited, askedFor: "limited", onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, about a question of a limited member's agent", actor: alice, askedFor: "limited", askerGets: true, onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, whose answer replaces a limited member's", actor: alice, askedFor: "alice", answer: "alice", replaced: "Limited", askerGets: true,
			onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, who brings a limited member's answer back", actor: alice, askedFor: "alice", answer: "Limited", onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, who resolves a limited member's comment", actor: alice, resolves: &limited, onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, who resolves a comment of a limited member's agent", actor: alice, askedFor: "limited", resolves: &ofLimited, askerGets: true,
			onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, who quotes a limited member's comment", actor: alice, quotes: &limited, onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, who quotes a comment of a limited member's agent", actor: alice, askedFor: "limited", quotes: &ofLimited, askerGets: true,
			onTopic: ofTheLogin, direct: ofTheLogin},
		{name: "a full member, who resolves a full member's comment that quotes another", actor: alice, resolves: &alice, quotes: &alice},
		{name: "a person, while nobody is limited", actor: limited, everyoneFull: true},
		{name: "Dispatch after a person's write, while nobody is limited", actor: dispatch.After(limited), everyoneFull: true},
		{name: "a person whose answer replaces another one's, while nobody is limited", actor: alice, askedFor: "alice", answer: "alice", replaced: "Limited",
			askerGets: true, everyoneFull: true},
		{name: "a person who quotes an agent's comment about its question, while nobody is limited", actor: alice, askedFor: "limited", quotes: &ofLimited,
			askerGets: true, everyoneFull: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", new("role:reviewer"))
			seedOtherProject(t, database, "public")
			placeSessions(t, database, map[string][]string{
				"with-login":    {`insert into agent_sessions (id, person, target_project_keys) values ($1, 'alice', '{OTHER,TT}')`},
				"without-login": {`insert into agent_sessions (id, person, target_project_keys) values ($1, 'alice', '{OTHER}')`},
				asker: {
					`insert into agent_sessions (id, person, target_project_keys) values ($1, '` + cmp.Or(test.askedFor, "alice") + `', '{OTHER}')`,
					`insert into session_owners (session_id, login) values ($1, '` + cmp.Or(test.askedFor, "alice") + `')`,
				},
			})
			author := alice
			if test.askedFor != "" {
				author = model.Actor{Kind: "session", ID: asker, Owner: new(test.askedFor)}
			}
			ask := seedAsk(t, database, "T-1", author, "Which way?")
			person := limitedPerson
			if test.everyoneFull {
				person = `insert into people (email, member_kind) values ('limited', 'full')`
			}
			execAll(t, database, person,
				`insert into project_access (project_key, principal_kind, principal, added_by) values ('TT', 'person', 'limited', '{"kind":"user","id":"alice"}')`,
				`insert into ask_followers (ask_id, session_id) select id, unnest('{with-login,without-login}'::text[]) from asks`)
			broker := events.NewBroker()
			if !test.recorded {
				broker.LeaveRecipients()
			}
			said := func(login, text string) *model.AskAnswer {
				if login == "" {
					return nil
				}
				return &model.AskAnswer{User: login, Selected: []string{}, Text: &text, At: fixtureTime}
			}
			var event model.Event
			if test.answer != "" {
				answered := answeredPayload(model.Ask{ID: ask, IssueKey: new("T-1"), Author: author, Question: "Which way?", State: "answered", Answer: said(test.answer, "Left.")})
				answered.PreviousAnswer = said(test.replaced, "Right.")
				event = appendEvent(t, database, broker, model.AskAnswered.New(model.Event{IssueKey: new("T-1")}, test.actor, answered))
			} else {
				kind, commenter := "comment.created", test.actor
				if test.resolves != nil {
					kind, commenter = "comment.resolved", *test.resolves
				}
				comment := model.Comment{ID: seedThreadComment(t, database, "T-1", "", commenter, nil), IssueKey: new("T-1"), Author: commenter, AskID: &ask}
				if test.quotes != nil {
					comment.ReplyBlock = quotedComment(t, database, *test.quotes)
				}
				execAll(t, database, commentBlocks)
				refstest.SeedEditions(t, database.Pool)
				event = appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: kind, Actor: test.actor, Payload: model.CommentEventPayload{Comment: comment},
				})
			}
			setStoredEvent(t, database, event.ID, `target_project_keys = '{OTHER}', copied_project_keys = '{}'`)
			execAll(t, database, test.states...)

			publisher := &recordingPublisher{}
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher, OwnSubjectEvents: wholeOwnSubjects})
			answers, err := SelectWriteDestinations(t.Context(), t.Context, deps, []int64{event.ID})
			if err != nil || len(answers) != 1 {
				t.Fatalf("the writer got %d answers and the error %v, want one answer", len(answers), err)
			}
			if test.small {
				deps.Publisher = smallCopyPublisher{publisher}
			}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}

			sent := payloadsByTopic(publisher)
			onIssue := sent[contracts.DispatchIssueSubject("TT", "T-1", event.Type)]
			whole, marked := strings.CutSuffix(onIssue, test.onTopic+"}")
			if !marked || strings.Contains(whole, "protected_projects") || strings.Contains(whole, "payload_omitted") != test.small {
				t.Fatalf("the issue's subject took %q, want the event with its payload left out %t and %q at its end", onIssue, test.small, test.onTopic)
			}
			reached := []string{"with-login", "without-login"}
			role := model.WriteRecipient{Kind: model.RecipientKindRole, ID: "reviewer", State: "routed", SessionID: new(roleHolder)}
			if test.onTopic != "" {
				reached, role.State, role.SessionID = []string{"with-login"}, "will_keep", nil
			}
			want := map[string]string{}
			for _, session := range reached {
				want[contracts.LegacyAgentSubject(session)] = whole + test.direct + "}"
			}
			if test.askerGets {
				own := whole + "}"
				if test.replaced != "" && !test.everyoneFull {
					own = model.WithoutPreviousAnswer(own)
				}
				want[contracts.LegacyAgentSubject(asker)] = own
				reached = append([]string{asker}, reached...)
			}
			var roles []model.WriteRecipient
			if test.actor.Kind == "user" {
				want[roleTopic], roles = whole+test.direct+"}", []model.WriteRecipient{role}
			}
			for topic, payload := range want {
				if sent[topic] != payload {
					t.Errorf("%s took\n%s\nwant\n%s", topic, sent[topic], payload)
				}
			}
			if got := sessionsReached(publisher, event.ID); !slices.Equal(got, reached) {
				t.Errorf("the event reached %q, want %q", got, reached)
			}
			if got := sessionsNamed(answers); !slices.Equal(got, reached) {
				t.Errorf("the event's writer is told %q, want %q", got, reached)
			}
			var told []model.WriteRecipient
			for _, recipient := range answers[0].Items {
				if recipient.Kind == model.RecipientKindRole {
					told = append(told, recipient)
				}
			}
			if !reflect.DeepEqual(told, roles) {
				t.Errorf("the event's writer is told of the role %+v, want %+v", told, roles)
			}
		})
	}
}

func TestAnEventCountsEachWriterWhoseWordsItShows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice, limited := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "limited"}
	first, second := model.Actor{Kind: "session", ID: "first", Owner: new("limited")}, model.Actor{Kind: "session", ID: "second", Owner: new("limited")}
	third, untied := model.Actor{Kind: "session", ID: "third", Owner: new("alice")}, model.Actor{Kind: "session", ID: "untied", Owner: new("limited")}
	ofAlice, ofSecond := seedAsk(t, database, "T-1", alice, "Which way?"), seedAsk(t, database, "T-1", second, "Which way?")
	reworded, edited := seedAsk(t, database, "T-1", third, "Which way?"), seedThreadComment(t, database, "T-1", "", third, nil)
	moved := seedMessage(t, database, "T-1", third, "In the thread.", nil)
	comment := func(author model.Actor, ask *string, quoted *model.ReplyBlock) model.CommentEventPayload {
		return model.CommentEventPayload{Comment: model.Comment{
			ID: seedThreadComment(t, database, "T-1", "", author, nil), IssueKey: new("T-1"), Author: author, AskID: ask, ReplyBlock: quoted,
		}}
	}
	part := func(ask, block string) *model.ReplyBlock {
		return &model.ReplyBlock{Node: "ask/" + ask + "#" + block, BlockID: block, Text: "Which way?"}
	}
	replyTo := func(author model.Actor) model.MessageEventPayload {
		answered := seedMessage(t, database, "T-1", author, "A message.", nil)
		return model.MessageEventPayload{ReplyBody: "A message.", Message: model.Message{
			ID: seedMessage(t, database, "T-1", alice, "A reply.", &answered), IssueKey: new("T-1"), Author: alice, Body: "A reply.", InReplyTo: &answered,
		}}
	}
	broker := events.NewBroker()
	feedOf := func(writer model.Actor) model.ControllerFeedEventPayload {
		told := appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "issue.updated", Actor: writer, Payload: model.IssueEventPayload{Changed: []string{"title"}},
		})
		return model.ControllerFeedEventPayload{Project: "TT", Write: model.ControllerFeedWrite{EventType: told.Type, EventID: told.ID, Actor: writer}}
	}
	here := []string{"TT"}
	tests := []struct {
		name, kind string
		payload    any
		login      []string
		own        map[string][]string
	}{
		{"a suggestion of a limited member", "suggestion.accepted", comment(limited, nil, nil), here, nil},
		{"a suggestion of an agent", "suggestion.rejected", comment(first, nil, nil), here, map[string][]string{"first": nil}},
		{"a comment of an agent about the question of another", "comment.reopened", comment(first, &ofSecond, nil), here,
			map[string][]string{"first": here, "second": here}},
		{"a comment about an agent's question that a limited member changed last", "comment.created", comment(alice, &reworded, nil), here,
			map[string][]string{"third": here}},
		{"a comment that quotes a limited member's", "comment.created", comment(alice, nil, quotedComment(t, database, limited)), here, nil},
		{"a comment that quotes an agent's", "comment.created", comment(alice, nil, quotedComment(t, database, first)), here, map[string][]string{"first": nil}},
		{"a comment that quotes an agent's, which a limited member's token changed in the agent's name", "comment.created",
			comment(alice, nil, &model.ReplyBlock{Node: "comment/" + edited + "#b1", BlockID: "b1", Text: "In the thread."}), here, map[string][]string{"third": here}},
		{"a comment that quotes an agent's, which was made from a message that a limited member's token changed in the agent's name", "comment.created",
			comment(alice, nil, &model.ReplyBlock{Node: "comment/" + moved + "#b1", BlockID: "b1", Text: "In the thread."}), here, map[string][]string{"third": here}},
		{"a comment that quotes a full member's", "comment.created", comment(alice, nil, quotedComment(t, database, alice)), nil, nil},
		{"a comment that quotes an agent's question", "comment.created", comment(alice, nil, part(ofSecond, "question")), here, map[string][]string{"second": nil}},
		{"a comment that quotes a full member's question", "comment.created", comment(alice, nil, part(ofAlice, "question")), nil, nil},
		{"a comment that quotes a limited member's answer", "comment.created", comment(alice, nil, part(ofAlice, "answer")), here, nil},
		{"a reply to a limited member's message", "message.answered", replyTo(limited), here, nil},
		{"a reply to an agent's message", "message.answered", replyTo(first), here, map[string][]string{"first": nil}},
		{"a reply to a full member's message", "message.answered", replyTo(alice), nil, nil},
		{"a comment that quotes one in the name of an agent that is tied to nobody", "comment.created",
			comment(alice, nil, quotedComment(t, database, untied)), here, map[string][]string{"untied": here}},
		{"a controller's feed of a limited member's write", model.ControllerFeedEventType, feedOf(limited), here, nil},
		{"a controller's feed of a write that follows a limited member's", model.ControllerFeedEventType,
			feedOf(model.ControllerFeedActor.After(limited)), here, nil},
		{"a controller's feed of a full member's write", model.ControllerFeedEventType, feedOf(alice), nil, nil},
	}
	execAll(t, database, limitedPerson, commentBlocks,
		`insert into session_owners (session_id, login) values ('first', 'limited'), ('second', 'limited'), ('third', 'alice')`,
		`insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, made_by, changed_revision, changed_at)
		 select id, part.type, 'ask/' || id || '#' || part.type, part.position, part.type, '', question, part.made_by, 1, created_at
		 from asks cross join (values ('question', 0, null), ('answer', 1, '{"kind":"user","id":"limited"}'::jsonb)) part (type, position, made_by)`,
		`update asks set state = 'answered', answer = '{"user":"limited","selected":[],"text":"This way.","at":"2027-01-01T00:00:00Z"}' where id = '`+ofAlice+`'`,
		`update asks set edited_at = now() where id = '`+reworded+`'`,
		`update comments set edited_at = now() where id in ('`+edited+`', '`+moved+`')`)
	refstest.SeedEditions(t, database.Pool)
	reword := func(editor model.Actor) {
		appendEvent(t, database, broker, model.AskEdited.New(model.Event{IssueKey: new("T-1")}, editor,
			model.AskEditEventPayload{Ask: model.Ask{ID: reworded}, EditedBy: editor}))
	}
	reword(alice)
	reword(limited)
	appendEvent(t, database, broker, model.CommentEdited.New(model.Event{IssueKey: new("T-1")}, model.Actor{Kind: "session", ID: "third", Owner: new("limited")},
		model.CommentEventPayload{Comment: model.Comment{ID: edited, Author: third}}))
	appendEvent(t, database, broker, model.MessageEdited.New(model.Event{IssueKey: new("T-1")}, model.Actor{Kind: "session", ID: "third", Owner: new("limited")},
		model.MessageEventPayload{Message: model.Message{ID: moved, Author: third}}))
	ids := make([]int64, len(tests))
	for index, test := range tests {
		ids[index] = appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: test.kind, Actor: alice, Payload: test.payload}).ID
	}
	reword(alice)
	items, err := readEvents(t.Context(), Deps{Store: database}, ids)
	if err != nil || len(items) != len(tests) {
		t.Fatalf("read %d of %d events and the error %v", len(items), len(tests), err)
	}
	for index, test := range tests {
		if got := items[index].protected; !slices.Equal(got.Login, test.login) || !reflect.DeepEqual(got.Own, test.own) {
			t.Errorf("%s goes to a login of %v, and to the agents whose words it shows by %v, want %v and %v", test.name, got.Login, got.Own, test.login, test.own)
		}
	}
}

func TestAWakeAfterALimitedMembersEventNamesTheProjectOfTheIssueItWakes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, writer, own, woken string }{
		{name: "a full member", writer: "alice"},
		{name: "a limited member", writer: "limited", own: `,"protected_projects":["login:TT"]}`, woken: `,"protected_projects":["login:OTHER"]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedOtherProject(t, database, "public", limitedPerson,
				`insert into issues (key, project_key, number, title, created_by, rank)
				 values ('OTHER-1', 'OTHER', 1, 'Other issue', '{"kind":"user","id":"alice"}', 'U')`,
				`insert into issue_links (issue_key, kind, target_key) values ('OTHER-1', 'blocked_by', 'T-1')`)
			event := appendEvent(t, database, events.NewBroker(), model.Event{
				IssueKey: new("T-1"), Type: report.TaskChangedEvent, Actor: model.Actor{Kind: "user", ID: test.writer}, Payload: report.TaskChanged{Task: "work"},
			})

			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			sent := payloadsByTopic(publisher)
			for topic, entry := range map[string]string{
				contracts.DispatchIssueSubject("TT", "T-1", event.Type):                               test.own,
				contracts.DispatchIssueSubject("OTHER", "OTHER-1", report.TaskDependencyChangedEvent): test.woken,
			} {
				if payload := sent[topic]; payload == "" || !strings.HasSuffix(payload, entry) || strings.Contains(payload, "protected_projects") != (entry != "") {
					t.Errorf("%s took %q, want a frame that ends with %q", topic, payload, entry)
				}
			}
		})
	}
}

func TestACopyThatARoleKeepsNamesTheLoginsProjectEachTime(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "limited-writer"
	seedIssue(t, rig.database, "TT-1", new("role:"+role))
	execAll(t, rig.database, limitedPerson)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("TT-1"), Type: "issue.claimed", Actor: model.Actor{Kind: "user", ID: "limited"},
		Payload: model.IssueClaimEventPayload{
			Key: "TT-1", Reason: "takeover", Claim: &model.IssueClaim{Actor: placedAgent("kept", nil), At: fixtureTime},
		},
	})
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	first := newestCopyOf(t, rig, role, event.ID)
	expire(t, rig.client, role, first)
	outbox.passKeptExpiries(t.Context(), unfenced{})
	again := newestCopyOf(t, rig, role, event.ID)
	if again.Sequence == first.Sequence {
		t.Fatalf("role %s's kept lane holds no copy after the one at %d", role, first.Sequence)
	}
	for _, kept := range []string{envelopeOf(t, first).Payload, envelopeOf(t, again).Payload} {
		if !strings.HasSuffix(kept, `,"protected_projects":["login:TT"]}`) {
			t.Errorf("the role keeps %s, want it to name the project of the login as its last member", kept)
		}
	}
}
