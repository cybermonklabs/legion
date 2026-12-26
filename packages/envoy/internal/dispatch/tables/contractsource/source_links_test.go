package contractsource

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRepositoryFilesSourceLinksRetainCanonicalIdentity(t *testing.T) {
	files := fstest.MapFS{
		"query.sql":    {Mode: fs.ModeSymlink, Data: []byte("sql/read.sql")},
		"queries":      {Mode: fs.ModeSymlink, Data: []byte("sql")},
		"sql/read.sql": {Data: []byte("select label from entries;")},
	}
	got, err := RepositoryFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"query.sql":    "symlink\x00sql/read.sql",
		"queries":      "symlink\x00sql",
		"sql/read.sql": "select label from entries;",
	} {
		sum := sha256.Sum256([]byte(data))
		if got[name] != hex.EncodeToString(sum[:]) {
			t.Errorf("identity of %s = %q; want original link or canonical bytes", name, got[name])
		}
	}
	if len(got) != 3 {
		t.Fatalf("identities = %v; aliases must not replace canonical paths", got)
	}
	files["sql/read.sql"].Data = []byte("select id from entries;")
	changed, err := RepositoryFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if maps.Equal(got, changed) || got["query.sql"] != changed["query.sql"] || got["queries"] != changed["queries"] {
		t.Fatalf("target mutation lost separate link and target identities: before=%v after=%v", got, changed)
	}
}

func TestRepositoryFilesSourceLinksRefuseUnboundClosure(t *testing.T) {
	for _, row := range []struct {
		name  string
		files fstest.MapFS
		want  []string
	}{
		{"omitted file", fstest.MapFS{"alias.sql": {Mode: fs.ModeSymlink, Data: []byte("missing.sql")}}, []string{"alias.sql", "missing.sql"}},
		{"omitted directory", fstest.MapFS{"alias": {Mode: fs.ModeSymlink, Data: []byte("missing")}}, []string{"alias", "missing"}},
		{"absolute", fstest.MapFS{"alias": {Mode: fs.ModeSymlink, Data: []byte("/outside")}}, []string{"alias", "/outside"}},
		{"relative escape", fstest.MapFS{"alias": {Mode: fs.ModeSymlink, Data: []byte("../outside")}}, []string{"alias", "../outside"}},
		{"escaping parent", fstest.MapFS{"alias": {Mode: fs.ModeSymlink, Data: []byte("parent/read.sql")}, "parent": {Mode: fs.ModeSymlink, Data: []byte("../outside")}}, []string{"alias", "parent", "../outside"}},
		{"escape before dotdot", fstest.MapFS{"alias": {Mode: fs.ModeSymlink, Data: []byte("parent/../read.sql")}, "parent": {Mode: fs.ModeSymlink, Data: []byte("../outside")}, "read.sql": {Data: []byte("select 1")}}, []string{"alias", "parent", "../outside"}},
		{"file cycle", fstest.MapFS{"a": {Mode: fs.ModeSymlink, Data: []byte("b")}, "b": {Mode: fs.ModeSymlink, Data: []byte("a")}}, []string{"a", "b", "cycle"}},
		{"directory cycle", fstest.MapFS{"a/loop": {Mode: fs.ModeSymlink, Data: []byte(".")}, "a/read.sql": {Data: []byte("select 1")}}, []string{"a/loop", "cycle"}},
		{"special target", fstest.MapFS{"a": {Mode: fs.ModeSymlink, Data: []byte("pipe")}, "pipe": {Mode: fs.ModeNamedPipe}}, []string{"a", "pipe"}},
		{"excluded target", fstest.MapFS{"alias.sql": {Mode: fs.ModeSymlink, Data: []byte("testdata/read.sql")}, "testdata/read.sql": {Data: []byte("select label from entries")}}, []string{"alias.sql", "testdata"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := RepositoryFiles(row.files)
			if err == nil {
				t.Fatal("unbound link closure accepted")
			}
			for _, want := range row.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not identify %q", err, want)
				}
			}
		})
	}
}

