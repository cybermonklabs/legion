package cijobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// streamWorld keeps every stream case apart: an id beyond 2^53, never-started jobs whose final
// records hold nulls, 21 other-App checks under H/S = 3, one Actions check standing for seven
// Actions copies, and a second repository whose Actions copies and unjoined waiting have no
// record of their own.
func streamWorld() []synthRepo {
	world := weightedWorld()
	run := &world[0].runs[0]
	run.jobs[0] = synthJob{9007199254740993, 1, "2026-12-02T10:00:10Z", "2026-12-02T10:01:00Z", "2026-12-02T10:20:00Z", "success"}
	world[0].checks[run.sha] = append(world[0].checks[run.sha], map[string]any{"id": 9100, "app": map[string]any{"slug": "github-actions"}, "started_at": "2026-12-02T10:01:00Z", "completed_at": "2026-12-02T10:20:00Z", "output": map[string]any{"title": nil, "annotations_count": 0}})
	return append(world, synthRepo{
		name:         "owner-a/repo-0002",
		environments: map[string]string{"environment-review": "required_reviewers"},
		runs: []synthRun{
			{id: 201, attempt: 1, created: "2026-12-04T08:00:00Z", started: "2026-12-04T08:00:30Z", updated: "2026-12-04T08:10:00Z", status: "completed", sha: "sha-201",
				jobs: []synthJob{{2001, 1, "2026-12-04T08:00:10Z", "2026-12-04T08:01:00Z", "2026-12-04T08:09:00Z", "failure"}}},
			{id: 202, attempt: 1, created: "2026-12-05T08:00:00Z", started: "2026-12-05T08:00:30Z", updated: "2026-12-05T08:10:00Z", status: "completed", sha: "sha-202", approvals: []string{"environment-review"}},
		},
	})
}

// streamReply gives the first repository its 600-head frame of which 200 heads are sampled, and
// its checks on the run's head; the second repository has no check frame at all.
func streamReply(world []synthRepo) func(string) Answer {
	return func(call string) Answer {
		first := strings.Contains(call, "repos/"+world[0].name+"/")
		switch {
		case first && strings.Contains(call, "/branches?"):
			u, _ := url.Parse(call)
			page, _ := strconv.Atoi(u.Query().Get("page"))
			per, _ := strconv.Atoi(u.Query().Get("per_page"))
			page, per = max(page, 1), cmpOr(per, 100)
			rows := []any{}
			for i := (page - 1) * per; i < min(page*per, 599); i++ {
				rows = append(rows, map[string]any{"name": fmt.Sprint("branch-", i), "commit": map[string]any{"sha": fmt.Sprintf("sha-%04d", i)}})
			}
			return answerJSON(rows)
		case first && strings.Contains(call, "/check-suites/") && strings.Contains(call, "/check-runs?"):
			checks := world[0].checks[world[0].runs[0].sha]
			return answerJSON(map[string]any{"total_count": len(checks), "check_runs": checks})
		case strings.Contains(call, "/attempts/") && strings.Contains(call, "/jobs?"):
			// A run with no job record of its own: its attempt's job list is empty too.
			return answerJSON(map[string]any{"total_count": 0, "jobs": []any{}})
		}
		return synthReply(world, call)
	}
}

func cmpOr(v, fallback int) int {
	if v == 0 {
		return fallback
	}
	return v
}

// streamCollection collects world to its end, uploads it and summarizes it into out.
func streamCollection(t *testing.T, world []synthRepo, reply func(string) Answer) (dir, out string, s *Summary) {
	t.Helper()
	r := newSynthRig(t, world)
	if reply != nil {
		r.reply = reply
	}
	r.synthPopulation()
	r.finish()
	if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation, Flush: true}); err != nil {
		t.Fatal(err)
	}
	out = t.TempDir()
	s, err := Summarize(SummaryOptions{Dir: r.dir, Out: out, Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize"}})
	if err != nil {
		t.Fatal(err)
	}
	return r.dir, out, s
}

func streamOptions(dir, out, stream string) EncoderStreamOptions {
	return EncoderStreamOptions{Dir: dir, Inventory: filepath.Join(out, InventoryFile), Private: filepath.Join(out, PrivateInventoryFile), Out: stream}
}

func writeWholeStream(t *testing.T, o EncoderStreamOptions) EncoderStreamManifest {
	t.Helper()
	for range 10000 {
		m, done, err := WriteEncoderStream(o)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			return *m
		}
	}
	t.Fatal("the stream pass made no progress")
	return EncoderStreamManifest{}
}

