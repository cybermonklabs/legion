package conflicts_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestDiskPressureReclaimsGitPacksDuringBurst(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	main := o.SHA("main")
	commits := make([]mergewindowtest.ImportedCommit, 32)
	for i := range commits {
		commits[i] = mergewindowtest.ImportedCommit{Parent: main, Message: fmt.Sprintf("independent tip %02d", i)}
	}
	work := o.Clone(t)
	shas := o.Import(t, work, commits...)
	o.Push(t, work, shas...)

	gitDir := t.TempDir()
	unrelated := filepath.Join(gitDir, "o", "r")
	if err := os.MkdirAll(filepath.Dir(unrelated), 0o700); err != nil {
		t.Fatal(err)
	}
	o.Git(t, gitDir, "clone", "--bare", "--no-local", o.URL()+"/o/r.git", unrelated)
	o.Git(t, unrelated, "fetch", "--", o.URL()+"/o/r.git", main+":refs/heads/retained")
	keptFile := filepath.Join(gitDir, "keep")
	if err := os.WriteFile(keptFile, []byte("not worker data"), 0o600); err != nil {
		t.Fatal(err)
	}
	packDir := filepath.Join(gitDir, ".merge-window-cache", "o", "r", "objects", "pack")
	h := conflicts.NewHandler(gitDir, o.URL(), 2)
	var packBudget atomic.Int64
	conflicts.SetTestDiskUsage(h, func() (total, available uint64, err error) {
		budget := packBudget.Load()
		if budget == 0 {
			return 1 << 40, 1 << 40, nil
		}
		bytes, err := gitPackBytes(packDir)
		return uint64(8 * budget), uint64(max(0, 6*budget-bytes)), err
	})
	server := httptest.NewServer(h)
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	forward := func(sha string) {
		t.Helper()
		resp, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Answers) != 1 || resp.Answers[0].Error != "" || !resp.Answers[0].ForwardMergeOnly {
			t.Fatalf("forward %s: %+v", sha, resp.Answers)
		}
	}
	forward(shas[0])
	first, err := filepath.Glob(filepath.Join(packDir, "*.pack"))
	if err != nil || len(first) != 1 {
		t.Fatalf("first fetch must leave one measurable pack, got %v: %v", first, err)
	}
	firstSize, err := gitPackBytes(packDir)
	if err != nil || firstSize <= 0 {
		t.Fatalf("first fetch left %d pack bytes: %v", firstSize, err)
	}
	packBudget.Store(firstSize)
	for _, sha := range shas[1:] {
		forward(sha)
		size, err := gitPackBytes(packDir)
		if err != nil {
			t.Fatal(err)
		}
		if size > 4*firstSize {
			t.Fatalf("burst retained %d bytes of real Git packs, want at most %d", size, 4*firstSize)
		}
	}
	if _, err := os.Stat(first[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first pack %s was not reclaimed: %v", first[0], err)
	}
	if got := o.Git(t, unrelated, "rev-parse", "refs/heads/retained"); got != main {
		t.Fatalf("the unrelated bare repo's retained branch = %s, want %s", got, main)
	}
	if got, err := os.ReadFile(keptFile); err != nil || string(got) != "not worker data" {
		t.Fatalf("the unrelated file contains %q: %v", got, err)
	}
	forward(shas[0])
}

