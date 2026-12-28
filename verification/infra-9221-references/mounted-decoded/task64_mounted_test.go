package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	mountedReader        = "mounted-reader@example.invalid"
	mountedReaderToken   = "synthetic-task64-reader"
	mountedOwnerToken    = "synthetic-task64-owner"
	mountedRawRoute      = "/api/v1/references"
	mountedKinds         = "child_of,blocked_by,part_of,followed_by,affects,depends_on,has_kind,triggered_by,constrained_by,prevented_by"
	mountedTitle         = "Mounted bounded backlink target"
	mountedQuestion      = "Does the bounded reader retain this question?"
	mountedMention       = "Mounted backlink from text"
	mountedOutgoingTitle = "Mounted separate outgoing parent"
)

type mountedRelation struct {
	Key, Kind, Title string
}

type mountedWireRead struct {
	Case      string     `json:"case"`
	Command   string     `json:"command"`
	Path      string     `json:"path"`
	Query     url.Values `json:"query"`
	Person    string     `json:"person"`
	Status    int        `json:"status"`
	Snapshots int        `json:"request_role_snapshots"`
	Injected  bool       `json:"injected"`
	Body      string     `json:"body"`
}

type mountedTask64 struct {
	rig                         *privateProjectRig
	server                      *httptest.Server
	target, outgoing, mentionID string
	visible                     []mountedRelation
	denied                      mountedRelation
	armed, granted              atomic.Bool
	mu                          sync.Mutex
	reads                       []mountedWireRead
	caseName, command           string
	wire                        *json.Encoder
}

func newMountedTask64(t *testing.T) *mountedTask64 {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("mounted acceptance requires the isolated PostgreSQL sidecar")
	}
	f := &mountedTask64{rig: newPrivateProjectRig(t, testServerOptions{})}
	requestPool := f.rig.served.deps.Store.Pool
	if !requestPool.IsRequest() || requestPool == f.rig.database.Pool || f.rig.database.Pool.IsRequest() {
		t.Fatal("mount must serve through the request role and seed through a separate store")
	}
	f.outgoing = f.rig.issue(t, brokerTestProject, mountedOutgoingTitle, nil)
	f.target = f.rig.issue(t, brokerTestProject, mountedTitle, map[string]any{"parent": f.outgoing})
	f.rig.makePrivate(t)
	for i := 1; i <= 12; i++ {
		kind := "child_of"
		fields := map[string]any{"parent": f.target}
		if i%2 == 0 {
			kind = "blocked_by"
			fields = map[string]any{"blocked_by": []string{f.target}}
		}
		title := fmt.Sprintf("Mounted permitted source %02d", i)
		f.visible = append(f.visible, mountedRelation{f.rig.issue(t, brokerTestProject, title, fields), kind, title})
		if i == 11 {
			const privateTitle = "Mounted denied linked source marker"
			f.denied = mountedRelation{f.rig.issue(t, privateTestProject, privateTitle, map[string]any{"parent": f.target}), "child_of", privateTitle}
		}
	}
	slices.Reverse(f.visible)
	createIssueAsk(t, f.rig.handler, f.target, mountedQuestion)
	textSource := f.rig.issue(t, brokerTestProject, "Mounted text source", nil)
	comment := f.rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+textSource+"/comments", map[string]any{
		"body": mountedMention + ": dispatch://" + f.target,
	})
	requireTaken(t, "seed an excluded text reference", comment, http.StatusCreated)
	f.mentionID = decodeBody[model.Comment](t, comment).ID
	if f.mentionID == "" {
		t.Fatal("comment creation did not identify the text reference")
	}
	seedExec(t, f.rig.database, "seed full mounted reader", `insert into people (email, member_kind) values ($1, 'full')`, mountedReader)
	wire, err := os.OpenFile(filepath.Join(os.Getenv("RT_ARTIFACTS"), "mounted-http.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.wire = json.NewEncoder(wire)
	t.Cleanup(func() { _ = wire.Close() })
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) }))
	t.Cleanup(f.server.Close)
	return f
}

func (f *mountedTask64) scopedRoute() string { return "/api/v1/issues/" + f.target + "/references" }
func (f *mountedTask64) targetRef() string   { return "dispatch://" + f.target }

func (f *mountedTask64) rawQuery(direction, kinds string) url.Values {
	query := url.Values{direction: {f.targetRef()}}
	if kinds != "" {
		query.Set("kind", kinds)
	}
	return query
}

