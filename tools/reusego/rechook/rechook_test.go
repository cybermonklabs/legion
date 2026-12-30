package rechook

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

// The hook reads the directory it records into as the process starts, and each test that writes
// gives itself one; this keeps a write that no test meant out of the working directory. It is no
// TestMain, which the repository runs through testwait: under the recorder's setting every package
// outside this one is rewritten to import this one, so this test binary may import none of them.
func init() {
	raw.dir = filepath.Join(os.TempDir(), "rechook-"+strconv.Itoa(os.Getpid()))
}

func recordInto(t *testing.T) func() []map[string]any {
	t.Helper()
	path := t.TempDir() + "/raw.jsonl"
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	raw.mu.Lock()
	previous, stopped := raw.file, raw.stopped
	raw.file, raw.stopped = file, false
	raw.mu.Unlock()
	t.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		file.Close()
		raw.file, raw.stopped = previous, stopped
	})
	return func() []map[string]any {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var lines []map[string]any
		for _, text := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			if text == "" {
				continue
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(text), &line); err != nil {
				t.Fatalf("%s does not parse: %v", text, err)
			}
			lines = append(lines, line)
		}
		return lines
	}
}

func ids(t *testing.T, lines []map[string]any, kind string) []int {
	t.Helper()
	var held []int
	found := false
	for _, line := range lines {
		if line["kind"] == kind {
			held = append(held, decodeIDs(t, line["ids"].(string))...)
			found = true
		}
	}
	if !found {
		t.Fatalf("no %s line in %v", kind, lines)
	}
	slices.Sort(held)
	return slices.Compact(held)
}

func decodeIDs(t *testing.T, encoded string) []int {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var held []int
	last := 0
	for at := 0; at < len(data); {
		delta, size := binary.Uvarint(data[at:])
		if size <= 0 {
			t.Fatalf("%q stops mid-number at byte %d", encoded, at)
		}
		at += size
		last += int(delta)
		held = append(held, last)
	}
	return held
}

func table(t *testing.T, n int) *Pkg {
	t.Helper()
	decls := make([]string, n)
	hashes := make([]string, n)
	for i := range decls {
		decls[i] = "example.com/" + t.Name() + "." + strconv.Itoa(i)
		hashes[i] = strconv.Itoa(i)
	}
	p := Package("example.com/"+t.Name(), decls, hashes, make([]string, len(decls)), 0)
	if p == nil {
		t.Fatal("Package gave no handle while the process records")
	}
	return p
}

func pass() Result { return Pass }

func TestAGoroutineTheTestStartsMarksIntoTheTestsRecord(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	done := Enter(p, "TestChild", pass)
	marked := make(chan struct{})
	go func() {
		p.F(3)
		close(marked)
	}()
	<-marked
	done()

	if got := ids(t, read(), "test"); !slices.Equal(got, []int{p.base + 3}) {
		t.Fatalf("the record holds %v, and the goroutine it started marked %d", got, p.base+3)
	}
}

func TestAGoroutineStartedBeforeTheTestIsNotInItsRecord(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	mark, marked := make(chan int), make(chan struct{})
	go func() {
		for at := range mark {
			p.F(at)
			marked <- struct{}{}
		}
	}()
	t.Cleanup(func() { close(mark) })

	done := Enter(p, "TestElsewhere", pass)
	p.F(1)
	mark <- 2
	<-marked
	done()

	lines := read()
	if got := ids(t, lines, "test"); !slices.Equal(got, []int{p.base + 1}) {
		t.Fatalf("the record holds %v, and the test itself marked only %d", got, p.base+1)
	}
	if got := ids(t, lines, "unattributed"); !slices.Contains(got, p.base+2) {
		t.Fatalf("the marks no record held are %v, and the older goroutine marked %d", got, p.base+2)
	}
}

