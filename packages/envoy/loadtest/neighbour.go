package main

// The neighbour load: Dispatch's production instance also serves the secrets broker's database and
// the Legion daemons' and other databases, so a run of a candidate shape carries their load beside
// the replay. The load is the harness's own: no statement or schema of those databases is replayed,
// and none of their rows or catalogues is read. loadgen neighbour-profile reads, from Cloud
// Monitoring in the issue pod, each group's CPU and block accesses in the replay's hour, and its
// size from each database's pg_database_size as INFRA's controller read it on production
// (neighbour_profile.go). In the run, loadgen neighbour-seed makes one test-owned database for each
// group, holding a table of the harness's own filled to the group's size (neighbour_seed.go), and
// loadgen neighbour-drive calibrates two scripts of the harness's own on the run's instance and
// drives them at the rates that meet both targets, beside the replay, writing neighbour.json
// (neighbour_drive.go, neighbour_compare.go). Back in the issue pod, loadgen neighbour-cpu reads the
// run's instance for each group's CPU and block accesses beside the targets (neighbour_cpu.go).

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// The two groups the neighbour load carries, as the price of a shape with Dispatch alone splits
// them: the broker's database, and the daemons' and every other database but Dispatch's.
const (
	neighbourGroupBroker  = "broker"
	neighbourGroupDaemons = "daemons"
)

// neighbourGroups are the groups in the order every file lists them.
var neighbourGroups = []string{neighbourGroupBroker, neighbourGroupDaemons}

// neighbourBlockTolerance is how far a run's block accesses may lie from their target, as a share
// of it, and still carry the measured load.
const neighbourBlockTolerance = 0.25

// neighbourSizeRule says how the profile sizes each group.
const neighbourSizeRule = "the sum of its databases' pg_database_size from -database-sizes, one read of production " +
	"(broker: the broker's database; daemons: every database but -dispatch-database and the system databases), nothing subtracted"

// neighbourSystemDatabases are an instance's databases that carry no workload of their own: every
// Cloud SQL instance, a run's scratch instance included, holds them and their load already.
var neighbourSystemDatabases = map[string]bool{"postgres": true, "template0": true, "template1": true, "cloudsqladmin": true}

// neighbourGroupOf is the group a production database belongs to, "" for the replay's database and
// the system databases.
func neighbourGroupOf(database, dispatchDB string) string {
	switch {
	case database == dispatchDB || neighbourSystemDatabases[database]:
		return ""
	case database == "broker":
		return neighbourGroupBroker
	}
	return neighbourGroupDaemons
}

// neighbourTestDatabase is the test-owned database that carries group's load.
func neighbourTestDatabase(group string) string { return neighbourDatabasePrefix + group }

// neighbourDSN is base, a Postgres URL or keyword DSN read from a -dsn-file, naming database in
// place of the one it names. A keyword DSN takes a last dbname, which pgx reads over an earlier
// one.
func neighbourDSN(base, database string) (string, error) {
	if strings.HasPrefix(base, "postgres://") || strings.HasPrefix(base, "postgresql://") {
		u, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("the DSN does not parse as a URL")
		}
		u.Path, u.RawPath = "/"+database, ""
		return u.String(), nil
	}
	quoted := strings.ReplaceAll(strings.ReplaceAll(database, `\`, `\\`), `'`, `\'`)
	return base + " dbname='" + quoted + "'", nil
}

// readNeighbourDSN reads -dsn-file through the package's one credential reader.
func readNeighbourDSN(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("-dsn-file is required: the file holding the run instance's login as a Postgres DSN")
	}
	var dsn string
	if err := readCredentials(credentialFile{"-dsn", "-dsn-file", path, &dsn}); err != nil {
		return "", err
	}
	return dsn, nil
}

// neighbourProfile is the file loadgen neighbour-profile writes from Cloud Monitoring: each group's
// targets at the multiple and its size. It holds numbers and database names, and nothing that names
// the instance or its project.
type neighbourProfile struct {
	Day      string                 `json:"day"`
	Hour     int                    `json:"hour"`
	From     time.Time              `json:"from"`
	To       time.Time              `json:"to"`
	Multiple float64                `json:"multiple"`
	Source   string                 `json:"source"`
	Instance neighbourInstanceHours `json:"instance"`
	Size     neighbourSize          `json:"size"`
	Groups   []neighbourGroup       `json:"groups"`
	// Excluded are the system databases, whose load every instance carries already.
	Excluded []neighbourExcluded `json:"excluded"`
}

