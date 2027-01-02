package onesource

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	Rounds   int
	Items    Items
	Idle     time.Duration
	Calm     time.Duration
	Deferred time.Duration
	Looks    time.Duration
	Stay     time.Duration
	Now      func() time.Time
	Family   func(method, path string) Route
	Unknown  []int64
	People   *signin.People
	Restored *Restored
	Again    time.Duration
	Patience time.Duration
	Lacking  bool
	Starts   int

	chosen *Chosen
	stored *Picks
	known  map[Build]*known

	machine  *Machine
	streamed Streamed
}

// Chosen are the items of the lists and the writes, picked once for a copy, before the first write.
type Chosen struct {
	Reader string
	Times  Times
	Asked  []Asked
	Others []Asked
	Stock  Stock

	Sessions []string
}

// Use gives the station the items that an earlier run on a clone of the same copy has chosen, or none.
func (s *Station) Use(picks *Picks) { s.stored, s.chosen, s.known = picks, nil, nil }

// Picks are the items that the station measures.
func (s *Station) Picks() *Picks { return s.stored }

func (s *Station) choice(ctx context.Context, db *pgx.Conn, client *Client) (err error) {
	if s.stored != nil {
		s.chosen, err = s.stored.chosen(ctx, db)
		return err
	}
	var lacks func(list Word)
	if s.Lacking {
		lacks = func(list Word) {
			s.Log.Say("this copy has no row for a list, so the trial leaves it out", Name("list", list))
		}
	}
	if s.chosen, err = choose(ctx, db, client, s.Now(), cmp.Or(s.Stay, AnswersStay), lacks); err != nil {
		return err
	}
	s.stored, err = s.chosen.picks()
	return err
}

const (
	bootWithin    = 30 * time.Minute
	bootPatience  = time.Minute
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
	said func(words string) [][]byte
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
	from := s.logSize(name)
	said := func(words string) [][]byte { return s.logged(name, from, words) }
	process, err := Start(name, s.Dir, s.Program(build), slices.Concat(s.Settings, []string{"DATABASE_URL=" + dsn, "DISPATCH_LISTEN_HOST=127.0.0.1",
		fmt.Sprintf("DISPATCH_PORT=%d", port), "DISPATCH_SERVER_URL=" + base, "DISPATCH_ROLES=" + role, "DISPATCH_MIGRATE_STEP=on", "DISPATCH_VERSION_PASS=off", "DISPATCH_TABLE_COPIES=off"}))
	if err != nil {
		return nil, err
	}
	began, told := time.Now(), Word("")
	ready := func(ctx context.Context) bool {
		waits, up := answers(ctx, base+"/readyz")
		if !up && waits != "" && waits != told && time.Since(began) >= cmp.Or(s.Patience, bootPatience) {
			told = waits
			s.Log.Say("a server waits before it serves", Name("build", Word(build)), Name("for", waits))
		}
		return up
	}
	if err := process.Until(ctx, bootWithin, ready); err != nil {
		stopped := process.Stop()
		s.unready(build, name, from)
		return nil, errors.Join(err, stopped)
	}
	if role != "api" {
		deferred := func(context.Context) bool { return len(said(passDeferred)) > 0 }
		if err := process.Until(ctx, s.Deferred, deferred); err != nil {
			return nil, errors.Join(Fail("the server did not say that it leaves the old versions of documents alone", err), process.Stop())
		}
	}
	return &Serving{Process: process, Base: base, said: said}, nil
}