func TestRepositoryFilesSourceLinksBoundDepth(t *testing.T) {
	files := fstest.MapFS{"target.sql": {Data: []byte("select 1")}}
	for i := range 64 {
		target := "target.sql"
		if i != 63 {
			target = fmt.Sprintf("link%02d", i+1)
		}
		files[fmt.Sprintf("link%02d", i)] = &fstest.MapFile{Mode: fs.ModeSymlink, Data: []byte(target)}
	}
	if _, err := RepositoryFiles(files); err == nil || !strings.Contains(err.Error(), "link00") {
		t.Fatalf("unbounded link chain accepted: %v", err)
	}
}

func TestRepositoryFilesSourceLinksNeverReadThroughUnprovedParents(t *testing.T) {
	files := &sourceLinkGuardFS{MapFS: fstest.MapFS{
		"a-alias":  {Mode: fs.ModeSymlink, Data: []byte("parent/../read.sql")},
		"parent":   {Mode: fs.ModeSymlink, Data: []byte("../outside")},
		"read.sql": {Data: []byte("select 1")},
	}}
	if _, err := RepositoryFiles(files); err == nil {
		t.Fatal("escaping intermediate link accepted")
	}
	if len(files.unsafe) != 0 {
		t.Fatalf("accessed unproved parent paths: %v", files.unsafe)
	}
}

type sourceLinkGuardFS struct {
	fstest.MapFS
	unsafe []string
	calls  []string
}

func (files *sourceLinkGuardFS) Lstat(name string) (fs.FileInfo, error) {
	if name == "nested/read.sql" {
		files.calls = append(files.calls, "resolved target")
	}
	if strings.HasPrefix(name, "parent/") {
		files.unsafe = append(files.unsafe, name)
	}
	return files.MapFS.Lstat(name)
}

func (files *sourceLinkGuardFS) ReadFile(name string) ([]byte, error) {
	if strings.HasPrefix(name, "parent/") || name == "a-alias" {
		files.unsafe = append(files.unsafe, name)
	}
	if name == "nested/read.sql" {
		files.calls = append(files.calls, "target bytes")
	}
	return files.MapFS.ReadFile(name)
}

