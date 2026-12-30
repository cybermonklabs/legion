package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reusego/answers"
	"github.com/sjawhar/legion/tools/reusego/record/convert"
)

const (
	answersCommit = "0123456789abcdef0123456789abcdef01234567"
	answersTarget = "//pkg:pkg_test"
	answersPath   = "example.com/answers/pkg"
)

// answersModule is a module whose test runs F, which returns K on the path it takes and calls G
// on the path it does not. An edit inside G therefore moves no syntax the test executed, and the
// content key of F closes over it.
var answersModule = map[string]string{
	"go.mod": "module example.com/answers\n\ngo 1.27\n",
	"pkg/lib.go": `package pkg

const K = 1

type Counter struct{ n int }

func (c *Counter) Add() int { c.n += K; return c.n }

func G() int { return K }

func F(b bool) int {
	if b {
		return G()
	}
	return K
}
`,
	"pkg/lib_test.go": `package pkg

import "testing"

func TestF(t *testing.T) {
	if F(false) != K {
		t.Fatal("F(false) is not K")
	}
	if (&Counter{}).Add() != K {
		t.Fatal("Add of a new counter is not K")
	}
}
`,
}

// producer is a checkout of the module and the command that answers it.
type producer struct {
	t    *testing.T
	dir  string
	runs int
}

func newProducer(t *testing.T) *producer {
	t.Helper()
	p := &producer{t: t, dir: t.TempDir()}
	for name, body := range answersModule {
		p.write(name, body)
	}
	cache := t.TempDir()
	for name, value := range map[string]string{
		"CGO_ENABLED": "0", "GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
		"LEGION_PLATFORM": "test", "BUILD_WORKSPACE_DIRECTORY": p.dir,
	} {
		t.Setenv(name, value)
	}
	return p
}

func (p *producer) write(name, body string) {
	p.t.Helper()
	path := filepath.Join(p.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *producer) edit(name, from, to string) {
	p.t.Helper()
	body := answersModule[name]
	if !strings.Contains(body, from) {
		p.t.Fatalf("%s holds no %q", name, from)
	}
	p.write(name, strings.Replace(body, from, to, 1))
}

// answer runs the real producer over the checkout and reads the file it wrote.
func (p *producer) answer() *answers.File {
	p.t.Helper()
	p.runs++
	out := filepath.Join(p.t.TempDir(), "answers.json")
	var stdout, stderr strings.Builder
	args := []string{
		"answers", "-store", filepath.Join(p.dir, ".keys"),
		"-commit", answersCommit, "-target", answersTarget, "-out", out, "./pkg",
	}
	if err := run(context.Background(), args, &stdout, &stderr); err != nil {
		p.t.Fatalf("run %d of the producer: %v\n%s\n%s", p.runs, err, stdout.String(), stderr.String())
	}
	file, err := answers.Read(out)
	if err != nil {
		p.t.Fatalf("the file of run %d: %v", p.runs, err)
	}
	if why := file.Why(); why != "" {
		p.t.Fatalf("run %d of the producer answers nothing: %s", p.runs, why)
	}
	return file
}

func answerOf(t *testing.T, file *answers.File, id string) string {
	t.Helper()
	answer, held := file.Decl(id)
	if !held {
		t.Fatalf("the producer gives %s no answer; it answered %v", id, slices.Sorted(maps.Keys(file.Decls)))
	}
	return answer
}

// The producer gives each declaration the content key of testkeys, which closes over everything
// the declaration mentions. The second run, with nothing edited, is the control: without it an
// answer that moves on every run would pass the edit rows below.
func TestTheAnswerOfADeclarationMovesWithWhatItRefersTo(t *testing.T) {
	p := newProducer(t)
	base := p.answer()
	if again := p.answer(); !maps.Equal(base.Decls, again.Decls) {
		t.Fatalf("two runs over one tree answer differently:\n%v\n%v", base.Decls, again.Decls)
	}
	if base.Binary == "" || base.Build == "" || base.Startup == "" {
		t.Fatalf("the file names the binary %q, the build %q and the start-up %q", base.Binary, base.Build, base.Startup)
	}

	p.edit("pkg/lib.go", "func G() int { return K }", "func G() int { return K + 1 }")
	moved := p.answer()
	for _, id := range []string{answersPath + ".G", answersPath + ".F"} {
		if answerOf(t, moved, id) == answerOf(t, base, id) {
			t.Errorf("the answer of %s is as it was, and an edit inside G is in what F mentions", id)
		}
	}
	for _, id := range []string{answersPath + ".K", answersPath + ".(Counter).Add"} {
		if answerOf(t, moved, id) != answerOf(t, base, id) {
			t.Errorf("the answer of %s moved, and the edit touched nothing it mentions", id)
		}
	}
}

// The converter looks each mark up by the identity the recorder marks it under. This test runs the
// real producer and gives its file to the real converter, so a producer that named a declaration
// otherwise than the recorder does fails here; a file written by hand could not show it.
func TestTheConverterAnswersEachMarkFromWhatTheProducerWrote(t *testing.T) {
	p := newProducer(t)
	file := p.answer()

	marked := []string{answersPath + ".F", answersPath + ".(Counter).Add"}
	raw := filepath.Join(t.TempDir(), "4121.jsonl")
	lines := `{"kind":"pkg","base":0,"path":"` + answersPath + `","decls":["` + marked[0] + `","` + marked[1] +
		`"],"hashes":["h-f","h-add"]}` + "\n" +
		`{"kind":"test","parts":["TestF"],"package":"` + answersPath + `","result":"pass","ids":"AAE="}` + "\n"
	if err := os.WriteFile(raw, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := reuse.Dir(filepath.Join(t.TempDir(), "records"))
	if err != nil {
		t.Fatal(err)
	}
	var notes strings.Builder
	opts := convert.Options{
		Target: answersTarget, Run: "run-1", Commit: answersCommit, Writer: "the-producer-step", Answers: file,
	}
	if err := convert.Run(t.Context(), store, opts, []string{raw}, &notes); err != nil {
		t.Fatalf("the conversion failed: %v\n%s", err, notes.String())
	}
	if strings.Contains(notes.String(), "do not answer") {
		t.Fatalf("the converter could not answer a mark of the run: %s", notes.String())
	}

	unit := reuse.Unit{Kind: reuse.UnitTest, Name: []string{answersTarget, answersPath, "TestF"}}
	set, err := store.Records(t.Context(), unit)
	if err != nil {
		t.Fatal(err)
	}
	held := set.Records()
	if len(held) != 1 {
		t.Fatalf("the store holds %d records of %s, want 1", len(held), unit)
	}
	want := []reuse.Read{
		{Question: reuse.Question{Kind: answers.DeclKind, Name: marked[0]}, Answer: reuse.Answer{Hash: answerOf(t, file, marked[0])}},
		{Question: reuse.Question{Kind: answers.DeclKind, Name: marked[1]}, Answer: reuse.Answer{Hash: answerOf(t, file, marked[1])}},
		{Question: reuse.Question{Kind: answers.BuildKind, Name: answersTarget}, Answer: reuse.Answer{Hash: file.Build}},
		{Question: reuse.Question{Kind: answers.StartupKind, Name: answersTarget}, Answer: reuse.Answer{Hash: file.Startup}},
	}
	if !slices.Equal(held[0].Reads, want) {
		t.Fatalf("the record holds the reads %+v, want %+v", held[0].Reads, want)
	}
}
