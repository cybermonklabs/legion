package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const sourceMix = "mix"

const (
	mixModeOriginal          = "original"
	mixModeOneProjectCreates = "one-project-creates"
)

const (
	mixHourDay  = "day"
	mixHourPeak = "peak"
)

const mixRefuseAbove = 100

const mixUnmeasuredBelow = 0.95

const mixMessageEvery = 20

const mixMeanRateFlag = "mean-rate"

const (
	mixPersonKind    = accesslog.KindUser
	mixAnonymousKind = accesslog.KindAnonymous
)

type mixReplayOptions struct {
	mixPath, copyPath      string
	rate, share, sessions  float64
	registered             float64
	rosterSessionsPath     string
	rosterIDs              []string
	hour                   string
	changes                []string
	only                   string
	createProject          string
	rngSeed                uint64
	phaseCopies            int
	credentialFiles        map[string]string
	brokerKeyFile          string
	daemonBrokerTokensFile string
	schedule               *mixScheduleInput
	scheduleStart          int
	// meanRate sends the whole window at the mean rate of the mix's hour. A load by agents that names a
	// schedule is refused without that schedule but for this, since the schedule is of the measured
	// hour's window alone and a step after it has none.
	meanRate             bool
	topUpPath            string
	topUp                *mixTopUpInput
	itemsPath            string
	items                *mixItemsInput
	loadSeconds          float64
	searchProfilePath    string
	searchProfile        *searchProfileInput
	searchReplaceMissing bool
	searchPoolPath       string
	agentSessionsPath    string
	editDocumentsPath    string
	editDocumentsAnyHour bool
	editDocuments        *editDocumentsInput
	searchBurst          *searchBurst
}

func (o mixReplayOptions) multiple() float64 { return o.rate * cmp.Or(o.share, 1) }

type mixFlags struct {
	mix, copy, hour, only  *string
	rate, share, sessions  *float64
	registered             *float64
	rosterSessionsPath     *string
	changes                *mixChangeFlags
	createProject          *string
	phaseCopies            *int
	credentialFiles        map[string]*string
	brokerKeyFile          *string
	daemonBrokerTokensFile *string
	fs                     *flag.FlagSet
	scheduleStart          *int
	meanRate               *bool
	topUp                  *string
	items                  *string
	searchProfile          *string
	searchReplaceMissing   *bool
	searchPoolPath         *string
	agentSessionsPath      *string
	editDocuments          *string
	editDocumentsAnyHour   *bool
}

