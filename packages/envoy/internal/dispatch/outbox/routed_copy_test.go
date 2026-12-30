package outbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestTwoSessionsCopiesOfAnEventDifferOnlyInTheirTopic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:session-owner"
	seedIssue(t, database, "T-1", &route)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
	alice := model.Actor{Kind: "user", ID: "alice"}
	id := seedComment(t, database, "T-1", alice, "a comment", nil)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Author: alice, Body: "a comment"}},
	})
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	copies := map[string]contracts.Envelope{}
	for _, item := range publisher.all() {
		copies[item.Topic] = item
	}
	owner, ownerSent := copies[contracts.LegacyAgentSubject("session-owner")]
	claimant, claimantSent := copies[contracts.LegacyAgentSubject("session-claimant")]
	if !ownerSent || !claimantSent {
		t.Fatalf("the scan published on %v, want a copy on each session's agent subject", topicsOf(publisher.all()))
	}
	owner.Topic, claimant.Topic = "", ""
	if !reflect.DeepEqual(owner, claimant) {
		t.Fatalf("the two sessions' copies differ in more than their topic:\nsession-owner:    %+v\nsession-claimant: %+v", owner, claimant)
	}
}

const (
	outboxFramesFixture = "packages/envoy/cmd/listener/testdata/dispatch-outbox-frames.json"
	statusSummaryFrame  = "the outbox's copy of a status comment on ALPHA-1 naming PRIV-2 in its summary"
	frameReader         = "ses_v"
	frameFollower       = "ses_other_follower"
)