func TestAGoroutineThatOutlivesItsTestLeavesTheRecord(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	mark, marked := make(chan int), make(chan struct{})
	done := Enter(p, "TestOutlived", pass)
	go func() {
		for at := range mark {
			p.F(at)
			marked <- struct{}{}
		}
	}()
	mark <- 1
	<-marked
	done()
	mark <- 2
	<-marked
	close(mark)

	next := Enter(p, "TestAfter", pass)
	next()

	lines := read()
	if got := ids(t, lines, "test"); !slices.Equal(got, []int{p.base + 1}) {
		t.Fatalf("the record holds %v, and only the mark before its end is the test's", got)
	}
	if got := ids(t, lines, "unattributed"); !slices.Equal(got, []int{p.base + 2}) {
		t.Fatalf("the marks no record held are %v, and the goroutine marked %d after the record ended", got, p.base+2)
	}
}

func TestPprofDoTakesTheRecordAwayForTheRestOfTheTest(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	done := Enter(p, "TestPprofDo", pass)
	p.F(0)
	pprof.Do(context.Background(), pprof.Labels("k", "v"), func(context.Context) { p.F(1) })
	p.F(2)
	done()

	lines := read()
	if got := ids(t, lines, "test"); !slices.Equal(got, []int{p.base}) {
		t.Fatalf("the record holds %v, and only the mark before Do is the test's", got)
	}
	got := ids(t, lines, "unattributed")
	if !slices.Contains(got, p.base+1) || !slices.Contains(got, p.base+2) {
		t.Fatalf("the marks no record held are %v, and Do took both %d and %d", got, p.base+1, p.base+2)
	}
}

func TestASubtestsRecordHoldsItsOwnMarksAndTheOnesAroundIt(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	outer := Enter(p, "TestOuter", pass)
	p.F(0)
	inner := Enter(p, "TestOuter/inner", func() Result { return Fail })
	p.F(1)
	inner()
	p.F(2)
	outer()

	var held [][]int
	results := map[string]string{}
	for _, line := range read() {
		if line["kind"] == "test" {
			held = append(held, decodeIDs(t, line["ids"].(string)))
			results[nameOf(t, line)] = line["result"].(string)
		}
	}
	want := [][]int{{p.base, p.base + 1}, {p.base, p.base + 1, p.base + 2}}
	if len(held) != 2 || !slices.Equal(held[0], want[0]) || !slices.Equal(held[1], want[1]) {
		t.Fatalf("the records hold %v, and want %v: the inner one its own mark with the outer one's before it, and the outer one its own with the inner one's", held, want)
	}
	if results["TestOuter/inner"] != "fail" || results["TestOuter"] != "pass" {
		t.Fatalf("the results are %v, and the inner test failed while the outer one did not", results)
	}
}

func nameOf(t *testing.T, line map[string]any) string {
	t.Helper()
	var parts []string
	for _, part := range line["parts"].([]any) {
		parts = append(parts, part.(string))
	}
	return strings.Join(parts, "/")
}

func TestEveryGoroutineMarksIntoTheRecordItHolds(t *testing.T) {
	read := recordInto(t)
	p := table(t, 64)

	var wg sync.WaitGroup
	for at := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer Enter(p, "TestParallel/"+strconv.Itoa(at), pass)()
			for mark := range 8 {
				p.F(at*8 + mark)
			}
		}()
	}
	wg.Wait()

	held := map[string][]int{}
	for _, line := range read() {
		if line["kind"] == "test" {
			held[nameOf(t, line)] = decodeIDs(t, line["ids"].(string))
		}
	}
	if len(held) != 8 {
		t.Fatalf("%d records, and 8 goroutines each opened one", len(held))
	}
	for at := range 8 {
		want := make([]int, 8)
		for mark := range want {
			want[mark] = p.base + at*8 + mark
		}
		if got := held["TestParallel/"+strconv.Itoa(at)]; !slices.Equal(got, want) {
			t.Fatalf("the record of goroutine %d holds %v, and wants %v", at, got, want)
		}
	}
}

func TestATestLineNamesThePackageOfItsRegistration(t *testing.T) {
	read := recordInto(t)
	p := table(t, 4)

	done := Enter(p, "TestNamed", pass)
	p.F(0)
	done()
	none := Enter(nil, "TestUnnamed", pass)
	none()

	named := map[string]string{}
	for _, line := range read() {
		if line["kind"] == "test" {
			named[nameOf(t, line)] = line["package"].(string)
		}
	}
	if named["TestNamed"] != p.path {
		t.Fatalf("the record of TestNamed names %q, and its package is %q", named["TestNamed"], p.path)
	}
	if named["TestUnnamed"] != "" {
		t.Fatalf("the record of a test of no registration names %q, and it knows no package", named["TestUnnamed"])
	}
}