func registerMixFlags(fs *flag.FlagSet) *mixFlags {
	f := &mixFlags{
		mix:           fs.String("mix", "", "the saved mix, mix-<day>.json of loadgen mix-fetch or mix-agents-<day>T<HH>.json of loadgen mix-agents (required with -source mix)"),
		copy:          fs.String("copy", "", "the copy record, copy.json of loadgen copy (required with -source mix)"),
		hour:          fs.String("mix-hour", mixHourPeak, "the mix's hour: day (day's mean), peak (busiest hour), or HH (00 to 23); with -schedule, defaults to its hour and must match it"),
		only:          fs.String("mix-only", "", "run this one entry of the mix alone, by its name in summary.json mix.entries (\"GET /api/v2/issues/{key}?exclude=artifacts\")"),
		createProject: fs.String("mix-create-project", "", "send issue creates to this existing copy project. Empty keeps the saved project spread. Other draws stay unchanged"),
		rate:          fs.Float64("rate-multiple", 1, "r: every route of the mix at its rate of -mix-hour times r"),
		share:         fs.Float64("share", 1, mixShareUsage+"; the live sessions, the registered sessions, the open sockets and the schedule's factors stay whole"),
		sessions:      fs.Float64("session-multiple", 1, "s: the live sessions and the browser and document sockets times s"),
		registered: fs.Float64("registered-session-multiple", 0, "the sessions that register with the listener times this, in place of s, at most s: each has a consumer of its own on "+
			"the bus. Every session that writes or that a request names is one of them, but the polls' and the readers are of all; 0, the default, registers all"),
		rosterSessionsPath: fs.String("roster-sessions", "", "roster-sessions JSON file of added ids, also given to roster-front -sessions; the driver polls and reads as these ids beyond the registered ones"),
		changes:            &mixChangeFlags{},
		phaseCopies: fs.Int("phase-copies", 0, "the pre-window phase's multiple M: send the mix's writes alone, each arrival M times at its offset, "+
			"copy k to replica k of its item with a marker of its own (1 writes to replica 0 alone); 0, the default, replays a window"),
		credentialFiles: map[string]*string{},
		topUp:           fs.String("mix-top-up", "", "file of route rates already at ten times. Each read or write keeps the higher of its mix rate and this rate"),
		items: fs.String(mixItemsFlag, "", "the items of production's requests in the mix's hour, mix-items-<day>T<HH>.json of loadgen mix-fetch -whole-hour, plain or gzipped. Each read whose path has a parameter, and each write that an issue's key names, "+
			"draws its whole address from them by their requests. An item that the copy does not hold gives its requests to the held item of the route with the nearest answer size. "+
			"A read of an item goes without gzip for the share of the item's requests that did, or of the route's where the file does not give the item's"),
		searchProfile:        fs.String("search-profile", "", "aggregate production search-text profile JSON; recorded by SHA-256, version, observation interval, population and exclusions"),
		searchReplaceMissing: fs.Bool("search-replace-missing", false, "diagnostic seed runs only: replace missing search classes or project groups with the nearest available, counting replacements separately; counted campaigns refuse this switch"),
		searchPoolPath:       fs.String("search-pools", "", "private pool file prepared for this copy and profile before neighbour load"),
		editDocuments: fs.String(editDocumentsFlag, "", "file of loadgen "+editDocumentsFlag+" for the mix's hour: edits, and uploads to a document that exists, then take documents for which the server reads "+
			"as many texts after a new version as in production; a copy without such documents is refused. Recorded by SHA-256"),
		editDocumentsAnyHour: fs.Bool(editDocumentsFlag+"-any-hour", false, "-"+editDocumentsFlag+"'s hour may be another one of the mix's day: for a step after the measured hour that sends another hour's load"),
	}
	fs.Var(f.changes, "mix-change", "a change of the mix, repeatable: "+mixChangeForms+". "+
		"one-project adds a line of its own, beside the mix's, that creates issues in one project of the copy or moves its open issues on the board: the project KEY, or without KEY the one with the most creates. "+
		"-share multiplies per-hour=<n> and -rate-multiple does not. A run with such a line passes no load at ten times")
	for _, c := range mixCredentialFiles {
		f.credentialFiles[c.kind] = fs.String(c.flag, "", "file holding "+c.holds+", which each request the named day's line names caller kind "+
			c.kind+", or names a session under a "+c.kind+" credential, presents; a run whose mix holds such requests and no such file is refused")
	}
	f.brokerKeyFile = fs.String(mixBrokerKeyFlag, "", "file holding the PEM (EC PRIVATE KEY or PRIVATE KEY) of the P-256 key -broker-token-file's token is bound to, which signs each request's DPoP proof")
	f.daemonBrokerTokensFile = fs.String(mixDaemonTokensFlag, "", "JSON object mapping each copy project to its daemon's broker token, bound to -broker-key-file; required for daemon-only session writes that the mix names under broker-token")
	f.agentSessionsPath = fs.String(mixAgentSessionsFlag, "", mixAgentSessionsHelp)
	f.scheduleStart = fs.Int("schedule-start-minute", 0, "with -schedule: the source minute, 0 to 59, the measured window starts at (default 0); warm-up stays at the hour's mean rate")
	f.meanRate = fs.Bool(mixMeanRateFlag, false, "for a step after the measured hour, which has no schedule: send the whole window at the mean rate of -mix-hour, "+
		"also where -mix is a load by agents that names the measured hour's schedule. Refused with -schedule, -phase-copies and -mix-hour day; loadgen judge -floors "+floorsTenfold+" refuses the step")
	f.fs = fs
	return f
}

func (f *mixFlags) options(rngSeed uint64) (mixReplayOptions, error) {
	o := mixReplayOptions{mixPath: *f.mix, copyPath: *f.copy, rate: *f.rate, share: *f.share, sessions: *f.sessions, registered: *f.registered, hour: *f.hour,
		changes: slices.Clone(*f.changes), only: *f.only, createProject: *f.createProject, rngSeed: rngSeed, phaseCopies: *f.phaseCopies, meanRate: *f.meanRate,
		credentialFiles: map[string]string{}, brokerKeyFile: *f.brokerKeyFile, daemonBrokerTokensFile: *f.daemonBrokerTokensFile}
	o.topUpPath = *f.topUp
	o.itemsPath = *f.items
	o.searchProfilePath = *f.searchProfile
	o.searchReplaceMissing = *f.searchReplaceMissing
	o.searchPoolPath = *f.searchPoolPath
	o.agentSessionsPath = *f.agentSessionsPath
	o.editDocumentsPath = *f.editDocuments
	o.editDocumentsAnyHour = *f.editDocumentsAnyHour
	o.rosterSessionsPath = *f.rosterSessionsPath
	for kind, path := range f.credentialFiles {
		o.credentialFiles[kind] = *path
	}
	switch {
	case o.mixPath == "":
		return o, fmt.Errorf("-mix is required with -source %s", sourceMix)
	case o.copyPath == "":
		return o, fmt.Errorf("-copy is required with -source %s", sourceMix)
	case !finite(o.rate) || o.rate <= 0:
		return o, fmt.Errorf("-rate-multiple must be more than 0, not %g", o.rate)
	case !finite(o.sessions) || o.sessions <= 0:
		return o, fmt.Errorf("-session-multiple must be more than 0, not %g", o.sessions)
	case !finite(o.registered) || o.registered < 0 || o.registered > o.sessions:
		return o, fmt.Errorf("-registered-session-multiple must be from 0 to -session-multiple's %g, not %g", o.sessions, o.registered)
	case o.phaseCopies < 0:
		return o, fmt.Errorf("-phase-copies must be at least 1, or 0 for a window, not %d", o.phaseCopies)
	case o.meanRate && o.phaseCopies > 0:
		return o, fmt.Errorf("-%s cannot be used with -phase-copies: the pre-window phase is no step of an hour", mixMeanRateFlag)
	case o.meanRate && o.hour == mixHourDay:
		return o, fmt.Errorf("-%s cannot be used with -mix-hour day: it sends the mean rate of one hour", mixMeanRateFlag)
	case o.topUpPath != "" && (o.phaseCopies > 0 || o.only != ""):
		return o, fmt.Errorf("-mix-top-up cannot be combined with -phase-copies or -mix-only")
	case o.itemsPath != "" && o.phaseCopies > 0:
		return o, fmt.Errorf("-%s cannot be combined with -phase-copies, which sends each write to every replica of one item", mixItemsFlag)
	}
	if err := checkMixShare(o.share); err != nil {
		return o, err
	}
	if _, err := parseMixHour(o.hour); err != nil {
		return o, err
	}
	return o, nil
}

