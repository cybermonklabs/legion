package conflicts

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type step3Fixture struct {
	h                          *handler
	r                          *repository
	g                          *gitRunner
	parent, protected          string
	changes                    []string
	items                      []step3Compare
	missingTree, missingBlobAt string
}

func newStep3Fixture(t *testing.T) *step3Fixture {
	t.Helper()
	return newStep3FixtureOn(t, newHandler(t.TempDir(), "file:///unreadable", 1, false), 2)
}

func newStep3FixtureOn(t *testing.T, h *handler, changes int) *step3Fixture {
	t.Helper()
	r, err := h.repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.fetchMissing(t.Context(), remote{}, nil); err != nil {
		t.Fatal(err)
	}
	g := &gitRunner{repo: r, dir: r.dir}
	git := func(in string, args ...string) string {
		t.Helper()
		out, err := g.run(t.Context(), []byte(in), args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(parent, label, overlap, away string) string {
		var contents strings.Builder
		for i := range 32 {
			switch i {
			case 3:
				fmt.Fprintln(&contents, overlap)
			case 24:
				fmt.Fprintln(&contents, away)
			default:
				fmt.Fprintln(&contents, i)
			}
		}
		blob := git(contents.String(), "hash-object", "-w", "--stdin")
		tree := git("100644 blob "+blob+"\tf\n", "mktree")
		if parent == "" {
			return git(label, "commit-tree", tree)
		}
		return git(label, "commit-tree", tree, "-p", parent)
	}
	f := &step3Fixture{h: h, r: r, g: g}
	root := commit("", "root", "common", "away")
	f.parent = commit(root, "parent", "parent", "away")
	f.protected = commit(root, "protected", "protected", "away")
	for k := range changes {
		label := fmt.Sprint("change ", k)
		f.changes = append(f.changes, commit(f.parent, label, "parent", label))
	}
	r.enterBase(t.Context(), f.parent)
	before, err := r.beforeStep(t.Context(), g, f.parent, f.protected)
	if err != nil || !before.before.conflicted {
		t.Fatalf("step 2 = %+v, %v, want a conflict", before, err)
	}
	for _, change := range f.changes {
		r.landings.putBatch(map[landingKey]landing{{base: f.parent, head: change}: {parent: f.parent, change: change}})
		r.changeDiffs.putBatch(map[changeDiffKey]*diffSummary{{parent: f.parent, change: change}: {eligible: false}})
		ours, ok := g.mergeTreeFullBatch(t.Context(), []byte(change+" "+f.protected+"\n"))
		if !ok || len(ours) != 1 || !ours[0].conflicted {
			t.Fatalf("step 1 of %s = %+v, want a conflict", change, ours)
		}
		applied, ok := g.mergeTreeFullBatch(t.Context(), []byte(f.parent+" -- "+change+" "+before.landed+"\n"))
		if !ok || len(applied) != 1 || applied[0].conflicted || applied[0].tree == ours[0].tree {
			t.Fatalf("step 3 of %s = %+v, want a clean merge unlike step 1's", change, applied)
		}
		f.items = append(f.items, step3Compare{parent: f.parent, change: change, ours: ours[0], before: before.before, applied: applied[0]})
	}
	f.missingTree = strings.Repeat("e", len(f.parent))
	f.missingBlobAt = git("100644 blob "+strings.Repeat("d", len(f.parent))+"\tf\n", "mktree", "--missing")
	return f
}

func (f *step3Fixture) calls(subcommand string) int64 {
	f.r.statsMu.Lock()
	defer f.r.statsMu.Unlock()
	return f.r.gitStats[subcommand].Calls
}

func (f *step3Fixture) questions() []Question {
	qs := make([]Question, len(f.changes))
	for k, change := range f.changes {
		qs[k] = Question{Head: change, Protected: f.protected}
	}
	return qs
}

func TestAStep3AnswerUnderADeadlineIsPublishedBeforeTheNextComparisonRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		deadline   time.Time
		wantSecond Verdict
	}{
		{"a request with a deadline compares one question at a time", time.Now().Add(time.Hour), VerdictError},
		{"a request without a deadline compares them in one batch", time.Time{}, VerdictClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStep3Fixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := Request{Repo: "o/r", Base: f.parent, Questions: f.questions(), Deadline: tc.deadline}
			answers := make(map[int]Answer)
			f.h.answerBatch(ctx, f.r, req, []int{0, 1}, func(k int, a Answer) {
				answers[k] = a
				if len(answers) == 1 {
					cancel()
				}
			})
			if first := answers[0]; first.Verdict != VerdictClean {
				t.Fatalf("the first question = %+v, want clean", first)
			}
			second := answers[1]
			if second.Verdict != tc.wantSecond {
				t.Fatalf("the second question = %+v, want %s", second, tc.wantSecond)
			}
			if tc.wantSecond == VerdictError && !strings.Contains(second.Error, context.Canceled.Error()) {
				t.Fatalf("the second question = %+v, want %v: its comparison ran after the first answer was sent", second, context.Canceled)
			}
		})
	}
}

