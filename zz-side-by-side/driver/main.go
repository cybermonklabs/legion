// Command zz-side-by-side runs a Dispatch server of a release and one of a newer commit on one
// database, as a rollout does, edits two documents through both, and compares what each serves, what
// its open page holds and what the store holds with the edits that were made.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	person     = "alice"
	session    = "session-0123456789abcdef"
	agentToken = "side-by-side-agent-token"
	signingKey = "side-by-side-answer-signing-key-0"
	patience   = time.Minute

	// A server compacts a document that has this many rows after its lowest one, all older than two
	// minutes (compactMinRows and compactTail in internal/dispatch/docs). Neither has a setting.
	rowsToCompact = 16
	// Fewer rows than that, so the server that only types does not become due a compaction.
	lettersWhileWaiting = 10

	// The recipe of the timed run of an edit: words that pages typed and deleted again, at random places.
	wordsOfAPage      = 10_000
	passingWord       = "a-word-that-does-not-stay "
	steppedParagraphs = 25
	fixedParagraph    = "Fixed paragraph"
)

var commented = []string{"brown fox stays", "the noted place", "the typed remark", "fixed cell words"}

type numbers struct{ version, creatable int }

func (n *numbers) set(value string) error {
	_, err := fmt.Sscanf(value, "%d,%d", &n.version, &n.creatable)
	return err
}

type server struct {
	index        int
	name, binary string
	real, typing numbers
	url, figures string
	starts       int
	process      *exec.Cmd
	exited       chan struct{}
	pages        map[string]*page
}

type page struct {
	peer     *docspeer.Peer
	server   *server
	document *document
}

// document holds the state that the edits made so far must give. An index of 0 is the release's and
// 1 the newer server's.
type document struct {
	name, artifact, paragraph string
	comments                  []string
	expected                  state
	round                     int
	own, shared               [2]int
	typed                     [2]string
	broken                    bool
}

type state struct {
	Text     string
	Blocks   []block
	Tree     []node
	Comments []comment
}

type block struct {
	ID, Type, BlockID string
	Comments, Asks    int
}

// node is one element or one run of text.
type node struct {
	Depth                            int
	Element, Attributes, Text, Marks string
}

type comment struct {
	ID, Body, Block, Quote string
	Orphaned               bool
	MarkBlock, MarkWords   string
}

type app struct {
	label, out, database string
	filler, long, steps  int
	timed                bool
	release, newer       *server
	merged, control      *document
	documents            []*document
	pool                 *pgxpool.Pool
	client               http.Client
	report               *os.File
	keptRows             int
	compactionsTimed     map[string]int

	mu       sync.Mutex
	findings int
	failures []string
}

