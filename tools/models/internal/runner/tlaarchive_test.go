package runner

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

const (
	archiveMain    = "tests/models/m/model.qnt"
	archiveImport  = "tests/models/m/lib.qnt"
	archiveModule  = "main"
	archiveQuint   = "0.35.0"
	archiveApaVer  = "0.62.4"
	archiveJavaVer = "21.0.13.1"
	archiveTLA     = "---- MODULE main ----\n\\* from the build action\n====\n"
)

type archiveMember struct {
	name, body string
}

func writeArchive(t *testing.T, srcdir, name string, members []archiveMember) {
	t.Helper()
	path := filepath.Join(srcdir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	archive := tar.NewWriter(file)
	for _, member := range members {
		if err := archive.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: member.name, Mode: 0o644, Size: int64(len(member.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(member.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
}

func archiveParts(main, module, quint, apalache, java, model, imported, tla string) []archiveMember {
	return []archiveMember{
		{tlaOptionsMember, tlaOptions(main, module, quint, apalache, java)},
		{archiveImport, imported},
		{archiveMain, model},
		{module + ".tla", tla},
	}
}

func archiveFixture(t *testing.T) (*search, string, string) {
	t.Helper()
	tree, srcdir, java := t.TempDir(), t.TempDir(), t.TempDir()
	file(t, tree, archiveMain, "module main {\n  import lib.* from \"./lib\"\n}\n")
	file(t, tree, archiveImport, "module lib {\n}\n")
	file(t, java, "release", "IMPLEMENTOR=\"Eclipse Adoptium\"\nJAVA_VERSION=\""+archiveJavaVer+"\"\n")
	env := checker.Env{"TEST_SRCDIR": srcdir, "JAVA_HOME": java, "QUINT_VERSION": archiveQuint}
	s := &session{Runner: Runner{Root: tree}, work: t.TempDir(), env: env, apalache: archiveApaVer}
	return &search{session: s}, tree, srcdir
}

func archivedFor(t *testing.T, q *search, tree string) ([]byte, error) {
	t.Helper()
	return q.archivedModule(tree, filepath.Join(tree, archiveMain), archiveModule)
}

func modelBytes(t *testing.T, tree, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(tree, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestTheRunReadsTheTLAOfTheArchiveOfItsOwnOptionsAndModel(t *testing.T) {
	q, tree, srcdir := archiveFixture(t)
	writeArchive(t, srcdir, "model-tla/main.tar", archiveParts(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer,
		modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
	q.env[tlaArchivesEnv] = "model-tla/main.tar"
	body, err := archivedFor(t, q, tree)
	if err != nil || string(body) != archiveTLA {
		t.Fatalf("archived module: %q, %v; want the archive's TLA+", body, err)
	}
	dir, err := q.fromArchive(tree, filepath.Join(tree, archiveMain), archiveModule)
	if err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(dir, archiveModule+".tla"))
	if err != nil || string(written) != archiveTLA {
		t.Fatalf("written module: %q, %v; want the archive's TLA+", written, err)
	}
}

func TestTheRunRefusesAnArchiveOfOtherPinsAnotherModuleOrAnotherModel(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		archive    func(t *testing.T, tree, srcdir string)
		tree       func(t *testing.T, tree string)
	}{
		{
			name: "another Quint pin",
			want: "no archive of " + tlaArchivesEnv + " holds the TLA+ of main",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", archiveParts(archiveMain, archiveModule, "0.34.0", archiveApaVer, archiveJavaVer,
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
			},
		},
		{
			name: "another Apalache pin",
			want: "no archive of " + tlaArchivesEnv + " holds the TLA+ of main",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", archiveParts(archiveMain, archiveModule, archiveQuint, "0.61.0", archiveJavaVer,
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
			},
		},
		{
			name: "another Java pin",
			want: "no archive of " + tlaArchivesEnv + " holds the TLA+ of main",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", archiveParts(archiveMain, archiveModule, archiveQuint, archiveApaVer, "17.0.1",
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
			},
		},
		{
			name: "another module",
			want: "no archive of " + tlaArchivesEnv + " holds the TLA+ of main",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/other.tar", archiveParts(archiveMain, "other", archiveQuint, archiveApaVer, archiveJavaVer,
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
			},
		},
		{
			name: "a changed model byte",
			want: "holds another " + archiveMain + " than this run reads",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", archiveParts(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer,
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
			},
			tree: func(t *testing.T, tree string) {
				file(t, tree, archiveMain, "module main {\n  import lib.* from \"./lib\"\n  val changed = 1\n}\n")
			},
		},
		{
			name: "an import the archive does not hold",
			want: "holds no " + archiveImport + ", which this run reads",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", []archiveMember{
					{tlaOptionsMember, tlaOptions(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer)},
					{archiveMain, modelBytes(t, tree, archiveMain)},
					{archiveModule + ".tla", archiveTLA},
				})
			},
		},
		{
			name: "no TLA+ module in the archive",
			want: "holds no main.tla",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", []archiveMember{
					{tlaOptionsMember, tlaOptions(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer)},
					{archiveImport, modelBytes(t, tree, archiveImport)},
					{archiveMain, modelBytes(t, tree, archiveMain)},
				})
			},
		},
		{
			name: "two TLA+ modules in one archive",
			want: "holds 2 TLA+ modules, want main.tla alone",
			archive: func(t *testing.T, tree, srcdir string) {
				writeArchive(t, srcdir, "model-tla/main.tar", append(archiveParts(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer,
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA),
					archiveMember{"other.tla", "---- MODULE other ----\n====\n"}))
			},
		},
		{
			name: "two archives of one key",
			want: "2 archives of " + tlaArchivesEnv + " hold the TLA+ of main",
			archive: func(t *testing.T, tree, srcdir string) {
				parts := archiveParts(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer,
					modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA)
				writeArchive(t, srcdir, "model-tla/main.tar", parts)
				writeArchive(t, srcdir, "model-tla/again.tar", parts)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, tree, srcdir := archiveFixture(t)
			tc.archive(t, tree, srcdir)
			if tc.tree != nil {
				tc.tree(t, tree)
			}
			names, err := filepath.Glob(filepath.Join(srcdir, "model-tla", "*.tar"))
			if err != nil || len(names) == 0 {
				t.Fatalf("archives: %v, %v", names, err)
			}
			for i, name := range names {
				names[i], _ = filepath.Rel(srcdir, name)
			}
			q.env[tlaArchivesEnv] = strings.Join(names, " ")
			body, err := archivedFor(t, q, tree)
			if err == nil {
				t.Fatalf("read %q; want a refusal naming %q", body, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %q; want one naming %q", err, tc.want)
			}
		})
	}
}

func TestTheRunRefusesArchivesItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name, env, want string
		members         []archiveMember
		srcdir          string
	}{
		{
			name: "no archive named",
			env:  "   ",
			want: "names no .tar archive",
		},
		{
			name:   "runfiles root is not absolute",
			env:    "model-tla/main.tar",
			srcdir: "runfiles",
			want:   "is no absolute path",
		},
		{
			name:    "options are not the first member",
			env:     "model-tla/main.tar",
			members: []archiveMember{{archiveMain, "model"}, {tlaOptionsMember, "options\n"}},
			want:    "holds " + archiveMain + " first, want " + tlaOptionsMember,
		},
		{
			name:    "a member outside the repository",
			env:     "model-tla/main.tar",
			members: []archiveMember{{tlaOptionsMember, "options\n"}, {"../escape.qnt", "model"}},
			want:    "which is no path of this repository",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, tree, srcdir := archiveFixture(t)
			if tc.members != nil {
				writeArchive(t, srcdir, "model-tla/main.tar", tc.members)
			}
			if tc.srcdir != "" {
				q.env["TEST_SRCDIR"] = tc.srcdir
			}
			q.env[tlaArchivesEnv] = tc.env
			if _, err := archivedFor(t, q, tree); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal %v; want one naming %q", err, tc.want)
			}
		})
	}
}

func TestTheArchivedRunStartsNoTranspile(t *testing.T) {
	q, tree, srcdir := archiveFixture(t)
	writeArchive(t, srcdir, "model-tla/main.tar", archiveParts(archiveMain, archiveModule, archiveQuint, archiveApaVer, archiveJavaVer,
		modelBytes(t, tree, archiveMain), modelBytes(t, tree, archiveImport), archiveTLA))
	q.env[tlaArchivesEnv] = "model-tla/main.tar"
	if !q.session.archived() {
		t.Fatal("the session does not read the archives its target declares")
	}
	q.Capture = func(_ context.Context, c checker.Command) checker.Output {
		t.Fatalf("started %v while the archives are declared", c.Args)
		return checker.Output{}
	}
	m, out, err := q.session.transpiled(t.Context(), q, tree, filepath.Dir(filepath.Join(tree, archiveMain)), filepath.Join(tree, archiveMain), archiveModule, time.Minute)
	if err != nil || out.Elapsed != nil {
		t.Fatalf("transpiled: %v (%+v)", err, out)
	}
	written, err := os.ReadFile(filepath.Join(m.dir, archiveModule+".tla"))
	if err != nil || string(written) != archiveTLA {
		t.Fatalf("written module: %q, %v; want the archive's TLA+", written, err)
	}
}
