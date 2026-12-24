package gosource

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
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
	if want := []string{"main: callbacks[name]", "main: drain", "main: fill", "main: pump"}; !slices.Equal(keys, want) {
		t.Errorf("starts = %q, want %q", keys, want)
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

type Store struct{ Pool *Pool }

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

	"example.test/app/internal/runner"
	"example.test/app/internal/store"
)

var fill = store.Fill

var passes = map[string]func(context.Context){}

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
}

func refuse(ctx context.Context) {
	pass := passes["titles"]
	pass(ctx)
}
`
	root := writeSources(t, map[string]string{
		"cmd/server/main.go": server,
		"internal/store/store.go": `package store

import "context"

type conn interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

type Store struct{ pgx conn }

func Repair(ctx context.Context, s *Store) { s.pgx.Exec(ctx, "update titles set id = 1") }
func Fill(ctx context.Context, s *Store)   { s.pgx.Exec(ctx, "insert into titles values (1)") }
func (s *Store) Prune(ctx context.Context) { s.pgx.Exec(ctx, "delete from titles") }
func (s *Store) Count(ctx context.Context) { s.pgx.Exec(ctx, "select count(*) from titles") }
`,
		"internal/runner/runner.go": `package runner

import "context"

func Every(ctx context.Context, pass func(context.Context)) { pass(ctx) }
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
		"boot: fill (in line)",
		"boot: repair (in line)",
		"boot: runner.Every (in line)",
		"boot: s.Prune (started)",
	}
	if !slices.Equal(found, want) {
		t.Errorf("Calls found %q, want %q", found, want)
	}
	line := strings.Count(server[:strings.Index(server, "\tpass(ctx)")], "\n") + 1
	at := "cmd/server/main.go:" + strconv.Itoa(line) + ": refuse: pass "
	if calls, err := program.Calls("refuse", writes, nil); err == nil || !strings.Contains(err.Error(), at) {
		t.Errorf("a call of a function value read from a map returned %v and the error %v, want an error naming %q", calls, err, at)
	}
}
