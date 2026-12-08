package cijobs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func copyDir(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(to, e.Name()), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return to
}

// editJSON rewrites a JSON file of the copy through its generic form.
func editJSON(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	edit(doc)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func editState(t *testing.T, dir string, edit func(*State)) {
	t.Helper()
	path := filepath.Join(dir, StateName(synthInstallation))
	s, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	edit(&s)
	writeTestJSON(t, path, s)
}

// rewritePart replaces a part's answers and records its new size and hash in the state, as a
// consistent but altered copy would.
func rewritePart(t *testing.T, dir string, edit func([]Answer) []Answer) {
	t.Helper()
	editState(t, dir, func(s *State) {
		for i := range s.Parts {
			path := filepath.Join(dir, s.Parts[i].Name)
			answers := edit(partAnswers(t, path))
			var out []byte
			for _, a := range answers {
				b, err := compressedAnswer(a)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, b...)
			}
			out = append(out, partEnd...)
			if err := os.WriteFile(path, out, 0600); err != nil {
				t.Fatal(err)
			}
			size, sum, err := partDigest(path)
			if err != nil {
				t.Fatal(err)
			}
			s.Parts[i].Size, s.Parts[i].SHA256 = size, sum
		}
	})
}

func repositoryEntry(doc map[string]any, id string) map[string]any {
	for _, r := range doc["repositories"].([]any) {
		if r.(map[string]any)["id"] == id {
			return r.(map[string]any)
		}
	}
	return nil
}

func verifyOptions(dir string) VerifyOptions {
	return VerifyOptions{Inventory: filepath.Join(dir, InventoryFile), Private: filepath.Join(dir, PrivateInventoryFile), Dir: dir, Sweep: filepath.Join(dir, "sweep-readings.json"), ProducerProof: filepath.Join(dir, "producer-proof.json")}
}

func summarized(t *testing.T, world []synthRepo) (*engineRig, *Summary) {
	t.Helper()
	r := newSynthRig(t, world)
	r.synthPopulation()
	r.finish()
	if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: synthInstallation, Flush: true}); err != nil {
		t.Fatal(err)
	}
	writeSynthSweep(t, r.dir, "sweep-readings.json", ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)})
	writeTestJSON(t, filepath.Join(r.dir, "producer-proof.json"), ProducerProof{ProducerCheck: "il-v-producer", MergeCommit: strings.Repeat("a", 40), PassHead: strings.Repeat("a", 40), ImageRef: "registry.example.invalid/daemon@sha256:" + strings.Repeat("b", 64), ImageSource: "https://github.com/cybermonklabs/legion", ImageRevision: strings.Repeat("c", 40), CompareStatus: "ahead", ReadAt: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)})
	o := synthOptions(r.dir)
	o.Out = r.dir
	s, err := Summarize(o)
	if err != nil {
		t.Fatal(err)
	}
	return r, s
}

