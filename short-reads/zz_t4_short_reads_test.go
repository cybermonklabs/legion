//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A loading document holds this word, and no other document does. The gate stops each database
// connection of server A on which a stored text with the word arrives.
const t4LoadWord = "HOLDTHISLOADWORD"

const (
	t4Bound    = 2 * time.Second
	t4Deadline = 8 * time.Second
)

type t4Gate struct {
	address string
	target  string
	mu      sync.Mutex
	conns   []net.Conn
	armed   atomic.Bool
	stopped atomic.Int32
	letGo   chan struct{}
	once    sync.Once
}

func t4StartGate(t *testing.T, target string) *t4Gate {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &t4Gate{address: listener.Addr().String(), target: target, letGo: make(chan struct{})}
	t.Cleanup(func() {
		g.release()
		_ = listener.Close()
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, conn := range g.conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			g.mu.Lock()
			g.conns = append(g.conns, client, server)
			g.mu.Unlock()
			go g.pump(server, client, false)
			go g.pump(client, server, true)
		}
	}()
	return g
}

func (g *t4Gate) release() { g.once.Do(func() { close(g.letGo) }) }

func (g *t4Gate) pump(to, from net.Conn, answers bool) {
	defer to.Close()
	defer from.Close()
	plain, encoded := []byte(t4LoadWord), []byte(hex.EncodeToString([]byte(t4LoadWord)))
	buffer := make([]byte, 64<<10)
	var kept []byte
	for {
		n, err := from.Read(buffer)
		if n > 0 {
			if answers && g.armed.Load() {
				seen := append(kept, buffer[:n]...)
				if bytes.Contains(seen, plain) || bytes.Contains(seen, encoded) {
					g.stopped.Add(1)
					<-g.letGo
					g.stopped.Add(-1)
				}
				kept = bytes.Clone(seen[max(0, len(seen)-len(encoded)):])
			}
			if _, err := to.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func t4Start(t *testing.T, pair *dispatchPair, databaseURL string) *dispatchProcess {
	t.Helper()
	proxy := testnats.StartProxy(t, pair.nats)
	p := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		NATSURL: proxy.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey,
		Binary: cmdtest.Build(t, "envoy-dispatch"), ListedSettingsOnly: true,
	})
	pair.proxies[p] = proxy
	p.waitHealthy(t)
	return p
}

type t4Read struct {
	what, id string
	want     []string
	never    []string
}

type t4Answer struct {
	read t4Read
	took time.Duration
	err  error
	text string
}

func t4Get(p *dispatchProcess, read t4Read, deadline time.Duration) t4Answer {
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	began := time.Now()
	answer, err := p.trySendWithin(ctx, http.MethodGet, "/api/v1/artifacts/"+read.id+"/text", "", asUser(dispatchTestLogin))
	got := t4Answer{read: read, took: time.Since(began), err: err}
	if err != nil {
		return got
	}
	var document struct {
		Markdown string `json:"markdown"`
	}
	if answer.status != http.StatusOK {
		got.err = fmt.Errorf("answered %.200s", answer.String())
	} else if err := json.Unmarshal(answer.body, &document); err != nil {
		got.err = err
	}
	got.text = document.Markdown
	return got
}

func (a t4Answer) judge(t *testing.T, round string) {
	t.Helper()
	fault := ""
	switch {
	case a.err != nil:
		fault = a.err.Error()
	case a.took > t4Bound:
		fault = fmt.Sprintf("took more than %v", t4Bound)
	}
	if a.err == nil {
		for _, want := range a.read.want {
			if strings.Count(a.text, want) != 1 {
				fault += fmt.Sprintf(" holds %s %d times, want once;", want, strings.Count(a.text, want))
			}
		}
		for _, never := range a.read.never {
			if strings.Contains(a.text, never) {
				fault += fmt.Sprintf(" holds %s, whose commit failed;", never)
			}
		}
	}
	fmt.Printf("ROW %s | %s | took %d ms | %s\n", round, a.read.what, a.took.Milliseconds(), map[bool]string{true: "ok", false: fault}[fault == ""])
	if fault != "" {
		t.Errorf("%s: %s: after %v: %s", round, a.read.what, a.took, fault)
	}
}

// t4Backends lists the sessions of the two small document pools, by name and state, and counts
// those of the rooms pools that are in a transaction. A process of main adds its identity to the name.
func t4Backends(t *testing.T, pair *dispatchPair) (string, int) {
	t.Helper()
	busy := 0
	if err := pair.database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity where datname = current_database()
		and application_name like 'dispatch-rooms%' and state <> 'idle'`).Scan(&busy); err != nil {
		t.Fatal(err)
	}
	rows, err := pair.database.Pool.Query(context.Background(), `
		select left(application_name, 36) || ' ' || coalesce(state, '-') || ' ' || count(*)::text from pg_stat_activity
		where datname = current_database() and (application_name like 'dispatch-rooms%' or application_name like 'dispatch-document-checks%')
		group by application_name, state order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		all = append(all, line)
	}
	return strings.Join(all, ", "), busy
}

