package storeaudit_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
)

type recordFrame = audit.Frame

// siteRecord is one line of a start's record file from the storeaudit build (internal/siterecord):
// a candidate, with its stream request's callee, store and callers outward from the callee's own
// frame and the socket it was written on, or a terminal line, confirmed or dropped, of the candidate
// with the same ID.
type siteRecord struct {
	ID           uint64        `json:"id"`
	Event        string        `json:"event"`
	LocalAddr    string        `json:"local_addr"`
	RemoteAddr   string        `json:"remote_addr"`
	TimeUnixNano int64         `json:"time_unix_nano"`
	Package      string        `json:"package"`
	Type         string        `json:"type"`
	Method       string        `json:"method"`
	Subject      string        `json:"subject"`
	Verb         string        `json:"verb"`
	Store        string        `json:"store"`
	Frames       []recordFrame `json:"frames"`
	Gated        bool          `json:"gated"`
}

// readRecords is each line of path; a start that sent no stream request leaves no file.
func readRecords(t testing.TB, path string) []siteRecord {
	t.Helper()
	return parseRecords(t, path, recordFile(t, path))
}

// recordFile is the record file at path, nil where there is none.
func recordFile(t testing.TB, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// parseRecords is each line of data, lines of the record file at path.
func parseRecords(t testing.TB, path string, data []byte) []siteRecord {
	t.Helper()
	var records []siteRecord
	for line := range bytes.Lines(data) {
		var r siteRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("read a record of %s: %v: %s", path, err, line)
		}
		records = append(records, r)
	}
	return records
}

// terminal is whether event, a record's, ends its candidate.
func terminal(event string) bool {
	return event == "confirmed" || event == "dropped"
}

// openCandidates is each candidate of the record file at path that no terminal line ends yet, in
// order. A last line the recorder is still writing is left for the next read.
func openCandidates(t testing.TB, path string) []siteRecord {
	t.Helper()
	data := recordFile(t, path)
	open := map[uint64]siteRecord{}
	var order []uint64
	for _, r := range parseRecords(t, path, data[:bytes.LastIndexByte(data, '\n')+1]) {
		switch {
		case r.Event == "candidate":
			open[r.ID] = r
			order = append(order, r.ID)
		case terminal(r.Event):
			delete(open, r.ID)
		}
	}
	var still []siteRecord
	for _, id := range order {
		if r, ok := open[id]; ok {
			still = append(still, r)
		}
	}
	return still
}

// describeCandidates names each candidate by its store, subject and connection, for a failure.
func describeCandidates(candidates []siteRecord) string {
	var named []string
	for _, r := range candidates {
		named = append(named, fmt.Sprintf("%s (%s) on %s to %s", r.Store, r.Subject, r.LocalAddr, r.RemoteAddr))
	}
	return strings.Join(named, "; ")
}

// resolveRecords is each candidate that a confirmed line ends, with a problem for each line out of
// order or of no known event: a request counts once, and only once the recorder saw it reach the
// server, since a request that a caller gave up before it was written reached no server.
func resolveRecords(events []siteRecord) ([]siteRecord, []string) {
	type state struct {
		record                       siteRecord
		candidate, terminal, invalid bool
	}
	states := map[uint64]*state{}
	var order []uint64
	var problems []string
	for _, event := range events {
		if event.ID == 0 {
			problems = append(problems, "a recorder event has no request id")
			continue
		}
		s := states[event.ID]
		if s == nil {
			s = &state{}
			states[event.ID] = s
			order = append(order, event.ID)
		}
		switch {
		case event.Event == "candidate":
			if s.candidate || s.terminal {
				problems = append(problems, fmt.Sprintf("duplicate or out-of-order candidate id %d", event.ID))
				s.invalid = true
			}
			s.record, s.candidate = event, true
		case terminal(event.Event):
			if !s.candidate || s.terminal {
				problems = append(problems, fmt.Sprintf("duplicate or orphan terminal %s for candidate id %d", event.Event, event.ID))
				s.invalid = true
			}
			s.terminal = true
			s.record.Event = event.Event
		default:
			problems = append(problems, fmt.Sprintf("unknown recorder event %q for candidate id %d", event.Event, event.ID))
			s.invalid = true
		}
	}
	var confirmed []siteRecord
	for _, id := range order {
		s := states[id]
		if s.candidate && !s.invalid && s.record.Event == "confirmed" {
			confirmed = append(confirmed, s.record)
		}
	}
	return confirmed, problems
}

// streamObservation is one client PUB or HPUB of a $JS.API.STREAM. subject in a member's protocol
// trace: the member, the client's endpoint and connection id, source, the member and byte offset
// of the line, which no other observation has, and at, when the member traced it.
type streamObservation struct {
	member, client, subject, source string
	cid                             uint64
	at                              time.Time
}

type requestSource struct {
	member, client, subject string
}

// numericEndpoint is address in one form of its IP and its port, and the port, so that the
// endpoint a server traces for a client and the one the client's socket gives compare equal.
func numericEndpoint(address string) (string, string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", "", err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "", "", err
	}
	if _, err := netip.ParseAddrPort(net.JoinHostPort(ip.String(), port)); err != nil {
		return "", "", err
	}
	return net.JoinHostPort(ip.Unmap().String(), port), port, nil
}