// neighbourInstanceHours is the instance's CPU and statement time in each hour of the day, index
// 0 for 00Z: the mean of cpu/utilization's minutes times the mean of reserved_cores', and the sum
// over every database of max(0, execution − I/O − lock time), in seconds a second. An hour with
// no CPU point holds null.
type neighbourInstanceHours struct {
	CPUSecondsPerSecond [24]*float64 `json:"cpu_s_per_s"`
	Utilization         [24]*float64 `json:"utilization"`
	ReservedCores       [24]*float64 `json:"reserved_cores"`
	StatementSPerS      [24]float64  `json:"statement_s_per_s"`
	// DispatchDatabase is the database the replay carries, which no group holds.
	DispatchDatabase string `json:"dispatch_database"`
}

// neighbourSize is where the groups' sizes come from: the time production's database sizes were
// read, the file they came in and the rule that sums them.
type neighbourSize struct {
	ReadAt time.Time `json:"read_at"`
	Source string    `json:"source"`
	Rule   string    `json:"rule"`
}

// neighbourGroup is one group's load: its estimated CPU in each hour (its share of the instance's
// statement time times the instance's CPU), its CPU target in the replay's hour and its busiest
// hour's beside it, its block target, its size and each database it holds.
type neighbourGroup struct {
	Name                string               `json:"name"`
	CPUSecondsPerSecond [24]*float64         `json:"cpu_s_per_s"`
	Target              neighbourCPUTarget   `json:"target"`
	Busiest             neighbourCPUTarget   `json:"busiest"`
	Blocks              neighbourBlockTarget `json:"blocks"`
	Bytes               int64                `json:"bytes"`
	// The replay's hour: execution, I/O and lock time a second, and the group's share of the
	// instance's statement time.
	ExecMsPerSecond float64           `json:"exec_ms_per_s"`
	IOMsPerSecond   float64           `json:"io_ms_per_s"`
	LockMsPerSecond float64           `json:"lock_ms_per_s"`
	InstanceShare   float64           `json:"instance_share"`
	Databases       []neighbourMember `json:"databases"`
}

// neighbourMember is one production database of a group: its load in the replay's hour and its
// size.
type neighbourMember struct {
	Name                string  `json:"name"`
	InstanceShare       float64 `json:"instance_share"`
	CPUSecondsPerSecond float64 `json:"cpu_s_per_s"`
	BlocksPerSecond     float64 `json:"blocks_per_s"`
	Bytes               int64   `json:"bytes"`
}

// neighbourCPUTarget is a CPU estimate of one hour at the multiple.
type neighbourCPUTarget struct {
	Hour                int     `json:"hour"`
	CPUSecondsPerSecond float64 `json:"cpu_s_per_s"`
	TargetCPUSPerS      float64 `json:"target_cpu_s_per_s"`
}

// neighbourBlockTarget is a group's block accesses a second by source, as blocks_read_count gives
// them, and the target: those times the multiple, within Tolerance of it.
type neighbourBlockTarget struct {
	DiskPerS              float64 `json:"disk_per_s"`
	BufferCachePerS       float64 `json:"buffer_cache_per_s"`
	TargetDiskPerS        float64 `json:"target_disk_per_s"`
	TargetBufferCachePerS float64 `json:"target_buffer_cache_per_s"`
	TargetTotalPerS       float64 `json:"target_total_per_s"`
	Tolerance             float64 `json:"tolerance"`
}

// neighbourExcluded is a database no group holds, with why and its share of the instance's
// statement time in the replay's hour.
type neighbourExcluded struct {
	Name          string  `json:"name"`
	Reason        string  `json:"reason"`
	InstanceShare float64 `json:"instance_share"`
}

// readNeighbourProfile reads -profile and refuses one that holds no group.
func readNeighbourProfile(path string) (neighbourProfile, error) {
	var p neighbourProfile
	if path == "" {
		return p, fmt.Errorf("-profile is required: the profile loadgen neighbour-profile wrote")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return p, fmt.Errorf("-profile: %w", err)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("-profile %s does not decode: %w", path, err)
	}
	if len(p.Groups) == 0 {
		return p, fmt.Errorf("-profile %s holds no group to carry", path)
	}
	if p.Multiple <= 0 {
		return p, fmt.Errorf("-profile %s holds no multiple", path)
	}
	return p, nil
}

// neighbourChosenGroups is the profile's groups, or those of only where it names any, refusing a
// name the profile does not hold.
func neighbourChosenGroups(p neighbourProfile, only []string) ([]neighbourGroup, error) {
	var out []neighbourGroup
	for _, g := range p.Groups {
		if len(only) == 0 || slices.Contains(only, g.Name) {
			out = append(out, g)
		}
	}
	for _, name := range only {
		if !slices.ContainsFunc(out, func(g neighbourGroup) bool { return g.Name == name }) {
			return nil, fmt.Errorf("-groups names %s, which the profile does not hold", name)
		}
	}
	return out, nil
}

// splitList is a comma-separated flag's entries, blanks left out.
func splitList(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
