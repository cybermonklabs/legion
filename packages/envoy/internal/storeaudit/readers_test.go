package storeaudit_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestOnlyAStreamRequestIsRead(t *testing.T) {
	for _, row := range []struct {
		subject, want string
		known, writes bool
	}{
		{"$JS.API.STREAM.CREATE.S", "CREATE S", true, true},
		{"$JS.API.STREAM.UPDATE.S", "UPDATE S", true, true},
		{"$JS.API.STREAM.DELETE.S", "DELETE S", true, true},
		{"$JS.API.STREAM.RESTORE.S", "RESTORE S", true, true},
		{"$JS.API.STREAM.PURGE.S", "PURGE S", true, false},
		{"$JS.API.STREAM.INFO.KV_a", "INFO KV_a", true, false},
		{"$JS.API.STREAM.MSG.GET.S", "MSG.GET S", true, false},
		{"$JS.API.STREAM.MSG.DELETE.S", "MSG.DELETE S", true, false},
		{"$JS.API.STREAM.NAMES", "NAMES", true, false},
		{"$JS.API.STREAM.CREATE.", "", false, false},
		{"$JS.API.STREAM.CREATE.a.b", "", false, false},
		{"$JS.API.STREAM.SNAPSHOT.S", "", false, false},
		{"$JS.API.CONSUMER.INFO.S.d", "", false, false},
	} {
		got, known := streamOperation(row.subject)
		if known != row.known || known && (got.String() != row.want || got.writes() != row.writes) {
			t.Errorf("%s reads as %q (known %t, a write %t), want %q (%t, %t)", row.subject, got, known, got.writes(), row.want, row.known, row.writes)
		}
	}
}

func TestTheTraceGivesEachClientsStreamRequest(t *testing.T) {
	const at = "[1] 2026/12/23 01:00:00.000001 [TRC] "
	for _, row := range []struct {
		name, line, subject string
		cid                 uint64
		bad                 bool
	}{
		{"a publish", at + `127.0.0.1:40001 - cid:9 - "v:go:dispatch" - "RUN/dispatch/machine" - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "$JS.API.STREAM.NAMES", 9, false},
		{"a publish with a header, over IPv6", at + `[::1]:40001 - cid:12 - <<- [HPUB $JS.API.STREAM.INFO.S _INBOX.x 12 14]`, "$JS.API.STREAM.INFO.S", 12, false},
		{"a route's forward", at + `127.0.0.1:40001 - rid:9 - <<- [RMSG RUN $JS.API.STREAM.NAMES 2]`, "", 0, false},
		{"the system's own", at + `SYSTEM - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", 0, false},
		{"an outgoing message", at + `127.0.0.1:40001 - cid:9 - ->> [MSG $JS.API.STREAM.NAMES 1 2]`, "", 0, false},
		{"a subscription", at + `127.0.0.1:40001 - cid:9 - <<- [SUB $JS.API.STREAM.> 1]`, "", 0, false},
		{"another subject", at + `127.0.0.1:40001 - cid:9 - <<- [PUB notifications.x 2]`, "", 0, false},
		{"a client with no id", at + `127.0.0.1:40001 - <<- [PUB $JS.API.STREAM.NAMES _INBOX.x 2]`, "", 0, true},
		{"a cut line", at + `127.0.0.1:40001 - cid:9 - <<- [PUB $JS.API.STREAM.NAM`, "", 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cid, subject, err := tracedRequest(row.line)
			if cid != row.cid || subject != row.subject || (err != nil) != row.bad {
				t.Fatalf("the line reads as %q of client %d, %v; want %q of %d, an error %t", subject, cid, err, row.subject, row.cid, row.bad)
			}
		})
	}
}

func TestTheOutputGivesEachStoreNamedAndEachPass(t *testing.T) {
	named := `time=2026-12-25T02:31:51.1Z level=WARN msg="a pass failed" error="` + bus.MissingStore("KV_legion_agents", true, true, nil).Error() + "\"\n"
	before := named +
		`{"time":"2026-12-25T02:31:52Z","level":"INFO","msg":"opened"}` + "\n" +
		`time=2026-12-25T02:31:53Z level=INFO msg="swept got an answer that names no App budget"` + "\n"
	after := named +
		`time=2026-12-25T02:31:54Z level=INFO msg=swept hooks=1` + "\n" +
		`time=2026-12-25T02:31:55Z level=WARN msg="sweep failed" error=x` + "\n"
	stores, logged := readOutput(before+after, len(before), judged.passes)
	if want := []naming{{Store: "KV_legion_agents", Lines: 2, AfterServing: 1}}; !slices.Equal(stores, want) {
		t.Errorf("the output names %+v, want %+v", stores, want)
	}
	if want := map[string]int{"opened": 1, "swept": 1, "sweep failed": 1}; !maps.Equal(logged, want) {
		t.Errorf("the output logs %v, want %v", logged, want)
	}
}

