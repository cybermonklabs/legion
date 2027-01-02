package telemetry

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The store check reads each copy of the event store with fixed statements, as the schema login the
// worker already holds for its migrations, and compares what it reads with this release's
// migrations, with the definitions those migrations make (storecheck_definitions.tsv), with the
// other copies and with Dispatch's own read of each project's visibility. It answers counts alone:
// no row, name, key or error text leaves it. Dispatch's worker runs it in a goroutine of its own
// (cmd/dispatch/event_store_check.go) and publishes the counts on its /metrics.

// The phases of a check: boot reads each copy once at the worker's start, beside the migrations;
// done reads each copy once after the migrations have all applied and the first pass of the
// projects' visibility after them has succeeded; rewrite reads the change that migration
// 20261227035900 queued while it is open.
const (
	CheckPhaseBoot    = "boot"
	CheckPhaseDone    = "done"
	CheckPhaseRewrite = "rewrite"
)

// CheckPhases are the phases in the order a worker runs them.
var CheckPhases = []string{CheckPhaseBoot, CheckPhaseDone, CheckPhaseRewrite}

// The items of a check. Each one is read on each copy; the items that end in _between compare a
// copy with copy 0.
const (
	CheckVersions           = "versions"
	CheckDefinitions        = "definitions"
	CheckRights             = "rights"
	CheckKeeper             = "keeper"
	CheckReplicas           = "replicas"
	CheckChanges            = "changes"
	CheckRewrite            = "rewrite"
	CheckVisibility         = "visibility"
	CheckVersionsBetween    = "versions_between"
	CheckDefinitionsBetween = "definitions_between"
	CheckVisibilityBetween  = "visibility_between"
)

// CheckItems are every item, in a fixed order.
var CheckItems = []string{CheckVersions, CheckDefinitions, CheckRights, CheckKeeper, CheckReplicas, CheckChanges,
	CheckRewrite, CheckVisibility, CheckVersionsBetween, CheckDefinitionsBetween, CheckVisibilityBetween}

// CheckItemKinds are the kinds of difference each item counts.
var CheckItemKinds = map[string][]string{
	CheckVersions:           {"pending", "absent", "unknown", "mismatched", "duplicate"},
	CheckDefinitions:        {"absent", "different", "extra"},
	CheckRights:             {"missing", "extra", "role", "definer"},
	CheckKeeper:             {"no_session"},
	CheckReplicas:           {"readonly", "session_expired", "lost_parts", "inactive"},
	CheckChanges:            {"open", "failed", "unfinished_ddl"},
	CheckRewrite:            {"absent", "open", "failed", "old_parts"},
	CheckVisibility:         {"missing", "extra", "stale", "different"},
	CheckVersionsBetween:    {"different", "same_server"},
	CheckDefinitionsBetween: {"different", "same_server"},
	CheckVisibilityBetween:  {"different", "same_server"},
}

// CheckItemMeasures are the measures an item reports beside its counts.
var CheckItemMeasures = map[string][]string{
	CheckReplicas: {"queue_age_seconds", "delay_seconds"},
	CheckRewrite:  {"parts_to_do"},
}

// informational kinds are counted and published but are no drift: pending is a version this release
// holds that the store will apply, role a grant of a role whose own rights the login cannot read.
var informational = map[string]bool{"pending": true, "role": true}

// The outcomes of an item. Missing: not run in this process. Unavailable: the copy did not answer,
// or it is not configured. Unknown: the copy answered but a read was refused or did not finish.
// Partial: some of the item's reads were read and found no difference, others are unknown; for the
// rewrite, the change is still running. Stale: a later reading of the rewrite phase failed, and the
// counts are those of the last reading that did not. Fail: a difference was counted. Pass: every
// read was read and found none.
const (
	CheckMissing     = "missing"
	CheckPartial     = "partial"
	CheckUnavailable = "unavailable"
	CheckUnknown     = "unknown"
	CheckStale       = "stale"
	CheckFail        = "fail"
	CheckPass        = "pass"
)

// CheckStates are every outcome, in a fixed order.
var CheckStates = []string{CheckMissing, CheckPartial, CheckUnavailable, CheckUnknown, CheckStale, CheckFail, CheckPass}

// CheckPhaseItems are the items each phase reads.
func CheckPhaseItems(phase string) []string {
	switch phase {
	case CheckPhaseBoot:
		return []string{CheckVersions, CheckDefinitions, CheckRights, CheckKeeper, CheckReplicas, CheckChanges, CheckRewrite,
			CheckVersionsBetween, CheckDefinitionsBetween}
	case CheckPhaseDone:
		return CheckItems
	case CheckPhaseRewrite:
		return []string{CheckRewrite, CheckChanges}
	}
	return nil
}

// CheckCopyItems are the items a phase reports for copy ordinal of copies: a between item is
// reported on each copy after the first, and on copy 0 alone, as unavailable, where only one copy
// is configured.
func CheckCopyItems(phase string, ordinal, copies int) []string {
	var items []string
	for _, item := range CheckPhaseItems(phase) {
		if isBetween(item) && ordinal == 0 && copies > 1 {
			continue
		}
		items = append(items, item)
	}
	return items
}

