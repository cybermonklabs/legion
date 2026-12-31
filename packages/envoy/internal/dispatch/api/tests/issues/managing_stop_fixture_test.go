//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const managingStopFixtureEnv = "DISPATCH_MANAGING_STOP_FIXTURE"
const managingStopManifestEnv = "DISPATCH_MANAGING_STOP_MANIFEST"

type managingStopPrefix struct {
	Name      string
	IndexFree bool
	Tables    map[string]string
}

// The builder visits the original rows in order. Each snapshot comes after that
// row's setup and before its stop. The builder then runs the original scenario on
// its working database so the next setup sees the prior row's changes.
type managingStopProject struct {
	t         *testing.T
	serving   testserver.TestServerOptions
	mode      string
	project   int
	manifest  map[string]managingStopPrefix
	issuer    *apitest.ServiceTokenIssuer
	rig       *testserver.LegionStatusRig
	stop      func()
	architect apitest.LegionCredential
	writers   []apitest.LegionCredential
}

func startManagingStopProject(t *testing.T, project int, serving testserver.TestServerOptions) *managingStopProject {
	t.Helper()
	state := &managingStopProject{t: t, project: project, serving: serving, mode: os.Getenv(managingStopFixtureEnv)}
	if state.mode == "read" {
		if os.Getenv(storetest.DatabaseURLEnv) == "" {
			t.Fatal("the managing-stop fixture requires its PostgreSQL service")
		}
		manifest, indexFree := readManagingStopManifest(t)
		if indexFree == storetest.WithoutOwableIndexes() {
			state.manifest = manifest
			state.issuer = apitest.NewServiceTokenIssuer(t)
			return state
		}
		if indexFree || os.Getenv("DISPATCH_VERIFY_MANAGING_STOP_FIXTURE") == "1" {
			t.Fatalf("managing-stop archive index-free=%t, test index-free=%t", indexFree, storetest.WithoutOwableIndexes())
		}
		state.mode = ""
	}
	switch state.mode {
	case "":
		state.rig = testserver.ProvenSessionsRigOn(t, serving)
		state.bind(t)
	case "build":
		serving.Store = storetest.Open(t)
		if os.Getenv(managingStopManifestEnv) == "" {
			t.Fatal("the managing-stop builder requires a manifest output")
		}
		state.issuer = apitest.NewServiceTokenIssuer(t)
		state.rig, state.stop = testserver.StoppableProvenSessionsRigOn(t, serving, state.issuer, false, 0)
		state.bind(t)
	default:
		t.Fatalf("%s=%q: want build or read", managingStopFixtureEnv, state.mode)
	}
	return state
}

func (s *managingStopProject) bind(t *testing.T) {
	t.Helper()
	s.architect = s.rig.ProvenSession(t, apitest.ChildStatusArchitect)
	s.writers = managingStopWriters(t, s.rig)
}

func (s *managingStopProject) next(t *testing.T, writer, row int) (*testserver.LegionStatusRig, managingStopTree, apitest.LegionCredential, apitest.LegionCredential) {
	t.Helper()
	filed := row * 4
	template := fmt.Sprintf("managing_stop_%d_%02d", s.project, row)
	serving := s.serving
	var tree managingStopTree
	switch s.mode {
	case "read":
		expected, ok := s.manifest[template]
		if !ok {
			t.Fatalf("managing-stop manifest has no prefix %s", template)
		}
		archivePrefix := template
		if s.project == 0 && row == 1 {
			archivePrefix = "managing_stop_0_02"
		}
		serving.Store = storetest.OpenSnapshotTemplate(t, archivePrefix)
		if expected.IndexFree {
			t.Logf("verified no owable indexes on %s", template)
		}
		tree = readManagingStopTree(t, serving, template, filed)
		if os.Getenv("DISPATCH_VERIFY_MANAGING_STOP_FIXTURE") == "1" {
			got := managingStopFingerprint(t, serving.Store)
			if len(got) != len(expected.Tables) {
				t.Fatalf("managing-stop prefix %s has %d relations, want %d", template, len(got), len(expected.Tables))
			}
			for _, key := range slices.Sorted(maps.Keys(expected.Tables)) {
				if got[key] != expected.Tables[key] {
					t.Fatalf("managing-stop prefix %s changed %s: got %q, want %q", template, key, got[key], expected.Tables[key])
				}
			}
			t.Logf("verified %s across %d tables, sequences and trigger catalogs", template, len(got))
		}
		s.rig, _ = testserver.StoppableProvenSessionsRigOn(t, serving, s.issuer, true, filed)
		s.bind(t)
	case "build":
		tree = fileManagingStopTree(t, s.rig, s.architect)
		s.stop()
		recordManagingStopPrefix(t, template, s.rig.Database)
		storetest.SaveSnapshotTemplate(t, s.rig.Database, template)
		serving.Store = storetest.Reopened(s.t, s.rig.Database, func(*pgxpool.Config) {})
		s.rig, s.stop = testserver.StoppableProvenSessionsRigOn(s.t, serving, s.issuer, true, filed)
		s.bind(s.t)
	default:
		tree = fileManagingStopTree(t, s.rig, s.architect)
	}
	return s.rig, tree, s.architect, s.writers[writer]
}

