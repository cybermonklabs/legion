package envoy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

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

func TestBothDirectoriesGiveTheSameAnswers(t *testing.T) {
	t.Parallel()
	const (
		live, twoRoles, stopped, agent = "ses_live", "ses_two_roles", "ses_stopped", "ses_stopped_agent"
		replaced, first, second        = "ses_replaced", "ses_first_successor", "ses_second_successor"
		following, wider, running      = "ses_following", "ses_following_wider", "ses_runs_unregistered"
		byClient, byDirect             = "ses_ended_by_client", "ses_ended_by_direct"
		unknown, unfit                 = "ses_unknown", "ses fits no key"

		issue, everyIssue, team = "notifications.dispatch.issue.TEST.TEST-1.comment.created", "notifications.dispatch.issue.TEST.>", "notifications.team.deploy"
		person                  = "person:ada@example.com"
	)
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	client := New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t)))
	direct := NewDirect(client, server.DispatchSessions(t), nil, nil)

	stands := map[string]*listenerservertest.Session{}
	for id, topics := range map[string][]string{
		live: {}, twoRoles: {}, stopped: {}, replaced: {}, first: {}, second: {}, running: {},
		following: {issue, team}, wider: {everyIssue}, byClient: {issue, team}, byDirect: {issue, team},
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

	all := func(directory Directory) string {
		sessions, _, err := directory.Sessions(t.Context())
		return answered(t, untimed(sessions), err)
	}
	var listed string
	testwait.Until(t, "the listener to list the sessions as they stand", func() (string, bool) {
		listed = all(client)
		return listed, strings.Contains(listed, `"roles":["builder","reviewer"]`) && strings.Contains(listed, running) &&
			!strings.Contains(listed, stopped) && !strings.Contains(listed, replaced)
	})
	if got := all(direct); got != listed {
		t.Errorf("Sessions of Direct is %s, and of the Client %s", got, listed)
	}

	byID := func(directory Directory, ids ...string) string {
		sessions, err := directory.SessionsByID(t.Context(), ids)
		for index := range sessions {
			sessions[index].Roles = nil
		}
		return answered(t, untimed(sessions), err)
	}
	notFound, unavailable, refused := answered(t, nil, ErrNotFound), answered(t, nil, ErrUnavailable), answered(t, nil, errors.New("of no kind"))
	registered := answered(t, nil, ErrStillRegistered)
	follows := func(id string, topics ...string) string {
		return answered(t, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: id, Topics: append([]string{}, topics...)}}, nil)
	}
	type pair struct{ client, direct string }
	meant := map[string]pair{
		"SessionsByID " + running:          {byID(client, running, live), byID(client, live)},
		"LiveMoveRegistration " + unfit:    {unavailable, notFound},
		"StoppedMoveOwner " + unfit:        {unavailable, notFound},
		"StoppedMoveRegistration " + unfit: {unavailable, notFound},
		"Successors " + unfit:              {refused, answered(t, listenerwire.SessionSuccessors{SessionID: unfit, Successors: []string{}}, nil)},
		"Interest " + agent:                {notFound, follows(agent)},
		"Interest " + unknown:              {notFound, follows(unknown)},
		"Interest " + unfit:                {notFound, follows(unfit)},
	}
	for _, method := range []struct {
		name  string
		ask   func(ctx context.Context, directory Directory, id string) string
		holds map[string]string
	}{
		{"Session", func(ctx context.Context, directory Directory, id string) string {
			found, err := directory.Session(ctx, id)
			found.Roles = nil
			return answered(t, untimed([]Session{found}), err)
		}, map[string]string{live: `"label":"box-7"`, running: `"state":"unresponsive"`, stopped: notFound, unfit: notFound}},
		{"SessionPlugin", func(ctx context.Context, directory Directory, id string) string {
			plugin, version, err := directory.SessionPlugin(ctx, id)
			return answered(t, []string{plugin, version}, err)
		}, map[string]string{live: "9.1.0", stopped: notFound}},
		{"SessionsByID", func(_ context.Context, directory Directory, id string) string {
			return byID(directory, id, live)
		}, map[string]string{twoRoles: twoRoles, live: live, unknown: live, unfit: live}},
		{"SessionIncludingStopped", func(ctx context.Context, directory Directory, id string) string {
			found, err := directory.SessionIncludingStopped(ctx, id)
			return answered(t, []any{found.SessionID, found.Title, found.Capabilities, found.State, found.FromRecord}, err)
		}, map[string]string{live: `"live"`, stopped: `"stopped"`, running: `"unresponsive"`, agent: notFound + ", its daemon takes it", unknown: notFound}},
		{"LiveMoveRegistration", func(ctx context.Context, directory Directory, id string) string {
			registration, err := directory.LiveMoveRegistration(ctx, id)
			return answered(t, registration, err)
		}, map[string]string{live: "proof-of-" + live, stopped: notFound}},
		{"StoppedMoveOwner", func(ctx context.Context, directory Directory, id string) string {
			owner, err := directory.StoppedMoveOwner(ctx, id)
			return answered(t, owner, err)
		}, map[string]string{stopped: "ada@example.com", live: registered, unknown: notFound}},
		{"StoppedMoveRegistration", func(ctx context.Context, directory Directory, id string) string {
			registration, err := directory.StoppedMoveRegistration(ctx, id)
			return answered(t, registration, err)
		}, map[string]string{stopped: "thumbprint-of-" + stopped, live: registered, unknown: notFound}},
		{"Successors", func(ctx context.Context, directory Directory, id string) string {
			successors, err := directory.Successors(ctx, id)
			return answered(t, successors, err)
		}, map[string]string{replaced: second}},
		{"Interest", func(ctx context.Context, directory Directory, id string) string {
			row, err := directory.Interest(ctx, id, issue)
			if err != nil {
				return answered(t, nil, err)
			}
			return follows(row.SessionID, row.Topics...)
		}, map[string]string{following: follows(following, issue), wider: follows(wider, everyIssue)}},
	} {
		for _, id := range []string{live, twoRoles, stopped, agent, replaced, first, second, following, wider, running, unknown, unfit} {
			name := method.name + " " + id
			difference, differs := meant[name]
			delete(meant, name)
			t.Run(name, func(t *testing.T) {
				got := pair{method.ask(t.Context(), client, id), method.ask(t.Context(), direct, id)}
				want := pair{got.client, got.client}
				if differs {
					want = difference
				}
				if !strings.Contains(got.client, method.holds[id]) {
					t.Fatalf("control: the Client answers %s, which does not hold %s", got.client, method.holds[id])
				}
				if got != want || (got.client != got.direct) != differs {
					t.Errorf("the Client answers %s and Direct %s, want %s and %s", got.client, got.direct, want.client, want.direct)
				}
			})
		}
	}
	if len(meant) > 0 {
		t.Errorf("the differences %v are of no call above", meant)
	}

	rows := func(directory Directory, subject string) string {
		listed, err := directory.ListInterests(t.Context(), subject)
		return answered(t, untimedRows(listed), err)
	}
	for subject, held := range map[string]string{issue: wider, team: following, "notifications.team.nobody": "[]"} {
		if want, got := rows(client, subject), rows(direct, subject); want != got || !strings.Contains(want, held) {
			t.Errorf("ListInterests(%s) of the Client is %s and of Direct %s, want them equal, with %s", subject, want, got, held)
		}
	}

	left := func(id, subject string) string {
		row, err := client.Interest(t.Context(), id, subject)
		return answered(t, row.Topics, err)
	}
	for _, step := range []struct {
		name  string
		topic string
		asker func(id string) Asker
	}{
		{"a person's removal", issue, func(string) Asker { return Asker{} }},
		{"the same one again", issue, func(string) Asker { return Asker{} }},
		{"the session's own removal of its last topic", team, func(id string) Asker { return Asker{SessionID: id} }},
		{"a removal from a session that follows nothing", team, func(string) Asker { return Asker{} }},
	} {
		remove := func(directory Directory, id string) string {
			removed, err := directory.Unsubscribe(t.Context(), id, []string{step.topic}, step.asker(id))
			return fmt.Sprintf("%s, and it still follows %s and %s", answered(t, removed, err), left(id, issue), left(id, team))
		}
		want, got := remove(client, byClient), remove(direct, byDirect)
		if ended := `["` + step.topic + `"], `; want != got || !strings.HasPrefix(want, ended) {
			t.Errorf("%s: the Client answers %s and Direct %s, want them equal, with %s", step.name, want, got, ended)
		}
	}
	for id, want := range map[string]pair{unknown: {"[]", "[]"}, unfit: {unavailable, "[]"}} {
		remove := func(directory Directory) string {
			removed, err := directory.Unsubscribe(t.Context(), id, []string{team}, Asker{})
			return answered(t, removed, err)
		}
		if got := (pair{remove(client), remove(direct)}); got != want {
			t.Errorf("a removal from %q: the Client answers %s and Direct %s, want %s and %s", id, got.client, got.direct, want.client, want.direct)
		}
	}
}