func main() {
	a := &app{
		release: &server{index: 0, name: "release"}, newer: &server{index: 1, name: "newer"},
		merged: &document{name: "merged"}, control: &document{name: "control"},
		client:           http.Client{Timeout: 2 * time.Minute},
		compactionsTimed: map[string]int{},
	}
	a.documents = []*document{a.merged, a.control}
	flag.StringVar(&a.label, "label", "pair", "the first word of each printed line")
	flag.StringVar(&a.out, "out", "", "the directory for logs and rows")
	flag.StringVar(&a.database, "database", "", "the database to make")
	flag.IntVar(&a.filler, "filler", 0, "how many bytes of fixed paragraphs to add to each document")
	flag.IntVar(&a.long, "history", 0, "how many bytes each document's whole state holds before the first rewrite")
	flag.IntVar(&a.steps, "steps", 0, "how many small edits an agent makes in each document before the first rewrite")
	flag.BoolVar(&a.timed, "timed", false, "time edits while a server compacts")
	for _, s := range a.both() {
		flag.StringVar(&s.binary, s.name, "", "the "+s.name+" server's program")
		flag.Func(s.name+"-page", "the schema_version,schema_creatable a page of that build sends", s.real.set)
	}
	flag.Parse()
	report, err := os.Create(filepath.Join(a.out, "report.txt"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	a.report = report
	a.run()
	failures := "none"
	if len(a.failures) > 0 {
		failures = strings.Join(a.failures, "; ")
	}
	a.print("DONE", "failures: %s", failures)
	if len(a.failures) > 0 {
		os.Exit(1)
	}
}

func (a *app) both() []*server { return []*server{a.release, a.newer} }

func (a *app) live() []*server {
	return slices.DeleteFunc(a.both(), func(s *server) bool { return s.process == nil })
}

func (a *app) print(kind, format string, arguments ...any) {
	line := strings.ReplaceAll(fmt.Sprintf(format, arguments...), "\n", `\n`)
	if len(line) > 1500 {
		line = line[:1500] + " (cut)"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, _ = io.WriteString(io.MultiWriter(os.Stdout, a.report), kind+" "+a.label+" "+line+"\n")
}

func (a *app) finding(format string, arguments ...any) {
	a.print("FINDING", format, arguments...)
	a.mu.Lock()
	a.findings++
	a.mu.Unlock()
}

func (a *app) found(err error) {
	if err != nil {
		a.finding("%v", err)
	}
}

// giveUp ends the run: nothing after it can be judged.
type giveUp struct{ error }

type stopped struct{}

func must(err error) {
	if err != nil {
		panic(giveUp{err})
	}
}

func (a *app) step(name string, body func()) {
	began, before := time.Now(), a.findings
	defer func() {
		cause := recover()
		if cause != nil {
			a.finding("%s cannot go on: %v", name, cause)
			if _, known := cause.(giveUp); !known {
				a.print("LOG", "%s", debug.Stack())
			}
		}
		result := "ok"
		if a.findings > before {
			result = "FAILED"
			a.failures = append(a.failures, name)
		}
		a.print("STEP", "%s: %s, %.0f s", name, result, time.Since(began).Seconds())
		if cause != nil {
			panic(stopped{})
		}
	}()
	body()
}

func (a *app) run() {
	defer func() {
		for _, s := range a.live() {
			_ = s.process.Process.Kill()
			<-s.exited
		}
		if cause := recover(); cause != nil {
			if _, known := cause.(stopped); !known {
				panic(cause)
			}
			a.print("STEP", "the steps after this one: not run")
		}
	}()
	a.choosePageNumbers()

	var history []batch
	a.step("the release boots alone and makes the database", func() {
		a.createDatabase()
		a.start(a.release)
		a.watchRows()
	})
	a.step("the release writes both documents", func() {
		a.seed()
		for _, d := range a.documents {
			a.makeSteps(a.release, d)
			a.lengthen(a.release, d)
		}
		history = a.writeBatch(a.release, a.documents...)
		for _, held := range history {
			if held.before.Bytes < a.long {
				a.finding("%s holds %d bytes of history, want at least %d", held.document.name, held.before.Bytes, a.long)
			}
		}
		a.check("after the release's rewrites", a.documents...)
	})
	a.step("the newer server boots beside the release", func() {
		// The release closes its sockets when the newer server's migrations change the stored block
		// schema, so no page of the run is open then.
		a.closePages(a.release)
		a.start(a.newer)
		a.admitRealPages()
		for _, s := range a.both() {
			a.openPages(s)
		}
		a.check("with a page open on each server", a.documents...)
	})
	a.step("1: a guarded edit of an agent through each server in turn", func() {
		for _, s := range a.both() {
			for _, d := range a.documents {
				a.agentEdits(s, d, true)
			}
			a.check("after the edit through the "+s.name+" server", a.documents...)
		}
	})
	a.step("2: each page types", func() {
		for _, s := range a.both() {
			for _, d := range a.documents {
				a.pageTypes(s, d, "abc")
			}
			a.check("after the page on the "+s.name+" server typed", a.documents...)
		}
	})
	a.step("the release compacts both documents by itself", func() {
		a.awaitCompaction(a.release, nil, history)
		a.check("after the release's compaction", a.documents...)
	})
	a.step("3: the newer server compacts while the release's page types", func() {
		a.awaitCompaction(a.newer, a.release, a.writeBatch(a.newer, a.merged))
		a.check("after the newer server's compaction, in the release's open room", a.documents...)
	})
	a.step("4: the release edits, its page types and it compacts while the newer server's page types", func() {
		a.agentEdits(a.release, a.merged, true)
		a.pageTypes(a.release, a.merged, "de")
		a.check("after the release's edits in the room it held open", a.merged)
		if a.timed {
			a.awaitCompaction(a.release, a.newer, a.writeBatch(a.release, a.merged))
			a.awaitCompaction(a.release, nil, a.writeBatch(a.release, a.control), a.release)
		} else {
			a.awaitCompaction(a.release, a.newer, a.writeBatch(a.release, a.merged, a.control))
		}
		a.check("after the release's compaction, in the newer server's open room", a.documents...)
		a.agentEdits(a.newer, a.merged, true)
		a.pageTypes(a.newer, a.merged, "de")
		a.check("after the newer server's edits in the room it held open", a.merged)
	})
	a.step("5: the newer server edits and compacts again while the release's page types", func() {
		a.agentEdits(a.newer, a.control, false)
		// Edits through the release give it a reason to compact, which no later step minds.
		a.awaitCompaction(a.newer, a.release, a.writeBatch(a.newer, a.merged), a.newer, a.release)
		a.check("after the newer server's second compaction", a.documents...)
		a.agentEdits(a.release, a.merged, true)
		a.pageTypes(a.release, a.merged, "fg")
		a.check("after the release's edits in the room it held open", a.merged)
	})
	a.step("6: both servers edit at the same time", func() {
		for round := range 6 {
			a.editTogether(a.merged)
			a.check(fmt.Sprintf("after round %d of 6 at the same time", round+1), a.merged)
		}
		// One round: more rows would make the control due a compaction by the newer server.
		a.editTogether(a.control)
		a.check("after one round at the same time", a.control)
	})
	a.step("7: the release stops, and the newer server edits and loads", func() {
		for _, d := range a.documents {
			a.pageTypes(a.release, d, "h")
		}
		a.check("after the release's last typing", a.documents...)
		a.stop(a.release)
		for _, d := range a.documents {
			a.agentEdits(a.newer, d, false)
			a.pageTypes(a.newer, d, "h")
		}
		a.check("after the newer server's edits alone", a.documents...)
		a.stop(a.newer)
		a.start(a.newer)
		a.openPages(a.newer)
		a.check("loaded by the newer server from the store", a.documents...)
		for _, d := range a.documents {
			a.agentEdits(a.newer, d, true)
		}
		a.check("after an edit on what it loaded", a.documents...)
	})
	a.step("8: the newer server stops, and the release loads and edits", func() {
		a.start(a.release)
		a.openPages(a.release)
		a.check("loaded by the release from the store", a.documents...)
		a.stop(a.newer)
		for _, d := range a.documents {
			a.agentEdits(a.release, d, true)
			a.pageTypes(a.release, d, "i")
			a.rewrite(a.release, d)
		}
		a.check("after the release's edits alone", a.documents...)
	})
	a.step("the comparison finds what is broken", func() {
		for _, d := range a.documents {
			a.breakFacts(d)
		}
		a.loseAnEdit()
	})
	if a.timed {
		a.step("a compaction of each server has a time", func() {
			for _, s := range a.both() {
				if a.compactionsTimed[s.name] == 0 {
					a.finding("no compaction of the %s server was timed", s.name)
				}
			}
			a.print("LOG", "compactions timed: %v", a.compactionsTimed)
		})
	}
	a.step("the rows and the logs", func() {
		a.countRows()
		a.readLogs()
	})
}

// admits is schemaFleet.admits of internal/dispatch/docs/schema_admission.go, for a document that
// holds no element newer than either build creates.
func admits(page numbers, lowestVersion, highestCreatable int) bool {
	return page.creatable <= min(lowestVersion, highestCreatable) && page.version >= highestCreatable
}

func (a *app) choosePageNumbers() {
	release, newer := a.release.real, a.newer.real
	version, creatable := min(release.version, newer.version), max(release.creatable, newer.creatable)
	if admits(release, version, creatable) && admits(newer, version, creatable) {
		a.release.typing, a.newer.typing = release, newer
		a.print("KNOWN", "typing pages: each sends its own build's numbers, %+v and %+v", release, newer)
		return
	}
	common := numbers{max(release.version, newer.version), min(release.creatable, newer.creatable)}
	a.release.typing, a.newer.typing = common, common
	a.print("KNOWN", "typing pages: the pages that type send %+v, which both servers admit and no page of either build sends: "+
		"a page of the release sends %+v and one of the newer build %+v", common, release, newer)
}

func (a *app) admitRealPages() {
	ctx := context.Background()
	var processes, version, creatable int
	must(eventually(patience, func() error {
		if err := a.pool.QueryRow(ctx, `select count(*), min(schema_version), max(schema_creatable) from server_processes`).
			Scan(&processes, &version, &creatable); err != nil {
			return err
		}
		if processes != 2 {
			return fmt.Errorf("server_processes holds %d processes, want 2", processes)
		}
		return nil
	}))
	var got []string
	for _, s := range a.both() {
		peer, scope, err := a.dial(s, a.merged, s.real)
		must(err)
		a.found(peer.CloseLikeAPage(time.Now().Add(patience)))
		want := "readonly"
		if admits(s.real, version, creatable) {
			want = "read-write"
		}
		got = append(got, fmt.Sprintf("a page of the %s sends %+v and gets %s, and the rule says %s", s.name, s.real, scope, want))
		if scope != want {
			a.finding("%s", got[len(got)-1])
		}
	}
	a.print("KNOWN", "pages admitted: the lowest live version is %d and the highest live creatable is %d; %s", version, creatable, strings.Join(got, "; "))
}

func (a *app) createDatabase() {
	ctx := context.Background()
	administrator, err := pgx.Connect(ctx, os.Getenv("LEGION_TEST_PG_DSN"))
	must(err)
	defer administrator.Close(ctx)
	for _, statement := range []string{
		"drop database if exists " + a.database + " with (force)",
		"create database " + a.database + " template template0 strategy file_copy encoding 'UTF8'",
		"alter database " + a.database + " set jit = off",
	} {
		if _, err := administrator.Exec(ctx, statement); err != nil {
			must(fmt.Errorf("%s: %w", statement, err))
		}
	}
	var version, connections string
	must(administrator.QueryRow(ctx, `select current_setting('server_version'), current_setting('max_connections')`).Scan(&version, &connections))
	a.print("LOG", "PostgreSQL %s, max_connections %s", version, connections)
	a.pool, err = pgxpool.New(ctx, a.databaseURL("driver"))
	must(err)
}

// databaseURL names its user as application, and a server puts that name before its pools' names.
func (a *app) databaseURL(application string) string {
	address, err := url.Parse(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil || address.Host == "" {
		must(errors.New("LEGION_TEST_PG_DSN is not a URL with a host"))
	}
	address.Path = "/" + a.database
	query := address.Query()
	query.Set("application_name", application)
	address.RawQuery = query.Encode()
	return address.String()
}

// watchRows records which server's connection adds and removes the rows of doc_updates, since a
// compaction that succeeds logs nothing.
func (a *app) watchRows() {
	_, err := a.pool.Exec(context.Background(), `
		create schema zz_watch;
		create table zz_watch.changes (
			at timestamptz not null default clock_timestamp(), began timestamptz not null default transaction_timestamp(),
			application text not null, operation text not null, artifact_id uuid not null, changed bigint not null
		);
		create function zz_watch.note() returns trigger language plpgsql as $$
		begin
			insert into zz_watch.changes (application, operation, artifact_id, changed)
			select current_setting('application_name'), tg_op, touched.artifact_id, count(*) from touched group by touched.artifact_id;
			return null;
		end $$;
		create trigger zz_watch_added after insert on public.doc_updates
			referencing new table as touched for each statement execute function zz_watch.note();
		create trigger zz_watch_removed after delete on public.doc_updates
			referencing old table as touched for each statement execute function zz_watch.note();
	`)
	must(err)
}

func freePort() string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	address := listener.Addr().String()
	must(listener.Close())
	_, port, err := net.SplitHostPort(address)
	must(err)
	return port
}

func (a *app) start(s *server) {
	port, figures := freePort(), freePort()
	address := "127.0.0.1:" + port
	s.figures = "http://127.0.0.1:" + figures + "/debug/vars"
	home, err := os.MkdirTemp("", "home-")
	must(err)
	s.starts++
	log, err := os.Create(filepath.Join(a.out, fmt.Sprintf("%s-server-%d.log", s.name, s.starts)))
	must(err)
	process := exec.Command(s.binary)
	process.Dir, process.Stdout, process.Stderr = home, log, log
	process.Env = []string{
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + a.databaseURL(s.name),
		"DISPATCH_AGENT_TOKEN=" + agentToken, "DISPATCH_SIGNING_KEY=" + signingKey,
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + port, "DISPATCH_PPROF_PORT=" + figures,
		"DISPATCH_WEB_DIST=" + home, "DISPATCH_NATS_DISABLED=1",
	}
	must(process.Start())
	exited := make(chan struct{})
	go func() {
		_ = process.Wait()
		_ = log.Close()
		close(exited)
	}()
	s.process, s.exited, s.url, s.pages = process, exited, "http://"+address, map[string]*page{}
	began := time.Now()
	must(eventually(4*time.Minute, func() error {
		select {
		case <-exited:
			end, _ := os.ReadFile(log.Name())
			panic(giveUp{fmt.Errorf("the %s server ended at boot (%v): %s", s.name, process.ProcessState, end[max(0, len(end)-1200):])})
		default:
		}
		return a.call(s, http.MethodGet, "/healthz", nil, http.StatusOK, nil)
	}))
	var migrations int
	must(a.pool.QueryRow(context.Background(), `select count(*) from schema_migrations`).Scan(&migrations))
	a.print("LOG", "the %s server serves after %.0f s, start %d; schema_migrations holds %d rows", s.name, time.Since(began).Seconds(), s.starts, migrations)
}

func (a *app) stop(s *server) {
	a.endedPages(s)
	a.closePages(s)
	select {
	case <-s.exited:
		a.finding("the %s server ended by itself: %v", s.name, s.process.ProcessState)
	default:
		must(s.process.Process.Signal(syscall.SIGTERM))
		select {
		case <-s.exited:
			a.print("LOG", "the %s server stopped on SIGTERM: %v", s.name, s.process.ProcessState)
		case <-time.After(patience):
			a.finding("the %s server did not stop within %v of SIGTERM", s.name, patience)
			must(s.process.Process.Kill())
			<-s.exited
		}
	}
	s.process = nil
}

func (a *app) call(s *server, method, path string, body map[string]any, want int, into any) error {
	var sent io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		sent = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, s.url+path, sent)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if body["actor"] != nil {
		request.Header.Set("Authorization", "Bearer "+agentToken)
	} else {
		request.Header.Set("X-Dispatch-User", person)
	}
	response, err := a.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != want {
		return fmt.Errorf("%s %s on the %s server answers %d, want %d: %.600s", method, path, s.name, response.StatusCode, want, answer)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer, into)
}

func eventually(within time.Duration, try func() error) error {
	for deadline := time.Now().Add(within); ; time.Sleep(250 * time.Millisecond) {
		if err := try(); err == nil || time.Now().After(deadline) {
			return err
		}
	}
}

func (a *app) dial(s *server, d *document, sent numbers) (*docspeer.Peer, string, error) {
	query := url.Values{"schema_version": {strconv.Itoa(sent.version)}, "schema_creatable": {strconv.Itoa(sent.creatable)}}
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	peer, err := docspeer.DialContext(ctx, "ws"+strings.TrimPrefix(s.url, "http")+"/ws/doc/"+d.artifact+"?"+query.Encode(),
		http.Header{"X-Dispatch-User": {person}}, d.artifact, crdt.New())
	if err != nil {
		return nil, "", fmt.Errorf("open a page on the %s server: %w", s.name, err)
	}
	scope, err := peer.Authenticate(strconv.Itoa(sent.version), patience)
	if err != nil {
		peer.Close()
		return nil, "", fmt.Errorf("open a page on the %s server: %w", s.name, err)
	}
	return peer, scope, nil
}

func (a *app) openPage(s *server, d *document) {
	peer, scope, err := a.dial(s, d, s.typing)
	must(err)
	s.pages[d.name] = &page{peer: peer, server: s, document: d}
	if scope != "read-write" {
		must(fmt.Errorf("a page that sends %+v is %s on the %s server", s.typing, scope, s.name))
	}
}

func (a *app) openPages(s *server) {
	for _, d := range a.documents {
		a.openPage(s, d)
	}
}

func (a *app) closePages(s *server) {
	for name, held := range s.pages {
		// A page whose socket ended by itself is reported by endedPages.
		_ = held.peer.CloseLikeAPage(time.Now().Add(patience))
		delete(s.pages, name)
	}
}

// endedPages reports each page whose connection ended without the run closing it.
func (a *app) endedPages(s *server) (ended []*page) {
	for _, held := range s.pages {
		select {
		case <-held.peer.Ended:
			a.finding("the page of %s on the %s server was closed: %s", held.document.name, s.name, held.peer.Ending())
			ended = append(ended, held)
		default:
		}
	}
	return ended
}

// The tokens start with a letter that is no hexadecimal digit, so no id in a mark holds one.
func rewriteToken(round int) string { return fmt.Sprintf("r%03d", round) }

func ownToken(server, edit int) string { return fmt.Sprintf("%c%03d", "mn"[server], edit) }

func sharedToken(server, edit int) string { return fmt.Sprintf("%c%03d", "xy"[server], edit) }

func parts(round int) []string {
	token := rewriteToken(round)
	parts := []string{token + " writes beside it until " + token}
	for part := range 6 {
		parts = append(parts, fmt.Sprintf("%[2]s of part %[1]d writes **bold words %[2]s.%[1]d** and *italic words %[2]s.%[1]d* and "+
			"[link words %[2]s.%[1]d](https://example.test/%[2]s/%[1]d) and `code words %[2]s.%[1]d` in %[2]s", part, token))
	}
	for _, place := range []string{"first point", "second point", "first cell", "second cell", "code"} {
		parts = append(parts, fmt.Sprintf("%[2]s of the %[1]s, written in %[2]s", place, token))
	}
	return parts
}

func (a *app) markdown() string {
	parts := parts(0)
	var text strings.Builder
	fmt.Fprintf(&text, "# A long history\n\nKept from the start: the **quick** brown fox stays as it was written.\n\n"+
		"Before it: %s the noted place **holds a remark that nobody rewrites** to its end.\n\n"+
		"starts here: both pages type around the typed remark and end here\n\n"+
		"An agent of the release writes %s in this line.\n\nAn agent of the newer server writes %s in this line.\n\n"+
		"Both agents write %s and %s in this line.\n\n## Paragraphs\n\n",
		parts[0], ownToken(0, 0), ownToken(1, 0), sharedToken(0, 0), sharedToken(1, 0))
	for part, words := range parts[1:7] {
		fmt.Fprintf(&text, "Part %d opens: %s and closes.\n\n", part, words)
	}
	for number := 0; text.Len() < a.filler; number++ {
		fmt.Fprintf(&text, "%s %d at %s %s.\n\n", fixedParagraph, number, stepToken(0), strings.Repeat("holds words that no edit changes, ", 16)+"and stays")
	}
	fmt.Fprintf(&text, "## List, table and code\n\n- %s\n- %s\n- a point that stays\n\n| Place | Words |\n| --- | --- |\n"+
		"| first | %s |\n| second | %s |\n| third | fixed cell words |\n\n```\n%s\na line of code that stays\n```\n",
		parts[7], parts[8], parts[9], parts[10], parts[11])
	return text.String()
}

func stepToken(step int) string { return fmt.Sprintf("s%03d", step) }

// makeSteps has an agent change one word of one paragraph at a time, so that each step is a version.
func (a *app) makeSteps(s *server, d *document) {
	for step := range a.steps {
		number, done := step%steppedParagraphs, step/steppedParagraphs
		from := fmt.Sprintf("%s %d at %s", fixedParagraph, number, stepToken(done))
		to := fmt.Sprintf("%s %d at %s", fixedParagraph, number, stepToken(done+1))
		must(a.edits(s, d, nil, http.StatusOK, [2]string{from, to}))
		d.expected.replace(from, to)
	}
	var versions int
	must(a.pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, d.artifact).Scan(&versions))
	a.print("LOG", "%s: %d bytes of text and %d versions after %d small edits", d.name, len(d.expected.Text), versions, a.steps)
}

type gap struct {
	text  *crdt.YXmlText
	index int
}

// lengthen has one page after another type words at random places and delete them again, until the
// document's whole state is a.long bytes. The text stays as it was.
func (a *app) lengthen(s *server, d *document) {
	shuffle := rand.New(rand.NewPCG(1, 2))
	pages := 0
	for held := 0; held < a.long; pages++ {
		peer, scope, err := a.dial(s, d, s.typing)
		must(err)
		if scope != "read-write" {
			must(fmt.Errorf("a page that lengthens the history is %s", scope))
		}
		select {
		case <-peer.Answers:
		case <-time.After(patience):
			must(errors.New("a page that lengthens the history got no document"))
		}
		var gaps []gap
		for _, child := range peer.Doc.GetXmlFragment("prosemirror").Children() {
			element, isElement := child.(*crdt.YXmlElement)
			if !isElement {
				continue
			}
			for _, inside := range element.Children() {
				text, isText := inside.(*crdt.YXmlText)
				if !isText {
					continue
				}
				words := text.ToString()
				if !strings.HasPrefix(words, fixedParagraph) {
					continue
				}
				for index := range len(words) {
					if words[index] == ' ' {
						gaps = append(gaps, gap{text, index + 1})
					}
				}
			}
		}
		if len(gaps) == 0 {
			must(errors.New("the document holds no fixed paragraph to type in"))
		}
		_, err = peer.Send(func(txn *crdt.Transaction) {
			for range wordsOfAPage {
				at := gaps[shuffle.IntN(len(gaps))]
				at.text.Insert(txn, at.index, passingWord, nil)
				at.text.Delete(txn, at.index, len(passingWord))
			}
		})
		must(err)
		held = len(crdt.EncodeStateAsUpdateV1(peer.Doc, nil))
		must(peer.CloseLikeAPage(time.Now().Add(patience)))
	}
	if a.long > 0 {
		a.print("LOG", "%s: %d pages typed and deleted %d words each", d.name, pages, wordsOfAPage)
	}
}

func (a *app) seed() {
	s := a.release
	must(a.call(s, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SIDE", "name": "Side by side"}, http.StatusCreated, nil))
	for _, d := range a.documents {
		var issue struct {
			Key string `json:"key"`
		}
		must(a.call(s, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "SIDE", "title": "A history for " + d.name, "spec": "A spec.", "force": true,
		}, http.StatusCreated, &issue))
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		must(a.call(s, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "history.md", "content": a.markdown(),
		}, http.StatusCreated, &uploaded))
		d.artifact = uploaded.Artifact.ID
		for _, words := range commented {
			var made struct {
				ID string `json:"id"`
			}
			must(eventually(patience, func() error {
				return a.call(s, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "About " + words, "anchor": map[string]string{"artifact": d.artifact, "quote": words},
				}, http.StatusCreated, &made)
			}))
			d.comments = append(d.comments, made.ID)
		}
		a.openPage(s, d)
		a.readFirstState(s, d)
	}
}

