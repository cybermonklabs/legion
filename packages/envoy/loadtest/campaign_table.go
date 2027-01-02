package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type shapeTable struct {
	Shapes           []tableShape               `json:"shapes"`
	Ladders          map[shapeCase][]string     `json:"ladders"`
	LadderDiskLimits map[string]tableDiskLimits `json:"ladder_disk_limits,omitempty"`
	Fleet            tableFleet                 `json:"fleet"`
}

type tableShape struct {
	Name            string            `json:"name"`
	Case            shapeCase         `json:"case"`
	Layout          string            `json:"layout"`
	Copy            string            `json:"copy"`
	Tier            string            `json:"tier"`
	Edition         string            `json:"edition"`
	DiskType        string            `json:"disk_type"`
	StorageGB       int64             `json:"storage_gb"`
	IOPS            int64             `json:"iops,omitempty"`
	ThroughputMiBps int64             `json:"throughput_mibps,omitempty"`
	DataCacheGB     int64             `json:"data_cache_gb,omitempty"`
	Scope           string            `json:"scope"`
	DispatchEnv     map[string]string `json:"dispatch_env"`
	Restarts        []string          `json:"restarts"`
	Derive          *tableDerive      `json:"derive,omitempty"`
	RateMultiple    float64           `json:"rate_multiple,omitempty"`
	RunLife         campaignDuration  `json:"run_life,omitempty"`
	SearchWarmBytes int64             `json:"search_pages_warm_bytes,omitempty"`
	LaterSteps      []shapeRunKind    `json:"later_steps,omitempty"`
	LastRestart     string            `json:"second_run_last_restart,omitempty"`
	OnWord          bool              `json:"on_word,omitempty"`
	FleetArgs       []string          `json:"fleet_args,omitempty"`
	MaxConnections  int64             `json:"max_connections,omitempty"`
	tableDiskLimits
}

// takesLaterSteps is whether a run of this kind takes the steps after the judged hour, those of headroom and
// the restarts. Each first run does, unless the shape's later_steps names the kinds that do; a rerun and a
// ladder's run count as first runs there.
func (s tableShape) takesLaterSteps(kind shapeRunKind) bool {
	switch {
	case len(s.LaterSteps) == 0:
		return kind.firstSteps()
	case kind.firstSteps():
		kind = shapeKindFirst
	}
	return slices.Contains(s.LaterSteps, kind)
}

type tableRestart struct {
	ID, Item string
	// Last is whether the restart comes after the steps of the other hours too, and not before them.
	Last bool
}

// restartSteps are the shape's restarts with the ids of their steps.
func (s tableShape) restartSteps() []tableRestart {
	var steps []tableRestart
	nth := map[string]int{}
	for _, item := range s.Restarts {
		id, _, _ := strings.Cut(item, ":")
		if nth[id]++; nth[id] > 1 {
			id = fmt.Sprintf("%s-%d", id, nth[id])
		}
		steps = append(steps, tableRestart{ID: id, Item: item, Last: item == s.LastRestart})
	}
	return steps
}

// restartStepsOf are the restarts that a run of this kind takes.
func (s tableShape) restartStepsOf(kind shapeRunKind) []tableRestart {
	if !s.takesLaterSteps(kind) {
		return nil
	}
	return slices.DeleteFunc(s.restartSteps(), func(r tableRestart) bool { return r.Last && kind != shapeKindSecond })
}

// longestRun is the kind of run that holds an instance of the shape for the longest time.
func (s tableShape) longestRun() shapeRunKind {
	if s.takesLaterSteps(shapeKindFirst) && s.LastRestart == "" {
		return shapeKindFirst
	}
	return shapeKindSecond
}

type tableDiskLimits struct {
	ReadLimitIOPS    float64 `json:"read_limit_iops"`
	ReadLimitMiBps   float64 `json:"read_limit_mibps"`
	WriteLimitIOPS   float64 `json:"write_limit_iops"`
	WriteLimitMiBps  float64 `json:"write_limit_mibps"`
	DiskLimitsSource string  `json:"disk_limits_source"`
}

var tableDiskLimitFields = []string{"read_limit_iops", "read_limit_mibps", "write_limit_iops", "write_limit_mibps", "disk_limits_source"}

