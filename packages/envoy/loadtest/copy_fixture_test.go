package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyFixtureScale is the plan's Part B Tests scale for cmd/dispatch-seed: 0.05 (1,000 issues).
const copyFixtureScale = "0.05"

// copyFixtureTemplateKey identifies the storetest.OpenFrom template database built once per test
// binary and cloned via file_copy for every Part B test that shares the fixture.
const copyFixtureTemplateKey = "loadtest-copy-fixture-scale-0.05"

// copyFixtureKinds lists every R1 kind the shared copy fixture must hold (> 0 rows each).
var copyFixtureKinds = []string{
	copyKindIssues,
	copyKindDocuments,
	copyKindDocumentVersions,
	copyKindComments,
	copyKindEvents,
	copyKindAsks,
	copyKindResults,
	copyKindSessionTitles,
	copyKindSessionOwners,
	"embeddings",
}

// openCopyFixture returns a storetest-isolated database cloned from the shared Part B fixture:
// migrated and populated by `cmd/dispatch-seed --scale 0.05` (built with go build via cmdtest),
// augmented with check_results recorded through POST /api/v1/issues/{key}/results of a server
// built at HEAD, plus stored sessions (session_titles, session_owners) so every kind of R1 is
// present. The template is built once per test binary and cloned per test via storetest.OpenFrom.
func openCopyFixture(t testing.TB) *store.Store {
	t.Helper()
	seedBin := cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "dispatch-seed",
		Target: "../cmd/dispatch-seed",
	})
	return storetest.OpenFrom(t, copyFixtureTemplateKey, func(databaseURL string) error {
		return populateCopyFixtureTemplate(seedBin, databaseURL)
	})
}

func populateCopyFixtureTemplate(seedBin, databaseURL string) error {
	ctx := context.Background()

	// 1. Run cmd/dispatch-seed --scale 0.05 (which migrates and fills the empty template DB).
	cmd := exec.CommandContext(ctx, seedBin, "--database-url", databaseURL, "--scale", copyFixtureScale)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dispatch-seed --scale %s failed: %w\n%s", copyFixtureScale, err, out.String())
	}

	// 2. Open the seeded template DB and add check_results through POST /api/v1/issues/{key}/results
	// of a Dispatch server built at HEAD (since dispatch-seed writes no check_results), plus
	// session_titles and session_owners for seeded sessions.
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open seeded fixture template: %w", err)
	}
	defer database.Pool.Close()

	if err := addFixtureCheckResults(ctx, database); err != nil {
		return fmt.Errorf("add fixture check results: %w", err)
	}
	if err := addFixtureStoredSessions(ctx, database); err != nil {
		return fmt.Errorf("add fixture stored sessions: %w", err)
	}
	return nil
}

// addFixtureCheckResults starts an in-process Dispatch API server at HEAD on database, uploads a
// Verification document to three seeded issues across projects, and records check_results through
// POST /api/v1/issues/{key}/results, then shuts down the server cleanly.
func addFixtureCheckResults(ctx context.Context, database *store.Store) error {
	srvCtx, cancel := context.WithCancel(ctx)
	broker := events.NewBroker()
	ident := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("copy-fixture-signing-key"), nil)}
	docSvc := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: ident,
		Settle:   time.Hour,
	})
	deps, err := dispatchapi.NewDeps(dispatchapi.DepsInput{
		Store:    database,
		Identity: ident,
		Docs:     docSvc,
		Events:   broker,
	})
	if err != nil {
		cancel()
		_ = docSvc.Shutdown(context.Background())
		return fmt.Errorf("api.NewDeps: %w", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, srvCtx, deps)
	defer func() {
		cancel()
		bg.Wait()
		_ = docSvc.Shutdown(context.Background())
	}()

	rows, err := database.Pool.Query(ctx, `select distinct on (project_key) key from issues order by project_key, number limit 3`)
	if err != nil {
		return fmt.Errorf("pick issues for check_results: %w", err)
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("seeded fixture has no issues")
	}

	postJSON := func(path string, payload any) error {
		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dispatch-User", "alice")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			return fmt.Errorf("POST %s answered %d: %s", path, rec.Code, rec.Body.String())
		}
		return nil
	}

	for idx, key := range keys {
		checkID := fmt.Sprintf("k%d", idx+1)
		verification := fmt.Sprintf(":::check{#%s surface=\"cli\" run=\"go test ./...\" negative_control=\"Break the fixture check.\"}\nFixture verification check %d.\n:::\n", checkID, idx+1)
		if err := postJSON("/api/v1/issues/"+key+"/artifacts", map[string]any{
			"name":    "verification.md",
			"content": verification,
		}); err != nil {
			return fmt.Errorf("upload verification.md on %s: %w", key, err)
		}
		if err := postJSON("/api/v1/issues/"+key+"/results", map[string]any{
			"check":            checkID,
			"surface":          "cli",
			"run":              "go test ./...",
			"observed":         fmt.Sprintf("fixture check %s passed", checkID),
			"commit":           fmt.Sprintf("%040x", idx+1),
			"negative_control": "fails when broken",
			"verdict":          "pass",
		}); err != nil {
			return fmt.Errorf("record check result on %s: %w", key, err)
		}
	}
	return nil
}