// readFirstState takes the state every later one is computed from, while the release is alone. The
// settlement that follows an upload can still add to the document, so two readings must agree.
func (a *app) readFirstState(s *server, d *document) {
	must(eventually(patience, func() error {
		earlier, err := a.view(s, d)
		if err != nil {
			return err
		}
		time.Sleep(3 * time.Second)
		if d.expected, err = a.view(s, d); err != nil {
			return err
		}
		if found := differences(earlier, d.expected); len(found) > 0 {
			return fmt.Errorf("the document still changes: %s", found[0])
		}
		for index, held := range d.expected.Comments {
			if words := commented[index]; held.Quote != words || held.MarkWords != words || held.Orphaned {
				return fmt.Errorf("the comment on %q stands at %+v", words, held)
			}
		}
		return nil
	}))
	d.paragraph = d.expected.blockHolding("starts here")
	a.rewrite(s, d)
	before := a.findings
	a.check("after the first rewrite, by the release alone", d)
	if a.findings > before {
		a.print("LOG", "%s: the release alone does not serve what the run computes, so the run goes on from what it serves", d.name)
		got, err := a.view(s, d)
		must(err)
		d.expected, d.broken = got, false
	}
}

func (a *app) view(s *server, d *document) (state, error) {
	var got state
	var text struct {
		Markdown string `json:"markdown"`
	}
	if err := a.call(s, http.MethodGet, "/api/v1/artifacts/"+d.artifact+"/text", nil, http.StatusOK, &text); err != nil {
		return got, err
	}
	got.Text = text.Markdown
	listed, err := a.blocks(s, d)
	if err != nil {
		return got, err
	}
	for _, held := range listed {
		got.Blocks = append(got.Blocks, block{ID: held.ID, Type: held.Type, BlockID: held.BlockID, Comments: held.References.Comments, Asks: held.References.Asks})
	}
	if s.pages[d.name] == nil {
		return got, fmt.Errorf("no page of %s is open on the %s server", d.name, s.name)
	}
	if got.Tree, err = treeOf(crdt.EncodeStateAsUpdateV1(s.pages[d.name].peer.Doc, nil)); err != nil {
		return got, fmt.Errorf("the page on the %s server: %w", s.name, err)
	}
	for _, id := range d.comments {
		var answer struct {
			Comment struct {
				Body   string `json:"body"`
				Anchor struct {
					BlockID  string `json:"block_id"`
					Quote    string `json:"quote"`
					Orphaned bool   `json:"orphaned"`
				} `json:"anchor"`
			} `json:"comment"`
		}
		if err := a.call(s, http.MethodGet, "/api/v1/comments/"+id, nil, http.StatusOK, &answer); err != nil {
			return got, err
		}
		anchor := answer.Comment.Anchor
		held := comment{ID: id, Body: answer.Comment.Body, Block: anchor.BlockID, Quote: anchor.Quote, Orphaned: anchor.Orphaned}
		inside := ""
		for _, node := range got.Tree {
			if own := node.blockID(); own != "" {
				inside = own
			}
			if strings.Contains(node.Marks, id) {
				held.MarkBlock = inside
				held.MarkWords += node.Text
			}
		}
		got.Comments = append(got.Comments, held)
	}
	return got, nil
}

