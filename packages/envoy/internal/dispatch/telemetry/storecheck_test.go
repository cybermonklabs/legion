package telemetry_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// fakeCopy answers the store check's fixed statements as one copy of the store, with the rows a
// case plants. A statement it does not know is answered 400, so a new statement fails the case.
type fakeCopy struct {
	mu       sync.Mutex
	answers  map[string]string
	refused  map[string]int
	received []string
}

// The fragment of each fixed statement by which fakeCopy knows it, in the order it tries them.
var fakeStatements = []struct{ key, fragment string }{
	{"server", "serverUUID()"},
	{"recorded", "legion_schema_versions FINAL"},
	{"duplicates", "uniqExact(name, checksum, applied_checksum)"},
	{"tables", "FROM system.tables"},
	{"user", "currentUser()"},
	{"grants", "SHOW GRANTS"},
	{"keeper", "system.zookeeper_connection"},
	{"replicas", "system.replicas"},
	{"rewrite", "MATERIALIZE COLUMN"},
	{"changes", "system.mutations"},
	{"ddl", "system.distributed_ddl_queue"},
	{"parts", "system.parts"},
	{"held", "events.project_visibility"},
}

func (f *fakeCopy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	statement := string(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.received = append(f.received, statement)
	for _, known := range fakeStatements {
		if !strings.Contains(statement, known.fragment) {
			continue
		}
		if code := f.refused[known.key]; code != 0 {
			w.Header().Set("X-ClickHouse-Exception-Code", fmt.Sprint(code))
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, f.answers[known.key])
		return
	}
	http.Error(w, "no such statement in the fake", http.StatusBadRequest)
}

func jsonLines(t *testing.T, rows ...any) string {
	t.Helper()
	var text strings.Builder
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		text.Write(line)
		text.WriteByte('\n')
	}
	return text.String()
}

const (
	checkUser  = "legion_schema"
	viewQuery  = "CREATE VIEW events.v (`a` UInt8) DEFINER = legion_schema SQL SECURITY DEFINER AS SELECT 1 AS a"
	tableQuery = "CREATE TABLE events.t (`a` UInt8) ENGINE = ReplicatedMergeTree ORDER BY a"
	otherQuery = "CREATE TABLE events.o (`a` UInt8) ENGINE = ReplicatedMergeTree ORDER BY a"
)

// schemaGrantsText is SHOW GRANTS as ClickHouse answers it for a login that holds
// eventstoreaccess.SchemaGrants and no more.
func schemaGrantsText() string {
	var text strings.Builder
	for _, grant := range eventstoreaccess.SchemaGrants {
		text.WriteString("GRANT " + grant.Privileges + " ON " + grant.On + " TO " + checkUser)
		if grant.GrantOption {
			text.WriteString(" WITH GRANT OPTION")
		}
		text.WriteString("\n")
	}
	return text.String()
}

func recordedRows(t *testing.T, skip int) string {
	t.Helper()
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	var rows []any
	for _, migration := range migrations {
		if migration.Version == skip {
			continue
		}
		identity := migration.RecordedIdentity()
		rows = append(rows, map[string]any{"version": migration.Version, "name": identity.Name, "checksum": identity.Checksum, "applied_checksum": migration.AppliedChecksum()})
	}
	return jsonLines(t, rows...)
}

var cleanSnapshot = []telemetry.Visibility{
	{Project: "PUB", Visibility: "public", EventID: 7, Repositories: []string{"acme/pub"}},
	{Project: "PRI", Visibility: "private", EventID: 9, Repositories: []string{"acme/pri"}},
}

// servers numbers each fake copy, so that each answers a server identity of its own.
var servers atomic.Int64

// cleanCopy is a copy that matches this release, the expected definitions cleanDefinitions and
// cleanSnapshot in every item.
func cleanCopy(t *testing.T) *fakeCopy {
	t.Helper()
	return &fakeCopy{refused: map[string]int{}, answers: map[string]string{
		"server":     jsonLines(t, map[string]string{"id": fmt.Sprintf("00000000-0000-4000-8000-%012d", servers.Add(1))}),
		"recorded":   recordedRows(t, 0),
		"duplicates": "",
		"tables":     jsonLines(t, map[string]string{"name": "t", "create_table_query": tableQuery}, map[string]string{"name": "v", "create_table_query": viewQuery}, map[string]string{"name": ".inner_id.0b5c", "create_table_query": otherQuery}),
		"user":       jsonLines(t, map[string]string{"user": checkUser}),
		"grants":     schemaGrantsText(),
		"keeper":     jsonLines(t, map[string]int{"sessions": 1, "live": 1}),
		"replicas":   jsonLines(t, map[string]int{"tables": 3, "readonly": 0, "session_expired": 0, "lost_parts": 0, "inactive": 0, "queue_age": 0, "delay": 0}),
		"changes":    jsonLines(t, map[string]int{"open": 0, "failed": 0}),
		"ddl":        jsonLines(t, map[string]int{"unfinished": 0}),
		"rewrite":    jsonLines(t, map[string]any{"is_done": 1, "parts_to_do": 0, "failed": 0, "is_killed": 0, "partitions": []string{"all"}, "numbers": []int{5}}),
		"parts":      jsonLines(t, map[string]any{"partition_id": "all", "data_version": 5}),
		"held": jsonLines(t,
			map[string]any{"project": "PUB", "held_visibility": "public", "newest_event_id": 7, "held_repositories": []string{"acme/pub"}, "repositories_disagree": 0, "has_snapshot": 1},
			map[string]any{"project": "PRI", "held_visibility": "private", "newest_event_id": 9, "held_repositories": []string{"acme/pri"}, "repositories_disagree": 0, "has_snapshot": 1}),
	}}
}

