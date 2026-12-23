package lonecrinventory

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// at is a diagnostic of api's pass at line of file, a path in api's directory.
func at(file string, line int, message string) string {
	return fmt.Sprintf("internal/dispatch/api: internal/dispatch/api/%s:%d: lonecrinventory: %s", file, line, message)
}

func missing(inventory string, line int, message string) string {
	return at("routes.go", line, "reached identifier route/field/branch missing from internal/dispatch/api/testdata/"+inventory+": "+message)
}

func unreached(inventory string, line int, message string) string {
	return at("testdata/"+inventory, line, "inventory entry or side list disagrees with mounted source: "+message)
}

func unrefused(inventory string, line int, message string) string {
	return at("testdata/"+inventory, line, "refuses entry whose write path does not reach its loneCR<Field>Refusal helper: "+message)
}

func expect(t *testing.T, dir string, inventory string, want ...string) {
	t.Helper()
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, dir, newAnalyzer(inventory), linttest.Unmatched, routes.APIPackage), want...)
}

// The inventory that lists every read of the testdata's routes is not reported: each body-actor
// entry point, a nil actor notInventoried names, ?session and the label filter at both versions
// with their HEAD entries, ?session on a write that calls actingPerson's reader itself, whose
// refusal is no site of the route's own, a body act, the actor arms of a state and a kind union
// (one through a pointer and an embedded struct), refusal helpers reached directly, through an
// interface method, a package-level variable and a closure, warned fields named by a literal, a
// constant, a bound parameter, a ranged-over literal and a run-time value, a test hook at both
// versions, keyed and unkeyed mounts, a helper branch its caller's argument prunes, side list items
// of methods that are no HTTP method, and an unread-at-base entry on a route that reads nothing.
func TestACleanInventoryIsNotReported(t *testing.T) {
	t.Parallel()
	expect(t, analysistest.TestData(), InventoryFile)
}

// Each read with no entry is reported at its route's declaration: each body-actor entry point and
// bearerSessionActor itself, one of them under an unread-at-base entry, which lists no read, a nil
// actor notInventoried no longer names, ?session on a GET, on its HEAD and on a write through
// actingPerson's reader, a body act, the label filter on a GET and on its HEAD, a refusal helper, a
// warned field, a warned run-time field, and an actor arm of a state and of a kind union; and an
// entry whose GET or HEAD twin was deleted with it, at the entry.
func TestAReadWithNoEntryIsReported(t *testing.T) {
	t.Parallel()
	const inventory = "missing.json"
	bodyActor := func(line int, route string) string {
		return missing(inventory, line, route+": reaches api.bearerSessionActor (body actor.id) with no row-1 inventory entry")
	}
	expect(t, analysistest.TestData(), "testdata/"+inventory,
		bodyActor(5, "POST /api/v1/actors/require"),
		bodyActor(7, "POST /api/v1/actors/from"),
		bodyActor(9, "POST /api/v1/actors/recorded"),
		bodyActor(11, "POST /api/v1/actors/writer"),
		bodyActor(13, "POST /api/v1/actors/daemon"),
		bodyActor(15, "POST /api/v1/actors/correction"),
		bodyActor(17, "POST /api/v1/actors/remover"),
		bodyActor(19, "POST /api/v1/actors/follower"),
		bodyActor(21, "POST /api/v1/actors/direct"),
		bodyActor(23, "POST /api/v1/actors/system"),
		missing(inventory, 25, "GET /api/v2/people: reaches api.server.actingPerson (?session) with no row-2 GET entry"),
		missing(inventory, 25, "HEAD /api/v1/people: GET mount reaches api.server.actingPerson (?session) with no row-2 HEAD entry"),
		missing(inventory, 25, "HEAD /api/v2/people: GET mount reads label filter with no row-6 HEAD entry"),
		missing(inventory, 29, "GET /api/v1/issues: reads label filter with no row-6 entry"),
		missing(inventory, 31, "POST /api/v1/claims: reaches api.server.actingPersonWithCredential (?session) with no row-2 entry"),
		missing(inventory, 33, "POST /api/v1/acts: reaches api.actSessionFromBody (body act actor.id) with no row-2 body-actor entry"),
		missing(inventory, 35, "PUT /api/v2/asks/{id}/state: union arm state:declined carries an actor with no row-1 or row-2 actor entry"),
		bodyActor(45, "POST /api/v2/marks"),
		missing(inventory, 45, "POST /api/v2/marks: union arm kind:pin carries an actor with no row-1 or row-2 actor entry"),
		missing(inventory, 49, "POST /api/v1/agents/{session_id}/interrupts: reaches api.loneCRInterruptTurnIDRefusal at internal/dispatch/api/handlers.go:135 with no matching inventory entry"),
		missing(inventory, 51, `POST /api/v1/deliveries: reaches api.warnOfALoneCR("follower") at internal/dispatch/api/handlers.go:162 with no matching inventory entry`),
		missing(inventory, 53, "POST /api/v1/labels: reaches api.warnOfALoneCR(<dynamic>) at internal/dispatch/api/handlers.go:177 with no matching inventory entry"),
		unreached(inventory, 5, "GET entry /api/v1/people|?session|query|2 has no matching HEAD entry"),
		unreached(inventory, 8, "HEAD entry /api/v2/people|?session|query|2 has no matching GET entry"),
		unreached(inventory, 9, "GET entry /api/v2/people|?label|query|6 has no matching HEAD entry"),
		unreached(inventory, 10, "HEAD entry /api/v1/issues|?label|query|6 has no matching GET entry"),
	)
}

