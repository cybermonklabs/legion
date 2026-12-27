package envoyload

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

var auditCaptured = filepath.Join("testdata", "captured", "audit")

func TestTheAuditTallyParsesEachCapturedAdvisory(t *testing.T) {
	t.Parallel()
	noJS := map[string]bool{AccountSYS: true, AccountNOJS: true}
	advs, err := ReadAuditWireGzip(filepath.Join(auditCaptured, "audit-advisories.wire.gz"), "spike-", noJS)
	if err != nil {
		t.Fatal(err)
	}
	if len(advs) != 3072 {
		t.Fatalf("the capture reads as %d messages, want its 3,072 MSG frames", len(advs))
	}
	byID := map[string]AuditAdvisory{}
	var markers []string
	var noJSAdvs, jetStreamKind []AuditAdvisory
	for _, adv := range advs {
		switch {
		case adv.IsMarker:
			markers = append(markers, adv.MarkerToken)
			if adv.Account != "" || adv.Operation != "" {
				t.Errorf("the marker %s reads as an advisory: %+v", adv.MarkerToken, adv)
			}
			continue
		case adv.NoJS:
			noJSAdvs = append(noJSAdvs, adv)
		}
		if adv.ClientKind == auditJetStreamKind {
			jetStreamKind = append(jetStreamKind, adv)
		}
		byID[adv.ID] = adv
	}
	if !slices.Equal(markers, []string{"spike-nats-0", "spike-nats-1", "spike-nats-2"}) {
		t.Errorf("the capture's markers read as %v", markers)
	}

	first := byID["hkiz0wMR0KDQGG74cKleyX"]
	if first.Operation != "STREAM.CREATE" || first.ClientBucket != "capture-accepted" || first.ClientKind != "Client" ||
		first.Server != "nats-2" || first.Account != AccountENVOY || first.NoJS || first.UnnamedOtherKind {
		t.Errorf("the capture's first advisory reads as %+v", first)
	}
	if missing := byID["5z1EkqwoDQVrU8PZZBJkfD"]; missing.Subject != "$JS.API.STREAM.INFO.CAPTURE_MISSING" ||
		missing.Operation != "STREAM.INFO" || missing.ResponseErrorCode != 10059 || missing.ResponseStatus != 404 {
		t.Errorf("the captured stream-not-found answer reads as %+v, want err_code 10059 from its parsed response", missing)
	}
	if restore := byID["n7EjJ3c6ldNlqyO3LGtovE"]; restore.Subject != "" || restore.Operation != "STREAM.RESTORE" || restore.Server != "nats-0" {
		t.Errorf("the captured subjectless restore answer reads as %+v", restore)
	}

	if len(noJSAdvs) != 3 {
		t.Fatalf("the capture holds %d NOJS advisories, want 3", len(noJSAdvs))
	}
	for _, adv := range noJSAdvs {
		if adv.Account != AccountNOJS || adv.Operation != "INFO" || adv.ClientBucket != "capture-nojs" || adv.ResponseErrorCode != 10039 {
			t.Errorf("a NOJS advisory reads as %+v", adv)
		}
	}

	if len(jetStreamKind) != 1 {
		t.Fatalf("the capture holds %d advisories of client kind JetStream, want CAPTURE_SOURCED's one", len(jetStreamKind))
	}
	sourced := jetStreamKind[0]
	if sourced.ID != "hkiz0wMR0KDQGG74cKmUD9" || sourced.Subject != "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS" ||
		sourced.Operation != "CONSUMER.CREATE" || sourced.Server != "nats-2" || sourced.Account != AccountENVOY ||
		sourced.ClientName != "" || sourced.ClientUser != "" || sourced.ClientBucket != auditNoClient || sourced.UnnamedOtherKind {
		t.Errorf("CAPTURE_SOURCED's server-made advisory reads as %+v, want no-client with its raw kind JetStream", sourced)
	}

	known := map[string]string{"capture-accepted": "capture"}
	counts := newAuditCounts()
	for _, adv := range advs {
		if !adv.IsMarker {
			counts.add(auditEntryOf(adv))
		}
	}
	tally := counts.tally(map[string]int64{}, known)
	if counts.advisories != 3066 || tally.ByAccount[AccountENVOY] != 3066 || len(tally.ByAccount) != 1 {
		t.Errorf("the tally counts %d advisories by account %v, want ENVOY's 3,066 and no marker", counts.advisories, tally.ByAccount)
	}
	if !maps.Equal(tally.NoJetStreamAccounts, map[string]int64{AccountNOJS: 3}) {
		t.Errorf("the tally holds %v apart, want NOJS's 3", tally.NoJetStreamAccounts)
	}
	if tally.NoClient != 1 {
		t.Errorf("the tally counts %d under no-client, want CAPTURE_SOURCED's 1", tally.NoClient)
	}
	if tally.ByOperation["STREAM.INFO"] != 3014 || tally.ByOperation["CONSUMER.CREATE"] != 14 || tally.ByOperation["STREAM.RESTORE"] != 2 {
		t.Errorf("the tally by operation reads %v", tally.ByOperation)
	}
	var byClient int64
	for _, n := range tally.ByClient {
		byClient += n
	}
	if byClient+tally.NoClient != counts.advisories || len(tally.UnnamedOtherKinds) != 0 {
		t.Errorf("the tally by client %v and no-client %d do not sum to its %d advisories", tally.ByClient, tally.NoClient, counts.advisories)
	}
	if !slices.Contains(tally.UnknownClients, "capture-accepted burst") || slices.Contains(tally.UnknownClients, "capture-accepted") {
		t.Errorf("the tally's unknown clients are %v, want each name the map lacks", tally.UnknownClients)
	}

	unnamed := auditAdv{id: "unnamed-1", at: sourced.Timestamp, server: "nats-2", account: AccountENVOY, subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", kind: "Client"}
	adv, err := ParseAuditAdvisory(unnamed.wireSubject(), unnamed.payload(), "spike-", noJS)
	if err != nil {
		t.Fatal(err)
	}
	if !adv.UnnamedOtherKind || adv.ClientBucket == auditNoClient || adv.ClientKind != "Client" {
		t.Fatalf("an unnamed advisory of kind Client reads as %+v, want it apart from no-client", adv)
	}
	counts.add(auditEntryOf(adv))
	tally = counts.tally(map[string]int64{}, known)
	if tally.NoClient != 1 || tally.UnnamedOtherKinds["Client"] != 1 || !slices.Contains(tally.UnknownClients, auditUnnamedClient("Client")) {
		t.Errorf("with an unnamed Client advisory the tally reads no-client %d, unnamed %v, unknown %v; want no-client still 1 and the advisory reported apart",
			tally.NoClient, tally.UnnamedOtherKinds, tally.UnknownClients)
	}
	for _, c := range []auditAdv{
		{id: "null-1", at: sourced.Timestamp, server: "nats-2", account: AccountENVOY, subject: "$JS.API.INFO", nullClient: true},
		{id: "server-1", at: sourced.Timestamp, server: "nats-2", account: AccountENVOY, subject: "$JS.API.INFO", kind: auditJetStreamKind},
	} {
		adv, err := ParseAuditAdvisory(c.wireSubject(), c.payload(), "spike-", noJS)
		if err != nil || adv.ClientBucket != auditNoClient || adv.UnnamedOtherKind {
			t.Errorf("advisory %s reads as %+v (%v), want no-client", c.id, adv, err)
		}
	}
}

// A malformed frame after payloads of several lines names its own line of the capture: each line
// break of a payload counts, the three of an HMSG's headers among them, not only the protocol
// lines.
func TestTheAuditWireNamesTheTrueLineOfAMalformedFrame(t *testing.T) {
	t.Parallel()
	adv := auditAdv{id: "line-1", at: time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC), server: "nats-0", account: AccountENVOY,
		subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"}
	payload, headers := string(adv.payload()), "NATS/1.0\r\nNats-Line: 3\r\n\r\n"
	var wire strings.Builder
	wire.WriteString("INFO {}\r\n")
	fmt.Fprintf(&wire, "HMSG %s 1 %d %d\r\n%s%s\r\n", adv.wireSubject(), len(headers), len(headers)+len(payload), headers, payload)
	fmt.Fprintf(&wire, "MSG %s 2 %d\r\n%s\r\n", adv.wireSubject(), len(payload), payload)
	wire.WriteString("BOGUS\r\n")
	_, err := readAuditWire(strings.NewReader(wire.String()), "spike-", map[string]bool{AccountSYS: true, AccountNOJS: true})
	if want := `line 9: "BOGUS" is no NATS protocol line`; err == nil || err.Error() != want {
		t.Errorf("the capture reads with %v, want %s", err, want)
	}
}

func TestEveryAPISubjectFormHasItsOperationKey(t *testing.T) {
	t.Parallel()
	next := strings.ReplaceAll(natsserver.JSApiRequestNextT, "%s", "*")
	reset := strings.ReplaceAll(natsserver.JSApiConsumerResetT, "%s", "*")
	rows := []struct {
		constant, pattern, example, operation string
		excluded                              bool
	}{
		{"JSApiAccountInfo", natsserver.JSApiAccountInfo, natsserver.JSApiAccountInfo, "INFO", false},
		{"JSApiStreamCreate", natsserver.JSApiStreamCreate, fmt.Sprintf(natsserver.JSApiStreamCreateT, "ORDERS"), "STREAM.CREATE", false},
		{"JSApiStreamUpdate", natsserver.JSApiStreamUpdate, fmt.Sprintf(natsserver.JSApiStreamUpdateT, "ORDERS"), "STREAM.UPDATE", false},
		{"JSApiStreams", natsserver.JSApiStreams, natsserver.JSApiStreams, "STREAM.NAMES", false},
		{"JSApiStreamList", natsserver.JSApiStreamList, natsserver.JSApiStreamList, "STREAM.LIST", false},
		{"JSApiStreamInfo", natsserver.JSApiStreamInfo, fmt.Sprintf(natsserver.JSApiStreamInfoT, "ENVOY_NOTIFICATIONS"), "STREAM.INFO", false},
		{"JSApiStreamDelete", natsserver.JSApiStreamDelete, fmt.Sprintf(natsserver.JSApiStreamDeleteT, "ORDERS"), "STREAM.DELETE", false},
		{"JSApiStreamPurge", natsserver.JSApiStreamPurge, fmt.Sprintf(natsserver.JSApiStreamPurgeT, "ORDERS"), "STREAM.PURGE", false},
		{"JSApiStreamSnapshot", natsserver.JSApiStreamSnapshot, fmt.Sprintf(natsserver.JSApiStreamSnapshotT, "ORDERS"), "STREAM.SNAPSHOT", false},
		{"JSApiStreamRestore", natsserver.JSApiStreamRestore, fmt.Sprintf(natsserver.JSApiStreamRestoreT, "ORDERS"), "STREAM.RESTORE", false},
		{"JSApiMsgDelete", natsserver.JSApiMsgDelete, fmt.Sprintf(natsserver.JSApiMsgDeleteT, "ORDERS"), "STREAM.MSG.DELETE", false},
		{"JSApiMsgGet", natsserver.JSApiMsgGet, fmt.Sprintf(natsserver.JSApiMsgGetT, "ORDERS"), "STREAM.MSG.GET", false},
		{"JSDirectMsgGet", natsserver.JSDirectMsgGet, fmt.Sprintf(natsserver.JSDirectMsgGetT, "KV_census"), "DIRECT.GET", false},
		{"JSDirectGetLastBySubject", natsserver.JSDirectGetLastBySubject, fmt.Sprintf(natsserver.JSDirectGetLastBySubjectT, "KV_census", "$KV.census.frontier"), "DIRECT.GET.LAST", false},
		{"JSApiConsumerCreate", natsserver.JSApiConsumerCreate, fmt.Sprintf(natsserver.JSApiConsumerCreateT, "ENVOY_NOTIFICATIONS"), "CONSUMER.CREATE", false},
		{"JSApiConsumerCreateEx", natsserver.JSApiConsumerCreateEx, fmt.Sprintf(natsserver.JSApiConsumerCreateExT, "ENVOY_NOTIFICATIONS", "s-1", "notifications.ses_a"), "CONSUMER.CREATE", false},
		{"JSApiDurableCreate", natsserver.JSApiDurableCreate, fmt.Sprintf(natsserver.JSApiDurableCreateT, "ORDERS", "d1"), "CONSUMER.DURABLE.CREATE", false},
		{"JSApiConsumers", natsserver.JSApiConsumers, fmt.Sprintf(natsserver.JSApiConsumersT, "ORDERS"), "CONSUMER.NAMES", false},
		{"JSApiConsumerList", natsserver.JSApiConsumerList, fmt.Sprintf(natsserver.JSApiConsumerListT, "ORDERS"), "CONSUMER.LIST", false},
		{"JSApiConsumerInfo", natsserver.JSApiConsumerInfo, fmt.Sprintf(natsserver.JSApiConsumerInfoT, "ENVOY_NOTIFICATIONS", "s-1"), "CONSUMER.INFO", false},
		{"JSApiConsumerDelete", natsserver.JSApiConsumerDelete, fmt.Sprintf(natsserver.JSApiConsumerDeleteT, "ORDERS", "c1"), "CONSUMER.DELETE", false},
		{"JSApiConsumerPause", natsserver.JSApiConsumerPause, fmt.Sprintf(natsserver.JSApiConsumerPauseT, "ORDERS", "c1"), "CONSUMER.PAUSE", false},
		{"JSApiRequestNextT", next, fmt.Sprintf(natsserver.JSApiRequestNextT, "ENVOY_NOTIFICATIONS", "s-1"), "CONSUMER.MSG.NEXT", true},
		{"JSApiConsumerResetT", reset, fmt.Sprintf(natsserver.JSApiConsumerResetT, "ORDERS", "c1"), "CONSUMER.RESET", false},
		{"JSApiConsumerUnpin", natsserver.JSApiConsumerUnpin, fmt.Sprintf(natsserver.JSApiConsumerUnpinT, "ORDERS", "c1"), "CONSUMER.UNPIN", false},
		{"JSApiStreamRemovePeer", natsserver.JSApiStreamRemovePeer, fmt.Sprintf(natsserver.JSApiStreamRemovePeerT, "ORDERS"), "STREAM.PEER.REMOVE", false},
		{"JSApiStreamEvacuatePeer", natsserver.JSApiStreamEvacuatePeer, fmt.Sprintf(natsserver.JSApiStreamEvacuatePeerT, "ORDERS"), "STREAM.PEER.EVACUATE", false},
		{"JSApiStreamCancelMove", natsserver.JSApiStreamCancelMove, fmt.Sprintf(natsserver.JSApiStreamCancelMoveT, "ORDERS"), "STREAM.CANCEL_MOVE", false},
		{"JSApiStreamLeaderStepDown", natsserver.JSApiStreamLeaderStepDown, fmt.Sprintf(natsserver.JSApiStreamLeaderStepDownT, "ORDERS"), "STREAM.LEADER.STEPDOWN", false},
		{"JSApiConsumerLeaderStepDown", natsserver.JSApiConsumerLeaderStepDown, fmt.Sprintf(natsserver.JSApiConsumerLeaderStepDownT, "ORDERS", "c1"), "CONSUMER.LEADER.STEPDOWN", false},
		{"JSApiConsumerRemovePeer", natsserver.JSApiConsumerRemovePeer, fmt.Sprintf(natsserver.JSApiConsumerRemovePeerT, "ORDERS", "c1"), "CONSUMER.PEER.REMOVE", false},
		{"JSApiConsumerEvacuatePeer", natsserver.JSApiConsumerEvacuatePeer, fmt.Sprintf(natsserver.JSApiConsumerEvacuatePeerT, "ORDERS", "c1"), "CONSUMER.PEER.EVACUATE", false},
		{"JSApiLeaderStepDown", natsserver.JSApiLeaderStepDown, natsserver.JSApiLeaderStepDown, "META.LEADER.STEPDOWN", false},
		{"JSApiRemoveServer", natsserver.JSApiRemoveServer, natsserver.JSApiRemoveServer, "SERVER.REMOVE", false},
		{"JSApiEvacuateServer", natsserver.JSApiEvacuateServer, natsserver.JSApiEvacuateServer, "SERVER.EVACUATE", false},
		{"JSApiMetaRescue", natsserver.JSApiMetaRescue, natsserver.JSApiMetaRescue, "META.RESCUE", false},
		{"JSApiAccountPurge", natsserver.JSApiAccountPurge, fmt.Sprintf(natsserver.JSApiAccountPurgeT, "ENVOY"), "ACCOUNT.PURGE", false},
		{"JSApiServerStreamMove", natsserver.JSApiServerStreamMove, fmt.Sprintf(natsserver.JSApiServerStreamMoveT, "ENVOY", "ORDERS"), "ACCOUNT.STREAM.MOVE", false},
		{"JSApiServerStreamCancelMove", natsserver.JSApiServerStreamCancelMove, fmt.Sprintf(natsserver.JSApiServerStreamCancelMoveT, "ENVOY", "ORDERS"), "ACCOUNT.STREAM.CANCEL_MOVE", false},
	}
	committed := map[string]APISubjectForm{}
	for _, form := range CommittedAPISubjectForms {
		if _, twice := committed[form.Pattern]; twice {
			t.Errorf("the table holds the form %s twice", form.Pattern)
		}
		committed[form.Pattern] = form
	}
	covered := map[string]bool{}
	for _, row := range rows {
		covered[row.pattern] = true
		form, ok := committed[row.pattern]
		if !ok {
			t.Errorf("%s (%s) has no form in the committed table", row.constant, row.pattern)
			continue
		}
		if form.Operation != row.operation || form.ExcludedFromCount != row.excluded {
			t.Errorf("%s's form gives %s (excluded %v), want %s (excluded %v)", row.constant, form.Operation, form.ExcludedFromCount, row.operation, row.excluded)
		}
		op, excluded, err := ClassifyAPISubject(row.example)
		if err != nil || op != row.operation || excluded != row.excluded {
			t.Errorf("ClassifyAPISubject(%q) = %q, %v, %v; want %q, %v", row.example, op, excluded, err, row.operation, row.excluded)
		}
		var matches []string
		tokens := strings.Split(row.example, ".")
		for i, form := range CommittedAPISubjectForms {
			if matchAPISubjectTokens(committedAPIFormTokens[i], tokens) {
				matches = append(matches, form.Pattern)
			}
		}
		if !slices.Equal(matches, []string{row.pattern}) {
			t.Errorf("%q matches the forms %v, want %s alone", row.example, matches, row.pattern)
		}
	}
	for pattern := range committed {
		if !covered[pattern] {
			t.Errorf("the committed form %s is no subject constant of nats-server v2.15.4", pattern)
		}
	}

	pull := "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-1"
	if op, excluded, err := ClassifyAPISubject(pull); err != nil || op != "CONSUMER.MSG.NEXT" || !excluded || !IsConsumerMsgNext(pull) {
		t.Errorf("the pull %s reads as %q, excluded %v, %v; want it excluded from the count", pull, op, excluded, err)
	}
	if IsConsumerMsgNext("$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.s-1") {
		t.Error("a consumer info reads as a pull")
	}
	for _, subject := range []string{"$JS.API.BOGUS.FOO", "$JS.API.STREAM.INFO", "$JS.API.STREAM.INFO.A.B", "$JS.API.STREAM.INFO.", "$KV.census.frontier", ""} {
		op, _, err := ClassifyAPISubject(subject)
		if err == nil || !errors.Is(err, ErrUnknownAPISubject) || !strings.Contains(err.Error(), fmt.Sprintf("%q", subject)) {
			t.Errorf("ClassifyAPISubject(%q) = %q, %v; want an error naming the subject", subject, op, err)
		}
	}
	r := newAuditRig(t, time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC), "nats-0")
	r.start(t)
	t0 := r.clock.Now()
	r.send("nats-0", 1, auditAdv{at: t0.Add(time.Second), server: "nats-0", account: AccountENVOY, subject: "$JS.API.BOGUS.FOO", client: "envoy-listener"})
	r.reads.server("nats-0").total = 1
	r.closeStep(t, "stepped", 0, t0.Add(time.Minute))
	step := r.engine.Record().Steps[0]
	if step.Tally.UnknownSubjects["$JS.API.BOGUS.FOO"] != 1 || !auditHasFailure(step.Failures, auditFailUnknownSubject) {
		t.Errorf("a step with an unknown subject reads %v with failures %v", step.Tally.UnknownSubjects, step.Failures)
	}
}