func findings(t *testing.T, o VerifyOptions) []Finding {
	t.Helper()
	f, err := Verify(o)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func named(f []Finding, code, text string) bool {
	for _, x := range f {
		if (code == "" || x.Code == code) && strings.Contains(x.Detail, text) {
			return true
		}
	}
	return false
}

func TestTheVerifierFailsEachNegativeControl(t *testing.T) {
	t.Parallel()
	r, s := summarized(t, synthWorld())
	if f := findings(t, verifyOptions(r.dir)); len(f) != 0 || s.Inventory.Status != StatusComplete {
		t.Fatalf("the clean synthetic inventory fails: %+v %+v", f, s.Inventory.Causes)
	}
	id := func(name string) string { return s.ids.id("repository", name) }
	setAxis := func(repo map[string]any, axis string, total float64, component string) {
		a := repo["axes"].(map[string]any)[axis].(map[string]any)
		delta := total - a["total"].(float64)
		a["total"] = total
		c := a["components"].(map[string]any)[component].(map[string]any)
		c["total"] = c["total"].(float64) + delta
	}
	rows := []struct {
		row, code, text string
		edit            func(t *testing.T, dir string, o *VerifyOptions)
	}{
		{"1 a repository removed from one installation", "population-repositories", "is missing from the population", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				var kept []any
				for _, r := range d["repositories"].([]any) {
					if r.(map[string]any)["id"] != id("owner-a/repo-0003") {
						kept = append(kept, r)
					}
				}
				d["repositories"] = kept
			})
			editJSON(t, filepath.Join(dir, "population.json"), func(d map[string]any) {
				i := d["installations"].([]any)[0].(map[string]any)
				var kept []any
				for _, r := range i["repositories"].([]any) {
					if r.(map[string]any)["name"] != "owner-a/repo-0003" {
						kept = append(kept, r)
					}
				}
				i["repositories"] = kept
			})
		}},
		{"2 a discovery range left at 1,200 runs", "range", "holds 1200 runs, above 1,000, unsplit", func(t *testing.T, dir string, _ *VerifyOptions) {
			editState(t, dir, func(s *State) { s.Repositories[0].Ranges[0].Total = 1200 })
		}},
		{"3 the second attempt of one run dropped", "complete-mark", "omitted attempt", func(t *testing.T, dir string, _ *VerifyOptions) {
			rewritePart(t, dir, func(answers []Answer) []Answer {
				for i, a := range answers {
					if a.Purpose == "jobs" && a.RunID == 101 {
						var body map[string]any
						_ = json.Unmarshal(a.Body, &body)
						var kept []any
						for _, j := range body["jobs"].([]any) {
							if j.(map[string]any)["run_attempt"].(float64) == 1 {
								kept = append(kept, j)
							}
						}
						body["jobs"], body["total_count"] = kept, len(kept)
						answers[i].Body, _ = json.Marshal(body)
					}
				}
				return answers
			})
		}},
		{"4 discovery from the window's start", "complete-mark", "created 2026-11-30T23:00:00Z before the state's discovery start 2026-12-01T00:00:00Z, has deliveries inside the window", func(t *testing.T, dir string, _ *VerifyOptions) {
			editState(t, dir, func(s *State) { s.DiscoveryStart = s.WindowStart })
		}},
		{"5 discovery from 30 days before the window", "complete-mark", "created 2026-10-20T01:00:00Z before the state's discovery start", func(t *testing.T, dir string, _ *VerifyOptions) {
			editState(t, dir, func(s *State) { s.DiscoveryStart = s.WindowStart.AddDate(0, 0, -30) })
		}},
		{"6 a crossing job counted by its created_at alone", "count", "an action counted outside its own timestamp", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				setAxis(repositoryEntry(d, id("owner-a/repo-0001")), "workflow_job.completed", 5, jobRecords)
			})
		}},
		{"7 one repository's count halved", "reread", "past 5%", func(t *testing.T, dir string, o *VerifyOptions) {
			day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
			writeTestJSON(t, filepath.Join(dir, "reread.json"), RereadResult{Schema: "ci-reread-v1", Day: day, Counts: []RereadCounts{{Repository: id("owner-a/repo-0001"), Axes: map[string]float64{"workflow_job.queued": 4}}}})
			o.Rereads = []string{filepath.Join(dir, "reread.json")}
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				a := repositoryEntry(d, id("owner-a/repo-0001"))["axes"].(map[string]any)["workflow_job.queued"].(map[string]any)
				a["total"] = a["total"].(float64) / 2
				a["daily"].([]any)[1] = a["daily"].([]any)[1].(float64) / 2
			})
		}},
		{"8 waiting counted from environment use alone", "count", "environment use alone", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				setAxis(repositoryEntry(d, id("owner-a/repo-0003")), "workflow_job.waiting", 1, waitingUnjoined)
			})
		}},
		{"9 the state left unfinished", "unfinished", "has not finished the window", func(t *testing.T, dir string, _ *VerifyOptions) {
			editState(t, dir, func(s *State) { s.Done = false })
		}},
		{"10 the excluded repository listed as read", "excluded-read", "owner-a/repo-excluded", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				r := repositoryEntry(d, id("owner-a/repo-excluded"))
				r["excluded"], r["read"] = false, "read"
			})
		}},
		{"12 waiting for a joined job with no matching approval entry", "count", "no matching approval entry", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				setAxis(repositoryEntry(d, id("owner-a/repo-0002")), "workflow_job.waiting", 2, waitingJoined)
			})
		}},
		{"13 legacy rate lines named as the population source", "population-source", "not a deployed github_installation_list line", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, "population.json"), func(d map[string]any) {
				d["snapshot"], d["proof"], d["complete"], d["source"] = nil, ProvisionalProof, false, "legacy github_rate_reading evidence"
				d["evidence"] = []any{map[string]any{"msg": "github_rate_reading", "app_id": "0000000001", "installation_id": synthInstallation, "owner": "owner-a"}}
			})
		}},
		{"14 an installation removed from the source snapshot", "installation-set", "the source snapshot lists installations []", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, "population.json"), func(d map[string]any) {
				d["snapshot"] = json.RawMessage(synthSnapshot())
			})
		}},
		{"15 waiting from an unjoined approval entry marked as read from a record", "mark", "approval entries without a joined job is marked count MEASURED", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				for _, c := range d["axes"].(map[string]any)["workflow_job.waiting"].(map[string]any)["components"].([]any) {
					if c.(map[string]any)["name"] == waitingUnjoined {
						c.(map[string]any)["count_mark"] = Measured
					}
				}
			})
		}},
		{"16 a refused repository's refusal omitted", "refusal", "omits the deployments refusal of answer", func(t *testing.T, dir string, _ *VerifyOptions) {
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) {
				repositoryEntry(d, id("owner-a/repo-0002"))["deployment_refusals"] = []any{}
			})
		}},
	}
	for _, row := range rows {
		t.Run(row.row, func(t *testing.T) {
			dir := copyDir(t, r.dir)
			o := verifyOptions(dir)
			row.edit(t, dir, &o)
			f := findings(t, o)
			if !named(f, row.code, row.text) {
				t.Fatalf("no %s finding naming %q in:\n%s", row.code, row.text, describeFindings(f))
			}
		})
	}
	t.Run("11 complete beside a run not found, a failed read or an unreadable repository", func(t *testing.T) {
		for _, variant := range []struct{ name, code string }{{"run not found", "run-not-found"}, {"failed read", "run-failed-read"}, {"unreadable", "repository-unreadable"}} {
			world := synthWorld()
			switch variant.code {
			case "run-not-found":
				world[1].jobsGone, world[1].runGone = map[int64]bool{201: true}, map[int64]bool{201: true}
			case "run-failed-read":
				world[1].jobsGone = map[int64]bool{201: true}
			default:
				world[2].unreadable = true
			}
			r, s := summarized(t, world)
			if s.Inventory.Status != StatusIncomplete {
				t.Fatalf("%s: the evidence's cause is lost", variant.name)
			}
			editJSON(t, filepath.Join(r.dir, InventoryFile), func(d map[string]any) {
				d["status"], d["supports_enablement"], d["causes"], d["statement"] = StatusComplete, true, []any{}, "complete"
			})
			f := findings(t, verifyOptions(r.dir))
			if !named(f, "complete-mark", "beside the cause "+variant.code) {
				t.Fatalf("%s: %s", variant.name, describeFindings(f))
			}
		}
	})
}

