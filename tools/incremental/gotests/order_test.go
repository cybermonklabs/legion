package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Each test of this project writes when it begins and when it ends.
var orderly = map[string]string{
	"b_test.go": `package project

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func says(name string) func() {
	say := func(what string) {
		f, err := os.OpenFile(os.Getenv("ORDER"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			panic(err)
		}
		defer f.Close()
		fmt.Fprintln(f, name, what)
	}
	say("begins")
	time.Sleep(300 * time.Millisecond)
	return func() { say("ends") }
}

func TestZ(t *testing.T)     { defer says("TestZ")() }
func TestSideA(t *testing.T) { t.Parallel(); defer says("TestSideA")() }
func TestA(t *testing.T)     { defer says("TestA")() }
func TestSideB(t *testing.T) { t.Parallel(); defer says("TestSideB")() }
func FuzzF(f *testing.F)     { defer says("FuzzF")(); f.Fuzz(func(*testing.T, int) {}) }
func ExampleE() {
	defer says("ExampleE")()
	// Output:
}
`,
	"a_test.go": `package project

import "testing"

func TestM(t *testing.T) { defer says("TestM")() }

// Nobody can say of these before they run that they call t.Parallel, or what they do before that.
func TestIf(t *testing.T) {
	if len(t.Name()) > 1 {
		t.Parallel()
	}
	defer says("TestIf")()
}
func TestAfter(t *testing.T) {
	_ = t.TempDir()
	t.Parallel()
	defer says("TestAfter")()
}
`,
	"a_x_test.go": `package project_test

import (
	"os/exec"
	"testing"
)

// The sleep is that of the other tests, for this package cannot call says.
func TestB(t *testing.T) {
	if err := exec.Command("sh", "-c", "echo TestB begins >> $ORDER; sleep 0.3; echo TestB ends >> $ORDER").Run(); err != nil {
		t.Fatal(err)
	}
}
`,
}

// ranAs gives the tests in the order in which they began, and each pair that ran at the same time.
func ranAs(t *testing.T, file string) (order []string, beside map[[2]string]bool) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	beside = map[[2]string]bool{}
	open := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		name, what, _ := strings.Cut(strings.TrimSpace(line), " ")
		if what == "ends" {
			delete(open, name)
			continue
		}
		for other := range open {
			beside[[2]string{min(name, other), max(name, other)}] = true
		}
		open[name] = true
		order = append(order, name)
	}
	return order, beside
}

func TestTheTestsOfAPackageRunInTheOrderOfGoTest(t *testing.T) {
	h := only(t, orderly)
	logged := func(name string) string {
		file := filepath.Join(t.TempDir(), name)
		h.env = append(h.env, "ORDER="+file)
		return file
	}
	unsure := func(name string) bool { return name == "TestIf" || name == "TestAfter" }
	alone := []string{"TestM", "TestZ", "TestA", "TestB"}
	for _, way := range []struct {
		name string
		args []string
		both bool
	}{{"as it is", nil, true}, {"one at a time", []string{"-parallel", "1"}, false}} {
		file := logged("go test")
		cmd := exec.Command("go", append([]string{"test", "-count=1", "-vet=off"}, append(slices.Clone(way.args), ".")...)...)
		cmd.Dir, cmd.Env = h.root, h.environ()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		theirs, theirPairs := ranAs(t, file)

		file = logged("plug-in")
		args := h.args
		h.args = append(slices.Clone(args), way.args...)
		h.records = map[string]kept{}
		for unit, word := range h.settleAll() {
			if word != "done" {
				t.Errorf("%s: %s %s", way.name, unit, word)
			}
		}
		h.args = args
		ours, ourPairs := ranAs(t, file)

		sides := [2]string{"TestSideA", "TestSideB"}
		if theirPairs[sides] != way.both || ourPairs[sides] != way.both {
			t.Errorf("%s: the two that call t.Parallel run beside each other: %t with go test and %t here, want %t", way.name, theirPairs[sides], ourPairs[sides], way.both)
		}
		for pair := range ourPairs {
			if pair != sides {
				t.Errorf("%s: %v ran beside each other", way.name, pair)
			}
		}
		// go test runs the two unsure ones with those that call t.Parallel.
		sure := func(order []string) (first []string) {
			for _, name := range order {
				if !unsure(name) && !strings.HasPrefix(name, "TestSide") {
					first = append(first, name)
				}
			}
			return first
		}
		if !slices.Equal(sure(ours), sure(theirs)) || !slices.Equal(sure(ours)[:len(alone)], alone) {
			t.Errorf("%s: ran in the order\n%v, and with go test\n%v", way.name, ours, theirs)
		}
		if side, last := slices.Index(ours, "TestSideA"), slices.Index(ours, "TestB"); side < last {
			t.Errorf("%s: a test that calls t.Parallel ran before the others were done: %v", way.name, ours)
		}
	}
}

