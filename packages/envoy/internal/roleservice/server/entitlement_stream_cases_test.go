package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	privateOwner  = "grace@example.com"
	fullMember    = "ada@example.com"
	limitedMember = "eve@outside.example"
)

// TestAnAgentsStreamReachesOnlyAPersonWhoMaySeeItsProject has an agent of each of three persons at work, and each
// person watches all three: the owner of the private project, a full member who is not on its list, and a limited
// member, who may watch no agent but their own.
func TestAnAgentsStreamReachesOnlyAPersonWhoMaySeeItsProject(t *testing.T) {
	t.Parallel()
	p := startHubOn(t, roles.GroupListener, hubServers, func(servers []string) string { return strings.Join(servers, ",") })
	p.startAuthService(t, testpg.URL(t))
	p.startDispatch(t,
		"DISPATCH_AGENT_SECRETS_URL="+p.broker,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+p.tokenFile(t, dispatchAccount, brokerAudience, ""),
	)
	p.limitPerson(t, limitedMember)
	agents := map[string]*session{
		"private-agent": p.startAgent(t, privateWorkerAccount, launcherAccount, privateProject),
		"open-agent":    p.startAgent(t, openWorkerAccount, daemonAccount, openProject),
		"limited-agent": p.startAgent(t, limitedWorkerAccount, daemonAccount, openProject),
	}
	everyAgent := []string{"private-agent", "open-agent", "limited-agent"}
	viewers := []*viewer{
		{person: privateOwner, sees: everyAgent}, {person: fullMember, sees: everyAgent[1:]}, {person: limitedMember, sees: everyAgent[2:]},
	}
	for _, v := range viewers {
		p.watch(t, v, agents)
		var answering []string
		for _, agent := range everyAgent {
			if v.verdictOn(t, agent) {
				answering = append(answering, agent)
			}
		}
		require.Equal(t, v.sees, answering, "the agents that answer %s", v.person)
	}
	for _, name := range everyAgent {
		agent := agents[name]
		require.NoError(t, agent.conn.Publish(contracts.AgentStreamFramesSubject(agent.identity), []byte(`{"v":1,"kind":"message","text":"words"}`)))
		require.NoError(t, agent.conn.FlushWithContext(testnats.Context(t)))
	}
	for _, v := range viewers {
		for !slices.Equal(v.framesOf, v.sees) {
			v.next(t)
			slices.SortFunc(v.framesOf, func(a, b string) int { return slices.Index(everyAgent, a) - slices.Index(everyAgent, b) })
			require.Subset(t, v.sees, v.framesOf, "the agents whose frames %s got", v.person)
		}
	}
}

type viewer struct {
	person   string
	sees     []string
	socket   *websocket.Conn
	verdicts map[string]bool
	framesOf []string
}

func (p *programs) watch(t *testing.T, v *viewer, agents map[string]*session) {
	t.Helper()
	address := "ws" + strings.TrimPrefix(p.issues, "http") + "/ws/live?" + contracts.LiveSocketWebBuildParam + "=dev"
	socket, _, err := websocket.DefaultDialer.DialContext(testwait.Context(t), address, http.Header{"X-Dispatch-User": {v.person}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = socket.Close() })
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, socket.SetReadDeadline(deadline))
	}
	v.socket, v.verdicts = socket, map[string]bool{}
	for name, agent := range agents {
		require.NoError(t, socket.WriteJSON(map[string]any{"type": "subscribe", "sub": name, "view": map[string]string{"kind": "agent", "session_id": agent.identity}}))
	}
}

func (v *viewer) verdictOn(t *testing.T, agent string) bool {
	t.Helper()
	for {
		if answers, given := v.verdicts[agent]; given {
			return answers
		}
		v.next(t)
	}
}

func (v *viewer) next(t *testing.T) {
	t.Helper()
	var frame struct {
		Type, Sub, Event, Code, Message, Reason string
		Data                                    json.RawMessage
	}
	require.NoError(t, v.socket.ReadJSON(&frame), "the next frame of %s, who has heard %v", v.person, v.verdicts)
	require.NotContains(t, []string{"error", "ended"}, frame.Type, "%+v", frame)
	switch frame.Event {
	case "responder":
		var verdict struct{ Responding bool }
		require.NoError(t, json.Unmarshal(frame.Data, &verdict))
		v.verdicts[frame.Sub] = verdict.Responding
	case "frame":
		v.framesOf = append(v.framesOf, frame.Sub)
	}
}

func (p *programs) startAgent(t *testing.T, account, registrar, project string) *session {
	t.Helper()
	sessionID := uuid.NewString()
	agent := p.newSession(t, sessionID, account, registrar)
	_, err := agent.conn.Subscribe(contracts.AgentStreamControlSubject(sessionID), func(request *nats.Msg) {
		if request.Reply != "" {
			_ = request.Respond([]byte(`{"v":1,"kind":"replay"}`))
		}
	})
	require.NoError(t, err)
	require.NoError(t, agent.conn.FlushWithContext(testnats.Context(t)))
	token, err := agent.broker.Token(testwait.Context(t))
	require.NoError(t, err)
	p.sendToDispatch(t, agent.http, "Authorization", "DPoP "+token.AccessToken, http.MethodPost, "/api/v1/issues/"+project+"-1/comments", map[string]any{"body": "words"})
	return agent
}

func (p *programs) limitPerson(t *testing.T, person string) {
	t.Helper()
	p.askDispatch(t, person, http.MethodGet, "/api/v1/projects", nil)
	p.askDispatch(t, fullMember, http.MethodPut, "/api/v2/projects/"+openProject+"/access/persons/"+person, nil)
	ctx := testwait.Context(t)
	database, err := pgx.Connect(ctx, p.database)
	require.NoError(t, err)
	defer func() { _ = database.Close(ctx) }()
	_, err = database.Exec(ctx, `update people set member_kind = 'restricted' where email = $1`, person)
	require.NoError(t, err)
}
