package cijobs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func axisTotal(t *testing.T, s *Summary, axis string) float64 {
	t.Helper()
	a, ok := s.Inventory.Axes[axis]
	if !ok {
		t.Fatalf("no axis %s", axis)
	}
	return a.Total
}

func TestEveryActionIsCounted(t *testing.T) {
	t.Parallel()
	r, s := synthInventory(t)
	if s.Inventory.Status != StatusComplete {
		t.Fatalf("synthetic inventory incomplete: %+v", s.Inventory.Causes)
	}
	want := map[string]float64{"workflow_job.queued": 7, "workflow_job.waiting": 3, "workflow_job.in_progress": 6, "workflow_job.completed": 7, "check_run.created": 10, "check_run.completed": 10, "workflow_run.requested": 3, "workflow_run.in_progress": 5, "workflow_run.completed": 5}
	for axis, n := range want {
		if got := axisTotal(t, s, axis); got != n {
			t.Errorf("%s = %g, want %g", axis, got, n)
		}
	}
	raw, err := encodeIndented(s.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		t.Run("missing "+action+" fails", func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			delete(doc["axes"].(map[string]any), "workflow_job."+action)
			b, _ := json.Marshal(doc)
			if err := ValidateInventory(b); err == nil {
				t.Fatal("an inventory without the action validated")
			}
		})
	}
	_ = r
}

func TestEachJobCountComesFromAJobRecord(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	for _, axis := range []string{"workflow_job.queued", "workflow_job.completed"} {
		c := componentOf(t, s.Inventory.Axes[axis], jobRecords)
		if c.Count != float64(c.Records) || c.CountMark != Measured || !strings.Contains(c.Source, "jobs?filter=all") {
			t.Fatalf("%s is not one per job record: %+v", axis, c)
		}
	}
	queued := componentOf(t, s.Inventory.Axes["workflow_job.queued"], jobRecords)
	// 1001-1004, 1007 and 1008 of repository 1 and 2001 of repository 2 were created in the window;
	// 1005 and 1006 were not. No per-job estimate fills a count.
	if queued.Count != 7 {
		t.Fatalf("queued from records = %g", queued.Count)
	}
}

func TestEachActionCountsAtItsOwnTimestamp(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	repo := repoOf(t, s, "owner-a/repo-0001")
	in := repo.Axes["workflow_job.in_progress"].Components
	for _, row := range []struct {
		name string
		got  float64
		want float64
	}{
		{"queued: the job created before the window is not counted, the unfinished job is", repo.Axes["workflow_job.queued"].Total, 6},
		{"in_progress of started jobs: the job that started before the window is not counted", in["started job records"].Total, 4},
		{"in_progress of the skipped job, a model", in["skipped job records"].Total, 1},
		{"never-started job gives no in_progress", in["never-started job records"].Total, 0},
		{"completed: the job that crossed the window's start is counted, the unfinished one is not", repo.Axes["workflow_job.completed"].Total, 6},
		{"day 1 holds only the crossing job's completion", repo.Axes["workflow_job.completed"].Daily[0], 1},
		{"day 7 holds the unfinished job's queued", repo.Axes["workflow_job.queued"].Daily[6], 1},
	} {
		if row.got != row.want {
			t.Errorf("%s: %g, want %g", row.name, row.got, row.want)
		}
	}
	if in["never-started job records"].Records != 1 {
		t.Fatalf("the never-started job's record is not named: %+v", in)
	}
}

func TestTheSummaryGivesEveryActionAndRepositoryItsThreeStatistics(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	busiest := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if h := s.Inventory.CombinedBusiestHour; h == nil || !h.Start.Equal(busiest) || h.Count != 16 {
		t.Fatalf("combined busiest hour %+v", h)
	}
	for _, axis := range CIAxes {
		a := s.Inventory.Axes[axis]
		if a.MeanPerSecond != a.Total/604800 || a.PeakHour == nil || a.BusiestMinute == nil || a.OneTimesPerSecond == nil || len(a.Daily) != 7 || len(a.Hourly) != 168 {
			t.Fatalf("%s lacks a statistic: %+v", axis, a)
		}
		if *a.OneTimesPerSecond != a.Hourly[34]/3600 {
			t.Fatalf("%s one-times rate is not its count in the combined busiest hour", axis)
		}
	}
	queued := s.Inventory.Axes["workflow_job.queued"]
	if !queued.BusiestMinute.Start.Equal(busiest) || queued.BusiestMinute.Count != 2 || queued.BusiestMinute.PerSecond != 2.0/60 {
		t.Fatalf("busiest minute %+v", queued.BusiestMinute)
	}
	for _, name := range []string{"owner-a/repo-0001", "owner-a/repo-0002", "owner-a/repo-0003"} {
		repo := repoOf(t, s, name)
		for _, axis := range CIAxes {
			a, ok := repo.Axes[axis]
			if !ok || a.MeanPerSecond != a.Total/604800 || (a.Total > 0) != (a.PeakHour != nil && a.BusiestMinute != nil) {
				t.Fatalf("%s %s statistics %+v", name, axis, a)
			}
		}
	}
	if p := repoOf(t, s, "owner-a/repo-0002").Axes["workflow_job.queued"].PeakHour; p == nil || !p.Start.Equal(time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("repository peak hour %+v", p)
	}
}

