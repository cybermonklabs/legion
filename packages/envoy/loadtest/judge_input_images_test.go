package main

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	digestRan   = "sha256:" + strings.Repeat("a", 64)
	digestOther = "sha256:" + strings.Repeat("b", 64)
)

func podOfImage(name, role, digest, imageID string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "uid": name + "-uid",
			"labels": map[string]string{"dispatch-loadtest/run": "lt-run", "dispatch-loadtest/role": role}},
		"status": map[string]any{"phase": "Running", "containerStatuses": []map[string]any{{
			"name": "envoy-dispatch", "image": "ghcr.io/example/envoy:main", "restartCount": 0,
			"imageID": cmp.Or(imageID, "ghcr.io/example/envoy@"+digest)}}},
	}
}

func writeClusterBuild(t *testing.T, dir, buildCommit string, start, end []map[string]any, images map[string]string) {
	t.Helper()
	meta, err := readStepMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta.BuildCommit, meta.DispatchCommit, meta.DispatchBinarySHA256 = buildCommit, "", ""
	meta.HarnessCommit = "harnesscommit"
	writeJudgeStepJSON(t, dir, "meta.json", meta)
	for name, items := range map[string][]map[string]any{podsWindowStartFile: start, podsWindowEndFile: end} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if items != nil {
			writeJudgeStepJSON(t, dir, name, map[string]any{"kind": "PodList", "metadata": map[string]any{"resourceVersion": "100"}, "items": items})
		}
	}
	if images != nil {
		writeJudgeStepJSON(t, dir, "images.json", images)
	}
}

func TestJudgeInputNamesTheCommitOfTheImageTheDispatchPodsRan(t *testing.T) {
	t.Parallel()
	ref := func(digest string) string { return "ghcr.io/example/envoy@" + digest }
	start := []map[string]any{
		podOfImage("dispatch-a", "dispatch", digestRan, ""),
		podOfImage("dispatch-migrate-x", "migrate", digestOther, ""),
		podOfImage("dispatch-rank-y", "dispatch-rank", digestOther, ""),
	}
	end := []map[string]any{
		podOfImage("dispatch-a", "dispatch", digestRan, ""),
		podOfImage("dispatch-b", "dispatch", digestRan, "docker-pullable://mirror.example/legion/envoy@"+digestRan),
	}
	twoImages := []map[string]any{podOfImage("dispatch-a", "dispatch", digestRan, ""), podOfImage("dispatch-b", "dispatch", digestOther, "")}
	for _, c := range []struct {
		name                string
		start, end, deleted []map[string]any
		images              map[string]string
		commit, digest      string
		unread              []string
	}{
		{name: "one image", start: start, end: end,
			images: map[string]string{"buildcommit": ref(digestRan), "othercommit": ref(digestOther)}, commit: "buildcommit", digest: digestRan},
		{name: "the dispatch-listener runs Dispatch's image", start: start, end: end,
			images: map[string]string{"buildcommit": ref(digestRan), "listener": ref(digestOther), "dispatch-listener": ref(digestRan), "nats": ref(digestOther)},
			commit: "buildcommit", digest: digestRan},
		{name: "images.json names no build of the image", start: start, end: end,
			images: map[string]string{"othercommit": ref(digestOther)}, digest: digestRan, unread: []string{"images.json", digestRan}},
		{name: "images.json maps the build commit to another image", start: start, end: end,
			images: map[string]string{"buildcommit": ref(digestOther)}, digest: digestRan, unread: []string{"images.json", digestRan}},
		{name: "no images.json", start: start, end: end, digest: digestRan, unread: []string{"images.json", digestRan}},
		{name: "two images", start: start, end: twoImages,
			images: map[string]string{"buildcommit": ref(digestRan), "othercommit": ref(digestOther)},
			unread: []string{digestRan, digestOther, "dispatch-a", "dispatch-b"}},
		{name: "a pod deleted in the window ran another image", start: start, end: end,
			deleted: []map[string]any{podOfImage("dispatch-c", "dispatch", digestOther, "")},
			images:  map[string]string{"buildcommit": ref(digestRan), "othercommit": ref(digestOther)},
			unread:  []string{digestRan, digestOther, "dispatch-c"}},
		{name: "no pod listing", images: map[string]string{"buildcommit": ref(digestRan)}, unread: []string{"unknown"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := judgeInputFixture(t)
			writeClusterBuild(t, dir, "buildcommit", c.start, c.end, c.images)
			if c.deleted != nil {
				var events []map[string]any
				for _, p := range c.deleted {
					events = append(events, map[string]any{"at": winStart.Add(time.Minute), "type": "DELETED", "object": p})
				}
				writeJudgeStepJSON(t, dir, podsWindowDeletedFile, map[string]any{"resource_version": "100", "complete": true, "events": events})
			}
			r := readAssembledInput(t, dir).Run
			if r.ServerCommit != c.commit || r.ServerImageDigest != c.digest {
				t.Errorf("server_commit %q, server_image_digest %q; want %q, %q (server_commit_unread %q)", r.ServerCommit, r.ServerImageDigest, c.commit, c.digest, r.ServerCommitUnread)
			}
			if r.HarnessCommit != "harnesscommit" {
				t.Errorf("harness_commit %q, want the runner's harnesscommit, not the server build", r.HarnessCommit)
			}
			input, run, err := readJudgeInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			report := judgeReport(input, run, nil)
			if report.Run.HarnessCommit != "harnesscommit" || report.Run.ServerCommit != c.commit {
				t.Errorf("report run %+v, want independent harness and measured server revisions", report.Run)
			}
			if len(c.unread) == 0 && r.ServerCommitUnread != "" {
				t.Errorf("server_commit_unread %q for a run that names its commit", r.ServerCommitUnread)
			}
			for _, w := range c.unread {
				if !strings.Contains(r.ServerCommitUnread, w) {
					t.Errorf("server_commit_unread %q does not name %q", r.ServerCommitUnread, w)
				}
			}
		})
	}
}

func TestJudgeInputDoesNotInferHarnessIdentityFromTheServer(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	writeClusterBuild(t, dir, "servercommit", []map[string]any{podOfImage("dispatch-a", "dispatch", digestRan, "")}, nil,
		map[string]string{"servercommit": "ghcr.io/example/envoy@" + digestRan})
	meta, err := readStepMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta.HarnessCommit = ""
	writeJudgeStepJSON(t, dir, "meta.json", meta)
	if run := readAssembledInput(t, dir).Run; run.HarnessCommit != "" || run.ServerCommit != "servercommit" {
		t.Fatalf("run identity %+v, want the measured server and no invented harness revision", run)
	}
}