func cleanDefinitions() map[string]string {
	table, _ := telemetry.DefinitionHash(tableQuery)
	view, _ := telemetry.DefinitionHash(viewQuery)
	return map[string]string{"t": table, "v": view}
}

func checkOf(t *testing.T, copies ...http.Handler) *telemetry.StoreCheck {
	t.Helper()
	var urls []string
	for _, handler := range copies {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		urls = append(urls, server.URL)
	}
	cfg := telemetry.Config{URL: urls[0], Schema: eventstoreaccess.Login{User: checkUser, Password: "example"}}
	if len(urls) > 1 {
		cfg.ReplicaURLs = urls
	}
	check, err := telemetry.NewStoreCheck(cfg)
	if err != nil {
		t.Fatal(err)
	}
	telemetry.SetExpectedDefinitions(check, cleanDefinitions())
	return check
}

func wantItem(t *testing.T, result telemetry.CheckResult, ordinal int, item, state string, differences map[string]float64) {
	t.Helper()
	got, ok := result.Copies[ordinal].Items[item]
	if !ok {
		t.Errorf("copy %d reports no %s", ordinal, item)
		return
	}
	if got.State != state {
		t.Errorf("copy %d %s: state %s (coverage %v, code %d, differences %v), want %s", ordinal, item, got.State, got.Coverage, got.Code, got.Differences, state)
	}
	for kind, want := range differences {
		if got.Differences[kind] != want {
			t.Errorf("copy %d %s: %s = %v, want %v", ordinal, item, kind, got.Differences[kind], want)
		}
	}
}

// A copy that matches this release in every item passes every item, at boot and when done, and its
// visibility control holds. This is the case each planted difference below departs from.
func TestTheStoreCheckPassesACopyThatMatchesInEveryItem(t *testing.T) {
	t.Parallel()
	first, second := cleanCopy(t), cleanCopy(t)
	check := checkOf(t, first, second)
	done := check.Done(t.Context(), cleanSnapshot, nil)
	for ordinal := range 2 {
		for _, item := range telemetry.CheckCopyItems(telemetry.CheckPhaseDone, ordinal, 2) {
			wantItem(t, done, ordinal, item, telemetry.CheckPass, nil)
		}
	}
	if !done.Control {
		t.Error("the visibility control does not hold for a snapshot and copies that match")
	}
	boot := check.Boot(t.Context())
	for _, item := range telemetry.CheckCopyItems(telemetry.CheckPhaseBoot, 1, 2) {
		wantItem(t, boot, 1, item, telemetry.CheckPass, nil)
	}
	if _, reported := boot.Copies[0].Items[telemetry.CheckVisibility]; reported {
		t.Error("the boot phase reports visibility, which it does not read")
	}
	for _, statement := range first.received {
		if !knownStatement(statement) {
			t.Errorf("the check sent a statement that is none of its fixed statements: %q", statement)
		}
	}
}

func knownStatement(statement string) bool {
	for _, fixed := range telemetry.CheckStatements {
		if statement == fixed {
			return true
		}
	}
	return false
}