// unrecorded is each store request the servers showed that no confirmed record answers for. A
// record answers for one request of its own subject, from its socket's local endpoint to the member
// its remote endpoint names, so a request from a path no hook recorded finds no record left for its
// connection and subject, even beside a listed site that asks the same. Each such request's line
// names the candidates of its subject and connection in files, each start's record file
// (candidatesFor).
func unrecorded(sent []streamObservation, records []siteRecord, files [][]siteRecord, members map[string]string) []string {
	var missing []string
	credits := map[requestSource]int{}
	for _, record := range records {
		request, known := streamRequest(record.Subject)
		client, _, localErr := numericEndpoint(record.LocalAddr)
		_, port, remoteErr := numericEndpoint(record.RemoteAddr)
		member, memberKnown := members[port]
		if !known || request.store != record.Store || string(request.verb) != record.Verb || localErr != nil || remoteErr != nil || !memberKnown {
			missing = append(missing, fmt.Sprintf("confirmed candidate %d has an unclassifiable request or source: %q on %q, local %q remote %q", record.ID, record.Subject, record.Store, record.LocalAddr, record.RemoteAddr))
			continue
		}
		credits[requestSource{member, client, record.Subject}]++
	}
	seen := map[string]bool{}
	for _, observation := range sent {
		if observation.source == "" || seen[observation.source] {
			missing = append(missing, fmt.Sprintf("duplicate or unidentified server observation %q of %s", observation.source, observation.subject))
			continue
		}
		seen[observation.source] = true
		request, known := streamRequest(observation.subject)
		client, _, err := numericEndpoint(observation.client)
		if !known || err != nil || observation.member == "" {
			missing = append(missing, fmt.Sprintf("unclassifiable STREAM observation %q from %s client %s at %s", observation.subject, observation.member, observation.client, observation.source))
			continue
		}
		source := requestSource{observation.member, client, observation.subject}
		if credits[source] == 0 {
			missing = append(missing, fmt.Sprintf("the server saw %s (%s) from %s client %s at %s without a confirmed exact candidate; the record files' candidates of it on that connection: %s",
				request, observation.subject, observation.member, client, observation.source, candidatesFor(files, client, observation.subject)))
			continue
		}
		credits[source]--
	}
	slices.Sort(missing)
	return missing
}

// candidatesFor names each candidate of subject on the connection whose local endpoint is client in
// files, each start's record file, with when it opened, whether it waited at the recorder's gate and
// its terminal line, or "none" where there is none.
func candidatesFor(files [][]siteRecord, client, subject string) string {
	var named []string
	for i, lines := range files {
		ends := map[uint64]string{}
		for _, r := range lines {
			if terminal(r.Event) && ends[r.ID] == "" {
				ends[r.ID] = r.Event
			}
		}
		for _, r := range lines {
			local, _, err := numericEndpoint(r.LocalAddr)
			if r.Event != "candidate" || r.Subject != subject || err != nil || local != client {
				continue
			}
			end := cmp.Or(ends[r.ID], "no terminal line")
			named = append(named, fmt.Sprintf("start %d candidate %d opened at %s, gated %t: %s",
				i+1, r.ID, time.Unix(0, r.TimeUnixNano).UTC().Format(time.RFC3339Nano), r.Gated, end))
		}
	}
	if len(named) == 0 {
		return "none"
	}
	return strings.Join(named, "; ")
}

// recordsOn is each distinct call path of records on store, one a line, for a failure that names a
// site no record reached.
func recordsOn(records []siteRecord, store string) string {
	var paths []string
	for _, r := range records {
		if line := r.callPath(); r.Store == store && !slices.Contains(paths, line) {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, "\n")
}

// callPath is r's call on its store, then its frames' functions outward.
func (r siteRecord) callPath() string {
	path := []string{r.Package + "." + r.Type + "." + r.Method + r.Subject + " on " + r.Store}
	for _, frame := range r.Frames {
		path = append(path, frame.Function)
	}
	return strings.Join(path, " <- ")
}

const modulePath = "github.com/sjawhar/envoy"

var attributionIndex = sync.OnceValues(func() (*audit.Attributor, error) {
	root := os.Getenv("TEST_SRCDIR")
	workspace := os.Getenv("TEST_WORKSPACE")
	path := filepath.FromSlash(os.Getenv("ENVOY_STOREAUDIT_INDEX"))
	if root == "" || workspace == "" || os.Getenv("ENVOY_TEST_BINARIES") == "" || !filepath.IsLocal(path) {
		return nil, fmt.Errorf("production store attribution requires the Bazel audit target's declared semantic index and prebuilt binaries")
	}
	path = filepath.Join(root, path)
	list, err := storesites.Load()
	if err != nil {
		return nil, err
	}
	return audit.LoadAttributor(path, moduleRoot, list, storesites.AuditSelection())
})

func attribute(t testing.TB, _ storesites.List, p storesites.Process, records []siteRecord) (map[storesites.SiteKey]bool, []string) {
	t.Helper()
	consumer, err := attributionIndex()
	if err != nil {
		t.Fatalf("storeaudit semantic index prerequisite: %v", err)
	}
	mainPackage := modulePath + "/cmd/listener"
	if p.Command[0] == "envoy-dispatch" {
		mainPackage = modulePath + "/cmd/dispatch"
	}
	input := make([]audit.Record, len(records))
	for i, record := range records {
		input[i] = audit.Record{Store: record.Store, Verb: storesites.Verb(record.Verb), Frames: record.Frames, Description: record.callPath()}
	}
	reached, unlisted, err := consumer.Attribute(mainPackage, input)
	if err != nil {
		t.Fatalf("storeaudit semantic index attribution: %v", err)
	}
	return reached, unlisted
}