func mixFlagNames() []string {
	names := []string{"mix", "copy", "mix-hour", "mix-only", "mix-create-project", "rate-multiple", "share", "session-multiple", "registered-session-multiple", "mix-change", "phase-copies", mixBrokerKeyFlag, mixDaemonTokensFlag}
	names = append(names, "roster-sessions", mixAgentSessionsFlag)
	names = append(names, "mix-top-up", mixMeanRateFlag, mixItemsFlag)
	names = append(names, "search-profile", "search-replace-missing", "search-pools", editDocumentsFlag, editDocumentsFlag+"-any-hour")
	for _, c := range mixCredentialFiles {
		names = append(names, c.flag)
	}
	return names
}

func parseMixHour(s string) (int, error) {
	switch s {
	case mixHourDay:
		return -1, nil
	case mixHourPeak:
		return -2, nil
	}
	h, err := strconv.Atoi(s)
	if err != nil || len(s) != 2 || h < 0 || h > 23 {
		return 0, fmt.Errorf("-mix-hour %q is neither day, peak nor a UTC hour 00 to 23", s)
	}
	return h, nil
}

type mixEntry struct {
	Name          string
	Method        string
	Route         string
	Query         string
	Family        routeFamily
	Kind          routeKind
	rates         map[string]float64
	callerDays    map[string]float64
	callerHours   map[string]mixHours
	perDay        float64
	perHour       mixHours
	source        *mixRoute
	poll          bool
	kinds         []string
	cum           []float64
	total         float64
	credentials   []string
	credentialCum []float64
	browserDraw   float64
	routeHoles    []string
	segments      []string
	searchKeys    []string
	correlation   mixCorrelation
	forms         []mixFormDraw
	toppedUp      bool
	oneProject    bool
	closes        bool
	items         *mixItemDraw
	poolItems     map[*mixTargetPool]*mixItemDraw
}

func (e *mixEntry) finish() {
	e.kinds, e.cum, e.total = nil, nil, 0
	for _, kind := range sortedKeys(e.rates) {
		if e.rates[kind] <= 0 {
			continue
		}
		e.total += e.rates[kind]
		e.kinds = append(e.kinds, kind)
		e.cum = append(e.cum, e.total)
	}
	e.credentials, e.credentialCum = nil, nil
	shares := e.sessionCredentials()
	acc := 0.0
	for _, credential := range sortedKeys(shares) {
		acc += shares[credential]
		e.credentials = append(e.credentials, credential)
		e.credentialCum = append(e.credentialCum, acc)
	}
	e.browserDraw = e.source.browserPeopleShare()
}

func (e *mixEntry) callerKind(u float64) string {
	x := u * e.total
	for i, c := range e.cum {
		if x < c {
			return e.kinds[i]
		}
	}
	if len(e.kinds) == 0 {
		return accesslog.KindSession
	}
	return e.kinds[len(e.kinds)-1]
}

func (e *mixEntry) sessionCredential(u float64) string {
	for i, c := range e.credentialCum {
		if u < c {
			return e.credentials[i]
		}
	}
	if len(e.credentials) == 0 {
		return mixUnnamedCredential
	}
	return e.credentials[len(e.credentials)-1]
}

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	return slices.Sorted(maps.Keys(m))
}

func mixEntryName(method, route, query string) string {
	if query == "" {
		return method + " " + route
	}
	return method + " " + route + "?" + query
}

type mixLeftOut struct {
	Name           string  `json:"name"`
	RequestsPerDay float64 `json:"requests_per_day"`
	Why            string  `json:"why"`
}

const mixNoWorkloadRoute = "no workload route (family none)"

