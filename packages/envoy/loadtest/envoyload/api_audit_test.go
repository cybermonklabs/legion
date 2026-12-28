package envoyload

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

var auditCaptured = filepath.Join("testdata", "captured", "audit")

func readAuditWire(r io.Reader, markerToken string, noJSAccounts map[string]bool) ([]AuditAdvisory, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var advs []AuditAdvisory
	for lineNo := 1; ; lineNo++ {
		line, err := br.ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" {
			return advs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		line = strings.TrimRight(line, "\r\n")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		var subject string
		var hdrLen, total int
		switch strings.ToUpper(fields[0]) {
		case "INFO", "+OK", "PING", "PONG":
			continue
		case "-ERR":
			return nil, fmt.Errorf("line %d: the server answered %s", lineNo, line)
		case "MSG":
			if len(fields) != 4 && len(fields) != 5 {
				return nil, fmt.Errorf("line %d: %q is no MSG frame", lineNo, line)
			}
			subject = fields[1]
			if total, err = strconv.Atoi(fields[len(fields)-1]); err != nil {
				return nil, fmt.Errorf("line %d: %q: %w", lineNo, line, err)
			}
		case "HMSG":
			if len(fields) != 5 && len(fields) != 6 {
				return nil, fmt.Errorf("line %d: %q is no HMSG frame", lineNo, line)
			}
			subject = fields[1]
			if hdrLen, err = strconv.Atoi(fields[len(fields)-2]); err != nil {
				return nil, fmt.Errorf("line %d: %q: %w", lineNo, line, err)
			}
			if total, err = strconv.Atoi(fields[len(fields)-1]); err != nil {
				return nil, fmt.Errorf("line %d: %q: %w", lineNo, line, err)
			}
		default:
			return nil, fmt.Errorf("line %d: %q is no NATS protocol line", lineNo, line)
		}
		if total < 0 || hdrLen < 0 || hdrLen > total {
			return nil, fmt.Errorf("line %d: %q has sizes that do not hold", lineNo, line)
		}
		body := make([]byte, total+2)
		if _, err := io.ReadFull(br, body); err != nil {
			return nil, fmt.Errorf("line %d: the payload of %q: %w", lineNo, line, err)
		}
		if !bytes.Equal(body[total:], []byte("\r\n")) {
			return nil, fmt.Errorf("line %d: the payload of %q does not end its frame", lineNo, line)
		}
		adv, err := ParseAuditAdvisory(subject, body[hdrLen:total], markerToken, noJSAccounts)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		advs = append(advs, adv)
		lineNo += bytes.Count(body, []byte("\n"))
	}
}

type auditConnCounts struct {
	Taken, Foreign, Late, LeftOut, Unparsed, OtherMarkers, Before, After int64
}

func (e *AuditEngine) connectionCounts(server string) auditConnCounts {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.servers[server]
	return auditConnCounts{Taken: s.taken, Foreign: s.foreign.Load(), Late: s.late, LeftOut: s.leftOut, Unparsed: s.unparsed, OtherMarkers: s.otherMarkers, Before: s.before, After: s.after}
}

