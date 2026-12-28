package keys

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

func analysed(res *Result) []string {
	out := slices.Clone(res.Analysed)
	slices.Sort(out)
	return out
}

func TestAnEditAnalysesItsPackageAndThoseThatDependOnItAndNoOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		edit     func(c *checkout)
		analysed []string
	}{
		{
			name:     "a comment leaves every package analysed and the shape of none",
			edit:     func(c *checkout) { c.edit("lib/lib.go", "func Add(", "// Add adds.\nfunc Add(") },
			analysed: []string{"example.com/fixture/lib"},
		},
		{
			name: "a function body is in no other package's summary",
			edit: func(c *checkout) {
				c.edit("lib/lib.go", "func Unreached() int { return 1 }", "func Unreached() int { return 2 }")
			},
			analysed: []string{"example.com/fixture/lib"},
		},
		{
			name: "a new declaration changes the shape, so its importers are analysed again",
			edit: func(c *checkout) {
				c.edit("lib/lib.go", "func Unreached()", "func Added() int { return 1 }\n\nfunc Unreached()")
			},
			analysed: []string{"example.com/fixture/app [example.com/fixture/app.test]", "example.com/fixture/lib"},
		},
		{
			name:     "an edit to the test package reaches no other package",
			edit:     func(c *checkout) { c.edit("app/app_test.go", "Sum(1, 2) != 3", "Sum(1, 2) != 4") },
			analysed: []string{"example.com/fixture/app [example.com/fixture/app.test]"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t)
			e := engine()
			first := c.run(e)
			if first.Stats.Analysed < 3 || first.Stats.FromStore != 0 {
				t.Fatalf("the first run analysed %d packages and read %d summaries, want every package analysed and no summary read",
					first.Stats.Analysed, first.Stats.FromStore)
			}
			if kept := c.run(e); len(kept.Analysed) != 0 {
				t.Fatalf("a run that changes nothing analysed %v, want nothing", analysed(kept))
			}
			tc.edit(c)
			kept := c.run(e)
			if got := analysed(kept); !slices.Equal(got, tc.analysed) {
				t.Errorf("the run after the edit analysed %v, want %v", got, tc.analysed)
			}
			if _, rec, _ := shapesOf(t, e, c); len(rec.Shapes) != kept.Stats.Own {
				t.Errorf("after the edit the store keeps %d shapes, want one for each of the %d packages of our own", len(rec.Shapes), kept.Stats.Own)
			}
			fresh := *e
			fresh.Fresh = true
			full := c.run(&fresh)
			if got := changedTests(kept, full); len(got) != 0 {
				t.Errorf("the keys from the store differ from the keys from nothing for %v", got)
			}
			if len(full.Analysed) <= len(kept.Analysed) {
				t.Errorf("the run from nothing analysed %d packages and the run from the store %d, want the first to be the larger",
					len(full.Analysed), len(kept.Analysed))
			}
			if full.Stats.FromStore != 0 {
				t.Errorf("the run from nothing read %d summaries, want none", full.Stats.FromStore)
			}
		})
	}
}

func TestEveryPackageOfTheBinaryIsAnalysedOnceAndThenNoMore(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	first := c.run(e)
	for _, id := range []string{"example.com/fixture/lib", "example.com/fixture/app [example.com/fixture/app.test]", "testing", "fmt"} {
		if !slices.Contains(first.Analysed, id) {
			t.Errorf("the first run did not analyse %s, and nothing in the store covered it", id)
		}
	}
	kept := c.run(e)
	if len(kept.Analysed) != 0 {
		t.Errorf("a second run at the same tree analysed %v, want nothing", analysed(kept))
	}
	if kept.Stats.FromStore != first.Stats.Own {
		t.Errorf("the second run read %d summaries of the %d packages of our own, want one each", kept.Stats.FromStore, first.Stats.Own)
	}
}

// A package that no earlier run of this binary linked has nothing in the store: the first run
// that type-checks a package importing it reads its declarations, which is what gives its
// importer the types, and the run after that reads none. So a run that analyses a package the
// commit did not change is right where the package is new to the binary.
func TestAPackageNewToTheBinaryIsAnalysedOnceAndThenNoMore(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	c.run(e)
	if kept := c.run(e); len(kept.Analysed) != 0 {
		t.Fatalf("a second run at the same tree analysed %v, want nothing", analysed(kept))
	}
	c.edit("app/app.go", `import "example.com/fixture/lib"`, "import (\n\t\"os/exec\"\n\n\t\"example.com/fixture/lib\"\n)")
	c.edit("app/app.go", "func Hello() string { return lib.Say(lib.English{}) }",
		"func Hello() string { return lib.Say(lib.English{}) + exec.ErrNotFound.Error() }")
	added := c.run(e)
	if !slices.Contains(added.Analysed, "os/exec") {
		t.Errorf("the run after the import of os/exec analysed %v, want os/exec among them", analysed(added))
	}
	if again := c.run(e); len(again.Analysed) != 0 {
		t.Errorf("the run after that analysed %v, want nothing", analysed(again))
	}
}

