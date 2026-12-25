package storeaudit_test

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// parseIngress reads one line of a member's protocol trace at offset in its output: a client's PUB
// or HPUB of a $JS.API.STREAM. subject, with the time the member traced it, which nats-server's log
// writes in its local time to the microsecond. A line of a route, gateway or leaf link, or of a
// client the server runs itself, is no client's. A client's line it cannot read is an error, so
// that no request drops out of the audit unread.
func parseIngress(member string, offset int, line string) (streamObservation, bool, error) {
	var observation streamObservation
	prefix, operation, incoming := strings.Cut(line, " - <<- [")
	if !incoming || !strings.Contains(prefix, "[TRC]") || !strings.Contains(operation, "$JS.API.STREAM.") {
		return observation, false, nil
	}
	_, identity, _ := strings.Cut(prefix, "[TRC] ")
	switch identity {
	case "SYSTEM", "JETSTREAM", "ACCOUNT":
		return observation, false, nil
	}
	if strings.Contains(prefix, " - rid:") || strings.Contains(prefix, " - gid:") || strings.Contains(prefix, " - lid:") {
		return observation, false, nil
	}
	bad := func() (streamObservation, bool, error) {
		return streamObservation{}, false, fmt.Errorf("unparseable STREAM client ingress on %s at byte %d: %s", member, offset, line)
	}
	client, rest, hasClient := strings.Cut(identity, " - cid:")
	if !hasClient {
		return bad()
	}
	cidText, _, _ := strings.Cut(rest, " ")
	cid, err := strconv.ParseUint(cidText, 10, 64)
	if err != nil {
		return bad()
	}
	client, _, err = numericEndpoint(strings.TrimSpace(client))
	if err != nil {
		return bad()
	}
	operation, closed := strings.CutSuffix(strings.TrimSpace(operation), "]")
	if !closed {
		return bad()
	}
	fields := strings.Fields(operation)
	if len(fields) == 0 {
		return bad()
	}
	var sizes []string
	switch fields[0] {
	case "PUB":
		if len(fields) != 3 && len(fields) != 4 {
			return bad()
		}
		sizes = fields[len(fields)-1:]
	case "HPUB":
		if len(fields) != 4 && len(fields) != 5 {
			return bad()
		}
		sizes = fields[len(fields)-2:]
	default:
		return observation, false, nil
	}
	for _, size := range sizes {
		if _, err := strconv.ParseUint(size, 10, 64); err != nil {
			return bad()
		}
	}
	if len(sizes) == 2 {
		header, _ := strconv.ParseUint(sizes[0], 10, 64)
		total, _ := strconv.ParseUint(sizes[1], 10, 64)
		if header > total {
			return bad()
		}
	}
	if !strings.HasPrefix(fields[1], "$JS.API.STREAM.") {
		return observation, false, nil
	}
	head, _, _ := strings.Cut(prefix, " [TRC] ")
	_, stamp, stamped := strings.Cut(head, "] ")
	at, err := time.ParseInLocation(traceTime, stamp, time.Local)
	if !stamped || err != nil {
		return bad()
	}
	return streamObservation{member: member, client: client, cid: cid, subject: fields[1], source: fmt.Sprintf("%s:%d", member, offset), at: at}, true, nil
}

const traceTime = "2006/01/02 15:04:05.000000"

// memberPorts names each member by its client port, the remote port of a recorded socket.
func (c *cluster) memberPorts(t testing.TB) map[string]string {
	t.Helper()
	members := map[string]string{}
	for i, raw := range c.URLs {
		server, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		members[server.Port()] = fmt.Sprintf("n%d", i+1)
	}
	return members
}

// streamIngress is each $JS.API.STREAM. request the members traced from a client of the run's
// process since marks, each tied by its member and connection id to its account in /connz, and a
// problem for each line it cannot read or tie: the rig's own connections (rigConnection) are left
// out by who they are, never by what they ask.
func (c *cluster) streamIngress(t testing.TB, marks []int, acc *runAccount) ([]streamObservation, []string) {
	t.Helper()
	type connectionKey struct {
		member string
		cid    uint64
	}
	connections := map[connectionKey]connection{}
	for _, conn := range c.connections(t, time.Time{}) {
		connections[connectionKey{conn.Server, conn.CID}] = conn
	}
	var observations []streamObservation
	var problems []string
	for i, member := range c.Members {
		name := fmt.Sprintf("n%d", i+1)
		out := member.Output.String()
		if marks[i] > len(out) {
			problems = append(problems, fmt.Sprintf("%s lost its client ingress log after byte %d", name, marks[i]))
			continue
		}
		offset := marks[i]
		for line := range strings.SplitAfterSeq(out[marks[i]:], "\n") {
			observation, ok, err := parseIngress(name, offset, strings.TrimSpace(line))
			offset += len(line)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			if !ok {
				continue
			}
			conn, known := connections[connectionKey{name, observation.cid}]
			if known && rigConnection(conn, acc) {
				continue
			}
			if !known {
				problems = append(problems, fmt.Sprintf("%s from %s client %s cid %d at %s has no account identity", observation.subject, name, observation.client, observation.cid, observation.source))
				continue
			}
			observations = append(observations, observation)
		}
	}
	return observations, problems
}

// rigConnection says conn is not the run's process's: another account's, or its account's public
// user's or admin's.
func rigConnection(conn connection, acc *runAccount) bool {
	return conn.Account != acc.name || conn.User == acc.public || conn.Name == adminName(acc)
}