func TestAListOfMovedSessionsReadsTheServiceRecordOnce(t *testing.T) {
	t.Parallel()
	const moved = unrecordedReadsAtOnce + 1
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	sessions := server.DispatchSessions(t)
	direct := NewDirect(New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t))), sessions, nil, nil, WithNativeFollowers(true))
	id := func(index int) string { return fmt.Sprintf("ses_moved_%d", index) }
	for index := range moved {
		server.RecordMoved(t, id(index))
	}
	testwait.Until(t, "the listener to list each moved session", func() (string, bool) {
		held, err := sessions.Roles(t.Context())
		return fmt.Sprintf("%+v (%v)", held, err), len(held.Registered) == moved
	})
	for index := range moved {
		if found, err := direct.SessionIncludingStopped(t.Context(), id(index)); found.State != listenerwire.ResolvedStopped || err != nil {
			t.Fatalf("control: the listener says %+v (%v) of %s, want it stopped", found, err, id(index))
		}
	}

	reads := server.ServiceRecordReads(t)
	if listed, unknown, err := direct.Sessions(t.Context()); len(listed) != 0 || !unknown || err != nil {
		t.Errorf("Sessions = %+v, absence unknown: %t (%v), want no session, true and no error", listed, unknown, err)
	}
	if got := reads(); got != 1 {
		t.Errorf("a list with %d moved sessions read the service's record %d times, want once", moved, got)
	}
	if _, err := direct.Send(t.Context(), SendInput{TargetSession: id(0), Message: "please look", Project: "TEST", ConnectedOnly: true}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a send for a running session only ends with %v, want ErrUnavailable, since nobody can say whether it runs", err)
	}
	if got := reads(); got != 2 {
		t.Errorf("with that send the record was read %d times, want the listener's read of it too", got)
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

func TestASendAtEitherValueIsStoredOnce(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	client := New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t)))
	direct := NewDirect(client, server.DispatchSessions(t), connectPublisher(t, server), nil)
	stream := connectStream(t, server)
	for id, row := range map[string]struct {
		ways   [2]Directory
		stored string
	}{
		"ses_listener_first": {[2]Directory{client, direct}, "notifications.agent."},
		"ses_envoy_first":    {[2]Directory{direct, client}, "notifications.dispatch.agent.TEST."},
	} {
		server.Register(t, id, "The session "+id, "steer")
		input := SendInput{
			TargetSession: id, Message: "please look", IdempotencyKey: "comment:" + id, Project: "TEST",
			Payload: json.RawMessage(`{"event":{"id":0,"issue_key":"TEST-1"},"delivery":{"attempt":1,"mode":"steer"}}`),
		}
		for try, way := range row.ways {
			sent, err := way.Send(t.Context(), input)
			if err != nil || sent.Recipient != id || sent.Duplicate != (try == 1) {
				t.Errorf("try %d to send to %s is %+v (%v), want it sent, and a duplicate: %t", try+1, id, sent, err, try == 1)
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
			direct := NewDirect(New(server.URL), sessions, &losesFirstAcknowledgement{PublisherClient: publisher}, nil)
			server.Register(t, id, "The session "+id, "steer")
			input := SendInput{
				TargetSession: id, Message: "please look", IdempotencyKey: "comment:" + id, Project: "TEST", ConnectedOnly: connectedOnly,
				Payload: json.RawMessage(`{"event":{"id":0,"issue_key":"TEST-1"},"delivery":{"attempt":1,"mode":"steer"}}`),
			}
			if sent, err := direct.Send(t.Context(), input); !errors.Is(err, ErrStoreUnconfirmed) {
				t.Fatalf("control: the first try is %+v (%v), want %v", sent, err, ErrStoreUnconfirmed)
			}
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
