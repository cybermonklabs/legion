"""Resolves the conflicts of the trial join in the directory that argv[1] names."""
import re
import sys

ROOT = sys.argv[1]
# The agents' list still answers for ids= where main lacks INFRA-10471.
IDS = sys.argv[2:] == ["ids"]
E = "packages/envoy/internal/dispatch"
MARKED = re.compile(r"^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n", re.S | re.M)


def read(path):
    with open(f"{ROOT}/{path}", encoding="utf-8") as f:
        return f.read()


def write(path, text):
    assert not re.search(r"^(<<<<<<<|=======|>>>>>>>)", text, re.M), path
    with open(f"{ROOT}/{path}", "w", encoding="utf-8") as f:
        f.write(text)


def resolve(path, *answers):
    """Each answer is the text in place of one conflict, or a function of its two sides."""
    text, left = read(path), list(answers)

    def one(match):
        answer = left.pop(0)
        return answer(match[1], match[2]) if callable(answer) else answer

    text = MARKED.sub(one, text)
    assert not left, path
    write(path, text)


def swap(path, *pairs):
    text = read(path)
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old)
        text = text.replace(old, new)
    write(path, text)


theirs = lambda a, b: a

resolve("packages/envoy/cmd/dispatch/startup_message_bus.go",
        "\t\t\treturn dispatchenvoy.NewDirect(client, sessions, sends, state.roleHolders, dispatchenvoy.WithNativeFollowers(boot.NativeFollowers))\n")

resolve(f"{E}/api/apitest/testserver/direct_directory.go",
        "// roles is nil where DISPATCH_ROLE_DELIVERY=listener.\n"
        "func Direct(sessions envoy.SessionsClient, publisher envoy.PublisherClient, roles *envoy.RoleReader, options ...envoy.DirectOption) func(*envoy.Client) envoy.Directory {\n"
        "\treturn func(client *envoy.Client) envoy.Directory {\n"
        "\t\treturn envoy.NewDirect(client, sessions, publisher, roles, options...)\n")

if not IDS:
    resolve(f"{E}/api/access/agents.go", theirs)
    swap(f"{E}/api/access/agents.go", (
        "type agentStatePage struct {\n",
        "type agentPage struct {\n"
        "\tcore.Page[core.AgentResponse] `dispatch:\"private\"`\n"
        "\tAbsenceUnknown                bool `json:\"absence_unknown,omitempty\"`\n"
        "}\n\n"
        "type agentStatePage struct {\n"))

    swap(f"{E}/api/access/v2_misc.go", (
        "\trouting.WriteJSON(w, http.StatusOK, core.NewPage(rows, page.Total, query.PageQuery))\n",
        "\trouting.WriteJSON(w, http.StatusOK, agentPage{Page: core.NewPage(rows, page.Total, query.PageQuery), AbsenceUnknown: roster.AbsenceUnknown()})\n"))

    swap(f"{E}/api/access/route_api_v2_agents+get.go",
         ('core.AgentFromRecordText + " " + core.SessionHeldText + " A session that has ended is not in the list: " +\n\t\t\t"GET /api/v2/known-sessions says whether Dispatch knows it. " +\n',
          'core.AgentFromRecordText + " " + core.SessionHeldText + " A session that has ended is not in the list: " +\n\t\t\t"GET /api/v2/known-sessions says whether Dispatch knows it. " + core.AbsenceUnknownText + " " +\n'),
         ("Response: core.Page[core.AgentResponse]{}}", "Response: agentPage{}}"))

    resolve("packages/envoy-client/src/__tests__/dispatch-execute.test.ts",
            lambda a, b: b.replace("        issues: [\n", "        items: [\n"))

D = f"{E}/envoy/direct.go"
resolve(D,
        "\tsessions        SessionsClient\n"
        "\tpublisher       PublisherClient\n"
        "\troles           *RoleReader\n"
        "\tclock           clock.Clock\n"
        "\tlogger          *slog.Logger\n"
        "\tnativeFollowers bool\n"
        "\trecordUnread    atomic.Bool\n"
        "}\n\n"
        "type DirectOption func(*Direct)\n\n"
        "// WithNativeFollowers says whether a session can be on Envoy's native path (DISPATCH_NATIVE_FOLLOWERS).\n"
        "// No listener knows such a session, so the endpoint's stopped and unknown say nothing of it. The read\n"
        "// service alone writes its presence, so while that service is away an old presence, or none, says nothing\n"
        "// either. Each read takes that service's record before the presence, since a newer record must not judge\n"
        "// an older presence. It waits for that record half of the two seconds that the callers of Sessions give it,\n"
        "// so that a record without an answer leaves the presence its time.\n"
        "func WithNativeFollowers(on bool) DirectOption {\n"
        "\treturn func(d *Direct) { d.nativeFollowers = on }\n"
        "}\n\n"
        "func NewDirect(client *Client, sessions SessionsClient, publisher PublisherClient, roles *RoleReader, options ...DirectOption) *Direct {\n"
        "\td := &Direct{roleRoutes: client, sessions: sessions, publisher: publisher, roles: roles, clock: client.clock, logger: client.logger}\n"
        "\tfor _, option := range options {\n"
        "\t\toption(d)\n"
        "\t}\n"
        "\treturn d\n",
        "\t\t\tfound[index], _, err = d.running(readCtx, row.SessionID, nil, absenceKnown)\n"
        "\t\t\tif errors.Is(err, ErrNotFound) || errors.Is(err, ErrAbsenceUnknown) {\n",
        "\tfound, _, err := d.running(ctx, sessionID, nil, d.absenceKnown(ctx))\n",
        "\t_, record, err := d.running(ctx, sessionID, nil, d.absenceKnown(ctx))\n",
        "// to write it, and the claims of a session that is unresponsive for long are taken from it. process is\n"
        "// that of presentSession.\n"
        "func (d *Direct) running(ctx context.Context, sessionID string, process *string, absenceKnown bool) (Session, native.Presence, error) {\n")
