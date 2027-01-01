package main

import (
	"bytes"
	"go/format"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureTestHead = `package shelf

import (
	"net/http"
	"testing"

	"example.test/app/kit"
)

func TestCase(t *testing.T) {
	h, book := http.NewServeMux(), struct{ ID string }{"b1"}
	_, _ = h, book`

const fixtureUse = `package shelf

func use(...any) {}

func later(run func()) { run() }

func pick(name string) string { return name }
`

func caseFile(name, body string) string {
	head := strings.Replace(fixtureTestHead, "TestCase", "Test"+name, 1)
	if !strings.Contains(body, "kit.") {
		head = strings.Replace(head, "\n\n\t\"example.test/app/kit\"", "", 1)
	}
	body = head + body + "\n}\n"
	formatted, err := format.Source([]byte(body))
	if err != nil {
		panic(err)
	}
	return string(formatted)
}

func writeFixture(t *testing.T, kit string) (root, input string) {
	t.Helper()
	root = t.TempDir()
	files := map[string]string{
		"go.mod": fixtureModule, "kit/kit.go": kit, "kit/input.json": fixtureInput, "shelf/use_test.go": fixtureUse,
	}
	for _, c := range fixtureCases {
		files["shelf/"+c.name+"_test.go"] = caseFile(c.name, c.before)
	}
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	return root, filepath.Join(root, "kit", "input.json")
}

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	paths, err := filepath.Glob(filepath.Join(root, "shelf", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(path)] = string(text)
	}
	return files
}

func runTool(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(args, &out); err != nil {
		t.Fatalf("routecalls %q: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func sitesOf(report, file string) []string {
	var sites []string
	for line := range strings.Lines(report) {
		verdict, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		place, what, _ := strings.Cut(rest, " ")
		if name, _, _ := strings.Cut(filepath.Base(place), ":"); name == file {
			sites = append(sites, verdict+" "+what)
		}
	}
	return sites
}

func TestMoveEachCase(t *testing.T) {
	root, input := writeFixture(t, fixtureKit)
	before := readTree(t, root)
	report := runTool(t, "-write", "-input", input, "./shelf")
	after := readTree(t, root)
	for _, c := range fixtureCases {
		t.Run(c.name, func(t *testing.T) {
			file := c.name + "_test.go"
			want := before[file]
			if c.after != "" {
				want = caseFile(c.name, c.after)
			}
			if after[file] != want {
				t.Errorf("the file is\n%s\nwant\n%s", after[file], want)
			}
			if got := sitesOf(report, file); !slices.Equal(got, c.sites) {
				t.Errorf("the report says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.sites, "\n"))
			}
		})
	}
}

func TestARunWithoutWriteReportsTheSameAndChangesNothing(t *testing.T) {
	root, input := writeFixture(t, fixtureKit)
	before := readTree(t, root)
	listed := runTool(t, "-input", input, "./shelf")
	if after := readTree(t, root); !maps.Equal(before, after) {
		t.Error("a run without -write changed a file")
	}
	if report := runTool(t, "-write", "-input", input, "./shelf"); report != listed {
		t.Errorf("the run with -write reports\n%s\nand the run without it\n%s", report, listed)
	}
}

func TestASecondRunChangesNothing(t *testing.T) {
	root, input := writeFixture(t, fixtureKit)
	runTool(t, "-write", "-input", input, "./shelf")
	after := readTree(t, root)
	again := runTool(t, "-write", "-input", input, "./shelf")
	if strings.Contains(again, "moved ") || !maps.Equal(after, readTree(t, root)) {
		t.Errorf("a second run moves something:\n%s", again)
	}
}

func TestTheCountSeparatesFoldersAndVersions(t *testing.T) {
	_, input := writeFixture(t, fixtureKit)
	report := runTool(t, "-input", input, "./shelf", "./kit")
	_, count, found := strings.Cut(report, countHead)
	if !found {
		t.Fatalf("the report holds no count:\n%s", report)
	}
	want := `
kit	v1	0	0	0	0	0	10
shelf	either	0	0	0	2	0	0
shelf	v1	39	17	9	25	2	0
shelf	v2	1	0	0	4	0	0
`
	if count != want {
		t.Errorf("the count is%swant%s\n%s", count, want, report)
	}
}

func TestAHelperIsReadByItsBody(t *testing.T) {
	kit := strings.ReplaceAll(fixtureKit, "/api/v1/shelves/", "/api/v2/shelves/")
	root, input := writeFixture(t, kit)
	before := readTree(t, root)["TakesAHelperThatGivesTheRawAnswer_test.go"]
	report := runTool(t, "-write", "-input", input, "./shelf")
	if want := "no helper sends this request"; !strings.Contains(report, "POST /api/v1/shelves/{shelf}/notes: "+want) {
		t.Errorf("the report does not say %q of a helper with another address:\n%s", want, report)
	}
	after := readTree(t, root)["TakesAHelperThatGivesTheRawAnswer_test.go"]
	if after == before || strings.Contains(after, "SendShelfNote") {
		t.Errorf("the file is\n%s", after)
	}
}

func TestASenderThatTakesNoSuchAddressIsRefused(t *testing.T) {
	_, input := writeFixture(t, fixtureKit)
	wrong := strings.Replace(fixtureInput, `"method": "method", "target": "target"`, `"method": "method", "target": "address"`, 1)
	if err := os.WriteFile(input, []byte(wrong), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-input", input, "./shelf"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "kit.Do takes no address") {
		t.Errorf("the run answers %v, want an error that names kit.Do and the parameter", err)
	}
}

func TestAHelperThatCannotBeReadIsRefused(t *testing.T) {
	sent := `return Do(t, h, http.MethodPost, "/api/v1/shelves/"+shelf+"/notes", input, "ann")`
	for name, c := range map[string]struct{ from, to, want string }{
		"no such function": {"func TakeNote(", "func TakeNotes(", "kit.TakeNote is no function"},
		"a wrapper that chooses": {
			sent, `return NoteAs(t, h, "/api/v1/shelves/"+shelf+"/notes", shelf)`,
			"read the helper kit.SendShelfNote: kit.NoteAs chooses what it sends",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if strings.Count(fixtureKit, c.from) != 1 {
				t.Fatalf("the kit does not hold %q once", c.from)
			}
			_, input := writeFixture(t, strings.Replace(fixtureKit, c.from, c.to, 1))
			if err := run([]string{"-input", input, "./shelf"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the run answers %v, want an error that says %q", err, c.want)
			}
		})
	}
}
