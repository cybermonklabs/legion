package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// loadgen replay-plan -source mix: a dry walk of a saved mix's replay, which sends nothing.

// mixMessageSessions are the sessions the run addresses a message to: one in mixMessageEvery.
func mixMessageSessions(ids []string) []string {
	var out []string
	for i := 0; i < len(ids); i += mixMessageEvery {
		out = append(out, ids[i])
	}
	return out
}

// mixPlanCounts is what loadgen replay-plan -source mix prints: a dry walk of the run's schedule
// over -duration, which sends nothing, and the mix's R2 rate multiple, which a run at ten times
// gives -rate-multiple. Presented names each credential the run presents, so the copy's
// credentials of those kinds can be made before the run.
type mixPlanCounts struct {
	MixSHA256       string         `json:"mix_sha256"`
	CopySHA256      string         `json:"copy_sha256"`
	MixHour         string         `json:"mix_hour"`
	RateMultiple    float64        `json:"rate_multiple"`
	Tenfold         mixTenfold     `json:"tenfold"`
	SessionMultiple float64        `json:"session_multiple"`
	CorpusMultiple  int            `json:"corpus_multiple"`
	Changes         []mixChange    `json:"changes,omitempty"`
	Only            string         `json:"only,omitempty"`
	DurationS       float64        `json:"duration_s"`
	Sessions        int            `json:"sessions"`
	PollsPerSecond  float64        `json:"polls_per_second"`
	LiveSockets     int            `json:"live_sockets"`
	DocSockets      int            `json:"doc_sockets"`
	Messages        int            `json:"messages"`
	Entries         []mixPlanEntry `json:"entries"`
	// Offered counts every planned request but the answers polls, GET /ws/live's opens among
	// them, Polls those.
	Offered int `json:"offered"`
	Polls   int `json:"polls"`
	// PollsPerSession are the fewest and the most polls one session took.
	PollsPerSessionMin int `json:"polls_per_session_min"`
	PollsPerSessionMax int `json:"polls_per_session_max"`
	Remapped           int `json:"remapped"`
	// Presented counts the planned requests by what each presents, as summary.json's mix does.
	Presented map[string]int `json:"presented"`
	// Holes are each entry's holes: the draws, the distinct source values and the top key's share.
	Holes []mixPlanHole `json:"holes"`
	// Targets are the projects the bodies of each body-target write named.
	Targets map[string]map[string]int `json:"targets,omitempty"`
	LeftOut []mixLeftOut              `json:"left_out,omitempty"`
}

// mixPlanEntry is one entry's rate and planned count.
type mixPlanEntry struct {
	Name      string  `json:"name"`
	PerSecond float64 `json:"per_second"`
	Offered   int     `json:"offered"`
}

// mixPlanHole is one hole's draws.
type mixPlanHole struct {
	Entry    string  `json:"entry"`
	Hole     string  `json:"hole"`
	Draws    int     `json:"draws"`
	Distinct int     `json:"distinct"`
	TopKey   string  `json:"top_key,omitempty"`
	TopShare float64 `json:"top_share"`
}

// sessionIDs are the replay's registered sessions.
func (s *mixSetup) sessionIDs() []string {
	ids := make([]string, s.sessions)
	for i := range ids {
		ids[i] = sessionID(i)
	}
	return ids
}

// totalPerSecond is the requests a second of the request stream, which the live socket's opens
// are not (mixSetup.liveOpens).
func (s *mixSetup) totalPerSecond() float64 {
	var t float64
	for _, e := range s.entries {
		t += e.total
	}
	return t
}