func TestTheVerifierHoldsTheFailedSweepModelToTheSweepsCap(t *testing.T) {
	t.Parallel()
	r, _ := summarized(t, synthWorld())
	for _, row := range []struct {
		name, text string
		edit       func(sweep map[string]any)
	}{
		{"each failed sweep counted as the busiest summary", "the failed sweeps' requests are 6, not 1 failed sweeps × the sweep's cap of 300", func(s map[string]any) {
			s["failed_requests"].(map[string]any)["value"], s["redelivery_requests"].(map[string]any)["value"] = 6, 23
		}},
		{"another cap", "the inventory's sweep cap is 6, not the production sweep's 300", func(s map[string]any) { s["sweep_request_cap"] = 6 }},
		{"an axis that is not the summary upper end plus the model", "the redelivery-request axis 400 is not the summary upper end 17 plus the failed-sweep model 300", func(s map[string]any) {
			s["redelivery_requests"].(map[string]any)["value"] = 400
		}},
		{"failed sweeps' requests left unknown", "the failed sweeps' requests are unknown beside 6 sweep lines", func(s map[string]any) {
			s["failed_requests"].(map[string]any)["value"] = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copyDir(t, r.dir)
			editJSON(t, filepath.Join(dir, InventoryFile), func(d map[string]any) { row.edit(d["sweep"].(map[string]any)) })
			if f := findings(t, verifyOptions(dir)); !named(f, "sweep-model", row.text) {
				t.Fatalf("no sweep-model finding naming %q in:\n%s", row.text, describeFindings(f))
			}
		})
	}
}