func TestTheAuditConnectionsArePinnedToTheirServers(t *testing.T) {
	t.Parallel()
	srv0, _ := auditStartServer(t, "nats-0")
	srv1, _ := auditStartServer(t, "nats-1")
	store := newAuditMemStore()
	engine, err := NewAuditEngine(AuditEngineConfig{
		Servers: []string{"nats-0", "nats-1"}, Accounts: []string{AccountENVOY}, NoJetStreamAccounts: []string{AccountSYS, AccountNOJS},
		KnownClients: map[string]string{HarnessAdminUser: ProgramHarness}, MarkerPrefix: "pinned-", Reads: AuditMonitorReads{}, StoreObject: store.put,
	})
	if err != nil {
		t.Fatal(err)
	}
	connect := func(server, url string) (*PinnedAuditConn, error) {
		return ConnectPinnedAuditServer(AuditConnectionConfig{
			Server: server, URL: url, User: HarnessAuditUser, Password: authTestPassword, PendingMsgs: 1000, PendingBytes: 1 << 20,
		}, engine)
	}
	conn0, err := connect("nats-0", srv0.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn0.Close() })
	if err := engine.Attach(conn0); err != nil {
		t.Fatal(err)
	}

	opts := conn0.nc.Opts
	if !opts.NoRandomize || opts.AllowReconnect || !opts.IgnoreDiscoveredServers || !slices.Equal(opts.Servers, []string{srv0.ClientURL()}) {
		t.Errorf("the audit connection's options are %+v, want the one URL, no random order, no discovered servers and no reconnect", opts)
	}
	state := conn0.State()
	if state.ServerID != srv0.ID() || state.ClientID == 0 || !slices.Equal(state.Subscriptions, []string{">"}) || state.PendingMsgs != 1000 {
		t.Errorf("the audit connection holds %+v, want server id %s, its client id and one subscription >", state, srv0.ID())
	}
	if wrong, err := connect("nats-1", srv0.ClientURL()); err == nil {
		_ = wrong.Close()
		t.Error("an audit connection to nats-1 that reached nats-0 was taken")
	}

	admin := authMustConnect(t, srv0.ClientURL(), HarnessAdminUser)
	foreign := auditAdv{id: "foreign-1", at: time.Now().UTC(), server: "nats-1", account: AccountENVOY, subject: "$JS.API.INFO", client: HarnessAdminUser}
	if err := admin.Publish(advisorySubject, foreign.payload()); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RequestWithContext(testwait.Context(t), natsserver.JSApiAccountInfo, []byte("{}")); err != nil {
		t.Fatalf("the admin's account info: %v", err)
	}
	testwait.Eventually(t, "nats-0's connection to take its own advisory and pass over nats-1's", func() bool {
		c := engine.connectionCounts("nats-0")
		return c.Foreign >= 1 && c.Taken >= 1
	})
	if c := engine.connectionCounts("nats-0"); c.Foreign != 1 || c.Taken != 1 || c.Unparsed != 0 {
		t.Errorf("nats-0's connection took %+v, want its own account-info advisory and not nats-1's", c)
	}

	if err := conn0.Subscribe(">"); err == nil {
		t.Error("the audit connection took a second subscription")
	}
	if subs := conn0.State().Subscriptions; !slices.Equal(subs, []string{">", ">"}) {
		t.Errorf("after a second subscription the connection records %v", subs)
	}
	if !auditHasFailure(engine.Failures(), auditFailSubscriptions) {
		t.Errorf("a second subscription does not fail the tally: %v", engine.Failures())
	}

	conn1, err := connect("nats-1", srv1.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn1.Close() })
	if err := engine.Attach(conn1); err != nil {
		t.Fatal(err)
	}
	if conn1.State().ServerID != srv1.ID() {
		t.Errorf("the connection to nats-1 recorded server id %s, want %s", conn1.State().ServerID, srv1.ID())
	}
	srv1.Shutdown()
	testwait.Eventually(t, "nats-1's audit connection to record its disconnect", func() bool { return conn1.State().DisconnectedAt != nil })
	if !auditHasFailure(engine.Failures(), auditFailDisconnected) {
		t.Errorf("a disconnect does not fail the tally: %v", engine.Failures())
	}
}