// Each entry and side list item the mounted source disagrees with is reported at its line: a keyed
// mark on a HEAD, on an unkeyed /api/v1 DELETE and on a row declared NoRequestKey; a GET whose class
// is not reads and a POST whose class is; a test-hook mark either way; a version; a duplicate id
// and key; an unmounted route; an entry of each row kind whose route does not reach its boundary; a
// GET entry with no HEAD twin; an unread-at-base entry's keyed mark and its unmounted route, which it
// is held to though no boundary is; and an unconsumed input, an unchanged reader and a
// notInventoried route that are not mounted, a boundary-removed reader whose HEAD's GET mount still
// reaches one, and a notInventoried route that hands an entry point a supplied actor.
func TestAnEntryTheSourceDisagreesWithIsReported(t *testing.T) {
	t.Parallel()
	const inventory = "unreached.json"
	notReached := func(line int, id, field string, row int) string {
		return unreached(inventory, line, fmt.Sprintf("%s (POST /api/v1/checks field=%s row=%d): handler does not reach this boundary in source", id, field, row))
	}
	expect(t, analysistest.TestData(), "testdata/"+inventory,
		unreached(inventory, 17, "r06-head-v1-people-label: keyed=true, keyedMethod=false"),
		unreached(inventory, 22, `r06-get-issues-label: GET entry has class "compat", want reads`),
		unreached(inventory, 24, "r02-claims-session: testHook=true, mounted testHook=false"),
		unreached(inventory, 39, "r02-get-v2-peek-session: testHook=false, mounted testHook=true"),
		unreached(inventory, 41, "r16-v1-pins-dismissed: keyed=true, keyedMethod=false"),
		unreached(inventory, 42, "r16-v2-pins-dismissed: version=1, mounted version is 2"),
		unreached(inventory, 44, "r17-v2-notes-pinned: keyed=true, keyedMethod=false"),
		unreached(inventory, 46, "r13-deploys-url: POST entry has class reads"),
		unreached(inventory, 49, "duplicate inventory id r08-checks-fix-check"),
		unreached(inventory, 50, "duplicate inventory key POST /api/v1/groups|name|json (r11-groups-name-again)"),
		unreached(inventory, 51, "r09-gone-name (POST /api/v1/gone): route is not mounted"),
		notReached(52, "r01-checks-actor", "actor.id", 1),
		notReached(53, "r02-checks-session", "?session", 2),
		notReached(54, "r02-checks-actor", "actor.id", 2),
		notReached(55, "r06-checks-label", "?label", 6),
		notReached(56, "r03-checks-follower", "follower", 3),
		unreached(inventory, 57, "GET entry /api/v1/issues|form:label|query|6 has no matching HEAD entry"),
		unreached(inventory, 58, "r01-group-rename-actor: keyed=false, keyedMethod=true"),
		unreached(inventory, 59, "r01-gone-actor (POST /api/v1/gone): route is not mounted"),
		unreached(inventory, 64, "unconsumedInputs: POST /api/v1/gone (json) is not mounted"),
		unreached(inventory, 70, "unchangedReaders: GET /api/v1/gone is not mounted"),
		unreached(inventory, 71, "unchangedReaders: HEAD /api/v1/people is listed as boundary-removed but still reaches an actor/act-session boundary"),
		unreached(inventory, 76, "notInventoried: DELETE /api/v1/gone is not mounted"),
		unreached(inventory, 77, "notInventoried: POST /api/v1/actors/require hands api.bearerSessionActor an actor the walk does not prove nil or built by the server, at internal/dispatch/api/handlers.go:17"),
	)
}