func outboxFrame(t *testing.T, project, kind string, actor model.Actor, topic, payload string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatalf("decode the payload of %s: %v", kind, err)
	}
	item, _, err := Envelope(model.Event{
		ID: 41, IssueKey: new(project + "-1"), Project: project, Seq: 7, Type: kind, Actor: actor, Notify: true,
		CreatedAt: time.Date(2026, time.November, 23, 20, 0, 0, 0, time.UTC), Payload: fields,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	item.Topic = topic
	return outboxFrameJSON(t, item)
}

func outboxFrameJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func listenerOutboxFrames(t *testing.T) map[string]string {
	t.Helper()
	const commentID = "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"
	created := time.Date(2026, time.November, 23, 20, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	hidden := model.Actor{Kind: "session", ID: "private-writer", Project: new("PRIV"), Owner: new("private-owner")}
	person, writer := outboxFrameJSON(t, alice), outboxFrameJSON(t, hidden)
	frames := map[string]string{}
	for _, project := range []string{"PUB", "PRIV"} {
		own := contracts.LegacyAgentSubject(frameReader)
		reply := model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new(project + "-1"), Author: alice, Body: "a reply", ReplyTo: new(commentID), CreatedAt: created,
			Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
		}, ArtifactName: "spec"}
		frames["author route: a reply in "+project+"'s thread"] = outboxFrame(t, project, "comment.created", alice, own, outboxFrameJSON(t, reply))
		frames["follower: "+project+"'s ask answered"] = outboxFrame(t, project, "ask.answered", alice, own, `{"id":"ask-1","answer":"yes"}`)
	}
	system := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	frames[statusSummaryFrame] = outboxFrame(t, "ALPHA", "comment.created", system, contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created"),
		`{"id":"`+commentID+`","author":`+outboxFrameJSON(t, system)+`,"body":"Dispatch reopened this issue because PRIV-2 is open."}`)

	add := func(kind, what string, actor model.Actor, payload string) {
		t.Helper()
		name := kind + " on PUB-1, " + what
		if _, twice := frames[name]; twice {
			t.Fatalf("two frames are named %q", name)
		}
		frames[name] = outboxFrame(t, "PUB", kind, actor, contracts.DispatchIssueSubject("PUB", "PUB-1", kind), payload)
	}
	reply := func(sessions string) string {
		return `{"id":"reply","ask_id":"question","body":"Readable reply","author":` + person + `,"ask_sessions":` + sessions + `}`
	}
	add("comment.created", "followed by the reader and another", alice, reply(`["`+frameFollower+`","`+frameReader+`"]`))
	add("comment.answered", "followed by another alone", alice, reply(`["`+frameFollower+`"]`))
	add("comment.created", "followed by the reader alone", alice, reply(`["`+frameReader+`"]`))
	for kind, item := range map[string]string{
		"ask.follower_added": "ask_id", "ask.follower_removed": "ask_id", "thread.follower_added": "comment_id", "thread.follower_removed": "comment_id",
	} {
		for who, session := range map[string]string{"the reader": frameReader, "another": frameFollower} {
			add(kind, "followed by "+who, alice, `{"`+item+`":"followed-item","session_id":"`+session+`","by":`+person+`}`)
		}
	}
	for _, follower := range []string{frameReader, frameFollower} {
		add("ask.follower_added", "of a question that "+follower+" follows", alice, `{"ask_id":"question","session_id":"`+follower+`","by":`+person+`}`)
		add("thread.follower_removed", "of a thread that "+follower+" follows", alice, `{"comment_id":"thread","session_id":"`+follower+`","by":`+person+`}`)
		add("comment.created", "in the thread of a question that "+follower+" follows", alice, reply(`["`+follower+`"]`))
	}
	self := outboxFrameJSON(t, model.Actor{Kind: "session", ID: frameReader, Project: new("PRIV")})
	add("ask.follower_added", "by the reader under PRIV", alice, `{"ask_id":"question","session_id":"`+frameReader+`","by":`+self+`}`)
	add("thread.follower_added", "by the reader under PRIV", alice, `{"comment_id":"thread","session_id":"`+frameReader+`","by":`+self+`}`)
	add("comment.created", "by the reader under PRIV", alice, `{"id":"reply","ask_id":"question","body":"Readable reply","author":`+person+
		`,"ask_sessions":["`+frameReader+`"],"approval_followers":{"`+frameReader+`":`+self+`}}`)
	add("comment.created", "whose followers are no list", alice, `{"id":"reply","body":"Readable reply","author":`+person+`,"ask_sessions":{"`+frameFollower+`":true}}`)

	for _, row := range []struct {
		kind    string
		actor   model.Actor
		payload string
	}{
		{"comment.created", hidden, `{"id":"c","body":"Readable","author":` + writer + `}`},
		{"comment.resolved", alice, `{"id":"c","body":"Readable","author":` + person + `,"resolved_by":` + writer + `}`},
		{"message.created", hidden, `{"id":"m","body":"Readable","author":` + writer + `,"reply_block":{"node":"message/parent#b1","block_id":"b1","text":"Readable quote","deleted_by":` + writer + `}}`},
		{"ask.opened", hidden, `{"id":"a","kind":"question","question":"Readable","author":` + writer + `}`},
		{"ask.answered", alice, `{"id":"a","kind":"question","question":"Readable","author":` + writer + `,"answer":{"actor":` + writer + `,"text":"Readable answer"}}`},
		{"issue.updated", hidden, `{"key":"PUB-1","title":"Readable","created_by":` + writer + `,"claim":{"actor":` + writer + `}}`},
		{"block.repaired", hidden, `{"block_id":"b1","repairs":[{"by":` + writer + `}]}`},
		{"thread.follower_added", hidden, `{"comment_id":"thread","session_id":"` + frameReader + `","by":` + writer + `}`},
	} {
		add(row.kind, "naming a writer of PRIV", row.actor, row.payload)
	}

	const foreign = "ses_foreign_member"
	const (
		ownTester       = `{"role":"tester","session":"` + frameReader + `","recorded_at":"2026-12-29T00:00:00Z"}`
		foreignReviewer = `{"role":"reviewer","session":"` + foreign + `","recorded_at":"2026-12-29T00:00:00Z"}`
	)
	for _, row := range []struct{ name, kind, payload string }{
		{"a hidden controller comes", "project.controller_changed", `{"previous_session":null,"session":"` + foreign + `"}`},
		{"a hidden controller goes", "project.controller_changed", `{"previous_session":"` + foreign + `","session":null}`},
		{"the reader takes over from a hidden controller", "project.controller_changed", `{"previous_session":"` + foreign + `","session":"` + frameReader + `"}`},
		{"the step of another", "step.recorded", `{"role":"tester","session":"` + foreign + `"}`},
		{"the reader's own step", "step.recorded", `{"role":"tester","session":"` + frameReader + `"}`},
		{"an issue that a hidden one stopped", "issue.stopped", `{"by":"PRIV-2","cause":"cancelled","by_seq":41}`},
		{"an issue that a visible one stopped", "issue.stopped", `{"by":"PUB-2","cause":"cancelled","by_seq":41}`},
		{"a hidden holder comes", "issue.role_holders_changed", `{"key":"PUB-1","holders":[` + foreignReviewer + `],"previous_holders":[]}`},
		{"a hidden holder goes", "issue.role_holders_changed", `{"key":"PUB-1","holders":[],"previous_holders":[` + foreignReviewer + `]}`},
		{"the reader replaces a hidden holder", "issue.role_holders_changed", `{"key":"PUB-1","holders":[` + ownTester + `],"previous_holders":[` + foreignReviewer + `]}`},
		{"the reader beside a hidden holder", "issue.role_holders_changed", `{"key":"PUB-1","holders":[` + ownTester + `,` + foreignReviewer + `],"previous_holders":[]}`},
	} {
		add(row.kind, row.name, alice, row.payload)
	}
	for _, acting := range []string{frameReader, foreign} {
		through := alice
		through.Act = &model.ActorAct{Session: acting, SessionProven: true, TokenName: "architect", Scopes: []string{"person"}}
		author, act := outboxFrameJSON(t, through), outboxFrameJSON(t, through.Act)
		add("ask.answered", "by alice through "+acting, through, `{"id":"a","kind":"question","question":"Readable","author":`+author+
			`,"answer":{"user":"alice","selected":["Yes"],"act":`+act+`},"previous_answer":{"user":"alice","selected":["No"],"act":`+act+`}}`)
	}
	return frames
}

func TestTheListenersOutboxFramesAreWhatTheOutboxWrites(t *testing.T) {
	t.Parallel()
	written := listenerOutboxFrames(t)
	file := filepath.Join(testcheckout.RepositoryRoot(t), outboxFramesFixture)
	if *update {
		encoded, err := json.MarshalIndent(written, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", outboxFramesFixture, err)
		}
		if err := os.WriteFile(file, append(encoded, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", outboxFramesFixture, err)
		}
		return
	}
	var held map[string]string
	data, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(data, &held)
	}
	if err != nil {
		t.Fatalf("read %s (-update writes it): %v", outboxFramesFixture, err)
	}
	for name, frame := range written {
		if held[name] != frame {
			t.Errorf("the outbox writes the frame %q as\n%s\nand %s holds\n%s\nwrite it again with -update and run the listener's tests", name, frame, outboxFramesFixture, held[name])
		}
	}
	for name := range held {
		if _, ok := written[name]; !ok {
			t.Errorf("%s holds the frame %q, which this test does not write: write it again with -update", outboxFramesFixture, name)
		}
	}
}

func TestEdgeProjectsStatusSummaryFromOutbox(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	var item contracts.Envelope
	if err := json.Unmarshal([]byte(listenerOutboxFrames(t)[statusSummaryFrame]), &item); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(item.PayloadSummary, hidden) {
		t.Fatalf("outbox did not include the issue in the old summary: %q", item.PayloadSummary)
	}
}
