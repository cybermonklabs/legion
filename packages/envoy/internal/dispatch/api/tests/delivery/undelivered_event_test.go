//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAnUndeliveredEventIsNamedByItsReference(t *testing.T) {
	t.Parallel()
	issue, document := new("T-1"), new("0b5a2f3e-0c57-4f0e-9a39-5b8f6f1d2c44")
	writtenAt := time.Date(2026, 12, 27, 21, 15, 40, 0, time.UTC)
	spec := *conversations.NewUndeliveredDocumentForTest(core.UndeliveredDocumentFieldsForTest{Id: document, IssueKey: issue, Project: "TT", Slug: "spec", Kind: "doc", Primary: true})
	notes := *conversations.NewUndeliveredDocumentForTest(core.UndeliveredDocumentFieldsForTest{Id: document, Project: "TT", Slug: "notes-md", Kind: "doc"})
	long := *conversations.NewUndeliveredDocumentForTest(core.UndeliveredDocumentFieldsForTest{Id: document, Project: "TT", Slug: strings.Repeat("a", 5000), Kind: "doc"})
	for _, row := range []struct {
		name  string
		event conversations.UndeliveredEventForTest
		want  string
	}{
		{"an issue's comment", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "comment.created", IssueKey: issue, PostID: "c1"}), "`comment.created` about dispatch://T-1/comment/c1"},
		{"an issue's suggestion", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "suggestion.accepted", IssueKey: issue, PostID: "c2"}), "`suggestion.accepted` about dispatch://T-1/comment/c2"},
		{"an issue's answer", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "ask.answered", IssueKey: issue, PostID: "a1"}), "`ask.answered` about dispatch://T-1/ask/a1"},
		{"a project document's comment", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "comment.created", ArtifactID: document, PostID: "c3", Document: notes}),
			"`comment.created` about dispatch://TT/artifact/notes-md/comment/c3"},
		{"a comment on an issue's document", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "comment.created", IssueKey: issue, PostID: "c4", Document: spec}), "`comment.created` about dispatch://T-1/comment/c4"},
		{"an issue's document", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "artifact.version", IssueKey: issue, Document: spec}), "`artifact.version` about the document dispatch://T-1/spec"},
		{"a project's document", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "artifact.version", ArtifactID: document, Document: notes}),
			"`artifact.version` about the document dispatch://TT/artifact/notes-md"},
		{"an issue's event with no reference", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "issue.updated", IssueKey: issue, WrittenAt: writtenAt}),
			"`issue.updated` about this issue, written at 2026-12-27 21:15 UTC,"},
		{"a project document's event with no reference", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "artifact.renamed", ArtifactID: document, WrittenAt: writtenAt}),
			"`artifact.renamed` about this document, written at 2026-12-27 21:15 UTC,"},
		{"a reference too long to write", *conversations.NewUndeliveredEventForTest(conversations.UndeliveredEventFieldsForTest{EventType: "artifact.version", ArtifactID: document, Document: long}),
			"`artifact.version` about the document with id " + *document},
	} {
		if got := conversations.UndeliveredEventNameForTest(row.event); got != row.want {
			t.Errorf("%s is named %.200s, want %s", row.name, got, row.want)
		}
	}
}

// undeliveredRole is a role whose send ended, on an issue or a document of project TEST. In want, WHAT is what was sent, BEGAN when it began and TIME a time. hidden says that the comment and its
// event hold the role's name nowhere.
type undeliveredRole struct {
	name, role string
	onDocument bool
	known      rolesend.Account
	want       string
	hidden     bool
}