func inventoryObject(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// archivalComponentMarks are the fixed count and timing marks the original writer published for
// each component whatever the evidence, as its own output shows. The extended writer derives
// them from the inputs it applied, so an archival copy must carry these, not the derived ones.
var archivalComponentMarks = map[string][2]string{
	"workflow_job.queued/job records":                            {"MEASURED", "MEASURED"},
	"workflow_job.waiting/approval entries joined to jobs":       {"MEASURED", "MODEL"},
	"workflow_job.waiting/approval entries without a joined job": {"MODEL", "MODEL"},
	"workflow_job.in_progress/started job records":               {"MEASURED", "MEASURED"},
	"workflow_job.in_progress/skipped job records":               {"MODEL", "MEASURED"},
	"workflow_job.in_progress/never-started job records":         {"MODEL", "MODEL"},
	"workflow_job.completed/job records":                         {"MEASURED", "MEASURED"},
	"check_run.created/Actions jobs":                             {"MEASURED", "MEASURED"},
	"check_run.created/other Apps' sampled heads":                {"MODEL", "MODEL"},
	"check_run.completed/Actions jobs":                           {"MEASURED", "MEASURED"},
	"check_run.completed/other Apps' sampled heads":              {"MODEL", "MEASURED"},
	"workflow_run.requested/first attempts":                      {"MEASURED", "MEASURED"},
	"workflow_run.in_progress/attempt records":                   {"MEASURED", "MEASURED"},
	"workflow_run.completed/attempt records":                     {"MEASURED", "MEASURED"},
}

func archivalMarks(axis, component string) [2]string {
	marks, ok := archivalComponentMarks[axis+"/"+component]
	if !ok {
		panic("the original writer published no component " + axis + "/" + component)
	}
	return marks
}

// archivalInventory turns an extended document into the original writer's: no used inputs, and
// that writer's fixed component marks with the axis marks and sources they gave.
func archivalInventory(value any) {
	switch value := value.(type) {
	case map[string]any:
		delete(value, "used_inputs")
		for _, child := range value {
			archivalInventory(child)
		}
		if axes, ok := value["axes"].(map[string]any); ok {
			for name, raw := range axes {
				axis := raw.(map[string]any)
				if parts, ok := axis["components"].(map[string]any); ok {
					for component, raw := range parts {
						raw.(map[string]any)["count_mark"] = archivalMarks(name, component)[0]
					}
					continue
				}
				components, ok := axis["components"].([]any)
				if !ok {
					continue
				}
				axis["mark"] = Measured
				sources := []string{}
				for _, raw := range components {
					component := raw.(map[string]any)
					marks := archivalMarks(name, component["name"].(string))
					component["count_mark"], component["timing_mark"] = marks[0], marks[1]
					if component["count_mark"] == Model && (component["count"].(float64) > 0 || component["records"].(float64) > 0) {
						axis["mark"] = Model
					}
					source := component["source"].(string)
					if !slices.Contains(sources, source) {
						sources = append(sources, source)
					}
				}
				axis["source"] = strings.Join(sources, "; ")
			}
		}
		if retained, ok := value["retained_72h"].([]any); ok {
			for _, raw := range retained {
				row := raw.(map[string]any)
				row["messages"].(map[string]any)["mark"] = Model
				row["bytes"].(map[string]any)["mark"] = Model
			}
		}
	case []any:
		for _, child := range value {
			archivalInventory(child)
		}
	}
}
func TestTheSummaryMarksEveryValueMeasuredOrModelWithWindowSourceAndCommand(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	inv := s.Inventory

	for _, row := range []struct {
		name, axis, component string
		count, timing         string
	}{
		{"normal job", "workflow_job.queued", jobRecords, Measured, Measured},
		{"skipped job", "workflow_job.in_progress", "skipped job records", Model, Measured},
		{"never-started job", "workflow_job.in_progress", "never-started job records", Model, Model},
		{"waiting joined to a job", "workflow_job.waiting", waitingJoined, Measured, Model},
		{"waiting without a joined job", "workflow_job.waiting", waitingUnjoined, Model, Model},
		{"Actions check-run copies", "check_run.created", actionsJobs, Measured, Measured},
		{"other Apps' check-run copies", "check_run.created", otherApps, Model, Model},
		{"workflow_run copies", "workflow_run.requested", "first attempts", Measured, Measured},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := inv.Axes[row.axis]
			c := componentOf(t, a, row.component)
			if c.CountMark != row.count || c.TimingMark != row.timing || c.Basis == "" || c.Source == "" {
				t.Fatalf("%+v", c)
			}
			if !a.Window.From.Equal(inv.Window.Start) || !a.Window.To.Equal(inv.Window.End) || a.Source == "" || !strings.Contains(a.Command, "ci-jobs summarize") {
				t.Fatalf("axis provenance %+v", a)
			}
		})
	}
	t.Run("sweep", func(t *testing.T) {
		sweep := inv.Sweep
		for _, v := range []struct {
			value ReadingValue
			mark  string
		}{{sweep.Writes, Measured}, {sweep.FailedRequests, Model}, {sweep.RedeliveryRequests, Model}, {sweep.ListRequests, Model}, {sweep.RelayDeliveries, Measured}} {
			if v.value.Mark != v.mark || v.value.Source == "" || v.value.Basis == "" || !strings.Contains(v.value.Command, "ci-jobs sweep-readings") || strings.Contains(v.value.Command, "project-example") || !v.value.Window.From.Equal(inv.Window.Start) {
				t.Fatalf("sweep provenance %+v", v.value)
			}
		}
	})
	if inv.Axes["workflow_job.queued"].Mark != Measured || inv.Axes["workflow_job.waiting"].Mark != Model {
		t.Fatal("an axis with a model component is not marked MODEL")
	}
	for _, row := range []struct {
		world, axis, component string
		total                  float64
		mark, purpose          string
		timing                 string // the component's timing mark, where the row states one
	}{
		{"positive-zero", "check_run.completed", otherApps, 1, Model, "sampled-none", ""},
		{"sampled-none", "check_run.completed", otherApps, 0, Model, "sampled-none", ""},
		{"empty-frame", "check_run.completed", otherApps, 0, Model, "empty-frame", ""},
		{"positive-zero", "check_run.created", otherApps, 1, Model, "sampled-none", ""},
		{"sampled-none", "check_run.created", otherApps, 0, Model, "sampled-none", ""},
		{"positive-time-zero", "check_run.created", otherApps, 1, Model, "timing", ""},
		{"all-time-zero", "check_run.created", otherApps, 0, Model, "timing", ""},
		{"waiting-positive-zero", "workflow_job.waiting", waitingUnjoined, 1, Model, "count", ""},
		{"waiting-zero", "workflow_job.waiting", waitingUnjoined, 0, Model, "timing", ""},
		{"waiting-time-zero", "workflow_job.waiting", waitingJoined, 0, Model, "timing", ""},
		{"unused-model", "workflow_job.in_progress", "never-started job records", 1, Measured, "", ""},
		{"never-started", "workflow_job.in_progress", "never-started job records", 0, Model, "count", ""},
		{"skipped", "workflow_job.in_progress", "skipped job records", 1, Model, "count", ""},
		// The H/S weight is a count input and no check time was placed: no timing input
		// applies, so the timing mark is the rule's MODEL, never MEASURED.
		{"unplaced-check", "check_run.created", otherApps, 0, Model, "H/S weight", Model},
	} {
		t.Run("isolated/"+row.world+"/"+row.axis, func(t *testing.T) {
			_, isolated := summarized(t, synthUseWorld(row.world))
			a := isolated.Inventory.Axes[row.axis]
			c := componentOf(t, a, row.component)
			if a.Total != row.total || a.Mark != row.mark {
				t.Errorf("%s total=%g mark=%s; want total=%g mark=%s", row.axis, a.Total, a.Mark, row.total, row.mark)
			}
			if row.timing != "" && c.TimingMark != row.timing {
				t.Errorf("%s %s timing_mark=%s; want %s", row.axis, row.component, c.TimingMark, row.timing)
			}
			uses := c.UsedInputs
			if uses == nil {
				t.Fatal("component has no replay-derived used_inputs")
			}
			if row.purpose == "" {
				if len(uses) != 0 {
					t.Fatalf("unused catalogue branch has inputs: %+v", uses)
				}
				for _, retained := range isolated.Inventory.Retained {
					if retained.Kind == "workflow_job" && (retained.Messages.Mark != Measured || retained.Bytes.Mark != Model) {
						t.Errorf("a size-only model tainted the count or lost its own mark: %+v", retained)
					}
				}
				return
			}
			found := false
			var usedID string
			for _, use := range uses {
				if use.Mark == Model && strings.Contains(use.Purpose, row.purpose) {
					found, usedID = true, use.ID
					if len(use.Sources) == 0 {
						t.Errorf("used model has no raw source reference: %+v", use)
					}
					for _, source := range use.Sources {
						if source.Part == "" || len(source.SHA256) != 64 || source.Seq == 0 || source.Record == "" {
							t.Errorf("incomplete raw source reference: %+v", source)
						}
					}
				}
			}
			if !found {
				t.Errorf("no applied MODEL %s input: %+v", row.purpose, uses)
			}
			if row.component == otherApps || strings.HasPrefix(row.world, "waiting") {
				if c.Count != 0 || c.Records != 0 {
					t.Errorf("the model-zero control is masked by positive records: %+v", c)
				}
			}
			if !strings.Contains(isolated.Document(), usedID) {
				t.Error("document omits the applied model's logical input id")
			}
			for _, size := range isolated.Inventory.Sizes {
				if size.Kind+"."+size.Action == row.axis && (size.Mark != Model || size.StoredMark != Model || len(size.UsedInputs) == 0) {
					t.Errorf("size statistic lost its mark or used inputs: %+v", size)
				}
				if (row.world == "empty-frame" || row.world == "sampled-none" || row.world == "all-time-zero") && size.Kind+"."+size.Action == row.axis {
					if size.Body.N != 0 || size.Body.Mean != nil || size.Body.P50 != nil || size.Body.Max != nil || size.Stored.Mean != nil {
						t.Errorf("an empty model population became a numeric size: %+v", size)
					}
				}
			}
			for _, retained := range isolated.Inventory.Retained {
				if strings.HasPrefix(row.axis, retained.Kind+".") && (len(retained.Messages.UsedInputs) == 0 || len(retained.Bytes.UsedInputs) == 0 || retained.Bytes.Mark != Model) {
					t.Errorf("retained value lost its used inputs: %+v", retained)
				}
				if (row.world == "empty-frame" || row.world == "sampled-none" || row.world == "all-time-zero") && retained.Kind == "check_run" {
					if retained.Messages.Value == nil || *retained.Messages.Value != 0 || retained.Bytes.Value == nil || *retained.Bytes.Value != 0 || retained.Messages.Mark != Model {
						t.Errorf("model-zero retained totals lost their exact zero or mark: %+v", retained)
					}
				}
			}
		})
	}
	t.Run("positive frame without a successful sample remains unknown", func(t *testing.T) {
		world := synthUseWorld("sampled-none")
		r := newSynthRig(t, world)
		r.reply = func(call string) Answer {
			if strings.Contains(call, "/check-suites") {
				return Answer{Status: 403, Body: json.RawMessage(`{"message":"refused"}`)}
			}
			return synthReply(world, call)
		}
		r.synthPopulation()
		r.finish()
		if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation, Flush: true}); err != nil {
			t.Fatal(err)
		}
		isolated, err := BuildInventory(SummaryOptions{Dir: r.dir, Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize"}})
		if err != nil {
			t.Fatal(err)
		}
		copies := isolated.Inventory.Repositories[0].Copies
		if isolated.Inventory.Status != StatusIncomplete || copies == nil || copies.Frame != 1 || copies.Sampled != 0 || copies.Weight != nil || !strings.Contains(copies.Model, "unknown") {
			t.Fatalf("failed samples became zero evidence: %+v", copies)
		}
	})
}

