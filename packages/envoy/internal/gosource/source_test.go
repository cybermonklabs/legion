package gosource

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func writeSources(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, source := range files {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDirectoryModesPreserveCommentsAndBuildSelection(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{
		"main.go":      "package sample\n//go:embed words.txt\nvar words string\n",
		"other.go":     "//go:build ignore\n\npackage sample\nconst Other = true\n",
		"main_test.go": "package sample\nconst TestOnly = true\n",
	})
	for _, tc := range []struct {
		mode Mode
		want int
	}{{BuildSelected, 1}, {AllNonTest, 2}} {
		files, err := ParseDir(token.NewFileSet(), root, tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != tc.want {
			t.Errorf("mode %d read %d files, want %d", tc.mode, len(files), tc.want)
		}
		if len(files[0].Comments) != 1 || files[0].Comments[0].List[0].Text != "//go:embed words.txt" {
			t.Errorf("mode %d lost the embed directive", tc.mode)
		}
	}
}

func TestSourceErrorsNameTheUnreadFile(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{"broken.go": "package sample\nfunc ("})
	if _, err := ParseDir(token.NewFileSet(), root, AllNonTest); err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Errorf("invalid source returned %v", err)
	}
	if _, err := ParseDir(token.NewFileSet(), filepath.Join(root, "absent"), AllNonTest); err == nil {
		t.Error("missing directory was accepted")
	}
	root = writeSources(t, map[string]string{"broken.go": "//go:build (\n\npackage sample\n"})
	if _, err := ParseDir(token.NewFileSet(), root, BuildSelected); err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Errorf("invalid build constraint returned %v", err)
	}
}

func TestGoroutineStartsFindNamedGoArguments(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{"main.go": `package main
func main() {
	go fill()
	start()
	wg.Go(pump)
	wg.Go(func() { defer cleanup(); drain() })
	go callbacks[name]()
	go func() {
		select {
		case <-done:
			close(ended)
		case <-closed:
			cancel(errClosed)
		}
	}()
}
`})
	fset := token.NewFileSet()
	files, err := ParseDir(fset, root, BuildSelected)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := Starts(fset, files, StartOptions{Goroutines: true})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, start := range starts {
		keys = append(keys, start.Key)
	}
	slices.Sort(keys)
	if want := []string{"main: callbacks[name]", "main: cancel", "main: drain", "main: fill", "main: pump"}; !slices.Equal(keys, want) {
		t.Errorf("starts = %q, want %q", keys, want)
	}
}

func TestStartsLeaveOutTheJobsOfAJobStarter(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{"main.go": `package main
func (r *runner) startJob(id int, fn func()) { go fn() }
func main() {
	runner.startJob(first, func() { go fill() })
	runner.other(second, func() { go drain() })
	go serve()
}
`})
	fset := token.NewFileSet()
	files, err := ParseDir(fset, root, BuildSelected)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		starters []string
		want     []string
	}{
		{[]string{"startJob"}, []string{"main: drain", "main: serve"}},
		{nil, []string{"main: drain", "main: fill", "main: serve", "startJob: fn"}},
	} {
		starts, err := Starts(fset, files, StartOptions{Goroutines: true, JobStarters: c.starters})
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, start := range starts {
			keys = append(keys, start.Key)
		}
		if slices.Sort(keys); !slices.Equal(keys, c.want) {
			t.Errorf("with the job starters %q the starts are %q, want %q", c.starters, keys, c.want)
		}
	}
}

func TestUnresolvedStartsAreErrors(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"wg.Go(func() {})",
		"wg.Go()",
	} {
		fset := token.NewFileSet()
		file, err := ParseFile(fset, "main.go", "package main\nfunc main() {\n"+body+"\n}\n")
		if err != nil {
			t.Fatal(err)
		}
		if starts, err := Starts(fset, []*ast.File{file}, StartOptions{Goroutines: true}); err == nil {
			t.Errorf("unresolved start %q returned %v without an error", body, starts)
		}
	}
}