type servedBlock struct {
	ID         string `json:"id"`
	BlockID    string `json:"block_id"`
	Type       string `json:"type"`
	Token      string `json:"token"`
	References struct {
		Comments int `json:"comments"`
		Asks     int `json:"asks"`
	} `json:"references"`
}

func (a *app) blocks(s *server, d *document) (listed []servedBlock, err error) {
	err = a.call(s, http.MethodGet, "/api/v1/artifacts/"+d.artifact+"/blocks", nil, http.StatusOK, &listed)
	return listed, err
}

// check waits until each live server, its open page and the store hold what the edits give, and
// reports what still differs when its time is up.
func (a *app) check(when string, documents ...*document) {
	for _, d := range documents {
		for _, s := range a.live() {
			for _, ended := range a.endedPages(s) {
				a.openPage(s, ended.document)
			}
		}
		began, within := time.Now(), patience
		if d.broken {
			within = 5 * time.Second
		}
		var found map[string][]string
		for {
			found = a.differing(d)
			if len(found) == 0 || time.Since(began) > within {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		var counted []string
		for _, s := range a.live() {
			counted = append(counted, fmt.Sprintf("%s %d", s.name, len(found[s.name])))
		}
		counted = append(counted, fmt.Sprintf("store %d", len(found["store"])))
		a.print("CHECK", "%s, %s: differences %s, after %.1f s; %d bytes of text, %d blocks, %d tree nodes, %d comments", d.name, when,
			strings.Join(counted, ", "), time.Since(began).Seconds(), len(d.expected.Text), len(d.expected.Blocks), len(d.expected.Tree), len(d.expected.Comments))
		for _, where := range slices.Sorted(maps.Keys(found)) {
			for _, difference := range found[where][:min(6, len(found[where]))] {
				a.finding("%s, %s, %s: %s", d.name, when, where, difference)
			}
			d.broken = true
		}
	}
}

func (a *app) differing(d *document) map[string][]string {
	found := map[string][]string{}
	for _, s := range a.live() {
		if got, err := a.view(s, d); err != nil {
			found[s.name] = []string{err.Error()}
		} else if differ := differences(d.expected, got); len(differ) > 0 {
			found[s.name] = differ
		}
	}
	if tree, err := storedTree(a.pool, d); err != nil {
		found["store"] = []string{err.Error()}
	} else if differ := unequal("node of the stored tree", d.expected.Tree, tree); len(differ) > 0 {
		found["store"] = differ
	}
	return found
}

func differences(want, got state) []string {
	return slices.Concat(
		unequal("line of text", strings.Split(want.Text, "\n"), strings.Split(got.Text, "\n")),
		unequal("block", want.Blocks, got.Blocks),
		unequal("node of the page's tree", want.Tree, got.Tree),
		unequal("comment", want.Comments, got.Comments),
	)
}

func unequal[T comparable](what string, want, got []T) []string {
	var found []string
	for index := range max(len(want), len(got)) {
		switch {
		case index >= len(got):
			found = append(found, fmt.Sprintf("%s %d is gone: %+v", what, index, want[index]))
		case index >= len(want):
			found = append(found, fmt.Sprintf("%s %d is new: %+v", what, index, got[index]))
		case want[index] != got[index]:
			found = append(found, fmt.Sprintf("%s %d: want %+v, got %+v", what, index, want[index], got[index]))
		}
	}
	return found
}

func (n node) blockID() string {
	var attributes map[string]any
	if n.Element == "" || json.Unmarshal([]byte(n.Attributes), &attributes) != nil {
		return ""
	}
	id, _ := attributes[pmdoc.BlockIDAttr].(string)
	return id
}

// blockHolding is the id of the top-level block that holds words.
func (s state) blockHolding(words string) string {
	id := ""
	for _, node := range s.Tree {
		if node.Depth == 0 {
			id = node.blockID()
		}
		if strings.Contains(node.Text, words) {
			return id
		}
	}
	return ""
}

func (s *state) replace(from, to string) {
	s.Text = strings.ReplaceAll(s.Text, from, to)
	s.Tree = slices.Clone(s.Tree)
	for index := range s.Tree {
		s.Tree[index].Text = strings.ReplaceAll(s.Tree[index].Text, from, to)
		s.Tree[index].Marks = strings.ReplaceAll(s.Tree[index].Marks, from, to)
	}
}

func encode(value any) (string, error) {
	data, err := json.Marshal(value)
	return string(data), err
}

func documentOf(updates ...[]byte) (*crdt.Doc, error) {
	doc := crdt.New(crdt.WithFormatCleanup(false))
	for index, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("decode update %d of %d: %w", index+1, len(updates), err)
		}
	}
	return doc, nil
}