func TestTheSummaryOutputValidatesAgainstTheInventorySchema(t *testing.T) {
	t.Parallel()
	r := synthCollection(t)
	out := t.TempDir()
	o := synthOptions(r.dir)
	o.Out = out
	if _, err := Summarize(o); err != nil {
		t.Fatal(err)
	}
	inv, raw, err := ReadInventory(filepath.Join(out, InventoryFile))
	if err != nil || inv.Status != StatusComplete {
		t.Fatalf("written inventory: %v %s", err, inv.Status)
	}
	for _, private := range []string{"owner-a", synthInstallation, "/scratch/private", "project-example", "relay-example"} {
		if i := strings.Index(string(raw), private); i >= 0 {
			t.Fatalf("the public-shaped inventory names %s: %s", private, raw[max(i-200, 0):min(i+100, len(raw))])
		}
	}
	private, err := os.ReadFile(filepath.Join(out, PrivateInventoryFile))
	if err != nil || !strings.Contains(string(private), "owner-a/repo-0001") {
		t.Fatalf("the private map lacks the real names: %v", err)
	}
	doc, err := os.ReadFile(filepath.Join(out, InventoryDocument))
	if err != nil || !strings.HasPrefix(string(doc), "COMPLETE: ") || !strings.Contains(string(doc), "owner-a/repo-excluded") {
		t.Fatalf("document %v:\n%.300s", err, doc)
	}
	d := inventoryObject(t, inv)
	axis := d["axes"].(map[string]any)["check_run.created"].(map[string]any)
	if _, ok := axis["used_inputs"].([]any); !ok {
		t.Error("new writer omits the axis used_inputs array")
	}
	evidence := d["evidence"].(map[string]any)
	if uses, ok := evidence["used_inputs"].([]any); !ok || len(uses) == 0 {
		t.Error("new writer omits the evidence used_inputs")
	}
	archivalInventory(d)
	archived, _ := json.Marshal(d)
	if err := ValidateInventory(archived); err != nil {
		t.Fatalf("archival inventory no longer validates: %v", err)
	}
	archivePath := filepath.Join(out, "archival-inventory.json")
	if err := os.WriteFile(archivePath, archived, 0600); err != nil {
		t.Fatal(err)
	}
	archive, _, err := ReadInventory(archivePath)
	if err != nil || archive.Evidence.UsedInputs != nil || archive.Axes["check_run.created"].UsedInputs != nil {
		t.Fatalf("archive lost the distinction between missing and unused: %v", err)
	}
	for _, mutate := range []func(map[string]any){
		func(d map[string]any) { d["status"] = "PARTIAL" },
		func(d map[string]any) { d["supports_enablement"] = false },
		func(d map[string]any) {
			d["axes"].(map[string]any)["check_run.created"].(map[string]any)["components"] = []any{}
		},
		func(d map[string]any) { d["sizes"] = []any{} },
		func(d map[string]any) { d["repositories"].([]any)[0].(map[string]any)["id"] = "owner-a/repo-0001" },
		func(d map[string]any) { d["evidence"].(map[string]any)["used_inputs"] = nil },
		func(d map[string]any) {
			d["evidence"].(map[string]any)["used_inputs"].([]any)[0].(map[string]any)["id"] = "not-an-input"
		},
		func(d map[string]any) {
			d["evidence"].(map[string]any)["used_inputs"].([]any)[0].(map[string]any)["count_use"] = "true"
		},
	} {
		var d map[string]any
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		mutate(d)
		b, _ := json.Marshal(d)
		if ValidateInventory(b) == nil {
			t.Fatalf("a malformed inventory validated: %.200s", b)
		}
	}
}

