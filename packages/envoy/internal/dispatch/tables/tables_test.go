package tables

//ci:reads .dispatch/architecture/** The embedded-record tests load the architecture notes through Load.

import (
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const validRecord = "table: entries\nowner: platform\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\n"

func TestEveryRecordLoads(t *testing.T) {
	t.Run("embedded records", func(t *testing.T) {
		set, err := Load(os.DirFS("../../../../.."))
		if err != nil {
			t.Fatal(err)
		}
		if got := set.Records["schema_migrations"]; got.Owner != "platform" || got.Class != "machinery" || got.Lifecycle != "lasting" || got.AsOf != "refused-under-cut" {
			t.Errorf("metadata for schema_migrations: %+v", got)
		}
	})
	for _, tc := range []struct {
		name string
		from string
		to   string
		want string
	}{
		{"unknown field", "", "writers: []\n", "field writers not found"},
		{"unknown class", "class: entity", "class: unknown", "invalid class"},
		{"unknown lifecycle", "lifecycle: lasting", "lifecycle: unknown", "invalid lifecycle"},
		{"backfill with no reason", "class: entity", "class: backfill", "needs a lifecycle_reason"},
		{"cursor with no reason", "class: entity", "class: cursor", "needs a lifecycle_reason"},
		{"unknown as_of", "as_of: refused-under-cut", "as_of: unknown", "invalid as_of"},
		{"owner TODO", "owner: platform", "owner: TODO", "owner is TODO"},
		{"missing owner file", "owner: platform", "owner: missing", "has no owner file"},
		{"reader with no package", "", "readers: [{reason: read only}]\n", "needs a package"},
		{"file name differs", "table: entries", "table: other", "file name must be <table>.yaml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := validRecord + tc.to
			if tc.from != "" {
				record = strings.Replace(validRecord, tc.from, tc.to, 1)
			}
			records := fstest.MapFS{"entries.yaml": {Data: []byte(record)}}
			owners := fstest.MapFS{"platform.yaml": {Data: []byte("owner: platform\nfunctions: []\n")}}
			_, err := LoadFS(moduleFixture(), records, owners)
			if err == nil || !strings.Contains(err.Error(), "records/entries.yaml") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("LoadFS: got %v, want records/entries.yaml and %q", err, tc.want)
			}
		})
	}

	t.Run("two owners for one function", func(t *testing.T) {
		records := fstest.MapFS{"entries.yaml": {Data: []byte(validRecord)}}
		owners := fstest.MapFS{
			"platform.yaml": {Data: []byte("owner: platform\nfunctions: [touch]\n")},
			"search.yaml":   {Data: []byte("owner: search\nfunctions: [touch]\n")},
		}
		_, err := LoadFS(moduleFixture(), records, owners)
		if err == nil || !strings.Contains(err.Error(), "owners/search.yaml") || !strings.Contains(err.Error(), "owners/platform.yaml") || !strings.Contains(err.Error(), "touch") {
			t.Errorf("LoadFS: got %v, want both owner files and touch", err)
		}
	})
}

func moduleFixture() fstest.MapFS {
	return fstest.MapFS{
		ArchitectureDir + "/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\nDispatch.\n")},
	}
}

func putNote(repo fstest.MapFS, name, parent string, claims ...string) {
	body := "---\nparent: " + parent + "\npaths:\n"
	for _, name := range claims {
		body += "  - '" + name + "'\n"
	}
	repo[ArchitectureDir+"/"+name+".md"] = &fstest.MapFile{Data: []byte(body + "---\nA note.\n")}
}

func TestTheMostSpecificClaimWins(t *testing.T) {
	const literal = "code/route_api_v2_issues_{key}_claim+put.go"
	const brackets = `code/route_[key]?*.go`
	repo := moduleFixture()
	putNote(repo, "dispatch-alpha", "dispatch-server", "code")
	putNote(repo, "alpha-child", "dispatch-alpha")
	putNote(repo, "alpha-grandchild", "alpha-child", "distant")
	putNote(repo, "dispatch-beta", "dispatch-server", "code/deep", "code/glob*.go", literal, brackets, "code/cistore/read.go")
	for _, name := range []string{literal, brackets, "distant/pkg/main.go", "code/deep/main.go", "code/cistore/read.go", "code/cistore/write.go", "code/route_kx.go", "code/globbed.go"} {
		repo[name] = &fstest.MapFile{}
	}
	set, err := ReadModules(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, module string }{
		{"distant/pkg", "alpha"},
		{"code/deep", "beta"},
		{"code/globbed.go", "beta"},
		{literal, "beta"},
		{brackets, "beta"},
		{"code/route_kx.go", "alpha"},
		{"code/cistore/read.go", "beta"},
		{"code/cistore/write.go", "alpha"},
		{"code/any.go", "alpha"},
		{"code-other/any.go", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := set.ModuleOf(tc.name)
			if err != nil || got != tc.module {
				t.Errorf("ModuleOf(%q) = %q, %v, want %q", tc.name, got, err, tc.module)
			}
		})
	}

	t.Run("overlapping file globs", func(t *testing.T) {
		putNote(repo, "dispatch-gamma", "dispatch-server", "code/*bed.go")
		set, err := ReadModules(repo)
		if err != nil {
			t.Fatal(err)
		}
		_, err = set.ModuleOf("code/globbed.go")
		if err == nil || !strings.Contains(err.Error(), "dispatch-beta.md") || !strings.Contains(err.Error(), "dispatch-gamma.md") {
			t.Errorf("ModuleOf: got %v, want both conflicting notes", err)
		}
	})

	t.Run("same claim in two notes", func(t *testing.T) {
		putNote(repo, "dispatch-gamma", "dispatch-server", "code/deep")
		_, err := ReadModules(repo)
		if err == nil || !strings.Contains(err.Error(), "dispatch-beta.md") || !strings.Contains(err.Error(), "dispatch-gamma.md") {
			t.Errorf("ReadModules: got %v, want both conflicting notes", err)
		}
	})

	claimRulesOfTheOrder(t)
}