// addFixtureStoredSessions populates session_titles and session_owners for seeded agent sessions
// (which dispatch-seed does not write directly), so R1's stored-sessions kinds are non-empty.
func addFixtureStoredSessions(ctx context.Context, database *store.Store) error {
	rows, err := database.Pool.Query(ctx, `
		select distinct actor->>'id'
		from events
		where actor->>'kind' = 'session' and coalesce(actor->>'id', '') <> ''
		order by 1
		limit 20
	`)
	if err != nil {
		return fmt.Errorf("list seeded session ids: %w", err)
	}
	var sessions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		sessions = append(sessions, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(sessions) == 0 {
		sessions = []string{"session-fixture-1", "session-fixture-2"}
	}
	for i, sid := range sessions {
		if _, err := database.Pool.Exec(ctx, `
			insert into session_titles (session_id, title, titled_at)
			values ($1, $2, now())
			on conflict (session_id) do nothing
		`, sid, fmt.Sprintf("Fixture session %d", i+1)); err != nil {
			return fmt.Errorf("insert session_titles: %w", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into session_owners (session_id, login, first_at)
			values ($1, 'alice', now())
		`, sid); err != nil {
			return fmt.Errorf("insert session_owners: %w", err)
		}
	}
	return nil
}

// verifyCopyFixtureKinds checks that database holds at least one row for every kind of R1,
// returning an error naming every missing kind.
func verifyCopyFixtureKinds(ctx context.Context, pool *store.Pool) (map[string]int64, error) {
	counts := make(map[string]int64, len(copyFixtureKinds))
	var missing []string
	for _, kind := range copyFixtureKinds {
		var n int64
		if err := pool.QueryRow(ctx, `select count(*)::bigint from `+quoteIdent(kind)).Scan(&n); err != nil {
			return nil, fmt.Errorf("count fixture kind %s: %w", kind, err)
		}
		counts[kind] = n
		if n == 0 {
			missing = append(missing, kind)
		}
	}
	if len(missing) > 0 {
		return counts, fmt.Errorf("copy fixture is missing R1 kind(s) with 0 rows: %s", strings.Join(missing, ", "))
	}
	return counts, nil
}

// TestCopyFixtureHoldsEveryKind builds the shared Part B fixture (`cmd/dispatch-seed --scale 0.05`
// plus check_results through POST /api/v1/issues/{key}/results and stored sessions), verifies
// every kind of R1 is non-empty, and confirms verifyCopyFixtureKinds refuses a fixture missing a
// kind of R1 (negative control).
func TestCopyFixtureHoldsEveryKind(t *testing.T) {
	started := time.Now()
	database := openCopyFixture(t)
	t.Logf("openCopyFixture ready in %s", time.Since(started).Round(time.Millisecond))

	ctx := context.Background()
	counts, err := verifyCopyFixtureKinds(ctx, database.Pool)
	if err != nil {
		t.Fatalf("shared copy fixture failed R1 check: %v", err)
	}
	t.Logf("fixture R1 counts: %v", counts)

	// Confirm the scale 0.05 fixture holds 1,000 issues as cmd/dispatch-seed/sizes.go defines.
	if counts[copyKindIssues] != 1000 {
		t.Errorf("fixture issues count = %d, want 1000 at --scale 0.05", counts[copyKindIssues])
	}

	// Negative control: empty check_results and confirm verifyCopyFixtureKinds refuses the fixture
	// naming check_results.
	if _, err := database.Pool.Exec(ctx, `delete from check_results`); err != nil {
		t.Fatalf("delete check_results for negative control: %v", err)
	}
	if _, err := verifyCopyFixtureKinds(ctx, database.Pool); err == nil || !strings.Contains(err.Error(), copyKindResults) {
		t.Fatalf("verifyCopyFixtureKinds with empty check_results = %v, want error naming %s", err, copyKindResults)
	}
}
