package mergewindow_test

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	noMirror       = "no trigger keeps the journals equal"
	noUnreadInRuns = "check_run_verdicts refuses action_required"
)

var titles = regexp.MustCompile(` "[^"]*"`)

// unread moves both builds' time on without a new read of GitHub.
func (x *world) unread(d time.Duration) {
	x.h.Clock.Advance(d)
	for _, p := range []*proc{x.a, x.b} {
		p.offset += d
		p.do("advance", d.String())
	}
}

// likeGitHub compares the rows of table with GitHub's last run at each head.
func (x *world) likeGitHub(table string) {
	x.t.Helper()
	for name, head := range x.heads {
		run, found := x.h.GitHub.LatestCheckRun(head)
		if !found {
			x.t.Errorf("GitHub has no run at %s", name)
			continue
		}
		got := x.ask(`select check_run_id || ' ' || conclusion || ' ' || confirmed from `+table+` and head_sha = $1`, head)
		if want := fmt.Sprintf("%d %s true", run.ID, run.Conclusion); got != want {
			x.t.Errorf("%s holds %q for %s, want %q, GitHub's last run", table, got, name, want)
		}
	}
}

// playNotJudged has a publish action_required while GitHub is unread for too long, and b go on from
// there, and then the other way round.
func playNotJudged(t *testing.T, a, b string, migrate bool) *world {
	t.Helper()
	x := lowAndTop(t, a, b, migrate)
	if migrate {
		switch os.Getenv("PROOF_VARIANT") {
		case noMirror:
			x.script(`drop trigger merge_window_verdicts_mirror on merge_window_verdicts; drop trigger check_run_verdicts_mirror on check_run_verdicts;
				drop trigger merge_window_post_attempts_mirror on merge_window_post_attempts; drop trigger check_run_post_attempts_mirror on check_run_post_attempts`)
		case noUnreadInRuns:
			x.script(`alter table check_run_verdicts drop constraint check_run_verdicts_conclusion_check,
				add constraint check_run_verdicts_conclusion_check check (conclusion in ('success', 'failure')) not valid`)
		}
	}
	step := func(p *proc, what string) {
		p.do("pass")
		x.note(what)
	}
	step(x.a, "1 the first build judges")
	x.unread(16 * time.Minute)
	step(x.a, "2 the first build, GitHub unread for 16 minutes")
	held := 0
	for _, head := range x.heads {
		if run, found := x.h.GitHub.LatestCheckRun(head); found && run.Conclusion == "action_required" {
			held++
		}
	}
	rows := x.ask(`select count(*) from merge_window_verdicts where conclusion = 'action_required'`)
	if migrate {
		rows += " and " + x.ask(`select count(*) from check_run_verdicts where conclusion = 'action_required' and check_name = 'merge-window'`)
	}
	t.Logf("NOT JUDGED GitHub holds action_required at %d of %d heads; rows with it: %s", held, len(x.heads), rows)
	if held == 0 {
		t.Error("the build published no action_required, so this play proves nothing")
	}
	step(x.b, "3 the second build, the same facts")
	x.unread(5 * time.Minute)
	step(x.b, "4 the second build, five minutes later")
	x.advance(time.Minute)
	step(x.b, "5 the second build, GitHub read again")
	x.unread(16 * time.Minute)
	step(x.b, "6 the second build, GitHub unread again")
	step(x.a, "7 the first build, the same facts")
	x.advance(time.Minute)
	step(x.a, "8 the first build, GitHub read again")
	step(x.b, "9 the second build, the same facts")
	x.likeGitHub(ofTheWindow[migrate])
	return x
}

// TestGapNotJudged compares each order of the builds with the older build alone before the change.
func TestGapNotJudged(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	var reference *world
	t.Run("before the change", func(t *testing.T) { reference = playNotJudged(t, older, older, false) })
	if reference == nil {
		t.Fatal("no reference")
	}
	for _, c := range []struct{ name, a, b string }{
		{"the older build first", older, head},
		{"the head first", head, older},
		{"the older build alone on the new schema", older, older},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := playNotJudged(t, c.a, c.b, true)
			if len(x.lines) != len(reference.lines) {
				t.Fatalf("%d steps, want %d", len(x.lines), len(reference.lines))
			}
			for n := range x.lines {
				if got, want := titles.ReplaceAllString(x.lines[n], ""), titles.ReplaceAllString(reference.lines[n], ""); got != want {
					t.Errorf("writes %q, want %q as before the change", got, want)
				}
			}
		})
	}
}

