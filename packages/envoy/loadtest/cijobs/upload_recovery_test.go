package cijobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDispatchRetriesAnAlreadyUploadedPartWithoutReplacingIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "part.tar.gz")
	if err := os.WriteFile(path, []byte("same part bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	writes := 0
	d := DispatchUploader{Issue: "ISSUE-1", Run: func(_ context.Context, c Command) Output {
		switch c.Args[0] {
		case "api":
			if strings.HasSuffix(c.Args[len(c.Args)-1], "/artifacts") {
				return Output{Stdout: []byte(`[{"name":"part.tar.gz","slug":"part-tar-gz","kind":"file","versions":[{"number":1}]}]`)}
			}
			return Output{Stdout: []byte("same part bytes")}
		default:
			writes++
			return Output{ExitCode: 1, Err: errors.New("already uploaded"), Stderr: []byte("ARTIFACT_EXISTS")}
		}
	}}
	if err := d.Put(t.Context(), "part.tar.gz", path, false); err != nil || writes != 0 {
		t.Fatalf("acknowledged part was written again: writes=%d err=%v", writes, err)
	}
	if err := os.WriteFile(path, []byte("different bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(t.Context(), "part.tar.gz", path, false); err == nil || writes != 0 {
		t.Fatalf("different part replaced existing evidence: writes=%d err=%v", writes, err)
	}
}
func TestAnUploadedPartWithoutItsCheckpointIsReplayedOnRestore(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.MaxCalls = 1
	r.options.PartBytes = 0
	r.batch()
	if err := uploadBatch(t, r, false); err != nil {
		t.Fatal(err)
	}
	r.uploads.fail = StateName(r.options.Installation)
	r.batch()
	err := uploadBatch(t, r, false)
	if err == nil {
		t.Fatalf("checkpoint failure not returned: %v", err)
	}
	r.uploads.fail = ""
	recovered := newEngineRig(t)
	recovered.now = r.now.Add(10 * time.Minute)
	recovered.engine.PodID = "pod-placeholder-new"
	recovered.uploads = r.uploads
	recovered.engine.Uploader = r.uploads
	recovered.options.MaxCalls = 1
	if err := uploadBatch(t, recovered, false); err != nil {
		t.Fatal(err)
	}
	b := recovered.batch()
	s := recovered.state()
	if b.Calls != 0 || s.Seq != 2 || len(s.Parts) != 2 || !s.Parts[1].Uploaded {
		t.Fatalf("uploaded orphan answer lost: batch %+v state %+v", b, s)
	}
	recovered.now = b.NextAt
	recovered.batch()
	for _, call := range recovered.calls {
		if strings.Contains(call, "/actions/runs?") {
			t.Fatalf("re-read an already uploaded answer: %s", call)
		}
	}
}