func TestTheAuditTallyCountsEachStepBetweenTwoVarzReads(t *testing.T) {
	t.Parallel()
	r := newAuditRig(t, time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC), "nats-0", "nats-1")
	r.start(t)
	t0 := r.clock.Now()
	t1, t2, t3, t4 := t0.Add(time.Minute), t0.Add(2*time.Minute), t0.Add(3*time.Minute), t0.Add(4*time.Minute)
	in := auditAdv{at: t0.Add(30 * time.Second), server: "nats-0", account: AccountENVOY, subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"}
	with := func(f func(*auditAdv)) auditAdv { a := in; f(&a); return a }

	r.send("nats-0", 2000, in)
	r.send("nats-0", 1, with(func(a *auditAdv) { a.at = t0.Add(-time.Second) }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.at = t1.Add(30 * time.Second) }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.server = "nats-1" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.account = AccountNOJS; a.client = "harness-nojs" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.subject = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-1" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.client = "mystery" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.client, a.nullClient = "", true }))
	r.reads.server("nats-0").total = 2002
	r.closeStep(t, "stepped", 0, t1)

	s := r.engine.Record().Steps[0]
	tally := s.Tally
	switch {
	case s.Advisories != 2002 || s.APITotalDelta != 2002:
		t.Errorf("step 0 holds %d advisories against %d calls, want the 2,002 inside its reads", s.Advisories, s.APITotalDelta)
	case tally.ByOperation["STREAM.INFO"] != 2002 || len(tally.ByOperation) != 1:
		t.Errorf("step 0 by operation: %v", tally.ByOperation)
	case tally.ByClient["envoy-listener"] != 2000 || tally.ByClient["mystery"] != 1 || tally.NoClient != 1:
		t.Errorf("step 0 by client: %v, no-client %d", tally.ByClient, tally.NoClient)
	case tally.ByServer["nats-0"] != 2002 || tally.ByServer["nats-1"] != 0:
		t.Errorf("step 0 by server: %v; another server's advisory on nats-0's connection must count for neither", tally.ByServer)
	case !maps.Equal(tally.ByAccount, map[string]int64{AccountENVOY: 2002}) || !maps.Equal(tally.NoJetStreamAccounts, map[string]int64{AccountNOJS: 1}):
		t.Errorf("step 0 by account %v, apart %v", tally.ByAccount, tally.NoJetStreamAccounts)
	case tally.NextPulls != 1 || !slices.Equal(tally.UnknownClients, []string{"mystery"}):
		t.Errorf("step 0 pulls %d, unknown clients %v", tally.NextPulls, tally.UnknownClients)
	case !s.MinimumMet || !s.WithinTolerance:
		t.Errorf("step 0 minimum %v, tolerance %v", s.MinimumMet, s.WithinTolerance)
	}
	if !auditHasFailure(s.Failures, auditFailNextPull) || !auditHasFailure(s.Failures, auditFailUnknownClient) {
		t.Errorf("a NEXT pull and a name no program uses must fail step 0: %v", s.Failures)
	}
	if c := r.engine.connectionCounts("nats-0"); c.Foreign != 1 || c.Before != 1 {
		t.Errorf("nats-0's connection: %+v, want one advisory of another server and one before the first read", c)
	}

	r.send("nats-0", 1000, with(func(a *auditAdv) { a.at = t1.Add(10 * time.Second) }))
	r.reads.server("nats-0").total += 1001
	r.closeStep(t, "stepped", 1, t2)
	if s := r.engine.Record().Steps[1]; s.Advisories != 1001 || s.MinimumMet || !s.WithinTolerance || !auditHasFailure(s.Failures, auditFailVolume) {
		t.Errorf("step 1 holds %d advisories, minimum %v, tolerance %v, failures %v; want 1,001 failing the minimum", s.Advisories, s.MinimumMet, s.WithinTolerance, s.Failures)
	}

	r.send("nats-0", 2200, with(func(a *auditAdv) { a.at = t2.Add(10 * time.Second) }))
	r.reads.server("nats-0").total += 2000
	r.closeStep(t, "stepped", 2, t3)
	if s := r.engine.Record().Steps[2]; s.Advisories != 2200 || s.WithinTolerance || !s.MinimumMet || !auditHasFailure(s.Failures, auditFailTotal) {
		t.Errorf("step 2 holds %d advisories against %d, tolerance %v, failures %v; want 10%% failing", s.Advisories, s.APITotalDelta, s.WithinTolerance, s.Failures)
	}
	r.send("nats-0", 2100, with(func(a *auditAdv) { a.at = t3.Add(10 * time.Second) }))
	r.reads.server("nats-0").total += 2000
	r.closeStep(t, "stepped", 3, t4)
	if s := r.engine.Record().Steps[3]; !s.WithinTolerance || len(s.Failures) != 0 {
		t.Errorf("step 3's 2,100 advisories against 2,000 calls read tolerance %v, failures %v; want 5%% to hold", s.WithinTolerance, s.Failures)
	}
}

func TestTheAuditRunReadsAtTheQuietPointAndClosesAtTheMarker(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC)
	listener := auditAdv{server: "nats-0", account: AccountENVOY, subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"}

	t.Run("Q1 ready once /subsz of each account lists each connection", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0", "nats-1")
		for _, s := range r.reads.servers {
			s.unlisted = 2
		}
		if err := r.engine.CheckReadiness(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		rec := r.engine.Record()
		if len(rec.Readiness) != 4 {
			t.Fatalf("readiness holds %d reads, want each server's of each account", len(rec.Readiness))
		}
		for _, read := range rec.Readiness {
			if !read.Listed || !readDone(read.Read) {
				t.Errorf("readiness of %s in %s: listed %v, read %+v", read.Server, read.Account, read.Listed, read.Read)
			}
		}
		if got := r.clock.Now().Sub(start); got != time.Second {
			t.Errorf("readiness took %v of polling, want the one poll of its unlisted first reads", got)
		}
	})

	t.Run("Q2 a first /varz read before readiness fails the tally", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0")
		r.reads.server("nats-0").unlisted = -1
		if err := r.engine.CheckReadiness(testwait.Context(t)); err == nil {
			t.Error("readiness passed with no /subsz listing the audit connection")
		}
		if err := r.engine.RecordQuietPoint(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if !auditHasFailure(r.engine.Failures(), auditFailReadiness) {
			t.Errorf("a first read before readiness does not fail the tally: %v", r.engine.Failures())
		}
		for _, read := range r.engine.Record().Readiness {
			if read.Listed {
				t.Errorf("readiness of %s in %s reads listed", read.Server, read.Account)
			}
		}
	})

	t.Run("Q3 the first read waits for api.inflight absent or 0", func(t *testing.T) {
		t.Parallel()
		busy, err := os.ReadFile(filepath.Join(auditCaptured, "busy-varz.json"))
		if err != nil {
			t.Fatal(err)
		}
		quiet, err := os.ReadFile(filepath.Join(auditCaptured, "quiet-varz.json"))
		if err != nil {
			t.Fatal(err)
		}
		r := newAuditRig(t, start, "nats-0")
		r.setServerID("nats-0", "NCV4W2574E2SRYQXNNOHHYID7OFYPI4NYZSK7BRG2ABGH5WROEQHHQUL")
		r.reads.server("nats-0").varz = [][]byte{busy, quiet}
		r.start(t)
		rec := r.engine.Record()
		if len(rec.QuietPoint) != 1 {
			t.Fatalf("the quiet point holds %d reads", len(rec.QuietPoint))
		}
		q := rec.QuietPoint[0]
		if q.APIInflight != nil || q.APITotal != 0 || !q.Now.Equal(time.Date(2026, 12, 9, 23, 45, 17, 298851634, time.UTC)) || !readDone(*q.Read) {
			t.Errorf("the quiet point reads %+v, want the captured quiet /varz, past the busy one with api.inflight 24", q)
		}
		if n := r.reads.server("nats-0").varzReads; n != 2 {
			t.Errorf("the quiet point took %d /varz reads, want the busy one and the quiet one", n)
		}

		stuck := newAuditRig(t, start, "nats-0")
		inflight := int64(24)
		stuck.reads.server("nats-0").inflight = &inflight
		if err := stuck.engine.CheckReadiness(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if err := stuck.engine.RecordQuietPoint(testwait.Context(t)); err == nil {
			t.Error("a server busy past the quiet bound gave a quiet point")
		}
		if !auditHasFailure(stuck.engine.Failures(), auditFailQuiet) {
			t.Errorf("a busy first read does not fail the tally: %v", stuck.engine.Failures())
		}
	})

	t.Run("Q4 Q5 each step's tally lies between its two reads and fails under 2,000 or beyond 5%", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0")
		r.start(t)
		at := r.clock.Now()
		for i, c := range []struct{ advisories, calls int64 }{{2000, 2000}, {1999, 1999}, {2000, 1900}} {
			a := listener
			a.at = at.Add(time.Duration(i)*time.Minute + 30*time.Second)
			r.send("nats-0", int(c.advisories), a)
			r.reads.server("nats-0").total += c.calls
			r.closeStep(t, "stepped", i, at.Add(time.Duration(i+1)*time.Minute))
		}
		steps := r.engine.Record().Steps
		if s := steps[0]; len(s.Failures) != 0 || s.Advisories != 2000 || s.Servers[0].First.APITotal != 0 || s.Servers[0].Second.APITotal != 2000 {
			t.Errorf("step 0 reads %+v, want 2,000 advisories between reads of api.total 0 and 2,000, passing", s)
		}
		if s := steps[1]; s.MinimumMet || !auditHasFailure(s.Failures, auditFailVolume) {
			t.Errorf("step 1's 1,999 advisories pass: %v", s.Failures)
		}
		if s := steps[2]; s.WithinTolerance || !auditHasFailure(s.Failures, auditFailTotal) {
			t.Errorf("step 2's 2,000 advisories against 1,900 calls pass: %v", s.Failures)
		}
	})

	t.Run("Q6 a drop, a slow-consumer error or a disconnect fails the steps it touches", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0")
		r.start(t)
		at := r.clock.Now()
		step := func(i int, during func()) {
			a := listener
			a.at = at.Add(time.Duration(i)*time.Minute + 10*time.Second)
			r.send("nats-0", 2000, a)
			r.reads.server("nats-0").total += 2000
			r.clock.Set(at.Add(time.Duration(i)*time.Minute + 30*time.Second))
			if during != nil {
				during()
			}
			r.closeStep(t, "stepped", i, at.Add(time.Duration(i+1)*time.Minute))
		}
		step(0, nil)
		step(1, func() {
			r.conns["nats-0"].setDropped(5, 1)
			r.engine.ObserveDrops("nats-0", 5, nats.ErrSlowConsumer)
		})
		step(2, nil)
		step(3, func() { r.engine.Disconnected("nats-0", errors.New("connection closed")) })
		step(4, nil)
		steps := r.engine.Record().Steps
		for i, want := range []string{"", auditFailDropped, "", auditFailDisconnected, auditFailDisconnected} {
			s := steps[i]
			switch {
			case want == "" && len(s.Failures) != 0:
				t.Errorf("step %d, which no drop or disconnect touched, fails: %v", i, s.Failures)
			case want != "" && !auditHasFailure(s.Failures, want):
				t.Errorf("step %d does not fail with %s: %v", i, want, s.Failures)
			}
		}
		fs := r.engine.Failures()
		if !auditHasFailure(fs, auditFailDropped) || !auditHasFailure(fs, auditFailDisconnected) {
			t.Errorf("the run's failures %v lack the drop and the disconnect", fs)
		}
	})

	t.Run("D1 to D5 the common shutdown, the drain, the system answer and the marker", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0", "nats-1")
		r.start(t)
		quietAt := r.clock.Now()
		shutdown := AuditShutdown{
			StopProducers: func(context.Context) error { r.reads.note("stop producers and listeners"); return nil },
			AwaitListeners: func(context.Context) error {
				r.clock.Advance(time.Second)
				a := listener
				a.at, a.client = r.clock.Now(), "envoy-listener"
				r.send("nats-0", 1, a)
				r.reads.server("nats-0").total++
				r.reads.note("listeners waited")
				return nil
			},
			StopObservers: func(context.Context) error { r.reads.note("stop observers"); return nil },
		}
		before := len(r.reads.notes())
		if err := r.engine.DrainAndClose(testwait.Context(t), shutdown); err != nil {
			t.Fatal(err)
		}
		log := r.reads.notes()[before:]
		order := []string{"stop producers and listeners", "listeners waited", "stop observers"}
		if !slices.Equal(log[:3], order) {
			t.Fatalf("the shutdown ran %v first, want %v", log[:3], order)
		}
		firstSystem, firstMarker := slices.Index(log, "system nats-0"), slices.Index(log, "marker nats-0")
		for i, entry := range log[3:] {
			switch at := i + 3; {
			case strings.HasPrefix(entry, "varz ") && (at > firstSystem || at > firstMarker):
				t.Errorf("a drain read %q follows the system answer or the marker: %v", entry, log)
			case strings.HasPrefix(entry, "system ") && at > firstMarker:
				t.Errorf("the system answer %q follows a marker: %v", entry, log)
			}
		}
		rec := r.engine.Record()
		for _, d := range rec.Drain {
			if d.TimedOut || len(d.EqualReads) != 2 || d.EqualReads[0].APITotal != d.EqualReads[1].APITotal || d.EqualReads[1].Now.Sub(d.EqualReads[0].Now) < 10*time.Second {
				t.Errorf("server %s's drain reads %+v, want two equal api.total reads 10 seconds apart", d.Server, d)
			}
			if d.SystemVarz.AnsweredAt == nil || d.SystemVarz.APITotal == nil || *d.SystemVarz.APITotal != d.EqualReads[1].APITotal {
				t.Errorf("server %s's system answer reads %+v", d.Server, d.SystemVarz)
			}
			if d.Marker.PublishedAt == nil || d.Marker.ReceivedAt == nil || d.Marker.PublishedAt.Before(*d.SystemVarz.AnsweredAt) {
				t.Errorf("server %s's marker reads %+v, want it published after the system answer and taken", d.Server, d.Marker)
			}
		}
		w := rec.WholeRun
		if w.Advisories != 1 || w.APITotalDelta != 1 || !w.WithinTolerance {
			t.Errorf("the whole run reads %+v, want the shutdown's call in both totals", w)
		}
		if got := r.engine.WholeRunTally().ByClient["envoy-listener"]; got != 1 {
			t.Errorf("the whole run's tally holds %d of the listener's shutdown call", got)
		}
		if fs := r.engine.Failures(); len(fs) != 0 {
			t.Errorf("a clean drain fails: %v", fs)
		}
		if rec.Subjects.Object != auditSubjectsObject || r.store.get(auditSubjectsObject) == nil {
			t.Errorf("the tally by whole subject is %+v", rec.Subjects)
		}
		if !r.clock.Now().After(quietAt.Add(10 * time.Second)) {
			t.Errorf("the drain ended at %s, under 10 seconds after %s", r.clock.Now(), quietAt)
		}
	})

	t.Run("D2 the drain waits for api.inflight absent or 0", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0")
		r.start(t)
		busy := int64(3)
		s := r.reads.server("nats-0")
		s.inflight = &busy
		s.onVarz = func(s *auditFakeServer) {
			if s.varzReads > 3 {
				s.inflight = nil
			}
		}
		if err := r.engine.DrainAndClose(testwait.Context(t), AuditShutdown{}); err != nil {
			t.Fatal(err)
		}
		d := r.engine.Record().Drain[0]
		if d.TimedOut || len(d.EqualReads) != 2 {
			t.Fatalf("the drain reads %+v", d)
		}
		for _, p := range d.EqualReads {
			if p.APIInflight != nil {
				t.Errorf("an equal drain read shows api.inflight %d", *p.APIInflight)
			}
		}
	})

	t.Run("D3 the bound passing before the drain holds fails the tally", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0")
		r.start(t)
		r.reads.server("nats-0").onVarz = func(s *auditFakeServer) { s.total++ }
		if err := r.engine.DrainAndClose(testwait.Context(t), AuditShutdown{}); err != nil {
			t.Fatal(err)
		}
		if d := r.engine.Record().Drain[0]; !d.TimedOut {
			t.Errorf("a drain whose api.total kept moving reads %+v", d)
		}
		if !auditHasFailure(r.engine.Failures(), auditFailDrain) {
			t.Errorf("the timed-out drain does not fail the tally: %v", r.engine.Failures())
		}
	})

	t.Run("D6 ten seconds with no advisory do not close the tally", func(t *testing.T) {
		t.Parallel()
		r := newAuditRig(t, start, "nats-0")
		r.start(t)
		inTransit := listener
		inTransit.at = r.clock.Now().Add(time.Second)
		r.reads.server("nats-0").total = 1
		conn := r.conns["nats-0"]
		conn.holdMarker = true
		done := make(chan error, 1)
		ctx := testwait.Context(t)
		go func() { done <- r.engine.DrainAndClose(ctx, AuditShutdown{}) }()
		marker := testwait.Receive(t, "the marker to be published", conn.markers)
		r.clock.Advance(15 * time.Second)
		testwait.Quiet(t, "the drain's return", done, 50*time.Millisecond,
			"the engine waits on its marker alone, which no state the test reads shows before DrainAndClose returns")
		if d := r.engine.Record().Drain[0]; d.Marker.ReceivedAt != nil {
			t.Fatalf("the marker reads taken before it arrived: %+v", d.Marker)
		}
		r.send("nats-0", 1, inTransit)
		r.engine.Receive("nats-0", advisorySubject, marker)
		if err := testwait.Receive(t, "the tally to close at its marker", done); err != nil {
			t.Fatal(err)
		}
		rec := r.engine.Record()
		if rec.Drain[0].Marker.ReceivedAt == nil || rec.WholeRun.Advisories != 1 || !rec.WholeRun.WithinTolerance {
			t.Errorf("after the marker the record reads marker %+v, whole run %+v", rec.Drain[0].Marker, rec.WholeRun)
		}
		if c := r.engine.connectionCounts("nats-0"); c.Late != 0 || c.Taken != 1 {
			t.Errorf("nats-0's connection: %+v, want the advisory taken before its marker", c)
		}
	})
}