func (l tableDiskLimits) check(who string) error {
	for _, v := range []struct {
		field string
		value float64
	}{{"read_limit_iops", l.ReadLimitIOPS}, {"read_limit_mibps", l.ReadLimitMiBps}, {"write_limit_iops", l.WriteLimitIOPS}, {"write_limit_mibps", l.WriteLimitMiBps}} {
		if v.value <= 0 {
			return fmt.Errorf("%s's %s %g is not above 0", who, v.field, v.value)
		}
	}
	if !strings.HasPrefix(l.DiskLimitsSource, "https://") {
		return fmt.Errorf("%s's disk_limits_source %q is not the https address of the page its disk limits come from", who, l.DiskLimitsSource)
	}
	return nil
}

type tableDerive struct {
	Tier            string `json:"tier"`
	DiskType        string `json:"disk_type"`
	IOPS            int64  `json:"iops,omitempty"`
	ThroughputMiBps int64  `json:"throughput_mibps,omitempty"`
	AfterClones     bool   `json:"after_clones,omitempty"`
}

type tableFleet struct {
	Name   string   `json:"name"`
	Args   []string `json:"args"`
	Places int      `json:"places"`
	// Differences says how these servers differ from production's and why: each run's record and the
	// report carry it, since nothing else in them tells a chosen difference from a mistake.
	Differences []string    `json:"differences,omitempty"`
	Larger      *tableFleet `json:"larger,omitempty"`
}

const (
	tableCopyPrepared = "prepared"
	tableCopyAPrime   = "aprime"
	tableCopyDerived  = "derived"

	tableDiskPDSSD     = "PD_SSD"
	tableDiskHyperdisk = "HYPERDISK_BALANCED"

	tableEditionEnterprise     = "ENTERPRISE"
	tableEditionEnterprisePlus = "ENTERPRISE_PLUS"

	tableScopeRerank = "rerank"
)

var (
	tableLayouts  = []string{"A", "A'"}
	tableCopies   = []string{tableCopyPrepared, tableCopyAPrime, tableCopyDerived}
	tableEditions = []string{tableEditionEnterprise, tableEditionEnterprisePlus}
	tableDisks    = []string{tableDiskPDSSD, tableDiskHyperdisk}
	tableScopes   = []string{"graphs", tableScopeRerank}

	tableShapeRequired = []string{"name", "case", "layout", "copy", "tier", "edition", "disk_type", "storage_gb", "scope", "dispatch_env", "restarts"}

	tableFleetProxyFlags = []string{"--sql-proxy-cpu", "--sql-proxy-memory"}
	tableFleetFlags      = append([]string{"--layout", "--dispatch-replicas", "--dispatch-cpu", "--dispatch-memory", "--api-replicas", "--api-cpu", "--api-memory", "--api-pools",
		"--worker-replicas", "--worker-cpu", "--worker-memory", "--worker-pools"}, tableFleetProxyFlags...)

	tableShapeName = regexp.MustCompile(`^[a-z][-a-z0-9]{0,23}$`)
	tableEnvName   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	tableTierN     = regexp.MustCompile(`^db-custom-(?:N4-)?([1-9][0-9]*)-[1-9][0-9]*$`)
	tableTierPerf  = regexp.MustCompile(`^db-perf-optimized-N-([1-9][0-9]*)$`)
)

const (
	tableGraphBuildCPUsEnv    = "DISPATCH_MEANING_GRAPH_BUILD_CPUS"
	tableGraphBuildMemoryEnv  = "DISPATCH_MEANING_GRAPH_BUILD_MEMORY"
	tableGraphBuildWorkersEnv = "DISPATCH_MEANING_GRAPH_BUILD_WORKERS"
	tablePrewarmScopeEnv      = "DISPATCH_MEANING_PREWARM_SCOPE"
	tablePrewarmSessionsEnv   = "DISPATCH_MEANING_PREWARM_SESSIONS"
	tableVectorArmsEnv        = "DISPATCH_MEANING_VECTOR_ARMS"
	tableVersionPassEnv       = "DISPATCH_VERSION_PASS"
	tableSearchPagesWarmEnv   = "DISPATCH_SEARCH_PAGES_WARM_BYTES"
)