func isBetween(item string) bool { return strings.HasSuffix(item, "_between") }

// CheckItem is one item's result on one copy. Code is the ClickHouse exception code of a refused
// read, 0 for none.
type CheckItem struct {
	State       string
	Coverage    float64
	Differences map[string]float64
	Measures    map[string]float64
	Code        int
}

// CheckCopy is one copy's result of one phase.
type CheckCopy struct {
	Items     map[string]CheckItem
	Duration  time.Duration
	Completed time.Time
}

// CheckResult is one phase's result, a CheckCopy for each copy in ordinal order. Control is the
// visibility's positive control: Dispatch's snapshot and each copy's rows both hold a project, and
// at least one project matched on every copy read.
type CheckResult struct {
	Copies  []CheckCopy
	Control bool
}

// StoreCheck checks the copies of one store.
type StoreCheck struct {
	copies   []*eventstoreaccess.Client
	manifest []pgmigrate.Migration
	expected map[string]string
	// CopyTimeout bounds the reads of one copy in one phase.
	CopyTimeout time.Duration
}

// DefaultCheckCopyTimeout bounds the reads of one copy in one phase.
const DefaultCheckCopyTimeout = time.Minute

// NewStoreCheck answers the check of cfg's copies: each of cfg.ReplicaURLs, or cfg.URL alone where
// it names none, each read as cfg.Schema through a pinned client (eventstoreaccess.NewPinnedClient).
func NewStoreCheck(cfg Config) (*StoreCheck, error) {
	manifest, err := EmbeddedSchema()
	if err != nil {
		return nil, err
	}
	expected, err := ExpectedDefinitions()
	if err != nil {
		return nil, err
	}
	urls := cfg.ReplicaURLs
	if len(urls) == 0 {
		urls = []string{cfg.URL}
	}
	check := &StoreCheck{manifest: manifest, expected: expected, CopyTimeout: DefaultCheckCopyTimeout}
	for _, url := range urls {
		check.copies = append(check.copies, eventstoreaccess.NewPinnedClient(url, cfg.Schema))
	}
	return check, nil
}

// Copies is how many copies the check reads.
func (c *StoreCheck) Copies() int { return len(c.copies) }

//go:embed storecheck_definitions.tsv
var expectedDefinitionsFile string

// DefinitionsFile is the name of the file that holds each object's expected definition.
const DefinitionsFile = "storecheck_definitions.tsv"

// ExpectedDefinitions answers, for each object of the events database that this release's
// migrations make on a fresh store, the hash of its definition (DefinitionHash), read from
// storecheck_definitions.tsv.
func ExpectedDefinitions() (map[string]string, error) {
	return ParseDefinitions(expectedDefinitionsFile)
}

// ParseDefinitions reads text in the form of storecheck_definitions.tsv: a line for each object,
// its name, a tab and its hash; a line that begins with # is a comment.
func ParseDefinitions(text string) (map[string]string, error) {
	definitions := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(text))
	for line := 1; scanner.Scan(); line++ {
		row := scanner.Text()
		if row == "" || strings.HasPrefix(row, "#") {
			continue
		}
		name, hash, ok := strings.Cut(row, "\t")
		if !ok || name == "" || len(hash) != sha256.Size*2 {
			return nil, fmt.Errorf("%s line %d is not <name><tab><sha256>", DefinitionsFile, line)
		}
		if _, twice := definitions[name]; twice {
			return nil, fmt.Errorf("%s line %d names %s again", DefinitionsFile, line, name)
		}
		definitions[name] = hash
	}
	return definitions, scanner.Err()
}

var definerClause = regexp.MustCompile("DEFINER = (`(?:[^`\\\\]|\\\\.)*`|\\S+) ")

// DefinitionHash answers the hash of an object's create_table_query with its DEFINER clause taken
// out, and the definer that clause names ("" for none): the definer is the schema login, whose name
// each deployment chooses, and the rights item compares it with the login.
func DefinitionHash(query string) (hash, definer string) {
	if match := definerClause.FindStringSubmatch(query); match != nil {
		definer = unquoteName(match[1])
	}
	sum := sha256.Sum256([]byte(definerClause.ReplaceAllString(query, "")))
	return hex.EncodeToString(sum[:]), definer
}

func unquoteName(name string) string {
	if len(name) >= 2 && name[0] == '`' && name[len(name)-1] == '`' {
		return strings.ReplaceAll(name[1:len(name)-1], "\\`", "`")
	}
	return name
}

// innerTable reports whether name is the table ClickHouse keeps under a materialized view that
// names no TO table: its name carries the view's UUID, which each store draws anew.
func innerTable(name string) bool { return strings.HasPrefix(name, ".inner") }

