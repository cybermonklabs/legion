package envoy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// answered is what a caller can tell of an answer: the kinds of its error, or its value.
func answered(t *testing.T, value any, err error) string {
	t.Helper()
	if err != nil {
		var kinds []string
		for _, kind := range []error{ErrNotFound, ErrStillRegistered, ErrUnavailable, ErrUnreachable, ErrRefilling} {
			if errors.Is(err, kind) {
				kinds = append(kinds, kind.Error())
			}
		}
		if HandsOff(err) {
			kinds = append(kinds, "its daemon takes it")
		}
		return "error: " + strings.Join(kinds, ", ")
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatalf("encode %+v: %v", value, err)
	}
	return strings.TrimSpace(encoded.String())
}

func untimed(sessions []Session) []map[string]any {
	shown := make([]map[string]any, 0, len(sessions))
	for _, found := range sessions {
		shown = append(shown, map[string]any{
			"id": found.SessionID, "title": found.Title, "dir": found.Dir, "machine": found.MachineID, "host": found.Host, "label": found.MachineLabel,
			"place": found.TmuxPlace, "roles": found.Roles, "capabilities": found.Capabilities, "state": found.State, "from_record": found.FromRecord,
		})
	}
	slices.SortFunc(shown, func(a, b map[string]any) int { return strings.Compare(a["id"].(string), b["id"].(string)) })
	return shown
}

func untimedRows(rows []listenerwire.InterestRow) []listenerwire.InterestRow {
	shown := slices.Clone(rows)
	for index := range shown {
		shown[index].LastSeen, shown[index].UpdatedAt = 0, 0
		shown[index].Topics = slices.Sorted(slices.Values(shown[index].Topics))
	}
	slices.SortFunc(shown, func(a, b listenerwire.InterestRow) int { return strings.Compare(a.SessionID, b.SessionID) })
	return shown
}

