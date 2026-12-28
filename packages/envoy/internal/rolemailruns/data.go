// Package rolemailruns plays the fault runs that both client libraries share for role mail
// (packages/contracts/fixtures/envoy-native/role-mail-runs.json) on one library, and judges each run
// from outside: what the host is called with, what goes out, and what is left in the mailbox.
package rolemailruns

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

type seconds float64

func (s seconds) d() time.Duration { return time.Duration(float64(s) * float64(time.Second)) }

// Runs is the shared file.
type Runs struct {
	World struct {
		Roles map[string]struct {
			Project string `json:"project"`
			Role    string `json:"role"`
		} `json:"roles"`
		AnswerAfter    seconds            `json:"answer_after"`
		Slow           map[string]seconds `json:"slow"`
		ArrivesAfter   map[string]seconds `json:"arrives_after"`
		TakenInAfter   map[string]seconds `json:"taken_in_after"`
		PageLooksAt    int                `json:"page_looks_at"`
		PushAgainEvery seconds            `json:"push_again_every"`
		LiveFor        seconds            `json:"live_for"`
		RestartAfter   seconds            `json:"restart_after"`
		ReconnectAfter seconds            `json:"reconnect_after"`
	} `json:"world"`
	Scripts []Script `json:"scripts"`
	Faults  []Fault  `json:"faults"`
	Mixed   struct {
		Runs   int `json:"runs"`
		Faults int `json:"faults"`
	} `json:"mixed"`
	QuietFor seconds `json:"quiet_for"`
}

// Script is what happens from outside, in order, the calls at which the faults go in, and, where the
// file says it, what the host answers for each role in the run without a fault.
type Script struct {
	Name  string            `json:"name"`
	Steps []Step            `json:"steps"`
	Hit   []string          `json:"hit"`
	Host  map[string]string `json:"host"`
}

// Step is one act from outside, At seconds after the script began.
type Step struct {
	At       seconds  `json:"at"`
	Do       string   `json:"do"`
	Role     string   `json:"role"`
	Messages []string `json:"messages"`
	Count    int      `json:"count"`
	Every    seconds  `json:"every"`
	For      seconds  `json:"for"`
	Within   seconds  `json:"within"`
	Rights   string   `json:"rights"`
	ByForce  bool     `json:"by_force"`
}

// Fault is one thing that goes wrong at one call.
type Fault struct {
	Name  string   `json:"name"`
	On    []string `json:"on"`
	After seconds  `json:"after"`
	Times int      `json:"times"`
}

// At is a fault at a call of a script.
type At struct {
	Call  string
	Fault Fault
}

func (a At) String() string { return a.Call + ", " + a.Fault.Name }

// Run is one run of the list. Stuck names the calls that get no answer for the whole run, such as
// "claim a", or is empty.
type Run struct {
	Script Script
	Faults []At
	Stuck  string
}

func (r Run) String() string {
	if r.Stuck != "" {
		return r.Script.Name + "/" + r.Stuck + ", never answered"
	}
	if len(r.Faults) == 0 {
		return r.Script.Name + "/as it stands"
	}
	at := make([]string, len(r.Faults))
	for i, f := range r.Faults {
		at[i] = f.String()
	}
	return r.Script.Name + "/" + strings.Join(at, " + ")
}

// Read reads the shared file, and refuses a name in it that means nothing.
func Read(raw []byte) (Runs, error) {
	var runs Runs
	if err := json.Unmarshal(raw, &runs); err != nil {
		return runs, err
	}
	for _, s := range runs.Scripts {
		if len(s.Hit) < runs.Mixed.Faults {
			return runs, fmt.Errorf("script %q hits %d calls, and a mixed run needs %d", s.Name, len(s.Hit), runs.Mixed.Faults)
		}
		for _, call := range s.Hit {
			if len(runs.faultsAt(call)) == 0 {
				return runs, fmt.Errorf("script %q hits %q, which no fault is for", s.Name, call)
			}
		}
	}
	return runs, nil
}

func (r Runs) faultsAt(call string) []Fault {
	kind, _, _ := strings.Cut(call, " ")
	var out []Fault
	for _, f := range r.Faults {
		if slices.Contains(f.On, kind) {
			out = append(out, f)
		}
	}
	return out
}

// Single is each script as it stands, and once for each of its calls and each fault there.
func (r Runs) Single() []Run {
	var out []Run
	for _, s := range r.Scripts {
		out = append(out, Run{Script: s})
		for _, call := range s.Hit {
			for _, f := range r.faultsAt(call) {
				out = append(out, Run{Script: s, Faults: []At{{call, f}}})
			}
		}
	}
	return out
}

// StuckRuns is each script once for each kind of call and role in its Hit, with no answer to any of
// these calls. A push is left out, since it has no answer.
func (r Runs) StuckRuns() []Run {
	var out []Run
	for _, s := range r.Scripts {
		seen := map[string]bool{"end": true}
		for _, call := range s.Hit {
			kind := call[:strings.LastIndex(call, " ")]
			if !seen[kind] && !strings.HasPrefix(kind, "push") {
				seen[kind] = true
				out = append(out, Run{Script: s, Stuck: kind})
			}
		}
	}
	return out
}

// MixedRuns is the fixed list of runs with several faults. Both libraries pick by the same rule, so
// run i is one run in both.
func (r Runs) MixedRuns() []Run {
	var out []Run
	for i := range r.Mixed.Runs {
		pick := func(k, n int) int {
			sum := sha256.Sum256(fmt.Appendf(nil, "%d.%d", i, k))
			return int(binary.BigEndian.Uint32(sum[:]) % uint32(n))
		}
		run := Run{Script: r.Scripts[pick(0, len(r.Scripts))]}
		for j := range r.Mixed.Faults {
			left := slices.DeleteFunc(slices.Clone(run.Script.Hit), func(call string) bool {
				return slices.ContainsFunc(run.Faults, func(a At) bool { return a.Call == call })
			})
			call := left[pick(2*j+1, len(left))]
			faults := r.faultsAt(call)
			run.Faults = append(run.Faults, At{call, faults[pick(2*j+2, len(faults))]})
		}
		out = append(out, run)
	}
	return out
}
