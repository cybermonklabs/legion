package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheTapsGiveEachRequestAndAcknowledgementToItsProgram(t *testing.T) {
	t.Parallel()
	harnessSeed, harnessUser := testnats.User(t)
	listenerSeed, listenerUser := testnats.User(t)
	dispatchSeed, dispatchUser := testnats.User(t)
	adminSeed, adminUser := testnats.User(t)
	censusSeed, censusUser := testnats.User(t)
	operationSeed, operationUser := testnats.User(t)
	nestedOperationSeed, nestedOperationUser := testnats.User(t)
	_, nestedUser := testnats.User(t)
	_, mcpUser := testnats.User(t)
	all := []string{">"}
	server, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: harnessUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: listenerUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: dispatchUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: adminUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: censusUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: operationUser, Publish: all, Subscribe: all},
		testnats.StaticUser{NKey: nestedOperationUser, Publish: all, Subscribe: all},
	), []string{"-js"}, false)
	lifetimes, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener}, MachineID: "m-taps", InstanceID: "l0.g0", NATSUser: listenerUser, AdditionalNATSUsers: []string{operationUser}, InboxPrefixes: []string{"_INBOX.l0g0", "_OPERATION.l0.g0"}, ConnectionNames: []string{"envoy-listener l0.g0"}},
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener, Generation: 1}, MachineID: "m-taps", InstanceID: "l0.g0.b", NATSUser: nestedUser, AdditionalNATSUsers: []string{nestedOperationUser}, InboxPrefixes: []string{"_INBOX.l0g0b", "_OPERATION.l0.g0.b"}, ConnectionNames: []string{"envoy-listener l0.g0.b"}},
		{ProgramGeneration: ProgramGeneration{Program: ProgramDispatch}, MachineID: "m-taps", InstanceID: "d0.g0", NATSUser: dispatchUser, InboxPrefixes: []string{"_INBOX.d0g0"}, ConnectionNames: []string{"envoy-dispatch d0.g0"}},
		{ProgramGeneration: ProgramGeneration{Program: "envoy-mcp"}, InstanceID: "m0.g0", NATSUser: mcpUser, InboxPrefixes: []string{"_INBOX.m0g0"}, ConnectionNames: []string{"envoy-mcp m0.g0"}},
	}, []HarnessObserverIdentity{
		{Name: "harness", NATSUser: harnessUser, InboxPrefixes: []string{"_INBOX.harness"}},
		{Name: "harness-admin", NATSUser: adminUser, InboxPrefixes: []string{"_INBOX.admin"}},
		{Name: "harness-census", NATSUser: censusUser, InboxPrefixes: []string{"_INBOX.census"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	harness := tapClient(t, uri, harnessSeed, "harness", "_INBOX.harness")
	requests, err := StartRequestTap(harness, lifetimes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := requests.Close(); err != nil {
			t.Error(err)
		}
	})
	replies, err := StartReplyTap(harness, lifetimes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := replies.Close(); err != nil {
			t.Error(err)
		}
	})

	ctx := testwait.Context(t)
	created, err := harness.RequestWithContext(ctx, "$JS.API.STREAM.CREATE.TAPS", []byte(`{"name":"TAPS","subjects":["taps.>"],"storage":"memory"}`))
	requireNoAPIError(t, "the harness's stream create", created, err)
	listener := tapClient(t, uri, listenerSeed, "envoy-listener l0.g0", "_INBOX.l0g0")
	dispatch := tapClient(t, uri, dispatchSeed, "envoy-dispatch d0.g0", "_INBOX.d0g0")
	admin := tapClient(t, uri, adminSeed, "harness-admin", "_INBOX.admin")
	for _, c := range []*nats.Conn{harness, admin} {
		wide, err := c.SubscribeSync("elsewhere.>")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = wide.Unsubscribe() })
		if err := c.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	info, err := listener.RequestWithContext(ctx, "$JS.API.INFO", nil)
	requireNoAPIError(t, "the listener's account info", info, err)
	names, err := dispatch.RequestWithContext(ctx, "$JS.API.CONSUMER.NAMES.TAPS", []byte(`{"offset":0}`))
	requireNoAPIError(t, "Dispatch's NAMES page", names, err)
	elsewhere, err := dispatch.SubscribeSync("elsewhere.d0g0")
	if err != nil {
		t.Fatal(err)
	}
	if err := dispatch.PublishRequest("$JS.API.STREAM.INFO.TAPS", "elsewhere.d0g0", nil); err != nil {
		t.Fatal(err)
	}
	streamInfo, err := elsewhere.NextMsgWithContext(ctx)
	requireNoAPIError(t, "Dispatch's stream info on an inbox no prefix names", streamInfo, err)
	adminInfo, err := admin.RequestWithContext(ctx, "$JS.API.STREAM.INFO.TAPS", nil)
	requireNoAPIError(t, "the admin connection's stream info", adminInfo, err)
	census := tapClient(t, uri, censusSeed, "harness-census", "_INBOX.census")
	censusInfo, err := census.RequestWithContext(ctx, "$JS.API.STREAM.INFO.TAPS", nil)
	requireNoAPIError(t, "the census reader's stream info", censusInfo, err)
	census.Close()
	for _, client := range []struct{ seed, prefix string }{{operationSeed, "_OPERATION.l0.g0"}, {nestedOperationSeed, "_OPERATION.l0.g0.b"}} {
		operation := tapClient(t, uri, client.seed, "operation "+client.prefix, client.prefix)
		answer, err := operation.RequestWithContext(ctx, "$JS.API.STREAM.INFO.TAPS", nil)
		requireNoAPIError(t, "the operation client's stream info under "+client.prefix, answer, err)
	}
	if err := requests.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replies.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	read := testwait.Until(t, "a /connz read that no longer lists the closed census reader", func() (ConnzRead, bool) {
		read := readConnz(t, server.MonitorURL())
		return read, !slices.ContainsFunc(read.Connections, func(c ConnzConnection) bool { return c.Name == "harness-census" })
	})
	obs, err := requests.Observe([]ConnzRead{read})
	if err != nil {
		t.Fatal(err)
	}

	var generations []string
	for _, g := range obs.Generations {
		generations = append(generations, g.InstanceID)
	}
	if want := []string{"l0.g0", "l0.g0.b", "d0.g0", "m0.g0"}; !reflect.DeepEqual(generations, want) {
		t.Errorf("the observation keeps generations %v, want %v", generations, want)
	}
	if want := map[string]int{"l0.g0": 2, "l0.g0.b": 1, "d0.g0": 2, "m0.g0": 0}; !reflect.DeepEqual(obs.Q(), want) {
		t.Errorf("Q = %v, want %v", obs.Q(), want)
	}
	type row struct {
		instance, subject, family, prefix string
		by                                RequestAttribution
	}
	var got []row
	for _, r := range obs.Requests {
		got = append(got, row{r.InstanceID, r.Subject, r.Family, r.Prefix, r.Attribution})
	}
	want := []row{
		{"l0.g0", "$JS.API.INFO", "INFO", "_INBOX.l0g0", AttributedByPrefix},
		{"l0.g0", "$JS.API.STREAM.INFO.TAPS", "STREAM.INFO", "_OPERATION.l0.g0", AttributedByPrefix},
		{"l0.g0.b", "$JS.API.STREAM.INFO.TAPS", "STREAM.INFO", "_OPERATION.l0.g0.b", AttributedByPrefix},
		{"d0.g0", "$JS.API.CONSUMER.NAMES.TAPS", "CONSUMER.NAMES", "_INBOX.d0g0", AttributedByPrefix},
		{"d0.g0", "$JS.API.STREAM.INFO.TAPS", "STREAM.INFO", "", AttributedBySubscriber},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the requests are\n%+v\nwant\n%+v", got, want)
	}
	for _, r := range obs.Requests[:4] {
		if !strings.HasPrefix(r.Reply, r.Prefix+".") || r.Subscriber != nil {
			t.Errorf("%s keeps reply %q and subscriber %+v, want a reply under %s and no subscriber", r.Subject, r.Reply, r.Subscriber, r.Prefix)
		}
	}
	if s := obs.Requests[4].Subscriber; obs.Requests[4].Reply != "elsewhere.d0g0" || s == nil || s.Name != "envoy-dispatch d0.g0" || s.AuthorizedUser != dispatchUser || s.ServerID == "" {
		t.Errorf("the request on the inbox no prefix names keeps reply %q and subscriber %+v, want elsewhere.d0g0 and Dispatch's connection with its user and server", obs.Requests[4].Reply, s)
	}
	type ownRow struct {
		observer, subject, prefix string
		by                        RequestAttribution
	}
	var own []ownRow
	for _, r := range obs.ObserverRequests {
		if r.InstanceID != "" || r.Subscriber != nil {
			t.Errorf("the harness's request %s names generation %q and subscriber %+v, want neither", r.Subject, r.InstanceID, r.Subscriber)
		}
		own = append(own, ownRow{r.Observer, r.Subject, r.Prefix, r.Attribution})
	}
	wantOwn := []ownRow{
		{"harness", "$JS.API.STREAM.CREATE.TAPS", "_INBOX.harness", AttributedByPrefix},
		{"harness-admin", "$JS.API.STREAM.INFO.TAPS", "_INBOX.admin", AttributedByPrefix},
		{"harness-census", "$JS.API.STREAM.INFO.TAPS", "_INBOX.census", AttributedByPrefix},
	}
	if !reflect.DeepEqual(own, wantOwn) {
		t.Errorf("the harness's requests are\n%+v\nwant\n%+v", own, wantOwn)
	}
	users := map[string]string{}
	for _, c := range obs.Connections {
		users[c.Name] = c.AuthorizedUser
	}
	for name, user := range map[string]string{"harness": harnessUser, "harness-admin": adminUser, "envoy-listener l0.g0": listenerUser, "envoy-dispatch d0.g0": dispatchUser} {
		if users[name] != user {
			t.Errorf("the observation keeps connection %q with user %q, want %q (kept: %v)", name, users[name], user, users)
		}
	}

	taken, err := replies.Replies()
	if err != nil {
		t.Fatal(err)
	}
	view, err := JoinReplies(obs, taken)
	if err != nil {
		t.Fatal(err)
	}
	wantP := map[ReplyCodeKey]int{
		{InstanceID: "l0.g0", Family: "INFO", Code: "none", Provenance: ReplyJSONBody}:           1,
		{InstanceID: "l0.g0", Family: "STREAM.INFO", Code: "none", Provenance: ReplyJSONBody}:    1,
		{InstanceID: "l0.g0.b", Family: "STREAM.INFO", Code: "none", Provenance: ReplyJSONBody}:  1,
		{InstanceID: "d0.g0", Family: "CONSUMER.NAMES", Code: "none", Provenance: ReplyJSONBody}: 1,
	}
	if !reflect.DeepEqual(view.P, wantP) {
		t.Errorf("P = %v, want %v", view.P, wantP)
	}
	if len(view.Excluded) != 0 {
		t.Errorf("the view kept %d messages apart, want none: the taps publish nothing, and no program pulled", len(view.Excluded))
	}

	for _, sub := range []struct {
		conn    *nats.Conn
		subject string
	}{{harness, "harness.only"}, {admin, "_INBOX.default.reply"}} {
		s, err := sub.conn.SubscribeSync(sub.subject)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Unsubscribe() })
		if err := sub.conn.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, reply := range []string{"nobody.listens", "harness.only", "elsewhere.gone"} {
		if err := listener.PublishRequest("$JS.API.INFO", reply, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := admin.PublishRequest("$JS.API.INFO", "_INBOX.default.reply", nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*nats.Conn{listener, admin} {
		if err := c.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := requests.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = requests.Observe([]ConnzRead{readConnz(t, server.MonitorURL())})
	if !errors.Is(err, ErrRequestUnattributed) {
		t.Fatalf("the requests on inboxes no generation subscribes read as %v, want each rejected", err)
	}
	for _, prefix := range []string{"nobody", "harness", "elsewhere", "_INBOX.default"} {
		if !strings.Contains(err.Error(), `reply prefix "`+prefix+`"`) {
			t.Errorf("the request on an inbox under %s was not rejected by its reply's prefix: %v", prefix, err)
		}
	}
	if !strings.Contains(err.Error(), `("harness-admin")`) {
		t.Errorf("the rejection of the inbox only the admin connection subscribes names no harness connection: %v", err)
	}

	for n := range tapServers {
		dir := fmt.Sprintf("server-%d", n)
		frames, err := ReadWire(bytes.NewReader(tapCapture(t, dir, "api-copies.wire")))
		if err != nil {
			t.Fatal(err)
		}
		copies, pulls := 0, 0
		for _, f := range frames {
			if f.Op != WireMsg || !strings.HasPrefix(f.Subject, apiSubjectPrefix) {
				continue
			}
			copies++
			if IsConsumerMsgNext(f.Subject) {
				pulls++
			}
			if f.Reply != "_INBOX.capture.capture_accepted" {
				t.Errorf("%s/api-copies.wire: the copy of %s at wire offset %d has reply %q, want the raw requester's inbox", dir, f.Subject, f.Offset, f.Reply)
			}
		}
		if copies != 20 || pulls != 5 {
			t.Errorf("%s/api-copies.wire holds %d $JS.API copies, %d of them pulls, want the 20 requests of the raw requests and pulls commands.sh ran, 5 of them pulls", dir, copies, pulls)
		}
	}

	captured, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: "capture"}, InstanceID: "capture-accepted", NATSUser: "capture-accepted", InboxPrefixes: []string{"_INBOX.capture"}},
	}, []HarnessObserverIdentity{
		{Name: "observer", NATSUser: "capture-observer", InboxPrefixes: []string{"_INBOX.observer"}},
		{Name: "audit", NATSUser: "capture-audit", InboxPrefixes: []string{"_INBOX.audit"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	const inbox = "_INBOX.capture.capture_accepted"
	// connz-subs.json was read with subs=1 alone: it shows the requester's connection (cid 59) and
	// the observer's subscribing the inbox, but names neither's user.
	var subs ConnzRead
	if err := json.Unmarshal(tapCapture(t, "server-0", "connz-subs.json"), &subs); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captured.BySubscriber(inbox, []ConnzRead{subs}); err == nil || !strings.Contains(err.Error(), "cid 59 (\"capture-accepted\") names no NATS user") {
		t.Errorf("the inbox in connz-subs.json resolved with %v, want a rejection of the requester's connection, which names no user", err)
	}
	var withAuth ConnzRead
	if err := json.Unmarshal(tapCapture(t, "server-0", "connz-all.json"), &withAuth); err != nil {
		t.Fatal(err)
	}
	g, c, err := captured.BySubscriber(inbox, []ConnzRead{withAuth})
	if err != nil || g.InstanceID != "capture-accepted" || c.Name != "capture-accepted" || c.ServerID != withAuth.ServerID {
		t.Errorf("the inbox in connz-all.json resolved to %q by %+v, %v, want generation capture-accepted by its own connection", g.InstanceID, c, err)
	}
	unaudited, err := NewProgramLifetimes(captured.Generations(), captured.Observers()[:1])
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := unaudited.BySubscriber(inbox, []ConnzRead{withAuth}); err == nil || !strings.Contains(err.Error(), `NATS user "capture-audit"'s, which no program generation or observer holds`) {
		t.Errorf("with capture-audit unregistered the inbox resolved with %v, want its connection, which subscribes >, rejected", err)
	}

	if g, ok := lifetimes.ByUser(dispatchUser); !ok || g.InstanceID != "d0.g0" {
		t.Errorf("Dispatch's user belongs to %q, %v, want d0.g0", g.InstanceID, ok)
	}
	if g, ok := lifetimes.ByUser(harnessUser); ok {
		t.Errorf("the harness's user belongs to generation %q, want none", g.InstanceID)
	}
	if g, ok := lifetimes.ByUser(nestedOperationUser); !ok || g.InstanceID != "l0.g0.b" {
		t.Errorf("l0.g0.b's operation user belongs to %q, %v, want l0.g0.b", g.InstanceID, ok)
	}
	if got, want := lifetimes.DenialPrograms()[operationUser], (ProgramGeneration{Program: ProgramListener}); got != want {
		t.Errorf("a denial of l0.g0's operation user goes to %+v, want l0.g0's %+v", got, want)
	}
	nested, err := NewProgramLifetimes([]ProgramLifetime{
		{ProgramGeneration: ProgramGeneration{Program: ProgramListener}, InstanceID: "l0.g0", NATSUser: "outer", InboxPrefixes: []string{"_INBOX.l0"}},
		{ProgramGeneration: ProgramGeneration{Program: ProgramEdge}, InstanceID: "e0.g0", NATSUser: "inner", InboxPrefixes: []string{"_INBOX.l0.edge"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for reply, want := range map[string]string{"_INBOX.l0.edge.x": "e0.g0", "_INBOX.l0.x": "l0.g0", "_INBOX.l0edge.x": "", "_INBOX.l0": ""} {
		g, _, _ := nested.ByReply(reply)
		if g.InstanceID != want {
			t.Errorf("the reply %s belongs to %q, want %q", reply, g.InstanceID, want)
		}
	}
	started := time.Date(2026, 12, 9, 23, 45, 0, 0, time.UTC)
	served, err := ParseServedLifetime("0123456789abcdef0011223344556677", started.Add(time.Second))
	if err != nil || served.Parts != [4]uint32{0x01234567, 0x89abcdef, 0x00112233, 0x44556677} || served.ID() != "0123456789abcdef0011223344556677" {
		t.Fatalf("the lifetime id reads as %+v, %v, want part 0 its first 8 hexadecimal digits and the id back", served, err)
	}
	early := served
	early.Start = started.Add(-time.Second)
	generation := func(instance, user, prefix string, lifetime *ServedLifetime) ProgramLifetime {
		g := ProgramLifetime{ProgramGeneration: ProgramGeneration{Program: instance}, InstanceID: instance, NATSUser: user, Started: started, Lifetime: lifetime}
		if prefix != "" {
			g.InboxPrefixes = []string{prefix}
		}
		return g
	}
	withUsers := func(g ProgramLifetime, users ...string) ProgramLifetime {
		g.AdditionalNATSUsers = users
		return g
	}
	for _, row := range []struct {
		what        string
		generations []ProgramLifetime
		want        string
	}{
		{"a prefix two generations hold", []ProgramLifetime{generation("a", "ua", "_INBOX.p", nil), generation("b", "ub", "_INBOX.p", nil)}, `both hold inbox prefix "_INBOX.p"`},
		{"a user two generations hold", []ProgramLifetime{generation("a", "u", "_INBOX.a", nil), generation("b", "u", "_INBOX.b", nil)}, `both hold NATS user "u"`},
		{"a generation with no prefix", []ProgramLifetime{generation("a", "ua", "", nil)}, `generation "a" has no inbox prefix`},
		{"a lifetime two generations serve", []ProgramLifetime{generation("a", "ua", "_INBOX.a", &served), generation("b", "ub", "_INBOX.b", &served)}, "both serve lifetime " + served.ID()},
		{"a lifetime started before the host's reading", []ProgramLifetime{generation("a", "ua", "_INBOX.a", &early)}, "before the host reading"},
		{"a user one generation holds and another's other client holds", []ProgramLifetime{generation("a", "ua", "_INBOX.a", nil), withUsers(generation("b", "ub", "_INBOX.b", nil), "ua")}, `both hold NATS user "ua"`},
		{"an empty user of a generation's other client", []ProgramLifetime{withUsers(generation("a", "ua", "_INBOX.a", nil), "")}, `generation "a" has an empty NATS user for an auxiliary client`},
	} {
		if _, err := NewProgramLifetimes(row.generations, nil); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: the map was made with %v, want an error naming %q", row.what, err, row.want)
		}
	}
	for _, row := range []struct{ generation, harness string }{{"_INBOX.l0", "_INBOX.l0.harness"}, {"_INBOX.harness.l0", "_INBOX.harness"}} {
		observers := []HarnessObserverIdentity{{Name: "harness", NATSUser: "uh", InboxPrefixes: []string{row.harness}}}
		if _, err := NewProgramLifetimes([]ProgramLifetime{generation("l0", "ul", row.generation, nil)}, observers); err == nil || !strings.Contains(err.Error(), "lie one inside the other") {
			t.Errorf("generation prefix %s beside harness prefix %s made the map with %v, want both refused", row.generation, row.harness, err)
		}
	}
}

// tapClient connects to uri as the nkey user of seed, named name, with prefix as its inbox
// prefix, closed when the test ends.
func tapClient(t *testing.T, uri, seed, name, prefix string) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, seed, nats.Name(name), nats.CustomInboxPrefix(prefix))
	if err != nil {
		t.Fatalf("connect %s: %v", name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// requireNoAPIError fails t unless answer is a JetStream API response with no error object.
func requireNoAPIError(t *testing.T, what string, answer *nats.Msg, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	var body struct {
		Type  string          `json:"type"`
		Error *JSONErrorReply `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &body); err != nil || body.Type == "" || body.Error != nil {
		t.Fatalf("%s answered %s (%v), want an API response with no error", what, answer.Data, err)
	}
}

// readConnz reads the server's /connz with subs=1 and auth=true.
func readConnz(t *testing.T, monitor string) ConnzRead {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, monitor+"/connz?subs=1&auth=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var read ConnzRead
	if err := json.NewDecoder(response.Body).Decode(&read); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("/connz answered %s: %v", response.Status, err)
	}
	return read
}