func undeliveredRoles() []undeliveredRole {
	const (
		another   = "legion-other-other-7-tester"
		own       = "legion-test-test-7-tester"
		typed     = "vlx-6771-helper"
		ended     = "BEGAN, and Dispatch stopped at TIME: no session took it in time (`expired`)."
		sendAgain = " To deliver it, find the session that should hold this role, and send it the work again."
		lookFirst = " An agent may have received it and acted on it. Check whether the work is done before you ask for it again."
		unnamed   = "Dispatch did not deliver WHAT to a role of another project. " + ended

		nobodyHolds = "no session holds this role, and Envoy kept nothing (`unclaimed`)."
		inTheLog    = "The details are in the server's log."
	)
	named := func(role string) string {
		return "Dispatch did not deliver WHAT to the role `" + role + "`. " + ended + sendAgain
	}
	nobody := rolesend.TellExpiry("", false)
	return []undeliveredRole{
		{"another project", another, false, nobody, unnamed, true},
		{"the own project's daemon on an issue of another", "legion-test-other-7-tester", false, nobody, unnamed, true},
		{"another project's daemon on an issue of the own", "legion-other-test-7-tester", false, nobody, unnamed, true},
		{"the controller of another project", "legion-other-controller", false, nobody, unnamed, true},
		{"another project in front of the name", "OTHER.tester", false, nobody, unnamed, true},
		{"the own project", own, false, nobody, named(own), false},
		{"the own project in front of the name", "TEST.tester", false, nobody, named("TEST.tester"), false},
		{"a typed name", typed, false, nobody, named(typed), false},
		{"a refusal that names the role", another, false, rolesend.Tell("", "no holder for role "+another),
			"Dispatch did not deliver WHAT to a role of another project. BEGAN, and Dispatch stopped at TIME: " + nobodyHolds, true},
		{"a refusal of a role of the own project that names one of another", own, false,
			rolesend.Tell("", "no holder for role "+own+"; a role of this name is held as notifications.role."+another),
			"Dispatch did not deliver WHAT to the role `" + own + "`. BEGAN, and Dispatch stopped at TIME: " + nobodyHolds + sendAgain, false},
		{"another project, for a cause that is no sentence of Dispatch's own", another, false, rolesend.Tell("", "envoy listener: no answer of "+another),
			"Dispatch did not deliver WHAT to a role of another project. BEGAN, and Dispatch stopped at TIME. " + inTheLog, true},
		{"the own project, for a cause that is no sentence of Dispatch's own", own, false, rolesend.Tell("", "envoy listener: no answer of "+another),
			"Dispatch did not deliver WHAT to the role `" + own + "`. BEGAN, and Dispatch stopped at TIME. " + inTheLog + sendAgain, false},
		{"one that may have arrived", another, false, rolesend.TellExpiry("", true),
			"Dispatch does not know whether WHAT reached a role of another project. BEGAN, and Dispatch stopped at TIME: " +
				"Envoy did not confirm it, so it may have arrived." + lookFirst, true},
		{"one that nobody confirmed", another, false, rolesend.Tell("", rolesend.UnreadCause),
			"No read of WHAT by a role of another project was recorded. BEGAN, and Dispatch stopped at TIME: " +
				"no session confirmed it in time (`expired`)." + lookFirst, true},
		{"another project, on a project document", another, true, nobody, unnamed, true},
		{"the own project, on a project document", own, true, nobody, named(own), false},
	}
}

var commentTimes = regexp.MustCompile(`\d{4}-\d\d-\d\d \d\d:\d\d UTC`)

