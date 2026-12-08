package cijobs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func uploadBatch(t *testing.T, r *engineRig, flush bool) error {
	t.Helper()
	return r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: r.options.Installation, Flush: flush})
}

func checkpointState(t *testing.T, r *engineRig) State {
	t.Helper()
	var s State
	if err := json.Unmarshal(r.uploads.files[StateName(r.options.Installation)], &s); err != nil {
		t.Fatal(err)
	}
	if s.OpenPart != nil || len(s.Parts) > 0 && s.Seq != s.Parts[len(s.Parts)-1].Last {
		t.Fatalf("checkpoint extends its closed frontier: %+v", s)
	}
	for _, p := range s.Parts {
		if !p.Uploaded || p.SHA256 == "" || len(r.uploads.files[p.Name]) == 0 {
			t.Fatalf("checkpoint names an unuploaded part: %+v", p)
		}
	}
	return s
}

func TestCollectNeverCallsDispatch(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.PartBytes = 0
	r.options.MaxCalls = 1
	commands := 0
	r.engine.Uploader = DispatchUploader{Issue: "ISSUE-1", Run: func(context.Context, Command) Output {
		commands++
		return Output{ExitCode: 1, Stderr: []byte("Dispatch must stay outside the reader")}
	}}
	b, err := r.engine.Collect(t.Context(), r.options)
	if err != nil || b.Calls != 1 || commands != 0 {
		t.Fatalf("collect called Dispatch: calls=%d commands=%d err=%v", b.Calls, commands, err)
	}
	s := r.state()
	if len(s.Parts) != 1 || s.Parts[0].Uploaded {
		t.Fatalf("batch did not leave a local closed part: %+v", s)
	}
}

func TestUploadSendsClosedPartsBeforeTheirCheckpoint(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.PartBytes = 1
	r.options.MaxCalls = 2
	r.batch()
	s := r.state()
	if len(r.uploads.puts) != 0 || len(s.Parts) != 2 {
		t.Fatalf("batch uploads=%v parts=%+v", r.uploads.puts, s.Parts)
	}
	snapshot, err := LoadState(filepath.Join(r.dir, StateName(s.Installation)+".checkpoint"))
	if err != nil || snapshot.Seq != s.Seq || !reflect.DeepEqual(snapshot.Parts, s.Parts) {
		t.Fatalf("missing exact close snapshot: seq=%d parts=%+v err=%v", snapshot.Seq, snapshot.Parts, err)
	}
	if err = uploadBatch(t, r, false); err != nil {
		t.Fatal(err)
	}
	want := []string{s.Parts[0].Name, s.Parts[1].Name, StateName(s.Installation)}
	if !reflect.DeepEqual(r.uploads.puts, want) {
		t.Fatalf("upload order %v, want %v", r.uploads.puts, want)
	}
	checkpointState(t, r)
}

func TestUploadKeepsTheClosedCheckpointBehindTheOpenFrontier(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.PartBytes = 0
	r.options.MaxCalls = 1
	r.batch()
	closed := r.state()
	r.options.PartBytes = DefaultPartBytes
	r.batch()
	local := r.state()
	if local.OpenPart == nil || local.Seq <= closed.Seq {
		t.Fatal("fixture has no newer open frontier")
	}
	if err := uploadBatch(t, r, false); err != nil {
		t.Fatal(err)
	}
	uploaded := checkpointState(t, r)
	if uploaded.Seq != closed.Seq || !reflect.DeepEqual(uploaded.Pending, closed.Pending) || r.state().Seq != local.Seq {
		t.Fatalf("wrong frontier: uploaded=%d closed=%d local=%d", uploaded.Seq, closed.Seq, r.state().Seq)
	}
}

