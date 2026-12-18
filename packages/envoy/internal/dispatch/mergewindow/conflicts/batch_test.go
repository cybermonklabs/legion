package conflicts_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/mergewindowreplay"
)

func TestDirectBatchPreservesCanonicalValidationAndCancellation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	b := conflicts.NewBatch(root, "file:///not-present", 1)
	sha := strings.Repeat("a", 40)
	valid := conflicts.Question{Head: sha, Protected: sha}
	for _, req := range []conflicts.Request{
		{Repo: "../repo", Base: sha},
		{Repo: "o/r", Base: "main"},
		{Repo: "o/r", Base: sha, Questions: []conflicts.Question{{Below: "short", Head: sha, Protected: sha}}},
		{Repo: "o/r", Base: sha, Questions: []conflicts.Question{{Head: "HEAD", Protected: sha}}},
		{Repo: "o/r", Base: sha, Questions: []conflicts.Question{{Head: sha, Protected: "-option"}}},
		{Repo: "o/r", Base: sha, Questions: slices.Repeat([]conflicts.Question{valid}, conflicts.MaxBatchSize+1)},
	} {
		if _, err := b.Conflicts(t.Context(), req); err == nil {
			t.Fatalf("accepted malformed request: %+v", req)
		}
	}
	for _, req := range []conflicts.ForwardMergeRequest{
		{Repo: "o/../r", Base: sha},
		{Repo: "o/r", Base: "main"},
		{Repo: "o/r", Base: sha, Pairs: []conflicts.ForwardMergePair{{From: "HEAD", To: sha}}},
		{Repo: "o/r", Base: sha, Pairs: []conflicts.ForwardMergePair{{From: sha, To: "HEAD"}}},
		{Repo: "o/r", Base: sha, Pairs: slices.Repeat([]conflicts.ForwardMergePair{{From: sha, To: sha}}, conflicts.MaxBatchSize+1)},
	} {
		if _, err := b.ForwardMerges(t.Context(), req); err == nil {
			t.Fatalf("accepted malformed carry request: %+v", req)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Conflicts(ctx, conflicts.Request{Repo: "o/r", Base: sha, Questions: []conflicts.Question{valid}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("conflicts lost cancellation: %v", err)
	}
	if _, err := b.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: "o/r", Base: sha, Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("forward merges lost cancellation: %v", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("refused calls started Git: %v, %v", entries, err)
	}
}

// Serial because the existing maintenance controls are package variables.
func TestLocalExecutorCloseWaitsForCanonicalMaintenance(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	parent := t.TempDir()
	input := filepath.Join(parent, "caller-input")
	if err := os.WriteFile(input, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := mergewindowreplay.NewLocalExecutor(t.Context(), o.Clone(t), "o/r", parent, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	forward := func(commit string) {
		t.Helper()
		pair := conflicts.ForwardMergePair{From: commit, To: commit}
		r, err := e.ForwardMerges(t.Context(), o.SHA("main"), []conflicts.ForwardMergePair{pair})
		if err != nil || len(r.Answers) != 1 || r.Answers[0].Pair != pair || r.Answers[0].Error != "" || !r.Answers[0].ForwardMergeOnly || r.Answers[0].ConflictMerges == nil {
			t.Fatalf("forward answer: %+v, %v", r, err)
		}
	}
	// Two fetched packs give the canonical maintenance pass a real roll-up.
	forward(o.SHA("main"))
	forward(o.SHA("p14"))
	reached, release := conflicts.PauseRepack(t)
	conflicts.SetMaintainEvery(t, 1)
	forward(o.SHA("main"))
	testwait.Receive(t, "local executor maintenance reaching its roll-up", reached)
	done := make(chan error, 1)
	go func() { done <- e.Close() }()
	select {
	case err := <-done:
		t.Fatalf("Close returned while canonical maintenance was paused: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 3 {
		t.Fatalf("Close removed owned scratch before maintenance ended: %v, %v", entries, err)
	}
	release()
	if err := testwait.Receive(t, "local executor close after maintenance", done); err != nil {
		t.Fatal(err)
	}
	entries, err = os.ReadDir(parent)
	if err != nil || len(entries) != 1 || entries[0].Name() != "caller-input" {
		t.Fatalf("Close changed caller input or left scratch: %v, %v", entries, err)
	}
	if contents, err := os.ReadFile(input); err != nil || string(contents) != "keep" {
		t.Fatalf("Close changed caller input: %q, %v", contents, err)
	}
}
