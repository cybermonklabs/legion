package keys

import (
	"context"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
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

// Every record a run writes is read back only under the key it answers. This walks what one run
// put in the store, whatever kinds those are, and gives each key the record of the one after it:
// a kind added later is walked too, so none can be left out of the check. A run that believed any
// of them would differ from a run that reads no store.
func TestNoRecordIsBelievedUnderAnotherRecordsKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := newCheckout(t)
	e := &Engine{Store: st, Analyser: "test"}
	first := byName(c.run(e))
	records := map[string][]byte{}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// A record a run wrote is first opened under a name with a suffix; the record itself is
		// the bare key.
		if name := d.Name(); len(name) == 64 {
			records[name] = b
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) < 4 {
		t.Fatalf("the store holds %d records, too few for this to walk anything", len(records))
	}
	keys := slices.Sorted(maps.Keys(records))
	for i, key := range keys {
		if err := st.Put(context.Background(), key, records[keys[(i+1)%len(keys)]]); err != nil {
			t.Fatal(err)
		}
	}
	kept := byName(c.run(e))
	nothing := *e
	nothing.Fresh = true
	fresh := byName(c.run(&nothing))
	if !maps.Equal(kept, fresh) {
		t.Errorf("with every record under the key of another, the kept run gives %v and a run that reads no store gives %v",
			kept, fresh)
	}
	if !maps.Equal(kept, first) {
		t.Errorf("the keys moved although the tree did not: %v against %v", kept, first)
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
			name: "a record of another package",
			write: func(st store.Store, key string, _ []byte) {
				b, err := encode(&record{Format: recordFormat, Shape: "shape", Summary: &summary.Summary{Format: summary.Format, Path: "example.com/fixture/other"}})
				if err != nil {
					panic(err)
				}
				_ = st.Put(context.Background(), key, b)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t)
			e := engine()
			first := c.run(e)
			keys := recordKeys(t, e, c)
			tc.write(e.Store, keys["example.com/fixture/lib"], nil)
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

// A record of the same package, made before an edit and written under the key the edit gives it,
// is of another question: the run makes the summary again. This is the shape of the fault a
// reviewer found, where a + b and b + a reported one key.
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
	ctx := context.Background()
	bin := c.load(golist.Options{Tags: c.tags})
	r := &run{e: e, bin: bin, own: map[string]bool{}, headers: map[string]string{}, variant: variantOf(bin)}
	if err := r.read(); err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]string{}
	for _, st := range r.states {
		r.lookUp(ctx, fset, st)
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