type mixSetup struct {
	opt              mixReplayOptions
	doc              mixDocument
	copy             copyRecord
	mixSHA           string
	copySHA          string
	hour             int
	tenfold          mixTenfold
	entries          []*mixEntry
	liveOpens        *mixEntry
	docOpens         *mixEntry
	changes          []mixChange
	topUp            *mixTopUpRecord
	oneProject       *mixOneProject
	leftOut          []mixLeftOut
	sessions         int
	registered       int
	pollsPerSecond   float64
	liveSockets      int
	docSockets       int
	sockets          []mixSocketPlan
	spans            map[string]int
	projects         []string
	spanCum          []int
	holes            map[string][]*mixHoleDraw
	issueRead        *mixHoleDraw
	issueItems       *mixItemDraw
	referenced       []mixReferenced
	sized            map[string]*mixSizedDraw
	sizedDraws       []sizedReadDraw
	itemDraws        []routeItemDraw
	writtenIssues    []string
	createTargets    map[string][]copyWriteTarget
	pools            mixPools
	listText         mixListText
	listed           func(name string, rows int, took time.Duration)
	questionFallback []mixSourceRef
	pin              int
	credentials      mixCredentials
	edits            *mixEditWalks
}

func (s *mixSetup) mode() string {
	if s.opt.createProject != "" {
		return mixModeOneProjectCreates
	}
	return mixModeOriginal
}

func readMixFile(path string) (mixDocument, string, error) {
	return readCompleteMix("-mix", path)
}

func readCompleteMix(flag, path string) (mixDocument, string, error) {
	var doc mixDocument
	b, err := os.ReadFile(path)
	if err != nil {
		return doc, "", fmt.Errorf("%s: %w", flag, err)
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return doc, "", fmt.Errorf("%s %s: %w", flag, path, err)
	}
	switch {
	case doc.JudgedFrom != "":
		return doc, "", fmt.Errorf("%s %s is the judge's copy of a mix, which holds none of its keys; give the file whose SHA-256 is %s", flag, path, doc.JudgedFrom)
	case doc.Schema != mixSchema && doc.Schema != mixAgentsSchema:
		return doc, "", fmt.Errorf("%s %s has schema %d; this loadgen reads schema %d, a day's capture, and schema %d, a load by agents", flag, path, doc.Schema, mixSchema, mixAgentsSchema)
	case (doc.Schema == mixAgentsSchema) != (doc.Agents != nil):
		return doc, "", fmt.Errorf("%s %s has schema %d; a file holds the block agents where its schema is %d, and only there", flag, path, doc.Schema, mixAgentsSchema)
	case doc.FamiliesVersion != familiesVersion:
		return doc, "", fmt.Errorf("%s %s was classed by families version %d; this loadgen's is %d", flag, path, doc.FamiliesVersion, familiesVersion)
	case !doc.Source.Complete:
		return doc, "", fmt.Errorf("%s %s is not complete (source.complete false): a page of its sample was not read, or its lines are far from the request counter", flag, path)
	case doc.Agents != nil:
		if err := doc.checkAgents(); err != nil {
			return doc, "", fmt.Errorf("%s %s: %w", flag, path, err)
		}
	}
	return doc, sha256Hex(b), nil
}

func readCopyRecordPath(path string) (copyRecord, string, error) {
	var rec copyRecord
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, "", fmt.Errorf("-copy: %w", err)
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		return rec, "", fmt.Errorf("-copy %s: %w", path, err)
	}
	switch {
	case rec.Schema != copySchema:
		return rec, "", fmt.Errorf("-copy %s has schema %d; this loadgen reads schema %d", path, rec.Schema, copySchema)
	case rec.Multiple < 1:
		return rec, "", fmt.Errorf("-copy %s has multiple %d", path, rec.Multiple)
	case len(rec.ProjectSpans) == 0:
		return rec, "", fmt.Errorf("-copy %s names no project span", path)
	}
	return rec, sha256Hex(b), nil
}

func newMixSetup(o mixReplayOptions, pools mixPools) (*mixSetup, error) {
	doc, mixSHA, err := readMixFile(o.mixPath)
	if err != nil {
		return nil, err
	}
	rec, copySHA, err := readCopyRecordPath(o.copyPath)
	if err != nil {
		return nil, err
	}
	if o.searchProfilePath != "" && o.searchProfile == nil {
		if o.searchProfile, err = readSearchProfile(o.searchProfilePath); err != nil {
			return nil, err
		}
	}
	if o.topUpPath != "" && o.topUp == nil {
		if o.topUp, err = readMixTopUp(o.topUpPath); err != nil {
			return nil, err
		}
	}
	if o.itemsPath != "" && o.items == nil {
		if o.items, err = readMixItems(o.itemsPath); err != nil {
			return nil, err
		}
	}
	// The run reads this file only once its servers are up, so the plan is what refuses a broken one early.
	if o.agentSessionsPath != "" {
		if _, err := readAgentSessions(o.agentSessionsPath, o.multiple()); err != nil {
			return nil, err
		}
	}
	if o.editDocumentsPath != "" && o.editDocuments == nil {
		if o.editDocuments, err = readEditDocuments(o.editDocumentsPath); err != nil {
			return nil, err
		}
	}
	s, err := planMixSetup(o, doc, mixSHA, rec, copySHA, pools)
	if err != nil || pools.dry {
		return s, err
	}
	if s.credentials, err = readMixCredentials(o); err != nil {
		return nil, err
	}
	if err := s.credentialGaps(s.credentials); err != nil {
		return nil, err
	}
	return s, nil
}

