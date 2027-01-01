// Package rolemailruns plays the fault runs that both client libraries share for role mail
// (packages/contracts/fixtures/envoy-native/role-mail-runs.json) on one library, and judges each run
// from outside: what the host is called with, what goes out, and what is left in the mailbox.
package rolemailruns

import (
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
		Refusal        string             `json:"refusal"`
	} `json:"world"`
	Scripts []Script `json:"scripts"`
	Faults  []Fault  `json:"faults"`
	Mixed   struct {
		Runs   int `json:"runs"`
		Faults int `json:"faults"`
	} `json:"mixed"`
	QuietFor seconds `json:"quiet_for"`
	Words    Words   `json:"words"`
}

// Script is what happens from outside, in order, the calls at which the faults go in, and, where the
// file says it, what the host answers for each role in the run without a fault. Slow adds to the World's.
// Seen are steps and answers that come in this order in the run without a fault, such as "claim a: held".
type Script struct {
	Name  string             `json:"name"`
	Steps []Step             `json:"steps"`
	Hit   []string           `json:"hit"`
	Host  map[string]string  `json:"host"`
	Slow  map[string]seconds `json:"slow"`
	Seen  []string           `json:"seen"`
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

var (
	serviceCalls = []string{
		native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbCatchup, native.RoleCallVerbReceipt,
		native.RoleCallVerbRefuse, native.RoleCallVerbRelease,
	}
	everyCall  = append([]string{"heartbeat", "end"}, serviceCalls...)
	faultCalls = map[string][]string{
		"request_lost": everyCall, "request_late": everyCall, "request_twice": everyCall,
		"answer_lost": everyCall, "answer_late": everyCall, "answer_unreadable": everyCall, "answer_unavailable": everyCall,
		"connection_breaks": everyCall, "answer_refused": {"heartbeat", "end"},
		"host_lets_go": serviceCalls, "host_hands_back": serviceCalls, "page_misses_one": {native.RoleCallVerbCatchup}, "push_lost": {"push"},
		"crash_before_record": {"host"}, "crash_after_record": {"host"}, "host_fails": {"host"}, "host_not_given": {"host"},
	}
	callName  = regexp.MustCompile(`^((claim|read|catchup|receipt|refuse|release|host|push) [ab]|heartbeat|end) [1-9][0-9]*$`)
	stepNames = []string{
		"start", "store", "gap", "lose_mail", "lose_leases", "own_name", "claims_wait", "take", "let_go", "hand_back", "other_ends", "host_claim", "host_release", "host_hand_back", "rights",
		"own_lease_back", "other_lease_back", "break", "new_session", "stop", "take_own", "end_own", "open", "crash",
	}
	rightsNames = []string{"", "full", "other", "narrow"}
)

//go:embed more-runs.json
var moreRuns []byte

// Read reads the shared file and adds the scripts of more-runs.json, whose steps only this player knows. It refuses a name in
// either that means nothing.
func Read(raw []byte) (Runs, error) {
	var runs, more Runs
	if err := json.Unmarshal(raw, &runs); err != nil {
		return runs, err
	}
	if err := json.Unmarshal(moreRuns, &more); err != nil {
		return runs, err
	}
	runs.Scripts = append(runs.Scripts, more.Scripts...)
	for _, f := range runs.Faults {
		if i := slices.IndexFunc(f.On, func(kind string) bool { return !slices.Contains(faultCalls[f.Name], kind) }); i >= 0 || len(f.On) == 0 {
			return runs, fmt.Errorf("the fault %q on %q is none that a run can bring about", f.Name, f.On)
		}
	}
	for _, s := range runs.Scripts {
		if len(s.Hit) < runs.Mixed.Faults {
			return runs, fmt.Errorf("script %q hits %d calls, and a mixed run needs %d", s.Name, len(s.Hit), runs.Mixed.Faults)
		}
		for _, call := range s.Hit {
			if !callName.MatchString(call) || len(runs.faultsAt(call)) == 0 {
				return runs, fmt.Errorf("script %q hits %q, which is no call or has no fault", s.Name, call)
			}
		}
		for _, step := range s.Steps {
			_, role := runs.World.Roles[step.Role]
			if !slices.Contains(stepNames, step.Do) || !slices.Contains(rightsNames, step.Rights) || step.Role != "" && !role {
				return runs, fmt.Errorf("script %q has the step %+v, and a name in it means nothing", s.Name, step)
			}
			for _, kind := range step.Messages {
				if _, ok := moods[kind]; !ok {
					return runs, fmt.Errorf("script %q stores a message %q, which no host knows", s.Name, kind)
				}
			}
		}
	}
	return runs, runs.readWords()
}

func kindOf(call string) string { return call[:strings.LastIndex(call, " ")] }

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

// Single is each script as it stands, and once for each call in its Hit and each fault that finds
// something to do there or at a later call of that kind and role. Base plays a script without a fault.
func (r Runs) Single(base func(Script) Outcome) []Run {
	return r.singles(base, func(s Script, _ []Went) []string { return s.Hit })
}

// Every is Single for every call that the client sends in the script without a fault, in place of Hit.
func (r Runs) Every(base func(Script) Outcome) []Run {
	return r.singles(base, func(_ Script, went []Went) []string {
		out := make([]string, len(went))
		for i, c := range went {
			out[i] = c.Call
		}
		return out
	})
}

func (r Runs) singles(base func(Script) Outcome, calls func(Script, []Went) []string) []Run {
	var out []Run
	for _, s := range r.Scripts {
		out = append(out, Run{Script: s})
		went := base(s).Calls
		for _, call := range calls(s, went) {
			for _, f := range r.faultsAt(call) {
				from := slices.IndexFunc(went, func(c Went) bool { return c.Call == call })
				if from < 0 || slices.ContainsFunc(went[from:], func(c Went) bool { return kindOf(c.Call) == kindOf(call) && c.Can[f.Name] }) {
					out = append(out, Run{Script: s, Faults: []At{{call, f}}})
				}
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
			kind := kindOf(call)
			if !seen[kind] && !strings.HasPrefix(kind, "push") {
				seen[kind] = true
				out = append(out, Run{Script: s, Stuck: kind})
			}
		}
	}
	return out
}

// MixedRuns is the fixed list of runs with several faults. The TypeScript player picks by the same rule from the scripts that it
// can play, so run i is one run in both only where both play all of them.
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