func TestTheDirectoryAnswersFromWhatTheListenerBesideItKeeps(t *testing.T) {
	t.Parallel()
	const (
		live, twoRoles, stopped, agent = "ses_live", "ses_two_roles", "ses_stopped", "ses_stopped_agent"
		replaced, first, second        = "ses_replaced", "ses_first_successor", "ses_second_successor"
		following, wider, running      = "ses_following", "ses_following_wider", "ses_runs_unregistered"
		ended                          = "ses_ended"
		unknown, unfit                 = "ses_unknown", "ses fits no key"

		issue, everyIssue, team = "notifications.dispatch.issue.TEST.TEST-1.comment.created", "notifications.dispatch.issue.TEST.>", "notifications.team.deploy"
		person                  = "person:ada@example.com"
	)
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	direct := NewDirect(server.DispatchSessions(t), nil, nil, clock.Real(), slog.New(slog.DiscardHandler))

	stands := map[string]*listenerservertest.Session{}
	for id, topics := range map[string][]string{
		live: {}, twoRoles: {}, stopped: {}, replaced: {}, first: {}, second: {}, running: {},
		following: {issue, team}, wider: {everyIssue}, ended: {issue, team},
	} {
		stands[id] = server.RegisterRequest(t, listenerwire.SubscribeRequest{
			SessionID: id, Dir: "/work/" + id, Title: "The session " + id, Topics: topics, Capabilities: []string{"btw", "steer"},
			Host: "host-of-" + id, MachineLabel: "box-7", Plugin: "pi-envoy", PluginVersion: "9.1.0", ClientInstanceID: "instance-of-" + id,
			TmuxPlace: &listenerwire.TmuxPlace{
				Socket: "default", ServerPID: "4711", SessionName: "work", WindowID: "@2", WindowIndex: 2, WindowName: "agents", PaneID: "%5", PaneIndex: 1, Layout: "tiled", Zoomed: true,
			},
		})
		server.RecordIdentity(t, id, person, "thumbprint-of-"+id, "proof-of-"+id)
	}
	server.Claim(t, twoRoles, "builder")
	server.Claim(t, twoRoles, "reviewer")
	server.RecordLegionAgent(t, agent, "TEST-4", "implementer")
	server.RecordHandover(t, "planner", replaced, first)
	server.RecordHandover(t, "tester", replaced, second)
	for _, id := range []string{stopped, replaced} {
		stands[id].Close()
		server.Deregister(t, id)
	}
	server.Deregister(t, running)

	testwait.Until(t, "the directory to list the sessions as they stand", func() (string, bool) {
		sessions, err := direct.Sessions(t.Context())
		listed := answered(t, untimed(sessions), err)
		return listed, strings.Contains(listed, `"roles":["builder","reviewer"]`) && strings.Contains(listed, running) &&
			!strings.Contains(listed, stopped) && !strings.Contains(listed, replaced)
	})

	notFound, registered := answered(t, nil, ErrNotFound), answered(t, nil, ErrStillRegistered)
	follows := func(id string, topics ...string) string {
		return answered(t, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: id, Topics: append([]string{}, topics...)}}, nil)
	}
	nobody := func(id string) string {
		return answered(t, listenerwire.SessionSuccessors{SessionID: id, Successors: []string{}}, nil)
	}
	for _, method := range []struct {
		name  string
		ask   func(ctx context.Context, id string) string
		holds map[string]string
	}{
		{"Session", func(ctx context.Context, id string) string {
			found, err := direct.Session(ctx, id)
			found.Roles = nil
			return answered(t, untimed([]Session{found}), err)
		}, map[string]string{live: `"label":"box-7"`, running: `"state":"unresponsive"`, stopped: notFound, unfit: notFound}},
		{"SessionPlugin", func(ctx context.Context, id string) string {
			plugin, version, err := direct.SessionPlugin(ctx, id)
			return answered(t, []string{plugin, version}, err)
		}, map[string]string{live: "9.1.0", stopped: notFound}},
		{"SessionsByID", func(ctx context.Context, id string) string {
			sessions, err := direct.SessionsByID(ctx, []string{id, live})
			return answered(t, untimed(sessions), err)
		}, map[string]string{twoRoles: twoRoles, live: live, unknown: live, unfit: live}},
		{"SessionIncludingStopped", func(ctx context.Context, id string) string {
			found, err := direct.SessionIncludingStopped(ctx, id)
			return answered(t, []any{found.SessionID, found.Title, found.Capabilities, found.State, found.FromRecord}, err)
		}, map[string]string{live: `"live"`, stopped: `"stopped"`, running: `"unresponsive"`, agent: notFound + ", its daemon takes it", unknown: notFound}},
		{"LiveMoveRegistration", func(ctx context.Context, id string) string {
			registration, err := direct.LiveMoveRegistration(ctx, id)
			return answered(t, registration, err)
		}, map[string]string{live: "proof-of-" + live, stopped: notFound, unfit: notFound}},
		{"StoppedMoveOwner", func(ctx context.Context, id string) string {
			owner, err := direct.StoppedMoveOwner(ctx, id)
			return answered(t, owner, err)
		}, map[string]string{stopped: "ada@example.com", live: registered, unknown: notFound, unfit: notFound}},
		{"StoppedMoveRegistration", func(ctx context.Context, id string) string {
			registration, err := direct.StoppedMoveRegistration(ctx, id)
			return answered(t, registration, err)
		}, map[string]string{stopped: "thumbprint-of-" + stopped, live: registered, unknown: notFound, unfit: notFound}},
		{"Successors", func(ctx context.Context, id string) string {
			successors, err := direct.Successors(ctx, id)
			return answered(t, successors, err)
		}, map[string]string{replaced: second, live: nobody(live), unfit: nobody(unfit)}},
		{"Interest", func(ctx context.Context, id string) string {
			row, err := direct.Interest(ctx, id, issue)
			if err != nil {
				return answered(t, nil, err)
			}
			return follows(row.SessionID, row.Topics...)
		}, map[string]string{following: follows(following, issue), wider: follows(wider, everyIssue), agent: follows(agent), unknown: follows(unknown), unfit: follows(unfit)}},
	} {
		for id, held := range method.holds {
			t.Run(method.name+" "+id, func(t *testing.T) {
				if got := method.ask(t.Context(), id); !strings.Contains(got, held) {
					t.Errorf("the answer is %s, which does not hold %s", got, held)
				}
			})
		}
	}

	for subject, held := range map[string]string{issue: wider, team: following, "notifications.team.nobody": "[]"} {
		listed, err := direct.ListInterests(t.Context(), subject)
		if got := answered(t, untimedRows(listed), err); !strings.Contains(got, held) {
			t.Errorf("ListInterests(%s) is %s, which does not hold %s", subject, got, held)
		}
	}

	left := func(id, subject string) string {
		row, err := direct.Interest(t.Context(), id, subject)
		return answered(t, row.Topics, err)
	}
	for _, step := range []struct {
		name, topic string
		asker       Asker
		issue, team string
	}{
		{"a person's removal", issue, Asker{}, "[]", `["` + team + `"]`},
		{"the same one again", issue, Asker{}, "[]", `["` + team + `"]`},
		{"the session's own removal of its last topic", team, Asker{SessionID: ended}, "[]", "[]"},
		{"a removal from a session that follows nothing", team, Asker{}, "[]", "[]"},
	} {
		removed, err := direct.Unsubscribe(t.Context(), ended, []string{step.topic}, step.asker)
		if got, want := answered(t, removed, err), `["`+step.topic+`"]`; got != want {
			t.Errorf("%s answers %s, want %s", step.name, got, want)
		}
		if ofIssue, ofTeam := left(ended, issue), left(ended, team); ofIssue != step.issue || ofTeam != step.team {
			t.Errorf("after %s the session follows %s and %s, want %s and %s", step.name, ofIssue, ofTeam, step.issue, step.team)
		}
	}
	for _, id := range []string{unknown, unfit} {
		removed, err := direct.Unsubscribe(t.Context(), id, []string{team}, Asker{})
		if got := answered(t, removed, err); got != "[]" {
			t.Errorf("a removal from %q answers %s, want no topic", id, got)
		}
	}
}