func TestAnIncompleteInventoryStatesItSupportsNoEnablement(t *testing.T) {
	t.Parallel()
	r := synthCollection(t)
	o := synthOptions(r.dir)
	o.ProducerProof, o.Sweep = "", ""
	o.Out = t.TempDir()
	s, err := Summarize(o)
	if err != nil {
		t.Fatal(err)
	}
	inv := s.Inventory
	codes := []string{}
	for _, c := range inv.Causes {
		codes = append(codes, c.Code)
	}
	if inv.Status != StatusIncomplete || inv.SupportsEnablement || inv.Statement != NoEnablement || !slices.Contains(codes, "producer-proof") || !slices.Contains(codes, "sweep") {
		t.Fatalf("incomplete inventory %+v", inv.Causes)
	}
	doc, err := os.ReadFile(filepath.Join(o.Out, InventoryDocument))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(doc), "\n")
	if !strings.HasPrefix(first, "INCOMPLETE: ") || !strings.Contains(first, "supports no enablement") || !strings.Contains(first, "producer-proof (1)") || !strings.Contains(first, "sweep (1)") {
		t.Fatalf("first line %q", first)
	}
	if inv.Sweep != nil || inv.Axes["workflow_job.queued"].Total != 7 {
		t.Fatal("a missing source changed the read counts or became a zero")
	}
}