func (f *mountedTask64) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	// The archived host fixture's bearer-to-person adapter is shared by the control, fault and treatment reads.
	var person string
	switch r.Header.Get("Authorization") {
	case "Bearer " + mountedReaderToken:
		person = mountedReader
	case "Bearer " + mountedOwnerToken:
		person = brokerTestPerson
	default:
		http.Error(w, "unknown fixture credential", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "fixture accepts reads only", http.StatusMethodNotAllowed)
		return
	}
	r.Header.Del("Authorization")
	r = withPerson(r, person)
	path, query := r.URL.Path, r.URL.Query()
	if path != f.scopedRoute() && path != mountedRawRoute && path != "/api/v2/references" && path != "/api/v1/issues/"+f.denied.Key {
		f.rig.handler.ServeHTTP(w, r)
		return
	}
	entry := mountedWireRead{Path: path, Query: query, Person: person}
	capture := httptest.NewRecorder()
	if person == mountedReader && path == f.scopedRoute() && slices.Equal(query["graph"], []string{"true"}) && f.armed.CompareAndSwap(true, false) {
		entry.Injected = true
		capture.Header().Set("Content-Type", "application/json")
		capture.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(capture, `{"error":"The references read reached its time limit.","code":"REFERENCES_TIMEOUT"}`)
	} else {
		if path == f.scopedRoute() || path == mountedRawRoute {
			private := person == brokerTestPerson || f.granted.Load()
			r = r.WithContext(store.WithRequestViewerObserverForTest(r.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
				sql := strings.ToLower(strings.Join(strings.Fields(state.SQL), " "))
				if !strings.HasPrefix(sql, "begin ") || !strings.Contains(sql, "repeatable read") || !strings.Contains(sql, "read only") {
					return
				}
				entry.Snapshots++
				viewer := state.Viewer
				if state.Role != store.RequestRole || viewer.Person != person || !slices.Contains(viewer.Sees, brokerTestProject) || slices.Contains(viewer.Sees, privateTestProject) != private {
					t.Errorf("%s mounted viewer: role=%q person=%q projects=%v, want %q person=%q private=%t", path, state.Role, viewer.Person, viewer.Sees, store.RequestRole, person, private)
				}
			}))
		}
		f.rig.handler.ServeHTTP(capture, r)
	}
	payload := capture.Body.Bytes()
	body := payload
	if capture.Header().Get("Content-Encoding") == "gzip" {
		reader, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			t.Errorf("open compressed fixture response: %v", err)
		} else {
			body, err = io.ReadAll(reader)
			_ = reader.Close()
			if err != nil {
				t.Errorf("read compressed fixture response: %v", err)
			}
		}
	}
	entry.Status, entry.Body = capture.Code, string(body)
	f.mu.Lock()
	entry.Case, entry.Command = f.caseName, f.command
	f.reads = append(f.reads, entry)
	if err := f.wire.Encode(entry); err != nil {
		t.Error(err)
	}
	f.mu.Unlock()
	for key, values := range capture.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(capture.Code)
	_, _ = w.Write(payload)
}

func (f *mountedTask64) read(t *testing.T, token, path string, query url.Values, status int) string {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.server.URL+path+"?"+query.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := f.server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != status {
		t.Fatalf("GET %s status=%d want=%d body=%s err=%v", path, response.StatusCode, status, body, err)
	}
	return string(body)
}