// Each test of this project waits until as many of them run as should, and fails where one more does.
const counted = `package project

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func set(most string) {
	if err := flag.Set("test.parallel", most); err != nil {
		panic(err)
	}
}

func TestMain(m *testing.M) {
	switch os.Getenv("WAY") {
	case "sets 3, then parses":
		set("3")
		flag.Parse()
	case "parses, then sets 3", "takes its output over":
		flag.Parse()
		set("3")
	case "lowers it to 2":
		flag.Parse()
		if most, _ := strconv.Atoi(flag.Lookup("test.parallel").Value.String()); most > 2 {
			set("2")
		}
	case "writes half a line":
		flag.Parse()
		set("3")
		fmt.Print("half a line")
	case "starts itself":
		if os.Getenv("CHILD") == "" {
			child := exec.Command(os.Args[0], "-test.run=^TestA$", "-test.v=test2json", "-test.parallel=1")
			child.Env = append(os.Environ(), "CHILD=1")
			said, err := child.CombinedOutput()
			const mark = "\x16"
			if form := "^" + mark + "=== RUN   TestA\n" + mark + "=== PAUSE TestA\n" + mark + "=== NAME  \n" + mark + "=== CONT  TestA\n" + mark + "--- PASS: TestA .*\n" + mark + "PASS\n$"; err != nil || !regexp.MustCompile(form).Match(said) {
				panic(fmt.Sprintf("%v %q", err, said))
			}
			flag.Parse()
			set("3")
		}
	}
	os.Exit(m.Run())
}

func meets(t *testing.T) {
	if os.Getenv("CHILD") != "" {
		return
	}
	if os.Getenv("WAY") == "takes its output over" && t.Name() == "TestA" {
		takesOver(t)
	}
	want, err := strconv.Atoi(os.Getenv("WANT"))
	if err != nil {
		t.Fatal(err)
	}
	dir, met := filepath.Join(os.Getenv("THERE"), "in"), filepath.Join(os.Getenv("THERE"), "met")
	inside := func() int {
		all, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) > want {
			t.Fatalf("%d tests run at once, want %d", len(all), want)
		}
		return len(all)
	}
	if err := os.WriteFile(filepath.Join(dir, t.Name()), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(filepath.Join(dir, t.Name()))
	for end := time.Now().Add(time.Minute); inside() < want; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(met); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("no more than %d tests run at once, want %d", inside(), want)
		}
	}
	if err := os.WriteFile(met, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// One more would come in now.
	time.Sleep(500 * time.Millisecond)
	inside()
}

func takesOver(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "said"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	was, err := syscall.Dup(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Dup3(int(file.Fd()), 1, 0); err != nil {
		t.Fatal(err)
	}
	fmt.Println("mine")
	if err := syscall.Dup3(was, 1, 0); err != nil {
		t.Fatal(err)
	}
	if said, err := os.ReadFile(file.Name()); err != nil || string(said) != "mine\n" {
		t.Fatalf("%v %q", err, said)
	}
}

`

// A package can change in its TestMain how many of its tests run at once. go test asks for that number after TestMain.
func TestAsManyTestsOfAPackageRunAtOnceAsWithGoTest(t *testing.T) {
	t.Parallel()
	text := counted
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		text += "func Test" + name + "(t *testing.T) { t.Parallel(); meets(t) }\n"
	}
	project := only(t, map[string]string{"c_test.go": text})
	for _, one := range []struct {
		way         string
		usual, with int
	}{
		{"", 4, 5},
		{"sets 3, then parses", 3, 5},
		{"parses, then sets 3", 3, 3},
		{"lowers it to 2", 2, 2},
		{"writes half a line", 3, 3},
		{"takes its output over", 3, 3},
		{"starts itself", 3, 3},
	} {
		for _, given := range [][]string{nil, {"-parallel", "5"}} {
			want := one.usual
			if given != nil {
				want = one.with
			}
			t.Run(fmt.Sprintf("%s %v", one.way, given), func(t *testing.T) {
				t.Parallel()
				h := *project
				h.t, h.args, h.records, h.cache = t, append(slices.Clone(h.args), given...), map[string]kept{}, t.TempDir()
				t.Cleanup(func() { openPlaces(h.cache) })
				there := func() []string {
					dir := t.TempDir()
					if err := os.Mkdir(filepath.Join(dir, "in"), 0o755); err != nil {
						t.Fatal(err)
					}
					return []string{"GOWORK=off", "GOMAXPROCS=4", "WAY=" + one.way, "WANT=" + strconv.Itoa(want), "THERE=" + dir}
				}
				h.env = there()
				cmd := exec.Command("go", append([]string{"test", "-count=1", "-vet=off"}, append(slices.Clone(given), ".")...)...)
				cmd.Dir, cmd.Env = h.root, h.environ()
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("go test: %v\n%s", err, out)
				}
				h.env = there()
				words := h.settleAll()
				if len(words) != 8 {
					t.Errorf("%d tests ended, want 8: %v", len(words), words)
				}
				for unit, word := range words {
					if word != "done" {
						t.Errorf("%s: %s", unit, word)
					}
				}
			})
		}
	}
}