func TestTheSummaryListsEveryDeploymentRefusalWithItsCause(t *testing.T) {
	t.Parallel()
	world := synthWorld()
	world[0].refuse = "deployments"
	r := newSynthRig(t, world)
	r.reply = func(call string) Answer {
		if strings.Contains(call, "repo-0001/deployments?") {
			a, _ := ParseHTTP([]byte("HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\n\r\n{\"message\":\"Resource protected by organization SAML enforcement.\"}"))
			return a
		}
		return synthReply(world, call)
	}
	r.synthPopulation()
	r.finish()
	if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation, Flush: true}); err != nil {
		t.Fatal(err)
	}
	s, err := BuildInventory(SummaryOptions{Dir: r.dir, Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ repo, message, permission string }{
		{"owner-a/repo-0001", "Resource protected by organization SAML enforcement.", ""},
		{"owner-a/repo-0002", "Resource not accessible by integration", "deployments=read"},
	} {
		repo := repoOf(t, s, row.repo)
		if len(repo.DeploymentRefusals) != 1 {
			t.Fatalf("%s refusals %+v", row.repo, repo.DeploymentRefusals)
		}
		f := repo.DeploymentRefusals[0]
		if f.Purpose != "deployments" || f.Status != 403 || f.Cause != "deployments refused" || f.Message != row.message || f.AcceptedPermissions != row.permission || f.Seq == 0 {
			t.Fatalf("%s refusal %+v", row.repo, f)
		}
		models := repo.Axes["workflow_job.waiting"].Components[waitingUnjoined]
		if models.Total == 0 || models.CountMark != Model || len(repo.WaitingModels) == 0 || !strings.Contains(repo.WaitingModels[0].Reason, "refused with HTTP 403") {
			t.Fatalf("%s model counts beside its refusal %+v %+v", row.repo, models, repo.WaitingModels)
		}
	}
	if repo := repoOf(t, s, "owner-a/repo-0001"); repo.Axes["workflow_job.waiting"].Components[waitingJoined].Total != 0 || repo.Read != "read" {
		t.Fatalf("a refused deployment read joined a job or made the repository unreadable: %+v", repo)
	}
}

func TestTheSummaryTakesTheWindowsSweepReadings(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	sweep := s.Inventory.Sweep
	// Five summaries (upper ends 1, 2, 3, 5 and 6) and one failed sweep at the 300-request cap.
	if sweep == nil || sweep.SummarySweeps != 5 || sweep.FailedSweeps != 1 || sweep.SummaryRequestLower != 12 || sweep.SummaryRequestUpper != 17 || sweep.SweepRequestCap != 300 || *sweep.FailedRequests.Value != 300 || *sweep.RedeliveryRequests.Value != 317 || *sweep.BusiestSummaryRequestUpper != 6 || *sweep.FailedModelSharePercent != 100*300.0/317 || *sweep.Writes.Value != 60 {
		t.Fatalf("sweep %+v", sweep)
	}
	if got := *sweep.MeanPerSecond["redelivery_requests"]; got != 317.0/604800 {
		t.Fatalf("redelivery rate %g", got)
	}
	doc := s.Document()
	for _, text := range []string{"the busiest of them sent at most 6", "Each failed sweep counts the sweep's own cap of 300 requests (MODEL): 300 requests, 94.6% of the profile's redelivery-request axis"} {
		if !strings.Contains(doc, text) {
			t.Fatalf("the document does not state %q:\n%s", text, doc)
		}
	}
	r := synthCollection(t)
	writeSynthSweep(t, r.dir, "sweep-hour.json", ReadingWindow{From: time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)})
	o := synthOptions(r.dir)
	o.Sweep = filepath.Join(r.dir, "sweep-hour.json")
	other, err := BuildInventory(o)
	if err != nil {
		t.Fatal(err)
	}
	if other.Inventory.Status != StatusIncomplete || !slices.ContainsFunc(other.Inventory.Causes, func(c Cause) bool {
		return c.Code == "sweep" && strings.Contains(c.Detail, "not the inventory's window")
	}) {
		t.Fatalf("a sweep reading of another window was taken: %+v", other.Inventory.Causes)
	}
	o.Sweep, o.SweepHour = filepath.Join(r.dir, "sweep-readings.json"), filepath.Join(r.dir, "sweep-busy.json")
	writeSynthSweep(t, r.dir, "sweep-busy.json", ReadingWindow{From: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC)})
	busy, err := BuildInventory(o)
	if err != nil || busy.Inventory.Sweep.BusiestHour == nil || *busy.Inventory.Sweep.BusiestHour.PerSecond["writes"] != 60.0/3600 {
		t.Fatalf("busiest-hour sweep reading %+v %v", busy.Inventory.Sweep, err)
	}
	// A reading that modelled each failed sweep by the busiest summary, as an earlier reader did.
	o.SweepHour = ""
	editJSON(t, filepath.Join(r.dir, "sweep-readings.json"), func(d map[string]any) {
		delete(d, "sweep_request_cap")
		d["failed_requests"].(map[string]any)["value"], d["redelivery_requests"].(map[string]any)["value"] = 6, 23
	})
	foreign, err := BuildInventory(o)
	if err != nil || foreign.Inventory.Status != StatusIncomplete || !slices.ContainsFunc(foreign.Inventory.Causes, func(c Cause) bool {
		return c.Code == "sweep" && strings.Contains(c.Detail, "not 1 failed sweeps × the sweep's cap of 300")
	}) {
		t.Fatalf("a reading under another failed-sweep model was taken: %+v %v", foreign.Inventory.Causes, err)
	}
}