func treeOf(updates ...[]byte) ([]node, error) {
	doc, err := documentOf(updates...)
	if err != nil {
		return nil, err
	}
	root := doc.GetXmlFragment("prosemirror")
	if _, err := pmdoc.Read(root); err != nil {
		return nil, fmt.Errorf("the tree does not read as a document: %w", err)
	}
	var nodes []node
	var walk func(parent *crdt.YXmlFragment, depth int) error
	walk = func(parent *crdt.YXmlFragment, depth int) error {
		for _, child := range parent.Children() {
			switch child := child.(type) {
			case *crdt.YXmlElement:
				attributes, err := encode(child.GetAttributeValues())
				if err != nil {
					return err
				}
				nodes = append(nodes, node{Depth: depth, Element: child.NodeName, Attributes: attributes})
				if err := walk(&child.YXmlFragment, depth+1); err != nil {
					return err
				}
			case *crdt.YXmlText:
				for _, run := range child.ToDelta() {
					words, isText := run.Insert.(string)
					if !isText {
						return fmt.Errorf("a run of text holds %T", run.Insert)
					}
					marks, err := encode(run.Attributes)
					if err != nil {
						return err
					}
					nodes = append(nodes, node{Depth: depth, Text: words, Marks: marks})
				}
			default:
				return fmt.Errorf("the tree holds %T", child)
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return nil, err
	}
	return nodes, nil
}

type row struct {
	Version int64
	Update  []byte
}

type queryer interface {
	Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error)
}

func storedRows(db queryer, d *document) ([]row, error) {
	query, err := db.Query(context.Background(), `select version, update from doc_updates where artifact_id = $1 order by version`, d.artifact)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(query, pgx.RowToStructByPos[row])
}

func updatesOf(rows []row) (updates [][]byte) {
	for _, held := range rows {
		updates = append(updates, held.Update)
	}
	return updates
}

func storedTree(db queryer, d *document) ([]node, error) {
	rows, err := storedRows(db, d)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("the store holds no row of %s", d.name)
	}
	return treeOf(updatesOf(rows)...)
}

// size measures a stored history. Mergeable is how many bytes merging the deleted items would take
// from the whole state, and MergeableInFirst the same for the lowest row, which a compaction writes.
type size struct{ Rows, Bytes, Mergeable, FirstBytes, MergeableInFirst int }

func (a *app) measure(d *document, when string) size {
	rows, err := storedRows(a.pool, d)
	must(err)
	if len(rows) == 0 {
		must(fmt.Errorf("the store holds no row of %s", d.name))
	}
	held := size{Rows: len(rows), FirstBytes: len(rows[0].Update)}
	for _, stored := range rows {
		held.Bytes += len(stored.Update)
	}
	if held.Bytes < 1<<20 {
		a.keptRows++
		kept, err := encode(rows)
		must(err)
		must(os.WriteFile(filepath.Join(a.out, fmt.Sprintf("rows-%02d-%s-%s.json", a.keptRows, d.name, when)), []byte(kept), 0o644))
	}
	held.Mergeable = mergeable(rows)
	held.MergeableInFirst = mergeable(rows[:1])
	return held
}

