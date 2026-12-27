package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func observationInputFixture(t *testing.T) (string, recallObserveCommand) {
	t.Helper()
	root := t.TempDir()
	r := observationTestRequest(t)
	r.Instance.Name = "scratch-host-abcdef"
	r.Repo = filepath.Join(root, "repo")
	r.Command = filepath.Join(root, "source", "meaning-recall-check.sh")
	r.BuildLock = filepath.Join(root, "build.lock")
	r.ClusterSh = "/absolute/cluster.sh"
	r.Loadgen = "/absolute/loadgen"
	r.Values = map[string]string{}
	for _, name := range campaignCheckNames() {
		r.Values[name] = "1"
	}
	for _, name := range campaignPreparedFiles {
		path := filepath.Join(root, "source", name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("synthetic source "+name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if name != "meaning-recall-check.sh" {
			r.Inputs = append(r.Inputs, path)
		}
	}
	content, files, err := preparedRecallFiles(r.Command, r.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	r.ContentVersion, r.FileVersion = content, recallVersionHash(files)
	input := recallObserveCommand{Schema: "recall-observe-command-v1", recallObserveRequest: r, InstanceFile: filepath.Join(root, "instance.json"), CopyFile: filepath.Join(root, "copy.json"), PrepareFile: filepath.Join(root, "prepare.json"), RunFile: filepath.Join(root, "run.json"), VerbsFile: filepath.Join(root, "verbs.json"), DeriveFile: filepath.Join(root, "derive.json"), Table: filepath.Join(root, "table.json")}
	write := func(path string, value any) {
		t.Helper()
		if err := writeRecallDispositionJSON(path, value); err != nil {
			t.Fatal(err)
		}
	}
	write(input.InstanceFile, r.Instance)
	ready := time.Now().Add(-time.Hour)
	write(input.CopyFile, copyRecord{Schema: copySchema, Multiple: 10, ReadyAt: &ready, Clone: copyClone{Instance: "scratch-prepared"}})
	write(input.PrepareFile, map[string]any{"instance": map[string]string{"name": "scratch-prepared"}, "mark": map[string]string{"instance": "scratch-prepared"}, "frozen_at": r.FrozenAt, "guard_before": "passed", "guard_after": "passed"})
	write(input.DeriveFile, map[string]any{"prepared": "scratch-prepared", "instance": map[string]string{"name": "scratch-derived"}})
	write(input.RunFile, map[string]string{"copy": "scratch-derived"})
	write(input.VerbsFile, []any{map[string]any{"verb": "clone", "args": []string{"scratch-derived", "host", r.ApprovedUntil.Format(time.RFC3339)}, "exit": 0}})
	input.ApprovedUntil = input.ApprovedUntil.Truncate(time.Second)
	shape := map[string]any{"name": "n4-48", "case": "alone", "layout": "A", "copy": "derived", "tier": r.Instance.Tier, "edition": "ENTERPRISE", "disk_type": "HYPERDISK_BALANCED", "storage_gb": 6426, "iops": 70000, "throughput_mibps": 1200, "scope": "graphs", "dispatch_env": map[string]string{tableVectorArmsEnv: "on"}, "restarts": []string{"restart"}, "derive": map[string]any{"tier": r.Instance.Tier, "disk_type": "HYPERDISK_BALANCED", "iops": 70000, "throughput_mibps": 1200}, "read_limit_iops": 70000, "read_limit_mibps": 1200, "write_limit_iops": 70000, "write_limit_mibps": 1200, "disk_limits_source": "https://example.invalid/disk"}
	write(input.Table, map[string]any{"shapes": []any{shape}, "ladders": map[string][]string{"alone": {}}, "fleet": map[string]any{"name": "fixture", "args": []string{"--dispatch-memory", "8Gi"}, "places": 1, "larger": map[string]any{"name": "fixture-large", "args": []string{"--dispatch-memory", "16Gi"}, "places": 1}}})
	path := filepath.Join(root, "request.json")
	write(path, input)
	return path, input
}

func TestRecallObserveActualRecordInputs(t *testing.T) {
	path, input := observationInputFixture(t)
	request, err := prepareRecallObserveRequest(path, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if request.FrozenAt != input.FrozenAt || request.Instance.Name != "scratch-host-abcdef" || len(request.InputSHA256) < 5 {
		t.Fatal("saved actual identities or freeze lost")
	}
	for _, scenario := range []string{"multiple", "tier", "disk", "freeze", "clone", "lifetime"} {
		t.Run(scenario, func(t *testing.T) {
			path, input := observationInputFixture(t)
			var file string
			var mutate func(map[string]any)
			switch scenario {
			case "multiple":
				file = input.CopyFile
				mutate = func(v map[string]any) { v["multiple"] = 1 }
			case "tier":
				file = input.InstanceFile
				mutate = func(v map[string]any) { v["tier"] = "db-perf-optimized-N-32" }
			case "disk":
				file = input.InstanceFile
				mutate = func(v map[string]any) { v["dataDiskProvisionedIops"] = 69999 }
			case "freeze":
				file = input.PrepareFile
				mutate = func(v map[string]any) { delete(v, "frozen_at") }
			case "clone":
				file = input.RunFile
				mutate = func(v map[string]any) { v["copy"] = "another-instance" }
			case "lifetime":
				input.ApprovedUntil = input.ApprovedUntil.Add(time.Hour)
				if err := writeRecallDispositionJSON(path, input); err != nil {
					t.Fatal(err)
				}
			}
			if file != "" {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				var value map[string]any
				if err := json.Unmarshal(data, &value); err != nil {
					t.Fatal(err)
				}
				mutate(value)
				if err := writeRecallDispositionJSON(file, value); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := prepareRecallObserveRequest(path, time.Now()); err == nil {
				t.Fatal("invalid actual record accepted")
			}
		})
	}
}

func TestRecallObserveCommandCustodyAndWrongInput(t *testing.T) {
	path, _ := observationInputFixture(t)
	state := filepath.Join(t.TempDir(), "state")
	err := runRecallObserve([]string{"-state", state, "-request", path})
	if !errors.Is(err, errRecallCustody) {
		t.Fatalf("valid command did not retain custody refusal: %v", err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("refused command created state")
	}
	if err := runRecallObserve([]string{"-state", state, "-request", path, "extra"}); err == nil {
		t.Fatal("wrong input accepted")
	}
}