var tableProductionEnv = []string{tableGraphBuildCPUsEnv, tableGraphBuildMemoryEnv,
	tableGraphBuildWorkersEnv, tablePrewarmScopeEnv, tablePrewarmSessionsEnv, tableVersionPassEnv, tableSearchPagesWarmEnv}

func tierVCPUs(tier string) (int, bool) {
	m := tableTierN.FindStringSubmatch(tier)
	if m == nil {
		m = tableTierPerf.FindStringSubmatch(tier)
	}
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

func tierMemoryMiB(tier string) (int64, bool) {
	if m := customTier.FindStringSubmatch(tier); m != nil {
		mib, err := strconv.ParseInt(m[3], 10, 64)
		return mib, err == nil
	}
	t, ok := perfOptimizedNTiers[tier]
	return int64(t.memoryGiB * 1024), ok
}

func readShapeTable(path string) (shapeTable, error) {
	var t shapeTable
	b, err := os.ReadFile(path)
	if err != nil {
		return t, fmt.Errorf("the shape table: %w", err)
	}
	var top struct {
		Shapes           []json.RawMessage          `json:"shapes"`
		Ladders          map[shapeCase][]string     `json:"ladders"`
		LadderDiskLimits map[string]json.RawMessage `json:"ladder_disk_limits"`
		Fleet            json.RawMessage            `json:"fleet"`
	}
	if err := strictJSON(b, &top); err != nil {
		return t, fmt.Errorf("the shape table %s: %w", path, err)
	}
	switch {
	case len(top.Shapes) == 0:
		return t, fmt.Errorf("the shape table %s names no shapes", path)
	case top.Ladders == nil:
		return t, fmt.Errorf("the shape table %s names no ladders: give each case's larger tiers in order, or [] for none", path)
	case top.Fleet == nil:
		return t, fmt.Errorf("the shape table %s names no fleet", path)
	}
	for i, raw := range top.Shapes {
		s, err := readTableShape(raw)
		if err != nil {
			return t, fmt.Errorf("the shape table's shape %d: %w", i+1, err)
		}
		if _, dup := t.shape(s.Name); dup {
			return t, fmt.Errorf("the shape table names %s twice", s.Name)
		}
		t.Shapes = append(t.Shapes, s)
	}
	t.Ladders = top.Ladders
	for c := range t.Ladders {
		if !slices.ContainsFunc(t.Shapes, func(s tableShape) bool { return s.Case == c }) {
			return t, fmt.Errorf("the shape table's ladders name the case %q, which no shape of the table has", c)
		}
	}
	t.LadderDiskLimits = map[string]tableDiskLimits{}
	for _, s := range t.Shapes {
		ladder, ok := t.Ladders[s.Case]
		if !ok {
			return t, fmt.Errorf("the shape table's ladders give the %s case no ladder: give its larger tiers in order, or [] for none", s.Case)
		}
		for i, tier := range ladder {
			vcpus, ok := tierVCPUs(tier)
			switch {
			case !ok:
				return t, fmt.Errorf("the shape table's %s ladder tier %q is not a Cloud SQL tier (db-custom-<vCPUs>-<MiB>)", s.Case, tier)
			case slices.Contains(ladder[:i], tier):
				return t, fmt.Errorf("the shape table's %s ladder names %s twice", s.Case, tier)
			}
			if _, dup := t.shape(ladderName(s.Case, vcpus)); dup {
				return t, fmt.Errorf("the shape table's %s ladder tier %s runs as %s, which is also a shape's name", s.Case, tier, ladderName(s.Case, vcpus))
			}
			raw, ok := top.LadderDiskLimits[tier]
			if !ok {
				return t, fmt.Errorf("the shape table's ladder_disk_limits names no disk limits of the ladder tier %s", tier)
			}
			limits, err := readTableDiskLimits(raw, "the ladder tier "+tier)
			if err != nil {
				return t, err
			}
			t.LadderDiskLimits[tier] = limits
		}
		if len(ladder) > 0 {
			if _, err := t.ladderShape(s.Case, ladder[0]); err != nil {
				return t, err
			}
		}
	}
	for tier := range top.LadderDiskLimits {
		if _, ok := t.LadderDiskLimits[tier]; !ok {
			return t, fmt.Errorf("the shape table's ladder_disk_limits names %s, which no ladder does", tier)
		}
	}
	if t.Fleet, err = readTableFleet(top.Fleet, "fleet", true); err != nil {
		return t, err
	}
	return t, t.checkCopies()
}

func readTableDiskLimits(raw json.RawMessage, who string) (tableDiskLimits, error) {
	var l tableDiskLimits
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return l, fmt.Errorf("%s's disk limits: %w", who, err)
	}
	for _, f := range tableDiskLimitFields {
		if _, ok := fields[f]; !ok {
			return l, fmt.Errorf("%s names no %s", who, f)
		}
	}
	if err := strictJSON(raw, &l); err != nil {
		return l, fmt.Errorf("%s's disk limits: %w", who, err)
	}
	return l, l.check(who)
}