func freePort(ctx context.Context) (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, Fail("a free port", err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

var prerequisite = regexp.MustCompile(`^(?:(?:pass|migration) [a-z0-9_-]{1,120}|[a-z_]{1,40})$`)

func answers(ctx context.Context, address string) (waits Word, up bool) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusOK {
		return "", true
	}
	var said struct {
		Missing []string `json:"missing"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&said) != nil {
		return "", false
	}
	for i, one := range said.Missing {
		if !prerequisite.MatchString(one) {
			said.Missing[i] = "something else"
		}
	}
	return Word(strings.Join(slices.Compact(said.Missing), ", ")), false
}

func (s *Station) logSize(name Word) int64 {
	file, err := os.Stat(filepath.Join(s.Dir, string(name)+".log"))
	if err != nil {
		return 0
	}
	return file.Size()
}

func (s *Station) logged(name Word, from int64, words string) [][]byte {
	file, err := os.Open(filepath.Join(s.Dir, string(name)+".log"))
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(from, 0); err != nil {
		return nil
	}
	return linesWith(file, words)
}

// Migrate runs the build's migrations.
func (s *Station) Migrate(ctx context.Context, build Build) error {
	for try := 1; ; try++ {
		refused, err := s.migrate(ctx, build)
		if s.Starts = try; err == nil || !refused || try == migrateStarts {
			return err
		}
		s.Log.Say("the migrate step was only refused a lock, so it starts again, as after a deploy", Name("build", Word(build)), Count("start", try+1), Count("at_most", migrateStarts))
		if err := pause(ctx, cmp.Or(s.Again, migrateAgain)); err != nil {
			return err
		}
	}
}

const (
	migrateStarts = 5
	migrateAgain  = 30 * time.Second
)

func (s *Station) migrate(ctx context.Context, build Build) (refused bool, err error) {
	name := "migrate-" + Word(build)
	from := s.logSize(name)
	process, err := Start(name, s.Dir, s.Program(build), append(s.environment(), "PGAPPNAME="+migrating), "migrate")
	if err != nil {
		return false, err
	}
	stop := s.running(ctx, build)
	err = process.Wait(ctx)
	stop()
	if refused = s.told(build, name, from, err != nil); err != nil {
		return refused, err
	}
	return false, s.Knows(ctx, build)
}

func (s *Station) environment() []string {
	return append(slices.Clone(s.Settings), "DATABASE_URL="+s.dsn(), "DISPATCH_SERVER_URL=http://127.0.0.1")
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
	o := &opened{tap: tap, Bench: &Bench{Tap: tap, DB: db, Runs: s.Runs, Rounds: s.Rounds}}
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
			o.Client = s.toOwn("")
		}
		o.Client.Base = o.server.Base
		return nil
	}
	if err := o.Restart(ctx); err != nil {
		return nil, err
	}
	if s.chosen == nil {
		if err := s.choice(ctx, db, o.Client); err != nil {
			return nil, err
		}
		for _, one := range []struct {
			what   Word
			places Places
		}{{"issues", s.chosen.Stock.Issues}, {"documents", s.chosen.Stock.Documents}} {
			s.Log.Say("where the writes go", Name("to", one.what), Count("many", len(one.places.IDs)), Count("rows_of_the_first", one.places.Rows), Count("rows_of_the_largest", one.places.Largest))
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
	o.shop, err = OpenShop(ctx, db, o.Client, s.chosen.Reader, s.chosen.Stock)
	return o, err
}

type noRow struct{ error }

func (n noRow) Unwrap() error { return n.error }

func choose(ctx context.Context, db *pgx.Conn, client *Client, now time.Time, stay time.Duration, lacks func(list Word)) (*Chosen, error) {
	readers, err := column(ctx, db, `select who from (`+ofPeople+`) x order by rows desc, who limit 1`)
	if err != nil {
		return nil, Fail("the person who reads", err)
	}
	if len(readers) == 0 {
		return nil, Refuse("nobody on this copy has signed in and written a comment")
	}
	chosen, taken := &Chosen{Reader: readers[0]}, []string{}
	if chosen.Times, err = ReadTimes(ctx, db, now, stay); err != nil {
		return nil, err
	}
	can, _ := parted(chosen.Reader, chosen.Times, now)
	for _, list := range can {
		if list.Ranked == ofRuns {
			continue
		}
		if list.Ranked == delivered {
			if chosen.Sessions, err = withAnswers(ctx, db, chosen.Times); err != nil {
				return nil, err
			}
		}
		targets, err := list.Pick(ctx, db, client, chosen.Times)
		if _, none := errors.AsType[noRow](err); none && lacks != nil && list.Name != knownSessions {
			lacks(list.Name)
			continue
		}
		if err != nil {
			return nil, err
		}
		if largest := (Asked{list, targets[0]}); lacks != nil && largest.mustShow() {
			rows, _, err := askFor(ctx, client, nil, largest, chosen.Times)
			if err != nil {
				return nil, Fail("the number of rows of "+list.Name, err)
			}
			if rows == 0 {
				lacks(list.Name)
				continue
			}
		}
		for _, target := range targets {
			chosen.Asked = append(chosen.Asked, Asked{list, target})
			taken = append(taken, target.ID)
		}
	}
	for _, list := range Others(chosen.Reader) {
		targets, err := list.Pick(ctx, db, client, chosen.Times)
		if err != nil {
			continue
		}
		for _, target := range targets {
			chosen.Others = append(chosen.Others, Asked{list, target})
			taken = append(taken, target.ID)
		}
	}
	if err := worded(ctx, db, chosen.Others); err != nil {
		return nil, err
	}
	chosen.Stock, err = Stocked(ctx, db, taken)
	return chosen, err
}

func withAnswers(ctx context.Context, db *pgx.Conn, times Times) ([]string, error) {
	delivering, err := withDelivery(ctx, db)
	if err != nil {
		return nil, Fail("the sessions that have answers", err)
	}
	sessions, err := column(ctx, db, `select id from (`+delivering(delivered)+`) x order by rows desc, md5(id) limit 200`, times.Since)
	if err != nil {
		return nil, Fail("the sessions that have answers", err)
	}
	return sessions, nil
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

func parted(reader string, times Times, now time.Time) (can []List, without []Item) {
	for _, list := range Lists(reader) {
		if why := list.Without(times, now); why != "" {
			without = append(without, Item{Subject: string(list.Name), None: why})
			continue
		}
		can = append(can, list)
	}
	return can, without
}

func (s *Station) comparable(only ...Word) (asked []Asked, without []Item) {
	if s.chosen == nil {
		return nil, nil
	}
	_, without = parted(s.chosen.Reader, s.chosen.Times, s.Now())
	asked = slices.DeleteFunc(slices.Clone(s.chosen.Asked), func(one Asked) bool {
		return slices.ContainsFunc(without, func(none Item) bool { return none.Subject == string(one.List.Name) })
	})
	if len(only) > 0 {
		without = nil
	}
	return asked, without
}

func statementOf(name Word) string {
	for _, list := range Lists("") {
		if list.Name == name {
			return list.Statement
		}
	}
	return ""
}

// Alone runs each list and each write of the check on a server that nobody else uses, or only the
// lists that the pass names. With kept sets the first one comes before that server starts anew to learn what each
// of them sends, since it goes on with the plans that its first calls of a write took.
func (s *Station) Alone(ctx context.Context, build Build, pass Pass) (items []Item, err error) {
	o, err := s.open(ctx, build)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, o.close(ctx)) }()
	if !pass.Sets {
		return s.alone(ctx, build, o, pass)
	}
	err = WithoutAutovacuum(ctx, o.DB, func() (err error) {
		if err := Bring(ctx, o.DB, pass.set(0)); err != nil {
			return err
		}
		items, err = s.alone(ctx, build, o, pass)
		return err
	})
	return items, err
}

func (s *Station) calm() *Machine {
	if s.machine == nil && s.Calm > 0 {
		s.machine = &Machine{Takes: func(ctx context.Context) float64 { return speed(ctx, s.Log, s.Database, turnsCalculation) }, Every: machineEvery, Fresh: machineFresh, Within: s.Calm, Log: s.Log}
	}
	return s.machine
}

func (s *Station) alone(ctx context.Context, build Build, o *opened, pass Pass) (items []Item, err error) {
	o.Machine = s.calm()
	if pass.Stored > 0 {
		stored, err := o.holding(ctx, pass.Stored)
		if err != nil {
			return nil, Fail("the short answers that have to stand", err)
		}
		s.Log.Say("the short answers that stand while this build is measured", Name("build", Word(build)), Count("many", stored))
	}
	can, without := s.comparable(pass.Only...)
	answers, err := s.streamed.Take(func(run string) (bool, error) {
		stands, err := column(ctx, o.DB, `select id::text from going_requests where id = $1::uuid`, run)
		return len(stands) > 0, err
	}, func() ([]Target, error) { return o.shop.Answered(ctx, 1) })
	if err != nil {
		return nil, err
	}
	asked := slices.DeleteFunc(withRuns(o.shop.Person, can, answers), func(one Asked) bool { return !s.Items.lists(one.List.Name) })
	without = slices.DeleteFunc(without, func(none Item) bool { return !s.Items.lists(Word(none.Subject)) })
	if len(pass.Only) > 0 {
		asked = slices.DeleteFunc(asked, func(one Asked) bool { return !slices.Contains(pass.Only, one.List.Name) })
	}
	seen, err := o.See(ctx, asked)
	if err != nil {
		return nil, err
	}
	turns := o.Lists(asked, seen)
	if len(pass.Only) > 0 {
		return o.Measure(ctx, turns, pass, nil)
	}
	if s.Items.names(newerAnswer) {
		newer, err := s.newerSent(ctx, o)
		if err != nil {
			return nil, err
		}
		turns = append(turns, o.asksForNewer(newer))
	}
	var ends []Item
	passing := func() error {
		if !s.Items.names(overduePass) {
			return nil
		}
		one, err := s.overdue(ctx, build, o, pass)
		ends = []Item{one}
		return err
	}
	if pass.Answers > 0 {
		if err := passing(); err != nil {
			return nil, err
		}
	}
	for group := range s.chosen.Stock.Alone {
		writes, err := s.writesOf(ctx, o, group)
		if err != nil {
			return nil, err
		}
		turns = append(turns, writes...)
	}
	if items, err = o.Measure(ctx, turns, pass, func(ctx context.Context, group int) ([]*Turn, error) { return s.writesOf(ctx, o, group) }); err != nil {
		return nil, err
	}
	if pass.Answers == 0 {
		if err := passing(); err != nil {
			return nil, err
		}
	}
	left, err := o.shop.Clean(ctx)
	if err != nil {
		s.Log.Say("some of what the writes made is left", Failure("why", err), Count("left", left))
	}
	return slices.Concat(without, items, ends), onDatabase(ctx, s.Database, func(db *pgx.Conn) error { return Untaken(ctx, s.Log, db) })
}

func (s *Station) writesOf(ctx context.Context, o *opened, group int) ([]*Turn, error) {
	like := s.chosen.Stock.Alone[group]
	stand, err := o.shop.Level(ctx, s.Log, o.DB, like)
	if err != nil {
		return nil, err
	}
	writes := Writes()
	if group > 0 {
		writes = slices.DeleteFunc(writes, func(w Write) bool { return w.Once })
	}
	writes = slices.DeleteFunc(writes, func(w Write) bool { return !s.Items.names(w.Name) })
	all := o.shop.Issues
	o.shop.Issues = []string{stand.Issue}
	defer func() { o.shop.Issues = all }()
	turns, err := o.Writes(ctx, o.shop, writes, Item{Item: fmt.Sprintf("open issue #%d", like.Place), Largest: group == 0, Stands: []Stand{stand}}, group)
	if err != nil {
		return nil, err
	}
	for i, write := range writes {
		switch {
		case group > 0 || write.Once:
		case write.Name == writeOnDocument:
			turns[i].item.Smaller = s.chosen.Stock.Documents.smaller()
		default:
			turns[i].item.Smaller = met(like.rows(), s.chosen.Stock.Issues.Largest)
		}
	}
	return turns, nil
}

// Items are the lists and writes of a run of part 3 that measures an open item again, by their names.
// None means all of them. The list of the control always runs, and so does the one that it needs.
type Items []Word

func (i Items) names(name Word) bool { return len(i) == 0 || slices.Contains(i, name) }

func (i Items) String() string {
	names := make([]string, len(i))
	for n, name := range i {
		names[n] = string(name)
	}
	return strings.Join(names, "; ")
}

func (i Items) lists(name Word) bool {
	return i.names(name) || name == ControlSubject || name == knownSessions
}

func (i Items) unknown() (names []string) {
	known := map[Word]bool{newerAnswer: true, overduePass: true}
	for _, list := range Lists("") {
		known[list.Name] = true
	}
	for _, write := range Writes() {
		known[write.Name] = true
	}
	for _, name := range i {
		if !known[name] {
			names = append(names, string(name))
		}
	}
	return names
}

func withRuns(person string, asked []Asked, answers []Target) []Asked {
	asked = slices.Clone(asked)
	for _, list := range Lists(person) {
		if list.Ranked != ofRuns {
			continue
		}
		for _, target := range answers {
			asked = append(asked, Asked{list, target})
		}
	}
	return asked
}

// Streamed is the short answer whose stream each pass of one run reads. A new answer has as many
// sources as the search finds at that moment, so the streams of two answers do not compare builds.
type Streamed struct{ answers []Target }

// Take gives the answer of the pass before while it stands, and asks for a new one otherwise.
func (s *Streamed) Take(stands func(run string) (bool, error), ask func() ([]Target, error)) ([]Target, error) {
	if len(s.answers) > 0 {
		if held, err := stands(s.answers[0].run); err != nil || held {
			return s.answers, err
		}
	}
	answers, err := ask()
	if err == nil {
		s.answers = answers
	}
	return answers, err
}

const (
	newerAnswer Word = "the check for a newer short answer"
	overduePass Word = "the pass that ends overdue short answers"
	liveAnswers      = `select count(*) from graph_nodes where kind = 'interaction' and state <> 'gone' and attributes->>'source' = 'going_requests'`
)

var overAnswers = regexp.MustCompile(`\b(?:` + runsTable + `|going_request_facts)\b`)

func overRuns(sent []Sent, often int) []Sent {
	times, last := map[string]int{}, map[string]Sent{}
	var texts []string
	for _, one := range sent {
		if !overAnswers.MatchString(one.text) || !planned.MatchString(one.text) {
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

// Newer is the statement by which a server asks, while it writes a short answer, whether the person
// has asked for a newer one. It gives an empty value as long as the answer goes on, and no row once the
// server has removed it.
type Newer struct {
	sent Sent
	run  string
}

// NewerIn finds the statement that a server sent so often for this run. Another short answer that still
// goes on asks with the same text.
func NewerIn(sent []Sent, run string, often int) (Newer, error) {
	sent = overRuns(slices.DeleteFunc(slices.Clone(sent), func(one Sent) bool { return !one.names(run) }), often)
	if len(sent) != 1 {
		return Newer{}, Refuse("the server asks in another way for a newer short answer than the program knows")
	}
	return Newer{sent[0], run}, nil
}

func (n Newer) of(run string) Sent { return n.sent.instead(n.run, run) }

// Ask asks for this run and times it. A run that has ended meanwhile shows nothing.
func (n Newer) Ask(ctx context.Context, direct *Direct, run string) (time.Duration, error) {
	value, rows, took, err := direct.First(ctx, n.of(run))
	switch {
	case err != nil:
		return took, err
	case rows != 1:
		return took, Refuse("the short answer that a server asks for is gone")
	case value != "":
		return took, ErrLeftOut
	}
	return took, nil
}

func (s *Station) newerSent(ctx context.Context, o *opened) (newer Newer, err error) {
	var run string
	running := o.Tap.During(func() {
		if run, _, err = o.shop.going(ctx); err == nil {
			err = pause(ctx, runWatched)
		}
	})
	if err == nil {
		newer, err = NewerIn(running, run, oftenInARun)
	}
	if err != nil {
		return newer, Fail(newerAnswer, err)
	}
	return newer, nil
}

func (s *Station) passesSent(ctx context.Context, build Build, o *opened) ([]Sent, error) {
	worker, err := s.Serve(ctx, build, "worker", o.tap.DSN())
	if err != nil {
		return nil, err
	}
	passing := o.Tap.During(func() { err = pause(ctx, workerWatched) })
	if err := errors.Join(err, worker.Stop()); err != nil {
		return nil, err
	}
	passes := overRuns(passing, 1)
	if len(passes) == 0 {
		return nil, Refuse("the server did not send " + overduePass)
	}
	return passes, nil
}

func (o *opened) again(ctx context.Context, turn *Turn, sent []Sent, runs int) (part, error) {
	got, err := o.replayed(ctx, &turn.item, sent, runs)
	got.requests = got.took
	return got, err
}

func (o *opened) asksForNewer(newer Newer) *Turn {
	return &Turn{item: readAlone(newerAnswer), group: ofReads, run: func(ctx context.Context, turn *Turn, runs int) (got part, err error) {
		err = o.whileItGoes(ctx, newer, func(run string) (err error) { got, err = o.again(ctx, turn, []Sent{newer.of(run)}, runs); return err })
		return got, err
	}}
}

func readAlone(name Word) Item {
	return Item{Subject: string(name), Item: "all", Largest: true, Limit: readLimits.P95}
}

const spareAnswers = 30

func (s *Station) overdue(ctx context.Context, build Build, o *opened, pass Pass) (item Item, err error) {
	passes, err := s.passesSent(ctx, build, o)
	if err != nil {
		return item, err
	}
	if passes = slices.DeleteFunc(passes, Sent.ofOneRun); len(passes) == 0 {
		return item, Refuse("each statement of " + overduePass + " names a short answer")
	}
	item = readAlone(overduePass)
	if item.Rows, err = o.holding(ctx, pass.Answers); err != nil {
		return item, Fail("the live short answers", err)
	}
	items, err := o.Measure(ctx, []*Turn{{item: item, group: ofReads, run: func(ctx context.Context, turn *Turn, runs int) (part, error) { return o.again(ctx, turn, passes, runs) }}}, Pass{Sets: pass.Sets}, nil)
	if err != nil {
		return item, err
	}
	return items[0], nil
}

func (o *opened) holding(ctx context.Context, answers int64) (stand int64, err error) {
	count := func() error { return o.DB.QueryRow(ctx, liveAnswers).Scan(&stand) }
	if err := count(); err != nil {
		return 0, err
	}
	if answers == 0 {
		answers = stand + spareAnswers
	}
	for range answers - stand {
		if _, _, err := o.shop.going(ctx); err != nil {
			return 0, err
		}
	}
	err = count()
	return stand, err
}

const goingTries = 5

func (o *opened) whileItGoes(ctx context.Context, newer Newer, do func(run string) error) error {
	for range goingTries {
		run, _, err := o.shop.going(ctx)
		if err != nil {
			return err
		}
		if err := do(run); err != nil {
			return err
		}
		if _, err = newer.Ask(ctx, o.Direct, run); !errors.Is(err, ErrLeftOut) {
			return err
		}
	}
	return Refuse("no short answer went on for as long as the program measured " + newerAnswer)
}