// Each item counts a difference planted in it, in each direction where it has two: the positive
// control of every item.
func TestTheStoreCheckCountsAPlantedDifferenceInEachItem(t *testing.T) {
	t.Parallel()
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	last := migrations[len(migrations)-1]
	first, second := cleanCopy(t), cleanCopy(t)
	versions := recordedRows(t, last.Version) +
		jsonLines(t, map[string]any{"version": 1, "name": "1_gone.up.sql", "checksum": strings.Repeat("0", 64), "applied_checksum": strings.Repeat("0", 64)},
			map[string]any{"version": migrations[0].Version, "name": migrations[0].Name, "checksum": strings.Repeat("1", 64), "applied_checksum": strings.Repeat("1", 64)})
	second.answers["recorded"] = strings.Replace(versions, recordedLine(t, migrations[0].Version), "", 1)
	second.answers["duplicates"] = jsonLines(t, map[string]int{"version": migrations[1].Version})
	second.answers["tables"] = jsonLines(t,
		map[string]string{"name": "v", "create_table_query": strings.Replace(viewQuery, "DEFINER = legion_schema", "DEFINER = someone_else", 1) + " WHERE 1"},
		map[string]string{"name": "o", "create_table_query": otherQuery})
	second.answers["grants"] = strings.Replace(schemaGrantsText(), "SELECT, ", "", 1) + "GRANT SHOW USERS ON *.* TO legion_schema\nGRANT legion_admin TO legion_schema\n"
	second.answers["keeper"] = jsonLines(t, map[string]int{"sessions": 1, "live": 0})
	second.answers["replicas"] = jsonLines(t, map[string]int{"tables": 3, "readonly": 1, "session_expired": 1, "lost_parts": 2, "inactive": 1, "queue_age": 120, "delay": 30})
	second.answers["changes"] = jsonLines(t, map[string]int{"open": 2, "failed": 1})
	second.answers["ddl"] = jsonLines(t, map[string]int{"unfinished": 3})
	second.answers["rewrite"] = jsonLines(t, map[string]any{"is_done": 0, "parts_to_do": 4, "failed": 1, "is_killed": 1, "partitions": []string{"all"}, "numbers": []int{5}})
	second.answers["parts"] = jsonLines(t, map[string]any{"partition_id": "all", "data_version": 4}, map[string]any{"partition_id": "all", "data_version": 5})
	second.answers["held"] = jsonLines(t,
		map[string]any{"project": "PUB", "held_visibility": "private", "newest_event_id": 7, "held_repositories": []string{"acme/pub"}, "repositories_disagree": 0, "has_snapshot": 1},
		map[string]any{"project": "PRI", "held_visibility": "private", "newest_event_id": 8, "held_repositories": []string{"acme/pri"}, "repositories_disagree": 0, "has_snapshot": 1},
		map[string]any{"project": "OLD", "held_visibility": "public", "newest_event_id": 3, "held_repositories": []string{}, "repositories_disagree": 0, "has_snapshot": 1})
	snapshot := append(append([]telemetry.Visibility{}, cleanSnapshot...), telemetry.Visibility{Project: "NEW", Visibility: "private", EventID: 11})
	check := checkOf(t, first, second)

	done := check.Done(t.Context(), snapshot, nil)
	wantItem(t, done, 1, telemetry.CheckVersions, telemetry.CheckFail, map[string]float64{"absent": 1, "pending": 0, "unknown": 1, "mismatched": 1, "duplicate": 1})
	wantItem(t, done, 1, telemetry.CheckDefinitions, telemetry.CheckFail, map[string]float64{"absent": 1, "different": 1, "extra": 1})
	wantItem(t, done, 1, telemetry.CheckRights, telemetry.CheckFail, map[string]float64{"missing": 1, "extra": 1, "role": 1, "definer": 1})
	wantItem(t, done, 1, telemetry.CheckKeeper, telemetry.CheckFail, map[string]float64{"no_session": 1})
	wantItem(t, done, 1, telemetry.CheckReplicas, telemetry.CheckFail, map[string]float64{"readonly": 1, "session_expired": 1, "lost_parts": 2, "inactive": 1})
	wantItem(t, done, 1, telemetry.CheckChanges, telemetry.CheckFail, map[string]float64{"open": 2, "failed": 1, "unfinished_ddl": 3})
	wantItem(t, done, 1, telemetry.CheckRewrite, telemetry.CheckFail, map[string]float64{"failed": 1, "old_parts": 1})
	wantItem(t, done, 1, telemetry.CheckVisibility, telemetry.CheckFail, map[string]float64{"missing": 1, "extra": 1, "stale": 1, "different": 1})
	wantItem(t, done, 1, telemetry.CheckVersionsBetween, telemetry.CheckFail, map[string]float64{"different": 3})
	wantItem(t, done, 1, telemetry.CheckDefinitionsBetween, telemetry.CheckFail, map[string]float64{"different": 3})
	wantItem(t, done, 1, telemetry.CheckVisibilityBetween, telemetry.CheckFail, map[string]float64{"different": 3})
	wantItem(t, done, 0, telemetry.CheckVisibility, telemetry.CheckFail, map[string]float64{"missing": 1})
	if replicas := done.Copies[1].Items[telemetry.CheckReplicas]; replicas.Measures["queue_age_seconds"] != 120 || replicas.Measures["delay_seconds"] != 30 {
		t.Errorf("replicas' measures are %v, want a queue age of 120 s and a delay of 30 s", replicas.Measures)
	}
	if rewrite := done.Copies[1].Items[telemetry.CheckRewrite]; rewrite.Measures["parts_to_do"] != 4 {
		t.Errorf("the rewrite's parts to do are %v, want 4", rewrite.Measures["parts_to_do"])
	}
	if watched := telemetry.RewriteWatched(done); slices.Contains(watched, 1) {
		t.Errorf("RewriteWatched = %v, want copy 1 left out: its failed rewrite ends its watching", watched)
	}

	boot := check.Boot(t.Context())
	wantItem(t, boot, 1, telemetry.CheckVersions, telemetry.CheckFail, map[string]float64{"pending": 1, "absent": 0})
	wantItem(t, boot, 1, telemetry.CheckDefinitions, telemetry.CheckPartial, map[string]float64{"absent": 1, "different": 1, "extra": 1})
	wantItem(t, boot, 0, telemetry.CheckVersions, telemetry.CheckPass, map[string]float64{"pending": 0})
}

func recordedLine(t *testing.T, version int) string {
	t.Helper()
	for line := range strings.Lines(recordedRows(t, 0)) {
		if strings.HasPrefix(line, `{"applied_checksum":`) && strings.Contains(line, fmt.Sprintf(`"version":%d}`, version)) {
			return line
		}
	}
	t.Fatalf("no recorded row of version %d", version)
	return ""
}