func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}

func readTableShape(raw json.RawMessage) (tableShape, error) {
	var s tableShape
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return s, err
	}
	who := "(no name)"
	if err := json.Unmarshal(fields["name"], &s.Name); err == nil && s.Name != "" {
		who = s.Name
	}
	for _, f := range append(slices.Clone(tableShapeRequired), tableDiskLimitFields...) {
		if _, ok := fields[f]; !ok {
			return s, fmt.Errorf("%s names no %s", who, f)
		}
	}
	if err := strictJSON(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", who, err)
	}
	oneOf := func(field, v string, allowed []string) error {
		if !slices.Contains(allowed, v) {
			return fmt.Errorf("%s's %s %q is not %s", who, field, v, strings.Join(allowed, ", "))
		}
		return nil
	}
	if !tableShapeName.MatchString(s.Name) {
		return s, fmt.Errorf("the name %q is not lower-case letters, digits and '-', at most 24 characters, starting with a letter", s.Name)
	}
	for _, err := range []error{
		oneOf("case", string(s.Case), []string{string(shapeShared), string(shapeAlone)}),
		oneOf("layout", s.Layout, tableLayouts),
		oneOf("copy", s.Copy, tableCopies),
		oneOf("edition", s.Edition, tableEditions),
		oneOf("disk_type", s.DiskType, tableDisks),
		oneOf("scope", s.Scope, tableScopes),
	} {
		if err != nil {
			return s, err
		}
	}
	if _, ok := tierVCPUs(s.Tier); !ok {
		return s, fmt.Errorf("%s's tier %q is not a Cloud SQL tier (db-custom-<vCPUs>-<MiB>, db-custom-N4-<vCPUs>-<MiB> or db-perf-optimized-N-<vCPUs>)", who, s.Tier)
	}
	if _, ok := tierMemoryMiB(s.Tier); !ok {
		return s, fmt.Errorf("%s's tier %s has a memory the campaign does not know, from which it sets the meaning graph builds' memory", who, s.Tier)
	}
	if (s.Layout == "A'") != (s.Copy == tableCopyAPrime) {
		return s, fmt.Errorf("%s's layout %s and copy %s: the A' layout runs on the A' copy (aprime), and only it does", who, s.Layout, s.Copy)
	}
	if s.StorageGB < cloudSQLMinDiskGB {
		return s, fmt.Errorf("%s's storage_gb %d is below the %d GB Cloud SQL takes", who, s.StorageGB, cloudSQLMinDiskGB)
	}
	if err := checkTableDisk(who, s.DiskType, s.IOPS, s.ThroughputMiBps, fields); err != nil {
		return s, err
	}
	if err := s.tableDiskLimits.check(who); err != nil {
		return s, err
	}
	switch {
	case s.RateMultiple < 0:
		return s, fmt.Errorf("%s's rate_multiple %g is below 0", who, s.RateMultiple)
	case s.RunLife < 0:
		return s, fmt.Errorf("%s's run_life %s is below 0", who, time.Duration(s.RunLife))
	case s.MaxConnections < 0:
		return s, fmt.Errorf("%s's max_connections %d is below 0", who, s.MaxConnections)
	case s.SearchWarmBytes < 0:
		return s, fmt.Errorf("%s's search_pages_warm_bytes %d is below 0", who, s.SearchWarmBytes)
	case fields["later_steps"] != nil && (len(s.LaterSteps) == 0 || slices.ContainsFunc(s.LaterSteps, func(k shapeRunKind) bool { return k != shapeKindFirst && k != shapeKindSecond })):
		return s, fmt.Errorf("%s's later_steps %q is not a list of first, second or both: the runs that take the headroom and restart steps", who, s.LaterSteps)
	case s.DataCacheGB < 0:
		return s, fmt.Errorf("%s's data_cache_gb %d is below 0", who, s.DataCacheGB)
	case s.DataCacheGB > 0 && s.Edition != tableEditionEnterprisePlus:
		return s, fmt.Errorf("%s's data_cache_gb %d: a data cache is Enterprise Plus's alone, not %s's", who, s.DataCacheGB, s.Edition)
	}
	if err := checkFleetArgs(who+"'s fleet_args", s.FleetArgs); err != nil {
		return s, err
	}
	if s.DispatchEnv == nil {
		return s, fmt.Errorf("%s's dispatch_env is not an object of settings ({} for none)", who)
	}
	for name := range s.DispatchEnv {
		switch {
		case !tableEnvName.MatchString(name):
			return s, fmt.Errorf("%s's dispatch_env %q is not a setting's name (upper-case letters, digits and '_')", who, name)
		case name == tablePrewarmScopeEnv:
			return s, fmt.Errorf("%s's dispatch_env sets %s, which its scope sets", who, name)
		case slices.Contains(tableProductionEnv, name):
			return s, fmt.Errorf("%s's dispatch_env sets %s, which the campaign sets for the shape as production's deployment does", who, name)
		}
	}
	if arms := s.DispatchEnv[tableVectorArmsEnv]; arms != "on" && arms != "off" {
		return s, fmt.Errorf("%s's dispatch_env sets %s to %q, and not to on or off: it decides which graphs the server's searches read, so each shape names it", who, tableVectorArmsEnv, arms)
	}
	seen := map[string]bool{}
	for _, r := range s.Restarts {
		kind, setting, carries := strings.Cut(r, ":")
		name, _, named := strings.Cut(setting, "=")
		switch {
		case kind != "restart" && kind != "stop", carries && (!named || !tableEnvName.MatchString(name)):
			return s, fmt.Errorf("%s's restart %q is not restart, stop, restart:NAME=VALUE or stop:NAME=VALUE", who, r)
		case seen[r]:
			return s, fmt.Errorf("%s names the restart %q twice", who, r)
		case name == tablePrewarmSessionsEnv:
			return s, fmt.Errorf("%s's restart %q sets %s, which the campaign computes from the shape's disk", who, r, name)
		case name != tablePrewarmScopeEnv && slices.Contains(tableProductionEnv, name):
			return s, fmt.Errorf("%s's restart %q sets %s, which the campaign sets for the shape as production's deployment does", who, r, name)
		}
		seen[r] = true
	}
	if fields["second_run_last_restart"] != nil && (!s.takesLaterSteps(shapeKindSecond) || len(s.Restarts) == 0 || s.LastRestart != s.Restarts[len(s.Restarts)-1]) {
		return s, fmt.Errorf("%s's second_run_last_restart %q is not the last of its restarts %q, or its later_steps %q do not name second: the restart that the second run alone takes, after every other step",
			who, s.LastRestart, s.Restarts, s.LaterSteps)
	}
	_, hasDerive := fields["derive"]
	switch {
	case s.Copy == tableCopyDerived && !hasDerive:
		return s, fmt.Errorf("%s's copy is derived, and it names no derive: the tier and disk derive moves the prepared copy to", who)
	case s.Copy != tableCopyDerived && hasDerive:
		return s, fmt.Errorf("%s names a derive, and its copy is %s, not derived", who, s.Copy)
	case hasDerive:
		var d map[string]json.RawMessage
		if err := json.Unmarshal(fields["derive"], &d); err != nil {
			return s, fmt.Errorf("%s's derive: %w", who, err)
		}
		for _, f := range []string{"tier", "disk_type"} {
			if _, ok := d[f]; !ok {
				return s, fmt.Errorf("%s's derive names no %s", who, f)
			}
		}
		if _, ok := tierVCPUs(s.Derive.Tier); !ok {
			return s, fmt.Errorf("%s's derive tier %q is not a Cloud SQL tier", who, s.Derive.Tier)
		}
		if err := oneOf("derive disk_type", s.Derive.DiskType, tableDisks); err != nil {
			return s, err
		}
		if err := checkTableDisk(who+"'s derive", s.Derive.DiskType, s.Derive.IOPS, s.Derive.ThroughputMiBps, d); err != nil {
			return s, err
		}
		if s.Derive.DiskType != s.DiskType {
			return s, fmt.Errorf("%s's disk_type %s is not its derive's %s: a clone keeps its copy's disk", who, s.DiskType, s.Derive.DiskType)
		}
	}
	return s, nil
}