func TestEachModuleHoldsTheStoresOfTheFilesItClaims(t *testing.T) {
	repo := moduleFixture()
	putNote(repo, "dispatch-alpha", "dispatch-server", "code")
	putNote(repo, "dispatch-beta", "dispatch-server", "code/deep", "code/cistore/read.go")
	for _, name := range []string{"code/deep/main.go", "code/graphstore/io.go", "code/cistore/read.go", "code/cistore/write.go"} {
		repo[name] = &fstest.MapFile{}
	}
	empty := fstest.MapFS{".": {Mode: os.ModeDir}}
	set, err := LoadFS(repo, empty, empty)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"code/cistore", "code/graphstore"}; !slices.Equal(set.StorePackages("alpha"), want) {
		t.Errorf("alpha store packages: got %v, want %v", set.StorePackages("alpha"), want)
	}
	if want := []string{"code/cistore"}; !slices.Equal(set.StorePackages("beta"), want) {
		t.Errorf("beta store packages: got %v, want %v", set.StorePackages("beta"), want)
	}
}

func TestEveryOwnerHasAModuleNote(t *testing.T) {
	set, err := Load(os.DirFS("../../../../.."))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"platform", "projects", "identity", "github", "graph", "issues", "documents", "architecture", "priorities",
		"deploys", "legion", "asks", "posts", "checks", "agents", "search", "going",
	} {
		if _, ok := set.Owners[id]; !ok {
			t.Errorf("missing owners/%s.yaml", id)
		}
	}
	for id := range set.Owners {
		if !slices.ContainsFunc(set.Modules, func(m Module) bool { return m.ID == id }) {
			_, note := StorePlace(id)
			t.Errorf("owner %s has no %s with parent dispatch-server", id, note)
		}
	}
}

// The inventory of R6's class: each bookkeeping table with its class and lifecycle. A backfill record
// outside it fails, so a new fill is classed here as it lands.
func TestEveryBookkeepingTableHasItsPlannedLifecycle(t *testing.T) {
	set, err := Load(os.DirFS("../../../../.."))
	if err != nil {
		t.Fatal(err)
	}
	inventory := []struct{ table, class, lifecycle string }{
		{"session_titles_backfill", "backfill", "one-time"},
		{"document_search_backfill", "backfill", "one-time"},
		{"embeddings_project_key_backfill", "backfill", "one-time"},
		{"session_projects_filled", "backfill", "one-time"},
		{"search_coverage_filled", "backfill", "one-time"},
		{"parent_status_fix", "backfill", "one-time"},
		{"issue_sessions_fill", "backfill", "one-time"},
		{"search_items_fill", "backfill", "one-time"},
		{"priority_members_fill", "backfill", "one-time"},
		{"priority_members_fields_fill", "backfill", "one-time"},
		{"priority_members_order_fill", "backfill", "one-time"},
		{"issue_resolved_fill", "backfill", "one-time"},
		{"search_text_versions_fill", "backfill", "lasting"},
		{"text_tree_rebuild", "backfill", "lasting"},
		{"graph_backfill_horizon", "cursor", "lasting"},
		{"block_index_event_cursors", "cursor", "lasting"},
		{"legion_event_cursors", "cursor", "lasting"},
		{"outbox_kept_expiry_cursor", "cursor", "lasting"},
		{"suggestion_outcome_cursor", "cursor", "lasting"},
		{"delivery_reconcile_progress", "cursor", "lasting"},
		{"event_horizon", "machinery", "lasting"},
		{"duty_passes", "machinery", "lasting"},
		{"owner_lock_legacy_mark", "machinery", "one-time"},
		{"project_role_holder_marks", "machinery", "lasting"},
		{"ci_reconcile_passes", "log", "lasting"},
		{"refs_forms_owed", "queue", "lasting"},
		{"refs_grammar_owed", "queue", "lasting"},
		{"block_grammar_owed", "queue", "lasting"},
		{"doc_compaction_owed", "queue", "lasting"},
		{"doc_conditional_edit_queue", "queue", "lasting"},
		{"doc_pending_authors", "queue", "lasting"},
		{"doc_settlements_pending", "queue", "lasting"},
		{"search_term_queue", "queue", "lasting"},
	}
	listed := map[string]bool{}
	for _, want := range inventory {
		listed[want.table] = true
		record, ok := set.Records[want.table]
		if !ok {
			t.Errorf("missing records/%s.yaml", want.table)
			continue
		}
		if record.Class != want.class || record.Lifecycle != want.lifecycle {
			t.Errorf("%s: class %q, lifecycle %q; want %q, %q", want.table, record.Class, record.Lifecycle, want.class, want.lifecycle)
		}
		if strings.TrimSpace(record.LifecycleReason) == "" {
			t.Errorf("%s: missing lifecycle_reason", want.table)
		}
	}
	for table, record := range set.Records {
		if record.Class == "backfill" && !listed[table] {
			t.Errorf("records/%s.yaml: a backfill outside the inventory", table)
		}
	}
}
