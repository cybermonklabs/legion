package storeaudit_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func tracedRequest(line string) (cid uint64, subject string, err error) {
	prefix, received, incoming := strings.Cut(line, " - <<- [")
	_, client, traced := strings.Cut(prefix, "[TRC] ")
	if !incoming || !traced || !strings.Contains(received, "$JS.API.STREAM.") || client == "SYSTEM" || client == "JETSTREAM" || client == "ACCOUNT" {
		return 0, "", nil
	}
	for _, peer := range []string{" - rid:", " - gid:", " - lid:"} {
		if strings.Contains(client, peer) {
			return 0, "", nil
		}
	}
	command, closed := strings.CutSuffix(strings.TrimSpace(received), "]")
	fields := strings.Fields(command)
	_, id, identified := strings.Cut(client, " - cid:")
	id, _, _ = strings.Cut(id, " ")
	cid, err = strconv.ParseUint(id, 10, 64)
	switch {
	case !closed || !identified || err != nil || len(fields) < 2:
		return 0, "", fmt.Errorf("unparseable client request: %s", line)
	case fields[0] != "PUB" && fields[0] != "HPUB" || !strings.HasPrefix(fields[1], "$JS.API.STREAM."):
		return 0, "", nil
	}
	return cid, fields[1], nil
}

func attribute(line, key string) (string, bool) {
	if strings.HasPrefix(line, "{") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			return "", false
		}
		value, ok := entry[key].(string)
		return value, ok
	}
	_, value, found := strings.Cut(" "+line, " "+key+"=")
	if !found {
		return "", false
	}
	if quoted, err := strconv.QuotedPrefix(value); err == nil {
		value, err = strconv.Unquote(quoted)
		return value, err == nil
	}
	value, _, _ = strings.Cut(strings.TrimSpace(value), " ")
	return value, true
}

func readOutput(out string, served int, passes []pass) ([]naming, map[string]int) {
	named, logged := map[string]naming{}, map[string]int{}
	offset := 0
	for line := range strings.Lines(out) {
		for _, store := range missingStores(line) {
			n := named[store]
			n.Store, n.Lines = store, n.Lines+1
			if offset >= served {
				n.AfterServing++
			}
			named[store] = n
		}
		offset += len(line)
		message, _ := attribute(strings.TrimSpace(line), "msg")
		for _, pass := range passes {
			if message != "" && (message == pass.done || message == pass.failed) {
				logged[message]++
			}
		}
	}
	stores := make([]naming, 0, len(named))
	for _, store := range slices.Sorted(maps.Keys(named)) {
		stores = append(stores, named[store])
	}
	return stores, logged
}

func notFoundLines(out string) []string {
	var lines []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, "bucket not found") || strings.Contains(line, "stream not found") {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func unreconnected(dropped []string, output string) []string {
	const message = "envoy nats reconnected"
	logged := map[string]int{}
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, message) {
			continue
		}
		if name, ok := attribute(line, "name"); ok {
			logged[name]++
		}
	}
	var missing []string
	for _, name := range dropped {
		if logged[name] == 0 {
			missing = append(missing, name)
			continue
		}
		logged[name]--
	}
	return missing
}

func (r *report) record(source, subject, evidence string) {
	op, known := streamOperation(subject)
	switch {
	case !strings.HasPrefix(subject, "$JS.API.STREAM."):
	case !known:
		r.Problems = append(r.Problems, fmt.Sprintf("the %s holds a request that the rig cannot read: %s (%s)", source, subject, evidence))
	default:
		if !slices.Contains(r.Requests, op) {
			r.Requests = append(r.Requests, op)
		}
		if op.writes() {
			r.Writes = append(r.Writes, write{Source: source, Operation: op, Evidence: evidence})
		}
	}
}

func (c *cluster) readRecords(t testing.TB, r *report, l *listening, marks []int, began time.Time) {
	t.Helper()
	c.readConnections(t, r, began)
	c.readTrace(t, r, marks)
	for _, msg := range received(l.events) {
		var event struct {
			Time    time.Time `json:"timestamp"`
			Subject string    `json:"subject"`
			Server  string    `json:"server"`
			Client  struct {
				Name string `json:"name"`
				User string `json:"user"`
			} `json:"client"`
		}
		if err := json.Unmarshal(msg.Data, &event); err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("unreadable audit event: %v: %s", err, msg.Data))
			continue
		}
		if event.Client.User != c.admin.public && !event.Time.Before(l.since) {
			r.record(sourceAuditEvents, event.Subject, fmt.Sprintf("by %q on %s", event.Client.Name, event.Server))
		}
	}
	for _, msg := range received(l.requests) {
		if !strings.HasPrefix(msg.Reply, targetInbox+".") {
			r.record(sourceSubscriber, msg.Subject, "reply "+msg.Reply)
		}
	}
	for _, line := range c.violations(marks) {
		_, quoted, _ := strings.Cut(line, "Subject ")
		subject, err := strconv.Unquote(strings.TrimSpace(quoted))
		if err != nil {
			if strings.Contains(line, "$JS.API.STREAM.") {
				r.Problems = append(r.Problems, "unparseable publish violation: "+line)
			}
			continue
		}
		r.record(sourceViolations, subject, line)
	}
	slices.SortFunc(r.Requests, func(a, b operation) int { return strings.Compare(a.String(), b.String()) })
	r.count()
}

func (c *cluster) readConnections(t testing.TB, r *report, began time.Time) {
	t.Helper()
	var opened []time.Time
	for _, conn := range c.connections(t) {
		ours := conn.User == c.admin.public
		process := conn.User == r.user
		switch {
		case conn.Start.Before(began) || !process && conn.Account != runAccount:
		case process && conn.Account != runAccount:
			r.Problems = append(r.Problems, fmt.Sprintf("the process's connection %d on %s is in %s", conn.CID, conn.member, conn.Account))
		case process:
			opened = append(opened, conn.Start)
		case !ours:
			r.Problems = append(r.Problems, fmt.Sprintf("connection %d on %s (%q, user %s) is neither the process's nor the rig's", conn.CID, conn.member, conn.Name, conn.User))
		}
	}
	for i, start := range r.Starts {
		if !slices.ContainsFunc(opened, func(at time.Time) bool {
			return !at.Before(start.Began) && (i+1 == len(r.Starts) || at.Before(r.Starts[i+1].Began))
		}) {
			r.Problems = append(r.Problems, fmt.Sprintf("the servers hold no connection of the process's start %d", i+1))
		}
	}
}

func (c *cluster) readTrace(t testing.TB, r *report, marks []int) {
	t.Helper()
	type client struct {
		member string
		cid    uint64
	}
	users := map[client]connection{}
	for _, conn := range c.connections(t) {
		users[client{conn.member, conn.CID}] = conn
	}
	for i, out := range c.outputSince(marks) {
		member := fmt.Sprintf("n%d", i+1)
		for line := range strings.Lines(out) {
			cid, subject, err := tracedRequest(strings.TrimSpace(line))
			if err == nil && subject == "" {
				continue
			}
			conn, known := users[client{member, cid}]
			if err == nil && !known {
				err = errors.New("the server knows no connection of the client")
			}
			switch {
			case err != nil:
				r.Problems = append(r.Problems, fmt.Sprintf("the request trace of %s: %v: %s", member, err, strings.TrimSpace(line)))
			case conn.Account == runAccount && conn.User != c.admin.public:
				r.record(sourceTrace, subject, fmt.Sprintf("%s client %d %q", member, cid, conn.Name))
			}
		}
	}
}