// The check's fixed statements. Each one reads the copy it is sent to; none takes a value from a
// row or from the caller.
const (
	checkServerStatement     = "SELECT serverUUID() AS id FORMAT JSONEachRow"
	checkDuplicatesStatement = "SELECT version FROM events.legion_schema_versions GROUP BY version HAVING uniqExact(name, checksum, applied_checksum) > 1 FORMAT JSONEachRow"
	checkTablesStatement     = "SELECT name, create_table_query FROM system.tables WHERE database = 'events' ORDER BY name FORMAT JSONEachRow"
	checkUserStatement       = "SELECT currentUser() AS user FORMAT JSONEachRow"
	checkGrantsStatement     = "SHOW GRANTS"
	checkKeeperStatement     = "SELECT count() AS sessions, countIf(NOT is_expired) AS live FROM system.zookeeper_connection FORMAT JSONEachRow"
	checkReplicasStatement   = `SELECT count() AS tables, countIf(is_readonly) AS readonly, countIf(is_session_expired) AS session_expired,
    sum(lost_part_count) AS lost_parts, countIf(active_replicas < total_replicas) AS inactive,
    max(if(queue_size = 0, 0, dateDiff('second', queue_oldest_time, now()))) AS queue_age, max(absolute_delay) AS delay
FROM system.replicas WHERE database = 'events' FORMAT JSONEachRow`
	checkChangesStatement = `SELECT countIf(NOT is_done) AS open, countIf(NOT is_done AND (latest_fail_reason != '' OR is_killed)) AS failed
FROM system.mutations WHERE database = 'events' FORMAT JSONEachRow`
	checkDDLStatement     = "SELECT count() AS unfinished FROM system.distributed_ddl_queue WHERE cluster = 'events' AND status != 'Finished' FORMAT JSONEachRow"
	checkRewriteStatement = `SELECT is_done, parts_to_do, latest_fail_reason != '' AS failed, is_killed,
    block_numbers.partition_id AS partitions, block_numbers.number AS numbers
FROM system.mutations
WHERE database = 'events' AND table = 'github_deliveries'
    AND positionCaseInsensitive(command, 'MATERIALIZE COLUMN') > 0 AND position(command, 'named_repository') > 0
    AND position(command, 'repository_id') > 0 AND position(command, 'repository_node_id') > 0
ORDER BY create_time FORMAT JSONEachRow`
	checkRewritePartsStatement = "SELECT partition_id, data_version FROM system.parts WHERE database = 'events' AND table = 'github_deliveries' AND active FORMAT JSONEachRow"
)

// CheckStatements are every statement the check sends, for its tests and its review.
var CheckStatements = []string{checkServerStatement, readRecordedStatement, checkDuplicatesStatement, checkTablesStatement, checkUserStatement,
	checkGrantsStatement, checkKeeperStatement, checkReplicasStatement, checkChangesStatement, checkDDLStatement,
	checkRewriteStatement, checkRewritePartsStatement, heldVisibilitiesStatement}

type readState int

const (
	readOK readState = iota
	readUnknown
	readUnavailable
)

type read struct {
	state readState
	code  int
}

var readDone = read{state: readOK}

// classify answers how a read ended: a statement ClickHouse refused (a privilege it lacks, code 497,
// or any other) or one that did not finish in time is unknown; a copy that did not answer is
// unavailable.
func classify(err error) read {
	if err == nil {
		return readDone
	}
	var refused *eventstoreaccess.Error
	if errors.As(err, &refused) {
		return read{state: readUnknown, code: refused.Code}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return read{state: readUnknown}
	}
	return read{state: readUnavailable}
}

// item gathers one item's reads and counts.
type item struct {
	name      string
	reads     []read
	diffs     map[string]float64
	measures  map[string]float64
	tolerated bool
	state     string
}

func newItem(name string) *item {
	return &item{name: name, diffs: map[string]float64{}, measures: map[string]float64{}}
}

func (i *item) add(r read) { i.reads = append(i.reads, r) }

func (i *item) result() CheckItem {
	out := CheckItem{Differences: map[string]float64{}, Measures: map[string]float64{}}
	for _, kind := range CheckItemKinds[i.name] {
		out.Differences[kind] = i.diffs[kind]
	}
	for _, measure := range CheckItemMeasures[i.name] {
		out.Measures[measure] = i.measures[measure]
	}
	ok, unavailable := 0, 0
	for _, r := range i.reads {
		switch r.state {
		case readOK:
			ok++
		case readUnavailable:
			unavailable++
		}
		if out.Code == 0 && r.code != 0 {
			out.Code = r.code
		}
	}
	if len(i.reads) > 0 {
		out.Coverage = float64(ok) / float64(len(i.reads))
	}
	drift := 0.0
	for kind, n := range out.Differences {
		if !informational[kind] {
			drift += n
		}
	}
	switch {
	case len(i.reads) == 0:
		out.State = CheckMissing
	case unavailable == len(i.reads):
		out.State = CheckUnavailable
	case i.state != "":
		out.State = i.state
	case drift > 0 && i.tolerated:
		out.State = CheckPartial
	case drift > 0:
		out.State = CheckFail
	case ok == len(i.reads):
		out.State = CheckPass
	case ok == 0:
		out.State = CheckUnknown
	default:
		out.State = CheckPartial
	}
	return out
}

func unavailableItem(name string) CheckItem {
	i := newItem(name)
	i.add(read{state: readUnavailable})
	return i.result()
}

// copyReading is what one copy answered, kept for the comparison between copies.
type copyReading struct {
	items        map[string]*item
	server       string
	serverRead   read
	recorded     map[int]string
	recordedRead read
	definitions  map[string]string
	definedRead  read
	held         map[string]heldVisibility
	heldRead     read
}

