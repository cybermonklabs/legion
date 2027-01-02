package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"time"
)

func mixMessageSessions(ids []string) []string {
	var out []string
	for i := 0; i < len(ids); i += mixMessageEvery {
		out = append(out, ids[i])
	}
	return out
}

type mixPlanCounts struct {
	MixMode            string                    `json:"mix_mode"`
	CreateProject      string                    `json:"create_project"`
	CreatesByProject   map[string]int            `json:"creates_by_project"`
	MixSHA256          string                    `json:"mix_sha256"`
	CopySHA256         string                    `json:"copy_sha256"`
	MixHour            string                    `json:"mix_hour"`
	RateMultiple       float64                   `json:"rate_multiple"`
	Share              float64                   `json:"share,omitempty"`
	Tenfold            mixTenfold                `json:"tenfold"`
	SessionMultiple    float64                   `json:"session_multiple"`
	CorpusMultiple     int                       `json:"corpus_multiple"`
	Changes            []mixChange               `json:"changes,omitempty"`
	OneProject         *mixOneProject            `json:"one_project,omitempty"`
	Only               string                    `json:"only,omitempty"`
	SearchHeader       mixSearchHeader           `json:"search_header,omitzero"`
	DurationS          float64                   `json:"duration_s"`
	Sessions           int                       `json:"sessions"`
	Registered         int                       `json:"registered_sessions"`
	PollsPerSecond     float64                   `json:"polls_per_second"`
	LiveSockets        int                       `json:"live_sockets"`
	DocSockets         int                       `json:"doc_sockets"`
	Messages           int                       `json:"messages"`
	Entries            []mixPlanEntry            `json:"entries"`
	Offered            int                       `json:"offered"`
	Polls              int                       `json:"polls"`
	PollsPerSessionMin int                       `json:"polls_per_session_min"`
	PollsPerSessionMax int                       `json:"polls_per_session_max"`
	Remapped           int                       `json:"remapped"`
	Presented          map[string]int            `json:"presented"`
	Holes              []mixPlanHole             `json:"holes"`
	Targets            map[string]map[string]int `json:"targets,omitempty"`
	LeftOut            []mixLeftOut              `json:"left_out,omitempty"`
	Schedule           *mixPlanSchedule          `json:"schedule,omitempty"`
	TopUp              *mixTopUpRecord           `json:"top_up,omitempty"`
	Search             *searchRecord             `json:"search_text"`
	Items              *mixItemsSource           `json:"items_file,omitempty"`
	Documents          []mixDocReport            `json:"documents,omitempty"`
	MadeUp             []mixPlanMadeUp           `json:"made_up,omitempty"`
	Differences        *mixDifferences           `json:"differences,omitempty"`
}

type mixPlanMadeUp struct {
	Value   string   `json:"value"`
	Live    string   `json:"live"`
	Entries []string `json:"entries"`
}

type mixPlanEntry struct {
	Name      string  `json:"name"`
	Project   string  `json:"project,omitempty"`
	PerSecond float64 `json:"per_second"`
	Offered   int     `json:"offered"`
}

type mixPlanHole struct {
	Entry    string  `json:"entry"`
	Hole     string  `json:"hole"`
	Draws    int     `json:"draws"`
	Distinct int     `json:"distinct"`
	TopKey   string  `json:"top_key,omitempty"`
	TopShare float64 `json:"top_share"`
}

func (s *mixSetup) registeredIDs(ids []string) []string { return ids[:min(len(ids), s.registered)] }

func (s *mixSetup) sessionIDs() []string {
	if len(s.opt.rosterIDs) > 0 {
		return s.opt.rosterIDs
	}
	ids := make([]string, s.sessions)
	for i := range ids {
		ids[i] = sessionID(i)
	}
	return ids
}

func (s *mixSetup) totalPerSecond() float64 {
	var t float64
	for _, e := range s.entries {
		t += e.total
	}
	return t
}