func TestAdvisoriesHeldBackAtTheDrainCountOnlyWhenTheMarkerClosesTheTally(t *testing.T) {
	t.Parallel()
	const newest, inStep, afterStep = 60, 1990, 10
	start := func(t *testing.T, closeOnSilence time.Duration) (*auditRig, func(string, int)) {
		t.Helper()
		r := newAuditRig(t, time.Now(), "nats-0", "nats-1")
		r.engine.clock, r.reads.now = auditWallClock{}, time.Now
		r.engine.closeOnSilence = closeOnSilence
		r.engine.holdBack = func(server string) (int, time.Duration) {
			if server == "nats-1" {
				return newest, 30 * time.Second
			}
			return 0, 0
		}
		if err := r.engine.CheckReadiness(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := r.engine.RecordQuietPoint(t.Context()); err != nil {
			t.Fatal(err)
		}
		return r, func(server string, n int) {
			time.Sleep(10 * time.Second)
			r.send(server, n, auditAdv{at: time.Now(), server: server, account: AccountENVOY,
				subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"})
			r.reads.server(server).total += int64(n)
		}
	}
	for _, row := range []struct {
		name           string
		closeOnSilence time.Duration
		late           int64
		failures       []string
	}{
		{name: "closed at the marker"},
		{name: "closed on silence", closeOnSilence: 10 * time.Second, late: newest, failures: []string{auditFailWholeRun}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, send := start(t, row.closeOnSilence)
				send("nats-0", 1000)
				send("nats-1", inStep)
				time.Sleep(time.Second)
				if err := r.engine.CloseStep(t.Context(), "stepped", 0); err != nil {
					t.Fatal(err)
				}
				send("nats-1", afterStep)
				r.engine.Receive("nats-1", advisorySubject, []byte(`{"marker":"test-nats-0"}`))
				if c := r.engine.connectionCounts("nats-1"); c.Taken != inStep+afterStep-newest {
					t.Errorf("nats-1's connection took %d advisories before the drain, want all but its newest %d", c.Taken, newest)
				}
				if err := r.engine.DrainAndClose(t.Context(), AuditShutdown{}); err != nil {
					t.Fatal(err)
				}

				rec := r.engine.Record()
				if other, held := rec.Drain[0].HeldAdvisories, rec.Drain[1].HeldAdvisories; other != 0 || held != newest {
					t.Errorf("the record says %d and %d advisories were held back, want 0 and %d", other, held, newest)
				}
				if d := rec.Drain[1]; d.Marker.ReceivedAt.Sub(*d.SystemVarz.AnsweredAt) != 30*time.Second {
					t.Errorf("nats-1's marker was taken %s after its system-account answer, want 30s", d.Marker.ReceivedAt.Sub(*d.SystemVarz.AnsweredAt))
				}
				if c := r.engine.connectionCounts("nats-1"); c.Late != row.late {
					t.Errorf("%d of nats-1's advisories came after its tally closed, want %d", c.Late, row.late)
				}
				step, whole := rec.Steps[0], rec.WholeRun
				if want := 1000 + inStep + afterStep - row.late; whole.Advisories != want || step.Advisories != min(want, 1000+inStep) || !step.WithinTolerance {
					t.Errorf("the run counts %d advisories and its step %d (within tolerance: %t), want %d and %d within it",
						whole.Advisories, step.Advisories, step.WithinTolerance, want, min(want, 1000+inStep))
				}
				var kinds []string
				for _, f := range r.engine.Failures() {
					kinds = append(kinds, f.Kind)
				}
				if !slices.Equal(kinds, row.failures) {
					t.Errorf("the tally fails by %v, want %v", kinds, row.failures)
				}
			})
		})
	}
	t.Run("held advisories keep their own step timestamps", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r, send := start(t, 0)
			send("nats-0", 1000)
			send("nats-1", 1000)
			time.Sleep(time.Second)
			if err := r.engine.CloseStep(t.Context(), "stepped", 0); err != nil {
				t.Fatal(err)
			}
			send("nats-0", 1980)
			send("nats-1", 20)
			time.Sleep(time.Second)
			if err := r.engine.CloseStep(t.Context(), "stepped", 1); err != nil {
				t.Fatal(err)
			}
			send("nats-1", 10)
			if err := r.engine.DrainAndClose(t.Context(), AuditShutdown{}); err != nil {
				t.Fatal(err)
			}
			rec := r.engine.Record()
			if rec.Steps[0].Advisories != 2000 || rec.Steps[1].Advisories != 2000 || rec.WholeRun.Advisories != 4010 || rec.Drain[1].HeldAdvisories != newest {
				t.Errorf("steps=%d,%d whole=%d held=%d, want 2000,2000,4010,%d",
					rec.Steps[0].Advisories, rec.Steps[1].Advisories, rec.WholeRun.Advisories, rec.Drain[1].HeldAdvisories, newest)
			}
		})
	})
}