// Boot reads each copy for the boot phase. A version this release holds that a copy does not record
// yet counts as pending, not as drift, and the definitions of a copy with pending versions are
// partial rather than failed, since the migrations have still to make them.
func (c *StoreCheck) Boot(ctx context.Context) CheckResult {
	return c.run(ctx, CheckPhaseBoot, nil, nil)
}

// Done reads each copy for the done phase and matches each copy's visibility rows with snapshot,
// Dispatch's own read of each project's visibility; snapshotErr is that read's error, which makes
// the visibility items unknown.
func (c *StoreCheck) Done(ctx context.Context, snapshot []Visibility, snapshotErr error) CheckResult {
	if snapshotErr != nil {
		snapshot = nil
	}
	return c.run(ctx, CheckPhaseDone, snapshot, snapshotErr)
}

// Rewrite reads the rewrite and open changes of each copy whose ordinal is in copies, or of every
// copy when copies is empty. A copy it does not read has no items in the result.
func (c *StoreCheck) Rewrite(ctx context.Context, copies ...int) CheckResult {
	return c.run(ctx, CheckPhaseRewrite, nil, nil, copies...)
}

func (c *StoreCheck) run(ctx context.Context, phase string, snapshot []Visibility, snapshotErr error, copies ...int) CheckResult {
	readings := make([]*copyReading, len(c.copies))
	result := CheckResult{Copies: make([]CheckCopy, len(c.copies))}
	var wait sync.WaitGroup
	for ordinal, client := range c.copies {
		if len(copies) > 0 && !slices.Contains(copies, ordinal) {
			continue
		}
		wait.Go(func() {
			began := time.Now()
			copyCtx, cancel := context.WithTimeout(ctx, c.CopyTimeout)
			defer cancel()
			readings[ordinal] = c.readCopy(copyCtx, phase, client, snapshot, snapshotErr)
			result.Copies[ordinal].Duration = time.Since(began)
			result.Copies[ordinal].Completed = time.Now()
		})
	}
	wait.Wait()
	for ordinal, reading := range readings {
		if reading == nil {
			continue
		}
		items := map[string]CheckItem{}
		for name, gathered := range reading.items {
			items[name] = gathered.result()
		}
		if len(c.copies) == 1 {
			for _, name := range CheckPhaseItems(phase) {
				if isBetween(name) {
					items[name] = unavailableItem(name)
				}
			}
		} else if ordinal > 0 && readings[0] != nil {
			c.between(phase, readings[0], reading, sameServer(readings[:ordinal], reading), items)
		}
		result.Copies[ordinal].Items = items
	}
	if phase == CheckPhaseDone {
		result.Control = control(snapshot, readings)
	}
	return result
}

// sameServer reports whether other answered the server identity of one of earlier, which makes its
// comparisons with copy 0 no comparison of two servers.
func sameServer(earlier []*copyReading, other *copyReading) bool {
	if other.serverRead.state != readOK || other.server == "" {
		return false
	}
	for _, reading := range earlier {
		if reading != nil && reading.serverRead.state == readOK && reading.server == other.server {
			return true
		}
	}
	return false
}

// between compares other with first, copy 0, in each between item of phase. Each item also reads
// both copies' server identities: where other answered the identity of an earlier copy, two URLs
// reached one server, and each item fails with same_server; where an identity was not read, no
// item can show that two servers answered, and none passes.
func (c *StoreCheck) between(phase string, first, other *copyReading, same bool, items map[string]CheckItem) {
	identity := combine(first.serverRead, other.serverRead)
	compare := func(name string, a, b read, differ func() int) {
		i := newItem(name)
		switch {
		case a.state == readUnavailable || b.state == readUnavailable:
			i.add(read{state: readUnavailable})
		case a.state != readOK || b.state != readOK:
			i.add(read{state: readUnknown, code: max(a.code, b.code)})
		default:
			i.add(readDone)
			i.diffs["different"] = float64(differ())
		}
		i.add(identity)
		if same {
			i.diffs["same_server"] = 1
		}
		items[name] = i.result()
	}
	for _, name := range CheckPhaseItems(phase) {
		switch name {
		case CheckVersionsBetween:
			compare(name, first.recordedRead, other.recordedRead, func() int { return mapDifferences(first.recorded, other.recorded) })
		case CheckDefinitionsBetween:
			compare(name, first.definedRead, other.definedRead, func() int { return mapDifferences(first.definitions, other.definitions) })
		case CheckVisibilityBetween:
			compare(name, first.heldRead, other.heldRead, func() int {
				return mapDifferences(heldKeys(first.held), heldKeys(other.held))
			})
		}
	}
}

// combine is the read of a comparison of two reads: unavailable where either copy did not answer,
// unknown where either read was refused or not finished, else read.
func combine(a, b read) read {
	switch {
	case a.state == readUnavailable || b.state == readUnavailable:
		return read{state: readUnavailable}
	case a.state != readOK || b.state != readOK:
		return read{state: readUnknown, code: max(a.code, b.code)}
	}
	return readDone
}

