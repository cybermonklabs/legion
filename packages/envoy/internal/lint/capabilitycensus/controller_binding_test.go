package capabilitycensus

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestControllerAdmittedRoutesCannotRewriteTheirBinding(t *testing.T) {
	const route = "PUT /api/v2/controller-binding/route"
	const authority = "PATCH /api/v2/controller-binding/authority"
	const writesBinding = `.*api\.refreshSettings at \S+ writes project_controllers`
	for _, test := range []struct {
		name          string
		edits         map[string][][2]string
		refused       bool
		because       string
		authorityOnly bool
		unheld        bool
	}{
		{name: "binding writer is not controller admitted"},
		{name: "site stop not held", unheld: true, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "binding read and unrelated write", edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = readController(r.Context(), tx)\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "direct binding writer", refused: true, because: `.*api\.storeProjectController at \S+ writes project_controllers`, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "earlier commit step", refused: true, because: writesBinding, edits: map[string][][2]string{
			"routes.go": {{"return route.Handler", "next := route.Handler; return func(w http.ResponseWriter, r *http.Request) { next(w, s.withEarlierCommit(r)) }"}},
			"controller.go": {
				{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\tctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckController)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
				{"update project_settings set enabled = true where project_key = 'project'", "update public.project_controllers set session = 'replacement' where project_key = 'project'"},
			},
		}},
		{name: "commit step held in a variable", refused: true, because: writesBinding, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\tstep := refreshSettings\n\tctx := store.WithBeforeRequestWriteCommit(r.Context(), step)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
			{"update project_settings set enabled = true where project_key = 'project'", "update project_controllers set session = 'replacement' where project_key = 'project'"},
		}}},
		{name: "commit step held in a field", refused: true, because: writesBinding, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\theld := commitSteps{before: refreshSettings}\n\tctx := store.WithBeforeRequestWriteCommit(r.Context(), held.before)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
			{"update project_settings set enabled = true where project_key = 'project'", "update project_controllers set session = 'replacement' where project_key = 'project'"},
			{"func alternateRows() []authorityRule { return nil }", "func alternateRows() []authorityRule { return nil }\n\ntype commitSteps struct{ before store.BeforeCommit }"},
		}}},
		{name: "new binding writer", refused: true, because: writesBinding, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{"update project_settings set enabled = true where project_key = 'project'", "delete from project_controllers where project_key = 'project'"},
		}}},
		{name: "unread authority alternatives", refused: true, authorityOnly: true,
			because: "the census cannot read whether the controller rule admits it, since its Authorities is no composite literal", edits: map[string][][2]string{"routes.go": {
				{"Authorities: []authorityRule{fieldController}", "Authorities: alternateRows()"},
			}}},
		{name: "authority a function assigns", refused: true, authorityOnly: true,
			because: "the census cannot read whether the controller rule admits it, since it takes them from fieldController, which a function assigns", edits: map[string][][2]string{"routes.go": {
				{"var fieldController = authorityRule{Alternative: controllerRule}", "var fieldController = authorityRule{}\n\nfunc admitByController() { fieldController.Alternative = controllerRule }"},
			}}},
		{name: "project delete cascades to the binding", refused: true, because: `.*api\.refreshSettings at \S+ deletes from projects, which cascades to project_controllers`,
			edits: map[string][][2]string{"controller.go": {
				{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
				{"update project_settings set enabled = true where project_key = 'project'", "delete from projects where key = 'project'"},
			}}},
		{name: "project merge deletes and cascades to the binding", refused: true, because: `.*api\.refreshSettings at \S+ deletes from projects, which cascades to project_controllers`,
			edits: map[string][][2]string{"controller.go": {
				{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
				{"update project_settings set enabled = true where project_key = 'project'", "merge into projects p using (select 'project' as key) s on p.key = s.key when matched then delete"},
			}}},
		{name: "project update", edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{"update project_settings set enabled = true where project_key = 'project'", "update projects set name = 'renamed' where key = 'project'"},
		}}},
		{name: "binding writer through a run-time table name", refused: true, because: `.*api\.refreshSettings at \S+ sends a statement that writes a table its code names at run time`,
			edits: map[string][][2]string{"controller.go": {
				{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
				{"`update project_settings set enabled = true where project_key = 'project'`", "\"update \" + bindingTable() + \" set session = 'replacement' where project_key = 'project'\""},
				{"func alternateRows() []authorityRule { return nil }", "func alternateRows() []authorityRule { return nil }\n\nfunc bindingTable() string { return \"project_controllers\" }"},
			}}},
		{name: "binding writer through a SQL function", refused: true,
			because: `.*api\.refreshSettings at \S+ sends a statement that calls replace_project_controller, which the census cannot show writes nothing`,
			edits: map[string][][2]string{"controller.go": {
				{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
				{"update project_settings set enabled = true where project_key = 'project'", "select replace_project_controller('project', 'replacement')"},
			}}},
		{name: "binding writer by copy", refused: true, because: writesBinding, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{"update project_settings set enabled = true where project_key = 'project'", "copy project_controllers (project_key, session) from stdin"},
		}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := copiedTree(t, filepath.Join(analysistest.TestData(), "controllerbinding"))
			for file, edits := range test.edits {
				path := filepath.Join(dir, "src", filepath.FromSlash(apiTree), file)
				source, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, edit := range edits {
					if strings.Count(string(source), edit[0]) != 1 {
						t.Fatalf("%s: mutation must replace exactly one site: %q", file, edit[0])
					}
					source = []byte(strings.Replace(string(source), edit[0], edit[1], 1))
				}
				if err := os.WriteFile(path, source, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			census := Census{ResultOnly: Stops.ResultOnly, Sites: map[string]map[string]SiteStop{controllerStop: {controllerStopCode: {Count: 1,
				Reason: "no route the controller rule admits writes the binding"}}}}
			if test.unheld {
				census.Sites = nil
			}
			found := slices.DeleteFunc(linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree), func(line string) bool {
				return !strings.Contains(line, "capabilitycensus: stop: controller-binding: ")
			})
			t.Log("DEBUG\n" + strings.Join(found, "\n"))
			if !test.refused {
				if len(found) != 0 {
					t.Fatalf("safe route failed the controller binding guard:\n%s", strings.Join(found, "\n"))
				}
				return
			}
			for _, want := range []string{route, authority} {
				if test.authorityOnly && want == route {
					continue
				}
				refusal := regexp.MustCompile(regexp.QuoteMeta(want+": ") + test.because)
				if !slices.ContainsFunc(found, refusal.MatchString) {
					t.Errorf("guard accepted %s after %s, or refused it for another cause than %q; findings:\n%s", want, test.name, test.because, strings.Join(found, "\n"))
				}
			}
		})
	}
}
