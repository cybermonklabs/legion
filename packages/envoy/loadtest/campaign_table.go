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
)

// shapeTable is the campaign's shape table: each candidate shape, each case's ladder of larger tiers
// of production's series the decision adds one at a time when every shape of the case has failed,
// with each tier's disk limits, and the Dispatch fleet each run serves with.
type shapeTable struct {
	Shapes           []tableShape               `json:"shapes"`
	Ladders          map[shapeCase][]string     `json:"ladders"`
	LadderDiskLimits map[string]tableDiskLimits `json:"ladder_disk_limits,omitempty"`
	Fleet            tableFleet                 `json:"fleet"`
}

// tableShape is one candidate shape: its case, its meaning layout and the copy its clones come
// from (the prepared copy, the A′ copy, or a copy derive moves onto another disk), the instance
// settings each clone is set to, its disk's limits, the prewarm scope and the Dispatch settings
// its server runs with, and the restarts of a first run's prewarm steps.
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
	tableDiskLimits
}

// tableDiskLimits are a shape's disk limits as Cloud SQL's storage-options page gives them for its
// disk type, size and machine: the read IOPS and MiB/s the disk allows, and the regional write
// IOPS and MiB/s, which the judge holds each run to; and the page they come from.
type tableDiskLimits struct {
	ReadLimitIOPS    float64 `json:"read_limit_iops"`
	ReadLimitMiBps   float64 `json:"read_limit_mibps"`
	WriteLimitIOPS   float64 `json:"write_limit_iops"`
	WriteLimitMiBps  float64 `json:"write_limit_mibps"`
	DiskLimitsSource string  `json:"disk_limits_source"`
}

// tableDiskLimitFields are the fields of a set of disk limits, each required.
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

// tableDerive is the move derive makes of the prepared copy for a derived shape: the tier and the
// disk it sets the clone to.
type tableDerive struct {
	Tier            string `json:"tier"`
	DiskType        string `json:"disk_type"`
	IOPS            int64  `json:"iops,omitempty"`
	ThroughputMiBps int64  `json:"throughput_mibps,omitempty"`
}

// tableFleet is the Dispatch fleet a run serves with: up's flags of its Deployments, and how many
// runs fit at once in the namespace's quota beside it. Larger is the fleet a run void for a
// Dispatch server's CPU runs again on, once.
type tableFleet struct {
	Name   string      `json:"name"`
	Args   []string    `json:"args"`
	Places int         `json:"places"`
	Larger *tableFleet `json:"larger,omitempty"`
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

	// tableShapeRequired are the fields every shape names; iops and throughput_mibps are required on
	// Hyperdisk alone, and derive on a derived shape alone.
	tableShapeRequired = []string{"name", "case", "layout", "copy", "tier", "edition", "disk_type", "storage_gb", "scope", "dispatch_env", "restarts"}

	// tableFleetFlags are up's flags that size the Dispatch fleet, each taking a value.
	tableFleetFlags = []string{"--layout", "--dispatch-memory", "--api-replicas", "--api-cpu", "--api-memory", "--api-pools",
		"--worker-replicas", "--worker-cpu", "--worker-memory", "--worker-pools"}

	tableShapeName = regexp.MustCompile(`^[a-z][-a-z0-9]{0,23}$`)
	tableEnvName   = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	tableTierN     = regexp.MustCompile(`^db-custom-(?:N4-)?([1-9][0-9]*)-[1-9][0-9]*$`)
	tableTierPerf  = regexp.MustCompile(`^db-perf-optimized-N-([1-9][0-9]*)$`)
)

// tablePrewarmScopeEnv is the Dispatch setting a shape's scope sets; the table gives it as scope, so
// a shape's dispatch_env may not.
const tablePrewarmScopeEnv = "DISPATCH_MEANING_PREWARM_SCOPE"

// tablePrewarmSessionsEnv is the Dispatch setting a first run's restart carries, which the
// campaign computes from the shape's disk; a shape's restarts may not set it.
const tablePrewarmSessionsEnv = "DISPATCH_MEANING_PREWARM_SESSIONS"

// tierVCPUs is the vCPU count a Cloud SQL tier names: db-custom-<N>-<MiB>, its N4 form, or
// db-perf-optimized-N-<N>.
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

// readShapeTable reads and checks the table at path, refusing a missing field, an unknown field
// and an unknown value by name.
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

// readTableDiskLimits reads one set of disk limits, refusing a missing or unknown field by name.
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

// strictJSON decodes b into v, refusing a field v does not name.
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
	case s.DataCacheGB < 0:
		return s, fmt.Errorf("%s's data_cache_gb %d is below 0", who, s.DataCacheGB)
	case s.DataCacheGB > 0 && s.Edition != tableEditionEnterprisePlus:
		return s, fmt.Errorf("%s's data_cache_gb %d: a data cache is Enterprise Plus's alone, not %s's", who, s.DataCacheGB, s.Edition)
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
		}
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
		}
		seen[r] = true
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

// checkTableDisk holds a disk's IOPS and throughput to its type: Hyperdisk Balanced is provisioned
// with both, and PD-SSD with neither.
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
	case len(f.Args)%2 != 0:
		return f, fmt.Errorf("the shape table's %s's args are not flag and value pairs", who)
	}
	for i := 0; i < len(f.Args); i += 2 {
		if !slices.Contains(tableFleetFlags, f.Args[i]) {
			return f, fmt.Errorf("the shape table's %s's args give %s, which is not one of the fleet's flags (%s)", who, f.Args[i], strings.Join(tableFleetFlags, ", "))
		}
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

// checkCopies holds the shapes to the copies they clone: one disk size on every shape, and one disk
// of each copy for the shapes that clone it, since a fast clone keeps its copy's disk.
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

// shape is the table's shape named name.
func (t shapeTable) shape(name string) (tableShape, bool) {
	i := slices.IndexFunc(t.Shapes, func(s tableShape) bool { return s.Name == name })
	if i < 0 {
		return tableShape{}, false
	}
	return t.Shapes[i], true
}

// ladderName is the name a case's ladder tier of vcpus runs as: one tier is a shape of each case.
func ladderName(c shapeCase, vcpus int) string {
	return fmt.Sprintf("%s-%d", c, vcpus)
}

// ladderShape is a case's ladder tier as a shape: production's series on PD-SSD, so the case's first
// Enterprise shape that clones the prepared copy on PD-SSD, with its tier set to tier and the tier's
// disk limits, named <case>-<vCPUs>.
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
	s.Name, s.Tier, s.tableDiskLimits = ladderName(c, vcpus), tier, limits
	s.DispatchEnv = maps.Clone(s.DispatchEnv)
	s.Restarts = slices.Clone(s.Restarts)
	return s, nil
}

// ladderRun is the ladder shape a run of name runs, where name is one of a case's ladder tiers.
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

// ladderNames are the names of every case's ladder tiers.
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