func t4PageHolds(page *statusPeer, word string) bool {
	return bytes.Contains(crdt.EncodeStateAsUpdateV1(page.doc, nil), []byte(word))
}

func t4PageStands(page *statusPeer) bool {
	page.mu.Lock()
	defer page.mu.Unlock()
	return !page.socket.ended
}

func t4AwaitSettled(t *testing.T, pair *dispatchPair, ids []string) {
	t.Helper()
	owed := -1
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if err := pair.database.Pool.QueryRow(context.Background(),
			`select count(*) from doc_settlements_pending where artifact_id::text = any($1)`, ids).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if owed == 0 {
			return
		}
	}
	t.Fatalf("%d documents still owe their save", owed)
}

// Server A answers reads of documents while loads hold every connection of its rooms pool. Both
// servers are the product's own build. Server B stores the commits that A has not heard of.
func TestT4ShortReadsBesideHeldLoads(t *testing.T) {
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	direct := pair.databaseURL(t)
	address, err := url.Parse(direct)
	if err != nil {
		t.Fatal(err)
	}
	gate := t4StartGate(t, address.Host)
	address.Host = gate.address
	pair.b = t4Start(t, pair, direct)
	pair.a = t4Start(t, pair, address.String())
	a, b := pair.a, pair.b

	b.createProject(t, "TFOUR", "Short reads")
	var made []string
	create := func(title, text string) string {
		_, id := b.createIssueIn(t, "TFOUR", title, text+"\n\nIts second paragraph.")
		made = append(made, id)
		return id
	}
	closed := create("closed", "CLOSEDFIRSTTEXT stands here.")
	behind := create("behind", "BEHINDFIRSTTEXT stands here.")
	current := create("current", "CURRENTFIRSTTEXT stands here.")
	var loading []string
	for n := range 5 {
		loading = append(loading, create(fmt.Sprintf("loading %d", n), fmt.Sprintf("%s number %d.", t4LoadWord, n)))
	}

	t4AwaitSettled(t, pair, made)
	t4Get(a, t4Read{what: "the closed document, before its last commit", id: closed, want: []string{"CLOSEDFIRSTTEXT"}, never: []string{"CLOSEDLASTCOMMIT"}}, 30*time.Second).judge(t, "before")
	requireAgentWrite(t, b, closed, "CLOSEDLASTCOMMIT")
	t4AwaitSettled(t, pair, made)

	page := openStatusPeer(t, a, "alice", behind)
	other := openStatusPeer(t, a, "bob", current)
	t4Get(a, t4Read{what: "the closed document, after its last commit", id: closed, want: []string{"CLOSEDLASTCOMMIT"}}, 30*time.Second).judge(t, "before")

	ctx := context.Background()
	if _, err := pair.database.Pool.Exec(ctx, fmt.Sprintf(`
		create function t4_fail_commit() returns trigger language plpgsql as $$
		begin raise exception 'the test fails this commit'; end $$;
		create constraint trigger t4_fail_commit after insert on doc_updates
		deferrable initially deferred for each row when (new.artifact_id in ('%s', '%s', '%s'))
		execute function t4_fail_commit()`, closed, behind, current)); err != nil {
		t.Fatal(err)
	}
	for _, failing := range []struct {
		through    *dispatchProcess
		id, marker string
	}{{b, closed, "CLOSEDFAILEDEDIT"}, {a, behind, "BEHINDFAILEDEDIT"}, {a, current, "CURRENTFAILEDEDIT"}} {
		answer := failing.through.send(t, http.MethodPost, editPath(failing.id), agentEdit(failing.marker), asAgent())
		fmt.Printf("ROW failing edit %s | answered %d %s\n", failing.marker, answer.status, answer.code())
		if answer.status/100 == 2 {
			t.Fatalf("the edit %s was answered %s, want its commit to fail", failing.marker, answer)
		}
	}
	if _, err := pair.database.Pool.Exec(ctx, `drop trigger t4_fail_commit on doc_updates; drop function t4_fail_commit()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	for _, open := range []*statusPeer{page, other} {
		stood := t4PageStands(open)
		if !stood {
			open.reconnect(t, a)
		}
		fmt.Printf("ROW the page of %s after the failed edit | its socket stood %t | connected %t\n", open.login, stood, t4PageStands(open))
	}

	pair.proxies[a].Cut()
	gate.armed.Store(true)
	loads := make(chan t4Answer, len(loading))
	load := func(n int) {
		go func() {
			loads <- t4Get(a, t4Read{what: fmt.Sprintf("loading document %d", n), id: loading[n]}, 50*time.Second)
		}()
	}
	for n := range 4 {
		load(n)
	}
	held := false
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && !held; time.Sleep(20 * time.Millisecond) {
		held = gate.stopped.Load() == 4
	}
	sessions, busy := t4Backends(t, pair)
	fmt.Printf("ROW loads held %d | rooms sessions in a transaction %d of %d | %s\n", gate.stopped.Load(), busy, store.RoomsPoolSize, sessions)
	if !held || busy != store.RoomsPoolSize || store.RoomsPoolSize != 4 {
		t.Fatal("four loads do not hold the whole rooms pool, so nothing here is tested")
	}
	load(4)
	time.Sleep(3 * time.Second)
	sessions, busy = t4Backends(t, pair)
	fmt.Printf("ROW 3 s after the fifth load began | loads held %d | loads answered %d | rooms sessions in a transaction %d | %s\n", gate.stopped.Load(), len(loads), busy, sessions)
	if gate.stopped.Load() != 4 || len(loads) != 0 || busy != store.RoomsPoolSize {
		t.Fatal("the fifth load does not wait for a connection of the rooms pool")
	}
	requireAgentWrite(t, b, behind, "BEHINDNEWESTCOMMIT")

	reads := []t4Read{
		{"a document that is not open", closed, []string{"CLOSEDFIRSTTEXT", "CLOSEDLASTCOMMIT"}, []string{"CLOSEDFAILEDEDIT"}},
		{"an open document a commit behind", behind, []string{"BEHINDFIRSTTEXT", "BEHINDNEWESTCOMMIT"}, []string{"BEHINDFAILEDEDIT"}},
		{"an open document at the head", current, []string{"CURRENTFIRSTTEXT"}, []string{"CURRENTFAILEDEDIT"}},
	}
	answers := make(chan t4Answer, len(reads))
	for _, read := range reads {
		go func() { answers <- t4Get(a, read, t4Deadline) }()
	}
	for range reads {
		(<-answers).judge(t, "together")
	}
	if !t.Failed() {
		for round := range 5 {
			for _, read := range reads {
				t4Get(a, read, t4Deadline).judge(t, fmt.Sprintf("one by one %d", round+1))
			}
		}
	}
	stillHeld, early := gate.stopped.Load(), len(loads)
	sessions, busy = t4Backends(t, pair)
	fmt.Printf("ROW after the reads | loads held %d | loads answered %d | rooms sessions in a transaction %d | %s\n", stillHeld, early, busy, sessions)
	if stillHeld != 4 || early != 0 || busy != store.RoomsPoolSize {
		t.Errorf("after the reads %d loads are held and %d of 5 loads answered, want 4 and 0: the reads did not run beside a full pool", stillHeld, early)
	}
	fmt.Printf("ROW the open page | connected %t | holds the newest commit %t\n", t4PageStands(page), t4PageHolds(page, "BEHINDNEWESTCOMMIT"))
	if t4PageHolds(page, "BEHINDNEWESTCOMMIT") || !t4PageStands(page) {
		t.Error("the open document was not behind at the reads, or its page had gone")
	}

	// The cache of server A does not hold this commit, so its text is a load. It may wait, and it
	// may not answer with the older text.
	requireAgentWrite(t, b, closed, "CLOSEDCOMMITBESIDELOADS")
	late := t4Get(a, t4Read{id: closed}, 3*time.Second)
	fmt.Printf("ROW not open, with a commit made beside the loads | took %d ms | error %v | holds that commit %t\n", late.took.Milliseconds(), late.err, strings.Contains(late.text, "CLOSEDCOMMITBESIDELOADS"))
	if late.err == nil && !strings.Contains(late.text, "CLOSEDCOMMITBESIDELOADS") {
		t.Error("the document that is not open was answered with a text older than the newest stored one")
	}

	gate.armed.Store(false)
	gate.release()
	for range loading {
		got := <-loads
		fmt.Printf("ROW released | %s | took %d ms | error %v | holds its text %t\n", got.read.what, got.took.Milliseconds(), got.err, strings.Contains(got.text, t4LoadWord))
		if got.err != nil || !strings.Contains(got.text, t4LoadWord) {
			t.Errorf("%s after the release: %v", got.read.what, got.err)
		}
	}
	pair.proxies[a].Restore()
}
