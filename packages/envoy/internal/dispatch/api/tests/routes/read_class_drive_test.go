//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const driveRowsVariable = "DISPATCH_READ_DRIVE_ROWS"

func drivenRows(t *testing.T, inventory routeInventory, class routing.ReadWrites) ([]string, map[string]apitest.RowDrive) {
	t.Helper()
	only := map[string]bool{}
	if class == routing.ReadWritesNothing {
		for name := range strings.SplitSeq(os.Getenv(driveRowsVariable), ",") {
			if name = strings.TrimSpace(name); name != "" {
				only[name] = true
			}
		}
	}
	var rows, missing []string
	drives := map[string]apitest.RowDrive{}
	for _, route := range inventory.routes {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet || route.Read.Writes != class {
			continue
		}
		if len(only) > 0 && !only[name] {
			continue
		}
		drive, ok := inventory.drives[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		rows = append(rows, name)
		drives[name] = drive
	}
	if len(missing) != 0 {
		sort.Strings(missing)
		t.Fatalf("read rows of this class with no drive in either registry: %v", missing)
	}
	var unknown []string
	for name := range only {
		if _, driven := drives[name]; !driven {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		t.Fatalf("%s names %v, which are no rows of the class this test drives", driveRowsVariable, unknown)
	}
	if len(rows) == 0 {
		t.Fatal("no row to drive")
	}
	return slices.DeleteFunc(rows, func(name string) bool { return !inventory.sends(name) }), drives
}

// TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter: every read row of the table
// (readWritesNothing), sent on a seeded store (newDriveWorld) by two pairs of credentials, each
// a read-only credential and its writer: the golden file's answer of a machine login's narrowed
// token (read-person, P, session S) and the same answer with the project scope person and no
// read; and P's personal token holding read and person, and P's holding person. In each pair the
// read-only credential is sent first, so nothing its writer writes is what the read-only request
// read. The exact launch and report routes use the machine-login pair alone, since personal
// tokens prove no session. Each report row drives both a step report and a task report in
// separate windows. Both credentials must return the seeded receipt, or, on the launch row,
// confirm that the bound launch of a second task, confirmed with no report, is eligible. The
// outside-task grants route refuses the narrowed credential of the executing project's daemon
// session and reads the grant with its legion-status credential.
// Before the personal pair, P's read-only token is left with no last use and P's writer with one
// staged past the run (startPersonalPair, runLeft): the read-only request makes its last-use
// write where the server sent none in the minute, under both answers, and the writer's request
// makes none however late in the run, so no row checks agentTokenUse's minute.
//
// A tracer on the whole pool the server and the broker-token verifier share records every
// statement on any context (poolStatements), and each read-only request is sent in a window: it
// opens before the request and closes only after its read stages, statistics refreshes, roster
// fetches, startup marker and detached writes have completed. The window waits for that work with
// no bound of its own, so work that never completes fails the row where every wait of the test
// gives up, at the test binary's deadline less the margin. The window must hold no write a read
// may not make (readMayWrite), wherever it ran; it must hold the request's own credential check,
// the insert that spends the broker token's proof or the lookup of the personal token; and it
// must hold the statement the row's drive names, unless the drive says why the handler reads from
// memory. Each read-only answer must equal its writer's, status and body, but for the members the
// row's drive lists as volatile, each with its reason, and but for a row whose answer describes
// the credential (whoami), whose credential's members are held to the read-only credential's own
// answer.
//
// A row whose drive names expiredLink, each snippet row, is sent once more after its pairs, in a
// window of its own: by P at a browser holding a verified principal (drivePrincipal) whose linked
// GitHub account's access token has expired (expireLinkedAccount), which the read refreshes
// through the stand-in's token endpoint. No read-only token reaches that refresh, so the answer is
// held to its status alone; the window must hold no write a read may not make, the statement the
// row's drive names, and the refresh's claim of the connection and the rotated pair it writes
// (refreshClaim, refreshedPair), so a refresh that wrote nothing fails the row.
//
// A row whose drive names a plain read, each continued issue list, is sent once more with each
// pair, without continuation=true, after its own pairs, each read-only request in a window that is
// judged as no row's: it must hold no write a read may not make, the continuation's inserts among
// them (readMayWrite), its credential check and the statement its plain drive names, and its answer
// must equal its writer's.
//
// The rows are dealt, in the table's order, to two worlds (driveWorlds says why two), each a
// seeded store, a server and a tracer of its own (newDriveWorld). The worlds run at once, beside
// each other inside the test's own -parallel slot, and each sends its rows one after another, so
// a window reads its own world's pool alone and holds no statement of a row another world sends
// beside it.
// Statements between windows are checked too. Each world finishes with a two-second observation
// after its last row, so an unregistered worker cannot escape by writing between requests or
// after the last response. Such a failure may name the following row or the end of the world,
// rather than the row that started the worker.
// The writing-token oracle's own context and its descendants are exempt from gap policy, as in
// the base test: a writing results read may persist metadata. Unmarked work is never exempt,
// including an unregistered worker that writes while the oracle is serving.
//
// In each world, before its first row, a calibration window, GET /api/v1/limits under the
// deployment's shared token, joins known workers and observes two more seconds for an unknown
// background writer. It must hold no write. Then the pre-check must see, in its own windows, the
// insert into session_owners that ties a session to its person (a read-only token's first read of
// a session no request has tied), an insert into text_trees (the first read of a version no other
// test or world has shown), one upsert of route_roster on the server's own context (a read of a
// stale roster), and the term statistics refresh a related read starts on the server's own
// context, so a tracer that sees nothing, or sees the request's own context alone, fails before
// any row, and each window holds its writes to the closed list (readMayWrite).
//
// DISPATCH_READ_DRIVE_ROWS narrows the run to the rows it names, separated by commas (each
// "GET <pattern>"); unset, every read row runs. The calibration and the pre-check run either way.
// If this test fails because it is brittle, delete it.
func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t *testing.T) {
	t.Parallel()
	everyReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t, tableInventory(t, apptest.ReadOnlyTable()))
}

func everyReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter(t *testing.T, inventory routeInventory) {
	rows, drives := drivenRows(t, inventory, routing.ReadWritesNothing)
	worlds := max(1, min(len(rows), driveWorlds))
	t.Run("worlds", func(t *testing.T) {
		var running sync.WaitGroup
		for first := range worlds {
			running.Go(func() {
				t.Run(fmt.Sprintf("world %d of %d", first+1, worlds), func(t *testing.T) {
					world := newDriveWorld(t, inventory)
					world.Calibrate(t)
					world.Precheck(t)
					tally := apitest.DriveTally{Writes: map[string]int{}}
					for at := first; at < len(rows); at += worlds {
						name := rows[at]
						t.Run(name, func(t *testing.T) {
							world.DriveRead(t, name, drives[name], &tally)
						})
					}
					tail := world.Tracer.Window(t, "after the world's last row", apitest.DriveCalibrationWindow, func() {})
					apitest.RequireReadsWrites(t, "", "after the world's last row", apitest.NonOracleStatements(tail))
					writes := make([]string, 0, len(tally.Writes))
					for _, write := range slices.Sorted(maps.Keys(tally.Writes)) {
						writes = append(writes, fmt.Sprintf("%s ×%d", write, tally.Writes[write]))
					}
					t.Logf("drove %d read rows in %d read-only windows holding %d statements; their writes: %s; the rows whose read-only request stored a tree: %v",
						tally.Rows, tally.Windows, tally.Statements, strings.Join(writes, ", "), tally.TreesStored)
				})
			})
		}
		running.Wait()
	})
}

const driveWorlds = 2

// TestEveryGETThatWritesMakesItsWrite: every GET row of the table that writes (readWritesState),
// sent with a writing token, the golden machine-login answer with the project scope person and no
// read, makes the write its WriteNote names: the going stream stores the end frame of a run past
// its deadline in going_events. It runs on the drive rig (newDriveRig) with
// only the state those writes read (driveWorld.seedWrites), not the whole seeded store. Each is
// sent in a window as the reads are, which must hold that write, and the store must hold none of
// the row's rows before it and one after.
func TestEveryGETThatWritesMakesItsWrite(t *testing.T) {
	t.Parallel()
	everyGETThatWritesMakesItsWrite(t, tableInventory(t, apptest.ReadOnlyTable()))
}

func everyGETThatWritesMakesItsWrite(t *testing.T, inventory routeInventory) {
	rows, drives := drivenRows(t, inventory, routing.ReadWritesState)
	worlds := map[string]*testserver.DriveWorld{}
	stored := func(t *testing.T, world *testserver.DriveWorld, drive apitest.RowDrive) int {
		t.Helper()
		var count int
		if err := world.Raw.Pool.QueryRow(context.Background(), world.Fill(t, drive.Stored)).Scan(&count); err != nil {
			t.Fatalf("count what %s stores: %v", drive.Stored, err)
		}
		return count
	}
	for _, name := range rows {
		version, _, _ := strings.Cut(strings.TrimPrefix(name, "GET /api/"), "/")
		world := worlds[version]
		if world == nil {
			world = testserver.NewDriveRigServing(t, inventory.register)
			world.SeedWrites(t)
			api.ServerDepsForTest(world.Rig.Served).PodView = testserver.AgentPodDemandReader(t, world)
			worlds[version] = world
		}
		writer := world.BrokerSend("the writing token", world.Writer)
		t.Run(name, func(t *testing.T) {
			drive := drives[name]
			target := world.Fill(t, drive.Target)
			if before := stored(t, world, drive); before != 0 {
				t.Fatalf("before the drive the store holds %d of what %s writes, want none", before, name)
			}
			world.Tracer.Settle(t, "before "+target)
			var answer *httptest.ResponseRecorder
			world.Tracer.Window(t, target, 0, func() { answer = world.Rig.Serve(writer.Request(t, target)) })
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", target, answer.Code, apitest.CutBody(answer.Body.String()))
			}
			if after := stored(t, world, drive); after != 1 {
				t.Errorf("GET %s: the store holds %d of what it writes (%s), want one", target, after, drive.Stored)
			}
		})
	}
}
