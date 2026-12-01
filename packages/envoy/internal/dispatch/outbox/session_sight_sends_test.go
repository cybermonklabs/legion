package outbox

// session_sight_sends_test.go holds two sends the outbox makes after the write that judge a
// session's sight (access.SessionSeesProjectClause), ported from S4 (legion/INFRA-5561 at
// 46573611c64b): the handover of a kept copy to the role's holder, and a batch whose listener
// record has expired, in which only the copies whose verdict depends on a list back off.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// leadingKeptLane is a role's kept lane whose first copy past any cursor is head, and whose drain
// cursor is the zero one of a lane never drained, so a handover that reads it finds head leading
// the lane (keptCopyLeadsTheLane).
type leadingKeptLane struct{ head contracts.Envelope }

func (l leadingKeptLane) NextStoredMessage(_ context.Context, _ string, seq uint64) (bus.StoredMessage, error) {
	data, err := json.Marshal(l.head)
	return bus.StoredMessage{Sequence: seq, Data: data}, err
}

func (leadingKeptLane) ReadKeptRoleCursor(context.Context, string) (bus.StoredKeptRoleCursor, error) {
	return bus.StoredKeptRoleCursor{}, nil
}

func (leadingKeptLane) StreamID(context.Context) (string, error) { return "", bus.ErrNoStreamID }

// keptCopyOf is the copy of event 9 of T-1, of project ("" for an event of no project), that a
// keep for the role reviewer stored, as its payload carries the event (carriedProject).
func keptCopyOf(t *testing.T, project string) contracts.Envelope {
	t.Helper()
	payload, err := json.Marshal(model.Event{ID: 9, IssueKey: new("T-1"), Project: project, Type: "comment.created"})
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	item := contracts.Envelope{
		Topic: contracts.RoleTopicPrefix + "reviewer", EventID: "dispatch-9", DedupeKey: "dispatch-9-" + project,
		Payload: string(payload),
	}
	if carried, err := carriedProject(item); err != nil || carried != project {
		t.Fatalf("the kept copy carries project %q, %v; want %q", carried, err, project)
	}
	return item
}

// TestTheKeptCopysHandoverAsksTheHoldersSight: the handover behind a keep forwards the kept copy
// to the role's holder only when that holder may be shown the event's project
// (handOverKeptCopy, withholdFromUnseenHolder): the holder, tied to an outside person and holding
// a token list that names TT, sees TT only while TT's access list names that person, and is
// handed TT's copy then and nothing otherwise, the line that withholds it logged at Info; an event
// whose payload names no project is handed to any holder; and a handover with no store to read the
// holder's sight from hands nothing over and answers errNoSightReader.
func TestTheKeptCopysHandoverAsksTheHoldersSight(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	ctx := context.Background()
	// handOver hands kept over as a keep's handover does, from a lane it leads, and answers how
	// often the holder was forwarded it - a forward keeps the role's topic on the envelope it
	// requests on the holder's subject (recordingPublisher.Request) - and the handover's answer.
	handOver := func(deps Deps, kept contracts.Envelope) (int, error) {
		publisher, lane := &recordingPublisher{}, leadingKeptLane{head: kept}
		deps.Publisher, deps.KeptLanes = publisher, lane
		err := handOverKeptCopy(ctx, withHeldRoles(deps), publisher, "reviewer", kept, time.Now(), newKeptHandovers())
		return sentOn(publisher, kept.Topic), err
	}
	for _, visible := range []bool{false, true} {
		recorder := &logtest.Recorder{}
		logtest.SetDefault(t, recorder)
		database := seedWithholdProject(t, nil, visible)
		withholdExec(t, database, `insert into session_owners (session_id, login) values ('`+roleHolder+`', '`+withholdOutsider+`')`)
		recordTokenList(t, database, roleHolder, "TT")
		deps := Deps{Store: database}
		sent, err := handOver(deps, keptCopyOf(t, "TT"))
		switch {
		case err != nil:
			t.Fatalf("with TT's list naming the holder's person %v, the handover answered %v, want nil", visible, err)
		case visible && sent != 1:
			t.Fatalf("with TT's list naming the holder's person, the holder was handed TT's kept copy %d times, want once: the row proves nothing", sent)
		case !visible && sent != 0:
			t.Errorf("with TT's list not naming the holder's person, the holder was handed TT's kept copy %d times, want none", sent)
		case !visible && !withheldLogged(recorder, roleHolder, "TT"):
			t.Errorf("the handover that withheld TT's kept copy logged no Info line naming %s and TT", roleHolder)
		}
		if sent, err := handOver(deps, keptCopyOf(t, "")); err != nil || sent != 1 {
			t.Errorf("with TT's list naming the holder's person %v, a kept copy naming no project was handed to the holder %d times, %v; want once", visible, sent, err)
		}
	}
	if sent, err := handOver(Deps{}, keptCopyOf(t, "TT")); !errors.Is(err, errNoSightReader) || sent != 0 {
		t.Fatalf("a handover with no store handed the holder TT's kept copy %d times and answered %v, want none and errNoSightReader", sent, err)
	}
}