func checkTableDisk(who, disk string, iops, throughput int64, fields map[string]json.RawMessage) error {
	for _, f := range []string{"iops", "throughput_mibps"} {
		_, given := fields[f]
		switch {
		case disk == tableDiskHyperdisk && !given:
			return fmt.Errorf("%s names no %s, which %s is provisioned with", who, f, disk)
		case disk == tableDiskPDSSD && given:
			return fmt.Errorf("%s names %s, which %s is not provisioned with", who, f, disk)
		}
	}
	if disk == tableDiskHyperdisk && (iops <= 0 || throughput <= 0) {
		return fmt.Errorf("%s's iops %d and throughput_mibps %d must both be above 0", who, iops, throughput)
	}
	return nil
}

func checkFleetArgs(what string, args []string) error {
	if len(args)%2 != 0 {
		return fmt.Errorf("%s are not flag and value pairs", what)
	}
	for i := 0; i < len(args); i += 2 {
		if !slices.Contains(tableFleetFlags, args[i]) {
			return fmt.Errorf("%s give %s, which is not one of the fleet's flags (%s)", what, args[i], strings.Join(tableFleetFlags, ", "))
		}
	}
	return nil
}

func readTableFleet(raw json.RawMessage, who string, outer bool) (tableFleet, error) {
	var f tableFleet
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return f, fmt.Errorf("the shape table's %s: %w", who, err)
	}
	required := []string{"name", "args", "places"}
	if outer {
		required = append(required, "larger")
	} else if _, ok := fields["larger"]; ok {
		return f, fmt.Errorf("the shape table's %s names a larger fleet of its own: a run void for a server's CPU runs again once, on the larger fleet", who)
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return f, fmt.Errorf("the shape table's %s names no %s", who, name)
		}
	}
	if err := strictJSON(raw, &f); err != nil {
		return f, fmt.Errorf("the shape table's %s: %w", who, err)
	}
	switch {
	case f.Name == "":
		return f, fmt.Errorf("the shape table's %s has an empty name", who)
	case f.Places < 1 || f.Places > campaignMaxPlaces:
		return f, fmt.Errorf("the shape table's %s's places %d is not 1 to %d", who, f.Places, campaignMaxPlaces)
	}
	if err := checkFleetArgs("the shape table's "+who+"'s args", f.Args); err != nil {
		return f, err
	}
	if outer {
		larger, err := readTableFleet(fields["larger"], who+"'s larger", false)
		if err != nil {
			return f, err
		}
		f.Larger = &larger
	}
	return f, nil
}

