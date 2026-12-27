package storeaudit_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/siterecord"
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
)

type recordFrame = audit.Frame

// siteRecord is one line of a start's record file from the storeaudit build (internal/siterecord):
// a candidate, with its stream request's callee, store and callers outward from the callee's own
// frame, the socket it was written on and its evidence so far; a later evidence line of the candidate
// with the same ID; or its terminal line, confirmed or dropped.
type siteRecord struct {
	ID           uint64               `json:"id"`
	Event        string               `json:"event"`
	LocalAddr    string               `json:"local_addr"`
	RemoteAddr   string               `json:"remote_addr"`
	TimeUnixNano int64                `json:"time_unix_nano"`
	Package      string               `json:"package"`
	Type         string               `json:"type"`
	Method       string               `json:"method"`
	Subject      string               `json:"subject"`
	Verb         string               `json:"verb"`
	Store        string               `json:"store"`
	Frames       []recordFrame        `json:"frames"`
	Gated        bool                 `json:"gated"`
	Evidence     *siterecord.Evidence `json:"evidence"`
}

// legacyNilPanic is the event of a start that the recorder ended, since it cannot tell a legacy nil
// panic from no panic.
const legacyNilPanic = "legacy_nil_panic"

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

// resolveRecords is each candidate that a confirmed line ends, with its last evidence, and a problem
// for each line out of order, of no known event or in conflict with an earlier one: a request counts
// once, and only once the recorder saw it reach the server, since a request that a caller gave up
// before it was written reached no server. A reply can confirm a request before the evidence line of
// its publication, so every line is read first. A start that ended on a legacy nil panic has no
// record that counts.
func resolveRecords(events []siteRecord) ([]siteRecord, []string) {
	type state struct {
		record                       siteRecord
		candidate, terminal, invalid bool
	}
	states := map[uint64]*state{}
	var order []uint64
	var problems []string
	for _, event := range events {
		if event.Event == legacyNilPanic {
			return nil, []string{"the start ended on a legacy nil panic, so none of its records counts"}
		}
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
		case event.Event == "evidence":
			evidence, err := audit.MergeEvidence(s.record.Evidence, event.Evidence)
			if !s.candidate {
				err = errors.New("its candidate line is missing")
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("evidence of candidate id %d: %v", event.ID, err))
				s.invalid = true
			}
			s.record.Evidence = evidence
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

// attributors holds each root's verified attribution: a check of one hashes both of its binaries.
var attributors sync.Map

// attributor is the attribution of command's program, held to the inputs and prebuilt binaries that
// the Bazel target declares: an index or a map given in any other way is of no known build.
func attributor(t testing.TB, command string) (*audit.Attributor, error) {
	t.Helper()
	runfiles := os.Getenv("TEST_SRCDIR")
	if runfiles == "" || os.Getenv("TEST_WORKSPACE") == "" || os.Getenv("ENVOY_TEST_BINARIES") == "" {
		return nil, errors.New("production store attribution requires the Bazel audit target's declared semantic index, source map, manifest and prebuilt binaries")
	}
	root, err := audit.CommandRoot([]string{command})
	if err != nil {
		return nil, err
	}
	declared := func(path string) (string, error) {
		if path = filepath.FromSlash(path); !filepath.IsLocal(path) {
			return "", fmt.Errorf("%q is no runfile of the audit target for %s", path, root)
		}
		return filepath.Join(runfiles, path), nil
	}
	var files audit.AttributionFiles
	if files.Index, err = declared(os.Getenv("ENVOY_STOREAUDIT_INDEX")); err != nil {
		return nil, err
	}
	for _, named := range strings.Fields(os.Getenv("ENVOY_STOREAUDIT_MAPS")) {
		path, err := declared(named)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var generated storesites.GeneratedMap
		if err := json.Unmarshal(data, &generated); err != nil {
			return nil, err
		}
		if generated.Root != root {
			continue
		}
		if files.Map != "" {
			return nil, fmt.Errorf("the audit target declares two source maps for %s", root)
		}
		files.Map = path
	}
	if files.Map == "" {
		return nil, fmt.Errorf("the audit target declares no source map for %s", root)
	}
	if files.Manifest, err = declared(os.Getenv("ENVOY_STOREAUDIT_MANIFEST")); err != nil {
		return nil, err
	}
	files.Original, files.Tagged = program(t, command, untagged), program(t, command, storeaudit)
	load, _ := attributors.LoadOrStore(root, sync.OnceValues(func() (*audit.Attributor, error) {
		list, err := storesites.Load()
		if err != nil {
			return nil, err
		}
		return audit.LoadAttributor(files, moduleRoot, list, storesites.AuditSelection())
	}))
	return load.(func() (*audit.Attributor, error))()
}

// attribute is the listed sites that the requests of a run reached, and a description of each request
// that no listed site sent. files is each start's record file: a recorder's ids count within its own
// process alone. The run already reports what resolveRecords refuses, and a run of which any start
// ended on a legacy nil panic reached no site.
func attribute(t testing.TB, _ storesites.List, p storesites.Process, files [][]siteRecord) (map[storesites.SiteKey]bool, []string) {
	t.Helper()
	reached := map[storesites.SiteKey]bool{}
	if slices.ContainsFunc(files, func(lines []siteRecord) bool {
		return slices.ContainsFunc(lines, func(r siteRecord) bool { return r.Event == legacyNilPanic })
	}) {
		return reached, nil
	}
	consumer, err := attributor(t, p.Command[0])
	if err != nil {
		t.Fatalf("storeaudit attribution prerequisite: %v", err)
	}
	root, err := audit.CommandRoot(p.Command)
	if err != nil {
		t.Fatal(err)
	}
	var unlisted []string
	for i, lines := range files {
		confirmed, _ := resolveRecords(lines)
		input := make([]audit.Record, len(confirmed))
		for j, record := range confirmed {
			input[j] = audit.Record{ID: record.ID, Subject: record.Subject, Store: record.Store, Verb: storesites.Verb(record.Verb),
				Frames: record.Frames, Evidence: record.Evidence, Description: record.callPath()}
		}
		credited, missing, err := consumer.Attribute(root, input)
		if err != nil {
			t.Fatalf("storeaudit attribution of start %d: %v", i+1, err)
		}
		maps.Copy(reached, credited)
		unlisted = append(unlisted, missing...)
	}
	slices.Sort(unlisted)
	return reached, slices.Compact(unlisted)
}