func TestTheSummaryReadsOnlyUploadedParts(t *testing.T) {
	t.Parallel()
	r := newSynthRig(t, synthWorld())
	r.synthPopulation()
	r.options.PartBytes = 0
	// Environments and the run list alone: the jobs come in the later, unuploaded part.
	r.options.MaxCalls = 2
	r.batch()
	if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation}); err != nil {
		t.Fatal(err)
	}
	r.options.PartBytes = DefaultPartBytes
	r.options.MaxCalls = 0
	r.finish()
	state := r.state()
	if len(state.Parts) != 2 || !state.Parts[0].Uploaded || state.Parts[1].Uploaded {
		t.Fatalf("setup: parts %+v", state.Parts)
	}
	s, err := BuildInventory(SummaryOptions{Dir: r.dir, Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize"}})
	if err != nil {
		t.Fatal(err)
	}
	ev := s.evidence[synthInstallation]
	if ev.derived.Seq != state.Parts[0].Last || len(ev.parts) != 1 {
		t.Fatalf("read past the uploaded frontier: seq %d parts %d", ev.derived.Seq, len(ev.parts))
	}
	if total := axisTotal(t, s, "workflow_job.queued"); total != 0 {
		t.Fatalf("an unuploaded part's jobs were counted: %g", total)
	}
	codes := map[string]bool{}
	for _, c := range s.Inventory.Causes {
		codes[c.Code] = true
	}
	if !codes["unuploaded-answers"] || !codes["evidence"] || !codes["collection-unfinished"] || s.Inventory.Status != StatusIncomplete {
		t.Fatalf("causes %+v", s.Inventory.Causes)
	}
	t.Run("a part whose bytes changed contributes nothing", func(t *testing.T) {
		if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation}); err != nil {
			t.Fatal(err)
		}
		state = r.state()
		path := filepath.Join(r.dir, state.Parts[0].Name)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)/2] ^= 1
		if err = os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		s, err := BuildInventory(SummaryOptions{Dir: r.dir, Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(s.evidence[synthInstallation].parts) != 0 || axisTotal(t, s, "workflow_run.requested") != 0 {
			t.Fatal("a part with a wrong hash was read")
		}
	})
}

func TestTheSizeModelRebuildsEachPayloadFromItsRecords(t *testing.T) {
	t.Parallel()
	job := json.RawMessage(`{ "id": 1, "name": "build <x> & y", "steps": [ {"name": "one", "number": 1} ], "run_attempt": 1 }`)
	repository := json.RawMessage(`{"full_name": "owner-a/repo-0001", "id": 7}`)
	var scratch bytes.Buffer
	sizes, err := jobRecordSizes(job, &scratch)
	if err != nil {
		t.Fatal(err)
	}
	repoLen, _ := compactLen(repository, &scratch)
	for _, row := range []struct {
		axis, file string
		steps      bool
		action     string
	}{
		{"workflow_job.queued", "workflow_job/queued.payload.json", false, ""},
		{"workflow_job.waiting", "workflow_job/waiting.payload.json", false, ""},
		{"workflow_job.in_progress", "workflow_job/in_progress.payload.json", true, ""},
		{"workflow_job.completed", "workflow_job/completed.success.with-organization.payload.json", true, ""},
		{"workflow_run.in_progress", "workflow_run/requested.payload.json", true, "in_progress"},
	} {
		t.Run(row.axis, func(t *testing.T) {
			raw, err := octokitPayloads.ReadFile("testdata/captured/octokit/" + row.file)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			event, _, _ := strings.Cut(row.axis, ".")
			var record map[string]json.RawMessage
			_ = json.Unmarshal(job, &record)
			if !row.steps {
				delete(record, "steps")
			}
			payload[event], _ = compactJSON(record)
			payload["repository"] = repository
			if row.action != "" {
				payload["action"], _ = json.Marshal(row.action)
			}
			rebuilt, err := compactJSON(payload)
			if err != nil {
				t.Fatal(err)
			}
			length := sizes.withSteps
			if !row.steps {
				length = sizes.withoutSteps
			}
			got, err := payloadSize(row.axis, length, repoLen)
			if err != nil || got != len(rebuilt) {
				t.Fatalf("payload size %d, rebuilt body %d bytes: %v", got, len(rebuilt), err)
			}
		})
	}
	t.Run("a repository with no run list keeps the example's own repository", func(t *testing.T) {
		raw, _ := octokitPayloads.ReadFile("testdata/captured/octokit/check_run/created.payload.json")
		var payload map[string]json.RawMessage
		_ = json.Unmarshal(raw, &payload)
		payload["check_run"] = json.RawMessage(`{"id":1}`)
		rebuilt, _ := compactJSON(payload)
		if got, err := payloadSize("check_run.created", len(`{"id":1}`), 0); err != nil || got != len(rebuilt) {
			t.Fatalf("%d vs %d: %v", got, len(rebuilt), err)
		}
	})
}

