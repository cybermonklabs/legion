package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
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

const copyFixtureScale = "0.0005"

const copyFixtureTemplateKey = "loadtest-copy-fixture-scale-" + copyFixtureScale

var copyFixturePlannedRE = regexp.MustCompile(`(?m)^planned (\d+) issues`)

func copyFixtureBuilt(seedBin string) *storetest.Built {
	return &storetest.Built{Key: copyFixtureTemplateKey, Build: func(ctx context.Context, databaseURL string) error {
		return populateCopyFixtureTemplate(ctx, seedBin, databaseURL, "")
	}}
}

func populateCopyFixtureTemplate(ctx context.Context, seedBin, databaseURL, sessionMark string) error {
	cmd := exec.CommandContext(ctx, seedBin, "--database-url", databaseURL, "--scale", copyFixtureScale, "--no-migrate")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("dispatch-seed --scale %s failed: %w\n%s", copyFixtureScale, err, out.String())
	}

	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open seeded fixture template: %w", err)
	}
	defer database.Pool.Close()

	planned := copyFixturePlannedRE.FindStringSubmatch(out.String())
	if planned == nil {
		return fmt.Errorf("dispatch-seed --scale %s reported no planned issues:\n%s", copyFixtureScale, out.String())
	}
	var held int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues`).Scan(&held); err != nil {
		return err
	}
	if want, _ := strconv.ParseInt(planned[1], 10, 64); held != want {
		return fmt.Errorf("the fixture holds %d issues, and dispatch-seed --scale %s planned %d", held, copyFixtureScale, want)
	}

	if sessionMark != "" {
		if err := markFixtureSessions(ctx, database, sessionMark); err != nil {
			return fmt.Errorf("mark the fixture's session actors: %w", err)
		}
	}
	if err := addFixtureCheckResults(ctx, database); err != nil {
		return fmt.Errorf("add fixture check results: %w", err)
	}
	if err := addFixtureStoredSessions(ctx, database, sessionMark); err != nil {
		return fmt.Errorf("add fixture stored sessions: %w", err)
	}
	return nil
}

func markFixtureSessions(ctx context.Context, database *store.Store, mark string) error {
	for _, held := range []struct{ table, actor string }{
		{"events", "actor"}, {"workflow_nodes", "made_by"}, {"workflow_tuples", "who"}, {"graph_nodes", "made_by"}, {"graph_tuples", "who"},
	} {
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`update %[1]s set %[2]s = %[2]s || jsonb_build_object('origin', jsonb_build_object(
				'host', $1::text, 'machine', $1 || '-box', 'cwd', '/home/' || $1, 'tmux', $1 || ':0.0', 'pane', '%%' || $1,
				'session_title', coalesce(nullif(%[2]s->'origin'->>'session_title', ''), $1 || ' rollout')))
			where %[2]s->>'kind' = 'session'`, held.table, held.actor), mark); err != nil {
			return fmt.Errorf("%s: %w", held.table, err)
		}
	}
	return nil
}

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

	rows, err := database.Pool.Query(ctx, `select distinct on (project_key) key from issues where closed_at is null order by project_key, number limit 3`)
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

func addFixtureStoredSessions(ctx context.Context, database *store.Store, sessionMark string) error {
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
		title := fmt.Sprintf("Fixture session %d", i+1)
		if sessionMark != "" {
			title += " " + sessionMark
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into session_titles (session_id, title, titled_at)
			values ($1, $2, now())
			on conflict (session_id) do nothing
		`, sid, title); err != nil {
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

var copyTestKinds = []string{
	copyKindIssues, copyKindDocuments, copyKindDocumentVersions, copyKindComments, copyKindEvents,
	copyKindAsks, copyKindResults, copyKindSessionTitles, copyKindSessionOwners,
}

const copiedFixtureTemplateKey = copyFixtureTemplateKey + "-copied-m3"

type copyIssueFacts struct {
	Project   string
	Bytes     int64
	Backlinks int64
	Versions  string
	CreatedAt time.Time
}

type copyCrossLink struct {
	Comment, Issue, Target string
	BodyNamesTarget        bool
}

type copiedFixtureFacts struct {
	Kinds          map[string]int64
	DaemonSessions map[string]int64
	NP             map[string]int
	Issues         map[string]copyIssueFacts
	CrossLink      copyCrossLink
	Record         *copyRecord
}

var copiedFixture struct {
	sync.Mutex
	facts *copiedFixtureFacts
}

const copyIssueFactsSQL = `
	select i.key, i.project_key, i.created_at,
		octet_length(i.title)
		+ coalesce((select sum(octet_length(v.markdown)) from artifacts a
			join lateral (select markdown from artifact_versions where artifact_id = a.id order by number desc limit 1) v on true
			where a.issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(body)) from comments where issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(question)) from asks where issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(body)) from messages where issue_key = i.key), 0),
		(select count(*) from refs where to_kind = 'issue' and to_id = i.key),
		coalesce((select string_agg(a.slug || ':' || (select count(*) from artifact_versions v where v.artifact_id = a.id), ',' order by a.slug)
			from artifacts a where a.issue_key = i.key), '')
	from issues i`

func readCopyIssueFacts(ctx context.Context, pool *store.Pool) (map[string]copyIssueFacts, error) {
	rows, err := pool.Query(ctx, copyIssueFactsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]copyIssueFacts{}
	for rows.Next() {
		var key string
		var f copyIssueFacts
		if err := rows.Scan(&key, &f.Project, &f.CreatedAt, &f.Bytes, &f.Backlinks, &f.Versions); err != nil {
			return nil, err
		}
		out[key] = f
	}
	return out, rows.Err()
}

func openCopiedFixture(t *testing.T) (*store.Store, *copiedFixtureFacts) {
	t.Helper()
	seedBin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Target: "../cmd/dispatch-seed"})
	database := storetest.OpenBuilt(t, storetest.Built{Key: copiedFixtureTemplateKey, From: copyFixtureBuilt(seedBin), Build: func(ctx context.Context, databaseURL string) error {
		source, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer source.Pool.Close()
		facts := &copiedFixtureFacts{Kinds: map[string]int64{}, DaemonSessions: map[string]int64{}, NP: map[string]int{}}
		for _, kind := range copyTestKinds {
			var n int64
			if err := source.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(kind)).Scan(&n); err != nil {
				return err
			}
			facts.Kinds[kind] = n
		}
		for _, kind := range []string{copyKindSessionTitles, copyKindSessionOwners} {
			var n int64
			if err := source.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(kind)+` where starts_with(session_id, 'legion-daemon:')`).Scan(&n); err != nil {
				return err
			}
			facts.DaemonSessions[kind] = n
		}
		rows, err := source.Pool.Query(ctx, `select key, next_number - 1 from projects`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var key string
			var np int
			if err := rows.Scan(&key, &np); err != nil {
				rows.Close()
				return err
			}
			facts.NP[key] = np
		}
		rows.Close()
		if facts.Issues, err = readCopyIssueFacts(ctx, source.Pool); err != nil {
			return err
		}
		link := &facts.CrossLink
		if err := source.Pool.QueryRow(ctx, `
			select c.id::text, c.issue_key, r.to_id, position(r.to_id in c.body) > 0
			from refs r
			join comments c on c.id::text = r.from_id
			join issues si on si.key = c.issue_key
			join issues ti on ti.key = r.to_id
			where r.from_kind = 'comment' and r.to_kind = 'issue' and si.project_key <> ti.project_key
			order by position(r.to_id in c.body) > 0 desc, c.id
			limit 1`).Scan(&link.Comment, &link.Issue, &link.Target, &link.BodyNamesTarget); err != nil {
			return fmt.Errorf("find a cross-project reference in the fixture: %w", err)
		}
		rec, err := copyDatabase(ctx, storeTestCopyTarget{database: source}, copyOptions{
			Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true,
			RecoveryPoint: time.Now().Add(-48 * time.Hour),
		})
		if err != nil {
			return fmt.Errorf("copy the fixture: %w", err)
		}
		facts.Record = rec
		copiedFixture.Lock()
		copiedFixture.facts = facts
		copiedFixture.Unlock()
		return nil
	}})
	copiedFixture.Lock()
	defer copiedFixture.Unlock()
	if copiedFixture.facts == nil {
		t.Fatal("the copied fixture template was built by no populate of this binary")
	}
	return database, copiedFixture.facts
}

func projectOf(key string) string { return key[:strings.LastIndexByte(key, '-')] }

func replicaUUID(t testing.TB, ctx context.Context, pool *store.Pool, id string, r int) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(ctx, `select md5($1 || ':' || $2)::uuid::text`, id, strconv.Itoa(r)).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}
