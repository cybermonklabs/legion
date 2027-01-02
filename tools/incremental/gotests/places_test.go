package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
)

// seen is a package with one test that sees something of a file, a directory or a link, and what changes there.
type seen struct {
	imports string
	// says is what the test does, in the directory of its package.
	says string
	// more stands beside the test.
	more string
	// before and after change the directory before the first run and before the second one.
	before, after func(dir string) error
	// serves says that the result is used again all the same.
	serves bool
}

func text(name, text string) func(string) error {
	return func(dir string) error {
		file := filepath.Join(dir, name)
		return errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o644))
	}
}

func link(to, name string) func(string) error {
	return func(dir string) error {
		file := filepath.Join(dir, name)
		return errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.RemoveAll(file), os.Symlink(strings.ReplaceAll(to, "HERE", dir), file))
	}
}

func rights(name string, mode os.FileMode) func(string) error {
	return func(dir string) error { return os.Chmod(filepath.Join(dir, name), mode) }
}

func oldTime(name string) func(string) error {
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	return func(dir string) error { return os.Chtimes(filepath.Join(dir, name), at, at) }
}

func gone(name string) func(string) error {
	return func(dir string) error { return os.RemoveAll(filepath.Join(dir, name)) }
}

func each(all ...func(string) error) func(string) error {
	return func(dir string) error {
		for _, one := range all {
			if err := one(dir); err != nil {
				return err
			}
		}
		return nil
	}
}

// listens leaves the file of a socket behind, as a server does that was killed.
func listens(name string) func(string) error {
	return func(dir string) error {
		// The name of a socket has to be short.
		at, err := os.MkdirTemp("", "s")
		if err != nil {
			return err
		}
		defer os.RemoveAll(at)
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(at, "s"), Net: "unix"})
		if err != nil {
			return err
		}
		l.SetUnlinkOnClose(false)
		return errors.Join(l.Close(), os.Rename(filepath.Join(at, "s"), filepath.Join(dir, name)))
	}
}

