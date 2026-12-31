package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// records are files of records in a store, by their names.
type records map[string][]byte

func recordsIn(t *testing.T, store string) records {
	t.Helper()
	dir := filepath.Join(store, "records")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := records{}
	for _, one := range entries {
		if all[one.Name()], err = os.ReadFile(filepath.Join(dir, one.Name())); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

// empty takes all records out of a store, and gives the directory in which they lie.
func empty(t *testing.T, store string) string {
	t.Helper()
	files := filepath.Join(store, "records")
	if err := os.RemoveAll(files); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(files, 0o755); err != nil {
		t.Fatal(err)
	}
	return files
}

// at gives these files as the engine writes them at another millisecond, and the millisecond that they have. The first line
// of a file holds the digest of the rest, which is its name too. The rest begins with the version of the rules, the plug-in
// with its version, and what else says who wrote it. Then comes the millisecond.
func (r records) at(t *testing.T, ms uint64) (out records, was uint64) {
	t.Helper()
	out = records{}
	for name, data := range r {
		first, rest, _ := bytes.Cut(data, []byte("\n"))
		format, digest, _ := bytes.Cut(first, []byte(" "+name))
		if len(digest) != 0 {
			t.Fatalf("the first line of %s is %q", name, first)
		}
		read := rest
		number := func() uint64 {
			n, size := binary.Uvarint(read)
			if size <= 0 {
				t.Fatalf("%s has no number where one is expected", name)
			}
			read = read[size:]
			return n
		}
		text := func() { read = read[number():] }
		number()
		text()
		text()
		for range number() {
			text()
			text()
		}
		before := rest[:len(rest)-len(read)]
		was = number()
		now := slices.Concat(before, binary.AppendUvarint(nil, ms), read)
		sum := sha256.Sum256(now)
		named := hex.EncodeToString(sum[:])
		out[named] = slices.Concat(format, []byte(" "+named+"\n"), now)
	}
	return out, was
}

// Two checkouts use one store, and an engine in each of them writes a record of one test in the same millisecond. The test
// took way A in one and way B in the other. Nobody can say which was the later run, so where one of them is among the last
// runs that count, both are, and an edit of either way runs the test. The engine once took the one whose file has the later
// name, so that in about half of all cases the edit ran nothing.
func anEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTest(t *testing.T, rows share) {
	t.Helper()
	engine := program(t)
	here := only(t, ways)
	there := *here
	there.root = t.TempDir()
	there.write("go.mod", module)
	for name, text := range ways {
		there.write(name, text)
	}
	store := t.TempDir()
	here.kept(engine, store)

	// What a run of the test wrote that took this way.
	ran := func(h *host, way string) records {
		t.Helper()
		h.forced = true
		defer func() { h.forced = false }()
		for range 40 {
			// The record of a run also says what the last ten runs before it used, and one that took the other way is none.
			empty(t, store)
			h.engine(engine, store)
			if h.way(engine, store) == way {
				return recordsIn(t, store)
			}
		}
		t.Fatalf("the test took way %s in none of 40 runs", way)
		return nil
	}
	a, b := ran(here, "A"), ran(&there, "B")
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("the two runs wrote %d and %d files of records, want one each", len(a), len(b))
	}
	for _, one := range []records{a, b} {
		_, was := one.at(t, 0)
		if same, _ := one.at(t, was); !maps.EqualFunc(one, same, bytes.Equal) {
			t.Fatal("this test writes a file of records in another way than the engine")
		}
	}

	name := func(r records) string { return slices.Collect(maps.Keys(r))[0] }
	hour := uint64(time.Now().Add(-time.Hour).UnixMilli())
	// after gives what runs in the first checkout after an edit of this way. Before that the test runs there once more and takes
	// way A, on top of records that took way A too, and of one that took way B so many milliseconds before the oldest of these.
	// With that run the ones of way A are as many as count, so the oldest of them is the last that does.
	after := func(edited string, apart, oldest uint64) []string {
		t.Helper()
		all := records{}
		for i := range uint64(earlierRuns - 1) {
			one, _ := a.at(t, oldest+i)
			maps.Copy(all, one)
		}
		one, _ := b.at(t, oldest-apart)
		maps.Copy(all, one)
		if len(all) != earlierRuns {
			t.Fatalf("%d files of records, want %d", len(all), earlierRuns)
		}
		took := func() bool {
			files := empty(t, store)
			for name, data := range all {
				if err := os.WriteFile(filepath.Join(files, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			here.forced = true
			defer func() { here.forced = false }()
			here.engine(engine, store)
			return here.way(engine, store) == "A"
		}
		for tries := 0; !took(); tries++ {
			if tries == 40 {
				t.Fatal("the test took way A in none of 40 runs")
			}
		}
		if tests, _ := here.engine(engine, store); len(tests) != 0 {
			t.Fatalf("with no edit these ran: %v, so this test would show nothing", tests)
		}
		here.edit("p.go", edited+"() int { return 1 }", edited+"() int { return 2 }")
		defer here.edit("p.go", edited+"() int { return 2 }", edited+"() int { return 1 }")
		tests, _ := here.engine(engine, store)
		return tests
	}
	seen := map[bool]bool{}
	for oldest := hour; len(seen) < 2; oldest++ {
		if oldest == hour+64 {
			t.Fatal("of 64 names of files none came in the other order")
		}
		one, _ := a.at(t, oldest)
		other, _ := b.at(t, oldest)
		order := name(one) < name(other)
		if seen[order] {
			continue
		}
		seen[order] = true
		if row := map[bool]int{false: 0, true: 1}[order]; !rows.has(row) {
			continue
		}
		if tests := after("B", 0, oldest); len(tests) != 1 {
			t.Errorf("the run that took way B has the millisecond of the last run that counts (its name comes first: %v), and an edit of B ran nothing", !order)
		}
		if tests := after("Unused", 0, oldest); len(tests) != 0 {
			t.Errorf("after an edit of what no run used these ran: %v", tests)
		}
	}
	if !rows.has(2) {
		return
	}
	// One millisecond earlier it is no run that counts. So it is the millisecond that decides above.
	if tests := after("B", 1, hour); len(tests) != 0 {
		t.Errorf("only a run before the last ones took way B, and an edit of it ran %v", tests)
	}
}

func TestAnEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTestFirst(t *testing.T) {
	anEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTest(t, share{0, 3})
}

func TestAnEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTestSecond(t *testing.T) {
	anEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTest(t, share{1, 3})
}

func TestAnEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTestThird(t *testing.T) {
	anEditOfWhatOneOfTwoRunsOfOneMillisecondUsedRunsTheTest(t, share{2, 3})
}