func TestBackgroundStartsFollowModuleCallsAndDropOnlyProvenJoins(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{
		"cmd/server/main.go": `package main
import "example.test/app/internal/starter"
func main() {
	starter.Start(); starter.Indirect(); starter.Unrelated(); starter.Selected()
	starter.GroupJoined(); starter.DoneJoined(); starter.ChannelJoined()
}
`,
		"internal/starter/starter.go": `package starter
func Start() { wg.Go(pump) }
func Indirect() { Start() }
func Unrelated() { go pump(); <-ready }
func Selected() {
	done := make(chan struct{})
	go func() { close(done) }()
	select { case <-done: case <-stop: }
}
func GroupJoined() { wg.Go(pump); wg.Wait() }
func DoneJoined() { go func() { defer wg.Done(); pump() }(); wg.Wait() }
func ChannelJoined() { done := make(chan struct{}); go func() { close(done) }(); <-done }
func pump() {}
`,
	})
	starts, err := BackgroundStarts(root, "example.test/app", filepath.Join(root, "cmd/server"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, start := range starts {
		keys = append(keys, start.Key)
		if start.Via == "" {
			t.Errorf("%s has no source of its background work", start.Key)
		}
	}
	slices.Sort(keys)
	if want := []string{"main: starter.Indirect", "main: starter.Selected", "main: starter.Start", "main: starter.Unrelated"}; !slices.Equal(keys, want) {
		t.Errorf("starts = %q, want %q", keys, want)
	}
}

func TestProgramCallsFollowTypesFieldsAndInterfacesToTheirEffects(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{
		"cmd/server/main.go": `package main

import (
	"context"
	"os"

	"example.test/app/internal/loops"
	"example.test/app/internal/runner"
	"example.test/app/internal/store"
)

type pass struct {
	name string
	run  func(context.Context, *store.Store)
}

var passes = [...]pass{
	{name: "titles", run: func(ctx context.Context, s *store.Store) { s.FillTitles(ctx) }},
	{name: "nothing", run: func(ctx context.Context, s *store.Store) { s.Count(ctx) }},
}

type state struct {
	store  *store.Store
	reader store.Reader
}

func boot(s *state) {
	ctx := context.Background()
	s.open(ctx)
	for _, p := range passes {
		p.run(ctx, s.store)
	}
	runner.Every(ctx, func(ctx context.Context) { s.store.Prune(ctx) })
	s.reader.Read(ctx)
	go loops.Run(ctx, s.store)
	go s.store.FillTitles(ctx)
}

func (s *state) open(ctx context.Context) {
	database := s.store
	database.Migrate(ctx)
	database.Count(ctx)
	database.Retitle(ctx)
	database.Recount(ctx)
	database.FillFromBuilder(ctx)
	database.FillHeld(ctx)
	database.CountHeld(ctx)
	database.FillKept(ctx)
	database.FindTitle(ctx, os.Args[1])
	database.Matches(os.Args[1])
}
`,
		"internal/store/store.go": `package store

import "context"

type conn interface {
	Exec(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) error
}

type Pool struct{ pgx conn }

func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) error {
	bound := sql
	return p.pgx.QueryRow(ctx, bound, args...)
}

type held struct {
	pgx conn
	sql string
}

func (h held) query(ctx context.Context) error { return h.pgx.QueryRow(ctx, h.sql) }

type kept struct{ sql string }

func (k kept) query(ctx context.Context, p *Pool) error {
	statement := k.sql
	return p.QueryRow(ctx, statement)
}

func (p *Pool) hold(sql string) held { return held{pgx: p.pgx, sql: sql} }

func (p *Pool) QueryHeld(ctx context.Context, sql string) error { return p.hold(sql).query(ctx) }

type Store struct{ Pool *Pool }

func (s *Store) FillHeld(ctx context.Context)  { s.Pool.QueryHeld(ctx, "insert into titles values (4)") }
func (s *Store) CountHeld(ctx context.Context) { s.Pool.QueryHeld(ctx, "select count(*) from titles") }

func (s *Store) FillKept(ctx context.Context) { s.keep(ctx, "insert into titles values (5)") }

func (s *Store) keep(ctx context.Context, sql string) { kept{sql: sql}.query(ctx, s.Pool) }

type title struct{ word string }

func (s *Store) FindTitle(ctx context.Context, word string) { s.find(ctx, title{word: word}) }

func (s *Store) find(ctx context.Context, t title) {
	word := t.word
	s.Pool.QueryRow(ctx, "select id from titles where word = '"+word+"'")
}

func (s *Store) Matches(word string) bool { return title{word: word} == title{word: "door"} }

func (s *Store) LockTitle(ctx context.Context, t title) { s.lock(ctx, t.word) }

func (s *Store) lock(ctx context.Context, word string) {
	s.Pool.QueryRow(ctx, "select pg_advisory_lock(hashtext('"+word+"'))")
}

func (s *Store) Migrate(ctx context.Context)    { s.Pool.pgx.Exec(ctx, "create table titles (id int)") }
func (s *Store) FillTitles(ctx context.Context) { s.Pool.QueryRow(ctx, "insert into titles values (1) returning id") }
func (s *Store) Count(ctx context.Context)      { s.Pool.QueryRow(ctx, "select count(*) from titles") }
func (s *Store) Prune(ctx context.Context)      { s.Pool.pgx.Exec(ctx, "delete from titles") }

func (s *Store) run(ctx context.Context, statement string) { s.Pool.QueryRow(ctx, statement) }

func (s *Store) Retitle(ctx context.Context) { s.run(ctx, "update titles set id = 2") }
func (s *Store) Recount(ctx context.Context) { s.run(ctx, "select count(*) from titles") }

func titlesInsert(table string) string { return "insert into " + table + " values (3)" }

func (s *Store) FillFromBuilder(ctx context.Context) {
	statement := titlesInsert("titles")
	s.run(ctx, statement)
}

type Reader interface{ Read(context.Context) }

type tableReader struct{ s *Store }

func (r tableReader) Read(ctx context.Context) { r.s.Prune(ctx) }
`,
		"internal/runner/runner.go": `package runner

import "context"

func Every(ctx context.Context, pass func(context.Context)) {
	for ctx.Err() == nil {
		pass(ctx)
	}
}
`,
		"internal/loops/loops.go": `package loops

import (
	"context"

	"example.test/app/internal/store"
)

func Run(ctx context.Context, s *store.Store) { Loop(ctx, func(ctx context.Context) { s.Prune(ctx) }) }

func Loop(ctx context.Context, pass func(context.Context)) {
	for ctx.Err() == nil {
		pass(ctx)
	}
}
`,
	})
	program, err := LoadProgram(root, "example.test/app", filepath.Join(root, "cmd/server"))
	if err != nil {
		t.Fatal(err)
	}
	writes := Statements{
		Slots: map[string]int{"Exec": 1, "QueryRow": 1},
		Judge: func(text string) bool {
			return strings.Contains(text, "insert") || strings.Contains(text, "update") || strings.Contains(text, "delete") || strings.Contains(text, "create")
		},
	}
	loop := "example.test/app/internal/loops.Loop"
	calls, err := program.Calls("boot", writes, []string{loop})
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, call := range calls {
		kind := "in line"
		if call.Started {
			kind = "started"
		}
		if call.Effect == "" {
			t.Errorf("%s at %s reaches no write: %v", call.Key, call.At, call.Reaches)
		}
		if _, ok := call.Reaches[loop]; ok {
			kind += ", reaching loops.Loop"
		}
		found = append(found, call.Key+" ("+kind+")")
	}
	slices.Sort(found)
	want := []string{
		"boot: loops.Run (started, reaching loops.Loop)",
		"boot: runner.Every (in line)",
		"boot: s.reader.Read (in line)",
		"boot: s.store.FillTitles (started)",
		"open: database.FillFromBuilder (in line)",
		"open: database.FillHeld (in line)",
		"open: database.FillKept (in line)",
		"open: database.Migrate (in line)",
		"open: database.Retitle (in line)",
		"passes[titles].run: s.FillTitles (in line)",
	}
	if !slices.Equal(found, want) {
		t.Errorf("Calls found %q, want %q", found, want)
	}
	if calls, err := program.Calls("absent", writes, nil); err == nil {
		t.Errorf("an entry the package does not declare returned %v without an error", calls)
	}
	if calls, err := program.Calls("boot", writes, []string{"example.test/app/internal/loops.Gone"}); err == nil {
		t.Errorf("a target the program does not declare returned %v without an error", calls)
	}
}