func TestTheAuditTallyParsesEachCapturedAdvisory(t *testing.T) {
	t.Parallel()
	noJS := map[string]bool{AccountSYS: true, AccountNOJS: true}
	wire, err := gzip.NewReader(bytes.NewReader(capturedBytes(t, "audit/audit-advisories.wire.gz")))
	if err != nil {
		t.Fatal(err)
	}
	advs, err := readAuditWire(wire, "spike-", noJS)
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
	tally := counts.tally(map[string]int64{}, known, nil)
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
	tally = counts.tally(map[string]int64{}, known, nil)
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
	if op, excluded, err := ClassifyAPISubject(pull); err != nil || op != "CONSUMER.MSG.NEXT" || !excluded {
		t.Errorf("the pull %s reads as %q, excluded %v, %v; want it excluded from the count", pull, op, excluded, err)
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
	if fs := engine.Record().Failures; !auditHasFailure(fs, auditFailSubscriptions) {
		t.Errorf("a second subscription does not fail the tally: %v", fs)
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
	if fs := engine.Record().Failures; !auditHasFailure(fs, auditFailDisconnected) {
		t.Errorf("a disconnect does not fail the tally: %v", fs)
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

	listener := "envoy-listener machine-0-a legion@" + testHarnessCommit
	r.send("nats-0", 1989, in)
	r.send("nats-0", 6, with(func(a *auditAdv) { a.client, a.user = listener, "listener-machine-0-a" }))
	r.send("nats-0", 3, with(func(a *auditAdv) { a.client, a.user = "envoy-role-lane", "listener-machine-0-a" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.client, a.user = "stray", "listener-machine-0-a" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.client, a.user = "envoy-role-lane", "session-a" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.at = t0.Add(-time.Second) }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.at = t1.Add(30 * time.Second) }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.server = "nats-1" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.account = AccountNOJS; a.client = "harness-nojs" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.subject = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-1" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.client = "mystery" }))
	r.send("nats-0", 1, with(func(a *auditAdv) { a.client, a.nullClient = "", true }))
	r.reads.server("nats-0").total = 2002
	r.closeStep(t, "stepped", 0, t1)

	if received := r.engine.NOJSAdvisories(); received != 1 {
		t.Errorf("the audit received %d advisories of NOJS, want 1", received)
	}
	s := r.engine.Record().Steps[0]
	tally := s.Tally
	switch {
	case s.Advisories != 2002 || s.APITotalDelta != 2002:
		t.Errorf("step 0 holds %d advisories against %d calls, want the 2,002 inside its reads", s.Advisories, s.APITotalDelta)
	case tally.ByOperation["STREAM.INFO"] != 2002 || len(tally.ByOperation) != 1:
		t.Errorf("step 0 by operation: %v", tally.ByOperation)
	case !maps.Equal(tally.ByClient, map[string]int64{"envoy-listener": 1989, listener: 6, "envoy-role-lane": 4, "stray": 1, "mystery": 1}) || tally.NoClient != 1:
		t.Errorf("step 0 by client: %v, no-client %d", tally.ByClient, tally.NoClient)
	case !reflect.DeepEqual(tally.ByProgram, map[string]map[string]int64{"machine-0-a": {listener: 6, "envoy-role-lane": 3, "stray": 1}}):
		t.Errorf("step 0 by program: %v; a program's calls are those of its NATS user", tally.ByProgram)
	case tally.ByServer["nats-0"] != 2002 || tally.ByServer["nats-1"] != 0:
		t.Errorf("step 0 by server: %v; another server's advisory on nats-0's connection must count for neither", tally.ByServer)
	case !maps.Equal(tally.ByAccount, map[string]int64{AccountENVOY: 2002}) || !maps.Equal(tally.NoJetStreamAccounts, map[string]int64{AccountNOJS: 1}):
		t.Errorf("step 0 by account %v, apart %v", tally.ByAccount, tally.NoJetStreamAccounts)
	case tally.NextPulls != 1 || !slices.Equal(tally.UnknownClients, []string{"envoy-role-lane", "mystery", "stray"}):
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
		if fs := r.engine.Record().Failures; !auditHasFailure(fs, auditFailReadiness) {
			t.Errorf("a first read before readiness does not fail the tally: %v", fs)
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
		if fs := stuck.engine.Record().Failures; !auditHasFailure(fs, auditFailQuiet) {
			t.Errorf("a busy first read does not fail the tally: %v", fs)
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
		fs := r.engine.Record().Failures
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
		if fs := rec.Failures; len(fs) != 0 {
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
		if fs := r.engine.Record().Failures; !auditHasFailure(fs, auditFailDrain) {
			t.Errorf("the timed-out drain does not fail the tally: %v", fs)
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

	t.Run("D7 a message that does not read fails the verdict on the record", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name    string
			payload []byte
			want    ClauseStatus
		}{
			{"each message reads", nil, ClausePass},
			{"an advisory cut short", []byte(`{"type":"` + auditAdvisoryType), ClauseFail},
		} {
			r := newAuditRig(t, start, "nats-0")
			r.start(t)
			if row.payload != nil {
				r.engine.Receive("nats-0", listener.wireSubject(), row.payload)
			}
			if err := r.engine.DrainAndClose(testwait.Context(t), AuditShutdown{}); err != nil {
				t.Fatal(err)
			}
			if v := auditVerdict(t, r.engine, VariantNormal, "audit.no-drop"); v.Status != row.want {
				t.Errorf("%s: audit.no-drop reads %s (%s), want %s", row.name, v.Status, v.Detail, row.want)
			}
		}
	})
}

func TestAdvisoriesHeldBackAtTheDrainCountOnlyWhenTheMarkerClosesTheTally(t *testing.T) {
	t.Parallel()
	const inStep, afterStep = 1990, 10
	rig := func(t *testing.T, plant func(*AuditEngine)) (*auditRig, func(string, int)) {
		t.Helper()
		r := newAuditRig(t, time.Now(), "nats-0", "nats-1")
		r.engine.clock, r.reads.now = auditWallClock{}, time.Now
		plant(r.engine)
		if err := r.engine.CheckReadiness(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := r.engine.RecordQuietPoint(t.Context()); err != nil {
			t.Fatal(err)
		}
		return r, func(server string, n int) {
			if err := workloadSleep(t.Context(), 10*time.Second); err != nil {
				t.Fatal(err)
			}
			r.send(server, n, auditAdv{at: time.Now(), server: server, account: AccountENVOY,
				subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"})
			r.reads.server(server).total += int64(n)
		}
	}
	start := func(t *testing.T, newest int, closeOnSilence time.Duration) (*auditRig, func(string, int)) {
		t.Helper()
		return rig(t, func(e *AuditEngine) {
			e.closeOnSilence = closeOnSilence
			e.holdBack = func(server string) (int, time.Duration) {
				if server == "nats-1" && newest > 0 {
					return newest, 30 * time.Second
				}
				return 0, 0
			}
		})
	}
	for _, row := range []struct {
		name           string
		newest         int
		closeOnSilence time.Duration
		late           int64
		failures       []string
		planted        ClauseStatus
	}{
		{name: "closed at the marker", newest: 90, planted: ClausePass},
		{name: "closed on silence", newest: 90, closeOnSilence: 10 * time.Second, late: 90, failures: []string{auditFailWholeRun}, planted: ClausePass},
		{name: "under 3% of the run held back", newest: 89, planted: ClauseFail},
		{name: "nothing held back", planted: ClauseFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, send := start(t, row.newest, row.closeOnSilence)
				send("nats-0", 1000)
				send("nats-1", inStep)
				time.Sleep(time.Second)
				if err := r.engine.CloseStep(t.Context(), "stepped", 0); err != nil {
					t.Fatal(err)
				}
				send("nats-1", afterStep)
				r.engine.Receive("nats-1", advisorySubject, []byte(`{"marker":"test-nats-0"}`))
				if c := r.engine.connectionCounts("nats-1"); c.Taken != int64(inStep+afterStep-row.newest) {
					t.Errorf("nats-1's connection took %d advisories before the drain, want all but its newest %d", c.Taken, row.newest)
				}
				if err := r.engine.DrainAndClose(t.Context(), AuditShutdown{}); err != nil {
					t.Fatal(err)
				}

				rec := r.engine.Record()
				if other, held := rec.Drain[0].HeldAdvisories, rec.Drain[1].HeldAdvisories; other != 0 || held != int64(row.newest) {
					t.Errorf("the record says %d and %d advisories were held back, want 0 and %d", other, held, row.newest)
				}
				after := 30 * time.Second
				if row.newest == 0 {
					after = 0
				}
				if d := rec.Drain[1]; d.Marker.ReceivedAt.Sub(*d.SystemVarz.AnsweredAt) != after {
					t.Errorf("nats-1's marker was taken %s after its system-account answer, want %s", d.Marker.ReceivedAt.Sub(*d.SystemVarz.AnsweredAt), after)
				}
				if v := auditVerdict(t, r.engine, VariantHoldLastAdvisories, "audit.hold-last"); v.Status != row.planted {
					t.Errorf("audit.hold-last reads %s (%s), want %s", v.Status, v.Detail, row.planted)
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
				for _, f := range rec.Failures {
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
			const newest = 60
			r, send := start(t, newest, 0)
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
	hold := func(d time.Duration, every uint64, servers ...string) func(AuditAdvisory, string, uint64) time.Duration {
		return func(_ AuditAdvisory, server string, seq uint64) time.Duration {
			if slices.Contains(servers, server) && seq%every == 0 {
				return d
			}
			return 0
		}
	}
	for _, row := range []struct {
		name    string
		hold    func(AuditAdvisory, string, uint64) time.Duration
		planted ClauseStatus
	}{
		{"each of one server's advisories held 3 seconds", hold(3*time.Second, 1, "nats-1"), ClausePass},
		{"none held", auditHoldDelay, ClauseFail},
		{"each held under 3 seconds", hold(2999*time.Millisecond, 1, "nats-1"), ClauseFail},
		{"every other one held", hold(3*time.Second, 2, "nats-1"), ClauseFail},
		{"each of two servers' held", hold(3*time.Second, 1, "nats-0", "nats-1"), ClauseFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, send := rig(t, func(e *AuditEngine) { e.holdDelay = row.hold })
				for step := range 2 {
					send("nats-0", 1000)
					send("nats-1", 1000)
					time.Sleep(time.Second)
					if err := r.engine.CloseStep(t.Context(), "stepped", step); err != nil {
						t.Fatal(err)
					}
				}
				send("nats-1", 10)
				if err := r.engine.DrainAndClose(t.Context(), AuditShutdown{}); err != nil {
					t.Fatal(err)
				}
				rec := r.engine.Record()
				if rec.Steps[0].Advisories != 2000 || rec.Steps[1].Advisories != 2000 || rec.WholeRun.Advisories != 4010 || !rec.WholeRun.WithinTolerance {
					t.Errorf("steps=%d,%d whole=%d, want each step's tally unchanged at 2000,2000,4010", rec.Steps[0].Advisories, rec.Steps[1].Advisories, rec.WholeRun.Advisories)
				}
				if v := auditVerdict(t, r.engine, VariantHoldEachAdvisory, "audit.hold-each"); v.Status != row.planted {
					t.Errorf("audit.hold-each reads %s (%s), want %s", v.Status, v.Detail, row.planted)
				}
			})
		})
	}
}

func TestADroppedAdvisoryFailsItsSteps(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join(auditCaptured, "slow-consumer.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	type slowConsumerEvent struct {
		At                time.Time `json:"at"`
		Event             string    `json:"event"`
		ServerID          string    `json:"server_id"`
		PendingMsgsLimit  *int      `json:"pending_msgs_limit"`
		PendingBytesLimit *int      `json:"pending_bytes_limit"`
		Dropped           int64     `json:"dropped"`
		Delivered         int64     `json:"delivered"`
		Error             string    `json:"error"`
	}
	var captured []slowConsumerEvent
	for line := range bytes.Lines(data) {
		var ev slowConsumerEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		captured = append(captured, ev)
	}
	if len(captured) != 6 {
		t.Fatalf("the capture holds %d events, want its subscription, four slow-consumer errors and its summary", len(captured))
	}
	subscribed, summary := captured[0], captured[5]
	if subscribed.Event != "subscribed" || summary.Event != "summary" || summary.Dropped != 2996 || summary.Delivered != 4 {
		t.Fatalf("the capture runs from %+v to %+v; want a subscription and a summary of 2,996 dropped and 4 delivered", subscribed, summary)
	}
	r := newAuditRig(t, subscribed.At, "nats-0")
	r.setServerID("nats-0", subscribed.ServerID)
	conn := r.conns["nats-0"]
	conn.state.PendingMsgs, conn.state.PendingBytes = *subscribed.PendingMsgsLimit, *subscribed.PendingBytesLimit
	r.start(t)
	quiet := r.clock.Now()

	a := auditAdv{at: quiet.Add(time.Second), server: "nats-0", account: AccountENVOY, subject: "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", client: "envoy-listener"}
	r.send("nats-0", int(summary.Delivered), a)
	for _, ev := range captured[1:5] {
		if ev.Error != nats.ErrSlowConsumer.Error() {
			t.Fatalf("the captured error %q is not nats.go's slow consumer", ev.Error)
		}
		r.clock.Set(ev.At)
		conn.setDropped(ev.Dropped, conn.State().SlowConsumerEvents+1)
		r.engine.ObserveDrops("nats-0", ev.Dropped, nats.ErrSlowConsumer)
	}
	r.reads.server("nats-0").total = summary.Delivered + summary.Dropped
	step0End := time.Date(2026, 12, 9, 23, 57, 45, 0, time.UTC)
	r.closeStep(t, "stepped", 0, step0End)
	r.clock.Set(summary.At)
	conn.setDropped(summary.Dropped, conn.State().SlowConsumerEvents)
	r.engine.ObserveDrops("nats-0", summary.Dropped, nil)
	r.closeStep(t, "stepped", 1, time.Date(2026, 12, 9, 23, 58, 30, 0, time.UTC))
	r.closeStep(t, "stepped", 2, time.Date(2026, 12, 9, 23, 59, 0, 0, time.UTC))
	r.reads.server("nats-0").onVarz = func(*auditFakeServer) {
		r.clock.Advance(time.Second)
		r.engine.ObserveDrops("nats-0", summary.Dropped, nats.ErrSlowConsumer)
		r.clock.Advance(time.Second)
	}
	r.closeStep(t, "stepped", 3, time.Date(2026, 12, 9, 23, 59, 30, 0, time.UTC))
	r.reads.server("nats-0").onVarz = nil
	r.closeStep(t, "stepped", 4, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))

	rec := r.engine.Record()
	if s := rec.Steps[0]; s.Advisories != summary.Delivered || s.Tally.ByClient["envoy-listener"] != summary.Delivered || !auditHasFailure(s.Failures, auditFailDropped) {
		t.Errorf("step 0 holds %d advisories with failures %v; want the 4 delivered alone, failing for the drops", s.Advisories, s.Failures)
	}
	if s := rec.Steps[1]; s.Advisories != 0 || !auditHasFailure(s.Failures, auditFailDropped) {
		t.Errorf("step 1, which the summary's further drops touch, reads %d advisories, failures %v", s.Advisories, s.Failures)
	}
	if s := rec.Steps[2]; auditHasFailure(s.Failures, auditFailDropped) {
		t.Errorf("step 2, which no drop touches, fails for one: %v", s.Failures)
	}
	for _, s := range rec.Steps[3:5] {
		if !auditHasFailure(s.Failures, auditFailDropped) {
			t.Errorf("step %d, on one side of the boundary read a slow-consumer error came during, reads failures %v, want the drop", s.Index, s.Failures)
		}
	}
	if c := rec.Connections[0]; c.Dropped != 2996 || c.SlowConsumerEvents != 4 || c.ServerID != subscribed.ServerID || c.PendingLimits.Msgs != 1 {
		t.Errorf("the connection record reads %+v", c)
	}
	if !auditHasFailure(rec.Failures, auditFailDropped) {
		t.Errorf("the drops do not fail the tally: %v", rec.Failures)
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

type auditDrainClock struct {
	AuditMonitorReads
	mu      sync.Mutex
	stopped bool
	skipped time.Duration
}

func (c *auditDrainClock) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
}

func (c *auditDrainClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.skipped)
}

func (c *auditDrainClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped {
		return time.After(d)
	}
	c.skipped += d
	due := make(chan time.Time, 1)
	due <- time.Now().Add(c.skipped)
	return due
}

func (c *auditDrainClock) moved(raw []byte) ([]byte, error) {
	var varz map[string]json.RawMessage
	if err := json.Unmarshal(raw, &varz); err != nil {
		return nil, err
	}
	var now time.Time
	if err := json.Unmarshal(varz["now"], &now); err != nil {
		return nil, err
	}
	c.mu.Lock()
	now = now.Add(c.skipped)
	c.mu.Unlock()
	var err error
	if varz["now"], err = json.Marshal(now); err != nil {
		return nil, err
	}
	return json.Marshal(varz)
}

func (c *auditDrainClock) Varz(ctx context.Context, server string) ([]byte, error) {
	raw, err := c.AuditMonitorReads.Varz(ctx, server)
	if err != nil {
		return nil, err
	}
	return c.moved(raw)
}

func (c *auditDrainClock) SystemVarz(ctx context.Context, serverID string) ([]byte, error) {
	raw, err := c.AuditMonitorReads.SystemVarz(ctx, serverID)
	if err != nil {
		return nil, err
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	if answer["data"], err = c.moved(answer["data"]); err != nil {
		return nil, err
	}
	return json.Marshal(answer)
}

// The shutdown's own API call is in both totals of the whole run. The server, the child and the
// audit connection are real. Once the last producer has stopped, auditDrainClock moves the engine's
// clock and the server's `now` together over the drain's wait, so the drain still reads its two
// equal totals auditDrainGap apart.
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
	clock := &auditDrainClock{AuditMonitorReads: AuditMonitorReads{Monitors: map[string]string{"nats-0": monitor}, System: sys}}
	engine, err := NewAuditEngine(AuditEngineConfig{
		Servers: []string{"nats-0"}, Accounts: authTestSpec(t).Accounts(), NoJetStreamAccounts: []string{AccountSYS, AccountNOJS},
		KnownClients: map[string]string{child: child}, MarkerPrefix: "shutdown-",
		Reads: clock, Clock: clock,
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
			clock.stop()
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
	if reads := d.EqualReads; len(reads) != 2 || reads[1].Now.Sub(reads[0].Now) < auditDrainGap {
		t.Errorf("the drain ended on the reads %+v, want two equal totals %v apart", reads, auditDrainGap)
	}
	if w := rec.WholeRun; w.Advisories != 1 || w.APITotalDelta != 1 || !w.WithinTolerance {
		t.Errorf("the whole run reads %+v, want the shutdown call in both totals", w)
	}
	if c := engine.connectionCounts("nats-0"); c.Late != 0 || c.After != 0 {
		t.Errorf("the connection took %+v: an advisory followed the marker or the last read", c)
	}
	if fs := engine.Record().Failures; len(fs) != 0 {
		t.Errorf("the tally fails: %v", fs)
	}
}

func auditWorkload(t *testing.T, audit *RunAudit, knobs map[string]any) (*loadWorkload, memoryStore, map[string]string) {
	t.Helper()
	port := func(address string) int {
		t.Helper()
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.Atoi(u.Port())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	var servers []WorkloadServer
	clients := map[string]string{}
	for _, name := range []string{"nats-0", "nats-1"} {
		srv, monitor := auditStartServer(t, name)
		clients[name] = srv.ClientURL()
		servers = append(servers, WorkloadServer{Name: name, ClientPort: port(srv.ClientURL()), MonitorPort: port(monitor)})
	}
	store := newMemoryStore()
	w := newLoadWorkload(&ObserverContext{
		Run: &EffectiveRun{Run: RunFile{Audit: audit, Knobs: knobs}}, WorkDir: t.TempDir(),
		Recorder: startedRecorder(t, store, "audit-start", "pod-1", time.Now().UTC(), ExecutorLoad),
	}, WorkloadRuntimeOptions{Servers: servers, HTTP: http.DefaultClient})
	w.secret, w.auth = authTestPassword, authTestSpec(t)
	t.Cleanup(func() {
		if w.audit != nil {
			w.audit.close()
		}
	})
	return w, store, clients
}

func TestTheReadinessControlReadsVarzWhileSubszDoesNotListItsConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		knobs    map[string]any
		unlisted string
		want     ClauseStatus
	}{
		{"planted", map[string]any{"audit_skip_readiness": true}, "nats-0", ClauseFail},
		{"not planted", nil, "", ClausePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			w, store, clients := auditWorkload(t, &RunAudit{}, row.knobs)
			if err := w.startAudit(ctx); err != nil {
				t.Fatal(err)
			}

			engine := w.audit.engine
			readiness := engine.Record().Readiness
			if want := len(clients) * len(w.auth.Accounts()); len(readiness) != want {
				t.Fatalf("the record holds %d /subsz answers before the first /varz read, want %d: each server's of each account", len(readiness), want)
			}
			for _, read := range readiness {
				if !readDone(read.Read) {
					t.Fatalf("the /subsz read of %s in %s did not complete: %+v", read.Server, read.Account, read.Read)
				}
				raw, err := store.ReadObject(ctx, read.Read.Object.Object, "")
				if err != nil {
					t.Fatal(err)
				}
				snap, err := ParseSubsz(raw)
				if err != nil {
					t.Fatal(err)
				}
				listed, want := auditSubszLists(snap, engine.connOf(read.Server).State().ClientID), read.Server != row.unlisted
				if listed != want || read.Listed != want {
					t.Errorf("%s's stored /subsz of %s lists its audit connection %v and the record says %v, want %v", read.Server, read.Account, listed, read.Listed, want)
				}
			}
			if v := auditVerdict(t, engine, VariantNormal, "audit.readiness"); v.Status != row.want {
				t.Errorf("audit.readiness reads %s (%s), want %s", v.Status, v.Detail, row.want)
			}
			if v := auditVerdict(t, engine, VariantNormal, "audit.pinned"); v.Status != ClausePass {
				t.Errorf("audit.pinned reads %s (%s), want each connection to hold its one subscription once the run starts", v.Status, v.Detail)
			}
			admin := authMustConnect(t, clients["nats-0"], HarnessAdminUser)
			if _, err := admin.RequestWithContext(ctx, natsserver.JSApiAccountInfo, []byte("{}")); err != nil {
				t.Fatalf("the admin's account info: %v", err)
			}
			testwait.Eventually(t, "nats-0's connection to take the advisory of a call after the first /varz read", func() bool {
				return engine.connectionCounts("nats-0").Taken == 1
			})
		})
	}
}

func TestAProgramsCallsAreTalliedUnderTheNamesTheServersSaw(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, client string
		want         ClauseStatus
	}{
		{"a name of the program with its build", "dispatch-intake legion@" + testHarnessCommit, ClausePass},
		{"a name nobody expects", "stray", ClauseFail},
		{"another program's name", "envoy-role-lane legion@" + testHarnessCommit, ClauseFail},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			w, _, clients := auditWorkload(t, &RunAudit{}, nil)
			generation := RunGeneration{InstanceID: "dispatch-a", NATSUser: ProgramDispatch + "-d0.g0"}
			w.oc.Run.Run.Programs = []RunProgram{{Program: programDispatch, Generations: []RunGeneration{generation}}}
			w.programs = []map[string]any{{
				"program": programDispatch, "measured": true, "instance_id": generation.InstanceID, "nats_user": generation.NATSUser,
				"started_at": time.Now(), "connection_names": []string{},
			}}
			if err := w.startAudit(ctx); err != nil {
				t.Fatal(err)
			}
			engine := w.audit.engine
			conn := authMustConnect(t, clients["nats-0"], generation.NATSUser, nats.Name(row.client))
			if _, err := conn.RequestWithContext(ctx, natsserver.JSApiAccountInfo, []byte("{}")); err != nil {
				t.Fatalf("the program's account info: %v", err)
			}
			testwait.Eventually(t, "nats-0's connection to take the advisory of the program's call", func() bool {
				return engine.connectionCounts("nats-0").Taken == 1
			})
			conn.Close()
			testwait.Eventually(t, "nats-0 to list the program's connection as closed", func() bool {
				raw, err := w.monitorRead(ctx, w.opts.Servers[0], "/connz?state=closed")
				return err == nil && bytes.Contains(raw, []byte(strconv.Quote(row.client)))
			})
			if err := w.recordConnectionNames(ctx); err != nil {
				t.Fatal(err)
			}
			if err := engine.CloseStep(ctx, "stepped", 0); err != nil {
				t.Fatal(err)
			}
			if names := w.programs[0]["connection_names"]; !reflect.DeepEqual(names, []string{row.client}) {
				t.Errorf("the program map names the connections %v, want the one the servers list, %q", names, row.client)
			}
			m := auditRecord(engine)
			tally := m["audit"].(AuditRecord).Steps[0].Tally
			if !maps.Equal(tally.ByClient, map[string]int64{row.client: 1}) || !maps.Equal(tally.ByProgram[generation.InstanceID], tally.ByClient) {
				t.Errorf("the step files the call as %v, by program %v, want it under %q", tally.ByClient, tally.ByProgram, row.client)
			}
			for _, program := range m["programs"].([]any) {
				p := program.(jobj)
				if id := p["instance_id"].(string); id == generation.InstanceID {
					p["connection_names"] = w.programs[0]["connection_names"]
				} else {
					tally.ByProgram[id] = map[string]int64{}
				}
			}
			if v := auditClause(t, m, "audit.programs"); v.Status != row.want {
				t.Errorf("audit.programs reads %s (%s), want %s", v.Status, v.Detail, row.want)
			}
		})
	}
}

func TestTheListenerAndDispatchConnectUnderTheNamesTheTallyExpects(t *testing.T) {
	t.Parallel()
	rig := newProfileTransitionRig(t)
	needGitHubAppKey := []string{"dispatch-intake", "dispatch-job-intake"}
	for _, program := range rig.run.effective.Run.Programs {
		generation := program.Generations[0]
		want := slices.DeleteFunc(slices.Sorted(slices.Values(programClientNames(program, generation))),
			func(name string) bool { return slices.Contains(needGitHubAppKey, name) })
		testwait.Until(t, fmt.Sprintf("the servers to list %s's connections as %q", generation.InstanceID, want), func() ([]string, bool) {
			listed, err := rig.work.connectionNames(t.Context(), generation.NATSUser)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, name := range listed {
				names = append(names, auditClientBuild.ReplaceAllString(name, ""))
			}
			slices.Sort(names)
			names = slices.Compact(names)
			return names, slices.Equal(names, want)
		})
	}
}

func auditStartServer(t *testing.T, name string) (*natsserver.Server, string) {
	t.Helper()
	spec := authTestSpec(t)
	dir := t.TempDir()
	if err := WriteAuthDir(filepath.Join(dir, "auth"), spec); err != nil {
		t.Fatal(err)
	}
	ports := workloadTestPorts(t)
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

func auditVerdict(t *testing.T, engine *AuditEngine, variant, clause string) ClauseVerdict {
	t.Helper()
	return auditClause(t, runningVariant(auditRecord(engine), variant), clause)
}

func auditRecord(engine *AuditEngine) jobj {
	m, audit := judgeRunOf("h-v-api-audit"), engine.Record()
	if audit.Subjects.Object == "" {
		audit.Subjects = *madeObject(auditSubjectsObject)
	}
	ran := map[string]bool{}
	for _, c := range audit.Connections {
		ran[c.Server] = true
	}
	others := madeJSON[AuditRecord](m["audit"])
	audit.Connections = append(audit.Connections, slices.DeleteFunc(others.Connections, func(c AuditConnectionRecord) bool { return ran[c.Server] })...)
	audit.Readiness = append(audit.Readiness, slices.DeleteFunc(others.Readiness, func(r AuditReadinessRecord) bool { return ran[r.Server] })...)
	audit.QuietPoint = append(audit.QuietPoint, slices.DeleteFunc(others.QuietPoint, func(q AuditQuietRecord) bool { return ran[q.Server] })...)
	var servers []any
	for i, c := range audit.Connections {
		servers = append(servers, jobj{"name": c.Server, "server_id": c.ServerID, "client_port": 4222 + i, "monitor_port": 8222 + i, "prof_port": 6060 + i})
	}
	m["cluster"].(jobj)["servers"], m["audit"] = servers, audit
	return m
}

func auditClause(t *testing.T, m jobj, clause string) ClauseVerdict {
	t.Helper()
	report := judgeOK(t, sideAJudges(), "h-v-api-audit", m, JudgeOptions{})
	i := slices.IndexFunc(report.Clauses, func(v ClauseVerdict) bool { return v.ID == clause })
	if i < 0 {
		t.Fatalf("the record gives no verdict of %s: %s\n%s", clause, report.Error, verdictText(report))
	}
	return report.Clauses[i]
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
	return ObjectRef{Object: name, Bytes: uint64(len(data)), SHA256: hex.EncodeToString(sum[:]), ObjectGeneration: madeGeneration}, nil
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

func (c *auditFakeConn) Subscribe(subject string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state.Subscriptions = append(c.state.Subscriptions, subject)
	return nil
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
		Programs:    map[string]AuditProgram{"listener-machine-0-a": {InstanceID: "machine-0-a", ClientNames: []string{"envoy-listener machine-0-a", "envoy-role-lane"}}},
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
		rec, err := ReadEndRecord(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return data, rec
	}

	_, original := read(t, apiAuditControlFiles[0].file)
	controlParts, err := keptBeside(filepath.Join("testdata", apiAuditControlFiles[0].file))
	if err != nil {
		t.Fatal(err)
	}
	stated := auditOf(t, original)
	if len(stated.Steps) != 5 {
		t.Fatalf("the record holds %d steps, want 5", len(stated.Steps))
	}
	for _, s := range stated.Steps {
		if s.Advisories != 2000 || s.APITotalDelta != 2000 || !s.MinimumMet {
			t.Errorf("the record's step %s/%d holds %d advisories against %d calls, want 2,000 of each", s.Phase, s.Index, s.Advisories, s.APITotalDelta)
		}
	}
	if w := stated.WholeRun; w.Advisories != w.APITotalDelta {
		t.Errorf("the record's whole run holds %d advisories against %d calls, want them equal", w.Advisories, w.APITotalDelta)
	}
	expect := func(t *testing.T, what string, rec *EndRecord, opts JudgeOptions, failing ...string) {
		t.Helper()
		opts.Attempt = controlParts
		report, err := JudgeRecord(ctx, "h-v-api-audit", rec, opts)
		if err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		if report.Passed != (len(failing) == 0) {
			t.Errorf("%s reads %s (%s)\n%s", what, report.Status, report.Error, verdictText(report))
		}
		for _, v := range report.Clauses {
			want := ClausePass
			if slices.Contains(failing, v.ID) {
				want = ClauseFail
			}
			if v.Status != want {
				t.Errorf("%s: %s reads %s (%s), want %s", what, v.ID, v.Status, v.Detail, want)
			}
		}
	}

	dir := t.TempDir()
	if err := MakeAPIAuditControlRecords(dir); err != nil {
		t.Fatal(err)
	}
	if made, err := keptBeside(filepath.Join(dir, apiAuditControlFiles[0].file)); err != nil || !maps.EqualFunc(controlParts, made, bytes.Equal) {
		t.Errorf("the archive of the control record's stored objects is not what -make-control-record makes (%v): run it as below", err)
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
		if !rec.Run.MustPass {
			t.Errorf("%s does not declare must_pass", f.file)
		}
		if f.change == nil {
			expect(t, f.file, rec, JudgeOptions{})
		} else {
			expect(t, f.file+" beside the record it was changed from", rec, JudgeOptions{CopyOf: original})
			expect(t, f.file+" alone", rec, JudgeOptions{}, "audit.step-volume")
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
			if s.APITotalDelta != stated.Steps[i].APITotalDelta {
				t.Errorf("%s: step %s/%d holds %d calls, want the record's %d", f.file, s.Phase, s.Index, s.APITotalDelta, stated.Steps[i].APITotalDelta)
			}
			if got := s.Advisories - stated.Steps[i].Advisories; got != want[i] {
				t.Errorf("%s: step %s/%d holds %+d advisories against the record, want %+d", f.file, s.Phase, s.Index, got, want[i])
			}
		}
		if got := audit.WholeRun.Advisories - stated.WholeRun.Advisories; got != wantWhole || audit.WholeRun.APITotalDelta != stated.WholeRun.APITotalDelta {
			t.Errorf("%s: the whole run holds %+d advisories against the record, want %+d", f.file, got, wantWhole)
		}
	}

	low, err := reread(original)
	if err != nil {
		t.Fatal(err)
	}
	audit := auditOf(t, low)
	step := &audit.Steps[2]
	step.Advisories, step.APITotalDelta = step.Advisories-1, step.APITotalDelta-1
	server := &step.Servers[0]
	server.Advisories, server.APITotalDelta, server.Second.APITotal = server.Advisories-1, server.APITotalDelta-1, server.Second.APITotal-1
	step.Tally.ByServer[server.Server]--
	for _, counts := range []map[string]int64{step.Tally.ByOperation, step.Tally.ByClient, step.Tally.ByAccount} {
		counts[slices.Sorted(maps.Keys(counts))[0]]--
	}
	if low.Audit, err = json.Marshal(audit); err != nil {
		t.Fatal(err)
	}
	expect(t, "a record with a step of 1,999", low, JudgeOptions{}, "audit.step-volume")
	expect(t, "a record with a step of 1,999 beside another run's record", low, JudgeOptions{CopyOf: original}, "audit.step-volume")
	expect(t, "a copy of a record with a step of 1,999", low, JudgeOptions{CopyOf: low}, "audit.step-volume")
	if _, err := JudgeRecord(ctx, "h-v-api-audit", original, JudgeOptions{CopyOf: original, CopyKind: "no-such-copy"}); err == nil {
		t.Error("the judge reads a made copy and a registered copy of one record")
	}

	parts := maps.Clone(controlParts)
	tenthOut := func(change auditControlChange) *EndRecord {
		made, err := apiAuditControlRecord("api-audit-control-tenth-out", change)
		if err != nil {
			t.Fatal(err)
		}
		record, err := made.finish()
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(parts, made.stored)
		return madeJSON[*EndRecord](record)
	}
	expect(t, "a copy that also leaves out a tenth", tenthOut(func(advs []auditControlAdvisory) []auditControlAdvisory {
		return auditControlLeaveOutEveryTenth(auditControlLeaveOutLast(20)(advs))
	}), JudgeOptions{CopyOf: original}, "audit.step-total", "audit.whole-total")
	const controlFile = "runs/controls/audit-tenth-left-out.yaml"
	control := expectingFailures(madeJSON[jobj](tenthOut(auditControlLeaveOutEveryTenth)), "audit.step-total", "audit.whole-total")
	files := control[judgeTestRunFilesKey].(fstest.MapFS)
	files[controlFile], files[auditControlRunFile] = files[auditControlRunFile], &fstest.MapFile{Data: made(committedRunFiles.ReadFile(auditControlRunFile))}
	control["run"].(jobj)["file"] = controlFile
	if report := judgeOK(t, sideAJudges(), "h-v-api-audit", control, JudgeOptions{CopyOf: original, Attempt: parts}); !report.Passed {
		t.Errorf("the tenth-out copy as its control reads %s (%s)\n%s", report.Status, report.Error, verdictText(report))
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
		return NoJSRequests{Requests: 300, Advisories: 300, RatePerS: 0.5, Evidence: []EventEvidence{{Kind: "nojs_advisories", At: at, Detail: "300 NOJS advisories on the audit connections"}}}, nil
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

	unseen := func(_ context.Context, _ float64) (NoJSRequests, error) {
		return NoJSRequests{Requests: 7, Advisories: 6}, nil
	}
	unsent := func(_ context.Context, _ float64) (NoJSRequests, error) { return NoJSRequests{}, nil }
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
		{"a request the audit saw no advisory of", map[string]any{"share": 0.1}, unseen},
		{"no request", map[string]any{"share": 0.1}, unsent},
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

func TestTheNoJSRequestsKeepTheirShareOfTheWholeStep(t *testing.T) {
	t.Parallel()
	const share, tolerance, at, length = 0.1, 0.05, 2 * time.Minute, 6 * time.Minute
	for _, row := range []struct {
		name                 string
		burst, before, after float64
	}{
		{"most calls come before the event, as the sessions start", 40000, 25, 25},
		{"a steady rate", 0, 25, 25},
		{"a rate that rises after the event", 0, 5, 100},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				calls := func() float64 {
					passed := time.Since(began)
					return row.burst + row.before*min(passed, at).Seconds() + row.after*max(passed-at, 0).Seconds()
				}
				time.Sleep(at)
				sent, err := paceNoJSRequests(t.Context(), share, length-at, func(context.Context) (uint64, error) { return uint64(calls()), nil },
					func(context.Context) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				if passed := time.Since(began); passed > length {
					t.Errorf("the event ended %s after the step's schedule", passed-length)
				}
				time.Sleep(length - time.Since(began))
				if got := float64(sent.requests) / calls(); math.Abs(got-share) > tolerance*share || sent.answered != sent.requests {
					t.Errorf("the event sent %d requests, %d answered, for a step of %.0f calls: a share of %.4f, want %v within %v of it", sent.requests, sent.answered, calls(), got, share, tolerance)
				}
			})
		})
	}

	t.Run("against the servers' own api.total", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		w, _, clients := auditWorkload(t, &RunAudit{NoJS: true}, nil)
		if err := w.startAudit(ctx); err != nil {
			t.Fatal(err)
		}
		admin := authMustConnect(t, clients["nats-0"], HarnessAdminUser)
		for range 40 {
			if _, err := admin.RequestWithContext(ctx, natsserver.JSApiAccountInfo, []byte("{}")); err != nil {
				t.Fatalf("the admin's account info: %v", err)
			}
		}
		sent, err := w.sendNoJSRequests(ctx, 0.1, 0)
		if err != nil || sent.Requests != 4 {
			t.Fatalf("the event sent %d requests for a step of 40 calls (%v), want 4", sent.Requests, err)
		}
		var detail map[string]any
		if err := json.Unmarshal([]byte(sent.Evidence[0].Detail), &detail); err != nil || detail["step_calls"] != 40.0 || detail["share_sent"] != 0.1 {
			t.Errorf("the event's evidence reads %s (%v), want its 4 requests as a share of 0.1 of the step's 40 calls", sent.Evidence[0].Detail, err)
		}
		engine := w.audit.engine
		testwait.Eventually(t, "the audit connections to take each call's advisory", func() bool {
			return engine.connectionCounts("nats-0").Taken+engine.connectionCounts("nats-1").Taken == 44
		})
		if err := engine.CloseStep(ctx, "stepped", 0); err != nil {
			t.Fatal(err)
		}
		if s := engine.Record().Steps[0]; s.APITotalDelta != 40 || s.Advisories != 40 || !maps.Equal(s.Tally.NoJetStreamAccounts, map[string]int64{AccountNOJS: 4}) {
			t.Errorf("the step holds %d advisories against %d calls, and apart %v; want 40, 40 and NOJS's 4", s.Advisories, s.APITotalDelta, s.Tally.NoJetStreamAccounts)
		}
	})
}