func mergeable(rows []row) int {
	doc, err := documentOf(updatesOf(rows)...)
	must(err)
	before := len(crdt.EncodeStateAsUpdateV1(doc, nil))
	crdt.RunGC(doc)
	return before - len(crdt.EncodeStateAsUpdateV1(doc, nil))
}

func (a *app) edits(s *server, d *document, guard map[string]any, want int, pairs ...[2]string) error {
	var ops []map[string]string
	for _, pair := range pairs {
		ops = append(ops, map[string]string{"op": "replace", "find": pair[0], "with": pair[1]})
	}
	body := map[string]any{"ops": ops, "actor": map[string]string{"kind": "session", "id": session}}
	if guard != nil {
		body["precondition"] = guard
	}
	return a.call(s, http.MethodPost, "/api/v1/artifacts/"+d.artifact+"/edits", body, want, nil)
}

func (a *app) rewrite(s *server, d *document) {
	var pairs [][2]string
	after := parts(d.round + 1)
	for index, words := range parts(d.round) {
		pairs = append(pairs, [2]string{words, after[index]})
	}
	must(a.edits(s, d, nil, http.StatusOK, pairs...))
	d.expected.replace(rewriteToken(d.round), rewriteToken(d.round+1))
	d.round++
}

// guardedEdit rewrites the line of the server's own agent, held to the token the server serves for it.
func (a *app) guardedEdit(s *server, d *document, tryStale bool) error {
	from, to := ownToken(s.index, d.own[s.index]), ownToken(s.index, d.own[s.index]+1)
	id := d.expected.blockHolding(from)
	listed, err := a.blocks(s, d)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(listed, func(held servedBlock) bool { return held.ID == id })
	if id == "" || index < 0 {
		return fmt.Errorf("the %s server lists no block %q, which holds %s", s.name, id, from)
	}
	guard := map[string]any{"blocks": []map[string]string{{"id": id, "token": listed[index].Token}}}
	if err := a.edits(s, d, guard, http.StatusOK, [2]string{from, to}); err != nil {
		return err
	}
	d.own[s.index]++
	if !tryStale {
		return nil
	}
	// The guard is stale now, so a refusal shows that the server read it.
	return a.edits(s, d, guard, http.StatusConflict, [2]string{to, "words of a stale guard"})
}

func (a *app) agentEdits(s *server, d *document, tryStale bool) {
	before := d.own[s.index]
	a.found(a.guardedEdit(s, d, tryStale))
	d.expected.replace(ownToken(s.index, before), ownToken(s.index, d.own[s.index]))
}

func paragraph(root *crdt.YXmlFragment, id string) *crdt.YXmlText {
	for _, child := range root.Children() {
		element, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			continue
		}
		if held, _ := element.GetAttributeValue(pmdoc.BlockIDAttr); held != id {
			continue
		}
		for _, inside := range element.Children() {
			if text, isText := inside.(*crdt.YXmlText); isText {
				return text
			}
		}
	}
	return nil
}

// press types letters one key at a time: a page on the release at the end of the paragraph, one on
// the newer server at its start.
func (p *page) press(letters string) error {
	d := p.document
	root := p.peer.Doc.GetXmlFragment("prosemirror")
	for _, letter := range letters {
		var missing error
		_, err := p.peer.Send(func(txn *crdt.Transaction) {
			text := paragraph(root, d.paragraph)
			if text == nil {
				missing = errors.New("the page holds no paragraph to type in")
				return
			}
			index := text.Len()
			if p.server.index == 1 {
				index = len(d.typed[1])
			}
			text.Insert(txn, index, string(letter), nil)
		})
		if err := errors.Join(missing, err); err != nil {
			return fmt.Errorf("type into %s on the %s server: %w", d.name, p.server.name, err)
		}
		d.typed[p.server.index] += string(letter)
		time.Sleep(30 * time.Millisecond)
	}
	return nil
}

func (d *document) expectTyped(before [2]string) {
	d.expected.replace("end here"+before[0], "end here"+d.typed[0])
	d.expected.replace(before[1]+"starts here", d.typed[1]+"starts here")
}

func (a *app) pageTypes(s *server, d *document, letters string) {
	before := d.typed
	a.found(s.pages[d.name].press(letters))
	d.expectTyped(before)
}

// editTogether has an agent and a page on each server edit at the same moment: each agent its own
// line under a guard and then the line both write, and both pages one paragraph.
func (a *app) editTogether(d *document) {
	own, shared, typed := d.own, d.shared, d.typed
	var wait sync.WaitGroup
	for _, s := range a.both() {
		wait.Go(func() {
			err := a.guardedEdit(s, d, false)
			a.found(err)
			err = a.edits(s, d, nil, http.StatusOK, [2]string{sharedToken(s.index, shared[s.index]), sharedToken(s.index, shared[s.index]+1)})
			a.found(err)
			if err == nil {
				d.shared[s.index]++
			}
		})
		wait.Go(func() { a.found(s.pages[d.name].press("wxyz")) })
	}
	wait.Wait()
	for index := range own {
		d.expected.replace(ownToken(index, own[index]), ownToken(index, d.own[index]))
		d.expected.replace(sharedToken(index, shared[index]), sharedToken(index, d.shared[index]))
	}
	d.expectTyped(typed)
}

// batch is a document one server has made due a compaction.
type batch struct {
	document *document
	since    time.Time
	before   size
}

// writeBatch has one server rewrite each document until it holds just enough rows for a compaction,
// so that one compaction takes them all. A server looks at a document only after a write of its own,
// so the server that writes the batch is the one that compacts.
func (a *app) writeBatch(by *server, documents ...*document) []batch {
	ctx := context.Background()
	var made []batch
	for _, d := range documents {
		held := batch{document: d}
		must(a.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&held.since))
		first := d.round + 1
		for later := 0; later < rowsToCompact || d.round < first+1; {
			a.rewrite(by, d)
			must(a.pool.QueryRow(ctx, `select count(*) - 1 from doc_updates where artifact_id = $1`, d.artifact).Scan(&later))
		}
		held.before = a.measure(d, "before-"+by.name)
		a.print("LOG", "the %s server rewrote %s in rounds %d to %d", by.name, d.name, first, d.round)
		made = append(made, held)
	}
	return made
}

// untilDue is how long the store's rows leave until a server finds d due a compaction.
func (a *app) untilDue(d *document) time.Duration {
	var seconds float64
	must(a.pool.QueryRow(context.Background(), `
		select coalesce((
			select extract(epoch from created_at + interval '2 minutes' - now()) from doc_updates
			where artifact_id = $1 and version > (select min(version) from doc_updates where artifact_id = $1)
			order by created_at, version offset $2 limit 1
		), 3600)::float8`, d.artifact, rowsToCompact-1).Scan(&seconds))
	return time.Duration(seconds * float64(time.Second))
}

func (a *app) compactedBy(d *document, since time.Time) string {
	var application string
	err := a.pool.QueryRow(context.Background(), `
		select application from zz_watch.changes where artifact_id = $1 and operation = 'DELETE' and at > $2 order by at desc limit 1`,
		d.artifact, since).Scan(&application)
	if !errors.Is(err, pgx.ErrNoRows) {
		must(err)
	}
	return application
}