// A refuses entry whose route does not reach its field's refusal helper is reported at its line:
// one whose row maps no helper, one whose route never calls the helper, and one whose helper is not
// declared.
func TestARefusesEntryWhoseRouteMissesItsHelperIsReported(t *testing.T) {
	t.Parallel()
	const inventory = "unrefused.json"
	expect(t, analysistest.TestData(), "testdata/"+inventory,
		unrefused(inventory, 49, "r99-deliveries-unmapped (POST /api/v1/deliveries row=99): no refusal helper mapped for row"),
		unrefused(inventory, 50, "r18-deliveries-turn-id (POST /api/v1/deliveries field=turn_id branch=json): write path does not call api.loneCRInterruptTurnIDRefusal"),
		unrefused(inventory, 51, "r21-deliveries-screenshots (POST /api/v1/deliveries field=screenshots[] branch=json): api.loneCRResultScreenshotsRefusal is not declared yet"),
	)
}

// An inventory the rule cannot read, cannot parse, or that holds no entry is reported at api's
// first file, and the rule judges nothing without it.
func TestAnInventoryTheRuleCannotUseIsReported(t *testing.T) {
	t.Parallel()
	expect(t, analysistest.TestData(), "testdata/absent.json", at("boundaries.go", 1, "read internal/dispatch/api/testdata/absent.json: open "))
	expect(t, analysistest.TestData(), "testdata/malformed.json", at("boundaries.go", 1, "parse internal/dispatch/api/testdata/malformed.json: entries: invalid character ','"))
	expect(t, analysistest.TestData(), "testdata/empty.json", at("boundaries.go", 1, "internal/dispatch/api/testdata/empty.json holds no entries"))
}

// Each shared boundary the walk reads by that is gone is reported at api's first file, and the rule
// judges nothing without them.
func TestAGoneBoundaryIsReported(t *testing.T) {
	t.Parallel()
	gone := func(symbol string) string {
		return at("api.go", 1, symbol+", a shared identifier boundary this guard walks to, is gone: point the guard at its replacement")
	}
	expect(t, filepath.Join(analysistest.TestData(), "gone"), InventoryFile, gone("api.actSessionFromBody"), gone("api.bearerSessionActor"), gone("api.server.actingPerson"))
}

// A walk that reaches every boundary and a field site but no label filter, read here as a body
// member named label, is blind, and the rule judges nothing.
func TestABlindWalkIsReported(t *testing.T) {
	t.Parallel()
	expect(t, filepath.Join(analysistest.TestData(), "blind"), InventoryFile,
		at("api.go", 1, "the walk went blind (bodyActor=true actQuery=true actBody=true label=false fieldSite=true)"))
}

// A refusal helper of no mapped row is reported on the route that reaches it, whatever its entries;
// a route whose handler the reader cannot read is reported as unread and as unresolved.
func TestAnUnmappedHelperAndAnUnresolvedHandlerAreReported(t *testing.T) {
	t.Parallel()
	expect(t, filepath.Join(analysistest.TestData(), "faults"), InventoryFile,
		at("api.go", 58, "reached identifier route/field/branch missing from internal/dispatch/api/testdata/identifier-inventory.json: POST /api/v1/unmapped: reaches api.loneCRUnmappedRefusal at internal/dispatch/api/api.go:50 with no matching inventory entry"),
		at("api.go", 60, "a route declaration whose mount, handler or body the rule cannot read: a Handler that is no method of package api"),
		at("api.go", 60, "the guard cannot resolve a handler for mounted route POST /api/v1/unresolved"),
	)
}

// Of two function literals on one line, which share the place a literal is named by, the inner one
// is walked too: its refusal with no entry is reported.
func TestTheInnerOfTwoLiteralsOnOneLineIsWalked(t *testing.T) {
	t.Parallel()
	expect(t, filepath.Join(analysistest.TestData(), "oneline"), InventoryFile,
		at("api.go", 59, "reached identifier route/field/branch missing from internal/dispatch/api/testdata/identifier-inventory.json: POST /api/v1/wake: reaches api.loneCRFixCheckRefusal at internal/dispatch/api/api.go:53 with no matching inventory entry"))
}

// A route that reads ?session through settingsWriter alone is held to a row-2 entry; the refusal
// settingsWriter makes is no field site of the route's own, and the actor it builds from ?session
// is no body's, so the nil the route hands it holds the route's notInventoried item.
func TestASessionReadThroughTheSettingsWriterIsReported(t *testing.T) {
	t.Parallel()
	expect(t, filepath.Join(analysistest.TestData(), "settings"), InventoryFile,
		at("api.go", 68, "reached identifier route/field/branch missing from internal/dispatch/api/testdata/identifier-inventory.json: PUT /api/v1/settings: reaches api.server.settingsWriter (?session) with no row-2 entry"))
}

