//go:build testhooks

package documents_test

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const fakeDocumentClockChildEnv = "DISPATCH_FAKE_DOCUMENT_CLOCK_CHILD"

const fakeDocumentClockChildGuard = time.Minute

func TestTheFakeDocumentClock(t *testing.T) {
	t.Parallel()
	child := os.Getenv(fakeDocumentClockChildEnv) == "1"
	start := time.Now()
	due := start.Add(docs.DefaultSettle)
	seed := fakeDocumentVersion{Number: 1, Markdown: "before\n"}

	run := func(name string, parallel bool, row func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			if child && !strings.HasPrefix(name, "C7 ") {
				t.Skip("only C7 runs in the child")
			}
			if parallel {
				t.Parallel()
			}
			row(t)
		})
	}
	create := func(t *testing.T, handler http.Handler, fake *clocktest.Fake) string {
		t.Helper()
		issue := apitest.CreateInteractionIssue(t, handler, "CLOCK", "Issue with a spec", "before")
		fake.AwaitArmedAt(t, "the spec's settlement", due)
		return issue.PrimaryArtifactID
	}

	run("C1 an unmoved clock leaves the settlement pending", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		requireFakeDocumentTime(t, fake, start)
		if armed := fake.Armed(); !slices.ContainsFunc(armed, due.Equal) {
			t.Errorf("armed deadlines = %v, want settlement due at %s", armed, due)
		}
	})

	run("C2 the wait moves to the settlement deadline", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		state := awaitFakeDocumentSettlement(t, database, artifact, fake)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, state, false, seed)
	})

	run("C3 a holding read returns at once without a settlement", true, func(t *testing.T) {
		fake := clocktest.New(start)
		testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		reads := 0
		value := apitest.AwaitSettledOn(t, "a holding read on an idle server", func() (int, bool) {
			reads++
			return reads, true
		}, fake)
		if reads != 1 || value != 1 {
			t.Errorf("read %d times and returned %d, want one read returning 1", reads, value)
		}
		requireFakeDocumentTime(t, fake, start)
	})

	run("C4 two writes before the deadline settle once", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		var starts atomic.Int32
		deps.Docs.(*docs.Service).BeforeSettleStartForTest(func(string) { starts.Add(1) })
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("edit the spec: status=%d body=%s", response.Code, response.Body.String())
		}
		edit := fakeDocumentVersion{Number: 2, Markdown: "after\n"}
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed, edit)
		if got := starts.Load(); got != 0 {
			t.Fatalf("settlement started %d times before the clock moved, want none", got)
		}
		state := awaitFakeDocumentSettlement(t, database, artifact, fake)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, state, false, seed, edit)
		if got := starts.Load(); got != 1 {
			t.Errorf("settlement started %d times for the two writes, want once", got)
		}
	})

	run("C5 the settled documents wait moves the registered clock", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		testserver.AwaitSettledDocuments(t, database)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), false, seed)
	})

	run("C6 the quiet wait moves the clock without requiring settlements", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		artifact := create(t, handler, fake)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		testserver.AwaitQuietDatabase(t, database, false)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), false, seed)
	})

	run("C7 the build refuses both clock and settle options", false, func(t *testing.T) {
		if child {
			testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.New(start), Settle: time.Second})
			t.Fatal("the server build returned despite both options being set")
		}
		began := time.Now()
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], fakeDocumentClockChildGuard, "^TestTheFakeDocumentClock$/^C7", fakeDocumentClockChildEnv+"=1")
		t.Logf("C7 child whole run: %v", time.Since(began))
		output := stdout + stderr
		if err == nil || strings.Contains(output, "panic:") {
			t.Fatalf("child should fail without panicking, got %v:\n%s", err, output)
		}
		for _, want := range []string{
			"testServerOptions: settle (1s) and documentClock are both set:",
			"--- FAIL: TestTheFakeDocumentClock/C7",
		} {
			if !strings.Contains(output, want) {
				t.Errorf("child output lacks %q:\n%s", want, output)
			}
		}
	})

	run("C8 another wait leaves the settled clock still", true, func(t *testing.T) {
		fake := clocktest.New(start)
		handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: fake})
		artifact := create(t, handler, fake)
		state := awaitFakeDocumentSettlement(t, database, artifact, fake)
		requireFakeDocumentTime(t, fake, due)
		requireFakeDocumentState(t, state, false, seed)
		now := fake.Now()
		apitest.AwaitSettledOn(t, "the settled clock to have no deadline in reach", func() (bool, bool) { return true, true }, fake)
		requireFakeDocumentTime(t, fake, now)
		for _, at := range fake.Armed() {
			if ahead := at.Sub(now); ahead <= apitest.DocumentSettleReach {
				t.Errorf("deadline %s is %v ahead, want none within %v", at, ahead, apitest.DocumentSettleReach)
			}
		}
	})

	run("C9 shutdown finishes with the clock held still", false, func(t *testing.T) {
		database := storetest.Open(t)
		fake := clocktest.New(start)
		var artifact string
		if !t.Run("server and its cleanups", func(t *testing.T) {
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, DocumentClock: fake})
			artifact = create(t, handler, fake)
			requireFakeDocumentState(t, readFakeDocumentState(t, database, artifact), true, seed)
		}) {
			t.Fatal("the inner server test and its cleanups did not pass")
		}
		requireFakeDocumentTime(t, fake, start)
		state := readFakeDocumentState(t, database, artifact)
		if !slices.Equal(state.Versions, []fakeDocumentVersion{seed}) {
			t.Errorf("after shutdown: %+v, want only the seeded version whether or not settlement is pending", state)
		}
	})
}

type fakeDocumentVersion struct {
	Number   int
	Markdown string
}

type fakeDocumentState struct {
	Pending  bool
	Versions []fakeDocumentVersion
}

func readFakeDocumentState(t *testing.T, database *store.Store, artifact string) fakeDocumentState {
	t.Helper()
	var state fakeDocumentState
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from doc_settlements_pending where artifact_id = $1),
		       coalesce(jsonb_agg(jsonb_build_object('Number', number, 'Markdown', markdown) order by number), '[]')
		from artifact_versions where artifact_id = $1
	`, artifact).Scan(&state.Pending, &state.Versions); err != nil {
		t.Fatalf("read pending settlement and versions of spec %s: %v", artifact, err)
	}
	return state
}

func requireFakeDocumentState(t *testing.T, got fakeDocumentState, pending bool, versions ...fakeDocumentVersion) {
	t.Helper()
	if got.Pending != pending || !slices.Equal(got.Versions, versions) {
		t.Fatalf("spec state = %+v, want pending=%t and versions %+v", got, pending, versions)
	}
}

func requireFakeDocumentTime(t *testing.T, fake *clocktest.Fake, want time.Time) {
	t.Helper()
	if now := fake.Now(); !now.Equal(want) {
		t.Errorf("document clock = %s, want %s", now, want)
	}
}

func awaitFakeDocumentSettlement(t *testing.T, database *store.Store, artifact string, fake *clocktest.Fake) fakeDocumentState {
	t.Helper()
	return apitest.AwaitSettledOn(t, "the spec's pending settlement to clear", func() (fakeDocumentState, bool) {
		state := readFakeDocumentState(t, database, artifact)
		return state, !state.Pending
	}, fake)
}