func (f *mountedTask64) setGrant(t *testing.T, granted bool) {
	t.Helper()
	tx, err := f.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if granted {
		_, _, err = access.AddPrincipal(t.Context(), tx, f.rig.deps.Events, privateTestProject, access.PrincipalPerson, mountedReader, by)
	} else {
		_, _, err = access.RemovePrincipal(t.Context(), tx, f.rig.deps.Events, privateTestProject, access.PrincipalPerson, mountedReader, by)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.granted.Store(granted)
}

func (f *mountedTask64) hiddenIn(text string) bool {
	return strings.Contains(text, f.denied.Key) || strings.Contains(text, f.denied.Title)
}

func (f *mountedTask64) withDenied() []mountedRelation {
	return slices.Insert(slices.Clone(f.visible), 1, f.denied)
}

func mountedGraph(t *testing.T, body string) model.GraphReferences {
	t.Helper()
	var graph model.GraphReferences
	if err := json.Unmarshal([]byte(body), &graph); err != nil || graph.Node.Kind != "issue" || graph.Node.Ref == "" {
		t.Fatalf("raw references did not return an issue graph: %v\n%s", err, body)
	}
	return graph
}

func (f *mountedTask64) checkPopulation(body string, graph model.GraphReferences, want []mountedRelation, maySeeDenied bool) error {
	if !maySeeDenied && f.hiddenIn(body) {
		return fmt.Errorf("denied source was in the graph")
	}
	if graph.Node.Ref != f.targetRef() || len(graph.Edges) != len(want) || len(graph.UnknownKinds) != 0 {
		return fmt.Errorf("raw graph target=%q, rows=%d, unknown kinds=%v, want the target and %d rows", graph.Node.Ref, len(graph.Edges), graph.UnknownKinds, len(want))
	}
	for i, row := range want {
		edge := graph.Edges[i]
		if edge.Kind != row.Kind || edge.Node.Kind != "issue" || edge.Node.Ref != "dispatch://"+row.Key || edge.Excerpt == nil || edge.Excerpt.Text != row.Title {
			return fmt.Errorf("raw row %d did not match seeded %s %s %q", i, row.Kind, row.Key, row.Title)
		}
	}
	return nil
}

func (f *mountedTask64) controls(t *testing.T) {
	t.Helper()
	privatePath := "/api/v1/issues/" + f.denied.Key
	f.read(t, "synthetic-task64-invalid", privatePath, nil, http.StatusUnauthorized)
	ownerIssue := f.read(t, mountedOwnerToken, privatePath, nil, http.StatusOK)
	if !strings.Contains(ownerIssue, f.denied.Title) {
		t.Fatal("owner did not read the seeded private issue")
	}
	filtered := f.rawQuery("to", mountedKinds)
	owner := f.read(t, mountedOwnerToken, mountedRawRoute, filtered, http.StatusOK)
	ownerGraph := mountedGraph(t, owner)
	if err := f.checkPopulation(owner, ownerGraph, f.withDenied(), true); err != nil {
		t.Fatal(err)
	}
	if err := f.checkPopulation(owner, ownerGraph, f.visible, false); err == nil || err.Error() != "denied source was in the graph" {
		t.Fatalf("reader check failed to detect an actual forbidden row at the same route: %v", err)
	}
	t.Log("owner route saw 13 ordered links and tripped the reader's forbidden-row check")
	if denied := f.read(t, mountedReaderToken, privatePath, nil, http.StatusNotFound); f.hiddenIn(denied) {
		t.Fatal("reader's direct denial disclosed the private issue")
	}
	reader := f.read(t, mountedReaderToken, mountedRawRoute, filtered, http.StatusOK)
	if err := f.checkPopulation(reader, mountedGraph(t, reader), f.visible, false); err != nil {
		t.Fatal(err)
	}
	unfiltered := f.read(t, mountedReaderToken, mountedRawRoute, f.rawQuery("to", ""), http.StatusOK)
	graph := mountedGraph(t, unfiltered)
	if f.hiddenIn(unfiltered) || !slices.ContainsFunc(graph.Edges, func(edge model.GraphEdge) bool {
		return edge.Kind == "mentions" && (strings.Contains(edge.Node.Ref, f.mentionID) || edge.Node.ID == f.mentionID || edge.Node.Parent != nil && edge.Node.Parent.ID == f.mentionID)
	}) {
		t.Fatal("the raw unfiltered route failed to distinguish the real text link from the purposeful set")
	}
	outgoing := f.read(t, mountedReaderToken, mountedRawRoute, f.rawQuery("from", ""), http.StatusOK)
	if !slices.ContainsFunc(mountedGraph(t, outgoing).Edges, func(edge model.GraphEdge) bool {
		return edge.Kind == "child_of" && edge.Node.Ref == "dispatch://"+f.outgoing
	}) {
		t.Fatal("raw outgoing control did not see the public parent")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, read := range f.reads {
		if read.Path == mountedRawRoute && read.Snapshots == 0 {
			t.Fatalf("raw control did not observe a request-role snapshot: %+v", read)
		}
	}
	t.Log("reader route saw 12 ordered purposeful links, a text link only without the filter, and the outgoing parent")
}

func mountedSection(t *testing.T, text, heading string) []string {
	t.Helper()
	_, section, found := strings.Cut("\n"+text, "\n"+heading+":\n")
	if !found {
		t.Fatalf("missing %s section:\n%s", heading, text)
	}
	var rows []string
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "- ") {
			break
		}
		rows = append(rows, line)
	}
	return rows
}