// A reader of the raw files must be able to tell a declaration that makes an operation Go's test
// logger does not report from one that does not, by the rewriter's own reading rather than its own.
func TestThePackageLineSaysWhichDeclarationsMakeAnUnseenOperation(t *testing.T) {
	read := recordInto(t)
	decls := []string{"example.com/u.Clean", "example.com/u.Locks"}
	p := Package("example.com/u", decls, []string{"c", "l"}, []string{"", "syscall"}, 0)
	if p == nil {
		t.Fatal("Package gave no handle while the process records")
	}
	done := Enter(p, "TestUnseen", pass)
	p.F(1)
	done()
	for _, line := range read() {
		if line["kind"] != "pkg" {
			continue
		}
		got, ok := line["unseen"].([]any)
		if !ok || len(got) != 2 || got[0] != "" || got[1] != "syscall" {
			t.Fatalf("the package line says unseen %v, want one empty and one syscall", line["unseen"])
		}
		return
	}
	t.Fatal("the run wrote no package line")
}

func TestAPackageLineComesBeforeTheFirstLineThatMarksIntoIt(t *testing.T) {
	read := recordInto(t)
	quiet := table(t, 4)
	p := table(t, 4)

	done := Enter(p, "TestLazy", pass)
	p.F(2)
	done()

	lines := read()
	if len(lines) != 2 || lines[0]["kind"] != "pkg" || lines[1]["kind"] != "test" {
		t.Fatalf("the file holds %v, and wants the line of the package marked and nothing of the package no mark names", lines)
	}
	if lines[0]["base"] != float64(p.base) {
		t.Fatalf("the package line gives base %v, and the package marked starts at %d", lines[0]["base"], p.base)
	}
	if quiet.base == p.base {
		t.Fatal("two registrations took one base")
	}
}

func TestAPackageWithADeclarationThatCarriesNoMarkIsNamedWhereNoTestMarksIt(t *testing.T) {
	read := recordInto(t)
	holed := Package("example.com/"+t.Name()+"/holed", []string{"example.com/holed.F"}, []string{"h"}, []string{""}, 2)
	p := table(t, 1)

	for _, name := range []string{"TestFirst", "TestSecond"} {
		done := Enter(p, name, pass)
		p.F(0)
		done()
	}

	var kinds []string
	for _, line := range read() {
		kind := line["kind"].(string)
		if kind == "pkg" && line["path"] == holed.path {
			kind = "holed " + strconv.FormatFloat(line["skipped"].(float64), 'f', -1, 64)
		}
		kinds = append(kinds, kind)
	}
	if want := []string{"holed 2", "pkg", "test", "test"}; !slices.Equal(kinds, want) {
		t.Fatalf("the file holds the lines %q, and wants %q: the package that holds a hole once, before the first test", kinds, want)
	}
}

func TestAProcessThatBeginsNoTestLeavesNoFile(t *testing.T) {
	dir := t.TempDir()
	raw.mu.Lock()
	held, file := raw.dir, raw.file
	raw.dir, raw.file = dir+"/made", nil
	raw.mu.Unlock()
	begun := started.Swap(false)
	t.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		raw.dir, raw.file = held, file
		started.Store(begun)
	})

	p := table(t, 4)
	p.F(0)

	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("%s holds %v (%v), and no test of this process has begun", dir, entries, err)
	}
}

