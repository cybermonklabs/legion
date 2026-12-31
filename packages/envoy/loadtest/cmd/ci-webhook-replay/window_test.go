package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The merge window's seeds hold an open pull request for each head that the replay of the rates file
// sends in a repository of its check runs. A repository that gets only jobs is not in the window: the
// record does not know a head by its jobs alone, so it would never have a view there.
func TestTheWindowsSeedsCoverEachHeadThatTheReplaySends(t *testing.T) {
	t.Parallel()
	envoy := filepath.Join("..", "..", "..")
	raw, err := os.ReadFile(filepath.Join(envoy, "loadtest", "cievents", "rates-e1-intake.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rates ratesFile
	if err := json.Unmarshal(raw, &rates); err != nil {
		t.Fatal(err)
	}
	var bodies []delivery
	for p := range rates.Phases {
		for c := range rates.Phases[p].Classes {
			class := &rates.Phases[p].Classes[c]
			class.Dir = filepath.Join(envoy, class.Dir)
			if !variedEvents[class.Event] {
				continue
			}
			read, err := readClass(*class)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range read {
				if class.Weights[d.Action] > 0 {
					bodies = append(bodies, d)
				}
			}
		}
	}
	seeded, err := windowSeeds(rates)
	if err != nil {
		t.Fatal(err)
	}
	pulls := map[string]bool{}
	for _, line := range seeded.pulls {
		fields := strings.Split(line, "\t")
		pulls[fields[0]+" "+fields[2]] = true
	}
	sent, err := headsSent(rates)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range sent {
		for _, checkRuns := range []int64{0, run.heads * rates.HeadsEvery} {
			h := headsFrom(rates.HeadsEvery, run.first)
			h.checkRuns.Add(checkRuns)
			for _, d := range bodies {
				varied, err := h.vary(d)
				if err != nil {
					t.Fatal(err)
				}
				repo, head := strings.ToLower(jsonField(t, varied.Body, "repository", "full_name")), jsonField(t, varied.Body, d.Event, "head_sha")
				if d.Event != "check_run" && !slices.Contains(seeded.repositories, repo) {
					continue
				}
				if !pulls[repo+" "+head] {
					t.Errorf("after %d check runs of %s a %s is sent at %s of %s, which has no open pull request among the %d seeded", checkRuns, run.phase, d.Event, head, repo, len(pulls))
				}
			}
		}
	}
	want := []string{"minute\t0\t1\t1", "control\t1\t1\t1", "1x\t2\t91\t91", "10x\t93\t5412\t5412", "1x-after\t5505\t181\t181", "offline\t5686\t1083\t1083", "live\t6769\t1083\t1083"}
	if !slices.Equal(seeded.heads, want) {
		t.Errorf("the runs send the heads %q, want %q", seeded.heads, want)
	}
	if len(seeded.repositories) == 0 || len(seeded.checks) == 0 {
		t.Errorf("the seeds name repositories %v and checks %v, want both", seeded.repositories, seeded.checks)
	}
}

// Each phase sends heads and objects of its own. One that sent those of an earlier phase again would
// change nothing in the record, and so ask for no view.
func TestNoPhaseSendsAnObjectOfAnEarlierOne(t *testing.T) {
	t.Parallel()
	classes := []rateClass{{Event: "check_run", Rate: 3}, {Event: "workflow_job", Rate: 5}, {Event: "check_suite", Rate: 1}}
	rates := ratesFile{HeadsEvery: 4, Phases: []phase{{Name: "1x", Duration: "4s", Classes: classes}, {Name: "10x", Duration: "9s", Classes: classes}}}
	sent, err := headsSent(rates)
	if err != nil {
		t.Fatal(err)
	}
	from := map[string]string{}
	for _, run := range sent {
		if run.phase != "1x" && run.phase != "10x" {
			continue
		}
		seconds, err := time.ParseDuration(rates.Phases[slices.IndexFunc(rates.Phases, func(p phase) bool { return p.Name == run.phase })].Duration)
		if err != nil {
			t.Fatal(err)
		}
		h, heads := headsFrom(rates.HeadsEvery, run.first), map[string]bool{}
		for range int(seconds.Seconds()) {
			for _, class := range classes {
				for range int(class.Rate) {
					d, err := h.vary(delivery{Event: class.Event, Body: []byte(`{"` + class.Event + `":{"id":1,"head_sha":"old"}}`)})
					if err != nil {
						t.Fatal(err)
					}
					object := class.Event + " " + jsonField(t, d.Body, class.Event, "id")
					if earlier, held := from[object]; held && earlier != run.phase {
						t.Fatalf("the phase %s sends %s, which the phase %s sent before", run.phase, object, earlier)
					}
					from[object] = run.phase
					if class.Event == "check_run" {
						heads[jsonField(t, d.Body, class.Event, "head_sha")] = true
					}
				}
			}
		}
		if int64(len(heads)) != run.heads {
			t.Errorf("the check runs of %s are of %d heads, want the %d that are counted for it", run.phase, len(heads), run.heads)
		}
	}
}