func TestStep3ComparisonsOfABatchRunInOneDiffTreeAndOneCatFile(t *testing.T) {
	t.Parallel()
	f := newStep3Fixture(t)
	diffTrees, catFiles := f.calls("diff-tree"), f.calls("cat-file")
	outcomes := f.r.compareAll(t.Context(), f.g, f.items)
	if len(outcomes) != 2 {
		t.Fatalf("%d outcomes, want 2", len(outcomes))
	}
	for k, o := range outcomes {
		if o.err != nil || len(o.caused) != 0 {
			t.Errorf("item %d = %+v, want no caused path", k, o)
		}
	}
	if got := f.calls("diff-tree") - diffTrees; got != 1 {
		t.Errorf("diff-tree ran %d times, want 1", got)
	}
	if got := f.calls("cat-file") - catFiles; got != 1 {
		t.Errorf("cat-file ran %d times, want 1", got)
	}
}

func TestAFailedComparisonBatchComparesEachItemAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bad  func(f *step3Fixture) step3Compare
		want map[string]int64
	}{
		{"the tree diff fails", func(f *step3Fixture) step3Compare {
			bad := f.items[1]
			bad.applied.tree = f.missingTree
			return bad
		}, map[string]int64{"diff-tree": 3, "cat-file": 1}},
		{"the blob read fails", func(f *step3Fixture) step3Compare {
			bad := f.items[1]
			bad.ours.tree = f.missingBlobAt
			return bad
		}, map[string]int64{"diff-tree": 3, "cat-file": 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newStep3Fixture(t)
			before := map[string]int64{"diff-tree": f.calls("diff-tree"), "cat-file": f.calls("cat-file")}
			outcomes := f.r.compareAll(t.Context(), f.g, []step3Compare{f.items[0], tc.bad(f)})
			if len(outcomes) != 2 {
				t.Fatalf("%d outcomes, want 2", len(outcomes))
			}
			if outcomes[0].err != nil || len(outcomes[0].caused) != 0 {
				t.Errorf("the good item = %+v, want no caused path", outcomes[0])
			}
			if outcomes[1].err == nil {
				t.Errorf("the bad item = %+v, want an error", outcomes[1])
			}
			for subcommand, want := range tc.want {
				if got := f.calls(subcommand) - before[subcommand]; got != want {
					t.Errorf("%s ran %d times, want %d: one batch, then each item alone", subcommand, got, want)
				}
			}
		})
	}
}