func describeFindings(f []Finding) string {
	var b strings.Builder
	for _, x := range f {
		b.WriteString(x.Code + ": " + x.Detail + "\n")
	}
	return b.String()
}

func TestTheVerifierReadsEveryInstallationsState(t *testing.T) {
	t.Parallel()
	world := synthWorld()
	second := []synthRepo{{name: "owner-b/repo-0101", heads: []string{"sha-b"}}}
	both := append(append([]synthRepo{}, world...), second...)
	r := newSynthRig(t, world)
	if _, err := r.engine.Population(t.Context(), r.dir, synthInstallation, synthSnapshot(synthInstallation, "owner-a", "0000000043", "owner-b"), "0000000001", []string{"owner-a/repo-excluded"}); err != nil {
		t.Fatal(err)
	}
	r.reply = func(call string) Answer { return synthReply(second, call) }
	if _, err := r.engine.Population(t.Context(), r.dir, "0000000043", synthSnapshot(synthInstallation, "owner-a", "0000000043", "owner-b"), "0000000001", nil); err != nil {
		t.Fatal(err)
	}
	r.reply = func(call string) Answer { return synthReply(both, call) }
	for _, installation := range []string{synthInstallation, "0000000043"} {
		r.options.Installation = installation
		r.finish()
		if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: installation, Flush: true}); err != nil {
			t.Fatal(err)
		}
	}
	writeSynthSweep(t, r.dir, "sweep-readings.json", ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)})
	o := synthOptions(r.dir)
	o.ProducerProof, o.Out = "", r.dir
	s, err := Summarize(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Inventory.Population.Installations) != 2 || len(s.Inventory.Evidence.States) != 2 {
		t.Fatalf("installations %+v", s.Inventory.Population.Installations)
	}
	v := verifyOptions(r.dir)
	v.ProducerProof = ""
	if f := findings(t, v); len(f) != 0 {
		t.Fatalf("clean two-installation inventory: %s", describeFindings(f))
	}
	t.Run("the second installation's state is read", func(t *testing.T) {
		dir := copyDir(t, r.dir)
		path := filepath.Join(dir, StateName("0000000043"))
		state, err := LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		state.Done = false
		writeTestJSON(t, path, state)
		o := verifyOptions(dir)
		o.ProducerProof = ""
		if f := findings(t, o); !named(f, "unfinished", "installation 0000000043") {
			t.Fatal(describeFindings(f))
		}
	})
	t.Run("a missing installation file", func(t *testing.T) {
		dir := copyDir(t, r.dir)
		if err := os.Remove(filepath.Join(dir, StateName("0000000043"))); err != nil {
			t.Fatal(err)
		}
		o := verifyOptions(dir)
		o.ProducerProof = ""
		if f := findings(t, o); !named(f, "state-missing", "0000000043") || !named(f, "cause-missing", "no collection state") {
			t.Fatal(describeFindings(f))
		}
	})
}

func TestTheVerifierComparesThePopulationWithTheInstallationLists(t *testing.T) {
	t.Parallel()
	r, _ := summarized(t, synthWorld())
	for _, row := range []struct {
		name, code, text string
		edit             func(d map[string]any)
	}{
		{"a listed repository dropped from population.json", "population-repositories", "owner-a/repo-0002 is missing from the population", func(d map[string]any) {
			i := d["installations"].([]any)[0].(map[string]any)
			i["repositories"] = i["repositories"].([]any)[:1]
		}},
		{"a repository no list holds added to population.json", "population-repositories", "population.json lists owner-a/repo-9999", func(d map[string]any) {
			i := d["installations"].([]any)[0].(map[string]any)
			i["repositories"] = append(i["repositories"].([]any), map[string]any{"name": "owner-a/repo-9999"})
		}},
		{"an installation the source snapshot does not hold added", "installation-set", "the source snapshot lists installations [0000000042] and the population [0000000042 0000000099]", func(d map[string]any) {
			d["installations"] = append(d["installations"].([]any), map[string]any{"id": "0000000099", "owner": "owner-z", "listed": true, "page": 1, "repositories": []any{}})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copyDir(t, r.dir)
			editJSON(t, filepath.Join(dir, "population.json"), row.edit)
			f := findings(t, verifyOptions(dir))
			if !named(f, row.code, row.text) {
				t.Fatal(describeFindings(f))
			}
		})
	}
}