func (f *mountedTask64) summary(t *testing.T, output string) {
	t.Helper()
	for _, required := range []string{"Title: " + mountedTitle, "Key: " + f.target, mountedQuestion, "Events:"} {
		if !strings.Contains(output, required) {
			t.Fatalf("summary is missing %q", required)
		}
	}
	if !slices.ContainsFunc(mountedSection(t, output, "Events"), func(row string) bool {
		return strings.Contains(row, " ask.opened ")
	}) {
		t.Fatal("summary lost the seeded ask's recent event")
	}
	if !slices.ContainsFunc(mountedSection(t, output, "Links"), func(row string) bool {
		return strings.HasPrefix(row, "- child_of issue dispatch://"+f.outgoing+" (") && strings.Contains(row, mountedOutgoingTitle)
	}) {
		t.Fatal("summary discarded the independently available outgoing parent")
	}
}

func (f *mountedTask64) checkRows(t *testing.T, output string, want []mountedRelation) []string {
	t.Helper()
	rows := mountedSection(t, output, "Referenced by")
	if len(rows) != len(want) {
		t.Fatalf("printed %d backlink rows, want %d: %q", len(rows), len(want), rows)
	}
	for i, row := range want {
		label := "parent of"
		switch row.Kind {
		case "blocked_by":
			label = "blocks"
		case "mentions":
			if !strings.Contains(rows[i], row.Key) || !strings.Contains(rows[i], "mentions") {
				t.Fatalf("row %d did not contain the seeded text link %s: %s", i, row.Key, rows[i])
			}
			continue
		}
		prefix := fmt.Sprintf("- %s issue dispatch://%s (%s · ", label, row.Key, row.Title)
		if !strings.HasPrefix(rows[i], prefix) {
			t.Fatalf("row %d = %q, want prefix %q", i, rows[i], prefix)
		}
	}
	return rows
}

func (f *mountedTask64) received(t *testing.T, run runBacklinkHost) func(string, []string) (backlinkHostReply, []mountedWireRead) {
	return func(label string, args []string) (backlinkHostReply, []mountedWireRead) {
		f.mu.Lock()
		start := len(f.reads)
		f.caseName, f.command = t.Name(), label
		f.mu.Unlock()
		reply := run(label, args)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.caseName, f.command = "", ""
		return reply, slices.Clone(f.reads[start:])
	}
}

func (f *mountedTask64) assertTraffic(t *testing.T, reads []mountedWireRead, scopedStatus int, rawQueries ...url.Values) {
	t.Helper()
	var scoped int
	var raw []string
	for _, read := range reads {
		if read.Person != mountedReader {
			t.Fatalf("host request resolved to the wrong identity: %s", read.Person)
		}
		switch read.Path {
		case f.scopedRoute():
			scoped++
			if read.Status != scopedStatus || !slices.Equal(read.Query["graph"], []string{"true"}) || read.Injected != (scopedStatus == http.StatusServiceUnavailable) || !read.Injected && read.Snapshots == 0 {
				t.Fatalf("unexpected scoped graph request: %+v", read)
			}
			if read.Status == http.StatusOK && !f.granted.Load() && f.hiddenIn(read.Body) {
				t.Fatal("the actual scoped server response disclosed the denied issue")
			}
		case mountedRawRoute:
			if read.Status != http.StatusOK || read.Snapshots == 0 || read.Injected || f.hiddenIn(read.Body) {
				t.Fatalf("raw graph did not serve the same request-role reader without the fault: %+v", read)
			}
			raw = append(raw, read.Query.Encode())
		case "/api/v2/references":
			t.Fatal("unexpected v2 raw references request")
		}
	}
	wantScoped := 0
	if scopedStatus != 0 {
		wantScoped = 1
	}
	var wantRaw []string
	for _, query := range rawQueries {
		wantRaw = append(wantRaw, query.Encode())
	}
	slices.Sort(raw)
	slices.Sort(wantRaw)
	if scoped != wantScoped || !slices.Equal(raw, wantRaw) {
		t.Fatalf("host sent %d scoped and %v raw calls, want %d scoped and %v raw", scoped, raw, wantScoped, wantRaw)
	}
}

func mountedSuccess(t *testing.T, phase string, reply backlinkHostReply) string {
	t.Helper()
	if reply.Code != 0 || strings.TrimSpace(reply.Stdout) == "" {
		t.Fatalf("%s exited %d or returned no output:\n%s\n%s", phase, reply.Code, reply.Stdout, reply.Stderr)
	}
	return reply.Stdout
}

