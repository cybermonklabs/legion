package storeaudit_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/storesites"
)

type recordFrame struct {
	Function string `json:"function"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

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

// closureSuffix is what the compiler adds to the name of a function literal, a method value or a
// go statement's wrapper inside a declared function.
var closureSuffix = regexp.MustCompile(`(\.func\d+|\.gowrap\d+|-fm|\.\d+)+$`)

// frameFunction is a runtime frame's package and the declared function that holds it, as the
// register keys a site: "(*Type).Name", "Type.Name" or "Name", with type arguments left out. A
// frame of package main is the program's: cmd/listener or cmd/dispatch.
func frameFunction(function, mainPackage string) (pkg, fn string) {
	function = strings.ReplaceAll(function, "[...]", "")
	slash := strings.LastIndexByte(function, '/')
	dot := strings.IndexByte(function[slash+1:], '.')
	if dot < 0 {
		return "", ""
	}
	pkg, fn = function[:slash+1+dot], function[slash+1+dot+1:]
	if pkg == "main" {
		pkg = mainPackage
	}
	return pkg, closureSuffix.ReplaceAllString(fn, "")
}

// calleeName is the name a call's selector or identifier carries for a register call: the last
// name of its full name.
func calleeName(call string) string {
	call = strings.TrimSuffix(call, ")")
	return call[strings.LastIndexByte(call, '.')+1:]
}

// frameCall is the function of a frame, as frameFunction gives it, written as the register writes a
// call of it: "(*<pkg>.Type).Name", "(<pkg>.Type).Name" or "<pkg>.Name".
func frameCall(pkg, fn string) string {
	typ, name, method := strings.Cut(fn, ".")
	if !method {
		return pkg + "." + fn
	}
	if pointer, ok := strings.CutPrefix(typ, "(*"); ok {
		return "(*" + pkg + "." + strings.TrimSuffix(pointer, ")") + ")." + name
	}
	return "(" + pkg + "." + typ + ")." + name
}

// attribute finds each record's sites in the register: each frame, outward from the callee, whose
// package and function hold a site of the record's store whose callee the frame's line calls,
// with the ordinal of that call among the function's calls of that callee, read from the
// function's syntax alone; else whose callee the line passes as a method value, which a helper
// then calls; else, where the line calls it through a function value, whose callee is the next
// frame inward. A request reaches each such site on its stack: the register lists a call that
// leads to a request in the function that makes it, at each level. It answers each site found, and
// the call path of each record none of whose frames holds a listed site, once each: a request from
// a path the register does not list.
func attribute(t testing.TB, list storesites.List, p storesites.Process, records []siteRecord) (map[storesites.SiteKey]bool, []string) {
	t.Helper()
	mainPackage := modulePath + "/cmd/listener"
	if p.Command[0] == "envoy-dispatch" {
		mainPackage = modulePath + "/cmd/dispatch"
	}
	sources := &syntax{files: map[string]*ast.File{}, fset: token.NewFileSet()}
	reached := map[storesites.SiteKey]bool{}
	var unlisted []string
	for _, r := range records {
		listed := false
		for k, frame := range r.Frames {
			pkg, fn := frameFunction(frame.Function, mainPackage)
			var candidates []storesites.Site
			for _, site := range list.Sites {
				if site.Package == pkg && site.Function == fn && site.Store == r.Store {
					candidates = append(candidates, site)
				}
			}
			if len(candidates) == 0 {
				continue
			}
			ordinals, values := sources.callsAt(pkg, frame.File, frame.Line)
			var found *storesites.Site
			for i, site := range candidates {
				if ordinal, calls := ordinals[calleeName(site.Call)]; calls && site.Ordinal == ordinal {
					found = &candidates[i]
					break
				}
			}
			if found == nil {
				for i, site := range candidates {
					if _, calls := ordinals[calleeName(site.Call)]; calls {
						found = &candidates[i]
						break
					}
				}
			}
			if found == nil {
				for i, site := range candidates {
					if values[calleeName(site.Call)] {
						found = &candidates[i]
						break
					}
				}
			}
			if found == nil && k > 0 {
				callee := frameCall(frameFunction(r.Frames[k-1].Function, mainPackage))
				for i, site := range candidates {
					if site.Call == callee {
						found = &candidates[i]
						break
					}
				}
			}
			if found != nil {
				reached[found.SiteKey] = true
				listed = true
			}
		}
		if path := r.callPath(); !listed && !slices.Contains(unlisted, path) {
			unlisted = append(unlisted, path)
		}
	}
	return reached, unlisted
}

// syntax reads the module's sources for attribute.
type syntax struct {
	fset  *token.FileSet
	files map[string]*ast.File
}

// callsAt answers, for each name of a call on line of the file of package pkg named by path, the
// ordinal of the first call of that name on the line among the calls of that name in the declared
// function that holds the line, in source order; and each name a selector on the line takes, such
// as a method passed as a value, which a helper then calls.
func (s *syntax) callsAt(pkg, path string, line int) (map[string]int, map[string]bool) {
	rel, ok := strings.CutPrefix(pkg, modulePath+"/")
	if !ok {
		return nil, nil
	}
	file := filepath.Join(moduleRoot, filepath.FromSlash(rel), filepath.Base(path))
	parsed, ok := s.files[file]
	if !ok {
		parsed, _ = parser.ParseFile(s.fset, file, nil, parser.SkipObjectResolution)
		s.files[file] = parsed
	}
	if parsed == nil {
		return nil, nil
	}
	var holder *ast.FuncDecl
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil &&
			s.fset.Position(fn.Pos()).Line <= line && line <= s.fset.Position(fn.End()).Line {
			holder = fn
		}
	}
	if holder == nil {
		return nil, nil
	}
	seen := map[string]int{}
	aliases := map[string]string{}
	ordinals := map[string]int{}
	values := map[string]bool{}
	ast.Inspect(holder.Body, func(n ast.Node) bool {
		if assignment, ok := n.(*ast.AssignStmt); ok && len(assignment.Lhs) == len(assignment.Rhs) {
			for i, value := range assignment.Rhs {
				id, named := assignment.Lhs[i].(*ast.Ident)
				if !named {
					continue
				}
				delete(aliases, id.Name)
				switch value := value.(type) {
				case *ast.SelectorExpr:
					aliases[id.Name] = value.Sel.Name
				case *ast.Ident:
					if target := aliases[value.Name]; target != "" {
						aliases[id.Name] = target
					}
				}
			}
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && s.fset.Position(sel.Sel.Pos()).Line == line {
			values[sel.Sel.Name] = true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		case *ast.Ident:
			name = fun.Name
			if target := aliases[name]; target != "" {
				name = target
			}
		case *ast.IndexExpr:
			if sel, ok := fun.X.(*ast.SelectorExpr); ok {
				name = sel.Sel.Name
			} else if id, ok := fun.X.(*ast.Ident); ok {
				name = id.Name
			}
		}
		if name == "" {
			return true
		}
		if s.fset.Position(call.Pos()).Line <= line && line <= s.fset.Position(call.End()).Line {
			if _, first := ordinals[name]; !first {
				ordinals[name] = seen[name]
			}
		}
		seen[name]++
		return true
	})
	return ordinals, values
}