func TestFailedPartUploadStaysPendingAndARerunCompletes(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.PartBytes = 0
	r.options.MaxCalls = 1
	r.batch()
	r.uploads.fail = "ci-raw-"
	if err := uploadBatch(t, r, false); err == nil {
		t.Fatal("failed upload succeeded")
	}
	if r.state().Parts[0].Uploaded || len(r.uploads.files[StateName(r.options.Installation)]) != 0 {
		t.Fatal("failed part or checkpoint claimed durable")
	}
	r.uploads.fail = ""
	if err := uploadBatch(t, r, false); err != nil {
		t.Fatal(err)
	}
	checkpointState(t, r)
	if !r.state().Parts[0].Uploaded || r.state().CheckpointPending {
		t.Fatal("successful retry left pending state")
	}
}

func TestOldUnuploadedPartsWaitForACloseOrFlushCheckpoint(t *testing.T) {
	t.Parallel()
	for _, flush := range []bool{false, true} {
		t.Run(map[bool]string{false: "next close", true: "flush"}[flush], func(t *testing.T) {
			r := newEngineRig(t)
			r.options.MaxCalls = 1
			r.options.PartBytes = 0
			r.batch()
			path := filepath.Join(r.dir, StateName(r.options.Installation)+".checkpoint")
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			old := r.state()
			old.CheckpointPending = false
			writeTestJSON(t, filepath.Join(r.dir, StateName(old.Installation)), old)
			r.options.PartBytes = DefaultPartBytes
			r.batch()
			frontier := r.state().Seq
			if err := uploadBatch(t, r, false); err != nil {
				t.Fatal(err)
			}
			if !r.state().Parts[0].Uploaded || len(r.uploads.puts) != 1 || len(r.uploads.files[StateName(r.options.Installation)]) != 0 {
				t.Fatalf("invented an old close frontier: %v", r.uploads.puts)
			}
			if !flush {
				r.options.PartBytes = 0
				r.batch()
				frontier = r.state().Seq
			}
			if err := uploadBatch(t, r, flush); err != nil {
				t.Fatal(err)
			}
			if s := checkpointState(t, r); s.Seq != frontier {
				t.Fatalf("checkpoint=%d, want %d", s.Seq, frontier)
			}
		})
	}
}

func TestUploadFlushMakesTheWholeLocalFrontierDurable(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.MaxCalls = 1
	r.batch()
	before := len(r.calls)
	frontier := r.state().Seq
	if err := uploadBatch(t, r, true); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != before || r.state().OpenPart != nil || checkpointState(t, r).Seq != frontier {
		t.Fatal("flush read GitHub or lost the local frontier")
	}
}

func TestUploadRestoresPartsAndReplaysAnUploadedOrphan(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.MaxCalls = 1
	r.options.PartBytes = 0
	r.batch()
	if err := uploadBatch(t, r, false); err != nil {
		t.Fatal(err)
	}
	r.batch()
	r.uploads.fail = StateName(r.options.Installation)
	if err := uploadBatch(t, r, false); err == nil {
		t.Fatal("checkpoint failure succeeded")
	}
	r.uploads.fail = ""
	recovered := newEngineRig(t)
	recovered.engine.PodID = "pod-placeholder-new"
	recovered.engine.Uploader = r.uploads
	recovered.uploads = r.uploads
	if err := uploadBatch(t, recovered, false); err != nil {
		t.Fatal(err)
	}
	s := recovered.state()
	if len(recovered.calls) != 0 || s.Seq != 2 || len(s.Parts) != 2 || !s.Parts[1].Uploaded {
		t.Fatalf("orphan recovery lost answers: calls=%v seq=%d parts=%+v", recovered.calls, s.Seq, s.Parts)
	}
	for _, p := range s.Parts {
		if err := verifyPart(recovered.dir, p); err != nil {
			t.Fatal(err)
		}
	}
	recovered.options.MaxCalls = 1
	b := recovered.batch()
	if b.Calls != 0 {
		t.Fatal("restore did not preserve the recovery wait")
	}
	recovered.now = b.NextAt
	recovered.batch()
	if len(recovered.calls) != 1 || recovered.calls[0] == r.calls[1] {
		t.Fatalf("re-requested the uploaded orphan: %v", recovered.calls)
	}
}