// rawRecords maps each part/answer/record identity of a raw part to that record's exact bytes, read
// independently of the stream writer from the answer bodies.
func rawRecords(t *testing.T, dir string, parts []Part) map[InputSource][]byte {
	t.Helper()
	out := map[InputSource][]byte{}
	for _, p := range parts {
		if err := walkRawPart(filepath.Join(dir, p.Name), func(a Answer) error {
			at := InputSource{Part: p.Name, SHA256: p.SHA256, Seq: a.Seq}
			var lists map[string]json.RawMessage
			if json.Unmarshal(a.Body, &lists) != nil {
				return nil
			}
			for key, prefix := range map[string]string{"jobs": "job", "workflow_runs": "run", "check_runs": "check"} {
				var rows []json.RawMessage
				if json.Unmarshal(lists[key], &rows) != nil {
					continue
				}
				for _, row := range rows {
					var id struct {
						ID int64 `json:"id"`
					}
					_ = json.Unmarshal(row, &id)
					at.Record = prefix + ":" + strconv.FormatInt(id.ID, 10)
					out[at] = row
				}
			}
			if a.Purpose == "run-attempt" {
				at.Record = fmt.Sprintf("run:%d:attempt:%d", a.RunID, a.Attempt)
				out[at] = a.Body
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func lineHas(l EncoderInputLine, id string) bool { return slices.Contains(l.Inputs, id) }

func TestEncoderInputStreamPreservesRecordsAndRepresentedWeights(t *testing.T) {
	t.Parallel()
	world := streamWorld()
	dir, out, s := streamCollection(t, world, streamReply(world))
	streamDir := filepath.Join(t.TempDir(), "stream")
	m := writeWholeStream(t, streamOptions(dir, out, streamDir))
	for _, c := range s.Inventory.Causes {
		if c.Code == "evidence" || c.Code == "collection-unfinished" || strings.HasPrefix(c.Code, "run-") {
			t.Fatalf("the stream world's own collection is incomplete: %+v", c)
		}
	}
	if !m.Complete || m.Framing != CommonFraming || s.Inventory.Framing == nil || s.Inventory.Framing.Version != m.Framing {
		t.Fatalf("the stream does not use the inventory's one framing basis: %+v", m)
	}
	state, err := LoadState(filepath.Join(dir, StateName(synthInstallation)))
	if err != nil {
		t.Fatal(err)
	}
	raw := rawRecords(t, dir, state.Parts)
	var lines []EncoderInputLine
	if err = WalkEncoderInputs(streamDir, m, func(l EncoderInputLine) error {
		lines = append(lines, l)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if int64(len(lines)) != m.Lines || len(lines) == 0 {
		t.Fatalf("%d lines, manifest %d", len(lines), m.Lines)
	}
	defs := map[string]UsedInput{}
	for _, u := range m.UsedInputs {
		defs[u.ID] = u
	}
	mass := map[[3]string]float64{}
	for i, l := range lines {
		// Part, answer and record identity name the exact retained bytes of the record.
		original, ok := raw[l.Source]
		if !ok || sha256Hex(original) != l.RecordSHA256 {
			t.Fatalf("line %d names %+v, which holds no record with its sha256", l.Line, l.Source)
		}
		var a, b bytes.Buffer
		if json.Compact(&a, original) != nil || json.Compact(&b, l.Record) != nil || a.String() != b.String() {
			t.Fatalf("line %d's record is not its source record:\n%s\n%s", l.Line, original, l.Record)
		}
		if l.Line != int64(i+1) || len(l.Framing.GUID) != 36 || l.Framing.Mark != Model || l.Framing.Version != CommonFraming {
			t.Fatalf("line %d framing %+v", l.Line, l.Framing)
		}
		var id struct {
			ID json.Number `json:"id"`
		}
		d := json.NewDecoder(bytes.NewReader(l.Record))
		d.UseNumber()
		if err = d.Decode(&id); err != nil {
			t.Fatal(err)
		}
		routing, _ := id.ID.Int64()
		subject, err := StoredTopic(l.Repository.Name, l.Kind, routing, l.Action)
		if err != nil || StoredHeaderBytes(subject) != len("NATS/1.0\r\nNats-Msg-Id: github."+l.Framing.GUID+":"+subject+"\r\n\r\n") {
			t.Fatalf("line %d's GUID does not fit the common header model: %v", l.Line, err)
		}
		if string(l.Repository.ID) != "7" || l.Repository.Mark != Measured || !strings.HasPrefix(l.Repository.Source.Record, "run:") {
			t.Fatalf("line %d repository identity %+v is not the run list's own object", l.Line, l.Repository)
		}
		for _, input := range l.Inputs {
			if _, ok := defs[input]; !ok {
				t.Fatalf("line %d uses undefined input %s", l.Line, input)
			}
		}
		final, before := lineHas(l, "encoder-input#record-at-completed"), lineHas(l, "encoder-input#record-before-completed")
		if final == before || final != (l.Action == "completed") || !lineHas(l, "encoder-input#framing") || !lineHas(l, "encoder-input#common-framing") {
			t.Fatalf("line %d (%s.%s) lacks its record-state or framing inputs: %v", l.Line, l.Kind, l.Action, l.Inputs)
		}
		for _, w := range l.Weights {
			if w.Messages <= 0 || len(s.Inventory.ResolveInputs(refs(w.Inputs))) != len(w.Inputs) || len(w.Inputs) == 0 {
				t.Fatalf("line %d weight %+v is not positive or names no inventory input", l.Line, w)
			}
			mass[[3]string{w.Repository, w.Axis, w.Component}] += w.Messages
		}
	}
	if defs["encoder-input#record-before-completed"].Mark != Model || defs["encoder-input#record-at-completed"].Mark != Measured || defs["encoder-input#framing"].Mark != Model || defs["encoder-input#common-framing"].Mark != Model {
		t.Fatalf("record-state and framing marks: %+v", m.UsedInputs)
	}
	find := func(kind, action, record string) EncoderInputLine {
		t.Helper()
		for _, l := range lines {
			if l.Kind == kind && l.Action == action && l.Source.Record == record {
				return l
			}
		}
		var held []string
		for _, l := range lines {
			if l.Kind == kind {
				held = append(held, l.Action+" "+l.Source.Record)
			}
		}
		t.Fatalf("no %s.%s line of %s; the %s lines are %v; represented %+v", kind, action, record, kind, held, m.Represented)
		return EncoderInputLine{}
	}
	big := find("workflow_job", "queued", "job:9007199254740993")
	if !bytes.Contains(big.Record, []byte(`"id":9007199254740993`)) || !bytes.Contains(big.Record, []byte(`"run_id":101`)) {
		t.Fatalf("the id beyond 2^53 was not kept as written: %s", big.Record)
	}
	never := find("workflow_job", "queued", "job:1002")
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(never.Record, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["started_at"]) != "null" || string(fields["completed_at"]) != "null" || string(fields["conclusion"]) != "null" {
		t.Fatalf("explicit nulls were not kept: %s", never.Record)
	}
	if _, ok := fields["runner_name"]; ok {
		t.Fatal("an absent member was fabricated")
	}
	for _, l := range lines {
		if l.Source.Record == "job:1002" && l.Action != "queued" {
			t.Fatalf("a never-started job's final record was given an action it never had: %s", l.Action)
		}
	}
	if rep := find("check_run", "created", "check:9100"); !bytes.Contains(rep.Record, []byte(`"output":{"annotations_count":0,"title":null}`)) && !bytes.Contains(rep.Record, []byte(`"title":null`)) {
		t.Fatalf("a nested null was not kept: %s", rep.Record)
	}

	// Weights: H/S = 3 on each other-App record, M/S on the Actions representative, and the counted
	// mass with no record of its own named apart rather than expanded into lines.
	repo1, repo2 := s.ids.id("repository", "owner-a/repo-0001"), s.ids.id("repository", "owner-a/repo-0002")
	other := 0
	for _, l := range lines {
		if l.Kind == "check_run" && l.Action == "created" && l.Source.Record != "check:9100" {
			other++
			if len(l.Weights) != 1 || l.Weights[0].Messages != 3 || l.Weights[0].Component != otherApps || l.Weights[0].Mark != Model {
				t.Fatalf("other-App line weights %+v; want H/S = 3, MODEL", l.Weights)
			}
		}
	}
	if other != 21 {
		t.Fatalf("%d other-App created lines; want 21, one for each record", other)
	}
	for _, row := range []struct {
		action string
		want   float64
	}{{"created", 7}, {"completed", 1}} {
		rep := find("check_run", row.action, "check:9100")
		if len(rep.Weights) != 1 || rep.Weights[0].Messages != row.want || rep.Weights[0].Component != actionsJobs || rep.Weights[0].Mark != Model || !lineHas(rep, "encoder-input#representative-record") {
			t.Fatalf("the Actions representative of %s carries %+v; want M/S = %g, MODEL", row.action, rep.Weights, row.want)
		}
	}
	represented := map[[3]string]float64{}
	for _, r := range m.Represented {
		if r.Mark != Model || r.Basis == "" || len(s.Inventory.ResolveInputs(refs(r.Inputs))) != len(r.Inputs) {
			t.Fatalf("represented mass %+v is unnamed or unpinned", r)
		}
		represented[[3]string{r.Repository, r.Axis, r.Component}] += r.Messages
	}
	if represented[[3]string{repo2, "check_run.created", actionsJobs}] != 1 || represented[[3]string{repo2, "check_run.completed", actionsJobs}] != 1 || represented[[3]string{repo2, "workflow_job.waiting", waitingUnjoined}] != 1 || len(represented) != 3 {
		t.Fatalf("represented mass %+v", m.Represented)
	}
	// Independent reconciliation: every repository component's counted total is its lines'
	// weights plus its represented mass.
	for _, repo := range s.Inventory.Repositories {
		for axis, a := range repo.Axes {
			for name, part := range a.Components {
				key := [3]string{repo.ID, axis, name}
				if got := mass[key] + represented[key]; !near(got, part.Total) {
					t.Errorf("%s %s %s: lines %g + represented %g, counted %g", repo.ID, axis, name, mass[key], represented[key], part.Total)
				}
				delete(mass, key)
				delete(represented, key)
			}
		}
	}
	if len(mass) != 0 || len(represented) != 0 {
		t.Fatalf("stream weights outside the inventory's components: %v %v", mass, represented)
	}
	if repo1 == repo2 {
		t.Fatal("repositories share an id")
	}
	// A used modelled zero: never-started jobs give no in_progress line, yet the stream keeps the
	// component's own MODEL inputs from the inventory.
	zero := slices.IndexFunc(m.Components, func(c EncoderStreamComponent) bool {
		return c.Repository == repo1 && c.Axis == "workflow_job.in_progress" && c.Component == "never-started job records"
	})
	if zero < 0 || m.Components[zero].Lines != 0 || m.Components[zero].Counted != 0 || inputMark(s.Inventory.ResolveInputs(refs(m.Components[zero].Inputs)), true, true, true) != Model {
		t.Fatalf("the used modelled zero lost its inputs: %+v", m.Components)
	}
	kinds := map[string]EncoderStreamKind{}
	for _, k := range m.Kinds {
		kinds[k.Kind] = k
	}
	if k := kinds["check_run"]; k.SourceRecords != 22 || k.Lines != 23 || !near(k.LineMessages, 63+7+1) || k.RepresentedMessages != 2 {
		t.Fatalf("check_run sources, lines and mass are not kept apart: %+v", k)
	}

	// A kind with counted messages and no collected record has no line, only represented mass.
	none := synthUseWorld("unused-model")
	dir, out, _ = streamCollection(t, none, nil)
	noRecord := writeWholeStream(t, streamOptions(dir, out, filepath.Join(t.TempDir(), "stream")))
	for _, k := range noRecord.Kinds {
		if k.Kind == "check_run" && (k.Lines != 0 || k.SourceRecords != 0 || k.RepresentedMessages != 2) {
			t.Fatalf("a kind with no collected record became encodable: %+v", k)
		}
	}
}

func refs(ids []string) []UsedInput {
	out := make([]UsedInput, 0, len(ids))
	for _, id := range ids {
		out = append(out, UsedInput{ID: id})
	}
	return out
}

func TestEncoderStreamResumesFromItsHashBoundCheckpoint(t *testing.T) {
	t.Parallel()
	r := synthCollection(t)
	out := t.TempDir()
	o := synthOptions(r.dir)
	o.Out = out
	if _, err := Summarize(o); err != nil {
		t.Fatal(err)
	}
	// Parts of 4 KiB close inside resumed invocations as well as at the end: each closed part
	// must compress to the same gzip bytes, name and hash as in one invocation.
	wholeOptions := streamOptions(r.dir, out, filepath.Join(t.TempDir(), "whole"))
	wholeOptions.PartBytes = 4 << 10
	whole := writeWholeStream(t, wholeOptions)

	// One answer per invocation: every pause and resume must give the same bytes.
	resumed := streamOptions(r.dir, out, filepath.Join(t.TempDir(), "resumed"))
	resumed.Budget, resumed.PartBytes = time.Nanosecond, wholeOptions.PartBytes
	invocations := 0
	var m *EncoderStreamManifest
	for done := false; !done; invocations++ {
		var err error
		if m, done, err = WriteEncoderStream(resumed); err != nil {
			t.Fatalf("invocation %d: %v", invocations+1, err)
		}
		if invocations > 10000 {
			t.Fatal("the stream pass made no progress")
		}
	}
	a, _ := whole.SHA256()
	b, _ := m.SHA256()
	if invocations < 10 || len(whole.Parts) < 3 || a != b || !slices.Equal(whole.Parts, m.Parts) {
		t.Fatalf("%d resumed invocations gave stream %s of %d parts; one invocation gave %s of %d parts", invocations, b, len(m.Parts), a, len(whole.Parts))
	}
	again, done, err := WriteEncoderStream(resumed)
	if err != nil || !done {
		t.Fatalf("a finished stream was not read back: %v", err)
	}
	if c, _ := again.SHA256(); c != a {
		t.Fatal("a finished stream read back differently")
	}

	// Progress is bound to its bytes: a changed open part or closed part stops the resume.
	for _, corrupt := range []string{"open", "manifest-part"} {
		t.Run(corrupt, func(t *testing.T) {
			o := streamOptions(r.dir, out, filepath.Join(t.TempDir(), "stream"))
			o.Budget = time.Nanosecond
			for range 3 {
				if _, _, err := WriteEncoderStream(o); err != nil {
					t.Fatal(err)
				}
			}
			if corrupt == "open" {
				path := filepath.Join(o.Out, encoderOpenPart)
				for range 1000 {
					if info, err := os.Stat(path); err == nil && info.Size() > 0 {
						break
					}
					if _, done, err := WriteEncoderStream(o); err != nil || done {
						t.Fatalf("the pass ended before its open part held a line: %v", err)
					}
				}
				b, err := os.ReadFile(path)
				if err != nil || len(b) == 0 {
					t.Fatalf("no open part: %v", err)
				}
				b[0] ^= 1
				if err = os.WriteFile(path, b, 0o600); err != nil {
					t.Fatal(err)
				}
				if _, _, err = WriteEncoderStream(o); err == nil || !strings.Contains(err.Error(), "sha256") {
					t.Fatalf("a changed open part was resumed: %v", err)
				}
				return
			}
			o.Budget = 0
			if _, _, err := WriteEncoderStream(o); err != nil {
				t.Fatal(err)
			}
			read, err := ReadEncoderStream(o.Out)
			if err != nil || len(read.Parts) == 0 {
				t.Fatalf("read the finished stream: %v", err)
			}
			path := filepath.Join(o.Out, read.Parts[0].Path)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			b[len(b)/2] ^= 1
			if err = os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err = ReadEncoderStream(o.Out); err == nil {
				t.Fatal("a changed stream part was read as the stream")
			}
			if _, _, err = WriteEncoderStream(o); err == nil {
				t.Fatal("a changed stream part satisfied a finished pass")
			}
		})
	}

	// A progress of the earlier format, whose checkpoint held plain records under "raw", is
	// refused rather than resumed without its records.
	earlier := streamOptions(r.dir, out, filepath.Join(t.TempDir(), "earlier"))
	earlier.Budget = time.Nanosecond
	progressPath := filepath.Join(earlier.Out, encoderProgressFile)
	held := func() []byte {
		b, err := os.ReadFile(progressPath)
		if err != nil || !bytes.Contains(b, []byte(`"raw_flate":`)) {
			return nil
		}
		return b
	}
	for range 1000 {
		if held() != nil {
			break
		}
		if _, done, err := WriteEncoderStream(earlier); err != nil || done {
			t.Fatalf("the pass ended before a checkpoint held a record: %v", err)
		}
	}
	saved := held()
	if saved == nil {
		t.Fatal("no checkpoint held a record")
	}
	if err := os.WriteFile(progressPath, bytes.ReplaceAll(saved, []byte(`"raw_flate":`), []byte(`"raw":`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteEncoderStream(earlier); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("a progress whose checkpoint holds plain records was resumed: %v", err)
	}

	// A directory that holds anything but this pass's own progress is no place to resume.
	stale := filepath.Join(t.TempDir(), "stale")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "ci-encoder-input-00001-left-over.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteEncoderStream(streamOptions(r.dir, out, stale)); err == nil {
		t.Fatal("a stale output directory was accepted")
	}
	other := t.TempDir()
	o2 := synthOptions(r.dir)
	o2.Out, o2.Key = other, []byte(strings.Repeat("k", 32))
	if _, err := Summarize(o2); err != nil {
		t.Fatal(err)
	}
	moved := streamOptions(r.dir, other, resumed.Out)
	moved.PartBytes = resumed.PartBytes
	if _, _, err := WriteEncoderStream(moved); err == nil || !errors.Is(err, errStreamIdentity) {
		t.Fatalf("progress of another inventory's stream was resumed: %v", err)
	}
}
