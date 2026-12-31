package onesource

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// Station runs the servers of one database as processes of this machine.
type Station struct {
	Log      *Log
	Dir      string
	Database *pgx.ConnConfig
	Settings []string
	Program  func(Build) string
	Agent    string
	Runs     int
	Idle     time.Duration
	Handover time.Duration
	Deferred time.Duration
	Now      func() time.Time
	Family   func(method, path string) string
	Unknown  []int64
	People   *signin.People

	chosen *Chosen
	known  map[Build]*known
}

// Chosen are the items of the lists and the writes, picked once for a copy, before the first write.
type Chosen struct {
	Reader string
	Times  Times
	Asked  []Asked
	Issues []string
}

const (
	bootWithin    = 10 * time.Minute
	warmsWithin   = 32 * time.Second
	passDeferred  = "dispatch: version pass deferred"
	followsView   = "ask_follows"
	followsTable  = "ask_followers"
	runsTable     = "going_requests"
	queueTable    = "going_runs"
	workerWatched = 75 * time.Second
	runWatched    = 1500 * time.Millisecond
	oftenInARun   = 3
)

// Serving is one server process.
type Serving struct {
	*Process
	Base string
}

// Serve starts a server of the build in this role, for the database at dsn, and waits until it
// answers.
func (s *Station) Serve(ctx context.Context, build Build, role, dsn string) (*Serving, error) {
	port, err := freePort(ctx)
	if err != nil {
		return nil, err
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	name := Word("dispatch-" + string(build) + "-" + role)
	logged := s.logSize(name)
	process, err := Start(name, s.Dir, s.Program(build), append(slices.Clone(s.Settings), "DATABASE_URL="+dsn, "DISPATCH_LISTEN_HOST=127.0.0.1",
		fmt.Sprintf("DISPATCH_PORT=%d", port), "DISPATCH_SERVER_URL="+base, "DISPATCH_ROLES="+role, "DISPATCH_MIGRATE_STEP=on", "DISPATCH_VERSION_PASS=off", "DISPATCH_FILE_SEARCH=all"))
	if err != nil {
		return nil, err
	}
	if err := process.Until(ctx, bootWithin, func(ctx context.Context) bool { return answers(ctx, base+"/readyz") }); err != nil {
		return nil, errors.Join(err, process.Stop())
	}
	if role != "api" {
		deferred := func(context.Context) bool { return s.logged(name, logged, passDeferred) }
		if err := process.Until(ctx, s.Deferred, deferred); err != nil {
			return nil, errors.Join(Fail("the server did not say that it leaves the old versions of documents alone", err), process.Stop())
		}
	}
	return &Serving{Process: process, Base: base}, nil
}

func freePort(ctx context.Context) (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, Fail("a free port", err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func answers(ctx context.Context, address string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func (s *Station) logSize(name Word) int64 {
	file, err := os.Stat(filepath.Join(s.Dir, string(name)+".log"))
	if err != nil {
		return 0
	}
	return file.Size()
}

func (s *Station) logged(name Word, from int64, words string) bool {
	file, err := os.Open(filepath.Join(s.Dir, string(name)+".log"))
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(from, 0); err != nil {
		return false
	}
	lines := bufio.NewReader(file)
	for {
		line, err := lines.ReadString('\n')
		if strings.Contains(line, words) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// Migrate runs the build's migrations.
func (s *Station) Migrate(ctx context.Context, build Build) error {
	process, err := Start("migrate-"+Word(build), s.Dir, s.Program(build), append(s.environment(), "PGAPPNAME="+migrating), "migrate")
	if err != nil {
		return err
	}
	if err := process.Wait(ctx); err != nil {
		return err
	}
	return s.Knows(ctx, build)
}

func (s *Station) environment() []string {
	return append(slices.Clone(s.Settings), "DATABASE_URL="+s.dsn())
}

// Knows asks a build about each migration that the database has seen.
func (s *Station) Knows(ctx context.Context, build Build) error {
	cmd := exec.CommandContext(ctx, s.Program(build), "versions")
	cmd.Env = s.environment()
	said, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return Fail("asking the build for the migrations that it knows", err)
	}
	return Known(s.Log, string(said), s.Unknown)
}

func (s *Station) dsn() string { return s.Database.ConnString() }

type opened struct {
	*Bench
	server *Serving
	tap    *Tap
	shop   *Shop
	like   Sent
}

func (o *opened) close(ctx context.Context) error {
	o.Direct.Close(ctx)
	var err error
	if o.server != nil {
		err = o.server.Stop()
	}
	o.tap.Close()
	return errors.Join(err, o.DB.Close(ctx))
}

func (s *Station) open(ctx context.Context, build Build) (_ *opened, err error) {
	db, err := pgx.ConnectConfig(ctx, s.Database)
	if err != nil {
		return nil, Fail("connecting to the database", err)
	}
	if _, err := db.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return nil, Fail("the program's own connection", err)
	}
	if err := Named(ctx, db); err != nil {
		return nil, err
	}
	tap, err := OpenTap(ctx, s.Database, NoWarmUp)
	if err != nil {
		return nil, err
	}
	o := &opened{tap: tap, Bench: &Bench{Tap: tap, DB: db, Runs: s.Runs, Handover: s.Handover}}
	defer func() {
		if err != nil {
			err = errors.Join(err, o.close(ctx))
		}
	}()
	o.Restart = func(ctx context.Context) error {
		if o.server != nil {
			if err := o.server.Stop(); err != nil {
				return err
			}
		}
		server, err := s.Serve(ctx, build, "api", tap.DSN())
		o.server = server
		if err != nil {
			return err
		}
		if o.Client == nil {
			o.Client = NewClient("", s.Agent, s.people())
		}
		o.Client.Base = o.server.Base
		return nil
	}
	if err := o.Restart(ctx); err != nil {
		return nil, err
	}
	if s.chosen == nil {
		if s.chosen, err = choose(ctx, db, o.Client, s.Now()); err != nil {
			return nil, err
		}
	}
	o.Times = s.chosen.Times
	if err := o.Listen(ctx, s.Idle); err != nil {
		return nil, err
	}
	if s.Idle > warmsWithin && tap.Edited() == 0 {
		return nil, Refuse("this build picks the lists that it reads at its start in another way than the program knows")
	}
	if o.Direct, err = o.direct(ctx, s.chosen); err != nil {
		return nil, err
	}
	taken := make([]string, 0, len(s.chosen.Asked))
	for _, one := range s.chosen.Asked {
		taken = append(taken, one.Target.ID)
	}
	o.shop, err = OpenShop(ctx, db, o.Client, s.chosen.Reader, taken)
	return o, err
}

func choose(ctx context.Context, db *pgx.Conn, client *Client, now time.Time) (*Chosen, error) {
	readers, err := column(ctx, db, `select who from (`+ofPeople+`) x order by rows desc, who limit 1`)
	if err != nil {
		return nil, Fail("the person who reads", err)
	}
	if len(readers) == 0 {
		return nil, Refuse("nobody on this copy has signed in and written a comment")
	}
	chosen := &Chosen{Reader: readers[0]}
	if chosen.Times, err = ReadTimes(ctx, db, now); err != nil {
		return nil, err
	}
	for _, list := range Lists(chosen.Reader) {
		if list.Ranked == ofRuns {
			continue
		}
		targets, err := list.Pick(ctx, db, client, chosen.Times)
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			chosen.Asked = append(chosen.Asked, Asked{list, target})
		}
	}
	return chosen, nil
}

func (o *opened) direct(ctx context.Context, chosen *Chosen) (*Direct, error) {
	var source string
	if err := o.DB.QueryRow(ctx, `select case when to_regclass('public.`+followsView+`') is null then '`+followsTable+`' else '`+followsView+`' end`).Scan(&source); err != nil {
		return nil, Fail("the source of the follows", err)
	}
	for i, one := range chosen.Asked {
		if one.List.Statement != "" {
			chosen.Asked[i].List.Statement = fmt.Sprintf(statementOf(one.List.Name), source)
		}
	}
	i := slices.IndexFunc(chosen.Asked, func(one Asked) bool { return one.List.Name == knownSessions })
	var err error
	sent := o.own(o.Tap.During(func() { _, _, err = o.ask(ctx, chosen.Asked[i]) }))
	if err != nil {
		return nil, Fail(knownSessions, err)
	}
	like := slices.IndexFunc(sent, func(one Sent) bool { return planned.MatchString(one.text) && !settings.MatchString(one.text) })
	if like < 0 {
		return nil, Refuse("the server sent no statement for the known sessions")
	}
	o.like = sent[like]
	return o.Tap.Direct(ctx, o.like)
}

func statementOf(name Word) string {
	for _, list := range Lists("") {
		if list.Name == name {
			return list.Statement
		}
	}
	return ""
}

// Alone runs each list and each write of the check on a server that nobody else uses.
func (s *Station) Alone(ctx context.Context, build Build) (items []Item, err error) {
	o, err := s.open(ctx, build)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, o.close(ctx)) }()
	asked, err := o.withRuns(ctx, s.chosen.Asked)
	if err != nil {
		return nil, err
	}
	seen, err := o.See(ctx, asked)
	if err != nil {
		return nil, err
	}
	for _, one := range asked {
		item, err := o.List(ctx, one, seen[one.key()])
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	inner, err := s.inner(ctx, build, o)
	if err != nil {
		return nil, err
	}
	items = append(items, inner...)
	all := o.shop.Issues
	places := []int{0}
	if len(all) > 2 {
		places = append(places, len(all)/2)
	}
	for _, place := range places {
		writes := Writes()
		if place > 0 {
			writes = slices.DeleteFunc(writes, func(w Write) bool { return w.Once })
		}
		o.shop.Issues = all[place : place+1]
		written, err := o.Writes(ctx, o.shop, writes, fmt.Sprintf("open issue #%d %s", place+1, all[place]), place == 0)
		if err != nil {
			return nil, err
		}
		items = append(items, written...)
	}
	o.shop.Issues = all
	left, err := o.shop.Clean(ctx)
	if err != nil {
		s.Log.Say("some of what the writes made is left", Failure("why", err), Count("left", left))
	}
	return items, onDatabase(ctx, s.Database, func(db *pgx.Conn) error { return Untaken(ctx, s.Log, db) })
}

func (o *opened) withRuns(ctx context.Context, asked []Asked) ([]Asked, error) {
	asked = slices.Clone(asked)
	for _, list := range Lists(o.shop.Person) {
		if list.Ranked != ofRuns {
			continue
		}
		targets, err := o.shop.Answered(ctx, 1)
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			asked = append(asked, Asked{list, target})
		}
	}
	return asked, nil
}

const (
	newerAnswer Word = "the check for a newer short answer"
	overduePass Word = "the pass that ends overdue short answers"
)

func overRuns(sent []Sent, often int) []Sent {
	times, last := map[string]int{}, map[string]Sent{}
	var texts []string
	for _, one := range sent {
		if !strings.Contains(one.text, runsTable) || !planned.MatchString(one.text) {
			continue
		}
		if times[one.text]++; times[one.text] == often {
			texts = append(texts, one.text)
		}
		last[one.text] = one
	}
	out := make([]Sent, len(texts))
	for i, text := range texts {
		out[i] = last[text]
	}
	return out
}

func (s *Station) innerSent(ctx context.Context, build Build, o *opened) (map[Word][]Sent, error) {
	var err error
	running := o.Tap.During(func() {
		if _, err = o.Client.Do(ctx, post(o.shop.someone(), "/api/v2/going-requests", map[string]string{"words": plainWords})); err == nil {
			err = pause(ctx, runWatched)
		}
	})
	if err != nil {
		return nil, Fail(newerAnswer, err)
	}
	worker, err := s.Serve(ctx, build, "worker", o.tap.DSN())
	if err != nil {
		return nil, err
	}
	passing := o.Tap.During(func() { err = pause(ctx, workerWatched) })
	if err := errors.Join(err, worker.Stop()); err != nil {
		return nil, err
	}
	found := map[Word][]Sent{newerAnswer: overRuns(running, oftenInARun), overduePass: overRuns(passing, 1)}
	for _, name := range []Word{newerAnswer, overduePass} {
		if len(found[name]) == 0 {
			return nil, Refuse("the server did not send " + name)
		}
	}
	return found, nil
}

func (s *Station) inner(ctx context.Context, build Build, o *opened) ([]Item, error) {
	found, err := s.innerSent(ctx, build, o)
	if err != nil {
		return nil, err
	}
	var items []Item
	for _, name := range []Word{newerAnswer, overduePass} {
		item := Item{Subject: string(name), Item: "all", Largest: true, Runs: o.Runs, Limit: readLimits.P95}
		if err := o.Replay(ctx, &item, found[name]); err != nil {
			return nil, err
		}
		item.Request = item.Median
		items = append(items, item)
	}
	return items, nil
}