func TestAProcessThatDoesNotRecordHasNoHandleAndMarksNothing(t *testing.T) {
	raw.mu.Lock()
	held := raw.dir
	raw.dir = ""
	raw.mu.Unlock()
	t.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		raw.dir = held
	})

	if Recording() {
		t.Fatal("the process records while no directory is named")
	}
	p := Package("example.com/none", []string{"example.com/none.A"}, []string{"a"}, []string{""}, 0)
	if p != nil {
		t.Fatalf("Package gave the handle %v while the process does not record", p)
	}
	// Another recorder can have put its label there.
	before := getProfLabel()
	done := Enter(p, "TestNothing", func() Result { panic("the result of a test that holds no record") })
	if getProfLabel() != before {
		t.Fatal("a process that does not record put a label on its goroutine")
	}
	p.F(0)
	done()
	if getProfLabel() != before {
		t.Fatal("a process that does not record left another label on its goroutine")
	}
}

func TestAnUnattributedLineHoldsWhatTheOneBeforeItDidNot(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	p.F(0)
	first := Enter(p, "TestFirst", pass)
	first()
	p.F(1)
	p.F(0)
	second := Enter(p, "TestSecond", pass)
	second()

	var held [][]int
	at := map[int]int{}
	for _, line := range read() {
		if line["kind"] != "unattributed" {
			continue
		}
		ids := decodeIDs(t, line["ids"].(string))
		for _, id := range ids {
			if _, twice := at[id]; twice {
				t.Fatalf("declaration %d is in two unattributed lines, and a reader unions them: %v", id, held)
			}
			at[id] = len(held)
		}
		held = append(held, ids)
	}
	line, marked := at[p.base]
	if !marked {
		t.Fatalf("the unattributed lines are %v, and %d ran where no record was held", held, p.base)
	}
	if next, marked := at[p.base+1]; !marked || next <= line {
		t.Fatalf("the unattributed lines are %v, and %d was first marked after %d, so it comes in a later line", held, p.base+1, p.base)
	}
}

// A mark that no record holds counts for every test of the file, so one made while a test runs is
// written there and then. With t.Parallel the test that ends last can be any of them, nothing of
// this package runs as the process ends, and a line that waits for the next test to end can
// therefore wait for a test that never comes.
func TestAMarkOutsideEveryRecordIsWrittenWhileTheTestRuns(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	done := Enter(p, "TestRunning", pass)
	pprof.Do(context.Background(), pprof.Labels("k", "v"), func(context.Context) { p.F(1) })
	if got := ids(t, read(), "unattributed"); !slices.Equal(got, []int{p.base + 1}) {
		t.Fatalf("the file holds %v while the test still runs, and %d was marked where no record was held", got, p.base+1)
	}
	done()
	if got := ids(t, read(), "unattributed"); !slices.Equal(got, []int{p.base + 1}) {
		t.Fatalf("the file holds %v once the test has ended, and such a mark is written once", got)
	}
}

// A mark that loses the race with the end of its test finds the record no longer held. Where that
// test is the last of the process, no later line can carry the mark, so it is written as it lands.
func TestAMarkThatLosesToTheEndOfTheLastTestIsWritten(t *testing.T) {
	read := recordInto(t)
	p := table(t, 8)

	done := Enter(p, "TestLast", pass)
	held := getProfLabel()
	done()
	around := getProfLabel()
	setProfLabel(held)
	p.F(1)
	setProfLabel(around)

	if got := ids(t, read(), "unattributed"); !slices.Equal(got, []int{p.base + 1}) {
		t.Fatalf("the file holds %v, and no test comes after this one to carry %d", got, p.base+1)
	}
}

func TestAnIndexOutsideThePackageMarksNothing(t *testing.T) {
	read := recordInto(t)
	p := table(t, 4)

	done := Enter(p, "TestBeyond", pass)
	p.F(4)
	p.F(-1)
	done()

	if got := ids(t, read(), "test"); len(got) != 0 {
		t.Fatalf("the record holds %v, and both marks are outside the four declarations of the package", got)
	}
}

func TestAFileOfAnEarlierProcessOfTheSameIdIsNotWrittenInto(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/" + strconv.Itoa(os.Getpid()) + ".jsonl"
	if err := os.WriteFile(path, []byte("{\"kind\":\"pkg\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw.mu.Lock()
	heldDir, heldFile, heldStopped := raw.dir, raw.file, raw.stopped
	raw.dir, raw.file, raw.stopped = dir, nil, false
	raw.mu.Unlock()
	t.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		raw.dir, raw.file, raw.stopped = heldDir, heldFile, heldStopped
	})

	p := table(t, 4)
	done := Enter(p, "TestSameID", pass)
	p.F(0)
	done()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "{\"kind\":\"pkg\"}\n" {
		t.Fatalf("%s now holds %q, and it was another process's file", path, data)
	}
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if !raw.stopped {
		t.Fatal("the process records on after it could not make its own file")
	}
}