type plant struct {
	kind   string
	record []byte
}

// shelf is a store that gives a run what is planted in place of the first two records of each kind
// that the run asks for, and notes which of those the run makes again.
type shelf struct {
	mu      sync.Mutex
	records map[string][]byte
	plants  map[string]plant
	given   map[string]map[string]bool
}

func (s *shelf) Get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.plants[key]; ok && len(s.given[p.kind]) < 2 {
		if s.given[p.kind] == nil {
			s.given[p.kind] = map[string]bool{}
		}
		if _, before := s.given[p.kind][key]; !before {
			s.given[p.kind][key] = false
			s.records[key] = p.record
		}
	}
	b, ok := s.records[key]
	return b, ok, nil
}

func (s *shelf) Put(_ context.Context, key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[key] = value
	if given := s.given[s.plants[key].kind]; given != nil {
		if _, planted := given[key]; planted {
			given[key] = true
		}
	}
	return nil
}

func opened(t *testing.T, b []byte) (kind, subject string, content json.RawMessage) {
	t.Helper()
	var env struct{ Record json.RawMessage }
	if err := decode(b, &env); err != nil {
		t.Fatalf("the run stored a record that is in no envelope: %v", err)
	}
	var rec struct{ Format, Path string }
	if err := json.Unmarshal(env.Record, &rec); err != nil || rec.Format == "" {
		t.Fatalf("the run stored a record that names no format: %.200s", env.Record)
	}
	return rec.Format, cmp.Or(rec.Path, string(env.Record)), env.Record
}

func storeUses(t *testing.T) (kept, reached int) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				pkg, _ := sel.X.(*ast.Ident)
				switch name := sel.Sel.Name; {
				case name == "keepRecord":
					kept++
				case name == "Get", name == "Put", name == "Store" && (pkg == nil || pkg.Name != "store"):
					reached++
				}
			}
			return true
		})
	}
	return kept, reached
}

