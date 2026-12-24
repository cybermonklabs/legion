//go:build natslive

package deployread_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/deployread"
	"github.com/sjawhar/envoy/internal/fanout/deployread/cases"
)

// windows is the directory of the recorded windows, one for each case of the deploy read's set.
var windows = filepath.Join("testdata", "windows")

// Each recorded window of the case set reads, through the program's --records path, to its verdict
// with every reason that held, printed as one JSON document, and the exit code the deploy step
// counts: 0 for keep, 3 for revert. One project's failure in some passes keeps the apply, and each
// other case reverts it, naming the partition, the pass or the project it reverts for.
func TestTheDeployReadDecidesEachRecordedWindow(t *testing.T) {
	partition := func(p uint32) *uint32 { return &p }
	for _, c := range []struct {
		window  string
		verdict deployread.Outcome
		reasons []deployread.Reason
	}{
		{"1-one-project-fails-in-some-passes", deployread.Keep, nil},
		{"2-every-project-of-one-pass-reads-no-visibility", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RulePassWithoutVisibility, PassSeq: 2500},
		}},
		{"3-every-project-of-one-pass-fails-its-repository-read", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RulePassWithEveryReadFailed, PassSeq: 2500},
		}},
		{"4-one-project-fails-in-every-pass", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RuleProjectFailingEveryPass, Project: "LEGION"},
		}},
		{"5-an-owner-is-missing", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RuleUnownedPartition, Partition: partition(1)},
			{Rule: deployread.RuleCheckpointStopped, Partition: partition(1)},
		}},
		{"6-a-checkpoint-stops-while-the-stream-grows", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RuleCheckpointStopped, Partition: partition(1)},
		}},
		{"8-no-pass-record-is-younger-than-60-seconds", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RuleNoRecentPass, PassSeq: 3000},
		}},
		{"9-the-lagging-rule-empties-every-line-of-one-pass", deployread.Revert, []deployread.Reason{
			{Rule: deployread.RulePassWithoutVisibility, PassSeq: 2500},
			{Rule: deployread.RulePassWithoutVisibility, PassSeq: 2600},
		}},
	} {
		t.Run(c.window, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := deployread.Run(context.Background(), []string{"--records", filepath.Join(windows, c.window)}, &stdout, &stderr, nil)
			want := map[deployread.Outcome]int{deployread.Keep: 0, deployread.Revert: 3}[c.verdict]
			if code != want {
				t.Fatalf("the deploy read of %s exited %d, want %d for %s; stdout %q, stderr %q", c.window, code, want, c.verdict, stdout.String(), stderr.String())
			}
			decoder := json.NewDecoder(&stdout)
			decoder.DisallowUnknownFields()
			var got deployread.Verdict
			if err := decoder.Decode(&got); err != nil {
				t.Fatalf("the deploy read of %s printed %q, not one verdict: %v", c.window, stdout.String(), err)
			}
			if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
				t.Fatalf("the deploy read of %s printed more than one JSON document: %q", c.window, stdout.String())
			}
			if got.Outcome != c.verdict || !slices.EqualFunc(got.Reasons, c.reasons, sameReason) {
				t.Fatalf("the deploy read of %s decided %s for %s, want %s for %s", c.window, got.Outcome, reasonsText(got.Reasons), c.verdict, reasonsText(c.reasons))
			}
		})
	}
}

// The recorded windows are what the generator writes now, byte for byte, file for file, so a field
// added to a value fan-out stores or a changed encoding cannot leave a window that still decodes
// but no longer holds what fan-out writes.
func TestTheRecordedWindowsMatchTheirGenerator(t *testing.T) {
	fresh := t.TempDir()
	if err := cases.Write(fresh); err != nil {
		t.Fatalf("run the generator into %s: %v", fresh, err)
	}
	want, got := tree(t, fresh), tree(t, windows)
	for name, data := range want {
		committed, ok := got[name]
		switch {
		case !ok:
			t.Errorf("%s is missing from %s", name, windows)
		case !bytes.Equal(committed, data):
			t.Errorf("%s in %s holds %q, the generator writes %q", name, windows, committed, data)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s in %s is no file the generator writes", name, windows)
		}
	}
	if t.Failed() {
		t.Log("write the windows again: " + cases.Command)
	}
}

// tree is every file under dir, by its slash path below dir, with its bytes.
func tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(name)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("read the files under %s: %v", dir, err)
	}
	return files
}

func sameReason(a, b deployread.Reason) bool {
	return a.Rule == b.Rule && a.Project == b.Project && a.PassSeq == b.PassSeq &&
		(a.Partition == nil) == (b.Partition == nil) && (a.Partition == nil || *a.Partition == *b.Partition)
}

func reasonsText(reasons []deployread.Reason) string {
	text, err := json.Marshal(reasons)
	if err != nil {
		return err.Error()
	}
	return string(text)
}