func TestAFileThatLosesALineIsTakenAway(t *testing.T) {
	read := recordInto(t)
	p := table(t, 4)

	raw.mu.Lock()
	path := raw.file.Name()
	raw.file.Close()
	raw.mu.Unlock()

	done := Enter(p, "TestLost", pass)
	p.F(0)
	done()

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		lines := read()
		t.Fatalf("%s is still there (%v) holding %v, and a line of it was lost", path, err, lines)
	}
	raw.mu.Lock()
	defer raw.mu.Unlock()
	if !raw.stopped {
		t.Fatal("the process records on after a line was lost")
	}
}

func TestTheDeltasRiseFromTheFirstIndex(t *testing.T) {
	for _, held := range []struct {
		ids  []int
		want string
	}{
		{ids: nil, want: ""},
		{ids: []int{0}, want: "AA=="},
		{ids: []int{3, 7, 10}, want: "AwQD"},
		{ids: []int{300}, want: "rAI="},
	} {
		if got := encodeIDs(held.ids); got != held.want {
			t.Fatalf("%v renders as %q, and wants %q", held.ids, got, held.want)
		}
	}
}

func TestALabelOfOtherCodeHoldsNoRecordOfOurs(t *testing.T) {
	foreign := &labels{labelSet: labelSet{list: []label{{labelKey, "elsewhere"}}}}
	if got := ownLabels(unsafe.Pointer(foreign)); got != nil {
		t.Fatalf("a label set made outside this package reads as the record %v", got)
	}
	if got := ownLabels(nil); got != nil {
		t.Fatalf("no label reads as the record %v", got)
	}
	ours := newLabels(nil, "TestOurs", &record{})
	if got := ownLabels(unsafe.Pointer(ours)); got != ours {
		t.Fatalf("a label set of this package's own reads as %v", got)
	}
}

func TestARecordKeepsTheLabelsAroundIt(t *testing.T) {
	recordInto(t)
	pprof.Do(context.Background(), pprof.Labels("beside", "kept", "zz", "last"), func(context.Context) {
		done := Enter(nil, "TestKept", pass)
		defer done()
		var out strings.Builder
		if err := pprof.Lookup("goroutine").WriteTo(&out, 1); err != nil {
			t.Fatal(err)
		}
		want := `# labels: {"beside":"kept", "` + labelKey + `":"TestKept", "zz":"last"}`
		if !strings.Contains(out.String(), want) {
			t.Fatalf("no goroutine of the profile carries %s:\n%s", want, out.String())
		}
	})
}

func BenchmarkFWithARecord(b *testing.B) {
	p := benchPackage(b)
	defer Enter(p, "BenchmarkF", pass)()
	for b.Loop() {
		p.F(0)
	}
}

func BenchmarkFWithNoRecord(b *testing.B) {
	p := benchPackage(b)
	for b.Loop() {
		p.F(0)
	}
}

func BenchmarkFWhileTheProcessDoesNotRecord(b *testing.B) {
	var p *Pkg
	for b.Loop() {
		p.F(0)
	}
}

func benchPackage(b *testing.B) *Pkg {
	b.Helper()
	file, err := os.OpenFile(b.TempDir()+"/raw.jsonl", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		b.Fatal(err)
	}
	raw.mu.Lock()
	previous := raw.file
	raw.file = file
	raw.mu.Unlock()
	b.Cleanup(func() {
		raw.mu.Lock()
		defer raw.mu.Unlock()
		file.Close()
		raw.file = previous
	})
	p := Package("example.com/bench", []string{"example.com/bench.F"}, []string{"f"}, []string{""}, 0)
	if p == nil {
		b.Fatal("Package gave no handle while the process records")
	}
	return p
}
