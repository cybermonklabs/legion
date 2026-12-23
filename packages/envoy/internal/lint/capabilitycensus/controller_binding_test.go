package capabilitycensus

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestControllerAdmittedRoutesCannotRewriteTheirBinding(t *testing.T) {
	const route = "PUT /api/v2/controller-binding/route"
	const authority = "PATCH /api/v2/controller-binding/authority"
	for _, test := range []struct {
		name    string
		edits   map[string][][2]string
		refused bool
	}{
		{name: "binding writer is not controller admitted"},
		{name: "binding read and unrelated write", edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = readController(r.Context(), tx)\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "direct binding writer", refused: true, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "earlier commit step", refused: true, edits: map[string][][2]string{
			"routes.go": {{"return route.Handler", "next := route.Handler; return func(w http.ResponseWriter, r *http.Request) { next(w, s.withEarlierCommit(r)) }"}},
			"controller.go": {
				{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\tctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckController)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
				{"update project_settings set enabled = true where project_key = 'project'", "update public.project_controllers set session = 'replacement' where project_key = 'project'"},
			},
		}},
		{name: "new binding writer", refused: true, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{"update project_settings set enabled = true where project_key = 'project'", "delete from project_controllers where project_key = 'project'"},
		}}},
		{name: "unread authority alternatives", refused: true, edits: map[string][][2]string{"routes.go": {
			{"Authorities: []authorityRule{fieldController}", "Authorities: alternateRows()"},
		}}},
		{name: "project delete cascades to the binding", refused: true, edits: map[string][][2]string{"controller.go": {
			{"\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())", "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{"update project_settings set enabled = true where project_key = 'project'", "delete from projects where key = 'project'"},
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
			found := slices.DeleteFunc(linttest.Reported(t, dir, newAnalyzer(Census{}), linttest.Unmatched, apiTree), func(line string) bool {
				return !strings.Contains(line, "capabilitycensus: stop: controller-binding: ")
			})
			if !test.refused {
				if len(found) != 0 {
					t.Fatalf("safe route failed the controller binding guard:\n%s", strings.Join(found, "\n"))
				}
				return
			}
			for _, want := range []string{route, authority} {
				if test.name == "unread authority alternatives" && want == route {
					continue
				}
				if !slices.ContainsFunc(found, func(line string) bool { return strings.Contains(line, want) }) {
					t.Errorf("guard accepted %s after %s; findings:\n%s", want, test.name, strings.Join(found, "\n"))
				}
			}
		})
	}
}