// At boot, a version this release holds that the copy does not record yet is pending, no drift; so
// is the rewrite that its migration has still to queue, which is unknown, not failed.
func TestTheStoreCheckKeepsPendingVersionsApartFromDriftAtBoot(t *testing.T) {
	t.Parallel()
	fresh := cleanCopy(t)
	fresh.answers["recorded"] = ""
	fresh.refused["recorded"] = 60
	fresh.refused["duplicates"] = 60
	fresh.answers["rewrite"] = ""
	boot := checkOf(t, fresh).Boot(t.Context())
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	wantItem(t, boot, 0, telemetry.CheckVersions, telemetry.CheckPass, map[string]float64{"pending": float64(len(migrations)), "absent": 0})
	wantItem(t, boot, 0, telemetry.CheckRewrite, telemetry.CheckUnknown, map[string]float64{"absent": 1})
	wantItem(t, boot, 0, telemetry.CheckVersionsBetween, telemetry.CheckUnavailable, nil)
}

// A read the login's rights refuse (ClickHouse code 497) makes its item unknown, carries the code,
// and is sent once: the check asks for no right and does not try again.
func TestAReadTheLoginMayNotMakeIsUnknownAndSentOnce(t *testing.T) {
	t.Parallel()
	refusing := cleanCopy(t)
	refusing.refused["keeper"] = 497
	refusing.refused["ddl"] = 497
	done := checkOf(t, refusing).Done(t.Context(), cleanSnapshot, nil)
	keeper := done.Copies[0].Items[telemetry.CheckKeeper]
	if keeper.State != telemetry.CheckUnknown || keeper.Code != 497 || keeper.Coverage != 0 {
		t.Errorf("keeper = %+v, want unknown with code 497 and no coverage", keeper)
	}
	changes := done.Copies[0].Items[telemetry.CheckChanges]
	if changes.State != telemetry.CheckPartial || changes.Coverage != 0.5 {
		t.Errorf("changes = %+v, want partial at half coverage: its table changes read, its DDL queue refused", changes)
	}
	sent := 0
	for _, statement := range refusing.received {
		if strings.Contains(statement, "zookeeper_connection") {
			sent++
		}
	}
	if sent != 1 {
		t.Errorf("the check sent the refused keeper read %d times, want once", sent)
	}
}

// hangingStatement answers as its fakeCopy does, except a statement that holds fragment, which it
// holds until the client gives up on it.
type hangingStatement struct {
	*fakeCopy
	fragment string
	held     atomic.Int32
}

func (h *hangingStatement) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if strings.Contains(string(body), h.fragment) {
		h.held.Add(1)
		<-r.Context().Done()
		return
	}
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	h.fakeCopy.ServeHTTP(w, r)
}

// A read that does not end within the copy's bound is unknown with no code, and is sent once: a
// case apart from a refused read (TestAReadTheLoginMayNotMakeIsUnknownAndSentOnce), as nothing
// refused it. The check ends within its bound. A rewrite read cut at its bound leaves that copy
// out of the copies the rewrite phase reads again.
func TestAReadThatDoesNotEndInTimeIsUnknownAndSentOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, fragment, item string
		read                 func(*telemetry.StoreCheck) telemetry.CheckResult
	}{
		{"keeper", "system.zookeeper_connection", telemetry.CheckKeeper, func(check *telemetry.StoreCheck) telemetry.CheckResult {
			return check.Done(t.Context(), cleanSnapshot, nil)
		}},
		{"rewrite", "MATERIALIZE COLUMN", telemetry.CheckRewrite, func(check *telemetry.StoreCheck) telemetry.CheckResult {
			return check.Rewrite(t.Context())
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			hanging := &hangingStatement{fakeCopy: cleanCopy(t), fragment: c.fragment}
			check := checkOf(t, hanging)
			check.CopyTimeout = 2 * time.Second
			began := time.Now()
			result := c.read(check)
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("the check took %s with a read that does not end, want it within its bound", took)
			}
			if got := result.Copies[0].Items[c.item]; got.State != telemetry.CheckUnknown || got.Code != 0 || got.Coverage != 0 {
				t.Errorf("%s = %+v, want unknown with no code and no coverage", c.item, got)
			}
			if held := hanging.held.Load(); held != 1 {
				t.Errorf("the check sent the read that does not end %d times, want once", held)
			}
			if watched := telemetry.RewriteWatched(result); len(watched) != 0 {
				t.Errorf("RewriteWatched = %v, want none: a cut read is not read again", watched)
			}
		})
	}
}

// Two URLs of one server are no two copies: each between item of a copy that answers the same
// server identity (serverUUID()) as copy 0 fails, at boot and when done, though all else matches.
// Control: two servers that match in every item pass (TestTheStoreCheckPassesACopyThatMatchesInEveryItem).
func TestTwoURLsOfOneServerFailEveryBetweenItem(t *testing.T) {
	t.Parallel()
	first, second := cleanCopy(t), cleanCopy(t)
	second.answers["server"] = first.answers["server"]
	check := checkOf(t, first, second)
	for phase, result := range map[string]telemetry.CheckResult{
		telemetry.CheckPhaseBoot: check.Boot(t.Context()),
		telemetry.CheckPhaseDone: check.Done(t.Context(), cleanSnapshot, nil),
	} {
		for _, item := range telemetry.CheckPhaseItems(phase) {
			if strings.HasSuffix(item, "_between") {
				wantItem(t, result, 1, item, telemetry.CheckFail, map[string]float64{"same_server": 1})
			}
		}
	}
}