func planMixSetup(o mixReplayOptions, doc mixDocument, mixSHA string, rec copyRecord, copySHA string, pools mixPools) (*mixSetup, error) {
	hour, err := parseMixHour(o.hour)
	if err != nil {
		return nil, err
	}
	if in := o.schedule; in != nil {
		if err := in.checkDay(doc); err != nil {
			return nil, err
		}
	}
	if err := doc.checkShare(o.share); err != nil {
		return nil, err
	}
	if doc.Agents != nil {
		if hour, err = doc.Agents.checkReplay(o); err != nil {
			return nil, err
		}
	}
	if o.phaseCopies > rec.Multiple {
		return nil, fmt.Errorf("-phase-copies %d is above the copy's multiple %d: copy k of a write goes to replica k of its item", o.phaseCopies, rec.Multiple)
	}
	s := &mixSetup{opt: o, doc: doc, copy: rec, mixSHA: mixSHA, copySHA: copySHA, hour: hour,
		spans: map[string]int{}, holes: map[string][]*mixHoleDraw{}, createTargets: map[string][]copyWriteTarget{}, pools: pools}
	for _, span := range rec.ProjectSpans {
		if span.Issues > 0 {
			s.spans[span.Project] = span.Issues
		}
	}
	s.projects = sortedKeys(s.spans)
	total := 0
	for _, p := range s.projects {
		total += s.spans[p]
		s.spanCum = append(s.spanCum, total)
	}
	for _, t := range rec.WriteTargets.Targets {
		s.createTargets[t.EventType] = append(s.createTargets[t.EventType], t)
	}
	changes, err := parseMixChanges(o.changes)
	if err != nil {
		return nil, err
	}
	if err := s.planLoad(changes); err != nil {
		return nil, err
	}
	s.tenfold = tenfoldOf(s.offeredEntries())
	if hour == -2 {
		s.hour = s.tenfold.Hour
		if err := s.planLoad(changes); err != nil {
			return nil, err
		}
	}
	if err := s.applyTopUp(); err != nil {
		return nil, err
	}
	if o.rosterSessionsPath != "" {
		rec, err := readRosterSessions(o.rosterSessionsPath)
		if err != nil {
			return nil, err
		}
		if rec.Registered != s.registered || rec.Added != s.sessions-s.registered {
			return nil, fmt.Errorf("-roster-sessions gives %d registered and %d added ids; the replay schedules %d registered and %d added: use the file made for this step's session multiples", rec.Registered, rec.Added, s.registered, s.sessions-s.registered)
		}
		s.opt.rosterIDs = slices.Concat(rec.RegisteredIDs, rec.IDs)
	}
	s.changes = changes
	if err := s.planOneProject(); err != nil {
		return nil, err
	}
	if in := o.schedule; in != nil {
		if err := in.checkHour(o.hour, s.hour); err != nil {
			return nil, err
		}
	}
	if in := o.items; in != nil {
		if err := in.checkHour(doc, s.hour); err != nil {
			return nil, err
		}
	}
	if in := o.editDocuments; in != nil {
		if err := in.checkMix(doc, s.hour, o.editDocumentsAnyHour); err != nil {
			return nil, err
		}
	}
	var refused []string
	if doc.Agents != nil && o.only == "" {
		for _, r := range doc.Routes {
			if r.Family == familyNone && r.RequestsPerDay > mixRefuseAbove {
				refused = append(refused, fmt.Sprintf("%s (%.0f a day): %s", mixEntryName(r.Method, r.Route, ""), r.RequestsPerDay, mixNoWorkloadRoute))
			}
		}
	}
	kept := s.entries[:0]
	for _, e := range s.entries {
		e.finish()
		if o.only != "" && e.Name != o.only {
			kept = append(kept, e)
			continue
		}
		if why := s.gap(e); why != "" {
			perDay := e.total * mixDay.Seconds()
			if e.source != nil {
				perDay = e.source.RequestsPerDay
			}
			if perDay > mixRefuseAbove || e.oneProject {
				refused = append(refused, fmt.Sprintf("%s (%.0f a day): %s", e.Name, perDay, why))
			} else {
				s.leftOut = append(s.leftOut, mixLeftOut{Name: e.Name, RequestsPerDay: perDay, Why: why})
			}
			continue
		}
		kept = append(kept, e)
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("the mix holds routes the replay cannot send:\n  %s", strings.Join(refused, "\n  "))
	}
	s.entries = kept
	for _, e := range s.openings() {
		e.finish()
	}
	if o.only != "" {
		var only *mixEntry
		for _, e := range s.entries {
			if e.Name == o.only {
				only = e
			}
		}
		if only == nil {
			names := make([]string, len(s.entries))
			for i, e := range s.entries {
				names[i] = e.Name
			}
			return nil, fmt.Errorf("-mix-only %q is no entry of the mix; its entries are %s", o.only, strings.Join(names, ", "))
		}
		s.entries = []*mixEntry{only}
		s.pollsPerSecond = 0
		if only.poll {
			s.pollsPerSecond = only.total
		}
	}
	if o.only != "" || o.phaseCopies > 0 {
		s.liveSockets, s.docSockets, s.liveOpens, s.docOpens, s.sockets = 0, 0, nil, nil, nil
	}
	for _, key := range sortedKeys(s.pools.sources) {
		if len(s.pools.sources[key]) > 0 {
			s.questionFallback = s.pools.sources[key]
			break
		}
	}
	s.planHoles()
	return s, nil
}

