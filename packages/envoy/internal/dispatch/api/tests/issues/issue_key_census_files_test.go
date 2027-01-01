//go:build testhooks

package issues_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const issueKeyCensusFolder = "../../testdata/issue_key_census"

type issueKeyCensusRow struct{ takes, read, at string }

// readIssueKeyCensus reads what the write routes of Dispatch's server take as an issue key, from
// each .txt file of the folder. A row is <request type> <JSON path> issue|none: "issue" where the
// route takes the value as an issue key, and "none" for every other value. A map's keys have the
// path with {key}, its values the path with {}. A field whose contents the census cannot walk (raw
// JSON, any, bytes, or a value with its own decoding that takes a JSON object or array) says after
// its class how the server reads those contents; no other field may. The request type "path"
// stands for the paths of the routes, and its JSON path is a wildcard after the literal segment
// before it. Each "issue" needs a row in issueKeyPathRows or issueKeyBodyRows.
//
// Each subject keeps its rows in <subject>.txt, with the name that module_<subject>_test.go has for it.
// The rows of a request type go to the subject that owns the write routes which take it, and the row
// of a wildcard to the subject that owns the routes with its segment. Where these are routes of
// several subjects, the rows go to the subject that owns the thing which the type or the segment names.
func readIssueKeyCensus(folder string) (map[string]map[string]issueKeyCensusRow, error) {
	files, err := filepath.Glob(filepath.Join(folder, "*.txt"))
	if err != nil {
		return nil, fmt.Errorf("list the files of the census: %w", err)
	}
	census := map[string]map[string]issueKeyCensusRow{}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read the census: %w", err)
		}
		for index, line := range strings.Split(string(text), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 {
				continue
			}
			at := fmt.Sprintf("%s:%d", file, index+1)
			if len(fields) < 3 || fields[2] != "issue" && fields[2] != "none" {
				return nil, fmt.Errorf("%s: %q is not <request type> <JSON path> issue|none [how the server reads it]", at, line)
			}
			if census[fields[0]] == nil {
				census[fields[0]] = map[string]issueKeyCensusRow{}
			}
			if other, twice := census[fields[0]][fields[1]]; twice {
				return nil, fmt.Errorf("%s and %s both record %s %s: one file holds a row", other.at, at, fields[0], fields[1])
			}
			census[fields[0]][fields[1]] = issueKeyCensusRow{takes: fields[2], read: strings.Join(fields[3:], " "), at: at}
		}
	}
	if len(census) == 0 {
		return nil, fmt.Errorf("no row of the census stands in a .txt file of %s", folder)
	}
	return census, nil
}

func TestTheIssueKeyCensusReadsEachModulesFile(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"one row in two files", map[string]string{"asks.txt": "path asks/{id} none\n", "posts.txt": "path comments/{id} none\npath asks/{id} issue\n"},
			[]string{"asks.txt:1", "posts.txt:2", "path asks/{id}"}},
		{"a row that says neither", map[string]string{"asks.txt": "path asks/{id}\n"}, []string{"asks.txt:1", "issue|none"}},
		{"a file with no row", map[string]string{"asks.txt": "\n"}, []string{"no row"}},
		{"no file", nil, []string{"no row"}},
	} {
		folder := t.TempDir()
		writeIssueKeyCensus(t, folder, test.files)
		if _, err := readIssueKeyCensus(folder); err == nil || slices.ContainsFunc(test.want, func(part string) bool { return !strings.Contains(err.Error(), part) }) {
			t.Errorf("%s: reading the census answered %v, want an error that holds %q", test.name, err, test.want)
		}
	}
	if _, err := readIssueKeyCensus(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Error("reading a folder that does not exist answered a census, want an error")
	}
	folder := t.TempDir()
	writeIssueKeyCensus(t, folder, map[string]string{"asks.txt": "path asks/{id} none\n", "posts.txt": "path issues/{key} issue as the key of a message's issue\n"})
	census, err := readIssueKeyCensus(folder)
	if err != nil {
		t.Fatalf("read a census of two files: %v", err)
	}
	if rows := census["path"]; len(rows) != 2 || rows["asks/{id}"].takes != "none" || rows["asks/{id}"].read != "" ||
		rows["issues/{key}"].takes != "issue" || rows["issues/{key}"].read != "as the key of a message's issue" {
		t.Errorf("a census of two files holds %v, want the row of each", census)
	}
}

func writeIssueKeyCensus(t *testing.T, folder string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