// A server identity that was not read shows no two servers: no between item of that copy passes,
// and each carries the refusal's code. Control: the clean pair passes (TestTheStoreCheckPassesACopyThatMatchesInEveryItem).
func TestAServerIdentityNotReadLeavesNoBetweenItemPassing(t *testing.T) {
	t.Parallel()
	first, second := cleanCopy(t), cleanCopy(t)
	second.refused["server"] = 497
	done := checkOf(t, first, second).Done(t.Context(), cleanSnapshot, nil)
	for _, item := range []string{telemetry.CheckVersionsBetween, telemetry.CheckDefinitionsBetween, telemetry.CheckVisibilityBetween} {
		if got := done.Copies[1].Items[item]; got.State != telemetry.CheckPartial || got.Code != 497 || got.Coverage != 0.5 {
			t.Errorf("%s = %+v, want partial at half coverage with code 497", item, got)
		}
	}
}

// A refused read of the DDL queue ends the copy's rewrite watching, though its rewrite is open: the
// rewrite phase sends no refused read again. Control: the same open rewrite with every read
// answered is watched.
func TestARefusedDDLReadEndsTheRewriteWatching(t *testing.T) {
	t.Parallel()
	open := func() *fakeCopy {
		copy := cleanCopy(t)
		copy.answers["rewrite"] = jsonLines(t, map[string]any{"is_done": 0, "parts_to_do": 4, "failed": 0, "is_killed": 0, "partitions": []string{"all"}, "numbers": []int{5}})
		return copy
	}
	if watched := telemetry.RewriteWatched(checkOf(t, open()).Rewrite(t.Context())); !slices.Equal(watched, []int{0}) {
		t.Fatalf("an open rewrite with every read answered: RewriteWatched = %v, want copy 0", watched)
	}
	refusing := open()
	refusing.refused["ddl"] = 497
	if watched := telemetry.RewriteWatched(checkOf(t, refusing).Rewrite(t.Context())); len(watched) != 0 {
		t.Errorf("an open rewrite beside a refused DDL read: RewriteWatched = %v, want none", watched)
	}
}

// A copy that does not answer is unavailable in every item, and so is each comparison with it, and
// the check ends within its bound rather than wait.
func TestAnUnreachableCopyIsUnavailable(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	unreachable := closed.URL
	closed.Close()
	reachable := httptest.NewServer(cleanCopy(t))
	t.Cleanup(reachable.Close)
	check, err := telemetry.NewStoreCheck(telemetry.Config{URL: reachable.URL, ReplicaURLs: []string{reachable.URL, unreachable}, Schema: eventstoreaccess.Login{User: checkUser}})
	if err != nil {
		t.Fatal(err)
	}
	telemetry.SetExpectedDefinitions(check, cleanDefinitions())
	check.CopyTimeout = 10 * time.Second
	began := time.Now()
	done := check.Done(t.Context(), cleanSnapshot, nil)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the check took %s with a copy that refuses connections, want it within its bound", took)
	}
	for _, item := range telemetry.CheckCopyItems(telemetry.CheckPhaseDone, 1, 2) {
		wantItem(t, done, 1, item, telemetry.CheckUnavailable, nil)
	}
	wantItem(t, done, 0, telemetry.CheckVersions, telemetry.CheckPass, nil)
	if done.Copies[1].Completed.IsZero() {
		t.Error("the unreachable copy reports no completion time; time and coverage are reported on failure too")
	}
}

// Dispatch's read of its visibility failing leaves the visibility unknown, not passed, and the
// control unset.
func TestAFailedSnapshotLeavesTheVisibilityUnknown(t *testing.T) {
	t.Parallel()
	done := checkOf(t, cleanCopy(t)).Done(t.Context(), nil, fmt.Errorf("the read of each project's visibility failed"))
	if visibility := done.Copies[0].Items[telemetry.CheckVisibility]; visibility.State != telemetry.CheckPartial || visibility.Coverage != 0.5 {
		t.Errorf("visibility = %+v, want partial at half coverage: the copy read, the snapshot not", visibility)
	}
	if done.Control {
		t.Error("the control holds without a snapshot")
	}
}

// A rewrite still open at the end of the rewrite phase is unknown; a reading that fails after one
// that did not keeps what was last read, marked stale.
func TestTheRewritePhaseEndsUnknownAndKeepsItsLastReadingStale(t *testing.T) {
	t.Parallel()
	running := cleanCopy(t)
	running.answers["rewrite"] = jsonLines(t, map[string]any{"is_done": 0, "parts_to_do": 4, "failed": 0, "is_killed": 0, "partitions": []string{"all"}, "numbers": []int{5}})
	check := checkOf(t, running)
	first := check.Rewrite(t.Context())
	wantItem(t, first, 0, telemetry.CheckRewrite, telemetry.CheckPartial, map[string]float64{"open": 1})
	if watched := telemetry.RewriteWatched(first); !slices.Equal(watched, []int{0}) {
		t.Errorf("RewriteWatched = %v, want copy 0, whose rewrite is open", watched)
	}
	running.mu.Lock()
	running.refused["rewrite"] = 241
	running.mu.Unlock()
	carried := telemetry.Carry(first, check.Rewrite(t.Context()))
	wantItem(t, carried, 0, telemetry.CheckRewrite, telemetry.CheckStale, map[string]float64{"open": 1})
	if code := carried.Copies[0].Items[telemetry.CheckRewrite].Code; code != 241 {
		t.Errorf("the stale rewrite carries code %d, want the failed reading's 241", code)
	}
	wantItem(t, telemetry.TimedOut(first, []int{0}), 0, telemetry.CheckRewrite, telemetry.CheckUnknown, nil)
	retrying := cleanCopy(t)
	retrying.answers["rewrite"] = jsonLines(t, map[string]any{"is_done": 0, "parts_to_do": 2, "failed": 1, "is_killed": 0, "partitions": []string{"all"}, "numbers": []int{5}})
	again := checkOf(t, retrying).Rewrite(t.Context())
	wantItem(t, again, 0, telemetry.CheckRewrite, telemetry.CheckPartial, map[string]float64{"open": 1, "failed": 0})
	if watched := telemetry.RewriteWatched(again); !slices.Equal(watched, []int{0}) {
		t.Errorf("a rewrite whose failed part ClickHouse retries: RewriteWatched = %v, want copy 0, still open", watched)
	}
}

