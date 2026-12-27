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

const legacyNilPanic = "legacy_nil_panic"

func readRecords(t testing.TB, path string) []siteRecord {
	t.Helper()
	return parseRecords(t, path, recordFile(t, path))
}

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

func terminal(event string) bool {
	return event == "confirmed" || event == "dropped"
}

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

func describeCandidates(candidates []siteRecord) string {
	var named []string
	for _, r := range candidates {
		named = append(named, fmt.Sprintf("%s (%s) on %s to %s", r.Store, r.Subject, r.LocalAddr, r.RemoteAddr))
	}
	return strings.Join(named, "; ")
}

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
			s.record.LocalAddr, s.record.RemoteAddr = event.LocalAddr, event.RemoteAddr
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

type streamObservation struct {
	member, client, subject, source string
	cid                             uint64
	at                              time.Time
}

type requestSource struct {
	member, client, subject string
}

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
	for source, count := range credits {
		for range count {
			missing = append(missing, fmt.Sprintf("confirmed request %s from %s client %s has no distinct server observation", source.subject, source.member, source.client))
		}
	}
	slices.Sort(missing)
	return missing
}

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

func recordsOn(records []siteRecord, store string) string {
	var paths []string
	for _, r := range records {
		if line := r.callPath(); r.Store == store && !slices.Contains(paths, line) {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, "\n")
}

func (r siteRecord) callPath() string {
	path := []string{r.Package + "." + r.Type + "." + r.Method + r.Subject + " on " + r.Store}
	for _, frame := range r.Frames {
		path = append(path, frame.Function)
	}
	return strings.Join(path, " <- ")
}

const modulePath = "github.com/sjawhar/envoy"

var attributors sync.Map

func attributionFiles(t testing.TB, command string) (string, audit.AttributionFiles, error) {
	t.Helper()
	runfiles := os.Getenv("TEST_SRCDIR")
	if runfiles == "" || os.Getenv("TEST_WORKSPACE") == "" || os.Getenv("ENVOY_TEST_BINARIES") == "" {
		return "", audit.AttributionFiles{}, errors.New("production store attribution requires the Bazel audit target's declared semantic index, source map, manifest and prebuilt binaries")
	}
	root, err := audit.CommandRoot([]string{command})
	if err != nil {
		return "", audit.AttributionFiles{}, err
	}
	declared := func(path string) (string, error) {
		if path = filepath.FromSlash(path); !filepath.IsLocal(path) {
			return "", fmt.Errorf("%q is no runfile of the audit target for %s", path, root)
		}
		return filepath.Join(runfiles, path), nil
	}
	var files audit.AttributionFiles
	if files.Index, err = declared(os.Getenv("ENVOY_STOREAUDIT_INDEX")); err != nil {
		return "", audit.AttributionFiles{}, err
	}
	for _, named := range strings.Fields(os.Getenv("ENVOY_STOREAUDIT_MAPS")) {
		path, err := declared(named)
		if err != nil {
			return "", audit.AttributionFiles{}, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", audit.AttributionFiles{}, err
		}
		var generated storesites.GeneratedMap
		if err := json.Unmarshal(data, &generated); err != nil {
			return "", audit.AttributionFiles{}, err
		}
		if generated.Root != root {
			continue
		}
		if files.Map != "" {
			return "", audit.AttributionFiles{}, fmt.Errorf("the audit target declares two source maps for %s", root)
		}
		files.Map = path
	}
	if files.Map == "" {
		return "", audit.AttributionFiles{}, fmt.Errorf("the audit target declares no source map for %s", root)
	}
	if files.Manifest, err = declared(os.Getenv("ENVOY_STOREAUDIT_MANIFEST")); err != nil {
		return "", audit.AttributionFiles{}, err
	}
	files.Original, files.Tagged = program(t, command, untagged), program(t, command, storeaudit)
	return root, files, nil
}

func attributor(t testing.TB, command string) (*audit.Attributor, error) {
	t.Helper()
	root, files, err := attributionFiles(t, command)
	if err != nil {
		return nil, err
	}
	load, _ := attributors.LoadOrStore(root, sync.OnceValues(func() (*audit.Attributor, error) {
		list, err := storesites.Load()
		if err != nil {
			return nil, err
		}
		return audit.LoadAttributor(files, moduleRoot, list, storesites.AuditSelection())
	}))
	return load.(func() (*audit.Attributor, error))()
}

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