func TestEachLineOfAStoreNotFoundIsRead(t *testing.T) {
	bucket := `level=WARN msg="a pass failed" error="KV_a: ` + nats.ErrBucketNotFound.Error() + `"`
	stream := `level=WARN msg="a pass failed" error="` + (&nats.APIError{Code: 404, ErrorCode: nats.JSErrCodeStreamNotFound, Description: "stream not found"}).Error() + `"`
	if got, want := notFoundLines(bucket+"\nlevel=INFO msg=opened\n"+stream+"\n"), []string{bucket, stream}; !slices.Equal(got, want) {
		t.Fatalf("the lines of a store not found are %q, want %q", got, want)
	}
}

func TestEachDroppedConnectionNeedsAReconnectLineOfItsOwn(t *testing.T) {
	const listener, lane = "envoy-listener audit-host-1", "envoy-role-lane"
	structured := `{"time":"2026-12-24T22:43:57.1Z","level":"INFO","msg":"envoy nats reconnected","name":"` + listener + `","server":"2 of 3"}` + "\n"
	text := `time=2026-12-24T22:43:57.100Z level=INFO msg="envoy nats reconnected" name=` + lane + ` server="2 of 3"` + "\n"
	plain := `2026/12/24 22:43:57 INFO envoy nats reconnected name="` + listener + `" server="2 of 3"` + "\n"
	for _, row := range []struct {
		name, output     string
		dropped, missing []string
	}{
		{"a line of each", structured + text, []string{listener, lane}, nil},
		{"one line for two connections of a name", plain, []string{listener, listener}, []string{listener}},
		{"another connection's line", text, []string{listener}, []string{listener}},
		{"a line of another message", strings.ReplaceAll(structured, "reconnected", "disconnected"), []string{listener}, []string{listener}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if missing := unreconnected(row.dropped, row.output); !slices.Equal(missing, row.missing) {
				t.Fatalf("no reconnect line of %q, want %q", missing, row.missing)
			}
		})
	}
}

func TestAReportCountsAStoreThatIsAskedForAndHeld(t *testing.T) {
	r := report{
		Held:     []string{"KV_a", "KV_b", "KV_unasked"},
		Requests: []operation{{"NAMES", ""}, {"INFO", "KV_b"}, {"INFO", "KV_a"}, {"MSG.GET", "KV_a"}, {"INFO", "KV_named"}, {"INFO", "KV_silent"}},
		Starts:   []startReport{{Named: []naming{{Store: "KV_named", Lines: 1}}}},
	}
	r.count()
	if !slices.Equal(r.Counted, []string{"KV_a", "KV_b"}) || !slices.Equal(r.Unheld, []string{"KV_named", "KV_silent"}) || !slices.Equal(r.Unnamed, []string{"KV_silent"}) {
		t.Fatalf("counted %v, unheld %v, unnamed %v", r.Counted, r.Unheld, r.Unnamed)
	}
}

func TestAReducedGrantKeepsOnlyTheNamedStores(t *testing.T) {
	const lost, kept = bus.LegionAgentBucket, bus.InterestBucket
	for _, p := range processes() {
		grant := p.releaseGrant()
		reduced, removed, err := reducedGrant(grant, startStores)
		if err != nil || len(removed) == 0 {
			t.Fatalf("%s: the reduced grant takes out %v, %v", p.name, removed, err)
		}
		for _, subject := range slices.Concat(reduced.Publish, reduced.Subscribe) {
			if strings.Contains(subject, "KV_"+lost) || strings.Contains(subject, "$KV."+lost) {
				t.Errorf("%s: the reduced grant keeps %s", p.name, subject)
			}
		}
		for _, subject := range grant.Publish {
			if strings.Contains(subject, "KV_"+kept) && !slices.Contains(reduced.Publish, subject) {
				t.Errorf("%s: the reduced grant lost %s, on a store it keeps", p.name, subject)
			}
		}
		for _, subject := range grant.Subscribe {
			if server.SubjectsCollide(subject, targetInbox+".>") {
				t.Errorf("%s may subscribe %s, which a reply to the rig under %s matches", p.name, subject, targetInbox)
			}
		}
	}
}