// SHOW GRANTS reads as tuples of privilege, target and grant option, so the order ClickHouse lists
// them in and how it splits them across lines change nothing.
func TestTheRightsCompareEachPrivilege(t *testing.T) {
	t.Parallel()
	if missing, extra, roles, _ := telemetry.CompareGrants(schemaGrantsText()); missing != 0 || extra != 0 || roles != 0 {
		t.Errorf("the expected grants compare as %d missing, %d extra, %d roles, want none", missing, extra, roles)
	}
	split := strings.Replace(schemaGrantsText(), "GRANT SELECT, INSERT, ", "GRANT INSERT ON events.* TO legion_schema WITH GRANT OPTION\nGRANT SELECT, ", 1)
	if missing, extra, _, _ := telemetry.CompareGrants(split); missing != 0 || extra != 0 {
		t.Errorf("the expected grants split across lines compare as %d missing, %d extra, want none", missing, extra)
	}
	withoutOption := strings.Replace(schemaGrantsText(), " WITH GRANT OPTION", "", 1)
	if missing, extra, _, _ := telemetry.CompareGrants(withoutOption); missing != 8 || extra != 8 {
		t.Errorf("the grants without their grant option compare as %d missing, %d extra, want 8 of each", missing, extra)
	}
	revoked := schemaGrantsText() + "REVOKE SELECT, INSERT ON events.github_deliveries FROM legion_schema\n"
	if missing, extra, _, _ := telemetry.CompareGrants(revoked); missing != 2 || extra != 0 {
		t.Errorf("a REVOKE of two privileges on one table compares as %d missing, %d extra, want 2 missing", missing, extra)
	}
	columns := schemaGrantsText() + "REVOKE SELECT(delivery_id, repository) ON events.github_deliveries FROM legion_schema\n"
	if missing, _, _, _ := telemetry.CompareGrants(columns); missing != 1 {
		t.Errorf("a REVOKE of one privilege on two columns compares as %d missing, want 1", missing)
	}
	if _, _, _, unknown := telemetry.CompareGrants(schemaGrantsText() + "GRANTED SELECT ON events.* TO legion_schema\n"); unknown != 1 {
		t.Errorf("a line that is neither GRANT ... TO nor REVOKE counts %d unknown, want 1", unknown)
	}
	unreadable := cleanCopy(t)
	unreadable.answers["grants"] = schemaGrantsText() + "GRANT SELECT ON events.*\n"
	wantItem(t, checkOf(t, unreadable).Done(t.Context(), cleanSnapshot, nil), 0, telemetry.CheckRights, telemetry.CheckPartial, nil)
	// The text ClickHouse 26.8.34.13 answered in CI for the harness's schema login: it writes the
	// global CREATE ROLE grant as ON *.
	answered := "GRANT CLUSTER ON *.* TO legion_schema\n" +
		"GRANT CREATE ROLE ON * TO legion_schema\n" +
		"GRANT SELECT, INSERT, ALTER TABLE, ALTER VIEW, CREATE TABLE, CREATE VIEW, DROP TABLE, DROP VIEW ON events.* TO legion_schema WITH GRANT OPTION\n" +
		"GRANT ALTER ROLE ON legion_dispatch_reader TO legion_schema\n" +
		"GRANT ALTER ROLE ON legion_reader TO legion_schema\n"
	if missing, extra, roles, _ := telemetry.CompareGrants(answered); missing != 0 || extra != 0 || roles != 0 {
		t.Errorf("the grants ClickHouse answered compare as %d missing, %d extra, %d roles, want none", missing, extra, roles)
	}
}

// The definition's hash leaves out the definer, whose name each deployment chooses, and keeps every
// other word.
func TestTheDefinitionHashLeavesOutTheDefinerAlone(t *testing.T) {
	t.Parallel()
	ours, definer := telemetry.DefinitionHash(viewQuery)
	theirs, other := telemetry.DefinitionHash(strings.Replace(viewQuery, "DEFINER = legion_schema", "DEFINER = `prod schema`", 1))
	if ours != theirs || definer != "legion_schema" || other != "prod schema" {
		t.Errorf("hashes %s and %s, definers %q and %q, want one hash and the two definers", ours, theirs, definer, other)
	}
	if changed, _ := telemetry.DefinitionHash(strings.Replace(viewQuery, "SELECT 1", "SELECT 2", 1)); changed == ours {
		t.Error("a changed definition hashes as the one it changed")
	}
	if _, none := telemetry.DefinitionHash(tableQuery); none != "" {
		t.Errorf("a table with no DEFINER clause names definer %q", none)
	}
}