// awaitCompaction waits until by has compacted each document by itself. From shortly before that, the
// page on typist types into the document, so its server's room is open and holds words as new as can be.
// An agent edits through each server in through in turn while the compaction runs, and again after it.
func (a *app) awaitCompaction(by, typist *server, made []batch, through ...*server) {
	seen := a.watch(by)
	defer seen.end()
	for _, held := range made {
		d := held.document
		for attempt := 1; ; attempt++ {
			letters, compactor := 0, ""
			var during []timedEdit
			for deadline := time.Now().Add(6 * time.Minute); time.Now().Before(deadline); {
				if compactor = a.compactedBy(d, held.since); compactor != "" {
					break
				}
				// The newer server must have no reason to look at the control.
				if typist != nil && d == a.merged && letters < lettersWhileWaiting && a.untilDue(d) < 8*time.Second {
					a.pageTypes(typist, d, "k")
					letters++
				}
				if !a.timed || len(through) == 0 || during != nil {
					time.Sleep(time.Second)
					continue
				}
				for until := time.Now().Add(time.Second); during == nil && time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
					if seen.folds(held.since) {
						during = a.timeEdits(d, through, 12, func() bool { return a.compactedBy(d, held.since) != "" })
					}
				}
			}
			after := a.measure(d, "after-"+by.name)
			if a.timed && compactor == by.name+"/dispatch-compaction" {
				a.reportTimes(seen, d, held.since, held.before, after)
				if len(through) > 0 {
					without := a.timeEdits(d, through, 6, func() bool { return false })
					a.print("EDIT", "%s, while the %s server compacted: %s; with no compaction: %s", d.name, by.name, listed(during), listed(without))
				}
			}
			a.print("STORED", "%s, compacted by %q while the other page typed %d letters: %+v before, %+v after", d.name, compactor, letters, held.before, after)
			if compactor == by.name+"/dispatch-compaction" {
				a.requireMerge(by, d, held.before, after)
				break
			}
			if compactor == "" || attempt == 3 {
				a.finding("%s was not compacted by the %s server: the last to compact it is %q", d.name, by.name, compactor)
				break
			}
			a.print("LOG", "the %s server was to compact %s and another did, so it writes a batch again", by.name, d.name)
			held = a.writeBatch(by, d)[0]
		}
	}
}

type timedEdit struct {
	through string
	took    time.Duration
}

func listed(made []timedEdit) string {
	var each []string
	for _, edit := range made {
		each = append(each, fmt.Sprintf("%s %.3f s", edit.through, edit.took.Seconds()))
	}
	return cmp.Or(strings.Join(each, ", "), "no edit")
}

// timeEdits has the agents of through edit d in turn until enough says so, one edit after the other.
func (a *app) timeEdits(d *document, through []*server, most int, enough func() bool) []timedEdit {
	made := []timedEdit{}
	for number := 0; number < most && !enough(); number++ {
		s := through[number%len(through)]
		from, to := ownToken(s.index, d.own[s.index]), ownToken(s.index, d.own[s.index]+1)
		began := time.Now()
		must(a.edits(s, d, nil, http.StatusOK, [2]string{from, to}))
		made = append(made, timedEdit{s.name, time.Since(began)})
		d.own[s.index]++
		d.expected.replace(from, to)
	}
	return made
}

// span is one transaction on a server's compaction connection.
type span struct {
	began, seen time.Time
	query       string
}

func (s span) looks() bool { return strings.Contains(s.query, "with later as") }

type memory struct {
	at              time.Time
	resident        int64
	heap, allocated uint64
}

// watch samples a server that compacts: the transactions of its compaction connection, and its memory.
type watch struct {
	halt chan struct{}
	done sync.WaitGroup

	mu     sync.Mutex
	spans  []span
	memory []memory
	broken error
}

func (a *app) watch(s *server) *watch {
	w := &watch{halt: make(chan struct{})}
	if !a.timed {
		return w
	}
	// The read of a short history ends within a millisecond or two.
	pace := 200 * time.Microsecond
	if a.long > 0 {
		pace = 10 * time.Millisecond
	}
	pid := s.process.Process.Pid
	w.done.Go(func() {
		conn, err := a.pool.Acquire(context.Background())
		if err != nil {
			w.fail(err)
			return
		}
		defer conn.Release()
		for w.rest(pace) {
			held, err := compactionSpans(conn, s)
			if err != nil {
				w.fail(err)
				continue
			}
			w.mu.Lock()
			for _, now := range held {
				if index := slices.IndexFunc(w.spans, func(known span) bool { return known.began.Equal(now.began) }); index >= 0 {
					w.spans[index] = now
				} else {
					w.spans = append(w.spans, now)
				}
			}
			w.mu.Unlock()
		}
	})
	w.done.Go(func() {
		for w.rest(20 * time.Millisecond) {
			sample, err := a.memoryOf(s, pid)
			if err != nil {
				w.fail(err)
				continue
			}
			w.mu.Lock()
			w.memory = append(w.memory, sample)
			w.mu.Unlock()
		}
	})
	return w
}

func (w *watch) rest(pace time.Duration) bool {
	select {
	case <-w.halt:
		return false
	case <-time.After(pace):
		return true
	}
}

func (w *watch) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.broken = err
}

func (w *watch) end() {
	close(w.halt)
	w.done.Wait()
}

// folds says whether the server reads a history for a compaction now.
func (w *watch) folds(since time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.spans, func(held span) bool {
		return !held.looks() && held.began.After(since) && time.Since(held.seen) < 100*time.Millisecond
	})
}

func compactionSpans(conn *pgxpool.Conn, s *server) ([]span, error) {
	query, err := conn.Query(context.Background(), `
		select xact_start, clock_timestamp(), query from pg_stat_activity
		where datname = current_database() and application_name = $1 and xact_start is not null`, s.name+"/dispatch-compaction")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(query, func(row pgx.CollectableRow) (held span, err error) {
		err = row.Scan(&held.began, &held.seen, &held.query)
		return held, err
	})
}

func (a *app) memoryOf(s *server, pid int) (memory, error) {
	held := memory{at: time.Now()}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return held, err
	}
	var pages int64
	if _, err := fmt.Sscanf(string(status), "%d %d", new(int64), &pages); err != nil {
		return held, fmt.Errorf("read the server's resident memory: %w", err)
	}
	held.resident = pages * int64(os.Getpagesize())
	response, err := a.client.Get(s.figures)
	if err != nil {
		return held, err
	}
	defer response.Body.Close()
	var figures struct {
		Memory struct{ HeapAlloc, TotalAlloc uint64 } `json:"memstats"`
	}
	if err := json.NewDecoder(response.Body).Decode(&figures); err != nil {
		return held, fmt.Errorf("read the server's heap: %w", err)
	}
	held.heap, held.allocated = figures.Memory.HeapAlloc, figures.Memory.TotalAlloc
	return held, nil
}

