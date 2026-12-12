package mergewindowreplay

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type capturedFile struct {
	Mode fs.FileMode
	Hash [32]byte
}

func capturedFiles(t *testing.T, root string) map[string]capturedFile {
	t.Helper()
	files := map[string]capturedFile{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file := capturedFile{Mode: info.Mode()}
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file.Hash = sha256.Sum256(data)
		}
		files[rel] = file
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func localExecutor(t *testing.T, source string) *LocalExecutor {
	t.Helper()
	e, err := NewLocalExecutor(t.Context(), source, "o/r", t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

func TestLocalExecutorPreservesCapturedClonesAndOwnsOnlyScratch(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	bare := filepath.Join(t.TempDir(), "captured.git")
	o.Git(t, work, "clone", "--quiet", "--bare", ".", bare)
	o.Git(t, bare, "fetch", "--quiet", work, "+refs/fixture/*:refs/fixture/*")
	worktree := filepath.Join(t.TempDir(), "linked")
	o.Git(t, work, "worktree", "add", "--quiet", "--detach", worktree, o.SHA("main"))
	sources := []string{bare, work, worktree}
	before := make([]map[string]capturedFile, len(sources))
	for i, source := range sources {
		before[i] = capturedFiles(t, source)
	}
	for _, source := range sources {
		parent := t.TempDir()
		input := filepath.Join(parent, "caller-input")
		if err := os.WriteFile(input, []byte("keep this input\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		parentBefore := capturedFiles(t, parent)
		e, err := NewLocalExecutor(t.Context(), source, "o/r", parent, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.Close() })
		if !strings.HasPrefix(e.origin.URL(), "file://") {
			t.Fatalf("non-local origin: %s", e.origin.URL())
		}
		q := Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}
		r, err := e.Conflicts(t.Context(), o.SHA("main"), []Question{q})
		if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != VerdictConflict || r.Answers[0].Method != MethodVersion || r.Answers[0].Question != q {
			t.Fatalf("captured %s: %+v, %v", source, r, err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		if got := capturedFiles(t, parent); !reflect.DeepEqual(got, parentBefore) {
			t.Fatalf("Close changed caller inputs or left owned scratch: %+v", got)
		}
		if _, err := e.Conflicts(t.Context(), o.SHA("main"), []Question{q}); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("closed executor answered: %v", err)
		}
		if err := e.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
		for i, captured := range sources {
			if got := capturedFiles(t, captured); !reflect.DeepEqual(got, before[i]) {
				t.Fatalf("executor changed captured source %s", captured)
			}
		}
	}
}

func TestLocalExecutorUsesExactBaseBelowAndDirection(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main, lower := o.SHA("main"), o.SHA("x_one")
	upper := o.Commit(t, work, lower, "upper adds a file", map[string]string{"upper.txt": "upper\n"})
	protected := o.Commit(t, work, main, "protected edits x", map[string]string{"x.txt": "protected\n"})
	merge, from := o.SHA("m_new"), o.Git(t, work, "rev-parse", o.SHA("m_new")+"^2")
	e := localExecutor(t, work)
	for _, row := range []struct {
		name string
		base string
		q    Question
		want Verdict
	}{
		{"only upper is charged", main, Question{Below: lower, Head: upper, Protected: protected}, VerdictClean},
		{"without Below lower is charged", main, Question{Head: upper, Protected: protected}, VerdictConflict},
		{"the explicit base already contains lower", lower, Question{Head: upper, Protected: protected}, VerdictClean},
		{"stale change conflicts with base", main, Question{Head: o.SHA("p12"), Protected: o.SHA("p11")}, VerdictChangeConflictsBase},
		{"reverse direction is not stale", main, Question{Head: o.SHA("p11"), Protected: o.SHA("p12")}, VerdictClean},
		{"Below must be an ancestor", main, Question{Below: o.SHA("p11"), Head: upper, Protected: protected}, VerdictError},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, err := e.Conflicts(t.Context(), row.base, []Question{row.q})
			if err != nil || len(r.Answers) != 1 {
				t.Fatalf("question: %+v, %v", r, err)
			}
			a := r.Answers[0]
			if a.Question != row.q || a.Method != MethodVersion || a.Verdict != row.want {
				t.Fatalf("answer = %+v, want %s for %+v", a, row.want, row.q)
			}
			if row.want == VerdictError && !strings.HasPrefix(a.Error, StackNotUpToDatePrefix) {
				t.Fatalf("stale stack lost its error identity: %+v", a)
			}
		})
	}
	pairs := []ForwardMergePair{{From: from, To: merge}, {From: merge, To: from}}
	r, err := e.ForwardMerges(t.Context(), main, pairs)
	if err != nil || len(r.Answers) != 2 {
		t.Fatalf("forward merges: %+v, %v", r, err)
	}
	for i, a := range r.Answers {
		if a.Pair != pairs[i] || a.Error != "" || a.ConflictMerges == nil || len(a.ConflictMerges) != 0 || a.ForwardMergeOnly != (i == 0) {
			t.Fatalf("direction %d: %+v", i, a)
		}
	}
}

func TestLocalExecutorMissingObjectsCannotEscapeToSourceRemote(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	var requests atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "source remote must not be used", http.StatusInternalServerError)
	}))
	defer trap.Close()
	// This captured promisor clone has commits and trees, but no file contents.
	// Its configured remote is a trap for any attempted recovery from the source.
	parent := t.TempDir()
	source := filepath.Join(parent, "partial.git")
	o.Git(t, parent, "clone", "--quiet", "--bare", "--filter=blob:none", o.URL()+"/o/r.git", source)
	o.Git(t, source, "fetch", "--quiet", "--filter=blob:none", "origin", "+refs/fixture/*:refs/fixture/*")
	o.Git(t, source, "config", "remote.origin.url", trap.URL+"/o/r.git")
	before := capturedFiles(t, source)
	e := localExecutor(t, source)
	q := Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}
	r, err := e.Conflicts(t.Context(), o.SHA("main"), []Question{q})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != VerdictError || r.Answers[0].Error == "" || r.Answers[0].Question != q || r.Answers[0].Method != MethodVersion {
		t.Fatalf("missing blobs became an answer: %+v, %v", r, err)
	}
	missing := strings.Repeat("0", 40)
	q.Head = missing
	r, err = e.Conflicts(t.Context(), o.SHA("main"), []Question{q})
	if err != nil || len(r.Answers) != 1 || r.Answers[0].Verdict != VerdictError || r.Answers[0].Error == "" || r.Answers[0].Question != q {
		t.Fatalf("missing commit became an answer: %+v, %v", r, err)
	}
	pair := ForwardMergePair{From: o.SHA("main"), To: missing}
	forward, err := e.ForwardMerges(t.Context(), o.SHA("main"), []ForwardMergePair{pair})
	if err != nil || len(forward.Answers) != 1 || forward.Answers[0].Pair != pair || forward.Answers[0].Error == "" || forward.Answers[0].ConflictMerges != nil {
		t.Fatalf("missing carry object became proof: %+v, %v", forward, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("executor escaped to source remote %d times", got)
	}
	if got := capturedFiles(t, source); !reflect.DeepEqual(got, before) {
		t.Fatal("missing-object recovery modified the captured source")
	}
}