func TestTheDefinitionsFileParses(t *testing.T) {
	t.Parallel()
	if _, err := telemetry.ExpectedDefinitions(); err != nil {
		t.Fatal(err)
	}
	round, err := telemetry.ParseDefinitions(formatDefinitions(cleanDefinitions()))
	if err != nil || len(round) != 2 {
		t.Fatalf("a formatted file parses as %v, %v, want its two objects", round, err)
	}
}

// formatDefinitions writes definitions in the form telemetry.ParseDefinitions reads, the form of
// storecheck_definitions.tsv.
func formatDefinitions(definitions map[string]string) string {
	var text strings.Builder
	text.WriteString("# Each object of the events database that the migrations make on a fresh store, and the sha256 of\n")
	text.WriteString("# its create_table_query with its DEFINER clause taken out (telemetry.DefinitionHash).\n")
	text.WriteString("# Generated by TestTheStoreCheckDefinitionsAreCurrent; do not edit.\n")
	for _, name := range slices.Sorted(maps.Keys(definitions)) {
		text.WriteString(name + "\t" + definitions[name] + "\n")
	}
	return text.String()
}

// storeCheckDefinitionsWriteEnv names a file to which TestTheStoreCheckDefinitionsAreCurrent writes
// the definitions it read, for a run whose sandbox can write it.
const storeCheckDefinitionsWriteEnv = "TELEMETRY_STORE_CHECK_DEFINITIONS_OUT"