func connectPublisher(t *testing.T, server *listenerservertest.Server) *envoybus.Publisher {
	t.Helper()
	publisher, err := envoybus.ConnectPublisher(t.Name(), []string{server.NATSURL()}, testnats.SeedOnly(""),
		natsgrant.DispatchPublisherReplyPrefix("dispatch-test"), envoybus.PublisherClocks{})
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return publisher
}

func connectStream(t *testing.T, server *listenerservertest.Server) nats.JetStreamContext {
	t.Helper()
	stream, err := testnats.Connect(t, server.NATSURL()).JetStream()
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return stream
}

func storedFor(t *testing.T, stream nats.JetStreamContext, id string) map[string]uint64 {
	t.Helper()
	info, err := stream.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		t.Fatalf("read what the stream holds: %v", err)
	}
	maps.DeleteFunc(info.State.Subjects, func(subject string, _ uint64) bool { return !strings.HasSuffix(subject, "."+id) })
	return info.State.Subjects
}

func TestASendThatAnEarlierDispatchMadeAtTheListenerIsARepeat(t *testing.T) {
	t.Parallel()
	const first, later = "ses_sent_at_the_listener_first", "ses_sent_over_nats_first"
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	direct := NewDirect(server.DispatchSessions(t), connectPublisher(t, server), nil, clock.Real(), slog.New(slog.DiscardHandler))
	token, err := os.ReadFile(server.AccountTokenFile(t))
	if err != nil {
		t.Fatal(err)
	}
	earlier := &listenerclient.Client{URL: server.URL, Token: strings.TrimSpace(string(token)), HTTP: http.DefaultClient}
	stream := connectStream(t, server)
	payload := `{"event":{"id":0,"issue_key":"TEST-1"},"delivery":{"attempt":1,"mode":"steer"}}`
	for id, row := range map[string]struct {
		atListener int
		stored     string
	}{
		first: {0, "notifications.agent."},
		later: {1, "notifications.dispatch.agent.TEST."},
	} {
		server.Register(t, id, "The session "+id, "steer")
		for try := range 2 {
			var recipient string
			var duplicate bool
			if try == row.atListener {
				var sent listenerwire.SendResponse
				_, err = earlier.Call(t.Context(), http.MethodPost, "/v1/messages/send", listenerwire.SendRequest{
					MessageBody:   listenerwire.MessageBody{Source: "dispatch", Message: "please look", Payload: &payload, IdempotencyKey: "comment:" + id},
					TargetSession: id, Project: "TEST",
				}, &sent)
				recipient, duplicate = sent.Recipient, sent.Duplicate
			} else {
				var sent SendResult
				sent, err = direct.Send(t.Context(), SendInput{
					TargetSession: id, Message: "please look", IdempotencyKey: "comment:" + id, Project: "TEST", Payload: json.RawMessage(payload),
				})
				recipient, duplicate = sent.Recipient, sent.Duplicate
			}
			if err != nil || recipient != id || duplicate != (try == 1) {
				t.Errorf("try %d to send to %s: recipient %q, duplicate %t (%v), want it sent, and a duplicate: %t", try+1, id, recipient, duplicate, err, try == 1)
			}
		}
		if stored, want := storedFor(t, stream, id), map[string]uint64{row.stored + id: 1}; !maps.Equal(stored, want) {
			t.Errorf("after both tries the stream holds %v of %s, want %v", stored, id, want)
		}
	}
}

