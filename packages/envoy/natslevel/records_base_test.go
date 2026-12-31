package natslevel

import (
	"archive/tar"
	"bytes"
	"cmp"
	"errors"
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
	base, module := baseRecords(t)
	t.Logf("the change base holds %d records", len(base))
	require.NoError(t, readable(base, head, module))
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

func TestAnEmptyBaseMustPredateTheRecords(test *testing.T) {
	before := []byte(`module(name = "legion")`)
	after := []byte(`module(name = "legion")
change_base(name = "login_level_records_base")`)
	one := map[string][]byte{"1.json": []byte("one")}
	two := map[string][]byte{"1.json": []byte("one"), "2.json": []byte("two")}
	require.NoError(test, readable(nil, one, before))
	require.NoError(test, readable(nil, two, before))
	require.NoError(test, readable(one, two, after))
	require.ErrorContains(test, readable(nil, two, nil), "no record")
	require.ErrorContains(test, readable(nil, two, after), "no record")
	require.ErrorContains(test, readable(nil, one, after), "no record")
	require.ErrorContains(test, readable(nil, map[string][]byte{"2.json": []byte("two")}, before), "no record")
}

func readable(base, head map[string][]byte, module []byte) error {
	if len(base) != 0 {
		return nil
	}
	_, first := head["1.json"]
	if first && bytes.Contains(module, []byte(`module(name = "legion")`)) && !bytes.Contains(module, []byte("login_level_records_base")) {
		return nil
	}
	return errors.New("the change base holds no record: check that the base predates login levels and the archive includes the records directory")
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

func baseRecords(t *testing.T) (map[string][]byte, []byte) {
	t.Helper()
	relative := filepath.FromSlash(os.Getenv("LOGIN_LEVEL_RECORDS_BASE_STATE"))
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	state := "unset"
	if relative != "" && root != "" {
		content, err := os.ReadFile(filepath.Join(root, relative))
		require.NoError(t, err)
		state = strings.TrimSpace(string(content))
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
	archive, err := os.Open(filepath.Join(filepath.Dir(filepath.Join(root, relative)), "files.tar"))
	require.NoError(t, err)
	defer archive.Close()
	base := map[string][]byte{}
	var module []byte
	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return base, module
		}
		require.NoError(t, err)
		path := filepath.ToSlash(filepath.Clean(header.Name))
		if path == "MODULE.bazel" {
			module, err = io.ReadAll(reader)
			require.NoError(t, err)
			continue
		}
		name, ours := strings.CutPrefix(path, "packages/envoy/natslevel/records/")
		require.True(t, ours, "the change base's archive holds %s", header.Name)
		if !isRecord(name) {
			continue
		}
		base[name], err = io.ReadAll(reader)
		require.NoError(t, err)
	}
}