// requireTold ends end and requires want of the comment about it. None of secrets may stand in the stored
// comment or in the event of its creation.
func (rig *postRig) requireTold(t *testing.T, end rolesend.End, want string, secrets ...string) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the end of the send: %v", err)
	}
	defer tx.Rollback(t.Context())
	commit, err := api.ServerQueueUndeliveredForTest(rig.server, t.Context(), tx, end)
	if err != nil || commit == nil {
		t.Fatalf("the end of the send queued a comment %t with error %v, want one", commit != nil, err)
	}
	if _, err := commit(t.Context(), func(context.Context, pgx.Tx) error { return nil }); err != nil {
		t.Fatalf("commit the comment: %v", err)
	}
	var body, stored string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select c.body, to_jsonb(c)::text || (select string_agg(to_jsonb(e)::text, '') from events e where e.payload::text like '%' || c.id::text || '%')
		from comments c where c.author ->> 'kind' = 'system' order by c.created_at desc limit 1
	`).Scan(&body, &stored); err != nil {
		t.Fatalf("read the comment and its event: %v", err)
	}
	if got, want := commentTimes.ReplaceAllString(body, "TIME"), commentTimes.ReplaceAllString(want, "TIME"); got != want {
		t.Errorf("the comment is\n%s\nwant\n%s", got, want)
	}
	for _, secret := range secrets {
		if strings.Contains(strings.ToLower(stored), strings.ToLower(secret)) {
			t.Errorf("the stored comment and its event hold %q: %s", secret, stored)
		}
	}
}

func TestTheCommentOnAnUndeliveredEventNamesNoRoleOfAnotherProject(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]bool{"legion-test-test-7-tester": true, "TEST.tester": true, "vlx-6771-helper": false} {
		if got := conversations.RoleOfAnotherProjectForTest(role, ""); got != want {
			t.Errorf("on a document of no project, %s is a role of another project: %t, want %t", role, got, want)
		}
	}
	rig := newPostRig(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	appended := func(t *testing.T, on core.OwnerForTest, eventType string, payload any) (int64, string) {
		t.Helper()
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the event: %v", err)
		}
		defer tx.Rollback(t.Context())
		event, err := api.ServerDepsForTest(rig.server).Events.Append(t.Context(), tx, core.OwnerEventForTest(on, eventType, alice, payload))
		if err != nil {
			t.Fatalf("append the event: %v", err)
		}
		read, err := conversations.ReadUndeliveredEventForTest(t.Context(), tx, event.ID)
		if err != nil {
			t.Fatalf("read the event: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit the event: %v", err)
		}
		return event.ID, conversations.UndeliveredEventNameForTest(read)
	}
	for _, row := range undeliveredRoles() {
		t.Run(row.name, func(t *testing.T) {
			on, eventType, payload := core.IssueOwnerForTest(rig.issue), "issue.updated", any(model.IssueEventPayload{})
			if row.onDocument {
				document := testserver.CreateProjectDocument(t, rig.handler, "TEST", "Notes of "+row.name, "For the role.\n")
				on, eventType, payload = core.DocumentOwnerForTest(document.ID), "artifact.version", model.ArtifactVersionEventPayload{}
			}
			id, what := appended(t, on, eventType, payload)
			var secrets []string
			if row.hidden {
				secrets = []string{row.role}
			}
			rig.requireTold(t, rolesend.End{Role: row.role, Known: row.known, EventID: id, FirstTried: time.Now()},
				strings.NewReplacer("WHAT", what, "BEGAN", "It was first tried at TIME").Replace(row.want), secrets...)
		})
	}

	const (
		own, another = "legion-test-test-7-tester", "legion-other-other-9-tester"
		inTheLog     = ". The details are in the server's log."
	)
	child := func(key string) any {
		return model.ChildStatusEventPayload{ChildKey: key, From: "todo", To: "done"}
	}
	result := func(from string) any {
		return model.CheckResultEventPayload{ResultID: "r-1", Issue: from, CheckIssue: rig.issue, Verdict: "pass"}
	}
	retraction := func(from string) any {
		return model.CheckResultRetractedEventPayload{ResultID: "r-1", Issue: from, CheckIssue: rig.issue}
	}
	for _, row := range []struct {
		name, eventType, key string
		payload              func(key string) any
		role, want           string
		known                rolesend.Account
	}{
		{"a child of another project", contracts.DispatchChildStatus, "OTHER-9", child, own,
			"Dispatch did not deliver an event to the role `" + own + "`" + inTheLog, rolesend.TellExpiry("", false)},
		{"a child of another project, for a role of its own", contracts.DispatchChildStatus, "OTHER-9", child, another,
			"Dispatch did not deliver an event to a role of another project" + inTheLog, rolesend.TellExpiry("", false)},
		{"a child of another project, that may have arrived", contracts.DispatchChildStatus, "OTHER-9", child, own,
			"Dispatch does not know whether an event reached the role `" + own + "`" + inTheLog, rolesend.TellExpiry("", true)},
		{"a child whose key names no project", contracts.DispatchChildStatus, "other-9", child, own,
			"Dispatch did not deliver an event to the role `" + own + "`" + inTheLog, rolesend.TellExpiry("", false)},
		{"a result that an issue of another project recorded", "result.recorded", "OTHER-9", result, own,
			"Dispatch did not deliver an event to the role `" + own + "`" + inTheLog, rolesend.TellExpiry("", false)},
		{"a result of another project's issue, retracted", "result.retracted", "OTHER-9", retraction, own,
			"Dispatch did not deliver an event to the role `" + own + "`" + inTheLog, rolesend.TellExpiry("", false)},
	} {
		t.Run(row.name, func(t *testing.T) {
			id, _ := appended(t, core.IssueOwnerForTest(rig.issue), row.eventType, row.payload(row.key))
			rig.requireTold(t, rolesend.End{Role: row.role, Known: row.known, EventID: id}, row.want, row.key, row.eventType)
		})
	}
	for _, row := range []struct {
		name, eventType string
		payload         any
	}{
		{"a child of the own project", contracts.DispatchChildStatus, child("TEST-9")},
		{"a result that an issue of the own project recorded", "result.recorded", result("TEST-9")},
		{"a step of the issue itself", "step.recorded", model.StepRecordedEventPayload{StepRecord: model.StepRecord{Issue: rig.issue}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			id, what := appended(t, core.IssueOwnerForTest(rig.issue), row.eventType, row.payload)
			if !strings.Contains(what, row.eventType) {
				t.Fatalf("the event is named %q, want its type in it", what)
			}
			rig.requireTold(t, rolesend.End{Role: own, Known: rolesend.TellExpiry("", false), EventID: id, FirstTried: time.Now()},
				"Dispatch did not deliver "+what+" to the role `"+own+"`. It was first tried at TIME, and Dispatch stopped at TIME: "+
					"no session took it in time (`expired`). To deliver it, find the session that should hold this role, and send it the work again.")
		})
	}
}

func TestNoCommentTellsOfAnEventWhileALaterReleaseSendsItsPost(t *testing.T) {
	t.Parallel()
	const pair = `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
		select 'message', post_id, target, attempt, addressee, reason, delivery, dedupe_id from delivery_intents where post_id = $1`
	carriedAndRetried := []string{
		`insert into comments (id, issue_key, author, body) select id, issue_key, author, body from messages where id = $1`,
		`insert into comment_mentions (comment_id, target, delivery) select id, target, 'steer' from messages where id = $1`,
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state) select id, target, 2, 'steer', 'pending' from messages where id = $1`,
		`insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 2, 'steer', '', 'pending')`,
		`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
			select 'comment', post_id, target, 2, addressee, reason, delivery, dedupe_id || ':2' from delivery_intents where post_id = $1`,
	}
	const comment, message = listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage
	for _, row := range []struct {
		name, kind string
		arrange    []string
		comments   int
	}{
		{"no later release sends the mention", comment, nil, 1},
		{"a later release sends the mention", comment, []string{pair}, 0},
		{"the later release's attempt failed", comment, []string{pair, `update comment_deliveries set state = 'failed' where comment_id = $1`}, 1},
		{"no later release sends the message", message, nil, 1},
		{"a later release sends the message that it carried", message, carriedAndRetried, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPostRig(t)
			post := rig.Seed(t, row.kind)
			for _, statement := range row.arrange {
				rig.Exec(t, statement, post.ID)
			}
			tx, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the end of the event's copy: %v", err)
			}
			defer tx.Rollback(t.Context())
			var payload any = model.CommentEventPayload{Comment: model.Comment{ID: post.ID}}
			if row.kind == message {
				payload = model.MessageEventPayload{Message: model.Message{ID: post.ID}}
			}
			event, err := (*api.ServerDepsForTest(rig.server)).Events.Append(t.Context(), tx,
				core.OwnerEventForTest(core.IssueOwnerForTest(rig.issue), row.kind+".created", model.Actor{Kind: "user", ID: "alice"}, payload))
			if err != nil {
				t.Fatalf("append the event of the %s: %v", row.kind, err)
			}
			commit, err := api.ServerQueueUndeliveredForTest(rig.server, t.Context(), tx,
				rolesend.End{Role: servedRole, Known: rolesend.TellExpiry("", false), EventID: event.ID})
			if err != nil {
				t.Fatalf("end the copy of the event: %v", err)
			}
			if commit == nil {
				err = tx.Commit(t.Context())
			} else {
				_, err = commit(t.Context(), func(context.Context, pgx.Tx) error { return nil })
			}
			if err != nil {
				t.Fatalf("commit the end of the copy: %v", err)
			}
			if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != row.comments {
				t.Errorf("the end left the undelivered comments %q, want %d", comments, row.comments)
			}
		})
	}
}