func readManagingStopTree(t *testing.T, serving testserver.TestServerOptions, template string, filed int) managingStopTree {
	t.Helper()
	var count int
	if err := serving.Store.Pool.QueryRow(t.Context(), `select count(*) from issues where project_key = $1`,
		apitest.BrokerTestProject).Scan(&count); err != nil || count != filed {
		t.Fatalf("managing-stop prefix %s has %d issues, want %d: %v", template, count, filed, err)
	}
	var tree managingStopTree
	for i, key := range []*string{&tree.root, &tree.parent, &tree.parked, &tree.unstarted} {
		title := fmt.Sprintf("Legion status probe %d", filed-3+i)
		if err := serving.Store.Pool.QueryRow(t.Context(), `select key from issues where project_key = $1 and title = $2`,
			apitest.BrokerTestProject, title).Scan(key); err != nil {
			t.Fatalf("managing-stop prefix %s: read issue %q: %v", template, title, err)
		}
	}
	return tree
}

func readManagingStopManifest(t *testing.T) (map[string]managingStopPrefix, bool) {
	t.Helper()
	path := os.Getenv(managingStopManifestEnv)
	if path == "" {
		t.Fatal("the managing-stop test requires its fixture manifest")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the managing-stop manifest: %v", err)
	}
	defer input.Close()
	manifest := make(map[string]managingStopPrefix)
	var indexFree bool
	decoder := json.NewDecoder(input)
	for {
		var prefix managingStopPrefix
		err := decoder.Decode(&prefix)
		if err == io.EOF {
			break
		}
		if err != nil || prefix.Name == "" || len(prefix.Tables) == 0 {
			t.Fatalf("decode managing-stop prefix %q: %v", prefix.Name, err)
		}
		if _, exists := manifest[prefix.Name]; exists {
			t.Fatalf("repeated managing-stop prefix %s", prefix.Name)
		}
		if len(manifest) != 0 && prefix.IndexFree != indexFree {
			t.Fatalf("managing-stop prefix %s mixes index modes in the manifest", prefix.Name)
		}
		indexFree = prefix.IndexFree
		manifest[prefix.Name] = prefix
	}
	if len(manifest) != len(testserver.ManagementProjects)*17 {
		t.Fatalf("the managing-stop manifest lists %d prefixes, want %d", len(manifest), len(testserver.ManagementProjects)*17)
	}
	return manifest, indexFree
}

func recordManagingStopPrefix(t *testing.T, template string, db *store.Store) {
	t.Helper()
	prefix := managingStopPrefix{Name: template, IndexFree: storetest.WithoutOwableIndexes(), Tables: managingStopFingerprint(t, db)}
	f, err := os.OpenFile(os.Getenv(managingStopManifestEnv), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open the managing-stop manifest: %v", err)
	}
	writeErr := json.NewEncoder(f).Encode(prefix)
	if closeErr := f.Close(); writeErr != nil || closeErr != nil {
		t.Fatalf("record managing-stop prefix %s: write: %v, close: %v", template, writeErr, closeErr)
	}
}

func managingStopFingerprint(t *testing.T, db *store.Store) map[string]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select c.relkind::text, format('%I.%I', n.nspname, c.relname)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname not in ('pg_catalog', 'information_schema', 'pg_toast')
		  and n.nspname !~ '^pg_(temp|toast_temp)_' and c.relkind in ('r', 'm', 'p', 'S', 'f')
		order by 1, 2`)
	if err != nil {
		t.Fatalf("list the managing-stop database relations: %v", err)
	}
	type relation struct{ Kind, Name string }
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	if err != nil || len(relations) == 0 {
		t.Fatalf("read the managing-stop database relations (%d): %v", len(relations), err)
	}
	var batch pgx.Batch
	for _, rel := range relations {
		if rel.Kind == "S" {
			batch.Queue(`select json_build_array(s.last_value, s.is_called, q.seqtypid::regtype,
				q.seqstart, q.seqincrement, q.seqmax, q.seqmin, q.seqcache, q.seqcycle)::text
				from `+rel.Name+` s cross join pg_catalog.pg_sequence q
				where q.seqrelid = $1::text::regclass`, rel.Name)
			continue
		}
		batch.Queue("select count(*)::text || ':' || encode(sha256(convert_to(coalesce(json_agg(t::text order by t::text collate \"C\")::text, '[]'), 'UTF8')), 'hex') from only " + rel.Name + " t")
	}
	batch.Queue(`select count(*)::text || ':' ||
		encode(sha256(convert_to(coalesce(json_agg(d order by d collate "C")::text, '[]'), 'UTF8')), 'hex') from (
		select json_build_array(n.nspname, c.relname, t.tgname, t.tgenabled, pg_get_triggerdef(t.oid))::text as d
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname not in ('pg_catalog', 'information_schema', 'pg_toast')
		  and n.nspname !~ '^pg_(temp|toast_temp)_'
		union all
		select json_build_array('event', e.evtname, e.evtevent, e.evtenabled,
			e.evtfoid::regprocedure, e.evttags)::text from pg_catalog.pg_event_trigger e
	) definitions`)
	relations = append(relations, relation{Name: "trigger definitions"})
	results := db.Pool.SendBatch(t.Context(), &batch)
	defer results.Close()
	fingerprints := make(map[string]string, len(relations))
	for _, rel := range relations {
		var digest string
		if err := results.QueryRow().Scan(&digest); err != nil {
			t.Fatalf("fingerprint managing-stop %s: %v", rel.Name, err)
		}
		fingerprints[rel.Name] = digest
	}
	if err := results.Close(); err != nil {
		t.Fatalf("finish the managing-stop fingerprint: %v", err)
	}
	return fingerprints
}