func (t shapeTable) checkCopies() error {
	size := t.Shapes[0].StorageGB
	disks := map[string]tableShape{}
	for _, s := range t.Shapes {
		if s.StorageGB != size {
			return fmt.Errorf("the shape table gives %s storage_gb %d and %s %d: every shape's disk holds the copy at the multiple with 30%% free, one size", t.Shapes[0].Name, size, s.Name, s.StorageGB)
		}
		if s.Copy == tableCopyPrepared && s.DiskType != tableDiskPDSSD {
			return fmt.Errorf("the shape table's %s clones the prepared copy, which is on %s, onto %s: a fast clone keeps its copy's disk", s.Name, tableDiskPDSSD, s.DiskType)
		}
		key := s.Copy
		if s.Derive != nil {
			key = fmt.Sprintf("%s %+v", s.Copy, *s.Derive)
		}
		if first, ok := disks[key]; ok && (first.DiskType != s.DiskType || first.IOPS != s.IOPS || first.ThroughputMiBps != s.ThroughputMiBps) {
			return fmt.Errorf("the shape table's %s and %s clone one %s copy on different disks: a fast clone keeps its copy's disk", first.Name, s.Name, s.Copy)
		}
		disks[key] = s
	}
	return nil
}

// replayArgs is the campaign's replay arguments at the shape's own rate, where the table gives one.
func (s tableShape) replayArgs(args []string) []string {
	if s.RateMultiple == 0 {
		return args
	}
	return withArg(args, "--rate-multiple", strconv.FormatFloat(s.RateMultiple, 'f', -1, 64))
}

