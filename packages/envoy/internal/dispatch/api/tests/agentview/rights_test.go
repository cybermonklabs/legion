//go:build testhooks

package agentview_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ana = "ana@d.example"
	bo  = "bo@d.example"

	session = apitest.InterruptTestSession
)

func TestMain(m *testing.M) { os.Exit(storetest.Run(m.Run)) }

type logins struct{ anaEnded atomic.Bool }

func (l *logins) Login(r *http.Request) (string, error) {
	login := r.Header.Get(identity.UserHeader)
	if login == "" || login == ana && l.anaEnded.Load() {
		return "", identity.ErrNoIdentity
	}
	return login, nil
}

type agent struct {
	t *testing.T

	mu      sync.Mutex
	lines   []string
	conns   []net.Conn
	dials   int
	stops   []string
	reading chan chan struct{}
}

func (a *agent) dial(context.Context, string) (io.ReadWriteCloser, error) {
	near, far := net.Pipe()
	a.mu.Lock()
	a.dials++
	a.mu.Unlock()
	go a.serve(far)
	return near, nil
}

func (a *agent) serve(conn net.Conn) {
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.conns = slices.DeleteFunc(a.conns, func(open net.Conn) bool { return open == conn })
	}()
	scanner := bufio.NewScanner(conn)
	joined := ""
	for scanner.Scan() {
		var asked struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				From, To int
				Meta     map[string]string `json:"_meta"`
			} `json:"params"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &asked); err != nil {
			a.t.Errorf("a line that does not decode: %v", err)
			return
		}
		answer := func(result string) {
			_, _ = fmt.Fprintf(conn, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", asked.ID, result)
		}
		switch asked.Method {
		case "initialize":
			answer(`{"protocolVersion":1}`)
		case "session/attach":
			joined = asked.Params.Meta["dev.theorem.legion/access"] + " " + asked.Params.Meta["dev.theorem.legion/actingFor"]
			a.mu.Lock()
			answer(fmt.Sprintf(`{"sessionId":"root","historyPolicy":"pending_only","_meta":{"dev.theorem.legion/log":"log-1","dev.theorem.legion/logStart":1798605000000,"dev.theorem.legion/first":1,"dev.theorem.legion/last":%d,"dev.theorem.legion/turn":"t1"}}`, len(a.lines)))
			a.conns = append(a.conns, conn)
			a.mu.Unlock()
		case "_session/history":
			select {
			case held := <-a.reading:
				held <- struct{}{}
				<-held
			default:
			}
			a.mu.Lock()
			lines := strings.Join(a.lines[asked.Params.From-1:asked.Params.To], ",")
			a.mu.Unlock()
			answer(fmt.Sprintf(`{"from":%d,"to":%d,"updates":[%s]}`, asked.Params.From, asked.Params.To, lines))
		case "session/cancel":
			a.mu.Lock()
			a.stops = append(a.stops, joined)
			a.mu.Unlock()
			a.say(`{"sessionUpdate":"turn_complete","stopReason":"cancelled","_meta":{"dev.theorem.legion/turn":"t1"}}`)
		}
	}
}

func (a *agent) say(updates ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, update := range updates {
		number := len(a.lines) + 1
		line := fmt.Sprintf(`{"sessionId":"root","update":%s,"_meta":{"dev.theorem.legion/line":%d,"dev.theorem.legion/at":%d}}`, update, number, 1798605000000+number)
		a.lines = append(a.lines, line)
		for _, conn := range a.conns {
			_, _ = fmt.Fprintf(conn, `{"jsonrpc":"2.0","method":"session/update","params":%s}`+"\n", line)
		}
	}
}

func (a *agent) seen() (viewers, dials int, stops []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.conns), a.dials, slices.Clone(a.stops)
}

func words(id, text string) string {
	return fmt.Sprintf(`{"sessionUpdate":"agent_message_chunk","messageId":%q,"content":{"type":"text","text":%q}}`, id, text)
}

func waitForWords(t *testing.T, client *testserver.SocketClient, text string) string {
	t.Helper()
	for {
		if frame, ok := client.Next(t, "the frame with "+text).(core.LiveAgentFrame); ok && strings.Contains(string(frame.Data), text) {
			return string(frame.Data)
		}
	}
}

func TestNobodySeesALineAfterTheirLoginEnded(t *testing.T) {
	t.Parallel()
	a := &agent{t: t, reading: make(chan chan struct{}, 1)}
	a.say(words("m0", "The oldest words."))
	for i := range contracts.AgentStreamHistoryMessages {
		a.say(fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":"d%d","content":{"type":"text","text":"Go on."}}`, i))
	}
	a.say(`{"sessionUpdate":"_turn_started","turn":"t1"}`)
	source := acpview.New(a.dial, agentstream.NewMemory(), clock.Real())
	t.Cleanup(source.Close)
	people, checks := &logins{}, clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		AgentStream: source, Identity: people, Clock: checks, LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held(),
	}, nil)
	var holds atomic.Pointer[core.LiveSocketForTest]
	held, resume := make(chan struct{}), make(chan struct{})
	(*api.ServerLiveWriterBeforePickForTest(rig.Served)) = func(socket *core.LiveSocketForTest, takesStream bool) {
		if takesStream && len(*core.LiveSocketStreamForTest(socket)) == 0 && holds.CompareAndSwap(socket, nil) {
			held <- struct{}{}
			<-resume
		}
	}

	anas := rig.DialBuild(t, "dev", apitest.AsUser(ana))
	anasSocket := rig.Sockets(t, 1)[0]
	bos := rig.DialBuild(t, "dev", apitest.AsUser(bo))
	var replay struct {
		Earlier string `json:"earlier"`
	}
	for _, client := range []*testserver.SocketClient{anas, bos} {
		client.SubscribeAgent(t, "agent", session)
		if err := json.Unmarshal([]byte(waitForWords(t, client, "Go on.")), &replay); err != nil || replay.Earlier == "" {
			t.Fatalf("the replay names no earlier rows (%v)", err)
		}
	}
	a.say(words("m1", "One."))
	waitForWords(t, anas, "One.")
	waitForWords(t, bos, "One.")
	earlier := func(login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			"/api/v2/agents/"+session+"/stream/history?before="+url.QueryEscape(replay.Earlier), nil, login)
	}
	if got := earlier(ana); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "The oldest words.") {
		t.Fatalf("the earlier rows are answered %d %.300s", got.Code, got.Body)
	}

	hold := make(chan struct{})
	a.reading <- hold
	page := make(chan *httptest.ResponseRecorder, 1)
	go func() { page <- earlier(ana) }()
	testwait.Receive(t, "the request for earlier rows at the agent", hold)
	holds.Store(anasSocket)
	a.say(words("m2", "Two."))
	testwait.Receive(t, "the writer of the first person's socket", held)
	a.say(words("m3", "Three."))
	testwait.Eventually(t, "a line before the first person's socket", func() bool { return len(*core.LiveSocketStreamForTest(anasSocket)) != 0 })

	people.anaEnded.Store(true)
	hold <- struct{}{}
	if got := testwait.Receive(t, "the answer with earlier rows", page); got.Code != http.StatusUnauthorized || strings.Contains(got.Body.String(), "The oldest words.") {
		t.Errorf("the earlier rows that came after the login ended are answered %d %.300s", got.Code, got.Body)
	}
	testwait.Eventually(t, "the check that ends the first person's socket", func() bool {
		checks.Advance(api.ServerDepsForTest(rig.Served).CredentialCheck)
		return core.LiveSocketCtxForTest(anasSocket).Err() != nil
	})
	resume <- struct{}{}
	testwait.Receive(t, "the end of the first person's socket", anas.Ended)
	for {
		select {
		case frame := <-anas.Frames:
			if strings.Contains(string(frame), "Three.") {
				t.Errorf("the socket carried a line after the login ended: %.300s", frame)
			}
			continue
		default:
		}
		break
	}
	if !gws.IsCloseError(anas.Err, gws.ClosePolicyViolation) {
		t.Errorf("the socket of the ended login closed with %v", anas.Err)
	}

	waitForWords(t, bos, "Three.")
	a.say(words("m4", "Four."))
	waitForWords(t, bos, "Four.")
	stop := func(login string) int {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "t1"}, login).Code
	}
	_, dials, _ := a.seen()
	if got := stop(ana); got != http.StatusUnauthorized {
		t.Errorf("the stop of an ended login is answered %d", got)
	}
	if viewers, after, stops := a.seen(); viewers != 1 || after != dials || len(stops) != 0 {
		t.Errorf("after it the agent has %d viewers, %d new connections and the stops %q", viewers, after-dials, stops)
	}
	if got := stop(bo); got != http.StatusOK {
		t.Errorf("the stop of the other person is answered %d", got)
	}
	if _, _, stops := a.seen(); !slices.Equal(stops, []string{"write person:" + bo}) {
		t.Errorf("the agent got the stops %q", stops)
	}
	_ = bos.Conn.Close()
	testwait.Eventually(t, "the last viewer's connection to close", func() bool { viewers, _, _ := a.seen(); return viewers == 0 })
}