// A notInventoried item holds only where the walk proves its value: an actor the server builds
// from a constant and the path value its project check resolves, through a parameter and a
// literal, past a guard that refuses a caller whose credential names no project (the server's
// callerIsProjectDaemon or the writer's provesProjectDaemon), and labels that literal leaves out,
// pass, and so does a nil actor. Each other item is reported at its line, and its route's read at
// the route's declaration: an actor built from a path parameter the project check reads no project
// from, from one other than the parameter it reads, on a read the check does not wrap, with no
// guard, and past a guard whose answer is ignored, of either guard; a decoded body's actor and
// labels; a literal with fields copied from the decoded body; and an item whose route no longer
// reaches the entry points or the labels' refusal.
func TestANotInventoriedValueHoldsOnlyWhereTheWalkProvesIt(t *testing.T) {
	t.Parallel()
	const inventory = "identifier-inventory.json"
	actor := func(route string, declared, item int) []string {
		return []string{
			at("api.go", declared, "reached identifier route/field/branch missing from internal/dispatch/api/testdata/"+inventory+": "+route+": reaches api.bearerSessionActor (body actor.id) with no row-1 inventory entry"),
			unreached(inventory, item, "notInventoried: "+route+" hands api.bearerSessionActor an actor the walk does not prove nil or built by the server, at internal/dispatch/api/api.go:90"),
		}
	}
	labels := func(route string, declared, item int) []string {
		return []string{
			at("api.go", declared, "reached identifier route/field/branch missing from internal/dispatch/api/testdata/"+inventory+": "+route+": reaches api.loneCRLabelsRefusal at internal/dispatch/api/api.go:95 with no matching inventory entry"),
			unreached(inventory, item, "notInventoried: "+route+" hands api.loneCRLabelsRefusal at internal/dispatch/api/api.go:95 a value of labels the walk does not prove nil"),
		}
	}
	want := slices.Concat(
		actor("POST /api/v2/projects/{key}/members/{name}/outages", 183, 12),
		actor("POST /api/v2/items/{id}/outages/{key}", 187, 14),
		actor("GET /api/v2/projects/{key}/outage", 191, 16),
		actor("POST /api/v2/projects/{key}/unguarded-outages", 195, 18),
		actor("POST /api/v2/projects/{key}/ignored-outages", 199, 20),
		actor("POST /api/v2/projects/{key}/ignored-writer-outages", 244, 31),
		actor("POST /api/v1/records/decoded", 203, 22),
		labels("POST /api/v1/records/decoded", 203, 23),
		actor("POST /api/v1/records/copied", 205, 24),
		labels("POST /api/v1/records/copied", 205, 25),
		[]string{
			unreached(inventory, 27, "notInventoried: POST /api/v1/quiet no longer reaches api.bearerSessionActor"),
			unreached(inventory, 28, "notInventoried: POST /api/v1/quiet no longer reaches a refusal helper of labels"),
		},
	)
	expect(t, filepath.Join(analysistest.TestData(), "built"), InventoryFile, want...)
}

// TestTheInventoryIsReadFromTheRunfilesWhereNogoStagesIt holds readStaged to the two places a file
// beside api's sources is: there, as go vet reads it; else in the runfiles of the binary running
// the rule, under _main at its path from the working directory, as Bazel's nogo stages the rule's
// data; and to an error naming both reads where neither holds it.
//
//nolint:paralleltest // it changes the working directory and os.Args of the whole process. go test starts the body of a test that calls t.Parallel only once every test that does not has returned, so none runs beside it.
func TestTheInventoryIsReadFromTheRunfilesWhereNogoStagesIt(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	binary := filepath.Join(root, "bin", "nogo")
	os.Args = append([]string{binary}, args[1:]...)
	rel := filepath.Join("api", "testdata", "inventory.json")
	put(filepath.Join(binary+".runfiles", "_main", rel), "staged")
	read := func(file, want string) {
		t.Helper()
		if got, err := readStaged(file); err != nil || string(got) != want {
			t.Errorf("readStaged(%s) = %q, %v, want %q", file, got, err, want)
		}
	}
	read(rel, "staged")
	read(filepath.Join(root, rel), "staged")
	put(filepath.Join(root, rel), "beside")
	read(rel, "beside")
	_, err := readStaged(filepath.Join("api", "testdata", "other.json"))
	if err == nil || strings.Count(err.Error(), "no such file") != 2 || !strings.Contains(err.Error(), "runfiles") {
		t.Errorf("a file in neither place must fail naming both reads: %v", err)
	}
}