func planMix(s *mixSetup, duration time.Duration, stream uint64) mixPlanCounts {
	out := mixPlanCounts{MixSHA256: s.mixSHA, CopySHA256: s.copySHA, MixHour: s.opt.hour, RateMultiple: s.opt.rate, Share: s.doc.recordedShare(s.opt.share), Tenfold: s.tenfold,
		SessionMultiple: s.opt.sessions, CorpusMultiple: s.copy.Multiple, Changes: s.changes, OneProject: s.oneProject, Only: s.opt.only, SearchHeader: s.opt.searchHeader,
		DurationS: duration.Seconds(), Sessions: s.sessions, Registered: s.registered, PollsPerSecond: s.pollsPerSecond,
		LiveSockets: s.liveSockets, DocSockets: s.docSockets, LeftOut: s.leftOut, Targets: map[string]map[string]int{}, Presented: map[string]int{}, Differences: s.differences()}
	out.TopUp = s.topUpRecord(s.plannedLoadSeconds(duration))
	out.Items = s.itemsSource()
	out.MixMode, out.CreateProject, out.CreatesByProject = s.mode(), s.opt.createProject, map[string]int{}
	ids := s.sessionIDs()
	switch {
	case s.opt.phaseCopies > 0:
		out.Sessions, out.Registered, out.PollsPerSecond = 0, 0, 0
	case s.opt.only == "":
		out.Messages = len(mixMessageSessions(s.registeredIDs(ids)))
	}
	var marker int64
	d := newMixDrawer(s, ids, 0, func() int64 { marker++; return marker })
	offered := map[string]int{}
	docs := s.docTallies()
	type holeTally struct {
		draws  int
		counts map[string]int
	}
	holes := map[string][]*holeTally{}
	perSession := map[string]int{}
	search := newSearchLedger(s.opt.searchProfile)
	count := func(req mixRequest, held bool) {
		search.observe(req.search, false)
		e := req.entry
		offered[e.Name]++
		if out.TopUp != nil {
			for i := range out.TopUp.Routes {
				row := &out.TopUp.Routes[i]
				if row.Method == e.Method && row.Route == e.Route {
					row.Offered++
				}
			}
		}
		if e.poll {
			out.Polls++
			perSession[req.reader]++
		} else {
			out.Offered++
		}
		if t := docs[e.Name]; t != nil {
			t.offer(req)
			if held {
				t.send(req)
			}
		}
		if !held {
			return
		}
		out.Remapped += req.remapped
		out.Presented[cmp.Or(req.credential, req.caller)]++
		if e.Method == "POST" && e.Route == "/api/v1/issues" {
			out.CreatesByProject[req.target]++
		}
		if holes[e.Name] == nil {
			for range s.holes[e.Name] {
				holes[e.Name] = append(holes[e.Name], &holeTally{counts: map[string]int{}})
			}
		}
		for i, src := range req.sources {
			holes[e.Name][i].draws++
			holes[e.Name][i].counts[src]++
		}
		target := req.target
		if target == "" && s.opt.phaseCopies > 0 {
			target = req.path
		}
		if target != "" {
			if out.Targets[e.Name] == nil {
				out.Targets[e.Name] = map[string]int{}
			}
			out.Targets[e.Name][target]++
		}
	}
	start := time.Unix(0, 0).UTC()
	out.Schedule = s.planSchedule(duration)
	plan := s.mixRatePlan(s.drawnPerSecond(), start, start)
	plannedMinute := func(at time.Time) {
		if out.Schedule != nil {
			out.Schedule.Minutes[int(at.Sub(start)/time.Minute)].Offered++
		}
	}
	openLoopPlan(s.opt.rngSeed, stream, plan, start, start.Add(duration), func(r *rand.Rand, at time.Time, in bool) bool {
		plannedMinute(at)
		if s.opt.phaseCopies > 0 {
			reqs, held := d.drawCopies(r.Uint64())
			for k, req := range reqs {
				count(req, held[k])
			}
		} else {
			count(d.draw(r))
		}
		return true
	})
	one := newOneProjectDrawer(s, ids, 0)
	openLoopPlan(s.opt.rngSeed, mixOneProjectStream, s.mixRatePlan(one.total, start, start), start, start.Add(duration), func(r *rand.Rand, at time.Time, _ bool) bool {
		plannedMinute(at)
		count(one.draw(r))
		return true
	})
	if e := s.liveOpens; e != nil {
		openLoopPlan(s.opt.rngSeed, mixLiveOpenStream, s.mixRatePlan(e.total, start, start), start, start.Add(duration), func(_ *rand.Rand, at time.Time, _ bool) bool {
			plannedMinute(at)
			offered[e.Name]++
			out.Offered++
			out.Presented[mixPersonKind]++
			return true
		})
	}
	for _, e := range s.recorded() {
		rate := e.total
		if s.opt.phaseCopies > 0 {
			rate = 0
			if s.drawn(e) {
				rate = e.total * float64(s.opt.phaseCopies)
			}
		}
		planEntry := mixPlanEntry{Name: e.Name, Project: s.entryProject(e), PerSecond: rate, Offered: offered[e.Name]}
		if e.toppedUp {
			planEntry.Name = strings.TrimSuffix(e.Name, " (top-up)")
			if i := slices.IndexFunc(out.Entries, func(p mixPlanEntry) bool { return p.Name == planEntry.Name }); i >= 0 {
				out.Entries[i].PerSecond += planEntry.PerSecond
				out.Entries[i].Offered += planEntry.Offered
			} else {
				out.Entries = append(out.Entries, planEntry)
			}
		} else {
			out.Entries = append(out.Entries, planEntry)
		}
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
	out.Changes = movedCounts(s.changes, func(name string) (int64, int64) { return int64(offered[name]), 0 })
	out.Search = search.record(s.pools.search)
	out.Documents = s.docReports(docs)
	if s.pools.dry {
		out.MadeUp = s.madeUp()
	}
	return out
}

func (s *mixSetup) madeUp() []mixPlanMadeUp {
	mounted := func(mounts map[string]bool) func(*mixEntry) bool {
		return func(e *mixEntry) bool { return mounts[e.Method+" "+e.Route] }
	}
	correlated := func(correlations ...mixCorrelation) func(*mixEntry) bool {
		return func(e *mixEntry) bool {
			named := e.items != nil && e.correlation != correlateHandoffs && e.correlation != correlateChange
			return slices.Contains(correlations, e.correlation) && !named
		}
	}
	queried := func(draws ...mixQueryDraw) func(*mixEntry) bool {
		return func(e *mixEntry) bool { return slices.ContainsFunc(draws, mixReadQueries[e.Method+" "+e.Route].uses) }
	}
	listed := func(e *mixEntry) bool {
		return e.items != nil || len(e.poolItems) > 0 || s.issueItems != nil && namesIssueInQuery(e) ||
			s.opt.items != nil && len(s.referenced) > 0 && mixReadQueries[e.Method+" "+e.Route].uses(drawReference)
	}
	rested := func(e *mixEntry) bool {
		return e.items == nil && slices.ContainsFunc(s.holes[e.Name], func(h *mixHoleDraw) bool {
			return h.resolver == resolveUUID && len(h.rest) > 0 && !e.correlation.fills(h.hole)
		})
	}
	window := func(of string, from, to time.Time) string {
		return fmt.Sprintf("%s, made from %s to %s", mixUploadsWords[of], from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	uploads, deploys := window(s.uploadWindow()), window(s.heldDay())
	var out []mixPlanMadeUp
	for _, made := range []struct {
		value, live string
		carries     func(*mixEntry) bool
	}{
		{"the size of the uploaded file", "the sizes of the copy's uploads of " + uploads, mounted(mixUploads)},
		{"the spec, and whether the create is forced", "the specs of the copy's closed issues, and the share forced of the creates of " + uploads,
			mounted(map[string]bool{mixSpecRoute: true})},
		{"the repository and program deployed", "the repositories and programs that the copy's deploys name, by their deploys of " + deploys,
			mounted(map[string]bool{"POST /api/v1/deploys": true})},
		{"the item the write names and its state", "the copy's items that take the write", correlated(correlateTarget)},
		{"that the issue is open", "the copy's open issues", mounted(mixOpenIssueWrites)},
		{"the issue a board move moves and the one it goes before", "the open issues of the one project", correlated(correlateBoardMove)},
		{"the issue a close closes and who closes it", "the copy's open issues, each like one that closed in the last full week before the snapshot, whose close the server takes in a dry run", correlated(correlateClose)},
		{"the document and its versions", "the copy's documents and versions", correlated(correlateDoc, correlateVersion, correlateChange)},
		{"the document and its block", "the copy's blocks", correlated(correlateBlock)},
		{"the phase or the handoffs of the issue", "the copy's handoffs", correlated(correlatePhase, correlateHandoffs)},
		{"the issue that holds the id", "the copy's rows, each with its issue", correlated(correlateOwned)},
		{"the ids beyond the mix's top ones", "the ids of the copy's rows", rested},
		{"that the copy holds each item of -" + mixItemsFlag, "the copy's tables, and for an item that they do not hold the one of the nearest answer size", listed},
		{"the repository", "the repositories of the copy's spec sources and deploys", func(e *mixEntry) bool {
			return e.correlation == correlateRepo || queried(drawRepo)(e)
		}},
		{"the item the question is about", "the copy's documents, asks, comments and messages", queried(drawQuestion)},
		{"the comment, ask or issue whose references are read", "the copy's comments, asks and issues, by the requests that show each kind", queried(drawReference)},
		{"the page of the issue's events", "the copy's events: the page nearest to the item's median answer in size", func(e *mixEntry) bool { return e.items != nil && readsEventPage(e) }},
		{"the event that a poll asks from", "the newest event that the poll's session has read", mounted(map[string]bool{eventLogMount: true, eventLogV2Mount: true})},
		{"the query of a list, for which the run asks the server a set of queries once before the load", "the forms that production's clients send, drawn so that the answers have production's sizes", s.drawsBySize},
		{"the words searched for", "the titles of the copy's issues", queried(drawSearch, drawWords)},
		{"the person or session that calls", "the copy's logins with an inbox, and its sessions that wrote an event in the day before its snapshot", func(e *mixEntry) bool {
			return slices.ContainsFunc(e.kinds, func(kind string) bool { return kind != mixAnonymousKind })
		}},
	} {
		var entries []string
		for _, e := range s.recorded() {
			if s.drawn(e) && made.carries(e) {
				entries = append(entries, e.Name)
			}
		}
		if len(entries) > 0 {
			out = append(out, mixPlanMadeUp{Value: made.value, Live: made.live, Entries: entries})
		}
	}
	return out
}

func runMixReplayPlan(args []string) error {
	p, err := mixReplayPlanOf(args)
	if err != nil {
		return err
	}
	if len(p.MadeUp) > 0 {
		values := make([]string, len(p.MadeUp))
		for i, made := range p.MadeUp {
			values[i] = made.Value
		}
		newLogger("replay-plan").Printf("this plan reads no row of the copy. It made up: %s. The run reads each from the copy (made_up names the requests), and refuses or leaves out a route for which the copy holds none, which a plan cannot show",
			strings.Join(values, "; "))
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func mixReplayPlanOf(args []string) (mixPlanCounts, error) {
	fs := newCommandFlagSet("replay-plan", "-source mix -mix <file> -copy <file> [flags]", "Prints JSON counts of the requests, sessions, polls and live sockets a saved-mix run would send over -duration.\n"+
		"Reads the mix and copy records without connecting to a stack.\n"+
		"The JSON's made_up names each value the plan makes up that the run reads from the copy's rows, where the run reads it and the requests that carry it;\n"+
		"one line on stderr says the same. A plan therefore does not show that the copy holds what the run needs.\n"+
		"With -schedule FILE, every arrival of the window takes the factor of its source minute, from -schedule-start-minute on,\n"+
		"and the JSON adds schedule: the file's name and sha256, its hour, the start and busiest minutes, and each minute's planned offered count.\n"+
		"With -mean-rate, every minute of the window takes the mean rate of -mix-hour, and the JSON's schedule says so in words.")
	mf := registerMixFlags(fs)
	fs.String("source", sourceMix, "the request source: "+sourceMix)
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the schedule and of every draw")
	duration := fs.Duration("duration", 180*time.Second, "the measured window the plan walks; with -schedule, it must end inside the schedule's hour")
	schedulePath := fs.String("schedule", "", "a schedule of loadgen mix-fetch -schedule-hours, schedule-<day>T<HH>.json: each source minute's factor of the hour's mean rate; -mix-hour defaults to its hour, and day or another hour is refused")
	planPath := fs.String("plan", "", "the JSON this command printed before: it is compared with the plan of these flags, and at a difference the command names each input and entry that differs, prints no plan and fails, as loadgen run -plan does")
	if err := parseCommandFlags(fs, args); err != nil {
		return mixPlanCounts{}, err
	}
	planGiven := false
	fs.Visit(func(fl *flag.Flag) { planGiven = planGiven || fl.Name == "plan" })
	o, err := mf.options(*rngSeed)
	if err != nil {
		return mixPlanCounts{}, err
	}
	if o, err = mf.scheduleOptions(o, *schedulePath, *duration); err != nil {
		return mixPlanCounts{}, err
	}
	p, err := dryMixPlan(o, *duration)
	if err != nil {
		return mixPlanCounts{}, err
	}
	if planGiven {
		if _, err := checkMixPlan(*planPath, p); err != nil {
			return mixPlanCounts{}, err
		}
	}
	return p, nil
}

func dryMixPlan(o mixReplayOptions, duration time.Duration) (mixPlanCounts, error) {
	s, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		return mixPlanCounts{}, err
	}
	return planMix(s, duration, requestStream), nil
}

func checkMixPlan(path string, run mixPlanCounts) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("-plan: %w", err)
	}
	var p mixPlanCounts
	if err := json.Unmarshal(b, &p); err != nil {
		return "", fmt.Errorf("-plan %s: %w", path, err)
	}
	if p.MixSHA256 == "" || p.CopySHA256 == "" || len(p.Entries) == 0 {
		return "", fmt.Errorf("-plan %s is no output of loadgen replay-plan -source %s: it lacks mix_sha256, copy_sha256 or entries", path, sourceMix)
	}
	if differences := p.differences(run); len(differences) > 0 {
		return "", fmt.Errorf("-plan %s is not the plan of these flags, and nothing was sent: %s", path, strings.Join(differences, "; "))
	}
	return sha256Hex(b), nil
}

type mixPlanInput struct {
	name  string
	value any
}

func (p mixPlanCounts) inputs() []mixPlanInput {
	changes := make([]string, len(p.Changes))
	for i, c := range p.Changes {
		changes[i] = c.Text
	}
	schedule, items := cmp.Or(p.Schedule, &mixPlanSchedule{}), cmp.Or(p.Items, &mixItemsSource{})
	return []mixPlanInput{
		{"mix_sha256", p.MixSHA256},
		{"copy_sha256", p.CopySHA256},
		{"items_file.sha256", items.SHA256},
		{"mix_hour", p.MixHour},
		{"rate_multiple", p.RateMultiple},
		{"share", cmp.Or(p.Share, 1)},
		{"session_multiple", p.SessionMultiple},
		{"registered_sessions", p.Registered},
		{"corpus_multiple", p.CorpusMultiple},
		{"duration_s", p.DurationS},
		{"changes", strings.Join(changes, "; ")},
		{"only", p.Only},
		{"search_header", p.SearchHeader.String()},
		{"create_project", p.CreateProject},
		{"schedule.sha256", schedule.SHA256},
		{"schedule.start_minute", schedule.StartMinute},
		{"schedule.mean_rate", schedule.MeanRate},
	}
}

func (e mixPlanEntry) text() string {
	text := fmt.Sprintf("%g/s with %d offered", e.PerSecond, e.Offered)
	if e.Project != "" {
		text += " in project " + e.Project
	}
	return text
}

func (p mixPlanCounts) differences(run mixPlanCounts) []string {
	var out, entries []string
	inputs := run.inputs()
	for i, planned := range p.inputs() {
		if planned != inputs[i] {
			out = append(out, fmt.Sprintf("%s is %#v in the plan and %#v in this run", planned.name, planned.value, inputs[i].value))
		}
	}
	differ := func(name, planned, sent string) {
		entries = append(entries, fmt.Sprintf("%s is %s in the plan and %s in this run", name, planned, sent))
	}
	left := slices.Clone(p.Entries)
	for _, e := range run.Entries {
		i := slices.IndexFunc(left, func(planned mixPlanEntry) bool { return planned.Name == e.Name })
		if i < 0 {
			differ(e.Name, "absent", e.text())
			continue
		}
		if planned := left[i]; planned.Project != e.Project || planned.Offered != e.Offered || !mixSame(planned.PerSecond, e.PerSecond) {
			differ(e.Name, planned.text(), e.text())
		}
		left = slices.Delete(left, i, i+1)
	}
	for _, e := range left {
		differ(e.Name, e.text(), "absent")
	}
	if len(entries) > 0 {
		out = append(out, fmt.Sprintf("%d of %d entries differ: %s", len(entries), len(run.Entries)+len(left), strings.Join(entries[:min(3, len(entries))], ", ")))
	}
	return out
}

func runReplayPlanCommand(args []string) error {
	for i, a := range args {
		if a == "-source="+sourceMix || a == "--source="+sourceMix ||
			((a == "-source" || a == "--source") && i+1 < len(args) && args[i+1] == sourceMix) {
			return runMixReplayPlan(args)
		}
	}
	return runReplayPlan(args)
}