func heldKeys(held map[string]heldVisibility) map[string]string {
	keys := make(map[string]string, len(held))
	for project, row := range held {
		keys[project] = fmt.Sprintf("%s|%d|%s|%d|%d", row.Visibility, row.EventID, strings.Join(row.Repositories, ","), row.Disagree, row.HasSnapshot)
	}
	return keys
}

// mapDifferences counts the keys that one map holds and the other does not, and the keys both hold
// with different values.
func mapDifferences[K comparable, V comparable](a, b map[K]V) int {
	n := 0
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			n++
		}
	}
	for key := range b {
		if _, ok := a[key]; !ok {
			n++
		}
	}
	return n
}

func control(snapshot []Visibility, readings []*copyReading) bool {
	if len(snapshot) == 0 {
		return false
	}
	read := 0
	for _, reading := range readings {
		if reading.heldRead.state != readOK {
			continue
		}
		read++
		if len(reading.held) == 0 || matchVisibility(snapshot, reading.held).matched == 0 {
			return false
		}
	}
	return read > 0
}

func (c *StoreCheck) readCopy(ctx context.Context, phase string, client *eventstoreaccess.Client, snapshot []Visibility, snapshotErr error) *copyReading {
	reading := &copyReading{items: map[string]*item{}}
	want := map[string]bool{}
	for _, name := range CheckPhaseItems(phase) {
		want[name] = true
	}
	if len(c.copies) > 1 && slices.ContainsFunc(CheckPhaseItems(phase), isBetween) {
		readServer(ctx, client, reading)
	}
	pending := 0
	if want[CheckVersions] {
		pending = c.readVersions(ctx, phase, client, reading)
	}
	var tables []tableRow
	if want[CheckDefinitions] || want[CheckRights] {
		var err error
		tables, err = queryRows[tableRow](ctx, client, checkTablesStatement)
		reading.definedRead = classify(err)
	}
	if want[CheckDefinitions] {
		c.readDefinitions(phase, tables, pending, reading)
	}
	if want[CheckRights] {
		readRights(ctx, client, tables, reading)
	}
	if want[CheckKeeper] {
		readKeeper(ctx, client, reading)
	}
	if want[CheckReplicas] {
		readReplicas(ctx, client, reading)
	}
	if want[CheckChanges] {
		readChanges(ctx, client, reading)
	}
	if want[CheckRewrite] {
		readRewrite(ctx, client, reading)
	}
	if want[CheckVisibility] {
		readVisibility(ctx, client, snapshot, snapshotErr, reading)
	}
	return reading
}

// readServer reads the copy's server identity, which no other server shares: two URLs of one server
// answer the same one.
func readServer(ctx context.Context, client *eventstoreaccess.Client, reading *copyReading) {
	rows, err := queryRows[struct {
		ID string `json:"id"`
	}](ctx, client, checkServerStatement)
	reading.serverRead = classify(err)
	if err == nil && (len(rows) != 1 || rows[0].ID == "") {
		reading.serverRead = read{state: readUnknown}
	}
	if reading.serverRead.state == readOK {
		reading.server = rows[0].ID
	}
}

// readVersions reads the versions the copy records, judges them with the migrator's own judge
// (pgmigrate.CheckRecorded) and answers how many of this release's versions the copy lacks.
func (c *StoreCheck) readVersions(ctx context.Context, phase string, client *eventstoreaccess.Client, reading *copyReading) int {
	versions := newItem(CheckVersions)
	reading.items[CheckVersions] = versions
	recorded, err := readRecorded(ctx, client)
	if IsUnmigrated(err) {
		recorded, err = nil, nil
	}
	reading.recordedRead = classify(err)
	versions.add(reading.recordedRead)
	pending := 0
	if err == nil {
		reading.recorded = make(map[int]string, len(recorded))
		for _, row := range recorded {
			reading.recorded[row.Version] = row.Identity.String() + " applied " + row.Applied
		}
		check := pgmigrate.CheckRecorded(c.manifest, recorded)
		pending = len(check.Pending) + len(check.Missing)
		if phase == CheckPhaseBoot {
			versions.diffs["pending"] = float64(pending)
		} else {
			versions.diffs["absent"] = float64(pending)
		}
		versions.diffs["unknown"] = float64(len(check.NoFile))
		versions.diffs["mismatched"] = float64(len(check.Refusals))
	}
	duplicates, err := queryRows[struct {
		Version uint64 `json:"version"`
	}](ctx, client, checkDuplicatesStatement)
	if IsUnmigrated(err) {
		duplicates, err = nil, nil
	}
	versions.add(classify(err))
	versions.diffs["duplicate"] = float64(len(duplicates))
	return pending
}

type tableRow struct {
	Name  string `json:"name"`
	Query string `json:"create_table_query"`
}

func (c *StoreCheck) readDefinitions(phase string, tables []tableRow, pending int, reading *copyReading) {
	definitions := newItem(CheckDefinitions)
	reading.items[CheckDefinitions] = definitions
	definitions.add(reading.definedRead)
	if reading.definedRead.state != readOK {
		return
	}
	reading.definitions = map[string]string{}
	for _, table := range tables {
		if innerTable(table.Name) {
			continue
		}
		hash, _ := DefinitionHash(table.Query)
		reading.definitions[table.Name] = hash
	}
	for name, hash := range c.expected {
		held, ok := reading.definitions[name]
		switch {
		case !ok:
			definitions.diffs["absent"]++
		case held != hash:
			definitions.diffs["different"]++
		}
	}
	for name := range reading.definitions {
		if _, ok := c.expected[name]; !ok {
			definitions.diffs["extra"]++
		}
	}
	definitions.tolerated = phase == CheckPhaseBoot && pending > 0
}

