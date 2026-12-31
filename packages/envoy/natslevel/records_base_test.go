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
	"regexp"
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

func TestAnEmptyBaseMustPredateTheRecords(t *testing.T) {
	before := []byte("module(name = \"legion\")\n")
	declared := []byte(`module(
    name = "legion",
)

change_base(
    name = "login_level_records_base",
    archive = True,
    paths = ["packages/envoy/natslevel/records/"],
)
`)
	moved := bytes.ReplaceAll(declared, []byte("natslevel/records/"), []byte("natslevel/levels/"))
	quoted := []byte("module(name = \"legion\")\n# change_base(name = \"login_level_records_base\", paths = [\"elsewhere/\"])\n")
	other := []byte("# module(name = \"legion\")\nmodule(name = \"other\")\n")
	one := map[string][]byte{"1.json": []byte("one")}
	two := map[string][]byte{"1.json": []byte("one"), "2.json": []byte("two")}
	for _, row := range []struct {
		name         string
		base, head   map[string][]byte
		module, want string
	}{
		{name: "a base that holds records", base: one, head: two, module: string(declared)},
		{name: "a base before the declaration, head at the first level", head: one, module: string(before)},
		{name: "a base before the declaration, head past the first level", head: two, module: string(before)},
		// Main 28a3347b declared the records and held none; its child e8541142 added 1.json.
		{name: "a base that declares the records at their path and holds none", head: two, module: string(declared)},
		{name: "a declaration in a comment", head: two, module: string(quoted)},
		{name: "a base that declares the records at another path", head: two, module: string(moved), want: "the directory moved"},
		{name: "an archive without the base's module", head: two, want: "no MODULE.bazel of Legion's"},
		{name: "another module", head: two, module: string(other), want: "no MODULE.bazel of Legion's"},
		{name: "a head without the first level", head: map[string][]byte{"2.json": []byte("two")}, module: string(before), want: "no first level"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := readable(row.base, row.head, []byte(row.module))
			if row.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, row.want)
		})
	}
}

// readable says whether the base's records stand for the base. A base that holds records does. A base
// that holds none does only if it predates the records: its MODULE.bazel is Legion's and declares
// login_level_records_base nowhere, or at recordsPath, since the declaration came before the first
// record. A base that declares the records at another path held them there: the directory moved.
func readable(base, head map[string][]byte, module []byte) error {
	if len(base) != 0 {
		return nil
	}
	if _, first := head["1.json"]; !first {
		return errors.New("the change base holds no record, though the head has no first level")
	}
	code := starlarkCode(module)
	if !legionModule.Match(code) {
		return errors.New("the change base holds no record and no MODULE.bazel of Legion's: the archive lacks the base's module")
	}
	if paths, declared := recordsDeclaration(code); declared && !slices.Contains(paths, recordsPath) {
		return fmt.Errorf("the change base holds no record, and its MODULE.bazel reads them from %q, not %s: the directory moved", paths, recordsPath)
	}
	return nil
}

const recordsPath = "packages/envoy/natslevel/records/"

var (
	legionModule    = regexp.MustCompile(`(?m)^module\(\s*name\s*=\s*"legion"`)
	changeBaseStart = regexp.MustCompile(`(?m)^change_base\(`)
	nameArgument    = regexp.MustCompile(`\bname\s*=\s*"([^"]*)"`)
	pathsArgument   = regexp.MustCompile(`\bpaths\s*=\s*\[([^\]]*)\]`)
	stringLiteral   = regexp.MustCompile(`"([^"]*)"`)
)

// recordsDeclaration reads the paths of the change_base call named login_level_records_base. The
// calls are literal, as bazel/stage-change-base.py requires, so a call ends at its first ) outside a
// string.
func recordsDeclaration(code []byte) (paths []string, declared bool) {
	for _, start := range changeBaseStart.FindAllIndex(code, -1) {
		arguments := code[start[1]:]
		quoted := false
		for end, c := range arguments {
			if c == '"' {
				quoted = !quoted
			} else if c == ')' && !quoted {
				arguments = arguments[:end]
				break
			}
		}
		name := nameArgument.FindSubmatch(arguments)
		if name == nil || string(name[1]) != "login_level_records_base" {
			continue
		}
		if list := pathsArgument.FindSubmatch(arguments); list != nil {
			for _, path := range stringLiteral.FindAllSubmatch(list[1], -1) {
				paths = append(paths, string(path[1]))
			}
		}
		return paths, true
	}
	return nil, false
}

// starlarkCode drops the comments of a Starlark file and keeps its strings, so that a name quoted in a
// comment neither declares nor names anything.
func starlarkCode(source []byte) []byte {
	code := make([]byte, 0, len(source))
	for i := 0; i < len(source); i++ {
		switch c := source[i]; {
		case c == '#':
			for i < len(source) && source[i] != '\n' {
				i++
			}
			if i < len(source) {
				code = append(code, '\n')
			}
		case c == '"' || c == '\'':
			quote := source[i : i+1]
			if bytes.HasPrefix(source[i:], bytes.Repeat(quote, 3)) {
				quote = source[i : i+3]
			}
			end := i + len(quote)
			for end < len(source) && !bytes.HasPrefix(source[end:], quote) {
				if source[end] == '\\' {
					end++
				}
				end++
			}
			end = min(end+len(quote), len(source))
			code = append(code, source[i:end]...)
			i = end - 1
		default:
			code = append(code, c)
		}
	}
	return code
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
		stateFile := filepath.Join(root, relative)
		content, err := os.ReadFile(stateFile)
		require.NoError(t, err)
		state = strings.TrimSpace(string(content))
		// MODULE.bazel names the paths that the archive holds. They must be the paths this test reads, or
		// an empty archive would say nothing about the base.
		paths, err := os.ReadFile(filepath.Join(filepath.Dir(stateFile), "paths"))
		require.NoError(t, err)
		require.Equal(t, []string{"MODULE.bazel", recordsPath}, strings.Fields(string(paths)),
			"MODULE.bazel's login_level_records_base reads other paths than this test")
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
		name, ours := strings.CutPrefix(path, recordsPath)
		require.True(t, ours, "the change base's archive holds %s", header.Name)
		if !isRecord(name) {
			continue
		}
		base[name], err = io.ReadAll(reader)
		require.NoError(t, err)
	}
}