func TestLocalExecutorCancellationAndUnsafeScratchLeaveInputsIntact(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	before := capturedFiles(t, work)
	for _, parent := range []string{work, filepath.Join(work, ".git"), filepath.Join(work, ".git", "objects")} {
		if e, err := NewLocalExecutor(t.Context(), work, "o/r", parent, 1); err == nil {
			_ = e.Close()
			t.Fatalf("accepted scratch inside source: %s", parent)
		}
	}
	parent := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewLocalExecutor(ctx, work, "o/r", parent, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("constructor lost cancellation: %v", err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("cancelled setup left scratch: %v, %v", entries, err)
	}
	e := localExecutor(t, work)
	q := Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}
	if _, err := e.Conflicts(ctx, o.SHA("main"), []Question{q}); !errors.Is(err, context.Canceled) {
		t.Fatalf("conflicts lost cancellation: %v", err)
	}
	if _, err := e.ForwardMerges(ctx, o.SHA("main"), []ForwardMergePair{{From: q.Head, To: q.Protected}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("forward merges lost cancellation: %v", err)
	}
	if got := capturedFiles(t, work); !reflect.DeepEqual(got, before) {
		t.Fatal("refusal or cancellation changed captured input")
	}
	if entries, err := os.ReadDir(e.root); err != nil || len(entries) != 0 {
		t.Fatalf("cancelled requests started Git: %v, %v", entries, err)
	}
}