func parseMixChanges(texts []string) ([]mixChange, error) {
	changes := make([]mixChange, 0, len(texts))
	for _, text := range texts {
		c, err := parseMixChange(text)
		if err != nil {
			return nil, err
		}
		changes = append(changes, c)
	}
	return changes, nil
}

func (s *mixSetup) planLoad(changes []mixChange) error {
	s.entries, s.liveOpens, s.docOpens, s.leftOut, s.sockets = nil, nil, nil, nil, nil
	s.planPopulations()
	s.planEntries()
	for _, c := range changes {
		if err := s.apply(c); err != nil {
			return err
		}
	}
	s.planCloses()
	return nil
}

func busiestHour(h mixHours) int {
	best := 0
	for i, n := range h {
		if n > h[best] {
			best = i
		}
	}
	return best
}

type mixTenfold struct {
	Hour      int     `json:"hour"`
	PerSecond float64 `json:"per_second"`
}

func tenfoldOf(offered []*mixEntry) mixTenfold {
	var hours mixHours
	for _, e := range offered {
		for h, n := range e.perHour {
			hours[h] += n
		}
	}
	busiest := busiestHour(hours)
	return mixTenfold{Hour: busiest, PerSecond: hours[busiest] / time.Hour.Seconds()}
}

func (s *mixSetup) offeredEntries() []*mixEntry {
	var out []*mixEntry
	for _, e := range s.entries {
		if !e.oneProject && (s.opt.only == "" || e.Name == s.opt.only) && s.gap(e) == "" {
			out = append(out, e)
		}
	}
	if s.opt.only == "" {
		out = append(out, s.openings()...)
	}
	return out
}

// openings are the entries whose requests are sockets that the replay opens in the window, each in
// place of the one that has stood the longest: a page that is opened again, or another document.
func (s *mixSetup) openings() []*mixEntry {
	return slices.DeleteFunc([]*mixEntry{s.liveOpens, s.docOpens}, func(e *mixEntry) bool { return e == nil })
}

func (s *mixSetup) recorded() []*mixEntry {
	return append(slices.Clip(s.entries), s.openings()...)
}

func (s *mixSetup) perSecond(perDay float64, perHour mixHours) float64 {
	if s.hour < 0 {
		return perDay / mixDay.Seconds()
	}
	return perHour[s.hour] / time.Hour.Seconds()
}

func (s *mixSetup) sessionStat() mixSessionStat {
	if s.hour < 0 {
		return s.doc.Sessions.Day
	}
	return s.doc.Sessions.Hours[s.hour]
}

func (s *mixSetup) socketsOf(route string) int {
	for _, sock := range s.doc.Sockets {
		if sock.Route == route {
			return int(math.Round(sock.MeanConcurrent * s.opt.sessions))
		}
	}
	return 0
}

const mixDocSocketRoute = "/ws/doc/{room}"

func (s *mixSetup) heldSockets(route string) (int, bool) {
	switch route {
	case accesslog.LiveSocketRoute:
		return s.liveSockets, true
	case mixDocSocketRoute:
		return s.docSockets, true
	}
	return 0, false
}

type mixSocketPlan struct {
	Method         string      `json:"method"`
	Route          string      `json:"route"`
	Family         routeFamily `json:"family"`
	Kind           routeKind   `json:"kind"`
	Sockets        int         `json:"sockets"`
	RequestsPerDay float64     `json:"requests_per_day"`
}

func (s *mixSetup) planPopulations() {
	peak := s.doc.Sessions.Day.Peak
	if s.opt.hour != mixHourDay && s.opt.hour != mixHourPeak {
		peak = s.doc.Sessions.Hours[s.hour].Peak
	}
	s.sessions = int(math.Round(peak * s.opt.sessions))
	s.registered = int(math.Round(peak * cmp.Or(s.opt.registered, s.opt.sessions)))
	if a := s.doc.Agents; a != nil {
		s.registered = a.Registered
	}
	s.pollsPerSecond = s.sessionStat().AnswersPollsPerSecond * s.opt.multiple()
	s.liveSockets = s.socketsOf(accesslog.LiveSocketRoute)
	s.docSockets = s.socketsOf(mixDocSocketRoute)
}

