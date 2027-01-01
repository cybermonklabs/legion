//go:build testhooks

package issuelists_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestEveryCutRootIsAnIssueWhoseParentIsInAnotherProject holds v2_cut_roots to its oracle on the
// cut chains' tree: for each reader, the issues it may read whose parent it may not read, which
// the statement finds among the issues whose parent is in another project
// (issueCrossParentSQL, the predicate of issues_cross_parents). The reader of SEEN and SIDE, the
// reader of every project but HIDE and the reader of every project, who has none, read the same
// statement. A read of issues that names issueCrossParentSQL as written reads issues_cross_parents
// even where the planner could read the table, so the index's predicate and the statement's hold
// the same text.
func TestEveryCutRootIsAnIssueWhoseParentIsInAnotherProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.WriteCutChains(t, database)
	issues := apitest.LoadStoredIssues(t, database)
	readers := []struct {
		login string
		sees  func(project string) bool
	}{
		{apitest.CutChainWholeReader, func(string) bool { return true }},
		{apitest.CutChainSeenReader, func(project string) bool { return project == "SEEN" || project == "SIDE" }},
		{apitest.CutChainHiddenReader, func(project string) bool { return project != "HIDE" }},
	}
	roots := 0
	for _, reader := range readers {
		var want []string
		for key, issue := range issues {
			if issue.Parent == nil || !reader.sees(issue.Project) {
				continue
			}
			if parent, ok := issues[*issue.Parent]; ok && !reader.sees(parent.Project) {
				want = append(want, key)
			}
		}
		slices.Sort(want)
		roots += len(want)
		if got := readCutRoots(t, database, reader.login); !slices.Equal(got, want) {
			t.Errorf("v2_cut_roots of %s answers %v, want the issues it may read under a parent it may not: %v", reader.login, got, want)
		}
	}
	if roots == 0 {
		t.Fatal("no reader of the cut chains has a cut root, so the tree decides nothing")
	}
	scans := planScansOfIssues(t, database, `select key from issues c where `+apiissues.IssueCrossParentSQLForTest("c"), nil,
		"set local enable_seqscan = off", "set local enable_bitmapscan = off")
	if !slices.Equal(scans, []string{"issues_cross_parents"}) {
		t.Errorf("a read of issues where %s reads %v, want issues_cross_parents alone: the index's predicate and the statement's differ", apiissues.IssueCrossParentSQLForTest("c"), scans)
	}
}

// TestTheCutRootsReadTheCrossParentsIndexAtProductionsSize runs v2_cut_roots on Production's
// corpus for two restricted readers: the reader of every project but the one that the most issues
// of other projects hang under, as Tenfold's token reader may read every project but the private
// one, whose cut roots once probed the children of every issue of that project, and the reader of
// the largest project alone, whose cut roots once joined every issue of that project to its
// parent. Each reads issues through issues_cross_parents alone, and each answers the issues its
// reader may read under a parent it may not. A statement that tests a row's project with
// project_key = any(<the reader's projects>) fails it: the planner reads every issue of those
// projects from issues_project_list_order, since it cannot count the projects an InitPlan's array
// holds. It is a scale test, which issue_list_scale_test and the Job's scale-tests mode run with
// DISPATCH_ISSUE_LIST_SCALE_TESTS=1 set (requireIssueListScaleTests);
// TestTheCutRootsReadTheCrossParentsIndex holds the same two readers to the same answer and index
// on AccessTree's corpus, with sequential and bitmap scans off, as its relations are small enough
// that the planner reads them whole however a statement is written.
func TestTheCutRootsReadTheCrossParentsIndexAtProductionsSize(t *testing.T) {
	t.Parallel()
	requireIssueListScaleTests(t)
	cutRootsReadTheCrossParentsIndex(t, issuelistseed.Production)
}

func TestTheCutRootsReadTheCrossParentsIndex(t *testing.T) {
	t.Parallel()
	cutRootsReadTheCrossParentsIndex(t, issuelistseed.AccessTree, "set local enable_seqscan = off", "set local enable_bitmapscan = off")
}