func TestAllThatAProcessSeesOfAPlaceCounts(t *testing.T) {
	word := text("word.txt", "one")
	twin := func(dir string) error { return os.Link(filepath.Join(dir, "word.txt"), filepath.Join(dir, "twin.txt")) }
	const another = "package m_test\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) { t.Log(\"two-of-them\") }\n"
	cases := map[string]seen{
		// Rights, times and numbers.
		"rights":      {`"os"`, `info, err := os.Stat("word.txt"); t.Log(info.Mode(), err)`, "", word, rights("word.txt", 0o600), false},
		"rightsabove": {`"os"`, `t.Log(os.WriteFile("d/new", nil, 0o644), os.Remove("d/new"))`, "", each(text("d/a", ""), rights("d", 0o500)), rights("d", 0o755), false},
		"time":        {`"os"`, `info, err := os.Stat("word.txt"); t.Log(info.ModTime(), err)`, "", word, oldTime("word.txt"), false},
		"timelisted":  {`"os"`, `all, _ := os.ReadDir("d"); info, err := all[0].Info(); t.Log(info.ModTime(), err)`, "", text("d/a", ""), oldTime("d/a"), false},
		"notime":      {`"os"`, `info, err := os.Stat("word.txt"); dir, _ := os.Getwd(); text, _ := os.ReadFile("word.txt"); t.Log(info.Size(), info.Mode(), err, len(dir) > 0, text)`, "", word, oldTime("word.txt"), true},
		"samefile": {`"os"`, `a, _ := os.Stat("word.txt"); b, _ := os.Stat("twin.txt"); t.Log(os.SameFile(a, b))`, "",
			each(word, func(dir string) error { return os.Link(filepath.Join(dir, "word.txt"), filepath.Join(dir, "twin.txt")) }), each(gone("twin.txt"), text("twin.txt", "one")), false},
		"statbycall":  {`"syscall"`, `var is syscall.Stat_t; err := syscall.Stat("word.txt", &is); t.Log(is.Mtim.Sec, err)`, "", word, oldTime("word.txt"), false},
		"fstatbycall": {`"os"; "syscall"`, `var is syscall.Stat_t; f, _ := os.Open("word.txt"); defer f.Close(); t.Log(syscall.Fstat(int(f.Fd()), &is), is.Mtim.Sec)`, "", word, oldTime("word.txt"), false},
		// Each way to a time, and the times and numbers of other files, which do not count. Package net asks for the time of /etc/hosts.
		"timeopened":   {`"os"`, `f, _ := os.Open("word.txt"); defer f.Close(); info, err := f.Stat(); t.Log(info.ModTime(), err)`, "", word, oldTime("word.txt"), false},
		"timeofdir":    {`"os"`, `info, err := os.Stat("d"); t.Log(info.ModTime(), err)`, "", text("d/a", ""), oldTime("d"), false},
		"timebyslash":  {`"os"`, `info, err := os.Stat("./d/"); t.Log(info.ModTime(), err)`, "", text("d/a", ""), oldTime("d"), false},
		"timebydot":    {`"os"`, `info, err := os.Stat("d/."); t.Log(info.ModTime(), err)`, "", text("d/a", ""), oldTime("d"), false},
		"timehere":     {`"os"`, `dir, _ := os.Getwd(); info, err := os.Stat(dir); t.Log(info.ModTime(), err)`, "", nil, oldTime("."), false},
		"timebylink":   {`"os"`, `info, err := os.Stat("now"); t.Log(info.ModTime(), err)`, "", each(word, link("word.txt", "now")), oldTime("word.txt"), false},
		"timebyroot":   {`"os"`, `root, _ := os.OpenRoot("d"); defer root.Close(); info, err := root.Stat("e/a"); t.Log(info.ModTime(), err)`, "", text("d/e/a", ""), oldTime("d/e/a"), false},
		"timeinroot":   {`"os"`, `root, _ := os.OpenRoot("d"); defer root.Close(); f, _ := root.Open("e/a"); defer f.Close(); info, err := f.Stat(); t.Log(info.ModTime(), err)`, "", text("d/e/a", ""), oldTime("d/e/a"), false},
		"timebyfs":     {`"io/fs"; "os"`, `info, err := fs.Stat(os.DirFS("."), "d/a"); t.Log(info.ModTime(), err)`, "", text("d/a", ""), oldTime("d/a"), false},
		"timeread":     {`"os"`, `d, _ := os.Open("d"); defer d.Close(); all, err := d.Readdir(-1); t.Log(all[0].ModTime(), err)`, "", text("d/a", ""), oldTime("d/a"), false},
		"timewalked":   {`"io/fs"; "path/filepath"`, `err := filepath.Walk(".", func(_ string, info fs.FileInfo, _ error) error { if !info.IsDir() { t.Log(info.ModTime()) }; return nil }); t.Log(err)`, "", text("d/e/a", ""), oldTime("d/e/a"), false},
		"timerenamed":  {`"os"; "syscall"`, `n, _ := syscall.Open("word.txt", syscall.O_RDONLY, 0); f := os.NewFile(uintptr(n), "other.txt"); defer f.Close(); os.Stat("other.txt"); info, err := f.Stat(); t.Log(info.ModTime(), err)`, "", word, oldTime("word.txt"), false},
		"timenoname":   {`"os"; "syscall"`, `n, _ := syscall.Open("word.txt", syscall.O_RDONLY, 0); f := os.NewFile(uintptr(n), ""); defer f.Close(); os.Stat("."); info, err := f.Stat(); t.Log(info.ModTime(), err)`, "", word, oldTime("word.txt"), false},
		"timeofother":  {`"os"`, `info, err := os.Stat("other.txt"); text, _ := os.ReadFile("word.txt"); t.Log(info.ModTime(), err, text)`, "", each(word, text("other.txt", "")), each(oldTime("word.txt"), oldTime(".")), true},
		"timeofhosts":  {`"context"; "net"; "os"`, `all, err := (&net.Resolver{PreferGo: true}).LookupHost(context.Background(), "localhost"); text, _ := os.ReadFile("word.txt"); t.Log(all, err, text)`, "", word, each(oldTime("word.txt"), oldTime(".")), true},
		"sys":          {`"os"; "syscall"`, `info, err := os.Stat("word.txt"); t.Log(info.Sys().(*syscall.Stat_t).Nlink, err)`, "", word, twin, false},
		"sysofother":   {`"os"; "syscall"`, `info, err := os.Stat("other.txt"); text, _ := os.ReadFile("word.txt"); t.Log(info.Sys().(*syscall.Stat_t).Nlink, err, text)`, "", each(word, text("other.txt", "")), twin, true},
		"sameofothers": {`"os"`, `a, _ := os.Stat("a.txt"); b, _ := os.Stat("b.txt"); text, _ := os.ReadFile("word.txt"); t.Log(os.SameFile(a, b), text)`, "", each(word, text("a.txt", ""), text("b.txt", "")), twin, true},
		// Links.
		"filetolink": {`"os"`, `info, err := os.Lstat("word.txt"); t.Log(info.Mode(), err)`, "", each(word, text("same.txt", "one")), link("same.txt", "word.txt"), false},
		"dirtolink": {`"io/fs"; "path/filepath"`, `n := 0; err := filepath.WalkDir("d", func(string, fs.DirEntry, error) error { n++; return nil }); t.Log(n, err)`, "",
			each(text("d/a", ""), text("same/a", "")), link("same", "d"), false},
		"lock":       {`"os"`, `_, err := os.Lstat("lock"); t.Log(err)`, "", nil, link("nowhere:1", "lock"), false},
		"rootleaves": {`"os"`, `root, _ := os.OpenRoot("d"); defer root.Close(); text, err := root.ReadFile("now/a"); t.Log(text, err)`, "", each(text("d/v1/a", ""), link("v1", "d/now")), link("HERE/d/v1", "d/now"), false},
		"rootdirtolink": {`"os"`, `root, _ := os.OpenRoot("d"); defer root.Close(); text, err := root.ReadFile("now/a"); t.Log(text, err)`, "",
			each(text("d/v1/a", ""), text("d/now/a", "")), link("HERE/d/v1", "d/now"), false},
		"rootdots":     {`"os"`, `root, _ := os.OpenRoot("."); defer root.Close(); text, err := root.ReadFile("none/../word.txt"); t.Log(text, err)`, "", word, text("none/a", ""), false},
		"dots":         {`"os"`, `text, err := os.ReadFile("none/../word.txt"); t.Log(text, err)`, "", word, text("none/a", ""), false},
		"rootreadlink": {`"os"`, `root, _ := os.OpenRoot("d"); defer root.Close(); to, err := root.Readlink("now"); t.Log(to, err)`, "", each(text("d/v1/a", ""), link("v1", "d/now")), link("v2", "d/now"), false},
		// A link that the process makes itself.
		"ownlinklist": {`"os"; "path/filepath"`, `here, _ := filepath.Abs("d"); t.Chdir(t.TempDir()); os.Symlink(here, "d"); all, err := filepath.Glob("d/*"); t.Log(len(all), err)`, "", text("d/a", ""), text("d/b", ""), false},
		"ownlinkfile": {`"os"; "path/filepath"`, `here, _ := filepath.Abs("d"); at := t.TempDir(); os.Symlink(here, at+"/x"); os.Symlink("x", at+"/y"); text, err := os.ReadFile(at + "/y/../d/a"); t.Log(text, err)`, "",
			text("d/a", "one"), text("d/a", "two"), false},
		// A name in a directory that was opened before the process went to another one.
		"listedlater": {`"os"`, `d, _ := os.Open("d"); defer d.Close(); t.Chdir("e"); all, err := d.Readdir(-1); t.Log(all[0].Size(), err)`, "", each(text("d/a", "one"), text("e/a", "")), text("d/a", "longer"), false},
		"rootlater":   {`"os"`, `d, _ := os.OpenRoot("d"); defer d.Close(); t.Chdir("e"); text, err := d.ReadFile("a"); t.Log(text, err)`, "", each(text("d/a", "one"), text("e/a", "")), text("d/a", "two"), false},
		"fchdir": {`"os"; "syscall"`, `d, _ := os.Open("d"); defer d.Close(); t.Log(syscall.Fchdir(int(d.Fd()))); text, err := os.ReadFile("a"); t.Log(text, err)`, "",
			text("d/a", "one"), text("d/a", "two"), false},
		// A name from a directory that is open.
		"openat": {`"os"; "syscall"`, `d, _ := os.Open("d"); defer d.Close(); var text [9]byte; f, err := syscall.Openat(int(d.Fd()), "a", syscall.O_RDONLY, 0); n, _ := syscall.Read(f, text[:]); t.Log(n, err)`, "",
			text("d/a", "one"), text("d/a", "three"), false},
		"accessat": {`"os"; "syscall"`, `d, _ := os.Open("d"); defer d.Close(); t.Log(syscall.Faccessat(int(d.Fd()), "a", 4, 0))`, "", text("d/b", ""), text("d/a", ""), false},
		// What it does depends on what is there.
		"statfs":    {`"syscall"`, `var is syscall.Statfs_t; t.Log(syscall.Statfs("d", &is))`, "", nil, text("d/a", ""), false},
		"getxattr":  {`"syscall"`, `_, err := syscall.Getxattr("word.txt", "user.none", nil); t.Log(err)`, "", nil, word, false},
		"rootmakes": {`"os"`, `root, _ := os.OpenRoot("d"); defer root.Close(); t.Log(root.Mkdir("none/d", 0o755))`, "", text("d/a", ""), text("d/none/a", ""), false},
		"listens":   {`"net"`, `l, err := net.Listen("unix", "socket"); if err == nil { l.Close() }; t.Log(err)`, "", listens("socket"), gone("socket"), false},
		"makes":     {`"os"`, `t.Log(os.Mkdir("none/d", 0o755))`, "", nil, text("none/a", ""), false},
		"deletes":   {`"os"`, `t.Log(os.Remove("d"))`, "", text("d/a", ""), gone("d/a"), false},
		"changes":   {`"os"`, `t.Log(os.Chmod("word.txt", 0o644))`, "", nil, word, false},
		"renames":   {`"os"`, `t.Log(os.Rename("none", "word.txt"))`, "", nil, text("none", ""), false},
		"creates":   {`"os"`, `f, err := os.CreateTemp("d", "x"); if err == nil { f.Close(); os.Remove(f.Name()) }; t.Log(err)`, "", nil, text("d/a", ""), false},
		"connects":  {`"net"`, `_, err := net.Dial("unix", "socket"); t.Log(err)`, "", nil, listens("socket"), false},
		"goes":      {`"syscall"`, `t.Log(syscall.Chdir("d"))`, "", nil, text("d/a", ""), false},
		"startsin":  {`"os"; "os/exec"`, `c := exec.Command("/bin/true"); c.Dir = "d"; t.Log(c.Run(), os.Getenv("WORD"))`, "", nil, text("d/a", ""), false},
		"startsat": {`"os/exec"`, `c := exec.Command("./a"); c.Dir = "d"; out, err := c.Output(); t.Log(string(out), err)`, "",
			each(text("d/a", "#!/bin/sh\necho one\n"), rights("d/a", 0o755)), text("d/a", "#!/bin/sh\necho two\n"), false},
		// Its own program, and what package testing prints.
		"program": {`"bytes"; "os"`, `name, _ := os.Executable(); all, _ := os.ReadFile(name); t.Log(bytes.Contains(all, []byte("two" + "-of-them")))`, "", nil,
			text("more_test.go", another), false},
		"programlooked": {`"os"`, `name, _ := os.Executable(); info, err := os.Stat(name); t.Log(info.Size(), err)`, "", nil, text("more_test.go", another), false},
		"programnamed":  {`"os"`, `_, err := os.Executable(); t.Log(err)`, "", nil, text("more_test.go", another), true},
		"programhashed": {`"google.golang.org/protobuf"`, `t.Log(protobuf.Seed())`, "", nil, text("more_test.go", another), true},
		"output": {`"fmt"; "io"; "os"; "strings"`, `t.Log("hello")`, `
func TestMain(m *testing.M) {
	out := os.Stdout
	from, to, _ := os.Pipe()
	os.Stdout = to
	read := make(chan string)
	go func() { all, _ := io.ReadAll(from); read <- string(all) }()
	code := m.Run()
	to.Close()
	all := <-read
	fmt.Fprint(out, all)
	fmt.Fprintln(out, strings.Index(all, "m_test.go"))
	os.Exit(code)
}
`, nil, shifted, false},
		"outputunread": {`"os"`, `t.Log("hello", os.Getenv("WORD"))`, "", nil, shifted, true},
	}
	files := map[string]string{
		"go.mod":               "module example.com/m\n\ngo 1.26\n\nrequire google.golang.org/protobuf v1.36.0\n\nreplace google.golang.org/protobuf => ./protobuf\n",
		"protobuf/go.mod":      "module google.golang.org/protobuf\n\ngo 1.26\n",
		"protobuf/protobuf.go": "package protobuf\n\nimport \"google.golang.org/protobuf/internal/detrand\"\n\nfunc Seed() int { return detrand.Seed }\n",
		"protobuf/internal/detrand/rand.go": `package detrand

import (
	"hash/fnv"
	"os"
)

var Seed = hash()

func hash() int {
	name, err := os.Executable()
	if err != nil {
		return 0
	}
	all, err := os.ReadFile(name)
	if err != nil {
		return 0
	}
	h := fnv.New32()
	h.Write(all)
	return int(h.Sum32())
}
`,
		"embeds/m.go":          "package embeds\n\nfunc Count(all []string) int { return len(all) }\n",
		"embeds/testdata/a.in": "",
		"embeds/m_test.go": `package embeds_test

import (
	"embed"
	"io/fs"
	"testing"

	"example.com/m/embeds"
)

//go:embed testdata/*.in
var data embed.FS

func TestSays(t *testing.T) { all, err := fs.Glob(data, "testdata/*.in"); t.Log(embeds.Count(all), err) }
`}
	for name, c := range cases {
		files[name+"/m_test.go"] = fmt.Sprintf("package m_test\n\nimport (\"testing\"; %s)\n%s\nfunc TestSays(t *testing.T) { %s }\n", c.imports, c.more, c.says)
	}
	h := newHost(t, files)
	h.pattern = "./..."
	change := func(what func(seen) func(string) error) {
		for _, name := range sorted(cases) {
			if f := what(cases[name]); f != nil {
				if err := f(filepath.Join(h.root, name)); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
		}
	}
	change(func(c seen) func(string) error { return c.before })
	want := []string{"m/embeds TestSays"}
	for name := range cases {
		want = append(want, "m/"+name+" TestSays")
	}
	h.expectTests("nothing", want...)
	h.expectTests("no change")
	change(func(c seen) func(string) error { return c.after })
	h.write("embeds/testdata/b.in", "")
	want = slices.DeleteFunc(want, func(unit string) bool {
		name, _, _ := strings.Cut(strings.TrimPrefix(unit, "m/"), " ")
		return cases[name].serves
	})
	for _, name := range []string{"program", "programhashed", "programlooked", "programnamed"} {
		want = append(want, "m/"+name+" TestOther")
	}
	h.expectTests("all changes", want...)
}

// expectTests is expect for the processes of tests alone. Each program that changed runs beside them.
func (h *host) expectTests(what string, units ...string) {
	h.t.Helper()
	slices.Sort(units)
	if ran := slices.DeleteFunc(h.run(), func(unit string) bool { return strings.HasPrefix(unit, "program ") || unit == unitUntested }); !slices.Equal(ran, units) {
		h.t.Errorf("after %s these tests ran: %q, want %q", what, ran, units)
	}
}

// shifted moves the code of the test down by a line.
func shifted(dir string) error {
	file := filepath.Join(dir, "m_test.go")
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return os.WriteFile(file, []byte(strings.Replace(string(src), "\nfunc TestSays", "\n// One more line.\nfunc TestSays", 1)), 0o644)
}

func sorted(all map[string]seen) (names []string) {
	for name := range all {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// TestWhatNobodyCanHear has a name that no question can hold, and a file to which a test gives one more name, which the engine takes for a change while
// the test ran. Both run each time. A child that is told to say elsewhere what it uses is like any other program: its test is kept while the test
// program is the same file. A child that is told nothing of it is heard, and what it reads counts. It also changes the directory for temporary files,
// and a variable whose name shared a place with another one in a table that went by the name alone.
func TestWhatNobodyCanHear(t *testing.T) {
	const first, second = "8yn0iYCKYHlIj4-BwPqk", "GReLUrM4wMqfg9yzV3KQ"
	test := func(imports, says string) string {
		return fmt.Sprintf("package m\n\nimport (\"testing\"; %s)\n\nfunc TestSays(t *testing.T) { %s }\n", imports, says)
	}
	child := func(more string) string {
		return `package m

import ("fmt"; "os"; "os/exec"; "testing")

func TestMain(m *testing.M) {
	if os.Getenv("CHILD") != "" {
		text, err := os.ReadFile("word.txt")
		fmt.Println(text, err)
		return
	}
	os.Exit(m.Run())
}

func TestSays(t *testing.T) {
	self, _ := os.Executable()
	c := exec.Command(self)
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "CHILD=1"` + more + `}
	out, err := c.Output()
	t.Log(string(out), err)
}
`
	}
	h := newHost(t, map[string]string{
		"go.mod":              "module example.com/m\n\ngo 1.26\n",
		"hard/word.txt":       "one",
		"hard/m_test.go":      test(`"os"`, `at := t.TempDir() + "/x"; t.Log(os.Link("word.txt", at)); text, err := os.ReadFile(at); t.Log(text, err)`),
		"odd/m_test.go":       test(`"os"`, `_, err := os.ReadFile("caf\xe9.txt"); t.Log(err)`),
		"child/m_test.go":     child(""),
		"hidden/m_test.go":    child(`, "` + flags.DirVariable + `=/nowhere"`),
		"hidden/else_test.go": elseSays("one"),
		"temp/m_test.go":      test(`"os"`, `t.Log(os.TempDir())`),
		"two/m_test.go":       test(`"os"`, `t.Log(os.Getenv("`+first+`"), os.Getenv("`+second+`"))`),
	})
	h.pattern = "./..."
	h.env = append(h.env, second+"=one", "TMPDIR="+t.TempDir())
	h.expectTests("nothing", "m/child TestSays", "m/hard TestSays", "m/hidden TestElse", "m/hidden TestSays", "m/odd TestSays", "m/temp TestSays", "m/two TestSays")
	h.expectTests("no change", "m/hard TestSays", "m/odd TestSays")
	for _, want := range []string{
		"kept as go test does, with something that nobody knows, 1: it started its own program with variables",
		"not kept, as what they used is not known, 1: it asked for a name that does not fit into a line: ",
	} {
		if !strings.Contains(h.said, want) {
			t.Errorf("the run does not say %q", want)
		}
	}
	h.write("hidden/else_test.go", elseSays("two"))
	h.expectTests("an edit of a test beside the hidden child", "m/hard TestSays", "m/hidden TestElse", "m/hidden TestSays", "m/odd TestSays")
	h.write("child/word.txt", "one")
	h.expectTests("a file that the child reads", "m/child TestSays", "m/hard TestSays", "m/odd TestSays")
	h.env = append(h.env, second+"=two")
	h.expectTests("another value", "m/hard TestSays", "m/odd TestSays", "m/two TestSays")
	h.env = append(h.env, "TMPDIR="+t.TempDir())
	h.expectTests("another directory for temporary files", "m/hard TestSays", "m/odd TestSays", "m/temp TestSays")
}