func (s *mixSetup) planEntries() {
	var pollRoutes []*mixRoute
	var pollRequests float64
	for i := range s.doc.Routes {
		r := &s.doc.Routes[i]
		name := mixEntryName(r.Method, r.Route, "")
		switch r.Family {
		case familyNone:
			s.leftOut = append(s.leftOut, mixLeftOut{Name: name, RequestsPerDay: r.RequestsPerDay, Why: mixNoWorkloadRoute})
			continue
		case familyWebsockets:
			if n, held := s.heldSockets(r.Route); held {
				opens := &mixEntry{Name: name, Method: r.Method, Route: r.Route, Family: r.Family, Kind: r.Kind,
					rates:  map[string]float64{mixPersonKind: s.perSecond(r.RequestsPerDay, r.RequestsPerHour) * s.opt.multiple()},
					perDay: r.RequestsPerDay, perHour: r.RequestsPerHour, source: r}
				switch {
				case n == 0:
					s.leftOut = append(s.leftOut, mixLeftOut{Name: name, RequestsPerDay: r.RequestsPerDay,
						Why: "the replay holds none of its sockets: the mix's mean concurrent sockets times -session-multiple round to none"})
				case r.Route == accesslog.LiveSocketRoute:
					s.liveOpens = opens
				default:
					s.docOpens = opens
					s.sockets = append(s.sockets, mixSocketPlan{Method: r.Method, Route: r.Route, Family: r.Family, Kind: r.Kind,
						Sockets: n, RequestsPerDay: r.RequestsPerDay})
				}
				continue
			}
		case familyAnswersPoll:
			pollRoutes = append(pollRoutes, r)
			pollRequests += s.perSecond(r.RequestsPerDay, r.RequestsPerHour)
			continue
		}
		s.addRouteEntries(r)
	}
	for _, r := range pollRoutes {
		share := 1 / float64(len(pollRoutes))
		if pollRequests > 0 {
			share = s.perSecond(r.RequestsPerDay, r.RequestsPerHour) / pollRequests
		}
		e := s.addEntry(r, "", s.pollsPerSecond*share, r.RequestsPerDay, r.RequestsPerHour)
		e.poll = true
	}
}

func (s *mixSetup) addEntry(r *mixRoute, query string, rate, perDay float64, perHour mixHours) *mixEntry {
	e := &mixEntry{Name: mixEntryName(r.Method, r.Route, query), Method: r.Method, Route: r.Route, Query: query,
		Family: r.Family, Kind: r.Kind, rates: map[string]float64{}, perDay: perDay, perHour: perHour, source: r,
		callerDays: map[string]float64{}, callerHours: map[string]mixHours{}}
	for kind, share := range callerShares(r) {
		e.rates[kind] = rate * share
		e.callerDays[kind] = perDay * share
		var hours mixHours
		for h, n := range perHour {
			hours[h] = n * share
		}
		e.callerHours[kind] = hours
	}
	s.entries = append(s.entries, e)
	return e
}

func callerShares(r *mixRoute) map[string]float64 {
	var sum float64
	for _, n := range r.CallerKinds {
		sum += n
	}
	if sum <= 0 {
		return map[string]float64{accesslog.KindSession: 1}
	}
	out := map[string]float64{}
	for kind, n := range r.CallerKinds {
		if n > 0 {
			out[kind] = n / sum
		}
	}
	return out
}

func (s *mixSetup) entry(name string) *mixEntry {
	for _, e := range s.entries {
		if e.Name == name {
			return e
		}
	}
	return nil
}