func TestProgramCallsFollowFunctionValuesAndRefuseOnesTheyCannotFollow(t *testing.T) {
	t.Parallel()
	server := `package main

import (
	"context"
	"sync"

	"example.test/app/internal/runner"
	"example.test/app/internal/store"
)

var fill = store.Fill

var passes = map[string]func(context.Context){}

var hooks map[string]any

type group struct{}

func (group) Go(f func()) {}

func pruner(s *store.Store) func(context.Context) { return s.Prune }

func repairer(s *store.Store) func(context.Context) {
	store.Repair(context.Background(), s)
	return s.Prune
}

func closer(s *store.Store) func() { return sync.OnceFunc(s.Close) }

func starter(s *store.Store) func() {
	store.Fill(context.Background(), s)
	return func() { s.Prune(context.Background()) }
}

func steps(s *store.Store) []func(context.Context) { return []func(context.Context){s.Count, s.Prune} }

func ordered(s *store.Store) []func(context.Context) {
	store.Repair(context.Background(), s)
	return []func(context.Context){s.Count, s.Prune}
}

func boot(s *store.Store) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repair := store.Repair
	repair(ctx, s)
	prune := s.Prune
	runner.Every(ctx, prune)
	start := func(ctx context.Context) { s.Prune(ctx) }
	go start(ctx)
	fill(ctx, s)
	count := s.Count
	count(ctx)
	trim := pruner(s)
	trim(ctx)
	repairer(s)(ctx)
	runner.Each(ctx, pruner(s))
	stop := closer(s)
	stop()
	var tasks group
	tasks.Go(starter(s))
	_, end := s.Begin(ctx)
	end()
	for _, step := range steps(s) {
		step(ctx)
	}
	ordered(s)[1](ctx)
	passes["prune"] = s.Prune
	drop := passes["prune"]
	drop(ctx)
	queue := make(chan func(context.Context), 1)
	queue <- s.Prune
	next := <-queue
	next(ctx)
	lanes := s.Lanes()
	lanes(ctx)
}

func refuse(ctx context.Context, s *store.Store) {
	pass := hooks["titles"].(func(context.Context))
	pass(ctx)
	s.Pass("titles")(ctx)
	s.Passes()[0](ctx)
}
`
	storeSource := `package store

import "context"

type conn interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

type Store struct {
	pgx   conn
	hooks map[string]any
}

func Repair(ctx context.Context, s *Store) { s.pgx.Exec(ctx, "update titles set id = 1") }
func Fill(ctx context.Context, s *Store)   { s.pgx.Exec(ctx, "insert into titles values (1)") }
func (s *Store) Prune(ctx context.Context) { s.pgx.Exec(ctx, "delete from titles") }
func (s *Store) Count(ctx context.Context) { s.pgx.Exec(ctx, "select count(*) from titles") }
func (s *Store) Close()                    { s.pgx.Exec(context.Background(), "delete from sessions") }

func (s *Store) Pass(name string) func(context.Context) {
	return s.hooks[name].(func(context.Context))
}

func (s *Store) Passes() []func(context.Context) {
	return s.hooks["all"].([]func(context.Context))
}

type lane struct{ queue []func(context.Context) }

func (l *lane) push(work func(context.Context)) { l.queue = append(l.queue, work) }

func (l *lane) pop() func(context.Context) {
	work := l.queue[0]
	l.queue[0] = nil
	l.queue = l.queue[1:]
	return work
}

func (l *lane) run(ctx context.Context) {
	for len(l.queue) > 0 {
		work := l.pop()
		work(ctx)
	}
}

func (s *Store) Lanes() func(context.Context) {
	l := &lane{}
	l.push(func(ctx context.Context) { s.Prune(ctx) })
	return l.run
}

type shown struct{ context.Context }

func (s *Store) Begin(ctx context.Context) (context.Context, context.CancelFunc) {
	return shown{ctx}, s.Close
}
`
	root := writeSources(t, map[string]string{
		"cmd/server/main.go":      server,
		"internal/store/store.go": storeSource,
		"internal/runner/runner.go": `package runner

import "context"

func Every(ctx context.Context, pass func(context.Context)) { pass(ctx) }

func Each(ctx context.Context, pass func(context.Context)) { pass(ctx) }
`,
	})
	program, err := LoadProgram(root, "example.test/app", filepath.Join(root, "cmd/server"))
	if err != nil {
		t.Fatal(err)
	}
	writes := Statements{
		Slots: map[string]int{"Exec": 1},
		Judge: func(text string) bool {
			return strings.Contains(text, "insert") || strings.Contains(text, "update") || strings.Contains(text, "delete")
		},
	}
	calls, err := program.Calls("boot", writes, nil)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, call := range calls {
		kind := "in line"
		if call.Started {
			kind = "started"
		}
		found = append(found, call.Key+" ("+kind+")")
	}
	slices.Sort(found)
	want := []string{
		"boot: drop (in line)",
		"boot: end (in line)",
		"boot: fill (in line)",
		"boot: lanes (in line)",
		"boot: next (in line)",
		"boot: ordered()[1] (in line)",
		"boot: repair (in line)",
		"boot: repairer() (in line)",
		"boot: runner.Each (in line)",
		"boot: runner.Every (in line)",
		"boot: s.Begin (in line)",
		"boot: s.Lanes (in line)",
		"boot: s.Prune (started)",
		"boot: step (in line)",
		"boot: stop (in line)",
		"boot: trim (in line)",
		"closer: sync.OnceFunc (in line)",
		"ordered: store.Repair (in line)",
		"repairer: store.Repair (in line)",
		"starter: s.Prune (started)",
		"starter: store.Fill (in line)",
	}
	if !slices.Equal(found, want) {
		t.Errorf("Calls found %q, want %q", found, want)
	}
	lineOf := func(source, text string) string {
		return strconv.Itoa(strings.Count(source[:strings.Index(source, text)], "\n") + 1)
	}
	_, err = program.Calls("refuse", writes, nil)
	for _, at := range []string{
		"cmd/server/main.go:" + lineOf(server, "\tpass(ctx)") + ": refuse: pass ",
		"cmd/server/main.go:" + lineOf(server, "\ts.Pass(") + ": refuse: s.Pass(",
		"cmd/server/main.go:" + lineOf(server, "\ts.Passes()[0]") + ": refuse: s.Passes()[0]",
	} {
		if err == nil || !strings.Contains(err.Error(), at) {
			t.Errorf("Calls of refuse answered the error %v, want an error naming %q", err, at)
		}
	}
	for _, value := range []string{"\treturn s.hooks[name]", "\treturn s.hooks[\"all\"]"} {
		returned := regexp.MustCompile(`\binternal/store/store\.go:` + lineOf(storeSource, value) + `\b`)
		if err == nil || !returned.MatchString(err.Error()) {
			t.Errorf("Calls of refuse answered the error %v, want an error naming the returned value at %s", err, returned)
		}
	}
}