func cutRootsReadTheCrossParentsIndex(t *testing.T, profile issuelistseed.Profile, settings ...string) {
	t.Helper()
	database, corpus := openSeededCorpus(t, profile)
	var hidden string
	if err := database.Pool.QueryRow(t.Context(), `
		select split_part(parent_key, '-', 1) from issues
		where `+apiissues.IssueCrossParentSQLForTest("issues")+`
		group by 1 order by count(*) desc, 1 limit 1`).Scan(&hidden); err != nil {
		t.Fatalf("read the project the most issues of other projects hang under: %v", err)
	}
	apitest.SeedExec(t, database, "two restricted members", `insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')`,
		keySetWalkReader, keySetCutReader)
	apitest.SeedExec(t, database, "the walk reader on the largest project's access list", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text))`,
		corpus.LargestProject, keySetWalkReader, issuelistseed.Login(0))
	apitest.SeedExec(t, database, "the cut reader on every access list but the hidden project's", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select p.key, 'person', $1, jsonb_build_object('kind', 'user', 'id', $2::text)
		from projects p
		where p.key <> $3`,
		keySetCutReader, issuelistseed.Login(0), hidden)
	issues := apitest.LoadStoredIssues(t, database)
	for _, reader := range []string{keySetWalkReader, keySetCutReader} {
		t.Run(reader, func(t *testing.T) {
			viewer := resolveCutRootReader(t, database, reader)
			sees := map[string]bool{}
			for _, project := range viewer.Sees {
				sees[project] = true
			}
			var want []string
			for key, issue := range issues {
				if issue.Parent == nil || !sees[issue.Project] {
					continue
				}
				if parent, ok := issues[*issue.Parent]; ok && !sees[parent.Project] {
					want = append(want, key)
				}
			}
			slices.Sort(want)
			if len(want) == 0 {
				t.Fatalf("%s, who sees %v, has no cut root on %s's corpus, so the read decides nothing", reader, viewer.Sees, profile)
			}
			if got := readCutRoots(t, database, reader); !slices.Equal(got, want) {
				t.Errorf("v2_cut_roots of %s answers %d issues, want the %d it may read under a parent it may not", reader, len(got), len(want))
			}
			if scans := planScansOfIssues(t, database, cutRootsStatement(), []any{access.VisibilityArgument(viewer)}, settings...); !slices.Equal(scans, []string{"issues_cross_parents"}) {
				t.Errorf("v2_cut_roots of %s, who may not read %v, reads issues through %v", reader, hiddenOf(t, database, sees), scans)
			}
		})
	}
}

func hiddenOf(t *testing.T, database *store.Store, sees map[string]bool) []string {
	t.Helper()
	var projects []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from projects`).Scan(&projects); err != nil {
		t.Fatalf("read the projects: %v", err)
	}
	return slices.DeleteFunc(projects, func(project string) bool { return sees[project] })
}

func cutRootsStatement() string {
	return `with recursive ` + strings.ReplaceAll(apiissues.V2CutRootsForTest, "$19", "$1") + ` select key from v2_cut_roots order by key`
}

func resolveCutRootReader(t *testing.T, database *store.Store, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), database.Pool, model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true})
	if err != nil {
		t.Fatalf("resolve %s: %v", login, err)
	}
	return viewer
}

func readCutRoots(t *testing.T, database *store.Store, login string) []string {
	t.Helper()
	viewer := resolveCutRootReader(t, database, login)
	rows, err := database.Pool.Query(t.Context(), cutRootsStatement(), access.VisibilityArgument(viewer))
	if err != nil {
		t.Fatalf("read the cut roots of %s: %v", login, err)
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("read the cut roots of %s: %v", login, err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the cut roots of %s: %v", login, err)
	}
	return keys
}

func planScansOfIssues(t *testing.T, database *store.Store, statement string, arguments []any, settings ...string) []string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, setting := range settings {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), `explain (format json) `+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("plan %s: %v", statement, err)
	}
	var plans []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the plan of %s: %v", statement, err)
	}
	scans := map[string]bool{}
	var indexes func(node map[string]any)
	indexes = func(node map[string]any) {
		if index, ok := node["Index Name"].(string); ok {
			scans[index] = true
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			indexes(child.(map[string]any))
		}
	}
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		children, _ := node["Plans"].([]any)
		if node["Relation Name"] == "issues" {
			switch index, _ := node["Index Name"].(string); {
			case index != "":
				scans[index] = true
			case node["Node Type"] == "Bitmap Heap Scan":
				for _, child := range children {
					indexes(child.(map[string]any))
				}
				return
			default:
				scans[node["Node Type"].(string)] = true
			}
		}
		for _, child := range children {
			walk(child.(map[string]any))
		}
	}
	walk(plans[0].Plan)
	return slices.Sorted(maps.Keys(scans))
}