// reportTimes prints what the last compaction of d since then took. The trigger names when its write
// began, and the transaction before that one on the same connection is its read, which folds the history.
// Each try starts with a look, so a look between the two says that the watch missed the read of this one.
func (a *app) reportTimes(w *watch, d *document, since time.Time, before, after size) {
	time.Sleep(200 * time.Millisecond)
	var began, ended time.Time
	must(a.pool.QueryRow(context.Background(), `
		select began, at from zz_watch.changes where artifact_id = $1 and operation = 'DELETE' and at > $2 order by at desc limit 1`,
		d.artifact, since).Scan(&began, &ended))
	w.mu.Lock()
	spans, samples, broken := slices.Clone(w.spans), slices.Clone(w.memory), w.broken
	w.mu.Unlock()
	if broken != nil {
		a.finding("the watch on the compaction missed a sample: %v", broken)
	}
	var read span
	folds := 0
	for _, held := range spans {
		switch {
		case held.looks():
		case held.began.Equal(began) && held.seen.After(ended):
			ended = held.seen
		case held.began.After(since) && held.began.Before(began):
			folds++
			if held.began.After(read.began) {
				read = held
			}
		}
	}
	if folds == 0 || slices.ContainsFunc(spans, func(held span) bool {
		return held.looks() && held.began.After(read.began) && held.began.Before(began)
	}) {
		a.print("LOG", "%s: the watch missed the read of this compaction, so it has no time", d.name)
		return
	}
	a.compactionsTimed[a.compactorName(d, since)]++
	var base, most memory
	var last uint64
	for _, held := range samples {
		switch {
		case held.at.Before(read.began):
			base = held
		case held.at.Before(ended.Add(100 * time.Millisecond)):
			most.resident, most.heap = max(most.resident, held.resident), max(most.heap, held.heap)
			last = held.allocated
		}
	}
	const mega = 1e6
	a.print("TIME", "%s, compacted by the %s server: %.3f s in all, %.3f s of it the read and the fold, %.3f s the write under the document's lock; "+
		"%d folds since the batch; resident memory %.0f MB before and %.0f MB at most; heap %.0f MB before and %.0f MB at most, %.0f MB allocated; "+
		"%d bytes in %d rows before, %d bytes in %d rows after",
		d.name, a.compactorName(d, since), ended.Sub(read.began).Seconds(), read.seen.Sub(read.began).Seconds(), ended.Sub(began).Seconds(),
		folds, float64(base.resident)/mega, float64(most.resident)/mega, float64(base.heap)/mega, float64(most.heap)/mega,
		(float64(last)-float64(base.allocated))/mega, before.Bytes, before.Rows, after.Bytes, after.Rows)
}

func (a *app) compactorName(d *document, since time.Time) string {
	return strings.TrimSuffix(a.compactedBy(d, since), "/dispatch-compaction")
}

func (a *app) requireMerge(by *server, d *document, before, after size) {
	switch {
	case by == a.release && after.MergeableInFirst <= 0:
		a.finding("%s: the release's compaction left no deleted history to merge, so the release merges it too", d.name)
	case by == a.newer && (before.Mergeable <= 0 || after.MergeableInFirst*10 > before.Mergeable):
		a.finding("%s: the newer server's compaction did not merge the deleted history", d.name)
	}
}

// breakFacts changes one fact of a reading at a time and requires the comparison to find that one.
func (a *app) breakFacts(d *document) {
	got, err := a.view(a.release, d)
	must(err)
	for _, broken := range []struct {
		what   string
		change func(*state) (names string)
	}{
		{"nothing", func(*state) string { return "" }},
		{"one block's id", func(s *state) string {
			held := s.Blocks[2].ID
			s.Blocks[2].ID = "another-block"
			return held
		}},
		{"the block one comment stands in", func(s *state) string {
			s.Comments[1].Block = s.Blocks[0].ID
			return s.Comments[1].ID
		}},
		{"the words one comment's mark covers", func(s *state) string {
			s.Comments[1].MarkWords = "other words"
			return s.Comments[1].ID
		}},
	} {
		facts := d.expected
		facts.Blocks, facts.Comments = slices.Clone(facts.Blocks), slices.Clone(facts.Comments)
		names := broken.change(&facts)
		a.requireFound(d, "with "+broken.what+" changed", names, differences(facts, got), min(1, len(names)))
	}
}

func (a *app) requireFound(d *document, what, names string, found []string, want int) {
	ok := len(found) == want
	for _, difference := range found {
		ok = ok && strings.Contains(difference, names)
	}
	a.print("BROKEN", "%s, %s, the comparison finds %d: %s", d.name, what, len(found), strings.Join(found, "; "))
	if !ok {
		a.finding("%s, %s: the comparison finds %d differences, want %d that name %q", d.name, what, len(found), want, names)
	}
}

// loseAnEdit makes one more edit and requires the comparison to name it in a reading taken before it,
// and in the store once its rows are gone. It ends with both servers stopped.
func (a *app) loseAnEdit() {
	ctx := context.Background()
	heads := map[*document]int64{}
	for _, d := range a.documents {
		earlier, err := a.view(a.release, d)
		must(err)
		var head int64
		must(a.pool.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, d.artifact).Scan(&head))
		heads[d] = head
		a.agentEdits(a.release, d, false)
		a.check("after one more edit", d)
		a.requireFound(d, "in a reading taken before the last edit", ownToken(0, d.own[0]), differences(d.expected, earlier), 2)
	}
	a.stop(a.release)
	for _, d := range a.documents {
		tx, err := a.pool.Begin(ctx)
		must(err)
		removed, err := tx.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version > $2`, d.artifact, heads[d])
		must(err)
		tree, err := storedTree(tx, d)
		must(err)
		must(tx.Rollback(ctx))
		a.requireFound(d, fmt.Sprintf("with the %d rows of the last edit gone from the store", removed.RowsAffected()), ownToken(0, d.own[0]),
			unequal("node of the stored tree", d.expected.Tree, tree), 1)
	}
	a.check("in the store, with both servers stopped", a.documents...)
}

func (a *app) countRows() {
	query, err := a.pool.Query(context.Background(), `
		select artifact_id::text, application, operation, count(*), sum(changed)::bigint from zz_watch.changes group by 1, 2, 3 order by 1, 2, 3`)
	must(err)
	type change struct {
		Artifact, Application, Operation string
		Times, Rows                      int64
	}
	changes, err := pgx.CollectRows(query, pgx.RowToStructByPos[change])
	must(err)
	for _, d := range a.documents {
		for _, held := range changes {
			if held.Artifact != d.artifact {
				continue
			}
			a.print("STORED", "%s: %s by %s, %d times, %d rows", d.name, held.Operation, held.Application, held.Times, held.Rows)
			if d == a.control && held.Operation == "DELETE" && strings.HasPrefix(held.Application, a.newer.name+"/") {
				a.finding("the newer server compacted the control, so it was no control from then on: a fault of this run's timing, not of a document")
			}
		}
	}
}

var (
	logLine    = regexp.MustCompile(`level=(\S+) msg=("(?:[^"\\]|\\.)*"|\S+)`)
	logTrouble = regexp.MustCompile(`(?i)fail|refus|replac|repair|rebuil|\blost\b|never|outside proof schema|cannot (read|place)|no longer admit|without the merge`)
	logSubject = regexp.MustCompile(`(?i)document|\broom|compact|settle`)
	// Lines of a planned stop, and of the indexes that a later pass fills.
	logPlanned = regexp.MustCompile(`(?i)shutdown|other process|another process|reference excerpt|block index|refs forms`)
)

func (a *app) readLogs() {
	logs, err := filepath.Glob(filepath.Join(a.out, "*-server-*.log"))
	must(err)
	for _, name := range logs {
		data, err := os.ReadFile(name)
		must(err)
		lines, trouble := 0, 0
		others := map[string]int{}
		for _, line := range strings.Split(string(data), "\n") {
			lines++
			if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") {
				trouble++
				a.finding("%s: %s", filepath.Base(name), line)
				continue
			}
			held := logLine.FindStringSubmatch(line)
			if held == nil {
				continue
			}
			level, message := held[1], held[2]
			loud := level == "WARN" || level == "ERROR"
			about := logSubject.MatchString(message) ||
				loud && slices.ContainsFunc(a.documents, func(d *document) bool { return strings.Contains(line, d.artifact) })
			switch {
			case about && (level == "ERROR" || (loud || logTrouble.MatchString(message)) && !logPlanned.MatchString(message)):
				trouble++
				if trouble <= 20 {
					a.finding("%s: %s", filepath.Base(name), line)
				}
			case loud:
				others[level+" "+message]++
			}
		}
		for _, message := range slices.Sorted(maps.Keys(others)) {
			a.print("LOG", "%s, not counted, %d times: %s", filepath.Base(name), others[message], message)
		}
		a.print("LOG", "%s: %d lines, %d of them tell of trouble with a document", filepath.Base(name), lines, trouble)
	}
}