type losesFirstAcknowledgement struct {
	PublisherClient
	lost bool
}

func (p *losesFirstAcknowledgement) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, id string) (envoybus.StoredAck, error) {
	ack, err := p.PublisherClient.PublishStoredAck(ctx, subject, item, id)
	if err == nil && !p.lost {
		p.lost = true
		return envoybus.StoredAck{}, fmt.Errorf("%w: the answer was lost", envoybus.ErrUnacknowledged)
	}
	return ack, err
}

func TestAMessageStoredBeforeItsSessionStoppedIsARepeatAtTheNextTry(t *testing.T) {
	t.Parallel()
	const agent, command = "ses_agent_stops_between_tries", "ses_command_stops_between_tries"
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	sessions, publisher, stream := server.DispatchSessions(t), connectPublisher(t, server), connectStream(t, server)
	server.RecordLegionAgent(t, agent, "TEST-4", "implementer")
	for id, connectedOnly := range map[string]bool{agent: false, command: true} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			direct := NewDirect(sessions, &losesFirstAcknowledgement{PublisherClient: publisher}, nil, clock.Real(), slog.New(slog.DiscardHandler))
			server.Register(t, id, "The session "+id, "steer")
			input := SendInput{
				TargetSession: id, Message: "please look", IdempotencyKey: "comment:" + id, Project: "TEST", ConnectedOnly: connectedOnly,
				Payload: json.RawMessage(`{"event":{"id":0,"issue_key":"TEST-1"},"delivery":{"attempt":1,"mode":"steer"}}`),
			}
			if sent, err := direct.Send(t.Context(), input); !errors.Is(err, ErrStoreUnconfirmed) {
				t.Fatalf("control: the first try is %+v (%v), want %v", sent, err, ErrStoreUnconfirmed)
			}
			// The listener hands off each copy that it takes from the stream for a stopped agent, so it takes this one first.
			testwait.Until(t, "the listener to take the copy while the session runs", func() (string, bool) {
				taken, err := stream.ConsumerInfo(bus.Stream, bus.ListenerDurable("test-machine"))
				if err != nil {
					return err.Error(), false
				}
				return fmt.Sprintf("%d not taken and %d not settled", taken.NumPending, taken.NumAckPending), taken.NumPending == 0 && taken.NumAckPending == 0
			})
			server.EndSession(t, id)

			sent, err := direct.Send(t.Context(), input)
			if err != nil || sent.Recipient != id || sent.State != SendStateStopped || !sent.Duplicate {
				t.Errorf("the next try is %+v (%v), want it sent to the stopped session %s as a duplicate", sent, err, id)
			}
			if stored, want := storedFor(t, stream, id), map[string]uint64{"notifications.dispatch.agent.TEST." + id: 1}; !maps.Equal(stored, want) {
				t.Errorf("after both tries the stream holds %v, want %v", stored, want)
			}
		})
	}
}