// fleetOf is the fleet f as it serves the shape's runs: the shape's fleet_args take the place of the same flags.
func (s tableShape) fleetOf(f tableFleet) tableFleet {
	for i := 0; i+1 < len(s.FleetArgs); i += 2 {
		f.Args = withArg(f.Args, s.FleetArgs[i], s.FleetArgs[i+1])
	}
	return f
}

// upArgs is the campaign's up arguments with the shape's own max_connections, where the table gives one.
func (s tableShape) upArgs(args []string) []string {
	if s.MaxConnections == 0 {
		return args
	}
	const name = "max_connections="
	value := name + strconv.FormatInt(s.MaxConnections, 10)
	for i := 1; i < len(args); i++ {
		if args[i-1] == "--flag" && strings.HasPrefix(args[i], name) {
			args = slices.Clone(args)
			args[i] = value
			return args
		}
	}
	return append(slices.Clone(args), "--flag", value)
}

func withArg(args []string, flag, value string) []string {
	args = slices.Clone(args)
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		args[i+1] = value
		return args
	}
	return append(args, flag, value)
}

func (t shapeTable) holds(c shapeCase) bool {
	return slices.ContainsFunc(t.Shapes, func(s tableShape) bool { return s.Case == c })
}

func (t shapeTable) shape(name string) (tableShape, bool) {
	i := slices.IndexFunc(t.Shapes, func(s tableShape) bool { return s.Name == name })
	if i < 0 {
		return tableShape{}, false
	}
	return t.Shapes[i], true
}

func ladderName(c shapeCase, vcpus int) string {
	return fmt.Sprintf("%s-%d", c, vcpus)
}

func (t shapeTable) ladderShape(c shapeCase, tier string) (tableShape, error) {
	i := slices.IndexFunc(t.Shapes, func(s tableShape) bool {
		return s.Case == c && s.Copy == tableCopyPrepared && s.DiskType == tableDiskPDSSD && s.Edition == tableEditionEnterprise
	})
	vcpus, ok := tierVCPUs(tier)
	switch {
	case i < 0:
		return tableShape{}, fmt.Errorf("the shape table's %s ladder tier %s needs a %s Enterprise shape that clones the prepared copy on PD_SSD, whose settings it takes", c, tier, c)
	case !ok:
		return tableShape{}, fmt.Errorf("the shape table's %s ladder tier %q is not a Cloud SQL tier", c, tier)
	}
	s := t.Shapes[i]
	limits, ok := t.LadderDiskLimits[tier]
	if !ok {
		return tableShape{}, fmt.Errorf("the shape table's ladder_disk_limits names no disk limits of the ladder tier %s", tier)
	}
	s.Name, s.Tier, s.tableDiskLimits, s.SearchWarmBytes = ladderName(c, vcpus), tier, limits, 0
	s.DispatchEnv = maps.Clone(s.DispatchEnv)
	s.Restarts = slices.Clone(s.Restarts)
	return s, nil
}

func (t shapeTable) ladderRun(name string) (tableShape, bool) {
	for _, c := range slices.Sorted(maps.Keys(t.Ladders)) {
		for _, tier := range t.Ladders[c] {
			if s, err := t.ladderShape(c, tier); err == nil && s.Name == name {
				return s, true
			}
		}
	}
	return tableShape{}, false
}

func (t shapeTable) ladderNames() []string {
	var names []string
	for _, c := range slices.Sorted(maps.Keys(t.Ladders)) {
		for _, tier := range t.Ladders[c] {
			if s, err := t.ladderShape(c, tier); err == nil {
				names = append(names, s.Name)
			}
		}
	}
	return names
}