func TestARequestGetsTheSubBatchesItsSettingAsksFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		subBatches int
		want       int64
	}{
		{"a setting of zero gives one sub-batch per slot", 0, 2},
		{"a negative setting gives one sub-batch per slot", -1, 2},
		{"one sub-batch", 1, 1},
		{"more sub-batches than slots", 3, 3},
		{"a setting above the question count gives one sub-batch per question", 8, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gitDir := t.TempDir()
			h := NewDiskGuardedHandler(gitDir, "file:///unreadable", 2, SubBatches(tc.subBatches))
			SetGitVolumeStat(h, func(path string, volume *syscall.Statfs_t) error {
				if path != gitDir {
					return fmt.Errorf("measured %q, not the worker volume %q", path, gitDir)
				}
				volume.Blocks, volume.Bavail, volume.Bsize = 100, 50, 4096
				return nil
			})
			f := newStep3FixtureOn(t, h.(*handler), 4)
			diffTrees := f.calls("diff-tree")
			questions := f.questions()
			var mu sync.Mutex
			answers := make(map[int]Answer)
			f.h.answerAll(t.Context(), Request{Repo: "o/r", Base: f.parent, Questions: questions}, func(k int, a Answer) {
				mu.Lock()
				defer mu.Unlock()
				if _, ok := answers[k]; ok {
					t.Errorf("question %d was answered twice", k)
				}
				answers[k] = a
			})
			if len(answers) != len(questions) {
				t.Errorf("%d answers, want %d", len(answers), len(questions))
			}
			for k, q := range questions {
				if a := answers[k]; a.Question != q || a.Verdict != VerdictClean {
					t.Errorf("answer %d = %+v, want a clean answer to %+v", k, a, q)
				}
			}
			if got := f.calls("diff-tree") - diffTrees; got != tc.want {
				t.Errorf("the request ran %d comparison batches, want %d: one per sub-batch", got, tc.want)
			}
		})
	}
}

func TestTheBlobHasherReadsGitsBatchOutputInAnyWriteSizes(t *testing.T) {
	t.Parallel()
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	labelled := "a\n<<<<<<< ours:f\nb\n=======\nc\n>>>>>>> theirs:f\n"
	output := one + " blob " + fmt.Sprint(len(labelled)) + "\n" + labelled + "\n" + two + " blob 0\n\n"
	want := map[string][32]byte{one: sha256.Sum256(stripConflictLabels([]byte(labelled))), two: sha256.Sum256(nil)}
	if want[one] == sha256.Sum256([]byte(labelled)) {
		t.Fatal("the fixture's labels are not stripped, so it cannot tell a stripped hash from a raw one")
	}
	write := func(h *catFileHasher, output string, size int) {
		for len(output) > 0 {
			n := min(size, len(output))
			if _, err := h.Write([]byte(output[:n])); err != nil {
				t.Fatal(err)
			}
			output = output[n:]
		}
	}
	for _, size := range []int{len(output), 1, 7} {
		h := newCatFileHasher([]string{one, two})
		write(h, output, size)
		got, err := h.result()
		if err != nil {
			t.Fatalf("writes of %d bytes: %v", size, err)
		}
		if len(got) != 2 || got[one] != want[one] || got[two] != want[two] {
			t.Fatalf("writes of %d bytes: hashes differ from the labels-stripped blobs' hashes", size)
		}
	}
	for _, tc := range []struct {
		name, output, want string
	}{
		{"a missing blob", one + " missing\n", "reported a missing blob"},
		{"no output", "", "output truncated"},
		{"a cut header", one + " blob", "output truncated"},
		{"a cut second header", one + " blob 0\n\n" + two + " blob", "output truncated"},
		{"a cut blob", one + " blob 5\nab", "output truncated reading blob"},
		{"no newline after the blob", one + " blob 2\nabX" + two + " blob 0\n\n", "missing trailing newline after blob"},
		{"another object", two + " blob 0\n\n" + one + " blob 0\n\n", "returned an unexpected object"},
		{"a tree", one + " tree 0\n\n" + two + " blob 0\n\n", `returned non-blob object type "tree"`},
		{"an unread size", one + " blob x\n", "returned an unread object size"},
		{"a size past any output", one + " blob 9223372036854775807\nab", "output truncated reading blob"},
		{"an unread header", one + "\n", "returned an unread header"},
		{"bytes after the last blob", output + "more\n", "returned unexpected trailing bytes"},
		{"a partial line after the last blob", output + "more", "returned unexpected trailing bytes"},
	} {
		for _, size := range []int{max(len(tc.output), 1), 1} {
			h := newCatFileHasher([]string{one, two})
			write(h, tc.output, size)
			if _, err := h.result(); err == nil || err.Error() != "git cat-file --batch "+tc.want {
				t.Errorf("%s in writes of %d bytes: err = %v, want %q", tc.name, size, err, "git cat-file --batch "+tc.want)
			}
		}
	}
}