func TestADroppedAdvisoryFailsItsSteps(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(auditCaptured, "slow-consumer.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := ParseSlowConsumerLog(data)
	if err != nil {
		t.Fatal(err)
	}
	if log.Dropped != 2996 || log.Delivered != 4 || log.SlowConsumerEvents != 4 {
		t.Fatalf("the capture reads dropped %d, delivered %d, %d slow-consumer errors; want 2,996, 4 and 4", log.Dropped, log.Delivered, log.SlowConsumerEvents)
	}
	subscribed := log.Events[0]
	r := newAuditRig(t, subscribed.At, "nats-0")
	r.setServerID("nats-0", subscribed.ServerID)
	conn := r.conns["nats-0"]
	conn.state.PendingMsgs, conn.state.PendingBytes = *subscribed.PendingMsgsLimit, *subscribed.PendingBytesLimit
	r.start(t)
	quiet := r.clock.Now()

	a := auditAdv{at: quiet.Add(time.Second), server: "nats-0", account: AccountENVOY, subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"}
	r.send("nats-0", int(log.Delivered), a)
	var summary SlowConsumerEvent
	for _, ev := range log.Events[1:] {
		if ev.Event == "summary" {
			summary = ev
			continue
		}
		if ev.Error != nats.ErrSlowConsumer.Error() {
			t.Fatalf("the captured error %q is not nats.go's slow consumer", ev.Error)
		}
		r.clock.Set(ev.At)
		conn.setDropped(ev.Dropped, conn.State().SlowConsumerEvents+1)
		r.engine.ObserveDrops("nats-0", ev.Dropped, nats.ErrSlowConsumer)
	}
	r.reads.server("nats-0").total = log.Delivered + log.Dropped
	step0End := time.Date(2026, 12, 9, 23, 57, 45, 0, time.UTC)
	r.closeStep(t, "stepped", 0, step0End)
	r.clock.Set(summary.At)
	conn.setDropped(summary.Dropped, conn.State().SlowConsumerEvents)
	r.engine.ObserveDrops("nats-0", summary.Dropped, nil)
	r.closeStep(t, "stepped", 1, time.Date(2026, 12, 9, 23, 58, 30, 0, time.UTC))
	r.closeStep(t, "stepped", 2, time.Date(2026, 12, 9, 23, 59, 0, 0, time.UTC))

	rec := r.engine.Record()
	if s := rec.Steps[0]; s.Advisories != log.Delivered || s.Tally.ByClient["envoy-listener"] != log.Delivered || !auditHasFailure(s.Failures, auditFailDropped) {
		t.Errorf("step 0 holds %d advisories with failures %v; want the 4 delivered alone, failing for the drops", s.Advisories, s.Failures)
	}
	if s := rec.Steps[1]; s.Advisories != 0 || !auditHasFailure(s.Failures, auditFailDropped) {
		t.Errorf("step 1, which the summary's further drops touch, reads %d advisories, failures %v", s.Advisories, s.Failures)
	}
	if s := rec.Steps[2]; auditHasFailure(s.Failures, auditFailDropped) {
		t.Errorf("step 2, which no drop touches, fails for one: %v", s.Failures)
	}
	if c := rec.Connections[0]; c.Dropped != 2996 || c.SlowConsumerEvents != 4 || c.ServerID != subscribed.ServerID || c.PendingLimits.Msgs != 1 {
		t.Errorf("the connection record reads %+v", c)
	}
	if !auditHasFailure(r.engine.Failures(), auditFailDropped) {
		t.Errorf("the drops do not fail the tally: %v", r.engine.Failures())
	}
}

const auditShutdownChild = `
import json, os, signal, socket, sys
host, port, user, name = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4]
signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM})
s = socket.create_connection((host, port))
f = s.makefile("rb")
f.readline()
connect = {"user": user, "pass": os.environ["AUDIT_CHILD_SECRET"], "name": name, "verbose": False, "pedantic": False, "lang": "python", "version": "0", "protocol": 1}
s.sendall(("CONNECT " + json.dumps(connect) + "\r\nSUB _INBOX.shutdown 1\r\nPING\r\n").encode())
while True:
    line = f.readline()
    if line.startswith(b"PONG"):
        break
    if not line or line.startswith(b"-ERR"):
        sys.exit("connect: " + line.decode())
print("ready", flush=True)
signal.sigwait({signal.SIGTERM})
s.sendall(b"PUB $JS.API.INFO _INBOX.shutdown 2\r\n{}\r\n")
while True:
    line = f.readline()
    if not line:
        sys.exit("the server closed the connection")
    if line.startswith(b"PING"):
        s.sendall(b"PONG\r\n")
        continue
    if line.startswith(b"MSG"):
        n = int(line.split()[-1])
        body = f.read(n + 2)[:n]
        print("answered " + body.decode(), flush=True)
        break
s.close()
`

func TestAuditIncludesRequestsMadeDuringCommonShutdown(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("the shutdown child runs under python3: %v", err)
	}
	srv, monitor := auditStartServer(t, "nats-0")
	clientURL, err := url.Parse(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	sys := authMustConnect(t, srv.ClientURL(), HarnessSysUser)
	store := newAuditMemStore()
	const child = "shutdown-child"
	engine, err := NewAuditEngine(AuditEngineConfig{
		Servers: []string{"nats-0"}, Accounts: authTestSpec(t).Accounts(), NoJetStreamAccounts: []string{AccountSYS, AccountNOJS},
		KnownClients: map[string]string{child: child}, MarkerPrefix: "shutdown-",
		Reads:       AuditMonitorReads{Monitors: map[string]string{"nats-0": monitor}, System: sys},
		StoreObject: store.put, DrainBound: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := ConnectPinnedAuditServer(AuditConnectionConfig{Server: "nats-0", URL: srv.ClientURL(), User: HarnessAuditUser, Password: authTestPassword}, engine)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := engine.Attach(conn); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if err := engine.CheckReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if err := engine.RecordQuietPoint(ctx); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(python, "-u", "-c", auditShutdownChild, clientURL.Hostname(), clientURL.Port(), HarnessAdminUser, child)
	cmd.Env = append(os.Environ(), "AUDIT_CHILD_SECRET="+authTestPassword)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	out := bufio.NewReader(stdout)
	if line, err := out.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("the child said %q (%v); its stderr: %s", line, err, stderr.String())
	}

	var order []string
	var rest []byte
	shutdown := AuditShutdown{
		StopProducers: func(context.Context) error {
			order = append(order, "SIGTERM")
			return cmd.Process.Signal(syscall.SIGTERM)
		},
		AwaitListeners: func(context.Context) error {
			var readErr error
			rest, readErr = io.ReadAll(out)
			waitErr := cmd.Wait()
			waited = true
			order = append(order, "EOF and Wait")
			return errors.Join(readErr, waitErr)
		},
		StopObservers: func(context.Context) error {
			order = append(order, "observers stopped")
			return nil
		},
	}
	if err := engine.DrainAndClose(ctx, shutdown); err != nil {
		t.Fatalf("the drain: %v; the child's stderr: %s", err, stderr.String())
	}
	if !slices.Equal(order, []string{"SIGTERM", "EOF and Wait", "observers stopped"}) {
		t.Errorf("the shutdown ran %v", order)
	}
	if !strings.HasPrefix(string(rest), "answered ") || !strings.Contains(string(rest), "account_info_response") {
		t.Fatalf("the child's output after SIGTERM is %q, want its account info answered before its EOF; stderr: %s", rest, stderr.String())
	}

	rec := engine.Record()
	if len(rec.QuietPoint) != 1 || len(rec.Drain) != 1 {
		t.Fatalf("the record holds %d quiet points and %d drains", len(rec.QuietPoint), len(rec.Drain))
	}
	quiet, d := rec.QuietPoint[0], rec.Drain[0]
	if d.SystemVarz.APITotal == nil || *d.SystemVarz.APITotal-quiet.APITotal != 1 {
		t.Errorf("api.total went from %d at the quiet point to %v at the system answer, want the shutdown call's 1", quiet.APITotal, d.SystemVarz.APITotal)
	}
	if d.Marker.ReceivedAt == nil || d.Marker.PublishedAt == nil || d.TimedOut {
		t.Errorf("the drain reads %+v, want its marker taken", d)
	}
	if got := engine.WholeRunTally().ByClient[child]; got != 1 {
		t.Errorf("the whole run's tally holds %d of the child's shutdown call, want 1 before the marker", got)
	}
	if w := rec.WholeRun; w.Advisories != 1 || w.APITotalDelta != 1 || !w.WithinTolerance {
		t.Errorf("the whole run reads %+v, want the shutdown call in both totals", w)
	}
	if c := engine.connectionCounts("nats-0"); c.Late != 0 || c.After != 0 {
		t.Errorf("the connection took %+v: an advisory followed the marker or the last read", c)
	}
	if fs := engine.Failures(); len(fs) != 0 {
		t.Errorf("the tally fails: %v", fs)
	}
}

func auditStartServer(t *testing.T, name string) (*natsserver.Server, string) {
	t.Helper()
	spec := authTestSpec(t)
	dir := t.TempDir()
	if err := WriteAuthDir(filepath.Join(dir, "auth"), spec); err != nil {
		t.Fatal(err)
	}
	ports := authFreePorts(t, 4)
	options := ServerConfigOptions{
		ServerName:  name,
		ClusterName: "envoyload",
		ClientPort:  ports[0],
		ClusterPort: ports[1],
		MonitorPort: ports[2],
		ProfPort:    ports[3],
		StoreDir:    filepath.Join(dir, "jetstream"),
		Routes:      []string{fmt.Sprintf("nats://127.0.0.1:%d", ports[1])},
	}
	rendered, err := RenderServerConfig(natsConfTemplate, spec.ServerOptions(options, "auth"))
	if err != nil {
		t.Fatal(err)
	}
	standalone := regexp.MustCompile(`(?s)"cluster":\s*\{.*?\},\s*`).ReplaceAllString(rendered, "")
	confPath := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(confPath, []byte(standalone), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _ := authStartServer(t, confPath)
	return srv, fmt.Sprintf("http://127.0.0.1:%d", ports[2])
}

func auditHasFailure(fs []FailureRecord, kind string) bool {
	return slices.ContainsFunc(fs, func(f FailureRecord) bool { return f.Kind == kind })
}

type auditAdv struct {
	id, server, account, subject, client, user, kind string
	at                                               time.Time
	nullClient                                       bool
}

func (a auditAdv) wireSubject() string { return a.account + "." + advisorySubject }

func (a auditAdv) payload() []byte {
	m := map[string]any{
		"type": auditAdvisoryType, "id": a.id, "timestamp": a.at, "server": a.server, "subject": a.subject,
		"response": `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0}`,
	}
	if a.nullClient {
		m["client"] = nil
	} else {
		client := map[string]any{"acc": a.account}
		kind := a.kind
		if a.client != "" {
			client["name"], client["user"] = a.client, cmp.Or(a.user, a.client)
			if kind == "" {
				kind = "Client"
			}
		}
		if kind != "" {
			client["kind"] = kind
		}
		m["client"] = client
	}
	data, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return data
}

type auditMemStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newAuditMemStore() *auditMemStore { return &auditMemStore{objects: map[string][]byte{}} }

func (s *auditMemStore) put(_ context.Context, name string, data []byte) (ObjectRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.objects[name]; ok {
		return ObjectRef{}, fmt.Errorf("the object %s is written once", name)
	}
	s.objects[name] = append([]byte(nil), data...)
	sum := sha256.Sum256(data)
	return ObjectRef{Object: name, Bytes: uint64(len(data)), SHA256: hex.EncodeToString(sum[:])}, nil
}

func (s *auditMemStore) get(name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objects[name]
}

type auditFakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *auditFakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *auditFakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 0 {
		c.now = c.now.Add(d)
	}
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

func (c *auditFakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *auditFakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

type auditFakeServer struct {
	name, id   string
	cid        uint64
	total      int64
	inflight   *int64
	unlisted   int
	subszReads int
	varz       [][]byte
	varzReads  int
	onVarz     func(*auditFakeServer)
}

func (s *auditFakeServer) varzJSON(now time.Time) []byte {
	api := map[string]any{"level": 5, "total": s.total, "errors": 0}
	if s.inflight != nil {
		api["inflight"] = *s.inflight
	}
	data, err := json.Marshal(map[string]any{
		"server_id": s.id, "server_name": s.name, "version": "2.15.3", "now": now,
		"jetstream": map[string]any{"stats": map[string]any{"api": api}},
	})
	if err != nil {
		panic(err)
	}
	return data
}

type auditFakeReads struct {
	mu      sync.Mutex
	clock   *auditFakeClock
	now     func() time.Time
	servers map[string]*auditFakeServer
	log     []string
}

func (r *auditFakeReads) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return r.clock.Now()
}

func (r *auditFakeReads) server(name string) *auditFakeServer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.servers[name]
}

func (r *auditFakeReads) note(entry string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, entry)
}

func (r *auditFakeReads) notes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

func (r *auditFakeReads) Subsz(_ context.Context, server, account string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[server]
	if !ok {
		return nil, fmt.Errorf("no server %s", server)
	}
	s.subszReads++
	subs := []map[string]any{}
	if s.unlisted >= 0 && s.subszReads > s.unlisted {
		subs = append(subs, map[string]any{"account": auditAccount, "subject": advisorySubject, "sid": "1", "cid": s.cid})
	}
	return json.Marshal(map[string]any{"server_id": s.id, "now": r.currentTime(), "total": len(subs), "subscriptions_list": subs})
}

func (r *auditFakeReads) Varz(_ context.Context, server string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[server]
	if !ok {
		return nil, fmt.Errorf("no server %s", server)
	}
	s.varzReads++
	r.log = append(r.log, "varz "+server)
	if len(s.varz) > 0 {
		answer := s.varz[0]
		s.varz = s.varz[1:]
		return answer, nil
	}
	if s.onVarz != nil {
		s.onVarz(s)
	}
	return s.varzJSON(r.currentTime()), nil
}

func (r *auditFakeReads) SystemVarz(_ context.Context, serverID string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.servers {
		if s.id == serverID {
			r.log = append(r.log, "system "+s.name)
			return json.Marshal(map[string]any{"server": map[string]any{"name": s.name, "id": s.id}, "data": json.RawMessage(s.varzJSON(r.currentTime()))})
		}
	}
	return nil, fmt.Errorf("no server id %s", serverID)
}

type auditFakeConn struct {
	mu         sync.Mutex
	state      AuditConnState
	engine     *AuditEngine
	reads      *auditFakeReads
	holdMarker bool
	markers    chan []byte
}

func (c *auditFakeConn) State() AuditConnState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.state
	st.Subscriptions = slices.Clone(c.state.Subscriptions)
	return st
}

func (c *auditFakeConn) setDropped(dropped, slowEvents int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Dropped, c.state.SlowConsumerEvents = dropped, slowEvents
}

func (c *auditFakeConn) PublishMarker(payload []byte) error {
	c.mu.Lock()
	hold, server := c.holdMarker, c.state.Server
	c.mu.Unlock()
	c.reads.note("marker " + server)
	c.markers <- payload
	if !hold {
		c.engine.Receive(server, advisorySubject, payload)
	}
	return nil
}

func (c *auditFakeConn) Close() error { return nil }

type auditRig struct {
	clock  *auditFakeClock
	reads  *auditFakeReads
	conns  map[string]*auditFakeConn
	store  *auditMemStore
	engine *AuditEngine
	sent   int
}

func newAuditRig(t *testing.T, start time.Time, servers ...string) *auditRig {
	t.Helper()
	r := &auditRig{clock: &auditFakeClock{now: start}, conns: map[string]*auditFakeConn{}, store: newAuditMemStore()}
	r.reads = &auditFakeReads{clock: r.clock, servers: map[string]*auditFakeServer{}}
	for i, name := range servers {
		r.reads.servers[name] = &auditFakeServer{name: name, id: fmt.Sprintf("NSERVER%d", i), cid: uint64(20 + i)}
	}
	engine, err := NewAuditEngine(AuditEngineConfig{
		Servers: servers, Accounts: []string{AccountENVOY, AccountNOJS}, NoJetStreamAccounts: []string{AccountSYS, AccountNOJS},
		KnownClients: map[string]string{"envoy-listener": ProgramListener}, MarkerPrefix: "test-", Reads: r.reads, Clock: r.clock,
		StoreObject: r.store.put, ReadinessBound: 20 * time.Second, QuietBound: 20 * time.Second, DrainBound: time.Minute, PollInterval: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.engine = engine
	for _, name := range servers {
		s := r.reads.servers[name]
		conn := &auditFakeConn{
			state: AuditConnState{
				Server: name, ServerID: s.id, ClientID: s.cid, ConnectedAt: start, Subscriptions: []string{">"},
				PendingMsgs: 1 << 20, PendingBytes: 1 << 30,
			},
			engine: engine, reads: r.reads, markers: make(chan []byte, 4),
		}
		r.conns[name] = conn
		if err := engine.Attach(conn); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *auditRig) setServerID(server, id string) {
	r.reads.server(server).id = id
	conn := r.conns[server]
	conn.mu.Lock()
	defer conn.mu.Unlock()
	conn.state.ServerID = id
}

func (r *auditRig) start(t *testing.T) {
	t.Helper()
	if err := r.engine.CheckReadiness(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.RecordQuietPoint(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (r *auditRig) send(server string, n int, a auditAdv) {
	for range n {
		r.sent++
		a.id = fmt.Sprintf("adv-%d", r.sent)
		r.engine.Receive(server, a.wireSubject(), a.payload())
	}
}

func (r *auditRig) closeStep(t *testing.T, phase string, index int, at time.Time) {
	t.Helper()
	r.clock.Set(at)
	if err := r.engine.CloseStep(testwait.Context(t), phase, index); err != nil {
		t.Fatal(err)
	}
}

func auditControlLeaveOutEveryTenth(advs []auditControlAdvisory) []auditControlAdvisory {
	seq := map[string]int{}
	return slices.DeleteFunc(slices.Clone(advs), func(a auditControlAdvisory) bool {
		seq[a.server]++
		return seq[a.server]%10 == 0
	})
}

func TestTheControlRecordAndItsCopiesPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	auditOf := func(t *testing.T, rec *EndRecord) AuditRecord {
		t.Helper()
		if rec.LoadSections == nil {
			t.Fatalf("run %s's record holds no load sections", rec.RunID)
		}
		var audit AuditRecord
		if err := json.Unmarshal(rec.Audit, &audit); err != nil {
			t.Fatalf("run %s's audit: %v", rec.RunID, err)
		}
		return audit
	}
	read := func(t *testing.T, file string) ([]byte, *EndRecord) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		var rec EndRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return data, &rec
	}

	_, original := read(t, apiAuditControlFiles[0].file)
	stated := auditOf(t, original)
	if len(stated.Steps) != len(SteppedSchedulePoints) {
		t.Fatalf("the record holds %d steps, not the stepped schedule's %d", len(stated.Steps), len(SteppedSchedulePoints))
	}
	for _, s := range stated.Steps {
		if s.Advisories < auditMinimumAdvisories || !s.MinimumMet || s.Advisories != s.APITotalDelta {
			t.Errorf("the record's step %s/%d holds %d advisories against %d calls, want at least %d and equal", s.Phase, s.Index, s.Advisories, s.APITotalDelta, auditMinimumAdvisories)
		}
	}
	if w := stated.WholeRun; w.Advisories != w.APITotalDelta {
		t.Errorf("the record's whole run holds %d advisories against %d calls, want them equal", w.Advisories, w.APITotalDelta)
	}

	dir := t.TempDir()
	if err := MakeAPIAuditControlRecords(dir); err != nil {
		t.Fatal(err)
	}
	last := len(stated.Steps) - 1
	for _, f := range apiAuditControlFiles {
		committed, rec := read(t, f.file)
		made, err := os.ReadFile(filepath.Join(dir, f.file))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(committed, made) {
			t.Errorf("testdata/%s is not what -make-control-record makes: run `go run ./loadtest envoy-judge -make-control-record` in packages/envoy", f.file)
		}
		report, err := JudgeRecord(ctx, "h-v-api-audit", rec, JudgeOptions{})
		if err != nil || !report.Passed || !report.MustPass {
			t.Errorf("%s reads %s (%s, %v)\n%s", f.file, report.Status, report.Error, err, verdictText(report))
		}
		want, wantWhole := make([]int64, len(stated.Steps)), int64(0)
		switch f.file {
		case "api-audit-control-record-last-20-out.json":
			want[last], wantWhole = -20, -20
		case "api-audit-control-record-timestamps-moved.json":
			want[1], want[2] = -50, 50
		}
		audit := auditOf(t, rec)
		for i, s := range audit.Steps {
			if s.Advisories < auditMinimumAdvisories || s.APITotalDelta != stated.Steps[i].APITotalDelta {
				t.Errorf("%s: step %s/%d holds %d advisories against %d calls, want at least %d against the record's %d", f.file, s.Phase, s.Index, s.Advisories, s.APITotalDelta, auditMinimumAdvisories, stated.Steps[i].APITotalDelta)
			}
			if got := s.Advisories - stated.Steps[i].Advisories; got != want[i] {
				t.Errorf("%s: step %s/%d holds %+d advisories against the record, want %+d", f.file, s.Phase, s.Index, got, want[i])
			}
		}
		if got := audit.WholeRun.Advisories - stated.WholeRun.Advisories; got != wantWhole || audit.WholeRun.APITotalDelta != stated.WholeRun.APITotalDelta {
			t.Errorf("%s: the whole run holds %+d advisories against the record, want %+d", f.file, got, wantWhole)
		}
	}

	tenth, err := apiAuditControlRecord("api-audit-control-tenth-out", func(advs []auditControlAdvisory) []auditControlAdvisory {
		return auditControlLeaveOutEveryTenth(auditControlLeaveOutLast(20)(advs))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range auditOf(t, tenth).Steps {
		if s.Advisories < auditMinimumAdvisories {
			t.Errorf("the tenth-out copy's step %s/%d holds %d advisories, under the minimum", s.Phase, s.Index, s.Advisories)
		}
	}
	report, err := JudgeRecord(ctx, "h-v-api-audit", tenth, JudgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Passed {
		t.Errorf("a copy that also leaves out a tenth passes\n%s", verdictText(report))
	}
	for _, v := range report.Clauses {
		want := ClausePass
		if v.ID == "audit.step-total" || v.ID == "audit.whole-total" {
			want = ClauseFail
		}
		if v.Status != want {
			t.Errorf("the tenth-out copy's %s reads %s (%s), want %s", v.ID, v.Status, v.Detail, want)
		}
	}
	tenth.Run.MustPass, tenth.Run.ExpectFail = false, []string{"audit.step-total", "audit.whole-total"}
	if report, err := JudgeRecord(ctx, "h-v-api-audit", tenth, JudgeOptions{}); err != nil || !report.Passed {
		t.Errorf("the tenth-out copy as its control reads %s (%s, %v)\n%s", report.Status, report.Error, err, verdictText(report))
	}
}

func TestTheNoJSRequestsMakerSendsFromNOJS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if kind := RegisteredEventMakers()["nojs_requests"]; kind != "event" {
		t.Fatalf("nojs_requests is registered as %q, not as an event", kind)
	}
	at := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	var shares []float64
	send := func(_ context.Context, share float64) (NoJSRequests, error) {
		shares = append(shares, share)
		return NoJSRequests{Requests: 300, RatePerS: 0.5, Evidence: []EventEvidence{{Kind: "nojs_advisories", At: at, Detail: "300 NOJS advisories on the audit connections"}}}, nil
	}
	record, err := RunEvent(ctx, &EventContext{Now: now, SendNoJSRequests: send}, ScheduledEvent{Name: "nojs_requests", Phase: "stepped", At: time.Minute, Params: map[string]any{"share": 0.1}})
	if err != nil || record.Outcome != "made" {
		t.Fatalf("nojs_requests was %s (%v)", record.Outcome, err)
	}
	if !slices.Equal(shares, []float64{0.1}) {
		t.Errorf("the requester was asked for the shares %v, want [0.1]", shares)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["requests"] != 300.0 || fields["rate_per_s"] != 0.5 || fields["share"] != 0.1 || len(record.Evidence) != 1 {
		t.Errorf("the record reads %s", data)
	}

	failing := func(_ context.Context, _ float64) (NoJSRequests, error) {
		return NoJSRequests{Requests: 7, Evidence: []EventEvidence{{Kind: "nojs_advisories", At: at, Detail: "7 NOJS advisories"}}}, errors.New("nats: permissions violation")
	}
	for _, row := range []struct {
		name   string
		params map[string]any
		send   func(context.Context, float64) (NoJSRequests, error)
	}{
		{"no share", map[string]any{}, send},
		{"a share of 0", map[string]any{"share": 0}, send},
		{"a share above 1", map[string]any{"share": 1.5}, send},
		{"no NOJS requester", map[string]any{"share": 0.1}, nil},
		{"a failed requester", map[string]any{"share": 0.1}, failing},
	} {
		record, err := RunEvent(ctx, &EventContext{Now: now, SendNoJSRequests: row.send}, ScheduledEvent{Name: "nojs_requests", Params: row.params})
		if err == nil || record.Outcome != "failed" || record.Error == nil {
			t.Errorf("%s: nojs_requests was %s (%v)", row.name, record.Outcome, err)
		}
		if row.name == "a failed requester" && (record.Fields["requests"] != 7 || len(record.Evidence) != 1) {
			t.Errorf("a failed requester's partial requests and evidence are lost: %v, %v", record.Fields, record.Evidence)
		}
	}
	if len(shares) != 1 {
		t.Errorf("a refused nojs_requests asked the requester: %v", shares)
	}
}