func TestTheSummaryGivesEachKindItsSizeTriple(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	if len(s.Inventory.Sizes) != len(CIAxes) {
		t.Fatalf("%d size entries", len(s.Inventory.Sizes))
	}
	for _, e := range s.Inventory.Sizes {
		axis := e.Kind + "." + e.Action
		total := s.Inventory.Axes[axis].Total
		if e.Mark != Model || e.StoredMark != Model || !strings.Contains(e.Template, OctokitCommit) || e.Body.N == 0 || e.Body.P50 == nil || *e.Body.P50 > *e.Body.P99 || *e.Body.P99 > *e.Body.Max || *e.Stored.P50 <= *e.Body.P50 {
			t.Fatalf("%s size %+v (total %g)", axis, e, total)
		}
	}
	if got := sizeTriple([]int{30, 10, 20, 40}); *got.P50 != 20 || *got.P99 != 40 || *got.Max != 40 || *got.Mean != 25 {
		t.Fatalf("triple %+v", got)
	}
	if empty := sizeTriple(nil); empty.N != 0 || empty.P50 != nil || empty.Max != nil {
		t.Fatal("an empty sample became a zero-byte size")
	}
	in := s.Inventory.Sizes[slices.IndexFunc(s.Inventory.Sizes, func(e SizeEntry) bool { return e.Kind == "workflow_run" && e.Action == "in_progress" })]
	if !strings.Contains(in.Basis, "derived") {
		t.Fatalf("the derived in_progress template is not named %q", in.Basis)
	}
}

func TestWaitingComesOnlyFromMatchingApprovalHistory(t *testing.T) {
	t.Parallel()
	w := ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)}
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name             string
		reviewers        []string
		approvals        []string
		url              string
		joined, unjoined float64
	}{
		{"matched job and environment", []string{"env-r"}, []string{"env-r"}, "https://github.com/owner-a/repo-0001/actions/runs/1/job/11", 1, 0},
		{"empty history", []string{"env-r"}, nil, "https://github.com/owner-a/repo-0001/actions/runs/1/job/11", 0, 0},
		{"unrelated environment", []string{"env-r"}, []string{"env-other"}, "https://github.com/owner-a/repo-0001/actions/runs/1/job/11", 0, 0},
		{"arbitrary URL", []string{"env-r"}, []string{"env-r"}, "https://github.com/owner-b/repo-0009/actions/runs/1/job/11", 0, 1},
		{"deployment waiting with branch policy alone", nil, nil, "https://github.com/owner-a/repo-0001/actions/runs/1/job/11", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRepoEvidence("owner-a/repo-0001")
			run := &runEvidence{attempt: 1, created: at, started: at, updated: at, status: "completed", jobs: map[int64]jobEvidence{11: {created: at}}, attempts: map[int]attemptEvidence{}}
			for _, env := range row.approvals {
				run.approvals = append(run.approvals, approvalEntry{names: []string{env}, ids: []int64{0}})
			}
			r.runs[1] = run
			r.deployments[7] = deploymentEvidence{environment: "env-r", created: at.Add(time.Minute)}
			r.statuses = []statusEvidence{{deployment: 7, urls: [2]string{row.url, ""}}}
			c := newRepoCounts()
			r.finishWaiting(w, row.reviewers, c, map[string]bool{})
			joined, unjoined := c.parts[countKey{"workflow_job.waiting", waitingJoined}], c.parts[countKey{"workflow_job.waiting", waitingUnjoined}]
			got := [2]float64{}
			if joined != nil {
				got[0] = joined.total()
			}
			if unjoined != nil {
				got[1] = unjoined.total()
			}
			if got != [2]float64{row.joined, row.unjoined} {
				t.Fatalf("waiting joined/unjoined %v", got)
			}
			if row.unjoined > 0 && (len(c.waiting) != 1 || c.waiting[0].Field != "run.run_started_at" || !c.waiting[0].At.Equal(at)) {
				t.Fatalf("model %+v", c.waiting)
			}
		})
	}
}

