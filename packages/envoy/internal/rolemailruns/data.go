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

// Script is what happens from outside, in order, and the calls at which the faults go in.
type Script struct {
	Name  string   `json:"name"`
	Steps []Step   `json:"steps"`
	Hit   []string `json:"hit"`
}

// Step is one act from outside, At seconds after the script began.
type Step struct {
	At       seconds  `json:"at"`
	Do       string   `json:"do"`
	Role     string   `json:"role"`
	Messages []string `json:"messages"`
	Every    seconds  `json:"every"`
	For      seconds  `json:"for"`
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

// Run is one run of the list.
type Run struct {
	Script Script
	Faults []At
}

func (r Run) String() string {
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
			call := run.Script.Hit[pick(2*j+1, len(run.Script.Hit))]
			faults := r.faultsAt(call)
			run.Faults = append(run.Faults, At{call, faults[pick(2*j+2, len(faults))]})
		}
		out = append(out, run)
	}
	return out
}