func (f *mountedTask64) fallback(t *testing.T, host string) {
	t.Helper()
	run := f.received(t, (backlinkAcceptanceFixture{url: f.server.URL}).openHost(t, host, mountedReaderToken, host))
	f.armed.Store(true)
	defer f.armed.Store(false)
	reply, reads := run("timeout-summary", []string{"read", "--issue", f.target})
	output := mountedSuccess(t, "timeout summary", reply)
	filtered := f.rawQuery("to", mountedKinds)
	f.assertTraffic(t, reads, http.StatusServiceUnavailable, filtered, f.rawQuery("from", ""))
	if f.hiddenIn(output+reply.Stderr) || strings.Contains(output, f.mentionID) {
		t.Fatal("fallback disclosed the denied issue or included the text-only row")
	}
	f.summary(t, output)
	f.checkRows(t, output, f.visible[:10])
	if !regexp.MustCompile(`(?mi)^Backlinks: 2 (?:backlinks? )?omitted\b`).MatchString(output) {
		t.Fatalf("fallback did not disclose the exact remainder of 2:\n%s", output)
	}
	matches := regexp.MustCompile(`dispatch api --path ['"]([^'"\s]+)['"]`).FindAllStringSubmatch(output, -1)
	if len(matches) != 1 {
		t.Fatalf("expected one runnable filtered Dispatch API command: %v", matches)
	}
	path, err := url.ParseRequestURI(matches[0][1])
	if err != nil || path.Path != mountedRawRoute || path.Query().Encode() != filtered.Encode() {
		t.Fatalf("full filter command did not point to the same raw read: %q", matches[0][1])
	}
	reply, reads = run("copied-full-filtered-read", []string{"api", "--path", matches[0][1]})
	body := mountedSuccess(t, "copied full filtered read", reply)
	f.assertTraffic(t, reads, 0, filtered)
	if err := f.checkPopulation(body, mountedGraph(t, body), f.visible, false); err != nil || f.hiddenIn(reply.Stderr) {
		t.Fatalf("copied full filtered read: %v", err)
	}
	t.Log("fallback printed 10 purposeful rows and omitted 2; copied command returned all 12")
}

func (f *mountedTask64) scopedRows(seeDenied bool) []mountedRelation {
	structural := f.visible
	if seeDenied {
		structural = f.withDenied()
	}
	return append([]mountedRelation{{f.mentionID, "mentions", mountedMention}}, structural...)
}

func (f *mountedTask64) pageArgs(limit, offset int) []string {
	return []string{"read", "--issue", f.target, "--view", "backlinks", "--limit", strconv.Itoa(limit), "--offset", strconv.Itoa(offset)}
}

func (f *mountedTask64) copiedPage(t *testing.T, output string, limit, offset int) []string {
	t.Helper()
	matches := regexp.MustCompile(`(?m)\bdispatch (read --issue [^\r\n]+)`).FindAllStringSubmatch(output, -1)
	if offset < 0 {
		if len(matches) != 0 {
			t.Fatalf("unexpected continuation: %v", matches)
		}
		return nil
	}
	if len(matches) != 1 {
		t.Fatalf("expected one scoped continuation at offset %d: %v\n%s", offset, matches, output)
	}
	args := strings.Fields(strings.TrimRight(matches[0][1], "`."))
	want := f.pageArgs(limit, offset)
	if offset == 0 {
		if !slices.Equal(args, want) {
			t.Fatalf("printed restart %q, want exact offset-zero command %q", args, want)
		}
	} else if len(args) != len(want)+2 || !slices.Equal(args[:len(want)], want) ||
		args[len(want)] != "--cursor" || strings.HasPrefix(args[len(want)+1], "--") {
		t.Fatalf("printed continuation %q, want %q with a nonempty --cursor", args, want)
	}
	return args
}

func (f *mountedTask64) assertPage(t *testing.T, output string, want []mountedRelation, limit, offset int) ([]string, []string) {
	t.Helper()
	header, _, _ := strings.Cut(output, "\n")
	if header != fmt.Sprintf("Backlinks for %s (%d total, offset %d)", f.target, len(want), offset) {
		t.Fatalf("wrong scoped page header %q", header)
	}
	end := min(offset+limit, len(want))
	rows := f.checkRows(t, output, want[offset:end])
	next := -1
	if end < len(want) {
		next = end
	}
	return rows, f.copiedPage(t, output, limit, next)
}