func TestTheOtherAppsCheckRunsAreCountedForEachSampledHead(t *testing.T) {
	t.Parallel()
	w := ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)}
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	frame := func(heads, sampled int, failures ...ReadFailure) (*repoCounts, *RepoState) {
		r := newRepoEvidence("owner-a/repo-0003")
		state := &RepoState{Failures: failures}
		for i := range heads {
			state.Heads = append(state.Heads, fmt.Sprint("sha-", i))
		}
		for i := range sampled {
			state.Sample = append(state.Sample, HeadState{SHA: fmt.Sprint("sha-", i), Done: true})
			for k := range 2 {
				r.checks[int64(i*2+k+1)] = checkEvidence{app: "app-other", started: at, completed: at.Add(time.Minute), size: 100}
			}
		}
		r.checks[999999] = checkEvidence{app: "github-actions", started: at, completed: at}
		c := newRepoCounts()
		r.finishChecks(w, state, c, map[string]bool{})
		return c, state
	}
	total := func(c *repoCounts, axis string) float64 {
		if t := c.parts[countKey{axis, otherApps}]; t != nil {
			return t.total()
		}
		return 0
	}
	t.Run("100 heads with two other-App checks each are 200 records and 400 deliveries", func(t *testing.T) {
		c, _ := frame(100, 100)
		if total(c, "check_run.created") != 200 || total(c, "check_run.completed") != 200 || c.copies.Records != 200 || *c.copies.Weight != 1 {
			t.Fatalf("%g created, %g completed, %+v", total(c, "check_run.created"), total(c, "check_run.completed"), c.copies)
		}
	})
	t.Run("H/S = 2 weights each sampled record twice", func(t *testing.T) {
		c, _ := frame(200, 100)
		if *c.copies.Weight != 2 || total(c, "check_run.created") != 400 {
			t.Fatalf("%+v %g", c.copies, total(c, "check_run.created"))
		}
	})
	t.Run("duplicate SHAs across sources are one frame member", func(t *testing.T) {
		repo := &RepoState{}
		for _, sha := range []string{"sha-a", "sha-b", "sha-a", "sha-b"} {
			repo.head(sha)
		}
		if len(repo.Heads) != 2 {
			t.Fatalf("frame %v", repo.Heads)
		}
	})
	t.Run("an empty frame is a labelled model without division", func(t *testing.T) {
		c, _ := frame(0, 0)
		if c.copies.Weight != nil || !strings.Contains(c.copies.Model, "empty frame") || total(c, "check_run.created") != 0 {
			t.Fatalf("%+v", c.copies)
		}
	})
	t.Run("heads with none sampled are unknown, not zero", func(t *testing.T) {
		c, _ := frame(5, 0)
		if c.copies.Weight != nil || !strings.Contains(c.copies.Model, "unknown") {
			t.Fatalf("%+v", c.copies)
		}
	})
	t.Run("known history loss stays a cause beside another sample", func(t *testing.T) {
		c, _ := frame(3, 2, ReadFailure{Purpose: "history", Seq: 9, Status: 422, Cause: "No commit found"}, ReadFailure{Purpose: "check-suites", Seq: 10, Status: 422, Cause: "commit no longer available"})
		if c.copies.KnownLosses != 2 || c.copies.Weight == nil {
			t.Fatalf("%+v", c.copies)
		}
	})
	t.Run("a repository without Actions runs, end to end", func(t *testing.T) {
		_, s := synthInventory(t)
		repo := repoOf(t, s, "owner-a/repo-0003")
		if repo.Runs != 0 || repo.Copies == nil || repo.Copies.Frame != 1 || repo.Copies.Sampled != 1 || repo.Axes["check_run.created"].Components[otherApps].Total != 1 {
			t.Fatalf("%+v", repo)
		}
	})
}

func TestTheCopyModelGivesOneCopyPerDelivery(t *testing.T) {
	t.Parallel()
	_, s := synthInventory(t)
	repo := repoOf(t, s, "owner-a/repo-0001")
	if repo.Axes["check_run.created"].Components[actionsJobs].Total != repo.Axes["workflow_job.queued"].Total || repo.Axes["check_run.completed"].Components[actionsJobs].Total != repo.Axes["workflow_job.completed"].Total {
		t.Fatal("an Actions job's check run is not one created and one completed copy")
	}
	if other := repo.Axes["check_run.created"].Components[otherApps]; other.Total != 2 || other.CountMark != Model {
		t.Fatalf("both superseded other-App runs count: %+v", other)
	}
	w := ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)}
	r := newRepoEvidence("owner-a/repo-0003")
	done := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	r.checks[1] = checkEvidence{app: "app-other", completed: done}
	r.checks[2] = checkEvidence{app: "app-other", started: done}
	r.checks[3] = checkEvidence{app: "app-other"}
	c := newRepoCounts()
	r.finishChecks(w, &RepoState{Heads: []string{"sha"}, Sample: []HeadState{{SHA: "sha", Done: true}}}, c, map[string]bool{})
	created, completed := c.parts[countKey{"check_run.created", otherApps}], c.parts[countKey{"check_run.completed", otherApps}]
	if created.total() != 2 || completed.total() != 1 {
		t.Fatalf("created %g (one by the completed_at model), completed %g (none without completed_at)", created.total(), completed.total())
	}
	if len(c.runCauses) != 1 || c.runCauses[0].Code != "check-time-unplaced" {
		t.Fatalf("missing timing became zero silently: %+v", c.runCauses)
	}
}

func TestWorkflowRunRequestedComesOnlyFromTheFirstAttempt(t *testing.T) {
	t.Parallel()
	r, s := synthInventory(t)
	repo := repoOf(t, s, "owner-a/repo-0001")
	if got := repo.Axes["workflow_run.requested"]; got.Total != 2 {
		t.Fatalf("requested %g: runs 101 and 104 were created in the window, 102 and 103 were not", got.Total)
	}
	in := repo.Axes["workflow_run.in_progress"]
	completed := repo.Axes["workflow_run.completed"]
	// Run 101's two attempts started in two hours; run 103's first attempt is before the window;
	// run 104 has not completed.
	if in.Total != 4 || completed.Total != 4 || in.Daily[1] != 2 || completed.Daily[6] != 0 {
		t.Fatalf("in_progress %+v completed %+v", in, completed)
	}
	state := r.state()
	if state.RequestCounts["run-attempt"] != 2 || state.Pace.OwnCalls < state.RequestCounts["run-attempt"] {
		t.Fatalf("attempt records not charged: %+v", state.RequestCounts)
	}
	census := Census{Calls: map[string]int{}}
	if err := refreshCensus(r.dir, synthInstallation, &census); err != nil || census.MeasuredCalls["collection:run-attempt"] != 2 {
		t.Fatalf("census %+v %v", census.MeasuredCalls, err)
	}
}
