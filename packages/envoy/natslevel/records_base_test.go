package natslevel

import (
	"archive/tar"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const recordsPath = "packages/envoy/natslevel/records/"

func TestRecordsOfTheBaseStayAsTheyAre(t *testing.T) {
	head := map[string][]byte{}
	entries, err := fs.ReadDir(committed, "records")
	require.NoError(t, err)
	for _, entry := range entries {
		if !isRecord(entry.Name()) {
			continue
		}
		head[entry.Name()], err = fs.ReadFile(committed, "records/"+entry.Name())
		require.NoError(t, err)
	}
	base, firsts := baseRecords(t)
	t.Logf("the change base holds %d records, and %d files named 1.json", len(base), len(firsts))
	require.NoError(t, readable(base, head, firsts))
	require.Empty(t, changedRecords(base, head), "a record on main never changes: a change of a deny, an exempt grant, an account or a rule adds a level")
}

func TestChangedRecords(t *testing.T) {
	base := map[string][]byte{"1.json": []byte("one"), "2.json": []byte("two")}
	for _, row := range []struct {
		name string
		edit func(map[string][]byte)
		want []string
	}{
		{"an added record", func(head map[string][]byte) { head["3.json"] = []byte("three") }, nil},
		{"an edited record", func(head map[string][]byte) { head["1.json"] = []byte("one ") }, []string{"1.json"}},
		{"a deleted record", func(head map[string][]byte) { delete(head, "2.json") }, []string{"2.json"}},
		{"a renamed record", func(head map[string][]byte) {
			head["3.json"] = head["2.json"]
			delete(head, "2.json")
		}, []string{"2.json"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			head := maps.Clone(base)
			row.edit(head)
			require.Equal(t, row.want, changedRecords(base, head))
		})
	}
}

func TestAnEmptyBaseMustPredateTheFirstRecord(t *testing.T) {
	one := map[string][]byte{"1.json": []byte("one")}
	two := map[string][]byte{"1.json": []byte("one"), "2.json": []byte("two")}
	for _, row := range []struct {
		name       string
		base, head map[string][]byte
		firsts     []string
		want       string
	}{
		{name: "a base that holds records", base: one, head: two, firsts: []string{recordsPath + "1.json"}},
		{name: "a base before the first record, head at the first level", head: one},
		{name: "a base before the first record, head past the first level", head: two},
		{name: "a base whose archive lost its first record", head: two, firsts: []string{recordsPath + "1.json"}, want: "holds " + recordsPath + "1.json"},
		{name: "a base that holds its first record in another directory", head: two, firsts: []string{"packages/envoy/natslevel/levels/1.json"}, want: "holds packages/envoy/natslevel/levels/1.json"},
		{name: "a head without the first level", head: map[string][]byte{"2.json": []byte("two")}, want: "no first level"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := readable(row.base, row.head, row.firsts)
			if row.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, row.want)
		})
	}
}

func readable(base, head map[string][]byte, firsts []string) error {
	if len(base) != 0 {
		return nil
	}
	if _, first := head["1.json"]; !first {
		return errors.New("the change base holds no record, though the head has no first level")
	}
	if len(firsts) != 0 {
		return fmt.Errorf("the change base's archive holds no record, though the base holds %s: the archive lost the records, or the directory moved", strings.Join(firsts, ", "))
	}
	return nil
}

func isRecord(name string) bool { return strings.HasSuffix(name, ".json") }

func changedRecords(base, head map[string][]byte) []string {
	var changed []string
	for name, content := range base {
		if kept, held := head[name]; !held || !bytes.Equal(kept, content) {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

func baseRecords(t *testing.T) (map[string][]byte, []string) {
	t.Helper()
	relative := filepath.FromSlash(os.Getenv("LOGIN_LEVEL_RECORDS_BASE_STATE"))
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	state := "unset"
	repository := ""
	if relative != "" && root != "" {
		repository = filepath.Dir(filepath.Join(root, relative))
		content, err := os.ReadFile(filepath.Join(root, relative))
		require.NoError(t, err)
		state = strings.TrimSpace(string(content))
		paths, err := os.ReadFile(filepath.Join(repository, "paths"))
		require.NoError(t, err)
		require.Equal(t, []string{recordsPath}, strings.Fields(string(paths)), "MODULE.bazel's login_level_records_base reads other paths than this test")
	}
	switch state {
	case "base":
	case "none":
		t.Skip("this run has no change base")
	case "unset":
		const hint = "no change base: run Bazel with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS, as bazel/change_base.bzl says"
		require.NotEqual(t, "true", os.Getenv("GITHUB_ACTIONS"), hint)
		t.Skip(hint)
	default:
		t.Fatalf("the change-base repository's state is %q", state)
	}
	named, err := os.ReadFile(filepath.Join(repository, "named"))
	require.NoError(t, err)
	firsts := strings.FieldsFunc(string(named), func(r rune) bool { return r == 0 })
	archive, err := os.Open(filepath.Join(repository, "files.tar"))
	require.NoError(t, err)
	defer archive.Close()
	base := map[string][]byte{}
	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return base, firsts
		}
		require.NoError(t, err)
		name, ours := strings.CutPrefix(filepath.ToSlash(filepath.Clean(header.Name)), recordsPath)
		require.True(t, ours, "the change base's archive holds %s", header.Name)
		if !isRecord(name) {
			continue
		}
		base[name], err = io.ReadAll(reader)
		require.NoError(t, err)
	}
}
