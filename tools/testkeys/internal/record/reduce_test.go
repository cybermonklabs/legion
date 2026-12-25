package record

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func layoutOf(t *testing.T, files map[string]string) Layout {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Layout{Root: root, Runfiles: root, Dir: filepath.Join(root, "lib")}
}

func reduceText(t *testing.T, layout Layout, text string) *Reduced {
	t.Helper()
	tr, err := parseTrace(strings.NewReader(strings.ReplaceAll(text, "@ROOT@", layout.Root)))
	if err != nil {
		t.Fatal(err)
	}
	return reduce(tr, layout)
}

func reduceFile(t *testing.T, layout Layout, name string) *Reduced {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return reduceText(t, layout, string(b))
}

func paths(in *Inputs) []string {
	var out []string
	for _, f := range in.Files {
		out = append(out, f.Path)
	}
	return out
}

func stateOf(in *Inputs, path string) string {
	for _, f := range in.Files {
		if f.Path == path {
			return f.State
		}
	}
	return ""
}

var fixtureFiles = map[string]string{
	"etc/conf":              "conf",
	"etc/tool.conf":         "tool",
	"bin/tool":              "#!tool",
	"bin/db":                "db v1",
	"lib/data/one.txt":      "hello\n",
	"lib/data/listed/a.txt": "a",
}

func TestEachTestRecordsWhatItLookedAtFromItsOwnStartToItsEnd(t *testing.T) {
	layout := layoutOf(t, fixtureFiles)
	red := reduceFile(t, layout, "run.strace")
	base := []string{"etc/conf"}
	want := map[string][]string{
		"TestFailFlag":    {"lib/fail.flag"},
		"TestRuntimePath": {"lib/data/one.txt"},
		"TestList":        {"lib/data/listed"},
		"TestSub":         {"lib/between.flag", "lib/sub-a.flag", "lib/sub-b.flag", "lib/sub-setup.txt"},
		"TestSub/a":       {"lib/between.flag", "lib/sub-a.flag", "lib/sub-setup.txt"},
		"TestSub/b":       {"lib/between.flag", "lib/sub-b.flag", "lib/sub-setup.txt"},
		"TestPar1":        {"lib/par1.flag", "lib/par2.flag"},
		"TestPar2":        {"lib/par2.flag"},
		"TestExec":        {"bin/tool", "etc/tool.conf"},
	}
	if len(red.Tests) != len(want) {
		var got []string
		for name := range red.Tests {
			got = append(got, name)
		}
		slices.Sort(got)
		t.Fatalf("the run recorded tests %v, want the %d of the table: no TestFake, whose start a test only logged", got, len(want))
	}
	for name, files := range want {
		in := red.Tests[name]
		if in == nil {
			t.Fatalf("no record of %s", name)
		}
		if !in.Complete {
			t.Fatalf("the record of %s is incomplete: %s", name, in.Reason)
		}
		expected := append(slices.Clone(base), files...)
		slices.Sort(expected)
		if got := paths(in); !slices.Equal(got, expected) {
			t.Fatalf("%s looked at %v, want %v", name, got, expected)
		}
	}
	if got := stateOf(red.Tests["TestFailFlag"], "lib/fail.flag"); got != "absent" {
		t.Fatalf("TestFailFlag found lib/fail.flag %q, want absent", got)
	}
	if got := stateOf(red.Tests["TestRuntimePath"], "lib/data/one.txt"); !strings.HasPrefix(got, "file:") {
		t.Fatalf("TestRuntimePath read lib/data/one.txt as %q, want its content's hash", got)
	}
	if got := stateOf(red.Tests["TestList"], "lib/data/listed"); !strings.HasPrefix(got, "list:") {
		t.Fatalf("TestList listed lib/data/listed as %q, want the hash of its names", got)
	}
	exec := red.Tests["TestExec"]
	if want := []string{"tmp/TestExec1", "tmp/TestExec1/x"}; !slices.Equal(exec.Effects, want) {
		t.Fatalf("TestExec wrote %v, want %v", exec.Effects, want)
	}
	if len(exec.Services) != 1 || exec.Services[0].Var != "DB_URL" || !strings.HasPrefix(exec.Services[0].Image, "file:bin/db@file:") {
		t.Fatalf("TestExec used services %+v, want the declared DB_URL by its server's hash, and not its own listener", exec.Services)
	}
	env := exec.EnvMap()
	if _, ok := env["TEST_TIMEOUT"]; ok {
		t.Fatal("the record holds TEST_TIMEOUT, which changes with each run's deadline")
	}
	if _, ok := env[ServicesVar]; ok {
		t.Fatalf("the record holds %s", ServicesVar)
	}
	if env["DB_URL"] != hashString("service "+exec.Services[0].Image) || env["MODE"] != hashString("a") {
		t.Fatalf("the environment is %v, want MODE by its value and DB_URL by its service's image", env)
	}
}