// The expected definitions are those of a fresh store with every migration applied in version
// order, on the test harness's pinned ClickHouse. When they are not, the test prints the file that
// is, and writes it to $TEST_UNDECLARED_OUTPUTS_DIR (and to TELEMETRY_STORE_CHECK_DEFINITIONS_OUT
// where set).
func TestTheStoreCheckDefinitionsAreCurrent(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.Migrate(t)
	answer, err := store.Client(telemetrytest.Schema).Query(t.Context(), "SELECT name, create_table_query FROM system.tables WHERE database = 'events' AND NOT startsWith(name, '.inner') ORDER BY name FORMAT JSONEachRow")
	if err != nil {
		t.Fatalf("read the fresh store's definitions as the schema login: %v", err)
	}
	fresh := map[string]string{}
	for line := range strings.Lines(answer) {
		var row struct {
			Name  string `json:"name"`
			Query string `json:"create_table_query"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("a row of system.tables that is not JSON: %v", err)
		}
		fresh[row.Name], _ = telemetry.DefinitionHash(row.Query)
	}
	expected, err := telemetry.ExpectedDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh) == 0 {
		t.Fatal("the fresh store holds no object in events, so nothing was compared")
	}
	text := formatDefinitions(fresh)
	if text == formatDefinitions(expected) {
		return
	}
	if dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, telemetry.DefinitionsFile), []byte(text), 0o644)
	}
	if out := os.Getenv(storeCheckDefinitionsWriteEnv); out != "" {
		_ = os.WriteFile(out, []byte(text), 0o644)
	}
	t.Fatalf("internal/dispatch/telemetry/%s is not the definitions of a fresh store with every migration applied. "+
		"Regenerate it: bazel test //packages/envoy/internal/dispatch/telemetry:telemetry_containers_store_check_definitions_test "+
		"--test_env=%s=$PWD/packages/envoy/internal/dispatch/telemetry/%s --sandbox_writable_path=$PWD/packages/envoy/internal/dispatch/telemetry "+
		"(or copy it from the test's outputs), then commit it. The file it should hold:\n%s", telemetry.DefinitionsFile, storeCheckDefinitionsWriteEnv, telemetry.DefinitionsFile, text)
}

// The check's real statements read a migrated store of the harness's pinned ClickHouse as the
// schema login, which holds no grant on a system table. ClickHouse 26.8 requires one to read
// system.zookeeper_connection, system.replicas, system.mutations, system.distributed_ddl_queue and
// system.parts (access_control_improvements.select_from_system_db_requires_grant is true where the
// server config leaves it out, as the harness's does; production's config turns it on). So, as in
// production: the versions,
// definitions (against the expected definitions file), rights and visibility pass; keeper, replicas,
// changes and rewrite are unknown with code 497 and read nothing; and the refused rewrite does not
// read as open, so the rewrite phase does not read it again.
func TestTheStoreCheckReadsAFreshStore(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.Migrate(t)
	projects := []telemetry.Visibility{{Project: "CHK", Visibility: "private", EventID: 1, Repositories: []string{"acme/chk"}}}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), projects); err != nil {
		t.Fatal(err)
	}
	check, err := telemetry.NewStoreCheck(telemetry.Config{URL: store.URL, Schema: telemetrytest.Schema})
	if err != nil {
		t.Fatal(err)
	}
	done := check.Done(t.Context(), projects, nil)
	for _, item := range []string{telemetry.CheckVersions, telemetry.CheckRights, telemetry.CheckVisibility, telemetry.CheckDefinitions} {
		wantItem(t, done, 0, item, telemetry.CheckPass, nil)
	}
	for _, item := range []string{telemetry.CheckKeeper, telemetry.CheckReplicas, telemetry.CheckChanges, telemetry.CheckRewrite} {
		if got := done.Copies[0].Items[item]; got.State != telemetry.CheckUnknown || got.Code != 497 || got.Coverage != 0 {
			t.Errorf("%s = %+v, want unknown with code 497 and no coverage: the schema login holds no grant on a system table", item, got)
		}
	}
	rewrite := check.Rewrite(t.Context())
	if got := rewrite.Copies[0].Items[telemetry.CheckRewrite]; got.State != telemetry.CheckUnknown || got.Code != 497 {
		t.Errorf("the rewrite phase's read = %+v, want unknown with code 497", got)
	}
	if watched := telemetry.RewriteWatched(rewrite); len(watched) != 0 {
		t.Errorf("a refused rewrite read: RewriteWatched = %v, want none, so the phase reads it once", watched)
	}
	if !done.Control {
		t.Error("the visibility control does not hold on a store that holds the snapshot's project")
	}
	// The same statements as the harness's admin, who may read the system tables: the server
	// answers each of the four, so no column or table name in them is wrong.
	admin, err := telemetry.NewStoreCheck(telemetry.Config{URL: store.URL, Schema: telemetrytest.Admin})
	if err != nil {
		t.Fatal(err)
	}
	asAdmin := admin.Done(t.Context(), projects, nil)
	for _, item := range []string{telemetry.CheckKeeper, telemetry.CheckReplicas, telemetry.CheckChanges, telemetry.CheckRewrite} {
		if got := asAdmin.Copies[0].Items[item]; got.Code != 0 || got.State == telemetry.CheckUnavailable {
			t.Errorf("as the admin, %s = %+v, want its statements answered", item, got)
		}
	}
	// Two texts of the one harness server as two copies, read as the schema login: ClickHouse
	// answers serverUUID() to that login, and it is one identity, so each between item of copy 1
	// fails with same_server and its reads are all read, and no item of a copy changes.
	other := otherTextOf(t, store.URL)
	twin, err := telemetry.NewStoreCheck(telemetry.Config{URL: store.URL, ReplicaURLs: []string{store.URL, other}, Schema: telemetrytest.Schema})
	if err != nil {
		t.Fatal(err)
	}
	twinDone := twin.Done(t.Context(), projects, nil)
	for _, item := range []string{telemetry.CheckVersionsBetween, telemetry.CheckDefinitionsBetween, telemetry.CheckVisibilityBetween} {
		got := twinDone.Copies[1].Items[item]
		t.Logf("two texts of one server as the schema login: copy 1 %s = %+v", item, got)
		// The control, on purpose the wrong way: it wants two servers.
		if got.State != telemetry.CheckPass || got.Differences["same_server"] != 0 || got.Differences["different"] != 0 || got.Code != 0 || got.Coverage != 1 {
			t.Errorf("copy 1 %s = %+v, want pass with same_server 0, no difference, code 0 and coverage 1", item, got)
		}
	}
	for ordinal := range 2 {
		for _, item := range telemetry.CheckCopyItems(telemetry.CheckPhaseDone, ordinal, 2) {
			if strings.HasSuffix(item, "_between") {
				continue
			}
			want, got := done.Copies[0].Items[item], twinDone.Copies[ordinal].Items[item]
			if got.State != want.State || got.Code != want.Code || got.Coverage != want.Coverage || !maps.Equal(got.Differences, want.Differences) {
				t.Errorf("copy %d %s = %+v, want it as the check of one copy read it: %+v", ordinal, item, got, want)
			}
		}
	}
	if t.Failed() {
		t.Logf("SHOW GRANTS on the harness store:\n%s", store.Query(t, telemetrytest.Schema, "SHOW GRANTS"))
	}
}

// otherTextOf answers a URL of the server at base written another way: an IPv4 host as the
// IPv4-mapped IPv6 address, which dials the same address, or a host name as its first IPv4 address.
func otherTextOf(t *testing.T, base string) string {
	t.Helper()
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	host, port := parsed.Hostname(), parsed.Port()
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		parsed.Host = net.JoinHostPort("::ffff:"+ip.To4().String(), port)
	} else {
		addresses, err := net.DefaultResolver.LookupHost(t.Context(), host)
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range addresses {
			if ip := net.ParseIP(address); ip != nil && ip.To4() != nil {
				parsed.Host = net.JoinHostPort(address, port)
				break
			}
		}
	}
	other := parsed.String()
	if other == base {
		t.Fatalf("found no other text for %s", base)
	}
	t.Logf("copy 0 is %s, copy 1 is %s", base, other)
	return other
}

// A replicas read that lists no replicated table of events inspected nothing: it is unknown, not a
// pass. Control: the clean copy lists three and passes (TestTheStoreCheckPassesACopyThatMatchesInEveryItem).
func TestAReplicasReadOfNoTableIsUnknown(t *testing.T) {
	t.Parallel()
	empty := cleanCopy(t)
	empty.answers["replicas"] = jsonLines(t, map[string]int{"tables": 0, "readonly": 0, "session_expired": 0, "lost_parts": 0, "inactive": 0, "queue_age": 0, "delay": 0})
	done := checkOf(t, empty).Done(t.Context(), cleanSnapshot, nil)
	wantItem(t, done, 0, telemetry.CheckReplicas, telemetry.CheckUnknown, nil)
}