// Two builds of the tool ask the same questions of one tree under keys of their own, so every kind
// of record a run keeps is there twice, whatever kinds those are. A record that the run does not
// believe is made again. This test gives auditedC a list of its own, so it runs alone.
func TestNoKindOfRecordIsBelievedUnderAnotherKeyOrInAnotherForm(t *testing.T) {
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{
		"third.go":   "package third\n\n/*\n#include \"one.h\"\nstatic int one(void) { return ONE; }\n*/\nimport \"C\"\n\nimport \"example.com/third/asm\"\n\nfunc N() int { return int(C.one()) + int(asm.N()) }\n",
		"one.h":      "#define ONE 1\n",
		"asm/asm.go": "package asm\n\nfunc N() int64\n",
		"asm/asm.s":  "TEXT \u00b7N(SB),$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
	})
	c := newUser(t, proxy, nil)
	c.set("CGO_ENABLED", "1")
	c.track()
	bin := c.load(golist.Options{})
	i := slices.IndexFunc(bin.Packages, func(p *golist.Package) bool { return p.Path == "example.com/third" })
	saved := auditedC
	t.Cleanup(func() { auditedC = saved })
	auditedC = append(slices.Clone(saved), bin.Packages[i].Module)

	run := func(t *testing.T, analyser string, s *shelf) map[string]string {
		t.Helper()
		return byName(runOn(t, &Engine{Store: s, Analyser: analyser}, bin))
	}
	one, other := &shelf{records: map[string][]byte{}}, &shelf{records: map[string][]byte{}}
	want := run(t, "one build", one)
	for name, key := range want {
		if len(key) != 64 {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}
	run(t, "another build", other)

	type form func(kind, subject, key string, content json.RawMessage) []byte
	twinIn := func(s *shelf) form {
		twins := map[string][]byte{}
		for _, b := range s.records {
			kind, subject, _ := opened(t, b)
			twins[kind+" "+subject] = b
		}
		return func(kind, subject, _ string, _ json.RawMessage) []byte { return twins[kind+" "+subject] }
	}
	holding := func(content string) form {
		return func(_, _, key string, _ json.RawMessage) []byte { return written(t, key, json.RawMessage(content)) }
	}
	example := map[string]json.RawMessage{}
	fromOther := twinIn(other)
	for key, b := range one.records {
		kind, subject, content := opened(t, b)
		if other.records[key] != nil || fromOther(kind, subject, key, content) == nil {
			t.Fatalf("each build should keep this %s record under a key of its own: %.200s", kind, content)
		}
		example[kind] = content
	}
	kinds := slices.Sorted(maps.Keys(example))
	kept, reached := storeUses(t)
	if len(kinds) != kept {
		t.Fatalf("the package keeps records in %d places and this run kept the kinds %v: give each place a kind of its own, and the module above what makes a run keep it", kept, kinds)
	}
	if reached != 4 {
		t.Fatalf("the package names a Store, a Get or a Put %d times, want r.e.Store.Put in keepRecord and r.e.Store.Get in readRecord alone", reached)
	}

	type planting struct {
		analyser string
		sound    *shelf
		form     form
	}
	plantings := map[string]planting{
		"the record of another build":          {"one build", one, twinIn(other)},
		"the record of one build in the other": {"another build", other, twinIn(one)},
		"bytes cut short": {"one build", one, func(_, _, key string, _ json.RawMessage) []byte {
			return one.records[key][:len(one.records[key])/2]
		}},
		"no record":       {"one build", one, holding("null")},
		"an empty record": {"one build", one, holding("{}")},
		"a list":          {"one build", one, holding("[]")},
		"a text":          {"one build", one, holding(`"text"`)},
		"a record of another format": {"one build", one, func(kind, _, key string, content json.RawMessage) []byte {
			return written(t, key, json.RawMessage(strings.Replace(string(content), `"`+kind+`"`, `"`+kind+`0"`, 1)))
		}},
	}
	for step := 1; step < len(kinds); step++ {
		plantings[fmt.Sprintf("a record of another kind, %d", step)] = planting{"one build", one, func(kind, _, key string, _ json.RawMessage) []byte {
			return written(t, key, example[kinds[(slices.Index(kinds, kind)+step)%len(kinds)]])
		}}
	}
	for name, p := range plantings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			planted := &shelf{records: maps.Clone(p.sound.records), plants: map[string]plant{}, given: map[string]map[string]bool{}}
			for key, b := range p.sound.records {
				kind, subject, content := opened(t, b)
				planted.plants[key] = plant{kind, p.form(kind, subject, key, content)}
			}
			if got := run(t, p.analyser, planted); !maps.Equal(got, want) {
				t.Errorf("the run gives %v, want %v", got, want)
			}
			for _, kind := range kinds {
				if len(planted.given[kind]) == 0 {
					t.Errorf("the run asked for no %s record, so this says nothing of that kind", kind)
				}
				for _, madeAgain := range planted.given[kind] {
					if !madeAgain {
						t.Errorf("the run believed what stood under a key of the kind %s", kind)
					}
				}
			}
		})
	}
}

func TestARecordOfAnotherBuildIsNeverRead(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	plain := c.run(e)
	for _, tc := range []struct {
		name string
		opt  golist.Options
	}{
		{name: "another build tag", opt: golist.Options{Tags: []string{"fixturetag"}}},
		{name: "the race detector", opt: golist.Options{Race: true, Env: []string{"CGO_ENABLED=1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			bin, err := golist.Load(ctx, c.dir, c.pkg, c.options(tc.opt))
			if err != nil {
				t.Fatal(err)
			}
			other, err := e.Run(ctx, bin)
			if err != nil {
				t.Fatal(err)
			}
			if len(other.Analysed) == 0 {
				t.Error("the other build read the records of the plain build and analysed nothing, want its own analysis")
			}
			if got := changedTests(plain, other); len(got) == 0 {
				t.Error("the other build gives the plain build's keys, want keys of its own")
			}
		})
	}
}

func TestADamagedOrForeignRecordMakesTheRunAnalyseAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(st store.Store, key string, was []byte)
	}{
		{
			name: "a record that does not decode",
			write: func(st store.Store, key string, _ []byte) {
				_ = st.Put(context.Background(), key, []byte("not a record"))
			},
		},
		{
			name: "a record of another package, with the shape of lib's files",
			write: func(st store.Store, key string, was []byte) {
				var rec record
				if err := decode(was, &envelope{Record: &rec}); err != nil {
					t.Fatal(err)
				}
				rec.Summary.Path = "example.com/fixture/other"
				_ = st.Put(context.Background(), key, written(t, key, rec))
			},
		},
		{
			name: "a record of the package with a shape other than its files give",
			write: func(st store.Store, key string, was []byte) {
				var rec record
				if err := decode(was, &envelope{Record: &rec}); err != nil {
					t.Fatal(err)
				}
				rec.Shape = store.Key("another shape")
				_ = st.Put(context.Background(), key, written(t, key, rec))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t)
			e := engine()
			first := c.run(e)
			keys := recordKeys(t, e, c)
			was, _, err := e.Store.Get(context.Background(), keys["example.com/fixture/lib"])
			if err != nil || was == nil {
				t.Fatalf("the store holds no record of lib: %v", err)
			}
			tc.write(e.Store, keys["example.com/fixture/lib"], was)
			kept := c.run(e)
			if got := analysed(kept); !slices.Contains(got, "example.com/fixture/lib") {
				t.Errorf("after the record of lib was damaged the run analysed %v, want lib among them", got)
			}
			if got := changedTests(first, kept); len(got) != 0 {
				t.Errorf("the keys changed for %v, want the same keys the sound record gave", got)
			}
		})
	}
}