// The plug-in reads the number while the test runs. That is no part of what the test used, so nothing makes it run again.
func TestATestWhoseProcessSaidItsNumberIsKept(t *testing.T) {
	t.Parallel()
	h := only(t, map[string]string{"n_test.go": `package project

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if err := flag.Set("test.parallel", "2"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func TestA(t *testing.T) { t.Parallel() }
func TestB(t *testing.T) { t.Parallel() }
func TestC(t *testing.T) { t.Parallel() }
`})
	engine, store := program(t), t.TempDir()
	for _, want := range []string{"ran ", "kept "} {
		lines, said, err := h.try("run", engine, store)
		if n := strings.Count("\n"+strings.Join(lines, "\n"), "\n"+want); err != nil || n != 3 {
			t.Fatalf("%d of the three tests are %s: %v\n%s\n%s", n, want, err, strings.Join(lines, "\n"), said)
		}
	}
}

// go test runs as many packages beside each other as -p says. Here each test waits until three of the four are there, and fails
// where the fourth comes too.
func TestAsManyPackagesRunBesideEachOtherAsTheUserSays(t *testing.T) {
	t.Parallel()
	if runtime.GOMAXPROCS(0) < 4 {
		t.Skip("the engine opens no more requests at once than there are processors, so three would run whatever -p says")
	}
	files, there := map[string]string{}, t.TempDir()
	if err := os.Mkdir(filepath.Join(there, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c", "d"} {
		files[name+"/p_test.go"] = `package p

import (
	"os"
	"testing"
	"time"
)

func TestMeets(t *testing.T) {
	const in, met = ` + strconv.Quote(filepath.Join(there, "in")) + `, ` + strconv.Quote(filepath.Join(there, "met")) + `
	inside := func() int {
		all, err := os.ReadDir(in)
		if err != nil || len(all) > 3 {
			t.Fatal(all, err)
		}
		return len(all)
	}
	if err := os.WriteFile(in+"/` + name + `", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(in + "/` + name + `")
	for end := time.Now().Add(20 * time.Second); inside() < 3; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(met); err == nil {
			return
		}
		if time.Now().After(end) {
			// The others need not wait as long again.
			os.WriteFile(met, nil, 0o644)
			t.Fatal("no three packages run beside each other")
		}
	}
	if err := os.WriteFile(met, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// The fourth would come in now.
	time.Sleep(500 * time.Millisecond)
	inside()
}
`
	}
	h := only(t, files)
	h.args = append(h.args, "-p", "3", "./...")
	lines, said, err := h.try("run", program(t), t.TempDir())
	if passed := strings.Count(strings.Join(lines, "\n"), " TestMeets (pass)"); err != nil || passed != 4 {
		t.Errorf("%d of the four tests passed: %v\n%s\n%s", passed, err, strings.Join(lines, "\n"), said)
	}
}

// The engine can ask for tests of one package in several requests, with none of them ended yet.
func TestTwoRequestsForOnePackageKeepItsOrder(t *testing.T) {
	t.Parallel()
	h := only(t, orderly)
	file := filepath.Join(t.TempDir(), "order")
	h.env = append(h.env, "ORDER="+file)
	c := h.start()
	requests := [][]string{{"TestZ", "TestSideA"}, {"TestA", "TestSideB"}, {"TestM"}}
	for i, names := range requests {
		var units []map[string]string
		for _, name := range names {
			units = append(units, map[string]string{"unit": "example.com/project " + name})
		}
		c.say(map[string]any{"run": map[string]any{"id": i + 1, "units": units}})
	}
	for left := len(requests); left > 0; {
		m := c.next()
		if m["done"] != nil {
			left--
		}
		var ran struct{ Unit, Ended string }
		if m["ran"] != nil && (json.Unmarshal(m["ran"], &ran) != nil || ran.Ended != "done") {
			t.Errorf("%s", m["ran"])
		}
	}
	order, beside := ranAs(t, file)
	if len(order) != 5 {
		t.Fatalf("only %v ran", order)
	}
	for pair := range beside {
		if pair != [2]string{"TestSideA", "TestSideB"} {
			t.Errorf("%v ran beside each other: %s", pair, fmt.Sprint(order))
		}
	}
}
