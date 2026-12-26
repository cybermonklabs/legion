package answers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	commit = "0123456789abcdef0123456789abcdef01234567"
	target = "//packages/envoy/internal/cistore:cistore_test"
)

func whole() *File {
	return &File{
		Format: Format, Commit: commit, Target: target, Binary: "b-1",
		Build: "a-build", Startup: "a-startup",
		Decls: map[string]string{"example.com/p.F": "a-f"},
	}
}

func write(t *testing.T, file *File) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "answers.json")
	handle, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Write(handle); err != nil {
		t.Fatal(err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAFileReadsBackAsItWasWritten(t *testing.T) {
	t.Parallel()
	file := whole()
	back, err := Read(write(t, file))
	if err != nil {
		t.Fatalf("reading what Write wrote: %v", err)
	}
	if back.Why() != "" {
		t.Fatalf("the file answers nothing: %s", back.Why())
	}
	for id, want := range file.Decls {
		if answer, held := back.Decl(id); !held || answer != want {
			t.Errorf("the answer of %s reads back as %q (held=%t), want %q", id, answer, held, want)
		}
	}
	if back.Build != file.Build || back.Startup != file.Startup || back.Binary != file.Binary || back.Commit != file.Commit || back.Target != file.Target {
		t.Errorf("the file reads back as %+v, want %+v", back, file)
	}
}

// A file whose answers were lost must never read as a binary that used none, so Read takes only a
// file that answers something or says why it answers nothing.
func TestReadRefusesAFileItCannotTellFromOneThatLostItsAnswers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*File)
		want   string
	}{
		"another format": {func(f *File) { f.Format = "go-answers/v0" }, "is not of the format"},
		"no commit":      {func(f *File) { f.Commit = "" }, "names no commit"},
		"no target":      {func(f *File) { f.Target = "" }, "names no target"},
		"no binary":      {func(f *File) { f.Binary = "" }, "names no binary"},
		"nothing at all": {func(f *File) {
			f.Build, f.Startup, f.Decls = "", "", nil
		}, "answers nothing and says no reason"},
	} {
		t.Run(name, func(t *testing.T) {
			file := whole()
			tc.change(file)
			if _, err := Read(write(t, file)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the refusal is %v, want one that holds %q", err, tc.want)
			}
		})
	}
	// The control: with nothing changed the same file is read.
	if _, err := Read(write(t, whole())); err != nil {
		t.Fatalf("a whole file was refused: %v", err)
	}
}

func TestReadRefusesAFileItCannotParse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"a line that does not parse": "{]\n",
		"a number that is no text":   `{"format":5319008.5}`,
		"a field named by a value":   `{"5319008":1}`,
		"a format that is a value":   `{"format":"5319008"}`,
		"a field it does not know":   `{"format":"` + Format + `","commit":"` + commit + `","target":"t","binary":"b","later":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Read(path); err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "5319008") {
				t.Fatalf("the refusal is %v, want one that names %s and quotes nothing it holds", err, path)
			}
		})
	}
	if _, err := Read(filepath.Join(dir, "none.json")); err == nil {
		t.Fatal("a file that is not there was read")
	}
}

// A run given no file and a run whose producer could see no closure both have to answer nothing,
// and to say so in the same way, so that one branch of the converter covers both.
func TestAFileThatAnswersNothingSaysWhyAndAnswersNoDeclaration(t *testing.T) {
	t.Parallel()
	unknown := whole()
	unknown.Unknown = "a //go:linkname the analysis does not follow"
	for name, tc := range map[string]struct {
		file *File
		want string
	}{
		"no file at all":           {nil, "was given no answers file"},
		"a producer that saw none": {unknown, unknown.Unknown},
		"a file with no start-up": {&File{Format: Format, Commit: commit, Target: target, Binary: "b-1", Build: "a-build",
			Decls: map[string]string{"example.com/p.F": "a-f"}}, "holds no build or start-up answer"},
	} {
		t.Run(name, func(t *testing.T) {
			if why := tc.file.Why(); !strings.Contains(why, tc.want) {
				t.Fatalf("the reason is %q, want one that holds %q", why, tc.want)
			}
			if tc.file != nil {
				if answer, held := tc.file.Decl("example.com/p.F"); held {
					t.Fatalf("a file that answers nothing gave the answer %q", answer)
				}
			}
		})
	}
	if why := whole().Why(); why != "" {
		t.Fatalf("a whole file says %q, and it answers", why)
	}
}