func (f *mountedTask64) scoped(t *testing.T, host string) {
	t.Helper()
	run := f.received(t, (backlinkAcceptanceFixture{url: f.server.URL}).openHost(t, host, mountedReaderToken, host))
	defer func() {
		if f.granted.Load() {
			f.setGrant(t, false)
		}
	}()
	command := func(label string, args []string, hideDenied bool) backlinkHostReply {
		t.Helper()
		reply, reads := run(label, args)
		f.assertTraffic(t, reads, http.StatusOK)
		if hideDenied && f.hiddenIn(reply.Stdout+reply.Stderr) {
			t.Fatalf("%s disclosed the denied issue", label)
		}
		return reply
	}
	walk := func(label string, args []string, want []mountedRelation, limit, start int, rows []string) []string {
		t.Helper()
		for offset := start; args != nil; {
			if offset >= len(want) {
				t.Fatal("walk offered an additional page after the seeded population")
			}
			phase := fmt.Sprintf("%s-%d", label, offset)
			output := mountedSuccess(t, phase, command(phase, args, true))
			page, next := f.assertPage(t, output, want, limit, offset)
			rows, args, offset = append(rows, page...), next, offset+len(page)
		}
		if len(rows) != len(want) || len(rows) == 0 {
			t.Fatalf("walk stopped after %d of %d seeded backlinks", len(rows), len(want))
		}
		return rows
	}
	want := f.scopedRows(false)
	summary := mountedSuccess(t, "scoped summary", command("scoped-summary", []string{"read", "--issue", f.target}, true))
	f.summary(t, summary)
	if !regexp.MustCompile(`(?mi)^Backlinks: 3 backlinks? omitted\b`).MatchString(summary) {
		t.Fatalf("scoped summary did not disclose exactly 3 omitted backlinks:\n%s", summary)
	}
	first := f.checkRows(t, summary, want[:10])
	remainder := walk("copied-summary-continuation", f.copiedPage(t, summary, 10, 10), want, 10, 10, first)
	full := walk("full-scoped", f.pageArgs(4, 0), want, 4, 0, nil)
	if !slices.Equal(remainder, full) {
		t.Fatal("continuing the summary changed the ordered scoped output")
	}

	f.setGrant(t, true)
	before := mountedSuccess(t, "granted first page", command("granted-first-page", f.pageArgs(4, 0), false))
	granted, stale := f.assertPage(t, before, f.scopedRows(true), 4, 0)
	if !f.hiddenIn(strings.Join(granted, "\n")) || stale == nil {
		t.Fatal("revocation control did not place the soon-denied row before the saved cursor")
	}
	f.setGrant(t, false)
	f.read(t, mountedReaderToken, "/api/v1/issues/"+f.denied.Key, nil, http.StatusNotFound)
	reply := command("copied-stale-page", stale, true)
	var restarted []string
	if reply.Code == 0 {
		restartFirst, next := f.assertPage(t, mountedSuccess(t, "automatic restart at zero", reply), want, 4, 0)
		restarted = walk("automatic-restart", next, want, 4, len(restartFirst), restartFirst)
	} else {
		refusal := reply.Stdout + "\n" + reply.Stderr
		if strings.Contains(refusal, "Referenced by:") || strings.Contains(refusal, "Next page:") || !regexp.MustCompile(`(?i)restart|start again`).MatchString(refusal) {
			t.Fatalf("stale page did not refuse with an explicit restart: %s", refusal)
		}
		restarted = walk("copied-restart", f.copiedPage(t, refusal, 4, 0), want, 4, 0, nil)
	}
	if !slices.Equal(restarted, full) {
		t.Fatal("restart after revocation skipped, repeated or changed a still-visible row")
	}
	t.Log("scoped summary printed 10 of 13 rows; both complete walks and the post-revocation restart returned the same ordered 13 rows")
}

func TestTask64MountedReferences(t *testing.T) {
	f := newMountedTask64(t)
	t.Run("visibility_controls", func(t *testing.T) { f.controls(t) })
	if t.Failed() {
		return
	}
	for _, host := range []string{"omp", "claude", "codex"} {
		t.Run(host, func(t *testing.T) {
			t.Run("fallback", func(t *testing.T) { f.fallback(t, host) })
			t.Run("scoped", func(t *testing.T) { f.scoped(t, host) })
		})
	}
}