// The record of lib from before an edit answers another question than the one its new key asks:
// believed, it would give a + b and b + a one key.
func TestAnOlderRecordOfThePackageUnderItsNewKeyIsNotBelieved(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	before := c.run(e)
	keys := recordKeys(t, e, c)
	stale, ok, err := e.Store.Get(context.Background(), keys["example.com/fixture/lib"])
	if err != nil || !ok {
		t.Fatalf("the store holds no record of lib: %v", err)
	}
	c.edit("lib/lib.go", "func Add(a, b int) int { return a + b }", "func Add(a, b int) int { return b + a }")
	after := recordKeys(t, e, c)
	if after["example.com/fixture/lib"] == keys["example.com/fixture/lib"] {
		t.Fatal("the edit left the record key of lib as it was, so nothing here can go stale")
	}
	if err := e.Store.Put(context.Background(), after["example.com/fixture/lib"], stale); err != nil {
		t.Fatal(err)
	}
	kept := c.run(e)
	if !slices.Contains(kept.Analysed, "example.com/fixture/lib") {
		t.Error("the run took the record made before the edit, so a + b and b + a report the same key")
	}
	fresh := *e
	fresh.Fresh = true
	if got := changedTests(kept, c.run(&fresh)); len(got) != 0 {
		t.Errorf("the kept run and a run that reads no store differ for %v", got)
	}
	if got := changedTests(before, kept); len(got) == 0 {
		t.Error("the edit moved no key, so this plants nothing")
	}
}

// recordKeys names the store key of each of the checkout's own packages, as a run at the tree as
// it is now would compute it.
func recordKeys(t *testing.T, e *Engine, c *checkout) map[string]string {
	t.Helper()
	bin := c.load(golist.Options{Tags: c.tags})
	r := &run{e: e, bin: bin, own: map[string]bool{}, headers: map[string]string{}, variant: variantOf(bin)}
	if err := r.read(); err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]string{}
	for _, st := range r.states {
		r.keyOf(fset, st, nil)
		if st.pkg.Own {
			out[st.pkg.ID] = st.key
		}
	}
	if len(out) == 0 {
		t.Fatal("the binary has no package of its own, so there is no record to name")
	}
	return out
}

func TestTheAnalysedListNamesEveryPackageTheRunRead(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	first := c.run(e)
	if len(first.Analysed) != first.Stats.Analysed {
		t.Errorf("the run counted %d analysed packages and named %d", first.Stats.Analysed, len(first.Analysed))
	}
	names := map[string]bool{}
	for _, id := range first.Analysed {
		if names[id] {
			t.Errorf("%s is in the analysed list twice", id)
		}
		names[id] = true
	}
	ids := map[string]bool{}
	for _, p := range first.Summaries {
		ids[p.Path] = true
	}
	for path := range ids {
		if !slices.ContainsFunc(first.Analysed, func(id string) bool { return id == path || strings.HasPrefix(id, path+" [") }) {
			t.Errorf("the run summarised %s and does not name it among the packages it analysed", path)
		}
	}
	if got := slices.Sorted(maps.Keys(names)); len(got) == 0 {
		t.Error("the run named no analysed package")
	}
}

// heldReads answers the first read, that of the stored shapes, and holds every read after it until
// the test lets them all go.
type heldReads struct {
	reads   atomic.Int64
	release chan struct{}
}

func (h *heldReads) Get(context.Context, string) ([]byte, bool, error) {
	if h.reads.Add(1) > 1 {
		<-h.release
	}
	return nil, false, nil
}

func (h *heldReads) Put(context.Context, string, []byte) error { return nil }