func TestArtifactSourceLinksKeepCompiledGoAliases(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod":           "module example.com/artifactlink\n\ngo 1.27\n",
		"main.go":          "package main\nimport \"example.com/artifactlink/linked\"\nfunc main() { helper(); linked.Read() }\n",
		"input/helper.txt": "package main\nfunc helper() {}\n",
		"original/read.go": "package linked\nfunc Read() {}\n",
	})
	for alias, target := range map[string]string{"helper.go": "input/helper.txt", "linked": "original"} {
		if err := os.Symlink(target, filepath.Join(root, alias)); err != nil {
			t.Fatal(err)
		}
	}
	program := semanticProgram(t, root)
	summary, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"root/helper.go", "root/linked/read.go"} {
		if summary.Files[alias] == "" {
			t.Fatalf("compiler did not select linked source %s: %v", alias, summary.Files)
		}
	}
	coverage, err := ExpectedCoverage(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := SealSummary(&summary, &coverage); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	summaryPath, coveragePath := filepath.Join(out, "summary.json"), filepath.Join(out, "coverage.json")
	writeJSONFile(t, summaryPath, summary)
	writeJSONFile(t, coveragePath, coverage)
	if _, err := ReadArtifact(summaryPath, coveragePath, sampleRevision, os.DirFS(root)); err != nil {
		t.Fatalf("bound compiled aliases refused: %v", err)
	}
	for _, target := range []string{"input/helper.txt", "original/read.go"} {
		t.Run(target, func(t *testing.T) {
			name := filepath.Join(root, target)
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, append(data, []byte("\nvar changed = 1\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadArtifact(summaryPath, coveragePath, sampleRevision, os.DirFS(root)); err == nil {
				t.Fatal("changed canonical target accepted")
			}
			if err := os.WriteFile(name, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadArtifact(summaryPath, coveragePath, sampleRevision, os.DirFS(root)); err == nil {
				t.Fatal("omitted canonical target accepted")
			}
			if err := os.WriteFile(name, data, 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, target := range []string{"absent", "../outside", "helper.go"} {
		if err := os.Remove(filepath.Join(root, "helper.go")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, "helper.go")); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadArtifact(summaryPath, coveragePath, sampleRevision, os.DirFS(root)); err == nil {
			t.Fatalf("changed link to %q accepted", target)
		}
	}
}

func TestRepositoryFilesSourceLinksResolveDotdotAfterParentLinks(t *testing.T) {
	files := &sourceLinkGuardFS{MapFS: fstest.MapFS{
		"alias.sql":       {Mode: fs.ModeSymlink, Data: []byte("parent/../read.sql")},
		"parent":          {Mode: fs.ModeSymlink, Data: []byte("nested/deeper")},
		"nested/deeper":   {Mode: fs.ModeDir},
		"nested/read.sql": {Data: []byte("select label from entries;")},
		"read.sql":        {Data: []byte("select id from entries;")},
	}}
	if _, err := RepositoryFiles(files); err != nil {
		t.Fatal(err)
	}
	if len(files.calls) == 0 || files.calls[0] != "resolved target" {
		t.Fatalf("physical target was not verified before its bytes were read: %v", files.calls)
	}
}

func TestRepositoryFilesSourceLinksPreserveApprovedExclusions(t *testing.T) {
	files := fstest.MapFS{
		"alias":                       {Mode: fs.ModeSymlink, Data: []byte("source")},
		"source/read.sql":             {Data: []byte("select label from entries;")},
		"source/read_test.go":         {Data: []byte("package source")},
		"source/testdata/ignored.sql": {Data: []byte("select unknown from entries;")},
		"testdata/link":               {Mode: fs.ModeSymlink, Data: []byte("../../outside")},
	}
	got, err := RepositoryFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["alias"] == "" || got["source/read.sql"] == "" {
		t.Fatalf("protected closure changed source exclusions: %v", got)
	}
}

func TestRepositoryFilesSourceLinksRefuseUnreadTargets(t *testing.T) {
	files := sourceUnreadLinkFS{MapFS: fstest.MapFS{
		"alias.sql":  {Mode: fs.ModeSymlink, Data: []byte("target.sql")},
		"target.sql": {Data: []byte("select label from entries;")},
	}}
	if _, err := RepositoryFiles(files); err == nil || !strings.Contains(err.Error(), "target.sql") {
		t.Fatalf("unread canonical target accepted: %v", err)
	}
}

type sourceUnreadLinkFS struct {
	fstest.MapFS
}

func (files sourceUnreadLinkFS) ReadFile(name string) ([]byte, error) {
	if name == "target.sql" {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrPermission}
	}
	return files.MapFS.ReadFile(name)
}

func TestRepositoryFilesSourceLinksRefuseDuplicateTargetEntries(t *testing.T) {
	files := sourceDuplicateLinkFS{MapFS: fstest.MapFS{
		"alias":           {Mode: fs.ModeSymlink, Data: []byte("target")},
		"target/read.sql": {Data: []byte("select 1;")},
	}}
	if _, err := RepositoryFiles(files); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate target entries accepted: %v", err)
	}
}

type sourceDuplicateLinkFS struct {
	fstest.MapFS
}

func (files sourceDuplicateLinkFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := files.MapFS.ReadDir(name)
	if name == "target" && err == nil {
		entries = append(entries, entries[0])
	}
	return entries, err
}

func TestRepositoryFilesSourceLinksBoundDirectoryClosure(t *testing.T) {
	files := fstest.MapFS{"alias": {Mode: fs.ModeSymlink, Data: []byte("target")}}
	dir := "target"
	for range 258 {
		dir += "/nested"
	}
	files[dir] = &fstest.MapFile{Mode: fs.ModeDir}
	if _, err := RepositoryFiles(files); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("unbounded directory closure accepted: %v", err)
	}
}

func TestRepositoryFilesSourceLinksRequireNonFollowingMetadata(t *testing.T) {
	files := sourceNoLinkMetadataFS{FS: fstest.MapFS{
		"alias.sql":  {Mode: fs.ModeSymlink, Data: []byte("target.sql")},
		"target.sql": {Data: []byte("select 1;")},
	}}
	if _, err := RepositoryFiles(files); err == nil {
		t.Fatal("link accepted without non-following filesystem metadata")
	}
}

type sourceNoLinkMetadataFS struct {
	fs.FS
}