// planMix walks the replay's schedule dry over duration from stream, and the live socket's opens
// from theirs: what loadgen run would send, counted.
func planMix(s *mixSetup, duration time.Duration, stream uint64) mixPlanCounts {
	out := mixPlanCounts{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.opt.hour, RateMultiple: s.opt.rate, Tenfold: s.tenfold,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, Only: s.opt.only,
		DurationS: duration.Seconds(), Sessions: s.sessions, PollsPerSecond: s.pollsPerSecond,
		LiveSockets: s.liveSockets, DocSockets: s.docSockets, LeftOut: s.leftOut, Targets: map[string]map[string]int{}, Presented: map[string]int{}}
	ids := s.sessionIDs()
	out.Messages = len(mixMessageSessions(ids))
	var marker int64
	d := newMixDrawer(s, ids, 0, func() int64 { marker++; return marker })
	offered := map[string]int{}
	type holeTally struct {
		draws  int
		counts map[string]int
	}
	holes := map[string][]*holeTally{}
	perSession := map[string]int{}
	start := time.Unix(0, 0).UTC()
	plan := []rateSegment{{from: start, rate: s.totalPerSecond()}}
	openLoopPlan(s.opt.rngSeed, stream, plan, start, start.Add(duration), func(r *rand.Rand, _ time.Time, in bool) bool {
		req := d.draw(r)
		e := req.entry
		offered[e.Name]++
		if e.poll {
			out.Polls++
			perSession[req.reader]++
		} else {
			out.Offered++
		}
		out.Remapped += req.remapped
		out.Presented[cmp.Or(req.credential, req.caller)]++
		if holes[e.Name] == nil {
			for range s.holes[e.Name] {
				holes[e.Name] = append(holes[e.Name], &holeTally{counts: map[string]int{}})
			}
		}
		for i, src := range req.sources {
			holes[e.Name][i].draws++
			holes[e.Name][i].counts[src]++
		}
		if req.target != "" {
			if out.Targets[e.Name] == nil {
				out.Targets[e.Name] = map[string]int{}
			}
			out.Targets[e.Name][req.target]++
		}
		return true
	})
	if e := s.liveOpens; e != nil {
		openLoopPlan(s.opt.rngSeed, mixLiveOpenStream, []rateSegment{{from: start, rate: e.total}}, start, start.Add(duration), func(*rand.Rand, time.Time, bool) bool {
			offered[e.Name]++
			out.Offered++
			out.Presented[mixPersonKind]++
			return true
		})
	}
	for _, e := range s.recorded() {
		out.Entries = append(out.Entries, mixPlanEntry{Name: e.Name, PerSecond: e.total, Offered: offered[e.Name]})
		for i, h := range s.holes[e.Name] {
			ph := mixPlanHole{Entry: e.Name, Hole: h.hole}
			if t := holes[e.Name]; t != nil {
				ph.Draws, ph.Distinct = t[i].draws, len(t[i].counts)
				if len(h.top) > 0 && t[i].draws > 0 {
					ph.TopKey = h.top[0]
					ph.TopShare = float64(t[i].counts[h.top[0]]) / float64(t[i].draws)
				}
			}
			out.Holes = append(out.Holes, ph)
		}
	}
	if len(ids) > 0 && out.Polls > 0 {
		out.PollsPerSessionMin = math.MaxInt
		for _, id := range ids {
			out.PollsPerSessionMin = min(out.PollsPerSessionMin, perSession[id])
			out.PollsPerSessionMax = max(out.PollsPerSessionMax, perSession[id])
		}
	}
	return out
}

// runMixReplayPlan is loadgen replay-plan -source mix: the run's flags, and -duration, counted dry.
func runMixReplayPlan(args []string) error {
	fs := newCommandFlagSet("replay-plan", "-source mix -mix <file> -copy <file> [flags]", "Prints JSON counts of the requests, sessions, polls and live sockets a saved-mix run would send over -duration.\nReads the mix and copy records without connecting to a stack.")
	mf := registerMixFlags(fs)
	fs.String("source", sourceMix, "the request source: "+sourceMix)
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the schedule and of every draw")
	duration := fs.Duration("duration", 180*time.Second, "the measured window the plan walks")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	o, err := mf.options(*rngSeed)
	if err != nil {
		return err
	}
	s, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(planMix(s, *duration, requestStream), "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

// runReplayPlanCommand is loadgen replay-plan: a saved mix's plan under -source mix, else a replay
// bundle's (replay_plan.go).
func runReplayPlanCommand(args []string) error {
	for i, a := range args {
		if a == "-source="+sourceMix || a == "--source="+sourceMix ||
			((a == "-source" || a == "--source") && i+1 < len(args) && args[i+1] == sourceMix) {
			return runMixReplayPlan(args)
		}
	}
	return runReplayPlan(args)
}