// TestNoCommentTellsASenderOfARoleThatTheyMayNotSee ends deliveries to a role of project OTHER, each written or asked for by a person
// who is not on its list. Dispatch comments on each while every project is public, on none while OTHER is private, and on each again once
// that person is on the list.
func TestNoCommentTellsASenderOfARoleThatTheyMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	const role, login, sender = "legion-other-other-7-tester", "sender@example.com", `{"kind":"user","id":"sender@example.com"}`
	deps := *api.ServerDepsForTest(rig.server)
	apitest.SeedExec(t, rig.database, "another project", `insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`)
	testserver.SeedMember(t, rig.database, deps, login, "full", "")
	post := func(kind string) listenerwire.DispatchPost {
		return testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+role).Post
	}
	written, sent, again, sentAgain := post(listenerwire.DispatchPostComment), post(listenerwire.DispatchPostMessage), post(listenerwire.DispatchPostComment), post(listenerwire.DispatchPostMessage)
	rig.Exec(t, `update comments set author = $2::text::jsonb where id = $1`, written.ID, sender)
	rig.Exec(t, `update messages set author = $2::text::jsonb where id = $1`, sent.ID, sender)
	rig.Exec(t, `update comment_deliveries set requested_by = $2::text::jsonb where comment_id = $1`, again.ID, sender)
	rig.Exec(t, `update message_deliveries set requested_by = $2::text::jsonb where message_id = $1`, sentAgain.ID, sender)
	var event int64
	if err := rig.database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, 1000, 'issue.updated', $2::text::jsonb, '{}', false) returning id`, rig.issue, sender).Scan(&event); err != nil {
		t.Fatalf("record an event of the sender: %v", err)
	}
	known := rolesend.TellExpiry("", false)
	ends := map[string]rolesend.End{
		"an event of theirs":                 {Role: role, Known: known, EventID: event},
		"a mention of theirs":                {Role: role, Known: known, Post: written, Attempts: []int{1}},
		"a message of theirs":                {Role: role, Known: known, Post: sent, Attempts: []int{1}},
		"a mention that they sent once more": {Role: role, Known: known, Post: again, Attempts: []int{1}},
		"a message that they sent once more": {Role: role, Known: known, Post: sentAgain, Attempts: []int{1}},
	}
	seen := errors.New("the comments are read")
	require := func(when string, comments bool) {
		t.Helper()
		for what, end := range ends {
			t.Run(when+", "+what, func(t *testing.T) {
				tx, err := rig.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the end: %v", err)
				}
				defer tx.Rollback(t.Context())
				commit, err := api.ServerQueueUndeliveredForTest(rig.server, t.Context(), tx, end)
				if err != nil || commit == nil {
					t.Fatalf("the end leaves its caller to commit: %t, %v, want a commit of its own", commit == nil, err)
				}
				told := false
				_, err = commit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
					if err := tx.QueryRow(ctx, `select exists (select from comments where author ->> 'kind' = 'system')`).Scan(&told); err != nil {
						return err
					}
					return seen
				})
				if !errors.Is(err, seen) {
					t.Fatalf("the end: %v, want it undone once the comments are read", err)
				}
				if told != comments {
					t.Errorf("the end leaves a comment: %t, want %t", told, comments)
				}
			})
		}
	}
	require("while every project is public", true)
	testserver.MakeProjectPrivate(t, rig.database, deps, "OTHER")
	require("while the role's project is private", false)
	testserver.SeedMember(t, rig.database, deps, login, "full", "OTHER")
	require("once they are on its list", true)
}

// TestTheCommentOnAnUndeliveredSendNamesARoleThatItsDaemonsTokenSpells ends deliveries to roles of TEST-1, each caused by, or of a
// post written by, a restricted member listed on TEST alone. TEST's Legion daemon reports the project token e2elegion (e2e-legion),
// which names no project Dispatch holds. The reviewer of TEST-1 spelt with that token is a role of TEST's (legion.HeldRoleProject), so
// the member reads what became of a delivery to it (core.RoleSights), and Dispatch comments on each end, naming the role as the post
// spelt it. Controls: the reviewer spelt with TEST's key, a role of TEST by its name, gets the same comment, and the reviewer spelt with
// acme, a token no daemon reports and so no role Dispatch holds, whose name gives ACME, a project the member does not read, gets none.
func TestTheCommentOnAnUndeliveredSendNamesARoleThatItsDaemonsTokenSpells(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	const login, sender = "alias-sender@example.com", `{"kind":"user","id":"alias-sender@example.com"}`
	testserver.SeedMember(t, rig.database, *api.ServerDepsForTest(rig.server), login, "restricted", "TEST")
	apitest.SeedExec(t, rig.database, "TEST's Legion daemon", `insert into legion_settings (project, state_url, created_by)
		values ('TEST', 'http://legion-daemon.invalid', '{"kind":"user","id":"alice"}'::jsonb)`)
	apitest.SeedLegionObservation(t, rig.database, "TEST", legion.AdmissionKey, legion.FieldSettings, `{"project":"e2e-legion"}`, time.Now())
	issuePart := strings.ToLower(rig.issue)
	known := rolesend.TellExpiry("", false)
	seen := errors.New("the comments are read")
	for index, row := range []struct {
		name, role string
		told       bool
	}{
		{"the reviewer spelt with the token that TEST's daemon reports", "legion-e2elegion-" + issuePart + "-reviewer", true},
		{"control: the reviewer spelt with TEST's key", "legion-test-" + issuePart + "-reviewer", true},
		{"control: the reviewer spelt with a token that no daemon reports", "legion-acme-" + issuePart + "-reviewer", false},
	} {
		written := testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, listenerwire.DispatchPostComment, "role:"+row.role).Post
		sent := testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, listenerwire.DispatchPostMessage, "role:"+row.role).Post
		rig.Exec(t, `update comments set author = $2::text::jsonb where id = $1`, written.ID, sender)
		rig.Exec(t, `update messages set author = $2::text::jsonb where id = $1`, sent.ID, sender)
		var event int64
		if err := rig.database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, $2, 'issue.updated', $3::text::jsonb, '{}', false) returning id`, rig.issue, 2000+index, sender).Scan(&event); err != nil {
			t.Fatalf("record an event of the sender: %v", err)
		}
		for _, ended := range []struct {
			what string
			end  rolesend.End
		}{
			{"an event of theirs", rolesend.End{Role: row.role, Known: known, EventID: event}},
			{"a mention of theirs", rolesend.End{Role: row.role, Known: known, Post: written, Attempts: []int{1}}},
			{"a message of theirs", rolesend.End{Role: row.role, Known: known, Post: sent, Attempts: []int{1}}},
		} {
			t.Run(row.name+", "+ended.what, func(t *testing.T) {
				tx, err := rig.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the end: %v", err)
				}
				defer tx.Rollback(t.Context())
				commit, err := api.ServerQueueUndeliveredForTest(rig.server, t.Context(), tx, ended.end)
				if err != nil || commit == nil {
					t.Fatalf("the end leaves its caller to commit: %t, %v, want a commit of its own", commit == nil, err)
				}
				var bodies []string
				_, err = commit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
					rows, err := tx.Query(ctx, `select body from comments where author ->> 'kind' = 'system'`)
					if err != nil {
						return err
					}
					if bodies, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
						return err
					}
					return seen
				})
				if !errors.Is(err, seen) {
					t.Fatalf("the end: %v, want it undone once the comments are read", err)
				}
				named := "to the role `" + row.role + "`"
				switch {
				case row.told && (len(bodies) != 1 || !strings.Contains(bodies[0], named)):
					t.Errorf("the end leaves the comments %q, want one that says %s", bodies, named)
				case !row.told && len(bodies) != 0:
					t.Errorf("the end leaves the comments %q, want none", bodies)
				}
			})
		}
	}
}