func TestDiskPressureRefusesGitWorkWithoutCachingTheFailure(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	h := conflicts.NewHandler(gitDir, o.URL(), 2)
	var available atomic.Uint64
	available.Store(1)
	conflicts.SetTestDiskUsage(h, func() (uint64, uint64, error) { return 64 << 30, available.Load(), nil })
	server := httptest.NewServer(h)
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	main, head := o.SHA("main"), o.SHA("m_new")
	req := conflicts.Request{Repo: "o/r", Base: main, Questions: []conflicts.Question{{Head: head, Protected: o.SHA("p11")}}}
	answer := func() conflicts.Answer {
		t.Helper()
		resp, err := client.Conflicts(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Answers) != 1 {
			t.Fatalf("answers = %+v", resp.Answers)
		}
		return resp.Answers[0]
	}
	if a := answer(); a.Verdict != conflicts.VerdictError || !strings.Contains(a.Error, "git disk pressure") {
		t.Fatalf("near-full filesystem accepted Git work: %+v", a)
	}
	const staging = "automation/merge-bot/019532fb-213b-7abc-8123-123456789abc/1"
	ref := "refs/heads/" + staging
	o.Git(t, o.Repository(), "update-ref", ref, head)
	if _, err := client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: main, Members: []conflicts.StageMember{{Number: 1, Head: head}}}); err == nil || !strings.Contains(err.Error(), "503 Service Unavailable: merge window git disk pressure") {
		t.Fatalf("stage was not refused under disk pressure: %v", err)
	}
	deleteRequest := conflicts.DeleteRefsRequest{Repo: "o/r", Refs: []string{staging}}
	if err := client.DeleteStagingRefs(t.Context(), deleteRequest); err == nil || !strings.Contains(err.Error(), "503 Service Unavailable: merge window git disk pressure") {
		t.Fatalf("delete was not refused under disk pressure: %v", err)
	}
	if got := o.Git(t, o.Repository(), "rev-parse", ref); got != head {
		t.Fatalf("refused delete changed the remote ref to %s, want %s", got, head)
	}
	entries, err := os.ReadDir(gitDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("refused request wrote to the Git directory: %v (%v)", entries, err)
	}
	available.Store(64 << 30)
	if a := answer(); a.Verdict == conflicts.VerdictError {
		t.Fatalf("the same question failed after disk space returned: %+v", a)
	}
	if err := client.DeleteStagingRefs(t.Context(), deleteRequest); err != nil {
		t.Fatalf("the same delete failed after disk space returned: %v", err)
	}
	if got := o.Git(t, o.Repository(), "for-each-ref", "--format=%(objectname)", ref); got != "" {
		t.Fatalf("delete succeeded but the remote ref is still at %s", got)
	}
}

//nolint:paralleltest // it sets the package variable maintainEvery.
func TestDiskPressureSkipsARollUpThatWouldSpendTheReserve(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	main := o.SHA("main")
	commits := make([]mergewindowtest.ImportedCommit, 5)
	for i := range commits {
		commits[i] = mergewindowtest.ImportedCommit{Parent: main, Message: fmt.Sprintf("roll-up tip %d", i)}
	}
	work := o.Clone(t)
	shas := o.Import(t, work, commits...)
	o.Push(t, work, shas...)
	gitDir := t.TempDir()
	packDir := filepath.Join(gitDir, ".merge-window-cache", "o", "r", "objects", "pack")
	h := conflicts.NewHandler(gitDir, o.URL(), 2)
	var capacity atomic.Uint64
	capacity.Store(64 << 30)
	conflicts.SetTestDiskUsage(h, func() (uint64, uint64, error) {
		total := capacity.Load()
		return total, 3 * total / 4, nil
	})
	server := httptest.NewServer(h)
	defer server.Close()
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	client := conflicts.NewClient(server.URL, server.Client())
	for _, sha := range shas {
		forwardAnswered(t, client, main, []conflicts.ForwardMergePair{{From: sha, To: sha}})
	}
	packs := clonePacks(t, packDir)
	rolled := rolledPacks(packs)
	if len(rolled) < 2 {
		t.Fatalf("the test cannot see a roll-up: only %d packs would roll out of %d", len(rolled), len(packs))
	}
	var packBytes uint64
	for name := range rolled {
		packBytes += uint64(packs[name].info.Size())
	}
	capacity.Store(packBytes)
	maintain := func() {
		t.Helper()
		if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
			t.Fatal(err)
		}
		forwardAnswered(t, client, main, []conflicts.ForwardMergePair{{From: main, To: main}})
		conflicts.WaitMaintenance(h)
	}
	maintain()
	if after := clonePacks(t, packDir); !maps.EqualFunc(after, packs, func(a, b clonePack) bool { return os.SameFile(a.info, b.info) }) {
		t.Fatal("maintenance rewrote packs without enough space for a replacement")
	}
	stats, _ := conflicts.Stats(h, "o/r")
	if len(stats.Maintenance) != 1 || stats.Maintenance[0].Error != "" {
		t.Fatalf("maintenance was not able to complete without the roll-up: %+v", stats.Maintenance)
	}
	capacity.Store(64 << 30)
	maintain()
	if added := addedPacks(clonePacks(t, packDir), packs); len(added) != 1 {
		t.Fatalf("no replacement pack after headroom returned: added %v", added)
	}
	checkRemoved(t, packDir, rolled)
}

func gitPackBytes(dir string) (int64, error) {
	var bytes int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if filepath.Ext(path) == ".pack" {
			info, err := d.Info()
			if err != nil {
				return err
			}
			bytes += info.Size()
		}
		return nil
	})
	return bytes, err
}