swap(D, ("// Session and SessionPlugin give it, and it is", "// Session, SessionPlugin and Role give it, and it is"))
swap(f"{E}/envoy/role_holders.go",
     ("d.running(ctx, held.SessionID, &held.ClientInstanceID)", "d.running(ctx, held.SessionID, &held.ClientInstanceID, d.absenceKnown(ctx))"))

resolve(f"{E}/envoy/direct_test.go",
        "\t\tif _, _, err := NewDirect(New(\"\"), sessions, nil, nil).Sessions(t.Context()); !errors.Is(err, ErrUnavailable) {\n",
        "\t\t\t}, nil, nil)\n\t\t\t_, _, err := direct.Sessions(t.Context())\n",
        lambda a, b: a + b)

L = f"{E}/api/tests/legion/agents_list_test.go"
WORD = '''func TestTheAgentsListSaysWhileNoAbsenceIsKnownThatItCanLackASessionAtWork(t *testing.T) {
	t.Parallel()
	sessions := &apitest.NativeSessions{}
	rig := newAgentsListRig(t, testserver.TestServerOptions{EnvoyDirectory: testserver.NativeDirectory(sessions)})
	running := map[string]time.Time{listRunning: time.Now()}
	for _, stands := range []struct {
		readService string
		stand       func()
		want        any
	}{
		{"away", func() { sessions.Stand(apitest.ReadServiceAway(), running) }, true},
		{"back", func() { sessions.Stand(apitest.ReadServiceBack(), running) }, nil},
	} {
		stands.stand()
		testserver.ExpireStoredRoster(t, rig.served)
		for _, query := range []string{"", "limit=0"} {
			listed := rig.Read(t, "/api/v2/agents?"+query, "")
			answer := agentsListOf(t, "GET /api/v2/agents?"+query, listed)
			if said := apitest.DecodeBody[map[string]any](t, listed)["absence_unknown"]; said != stands.want || answer.Total != 1 {
				t.Errorf("with the read service %s GET /api/v2/agents?%s counts %d sessions and says absence_unknown %v, want the one that is live and %v",
					stands.readService, query, answer.Total, said, stands.want)
			}
		}
	}
}

'''
if not IDS:
    with open(f"{ROOT}/{L}.theirs", encoding="utf-8") as f:
        text = f.read()
    mark = "func TestTheAgentsListCutsTheRowsOfTheV1ListInEachOrder("
    assert text.count(mark) == 1
    text = text.replace(mark, WORD + mark)
    text = text.replace('\t"strings"\n\t"testing"\n\n', '\t"strings"\n\t"testing"\n\t"time"\n\n', 1)
    assert '\t"time"\n' in text
    write(L, text)

swap(f"{E}/api/apitest/testserver/native_sessions.go",
     ("Direct(sessions.Sessions(), nil, envoy.WithNativeFollowers(true))", "Direct(sessions.Sessions(), nil, nil, envoy.WithNativeFollowers(true))"))

swap(f"{E}/envoy/direct_test.go",
     ("""	direct := func(sessions *standInSessions, logs *logtest.Buffer, on bool) *Direct {
		sessions.roles.Registered = []listenerwire.SessionRoles{{SessionID: "s1", Roles: []string{}}}
		return NewDirect(New("", WithClock(clocktest.New(now)), withLogger(slog.New(slog.NewTextHandler(logs, nil)))), sessions, nil, WithNativeFollowers(on))
""", """	held := standInRoles(func() (native.RoleLeaseRead, error) {
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{Session: "s1", HolderState: native.HolderLive}}, nil
	})
	direct := func(sessions *standInSessions, logs *logtest.Buffer, on bool) *Direct {
		sessions.roles.Registered = []listenerwire.SessionRoles{{SessionID: "s1", Roles: []string{}}}
		roles := NewRoleReader(RoleCaller{}, held, clock.Real(), slog.New(slog.DiscardHandler))
		return NewDirect(New("", WithClock(clocktest.New(now)), withLogger(slog.New(slog.NewTextHandler(logs, nil)))), sessions, nil, roles, WithNativeFollowers(on))
"""),
     ("""						t.Errorf("SessionPlugin failed with %v, want %v", pluginErr, set.want.err)
					}
""", """						t.Errorf("SessionPlugin failed with %v, want %v", pluginErr, set.want.err)
					}
					holder := set.want
					if errors.Is(holder.err, ErrNotFound) {
						holder = answer{state: StateGone}
					}
					if got, err := directory.Role(t.Context(), "planner"); got.State != holder.state || !errors.Is(err, holder.err) || (err == nil) != (holder.err == nil) {
						t.Errorf("Role = %+v (%v), want the state %q and the error %v", got, err, holder.state, holder.err)
					}
"""),
     ("withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), sessions, nil, WithNativeFollowers(true))", "withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), sessions, nil, nil, WithNativeFollowers(true))"),
     ("NewDirect(New(\"\"), sessions, nil, WithNativeFollowers(true)).Sessions(ctx)", "NewDirect(New(\"\"), sessions, nil, nil, WithNativeFollowers(true)).Sessions(ctx)"))