// grantTuple is one privilege of one grant.
type grantTuple struct {
	privilege, on string
	option        bool
}

// ParseGrants reads the lines SHOW GRANTS answers into one tuple for each privilege, counts the
// grants of a role, whose own rights SHOW GRANTS does not list, and counts each privilege a REVOKE
// line takes back from a wider grant. ClickHouse writes a global grant of a privilege that no
// database holds, such as CREATE ROLE, as ON *; it reads as ON *.*. It counts as unknown each line
// that is neither a GRANT ... TO nor a REVOKE line, so that no right it cannot read passes.
func ParseGrants(text string) (tuples map[grantTuple]bool, roles, revoked, unknown int) {
	tuples = map[grantTuple]bool{}
	for line := range strings.Lines(text) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if body, ok := strings.CutPrefix(strings.TrimSpace(line), "REVOKE "); ok {
			if on := strings.LastIndex(body, " ON "); on >= 0 {
				revoked += len(privileges(body[:on]))
			} else {
				revoked++
			}
			continue
		}
		body, ok := strings.CutPrefix(strings.TrimSpace(line), "GRANT ")
		if !ok {
			unknown++
			continue
		}
		option := false
		for _, suffix := range []string{" WITH GRANT OPTION", " WITH ADMIN OPTION"} {
			if trimmed, cut := strings.CutSuffix(body, suffix); cut {
				body, option = trimmed, true
			}
		}
		to := strings.LastIndex(body, " TO ")
		if to < 0 {
			unknown++
			continue
		}
		on := strings.LastIndex(body[:to], " ON ")
		if on < 0 {
			roles++
			continue
		}
		target := strings.ReplaceAll(strings.TrimSpace(body[on+len(" ON "):to]), "`", "")
		if target == "*" {
			target = "*.*"
		}
		for _, privilege := range privileges(body[:on]) {
			tuples[grantTuple{privilege: privilege, on: target, option: option}] = true
		}
	}
	return tuples, roles, revoked, unknown
}