func TestAFileThatAppearsOrChangesChangesOnlyTheRecordsThatLookedAtIt(t *testing.T) {
	layout := layoutOf(t, fixtureFiles)
	red := reduceFile(t, layout, "run.strace")
	now := Now{Tree: Tree{Root: layout.Root, Runfiles: layout.Runfiles}, Env: red.Base.EnvMap(), Services: map[string]string{}}
	for _, in := range red.Tests {
		for k, v := range in.ServiceMap() {
			now.Services[k] = v
		}
	}
	changed := func(edit func()) []string {
		t.Helper()
		edit()
		var out []string
		for name, in := range red.Tests {
			changes, known := Compare(in, now)
			if !known {
				t.Fatalf("the inputs of %s cannot all be read in the tree", name)
			}
			if len(changes) > 0 {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}
	write := func(name, body string) func() {
		return func() {
			if err := os.WriteFile(filepath.Join(layout.Root, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := changed(func() {}); got != nil {
		t.Fatalf("an unchanged tree changed the inputs of %v", got)
	}
	if got, want := changed(write("lib/fail.flag", "")), []string{"TestFailFlag"}; !slices.Equal(got, want) {
		t.Fatalf("a new lib/fail.flag changed the inputs of %v, want %v", got, want)
	}
	if got, want := changed(write("lib/data/one.txt", "bye\n")), []string{"TestFailFlag", "TestRuntimePath"}; !slices.Equal(got, want) {
		t.Fatalf("an edit of lib/data/one.txt changed the inputs of %v, want %v", got, want)
	}
	if got, want := changed(write("lib/data/listed/b.txt", "b")), []string{"TestFailFlag", "TestList", "TestRuntimePath"}; !slices.Equal(got, want) {
		t.Fatalf("a new file in lib/data/listed changed the inputs of %v, want %v", got, want)
	}
	if got, want := changed(write("lib/sub-b.flag", "")), []string{"TestFailFlag", "TestList", "TestRuntimePath", "TestSub", "TestSub/b"}; !slices.Equal(got, want) {
		t.Fatalf("a new lib/sub-b.flag changed the inputs of %v, want %v", got, want)
	}
	all := []string{"TestExec", "TestFailFlag", "TestList", "TestPar1", "TestPar2", "TestRuntimePath", "TestSub", "TestSub/a", "TestSub/b"}
	if got := changed(write("etc/conf", "conf v2")); !slices.Equal(got, all) {
		t.Fatalf("an edit of a file the binary read before its first test changed the inputs of %v, want every test", got)
	}
	now.Env = map[string]string{}
	for k, v := range red.Base.EnvMap() {
		now.Env[k] = v
	}
	now.Env["MODE"] = hashString("b")
	if got := changed(func() {}); !slices.Equal(got, all) {
		t.Fatalf("a change of MODE changed the inputs of %v, want every test, since each runs in the process's environment", got)
	}
	now.Env = red.Base.EnvMap()
	write("bin/db", "db v2")()
	again := reduceFile(t, layout, "run.strace")
	now.Services = again.Tests["TestExec"].ServiceMap()
	changes, _ := Compare(red.Tests["TestExec"], now)
	found := false
	for _, ch := range changes {
		found = found || ch.Kind == "service" && ch.What == "DB_URL"
	}
	if !found {
		t.Fatalf("a new image of the DB_URL server changed TestExec's inputs by %+v, want the service", changes)
	}
}

func TestATestThatReadsWhatAnotherTestWroteIsNotReusable(t *testing.T) {
	layout := layoutOf(t, map[string]string{"lib/x": ""})
	const head = `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h"]) = 0
`
	server := head + `100 clone(child_stack=NULL, flags=CLONE_VM|CLONE_VFORK|SIGCHLD) = 200
200 execve("@ROOT@/lib/x", ["x"], ["HOME=/h"]) = 0
100 write(1<pipe:[1]>, "\26=== RUN   TestA\n", 17) = 17
200 openat(AT_FDCWD<@ROOT@/lib>, "@ROOT@/state", O_WRONLY|O_CREAT|O_TRUNC|O_CLOEXEC, 0644) = 3<@ROOT@/state>
100 write(1<pipe:[1]>, "\26--- PASS: TestA (0.00s)\n", 25) = 25
100 write(1<pipe:[1]>, "\26=== RUN   TestB\n", 17) = 17
200 openat(AT_FDCWD<@ROOT@/lib>, "@ROOT@/state", O_RDONLY|O_CLOEXEC) = 3<@ROOT@/state>
100 write(1<pipe:[1]>, "\26--- PASS: TestB (0.00s)\n", 25) = 25
`
	for name, in := range reduceText(t, layout, server).Tests {
		if !in.Complete {
			t.Fatalf("a server the binary started before its tests made %s depend on another test: %s", name, in.Reason)
		}
	}
	shared := head + `100 write(1<pipe:[1]>, "\26=== RUN   TestA\n", 17) = 17
100 openat(AT_FDCWD<@ROOT@/lib>, "@ROOT@/state", O_WRONLY|O_CREAT|O_TRUNC|O_CLOEXEC, 0644) = 3<@ROOT@/state>
100 write(1<pipe:[1]>, "\26--- PASS: TestA (0.00s)\n", 25) = 25
100 write(1<pipe:[1]>, "\26=== RUN   TestB\n", 17) = 17
100 openat(AT_FDCWD<@ROOT@/lib>, "@ROOT@/state", O_RDONLY|O_CLOEXEC) = 3<@ROOT@/state>
100 write(1<pipe:[1]>, "\26--- PASS: TestB (0.00s)\n", 25) = 25
`
	for name, in := range reduceText(t, layout, shared).Tests {
		if in.Complete || !strings.Contains(in.Reason, "depend on each other") {
			t.Fatalf("%s is reusable alone, though TestB read what TestA wrote: %+v", name, in)
		}
	}
	inTemp := strings.ReplaceAll(strings.ReplaceAll(shared, `["HOME=/h"]`, `["HOME=/h", "TMPDIR=@ROOT@/tmp"]`), "@ROOT@/state", "@ROOT@/tmp/server/state")
	for name, in := range reduceText(t, layout, inTemp).Tests {
		if !in.Complete {
			t.Fatalf("%s depends on another test through the run's temporary directory, where a shared server keeps its store: %s", name, in.Reason)
		}
	}
}

func TestMarkersSplitARunWithNoTracedWrite(t *testing.T) {
	layout := layoutOf(t, nil)
	red := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h", "TESTKEYS_MARKS=1"]) = 0
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "boot.cfg", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/run/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/cwd@ROOT@/lib", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "a.flag", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/end/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/run/TestB", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "b.flag", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/end/TestB", 0x1, 0) = -1 ENOENT (No such file or directory)
`)
	for name, want := range map[string][]string{"TestA": {"lib/a.flag", "lib/boot.cfg"}, "TestB": {"lib/b.flag", "lib/boot.cfg"}} {
		in := red.Tests[name]
		if in == nil || !in.Complete || !slices.Equal(paths(in), want) {
			t.Fatalf("%s recorded %+v, want %v and no marker path", name, in, want)
		}
		if _, ok := in.EnvMap()["TESTKEYS_MARKS"]; ok {
			t.Fatalf("%s's environment holds TESTKEYS_MARKS", name)
		}
	}
	recs := &Records{Tests: red.Tests}
	if recs.For("TestA/sub") != red.Tests["TestA"] || recs.For("TestC/sub") != nil {
		t.Fatal("a subtest a marked run has no record of takes another record than its top-level test's")
	}
}

func TestACallStraceLostAtAThreadsDeathKeepsTheRecordComplete(t *testing.T) {
	layout := layoutOf(t, nil)
	red := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h", "TESTKEYS_MARKS=1"]) = 0
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/run/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 openat(AT_FDCWD<@ROOT@/lib>, "a.flag", O_RDONLY|O_CLOEXEC <unfinished ...>
100 <... openat resumed> <detached ...>
100 openat(AT_FDCWD<@ROOT@/lib>, "b.flag", O_RDONLY|O_CLOEXEC <detached ...>
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/end/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 ???( <detached ...>
`)
	in := red.Tests["TestA"]
	if in == nil || !in.Complete || !slices.Equal(paths(in), []string{"lib/a.flag", "lib/b.flag"}) {
		t.Fatalf("TestA recorded %+v, want a complete record of a.flag and b.flag, which calls looked at before strace lost them", in)
	}
}

func TestAnEnvironmentStraceCutMakesTheRecordIncomplete(t *testing.T) {
	layout := layoutOf(t, nil)
	const run = `100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/run/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/end/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
`
	whole := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h", "LONG=aaaa", "TESTKEYS_MARKS=1"]) = 0
`+run).Tests["TestA"]
	if whole == nil || !whole.Complete || whole.EnvMap()["LONG"] == "" {
		t.Fatalf("a run whose environment strace printed in full recorded %+v, want a complete record with LONG", whole)
	}
	cut := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h", "LONG=aaaa"..., "TESTKEYS_MARKS=1"]) = 0
`+run).Tests["TestA"]
	if cut == nil || cut.Complete || !strings.Contains(cut.Reason, "environment in full") {
		t.Fatalf("a run whose environment strace cut recorded %+v, want an incomplete record that says why", cut)
	}
}

func TestWhatTheHarnessReadsJoinsEveryRecord(t *testing.T) {
	layout := layoutOf(t, map[string]string{"lib/copied.txt": "v1"})
	red := reduceText(t, layout, `50 execve("/bin/sh", ["sh"], ["HOME=/h"]) = 0
50 clone(child_stack=NULL, flags=SIGCHLD) = 60
60 openat(AT_FDCWD<@ROOT@/lib>, "copied.txt", O_RDONLY|O_CLOEXEC) = 3<@ROOT@/lib/copied.txt>
50 clone(child_stack=NULL, flags=SIGCHLD) = 100
100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h", "TESTKEYS_MARKS=1"]) = 0
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/run/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/end/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
`)
	in := red.Tests["TestA"]
	if in == nil || !in.Complete || !slices.Contains(paths(in), "lib/copied.txt") {
		t.Fatalf("TestA recorded %+v, want lib/copied.txt, which a process that started the test read", in)
	}
}

func TestPerRunPathsInTheEnvironmentKeepItsRecordTheSame(t *testing.T) {
	layout := layoutOf(t, nil)
	envOf := func(tmp, bin string) map[string]string {
		t.Helper()
		red := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["TEST_TMPDIR=`+tmp+`", "HOME=`+tmp+`", "PATH=`+tmp+`/undeclared-tools.`+filepath.Base(tmp)+`:`+bin+`", "OLDPWD=@ROOT@/lib", "TESTKEYS_MARKS=1"]) = 0
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/run/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "/.testkeys-mark/end/TestA", 0x1, 0) = -1 ENOENT (No such file or directory)
`)
		in := red.Tests["TestA"]
		if in == nil || !in.Complete {
			t.Fatalf("TestA recorded %+v, want a complete record", in)
		}
		return in.EnvMap()
	}
	first, second := envOf("@ROOT@/tmp/a1x", "/usr/bin"), envOf("@ROOT@/tmp/b2y", "/usr/bin")
	if len(first) != 3 || !maps.Equal(first, second) {
		t.Fatalf("two runs that differ only in their scratch directory recorded %v and %v, want the same HOME, PATH and OLDPWD", first, second)
	}
	if other := envOf("@ROOT@/tmp/a1x", "/opt/bin"); other["PATH"] == first["PATH"] || other["HOME"] != first["HOME"] {
		t.Fatalf("a PATH with another directory recorded %v against %v, want only PATH to differ", other, first)
	}
}

func TestWhatTheRecordCannotShowMakesItIncomplete(t *testing.T) {
	layout := layoutOf(t, map[string]string{"lib/x": "x"})
	const head = `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test"], ["HOME=/h"]) = 0
100 write(1<pipe:[1]>, "\26=== RUN   TestA\n", 17) = 17
`
	for why, text := range map[string]string{
		"no process of the run listens": head + `100 connect(3<TCP:[1]>, {sa_family=AF_INET, sin_port=htons(443), sin_addr=inet_addr("10.0.0.1")}, 16) = -1 EINPROGRESS (Operation now in progress)
100 write(1<pipe:[1]>, "\26--- PASS: TestA (0.00s)\n", 25) = 25
`,
		"did not finish": head,
		"changed": head + `100 openat(AT_FDCWD<@ROOT@/lib>, "x", O_RDONLY|O_CLOEXEC) = 3<@ROOT@/lib/x>
100 openat(AT_FDCWD<@ROOT@/lib>, "x", O_WRONLY|O_TRUNC|O_CLOEXEC) = 3<@ROOT@/lib/x>
100 write(1<pipe:[1]>, "\26--- PASS: TestA (0.00s)\n", 25) = 25
`,
		"no thread": head + "garbage\n" + `100 write(1<pipe:[1]>, "\26--- PASS: TestA (0.00s)\n", 25) = 25
`,
	} {
		in := reduceText(t, layout, text).Tests["TestA"]
		if in == nil || in.Complete || !strings.Contains(in.Reason, why) {
			t.Fatalf("a record that should be incomplete because %q is %+v", why, in)
		}
	}
	if red := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test", "-test.list", "."], ["HOME=/h"]) = 0
`); len(red.Tests) != 0 || red.Base.Complete {
		t.Fatalf("a run that started no test gave %+v", red)
	}
}

func TestWithoutFramingASubtestTakesItsWholeTestsRecord(t *testing.T) {
	layout := layoutOf(t, nil)
	red := reduceText(t, layout, `100 execve("@ROOT@/lib.test", ["@ROOT@/lib.test", "-test.v"], ["HOME=/h"]) = 0
100 write(1<pipe:[1]>, "=== RUN   TestSub\n", 18) = 18
100 write(1<pipe:[1]>, "=== RUN   TestSub/a\n", 20) = 20
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "a.flag", 0x1, 0) = -1 ENOENT (No such file or directory)
100 write(1<pipe:[1]>, "=== RUN   TestSub/b\n", 20) = 20
100 newfstatat(AT_FDCWD<@ROOT@/lib>, "b.flag", 0x1, 0) = -1 ENOENT (No such file or directory)
100 write(1<pipe:[1]>, "--- PASS: TestSub (0.00s)\n", 26) = 26
100 write(1<pipe:[1]>, "    --- PASS: TestSub/a (0.00s)\n", 32) = 32
100 write(1<pipe:[1]>, "    --- PASS: TestSub/b (0.00s)\n", 32) = 32
`)
	for _, name := range []string{"TestSub", "TestSub/a", "TestSub/b"} {
		in := red.Tests[name]
		if in == nil || !in.Complete || !slices.Equal(paths(in), []string{"lib/a.flag", "lib/b.flag"}) {
			t.Fatalf("%s recorded %+v, want both flags: an unframed run prints a subtest's end only with its parent's", name, in)
		}
	}
}