// TestAnExpiredListBacksOffOnlyTheCopiesThatDependOnIt holds the back-off of a sight the outbox
// could not read to the pairs whose verdict depends on a listener list (access.SightListSQL,
// lookups.sees): one batch holds an event of public PUB, routed to session-member, the session of
// a full member, and an event of private TT, routed to session-listed, tied to nobody, whose list
// the stored record names TT in. The record has expired and the listener does not answer the
// refresh. PUB's copy depends on no list, so it is sent in that pass and its event published; TT's
// depends on session-listed's list, so it is sent nothing and its event backs off.
func TestAnExpiredListBacksOffOnlyTheCopiesThatDependOnIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	route := "session:" + withholdListed
	seedIssue(t, database, "T-1", &route)
	withholdExec(t, database,
		`update projects set visibility = 'private' where key = 'TT'`,
		`insert into people (email, member_kind) values ('`+withholdMemberLogin+`', 'full')`,
		`insert into session_owners (session_id, login) values ('`+withholdMember+`', '`+withholdMemberLogin+`')`,
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'Public issue', 'session:`+withholdMember+`', '{"kind":"user","id":"alice"}', 'V')`,
	)
	listenerRecord(t, database, true)
	broker := events.NewBroker()
	comment := func(issue string) model.Event {
		t.Helper()
		commentID := seedComment(t, database, issue, withholdAlice, "Is the order right?", nil)
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new(issue), Type: "comment.created", Actor: withholdAlice,
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, IssueKey: new(issue), Body: "Is the order right?"}},
		})
	}
	public, private := comment("PUB-1"), comment("T-1")
	refresh, runs := countedRefresh(t, database, false)
	publisher := &recordingPublisher{}
	scanOnce(t, Deps{Store: database, Publisher: publisher, Broker: broker, RefreshListenerRecord: refresh})
	member, listed := contracts.LegacyAgentSubject(withholdMember), contracts.LegacyAgentSubject(withholdListed)
	if published, backedOff := eventOutcome(t, database, public.ID); sentOn(publisher, member) != 1 || !published || backedOff {
		t.Fatalf("PUB's event, whose copy to %s depends on no list: sent %d times, published %v, backed off %v; want it sent once and published in the pass",
			withholdMember, sentOn(publisher, member), published, backedOff)
	}
	if published, backedOff := eventOutcome(t, database, private.ID); sentOn(publisher, listed) != 0 || published || !backedOff {
		t.Fatalf("TT's event, whose copy to %s depends on the expired list: sent %d times, published %v, backed off %v; want nothing sent and the event backed off",
			withholdListed, sentOn(publisher, listed), published, backedOff)
	}
	if runs.Load() == 0 {
		t.Fatalf("the batch judged TT's copy by an expired list with no refresh")
	}
}