// privileges splits a list of privileges at each comma outside parentheses, so SELECT(a, b) is one
// privilege.
func privileges(list string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range list {
		switch {
		case r == '(':
			depth++
		case r == ')' && depth > 0:
			depth--
		case r == ',' && depth == 0:
			out = append(out, strings.TrimSpace(list[start:i]))
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(list[start:]))
}

// expectedGrants are the schema login's grants as eventstoreaccess.SchemaGrants states them.
func expectedGrants() map[grantTuple]bool {
	tuples := map[grantTuple]bool{}
	for _, grant := range eventstoreaccess.SchemaGrants {
		for privilege := range strings.SplitSeq(grant.Privileges, ",") {
			tuples[grantTuple{privilege: strings.TrimSpace(privilege), on: grant.On, option: grant.GrantOption}] = true
		}
	}
	return tuples
}

// CompareGrants counts the expected grants that text lacks, each privilege a REVOKE line takes back
// among them, the grants it holds that are not expected, and the lines it cannot read.
func CompareGrants(text string) (missing, extra, roles, unknown int) {
	held, roles, revoked, unknown := ParseGrants(text)
	missing = revoked
	want := expectedGrants()
	for tuple := range want {
		if !held[tuple] {
			missing++
		}
	}
	for tuple := range held {
		if !want[tuple] {
			extra++
		}
	}
	return missing, extra, roles, unknown
}

func readRights(ctx context.Context, client *eventstoreaccess.Client, tables []tableRow, reading *copyReading) {
	rights := newItem(CheckRights)
	reading.items[CheckRights] = rights
	grants, err := client.Query(ctx, checkGrantsStatement)
	grantsRead := classify(err)
	rights.add(grantsRead)
	if err == nil {
		missing, extra, roles, unknown := CompareGrants(grants)
		rights.diffs["missing"], rights.diffs["extra"], rights.diffs["role"] = float64(missing), float64(extra), float64(roles)
		if roles > 0 || unknown > 0 {
			rights.add(read{state: readUnknown})
		}
	}
	users, err := queryRows[struct {
		User string `json:"user"`
	}](ctx, client, checkUserStatement)
	userRead := classify(err)
	if err == nil && len(users) != 1 {
		userRead = read{state: readUnknown}
	}
	rights.add(userRead)
	rights.add(reading.definedRead)
	if userRead.state == readOK && reading.definedRead.state == readOK {
		for _, table := range tables {
			if _, definer := DefinitionHash(table.Query); definer != "" && definer != users[0].User {
				rights.diffs["definer"]++
			}
		}
	}
}

func readKeeper(ctx context.Context, client *eventstoreaccess.Client, reading *copyReading) {
	keeper := newItem(CheckKeeper)
	reading.items[CheckKeeper] = keeper
	rows, err := queryRows[struct {
		Sessions uint64 `json:"sessions"`
		Live     uint64 `json:"live"`
	}](ctx, client, checkKeeperStatement)
	r := classify(err)
	if err == nil && len(rows) != 1 {
		r = read{state: readUnknown}
	}
	keeper.add(r)
	if r.state == readOK && rows[0].Live == 0 {
		keeper.diffs["no_session"] = 1
	}
}

func readReplicas(ctx context.Context, client *eventstoreaccess.Client, reading *copyReading) {
	replicas := newItem(CheckReplicas)
	reading.items[CheckReplicas] = replicas
	rows, err := queryRows[struct {
		Tables         uint64  `json:"tables"`
		Readonly       uint64  `json:"readonly"`
		SessionExpired uint64  `json:"session_expired"`
		LostParts      uint64  `json:"lost_parts"`
		Inactive       uint64  `json:"inactive"`
		QueueAge       float64 `json:"queue_age"`
		Delay          float64 `json:"delay"`
	}](ctx, client, checkReplicasStatement)
	r := classify(err)
	if err == nil && (len(rows) != 1 || rows[0].Tables == 0) {
		// No replicated table of events was read: nothing was inspected, which is no pass.
		r = read{state: readUnknown}
	}
	replicas.add(r)
	if r.state != readOK {
		return
	}
	row := rows[0]
	replicas.diffs["readonly"] = float64(row.Readonly)
	replicas.diffs["session_expired"] = float64(row.SessionExpired)
	replicas.diffs["lost_parts"] = float64(row.LostParts)
	replicas.diffs["inactive"] = float64(row.Inactive)
	replicas.measures["queue_age_seconds"] = max(row.QueueAge, 0)
	replicas.measures["delay_seconds"] = row.Delay
}

func readChanges(ctx context.Context, client *eventstoreaccess.Client, reading *copyReading) {
	changes := newItem(CheckChanges)
	reading.items[CheckChanges] = changes
	rows, err := queryRows[struct {
		Open   uint64 `json:"open"`
		Failed uint64 `json:"failed"`
	}](ctx, client, checkChangesStatement)
	r := classify(err)
	if err == nil && len(rows) != 1 {
		r = read{state: readUnknown}
	}
	changes.add(r)
	if r.state == readOK {
		changes.diffs["open"], changes.diffs["failed"] = float64(rows[0].Open), float64(rows[0].Failed)
	}
	ddl, err := queryRows[struct {
		Unfinished uint64 `json:"unfinished"`
	}](ctx, client, checkDDLStatement)
	r = classify(err)
	if err == nil && len(ddl) != 1 {
		r = read{state: readUnknown}
	}
	changes.add(r)
	if r.state == readOK {
		changes.diffs["unfinished_ddl"] = float64(ddl[0].Unfinished)
	}
}

type rewriteRow struct {
	IsDone     uint8    `json:"is_done"`
	PartsToDo  int64    `json:"parts_to_do"`
	Failed     uint8    `json:"failed"`
	IsKilled   uint8    `json:"is_killed"`
	Partitions []string `json:"partitions"`
	Numbers    []int64  `json:"numbers"`
}

type partRow struct {
	Partition   string `json:"partition_id"`
	DataVersion int64  `json:"data_version"`
}

// oldParts counts the active parts that a change with these block numbers has still to rewrite:
// those of a partition it names whose data version is below its block number there.
func oldParts(change rewriteRow, parts []partRow) int {
	numbers := map[string]int64{}
	for i, partition := range change.Partitions {
		if i < len(change.Numbers) {
			numbers[partition] = change.Numbers[i]
		}
	}
	n := 0
	for _, part := range parts {
		if number, ok := numbers[part.Partition]; ok && part.DataVersion < number {
			n++
		}
	}
	return n
}

// readRewrite reads the change migration 20261227035900 queued on github_deliveries and the active
// parts it has still to rewrite. No such change is unknown: the store keeps a finished change for a
// while only, so whether the old parts were rewritten cannot be read.
func readRewrite(ctx context.Context, client *eventstoreaccess.Client, reading *copyReading) {
	rewrite := newItem(CheckRewrite)
	reading.items[CheckRewrite] = rewrite
	changes, err := queryRows[rewriteRow](ctx, client, checkRewriteStatement)
	r := classify(err)
	rewrite.add(r)
	if r.state != readOK {
		return
	}
	if len(changes) == 0 {
		rewrite.diffs["absent"] = 1
		rewrite.state = CheckUnknown
		return
	}
	change := changes[len(changes)-1]
	rewrite.measures["parts_to_do"] = float64(max(change.PartsToDo, 0))
	parts, err := queryRows[partRow](ctx, client, checkRewritePartsStatement)
	partsRead := classify(err)
	rewrite.add(partsRead)
	if partsRead.state == readOK {
		rewrite.diffs["old_parts"] = float64(oldParts(change, parts))
	}
	// ClickHouse retries a part whose rewrite failed and clears latest_fail_reason when it succeeds,
	// so a fail reason leaves the change open (the changes item counts it as failed); only a killed
	// change has ended without its rewrite.
	switch {
	case change.IsKilled != 0:
		rewrite.diffs["failed"] = 1
		rewrite.state = CheckFail
	case change.IsDone == 0:
		rewrite.diffs["open"] = 1
		rewrite.state = CheckPartial
	}
}

// visibilityMatch counts how a copy's visibility rows match Dispatch's snapshot.
type visibilityMatch struct {
	missing, extra, stale, different, matched int
}

func matchVisibility(snapshot []Visibility, held map[string]heldVisibility) visibilityMatch {
	var match visibilityMatch
	named := make(map[string]bool, len(snapshot))
	for _, project := range snapshot {
		named[project.Project] = true
		row, ok := held[project.Project]
		switch {
		case !ok || row.HasSnapshot == 0:
			match.missing++
		case row.EventID < project.EventID:
			match.stale++
		case row.Visibility != project.Visibility || row.Disagree != 0 || !slices.Equal(row.Repositories, project.Repositories):
			match.different++
		default:
			match.matched++
		}
	}
	for project := range held {
		if !named[project] {
			match.extra++
		}
	}
	return match
}

func readVisibility(ctx context.Context, client *eventstoreaccess.Client, snapshot []Visibility, snapshotErr error, reading *copyReading) {
	visibility := newItem(CheckVisibility)
	reading.items[CheckVisibility] = visibility
	held, err := heldVisibilities(ctx, client)
	reading.heldRead = classify(err)
	reading.held = held
	visibility.add(reading.heldRead)
	if reading.heldRead.state == readUnavailable {
		return
	}
	if snapshotErr != nil {
		visibility.add(read{state: readUnknown})
		return
	}
	visibility.add(readDone)
	if reading.heldRead.state != readOK {
		return
	}
	match := matchVisibility(snapshot, held)
	visibility.diffs["missing"] = float64(match.missing)
	visibility.diffs["extra"] = float64(match.extra)
	visibility.diffs["stale"] = float64(match.stale)
	visibility.diffs["different"] = float64(match.different)
}

// Differs reports whether an item of any copy of result counted a difference: its outcome is fail.
func Differs(result CheckResult) bool {
	for _, each := range result.Copies {
		for _, got := range each.Items {
			if got.State == CheckFail {
				return true
			}
		}
	}
	return false
}

// RewriteWatched lists the copies of result whose rewrite this reading found open and not failed,
// with every read of the copy answered: the copies the rewrite phase reads again. A copy with any
// read refused or not answered (its rewrite, or its open changes and DDL queue), whose rewrite is
// done, absent or failed, or that this reading did not read, is not among them, so no refused read
// is sent again in the phase.
func RewriteWatched(result CheckResult) []int {
	var watched []int
	for ordinal, each := range result.Copies {
		rewrite, ok := each.Items[CheckRewrite]
		if !ok || rewrite.Differences["open"] == 0 || rewrite.Differences["failed"] > 0 {
			continue
		}
		answered := true
		for _, got := range each.Items {
			answered = answered && got.Coverage == 1
		}
		if answered {
			watched = append(watched, ordinal)
		}
	}
	return watched
}

// TimedOut is result where the rewrite phase ran out of time: on each copy of watched, a rewrite
// still open is unknown. A copy not in watched, such as one whose read was refused earlier, keeps
// its outcome. It writes into no map of result, which /metrics may be reading: each copy it changes
// gets a map of its own.
func TimedOut(result CheckResult, watched []int) CheckResult {
	out := result
	out.Copies = slices.Clone(result.Copies)
	for _, ordinal := range watched {
		if ordinal < 0 || ordinal >= len(out.Copies) {
			continue
		}
		rewrite, ok := out.Copies[ordinal].Items[CheckRewrite]
		if !ok || rewrite.Differences["open"] == 0 {
			continue
		}
		items := maps.Clone(out.Copies[ordinal].Items)
		rewrite.State = CheckUnknown
		items[CheckRewrite] = rewrite
		out.Copies[ordinal].Items = items
	}
	return out
}

// Carry keeps, for each item of next that a copy did not answer, the counts of previous with the
// outcome stale, where previous read it: a rewrite reading that fails after one that did not keeps
// what was last known, marked as such.
func Carry(previous, next CheckResult) CheckResult {
	for ordinal, each := range next.Copies {
		if ordinal >= len(previous.Copies) {
			break
		}
		for name, now := range each.Items {
			before, ok := previous.Copies[ordinal].Items[name]
			if !ok || (now.State != CheckUnknown && now.State != CheckUnavailable) {
				continue
			}
			if before.State == CheckPass || before.State == CheckFail || before.State == CheckPartial || before.State == CheckStale {
				before.State = CheckStale
				before.Code = now.Code
				each.Items[name] = before
			}
		}
	}
	return next
}

// queryRows sends statement and decodes each line of its JSONEachRow answer.
func queryRows[T any](ctx context.Context, client *eventstoreaccess.Client, statement string) ([]T, error) {
	answer, err := client.Query(ctx, statement)
	if err != nil {
		return nil, err
	}
	var rows []T
	for line := range strings.Lines(answer) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row T
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, &eventstoreaccess.Error{Status: 200, Code: 0, Detail: "a row that is not JSON"}
		}
		rows = append(rows, row)
	}
	return rows, nil
}