// link is one connection of a build through the proxy. Once it is cut, the build sees its end, and
// PostgreSQL does not.
type link struct {
	client, server net.Conn
	cut            atomic.Bool
}

type proxy struct {
	dsn              string
	network, address string
	mu               sync.Mutex
	links            map[string]*link
}

func (x *world) proxied() *proxy {
	x.t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		x.t.Fatal(err)
	}
	x.t.Cleanup(func() { _ = listener.Close() })
	to := x.h.Store.Pool.Config().ConnConfig
	p := &proxy{network: "tcp", address: net.JoinHostPort(to.Host, fmt.Sprint(to.Port)), links: map[string]*link{}}
	if strings.HasPrefix(to.Host, "/") {
		p.network, p.address = "unix", fmt.Sprintf("%s/.s.PGSQL.%d", to.Host, to.Port)
	}
	at, err := url.Parse(x.h.Store.Pool.Config().ConnString())
	if err != nil {
		x.t.Fatal(err)
	}
	at.Host = listener.Addr().String()
	query := at.Query()
	query.Del("host")
	query.Del("port")
	query.Set("sslmode", "disable")
	at.RawQuery = query.Encode()
	p.dsn = at.String()
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go p.carry(client)
		}
	}()
	return p
}

func (p *proxy) carry(client net.Conn) {
	server, err := net.Dial(p.network, p.address)
	if err != nil {
		_ = client.Close()
		return
	}
	l := &link{client: client, server: server}
	go func() {
		_, _ = io.Copy(server, client)
		if !l.cut.Load() {
			_ = server.Close()
		}
	}()
	defer func() { _ = client.Close(); _ = server.Close() }()
	in := bufio.NewReader(server)
	for ready := false; !ready; {
		message := make([]byte, 5)
		if _, err := io.ReadFull(in, message); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(message[1:])-4)
		if _, err := io.ReadFull(in, body); err != nil {
			return
		}
		if message[0] == 'K' {
			p.mu.Lock()
			p.links[fmt.Sprint(binary.BigEndian.Uint32(body))] = l
			p.mu.Unlock()
		}
		ready = message[0] == 'Z'
		if _, err := client.Write(append(message, body...)); err != nil {
			return
		}
	}
	_, _ = io.Copy(client, in)
	if l.cut.Load() {
		_, _ = io.Copy(io.Discard, in)
	}
}

// of is the connection that PostgreSQL's session serves.
func (p *proxy) of(t *testing.T, session string) *link {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.links[session]
	if l == nil {
		t.Fatalf("session %s came by no connection of the proxy, so this play proves nothing", session)
	}
	return l
}