func (s *mixSetup) gap(e *mixEntry) string {
	var why []string
	if e.Family == familyWebsockets {
		why = append(why, "the replay opens no socket of this route")
	}
	mount := e.Method + " " + e.Route
	q := mixReadQueries[mount]
	correlation := entryCorrelationOf(e.Method, e.Route)
	for _, hole := range routeHoles(e.Route) {
		if e.poll && hole == "session_id" {
			continue
		}
		res, table := holeResolver(e.Route, hole)
		switch res {
		case "":
			why = append(why, fmt.Sprintf("its placeholder {%s} has no resolver", hole))
		case resolveUUID:
			if how, none := table.held(); how == "" {
				why = append(why, fmt.Sprintf("its {%s} names %s", hole, none))
			} else if !correlation.fills(hole) && redactedHole(e.source, hole) {
				why = append(why, fmt.Sprintf("its {%s} values are placeholders the mix redacted, which name no row of %s", hole, table.Table))
			}
		}
	}
	if e.Kind == kindRead && len(q.Subject) > 0 && q.Query == "" {
		why = append(why, fmt.Sprintf("its query names what it reads (%s), and the replay builds no such query", strings.Join(q.Subject, ", ")))
	}
	if s.pools.read {
		why = append(why, s.pools.readItemGaps(e, correlation)...)
		owners, project := s.docOwners(e.Route)
		if s.seeded() && correlation == correlateNone {
			for _, hole := range routeHoles(e.Route) {
				if res, _ := holeResolver(e.Route, hole); res == resolveUUID {
					table := mixPlainIDTable(e.Route, hole)
					if len(s.pools.ids[table.pool()]) == 0 {
						why = append(why, fmt.Sprintf("its {%s} names a row of %s, and the copy holds none", hole, table.pool()))
					}
				}
			}
		}
		switch _, table := holeResolver(e.Route, "id"); {
		case correlation == correlateHandoffs && len(s.pools.handoffIssues) == 0:
			whose := "an issue the mix names"
			if s.seeded() {
				whose = "the seed's issues"
			}
			why = append(why, "its query names handoffs of its issue, and the copy holds none of "+whose)
		case correlation == correlateDoc && !slices.Contains(routeHoles(e.Route), "key"):
			why = append(why, "its {slug} names a file of a conversation, and the replay draws none")
		case correlation == correlateDoc && len(owners) == 0:
			owner := "issue"
			if project {
				owner = "project"
			}
			whose := "the " + owner + "s the mix names"
			if s.seeded() {
				whose = "the seed's " + owner + "s"
			}
			why = append(why, fmt.Sprintf("its {slug} names a document of its %s, and the copy holds none of %s", owner, whose))
		case correlation == correlateChange && len(s.pools.changePairs) == 0:
			why = append(why, "its query names two versions of its document, and the copy holds no document of two versions")
		case correlation == correlateOwned && len(s.pools.owned[table.pool()]) == 0:
			why = append(why, fmt.Sprintf("its {id} names a row of %s, each part of one issue, and the copy holds none", table.pool()))
		case correlation == correlateTarget && s.pools.targets[mount] == nil:
			why = append(why, fmt.Sprintf("it writes to %s, and the copy holds none", mixTargetSpecs[mount].what))
		case mixUploads[mount] && len(s.pools.uploadSizes) == 0:
			of, from, to := s.uploadWindow()
			why = append(why, fmt.Sprintf("its file takes the size of an upload of %s, and the copy holds no file version made from %s to %s (%s)",
				mixUploadsWords[of], from.Format(time.RFC3339), to.Format(time.RFC3339), s.uploadsWhy(of)))
		case mount == "POST /api/v1/deploys" && len(s.pools.deployPairs) == 0:
			why = append(why, "its body names a repository and program that was deployed, and the copy holds no deploy")
		}
	}
	if e.Kind == kindWrite {
		if mixBodyGens[mount] == nil {
			why = append(why, "the write has no body generator")
		}
		if typ, ok := mixBodyTargets[mount]; ok && len(s.createTargets[typ]) == 0 {
			why = append(why, fmt.Sprintf("its body names its target, and copy.json's write_targets hold no %s", typ))
		}
	}
	return strings.Join(why, "; ")
}

func (s *mixSetup) seeded() bool { return s.copy.Source.Kind == copySourceSeed }

func (s *mixSetup) heldDay() (of string, from, to time.Time) {
	of, from, to = mixUploadsOfDay, s.doc.Source.From, s.doc.Source.To
	if recovery := s.copy.Clone.RecoveryPoint; !recovery.IsZero() && to.After(recovery) {
		of = mixUploadsOfLastFullDay
		from, to = lastFullDay(recovery)
	}
	shift := time.Duration(s.copy.TimeShiftSeconds * float64(time.Second))
	return of, from.Add(shift), to.Add(shift)
}

func (s *mixSetup) uploadWindow() (of string, from, to time.Time) {
	if !s.seeded() {
		return s.heldDay()
	}
	shift := time.Duration(s.copy.TimeShiftSeconds * float64(time.Second))
	return mixUploadsOfSeed, s.copy.WriteTargets.From.Add(shift), s.copy.WriteTargets.To.Add(shift)
}

func (s *mixSetup) uploadsWhy(of string) string {
	recovery := s.copy.Clone.RecoveryPoint.UTC()
	mixsDay := fmt.Sprintf("the mix's day, %s to %s,", s.doc.Source.From.UTC().Format(time.RFC3339), s.doc.Source.To.UTC().Format(time.RFC3339))
	switch {
	case of == mixUploadsOfSeed:
		return "the copy is of a seed, which holds no upload of the mix's day"
	case of == mixUploadsOfLastFullDay:
		day, _ := lastFullDay(recovery)
		return fmt.Sprintf("%s does not end by the copy's recovery point %s, and the last full UTC day before that is %s",
			mixsDay, recovery.Format(time.RFC3339), day.Format(time.DateOnly))
	case recovery.IsZero():
		return copyRecordFile + " names no recovery point to compare the mix's day with"
	}
	return fmt.Sprintf("%s ends by the copy's recovery point %s", mixsDay, recovery.Format(time.RFC3339))
}

func mixRouteGaps(doc mixDocument, rec copyRecord) []string {
	s := &mixSetup{opt: mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay}, doc: doc, copy: rec, hour: -1,
		createTargets: map[string][]copyWriteTarget{}, pools: mixPools{dry: true}}
	for _, t := range rec.WriteTargets.Targets {
		s.createTargets[t.EventType] = append(s.createTargets[t.EventType], t)
	}
	s.planPopulations()
	s.planEntries()
	var out []string
	for _, e := range s.entries {
		if e.source.RequestsPerDay <= mixRefuseAbove {
			continue
		}
		if why := s.gap(e); why != "" {
			out = append(out, e.Name+": "+why)
		}
	}
	return out
}
