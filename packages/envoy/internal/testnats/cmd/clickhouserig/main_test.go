package main

import (
	"io"
	"slices"
	"strings"
	"testing"
)

// traceOf is a server trace log holding each of protocol, a client's protocol line written as
// nats-server's trace writes one, all from connection cid.
func traceOf(cid string, protocol ...string) io.Reader {
	var lines []string
	for _, line := range protocol {
		lines = append(lines, "[1] 2026/12/18 00:00:00.000000 [TRC] 127.0.0.1:1 - cid:"+cid+` - "v1.55.0:go" - <<- [`+line+`]`)
	}
	return strings.NewReader(strings.Join(lines, "\n") + "\n")
}

// readerConnect is the reader's CONNECT: the Go client, the user clickhouse, a name the rig gives
// Redpanda Connect's inputs, and the password the server redacts, whose ] the trace holds.
const readerConnect = `CONNECT {"lang":"go","user":"clickhouse","name":"rp_clickhouse_notifications","pass":"[REDACTED]"}`

// The subject judge passes the reader's connections when every subject they send is in
// natsgrant.ClickHouse, and fails naming each one that is not, published or subscribed. The rig's
// own pulls, which log in as clickhouse under another name, and every other connection are not the
// reader's, whatever they send. A trace with no reader connection is UNKNOWN, never a pass.
func TestTheSubjectJudgeReadsTheReadersConnectionsAgainstItsGrant(t *testing.T) {
	t.Parallel()
	inGrant := []string{
		readerConnect,
		"PUB $JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications _INBOX.abc.1 0",
		"PUB $JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications _INBOX.abc.2 30",
		"PUB $JS.ACK.ENVOY_NOTIFICATIONS.clickhouse-notifications.1.2.3.4.5.6 0",
		"SUB _INBOX.abc.* 1",
	}
	for _, row := range []struct {
		name string
		logs []io.Reader
		want string
	}{
		{"the reader within its grant", []io.Reader{traceOf("7", inGrant...)}, "subjects: PASS"},
		{"the reader beyond its grant", []io.Reader{traceOf("7", append(slices.Clone(inGrant),
			"PUB $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS _INBOX.abc.3 0", "SUB notifications.> 2")...)},
			"subjects: FAIL outside natsgrant.ClickHouse: PUB $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS, SUB notifications.>"},
		{"the rig's own pull as clickhouse, beyond the grant", []io.Reader{traceOf("7", inGrant...), traceOf("8",
			`CONNECT {"lang":"go","user":"clickhouse","name":"rig-pull","pass":"[REDACTED]"}`,
			"PUB $JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.other-durable _INBOX.def.1 30")}, "subjects: PASS"},
		{"no reader connection", []io.Reader{traceOf("8",
			`CONNECT {"lang":"go","user":"clickhouse","name":"rig-pull","pass":"[REDACTED]"}`,
			"PUB $JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS _INBOX.def.1 0")}, "subjects: UNKNOWN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lines, err := judgeSubjects(row.logs, "go", "rp_clickhouse_")
			if err != nil {
				t.Fatalf("judge: %v", err)
			}
			if last := lines[len(lines)-1]; !strings.HasPrefix(last, row.want) {
				t.Fatalf("the judge ends %q, want %q; all lines: %q", last, row.want, lines)
			}
		})
	}
}