// playStands cuts a's connection after the second statement of its confirmation. PostgreSQL keeps
// that transaction open, with its rows and the window's lease, while a writes the receipt of the
// same attempt through its pool and b passes.
func playStands(t *testing.T, a, b string, migrate bool) (failures int, receipt string) {
	t.Helper()
	x := lowAndTop(t, a, b, migrate)
	between := x.proxied()
	x.a.dsn = between.dsn
	x.a.revive()
	x.lowPasses()
	const at = `create trigger proof_hold after update on %s_post_attempts for each row when (new.head_sha = '%s' and old.unresolved and not new.unresolved) execute function proof_hold();`
	x.script(`create function proof_hold() returns trigger language plpgsql as $$ begin
			if pg_trigger_depth() = 1 then perform pg_advisory_lock_shared(` + holdKey + `); perform pg_advisory_unlock_shared(` + holdKey + `); end if; return null; end $$;
		` + fmt.Sprintf(at, "merge_window", x.heads["low"]) + fmt.Sprintf(at, "check_run", x.heads["low"]))
	own, err := pgxpool.New(t.Context(), x.h.Store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	hold, err := own.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if _, err := hold.Exec(t.Context(), `select pg_advisory_lock(`+holdKey+`)`); err != nil {
		t.Fatal(err)
	}
	x.a.do("bg", "pass")
	session := x.await("the second statement of the confirmation", `select min(l.pid) from pg_locks l where not l.granted and `+onAdvisory+holdKey, some, 20*time.Second)
	lost := between.of(t, session)
	lost.cut.Store(true)
	_ = lost.client.Close()
	if _, err := hold.Exec(t.Context(), `select pg_advisory_unlock(`+holdKey+`)`); err != nil {
		t.Fatal(err)
	}
	x.await("the confirmation's open transaction", `select state from pg_stat_activity where pid = `+session, func(s string) bool { return s == "idle in transaction" }, 5*time.Second)
	from := time.Now()
	waiting := x.await("the receipt behind the confirmation", `select min(pid) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and query like '%received_run_id%' and `+session+` = any(pg_blocking_pids(pid))`, some, 20*time.Second)
	if migrate {
		if got := x.ask(`select string_agg(l.pid::text, ',') from pg_locks l where l.granted and ` + onAdvisory + journalLock); got != waiting {
			t.Errorf("session %q holds the journal's lock, want %q, the receipt's", got, waiting)
		}
	}
	sent, started := x.b.sent.Load(), time.Now()
	x.b.do("pass")
	took := time.Since(started)
	x.note("1 the next build passes while the confirmation stands")
	if n := x.b.sent.Load() - sent; n != 0 {
		t.Errorf("the next build sent %d writes while the other held the lease", n)
	}
	if took > longestWait {
		t.Errorf("the next build's pass took %s", took)
	}
	time.Sleep(time.Until(from.Add(heldPause)))
	stood := x.ask(`select count(*) from pg_stat_activity where pid = `+session) == "1"
	_ = lost.server.Close()
	x.a.do("join")
	t.Logf("STANDS the confirmation stood for %s: %t; the next build's pass took %s", time.Since(from).Round(time.Millisecond), stood, took.Round(time.Millisecond))
	if !stood {
		t.Error("PostgreSQL ended the confirmation's session within that time")
	}
	x.leaseGone()
	x.script(`drop function proof_hold() cascade`)
	receipt = x.ask(`select string_agg(unresolved || ' ' || (received_run_id > 0), ', ' order by id desc) from (select * from merge_window_post_attempts where head_sha = '` + x.heads["low"] + `' order by id desc limit 1) last`)
	x.note("2 the receipt is stored, the confirmation is not")
	x.later(3)
	x.settled(ofTheWindow[migrate])
	failures = x.failuresAtLow()
	for _, p := range []*proc{x.a, x.b} {
		if log := p.log.String(); strings.Contains(log, "40P01") {
			t.Errorf("%s met a deadlock:\n%s", p.name, log)
		}
	}
	t.Logf("STANDS the last attempt at low (unresolved, receipt): %s; GitHub holds %d failures at low", receipt, failures)
	return failures, receipt
}

// TestGapConfirmationStands lets a receipt, which takes the journal's lock, meet the confirmation of
// the same attempt, which takes none, in each order of the builds.
func TestGapConfirmationStands(t *testing.T) {
	older, head := os.Getenv("PROOF_OLDER"), os.Getenv("PROOF_HEAD")
	var failures int
	var receipt string
	if !t.Run("before the change", func(t *testing.T) { failures, receipt = playStands(t, older, older, false) }) {
		return
	}
	for _, c := range []struct{ name, a, b string }{
		{"the head's confirmation stands, the older build goes on", head, older},
		{"the older build's confirmation stands, the head goes on", older, head},
		{"both are the older build", older, older},
		{"both are the head", head, head},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, r := playStands(t, c.a, c.b, true)
			if f != failures || r != receipt {
				t.Errorf("GitHub holds %d failures and the last attempt is %q, want %d and %q as before the change", f, r, failures, receipt)
			}
		})
	}
}