// A record's key comes from files alone, the package's own and those of what it imports, so a run
// asks for every record at once, twelve at a time, and no read waits for the answer about the
// package below it. Here each of 30 packages imports the one before it.
func TestARunAsksForTheRecordsOfItsPackagesAtOnce(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for i := range 30 {
		src := fmt.Sprintf("package p%d\n\nfunc N() int { return 0 }\n", i)
		if i > 0 {
			src = fmt.Sprintf("package p%d\n\nimport \"example.com/fixture/chain/p%d\"\n\nfunc N() int { return p%[2]d.N() + 1 }\n", i, i-1)
		}
		files[fmt.Sprintf("chain/p%d/p%[1]d.go", i)] = src
	}
	files["chain/p29/p29_test.go"] = "package p29\n\nimport \"testing\"\n\nfunc TestN(t *testing.T) { _ = N() }\n"
	c := newCheckout(t, files)
	c.pkg = "./chain/p29"
	bin := c.load(golist.Options{})
	synctest.Test(t, func(t *testing.T) {
		st := &heldReads{release: make(chan struct{})}
		go (&Engine{Store: st, Analyser: "test", NeedGraph: true}).Run(context.Background(), bin)
		synctest.Wait()
		if got := st.reads.Load() - 1; got != 12 {
			t.Errorf("with no read answered the store holds %d reads, want 12", got)
		}
		close(st.release)
	})
}

// countedReads counts the reads of a run that find nothing.
type countedReads struct {
	store.Store
	misses atomic.Int64
}

func (c *countedReads) Get(ctx context.Context, key string) ([]byte, bool, error) {
	b, ok, err := c.Store.Get(ctx, key)
	if !ok {
		c.misses.Add(1)
	}
	return b, ok, err
}

// Only a package of our own has a summary, so a run at a tree whose records are all stored finds
// each record it asks for.
func TestARunAsksTheStoreOnlyForWhatItCanHold(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	c.run(e)
	counted := *e
	reads := &countedReads{Store: e.Store}
	counted.Store = reads
	kept := c.run(&counted)
	if got := reads.misses.Load(); got != 0 || kept.Stats.FromStore != kept.Stats.Own {
		t.Errorf("the run asked for %d records the store could not hold, and read %d summaries of the %d packages of our own, want none and all",
			got, kept.Stats.FromStore, kept.Stats.Own)
	}
}

// shapesOf gives the store key of the shapes of the checkout's binary, what the store holds under
// it, and the hash of lib's files.
func shapesOf(t *testing.T, e *Engine, c *checkout) (string, *shapesRecord, string) {
	t.Helper()
	r := &run{e: e, bin: c.load(golist.Options{Tags: c.tags}), own: map[string]bool{}, headers: map[string]string{}}
	r.variant = variantOf(r.bin)
	if err := r.read(); err != nil {
		t.Fatal(err)
	}
	var rec shapesRecord
	if !r.readRecord(context.Background(), r.shapesKey(), &rec) {
		t.Fatal("the store holds no shapes of the binary")
	}
	i := slices.IndexFunc(r.states, func(st *pkgState) bool { return st.pkg.Path == "example.com/fixture/lib" })
	return r.shapesKey(), &rec, r.states[i].inputs
}

// A shape is kept under the hash of its package's files, and believed only for that package. A
// wrong shape under the right hash cannot be told from the files without parsing them; it
// disagrees with the shape in lib's summary record, so the run analyses lib and its importer
// again with nothing changed, which a comparison with a run from nothing finds.
func TestAStoredShapeIsBelievedOnlyForItsOwnPackage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		plant    func(*shapeEntry)
		analysed []string
	}{
		{"the shape of another package", func(e *shapeEntry) { e.Path = "example.com/fixture/app" }, []string{"example.com/fixture/lib"}},
		{"another shape under lib's hash", func(e *shapeEntry) { e.Shape = store.Key("another shape") },
			[]string{"example.com/fixture/app [example.com/fixture/app.test]", "example.com/fixture/lib"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t)
			e := engine()
			first := c.run(e)
			key, rec, lib := shapesOf(t, e, c)
			entry := rec.Shapes[lib]
			tc.plant(&entry)
			rec.Shapes[lib] = entry
			if err := e.Store.Put(context.Background(), key, written(t, key, rec)); err != nil {
				t.Fatal(err)
			}
			kept := c.run(e)
			if got := analysed(kept); !slices.Equal(got, tc.analysed) {
				t.Errorf("with nothing changed the run analysed %v, want %v", got, tc.analysed)
			}
			if got := changedTests(first, kept); len(got) != 0 {
				t.Errorf("the keys changed for %v", got)
			}
		})
	}
}
