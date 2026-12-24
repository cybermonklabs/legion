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
	const route = `PUT /api/v2/controller-binding/route: `
	const authority = `PATCH /api/v2/controller-binding/authority: `
	const begun = "\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())"
	const refreshed = "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"
	const settings = "update project_settings set enabled = true where project_key = 'project'"
	const helpers = "func alternateRows() []authorityRule { return nil }"
	reaches := func(writer string) []string {
		pattern := `the controller rule admits it, and the walk from its handler and its layers, every stop entered, reaches ` + writer
		return []string{route + pattern, authority + pattern}
	}
	for _, test := range []struct {
		name   string
		edits  map[string][][2]string
		want   []string
		unheld bool
	}{
		{name: "binding writer is not controller admitted"},
		{name: "site stop not held", unheld: true, edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "binding read and unrelated write", edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = readController(r.Context(), tx)\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "direct binding writer", want: reaches(`api\.storeProjectController, which at \S+ sends a statement that writes project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			}}},
		{name: "binding writer behind an interface", want: reaches(`api\.storeProjectController, which`), edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = bindings.bind(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{helpers, helpers + "\n\ntype bindingStore interface{ bind(context.Context, queryer) error }\n\ntype pgBinding struct{}\n\n" +
				"func (pgBinding) bind(ctx context.Context, q queryer) error { return storeProjectController(ctx, q) }\n\nvar bindings bindingStore = pgBinding{}"},
		}}},
		{name: "earlier commit step", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`), edits: map[string][][2]string{
			"routes.go": {{"return route.Handler", "next := route.Handler; return func(w http.ResponseWriter, r *http.Request) { next(w, s.withEarlierCommit(r)) }"}},
			"controller.go": {
				{begun, "\tctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckController)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
				{settings, "update public.project_controllers set session = 'replacement' where project_key = 'project'"},
			},
		}},
		{name: "commit step held in a variable", want: reaches(`api\.refreshSettings, which`), edits: map[string][][2]string{"controller.go": {
			{begun, "\tstep := refreshSettings\n\tctx := store.WithBeforeRequestWriteCommit(r.Context(), step)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
			{settings, "update project_controllers set session = 'replacement' where project_key = 'project'"},
		}}},
		{name: "commit step held in a field", want: reaches(`api\.refreshSettings, which`), edits: map[string][][2]string{"controller.go": {
			{begun, "\theld := commitSteps{before: refreshSettings}\n\tctx := store.WithBeforeRequestWriteCommit(r.Context(), held.before)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
			{settings, "update project_controllers set session = 'replacement' where project_key = 'project'"},
			{helpers, helpers + "\n\ntype commitSteps struct{ before store.BeforeCommit }"},
		}}},
		{name: "closure called through a func-typed field", want: []string{`the function literal #1 in controller\.go of package api reaches api\.storeProjectController, which writes ` +
			`project_controllers, and it is a function literal whose value is taken`}, edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = controllerBinder.bind(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{helpers, helpers + "\n\ntype binder struct{ bind func(context.Context, queryer) error }\n\n" +
				"var controllerBinder = binder{bind: func(ctx context.Context, q queryer) error { return storeProjectController(ctx, q) }}"},
		}}},
		{name: "binding writer taken as a value", want: []string{`api\.storeProjectController writes project_controllers, and its value is taken here`},
			edits: map[string][][2]string{"controller.go": {
				{helpers, helpers + "\n\nvar laterBinding = storeProjectController"},
			}}},
		{name: "binding writer outside the list", want: []string{`api\.rogueBinding at \S+ sends a statement that writes project_controllers, and ` +
			`Census\.ControllerBinding\.Writers does not name it`}, edits: map[string][][2]string{"controller.go": {
			{helpers, helpers + "\n\nfunc rogueBinding(ctx context.Context, q queryer) error {\n\treturn q.Exec(ctx, `delete from project_controllers where project_key = 'other'`)\n}"},
		}}},
		{name: "unreadable statement with no entry", want: []string{`api\.unreadBinding sends a statement whose SQL the census cannot read.*, so the census cannot ` +
			`tell whether it writes project_controllers`}, edits: map[string][][2]string{"controller.go": {
			{helpers, helpers + "\n\nfunc unreadBinding(ctx context.Context, q queryer) error {\n\treturn q.Exec(ctx, os.Getenv(\"BINDING_SQL\"))\n}"},
			{"\t\"net/http\"\n", "\t\"net/http\"\n\t\"os\"\n"},
		}}},
		{name: "new binding writer", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "delete from project_controllers where project_key = 'project'"},
			}}},
		{name: "unread authority alternatives", want: []string{authority + `the census cannot read whether the controller rule admits it, since its Authorities ` +
			`is no composite literal`}, edits: map[string][][2]string{"routes.go": {
			{"Authorities: []authorityRule{fieldController}", "Authorities: alternateRows()"},
		}}},
		{name: "authority a function assigns", want: []string{authority + `the census cannot read whether the controller rule admits it, since it takes them ` +
			`from fieldController, which a function assigns`}, edits: map[string][][2]string{"routes.go": {
			{"var fieldController = authorityRule{Alternative: controllerRule}",
				"var fieldController = authorityRule{}\n\nfunc admitByController() { fieldController.Alternative = controllerRule }"},
		}}},
		{name: "project delete cascades to the binding", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes projects, whose ` +
			`foreign key action writes project_controllers`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "delete from projects where key = 'project'"},
		}}},
		{name: "project merge deletes and cascades to the binding", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes projects, ` +
			`whose foreign key action writes project_controllers`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "merge into projects p using (select 'project' as key) s on p.key = s.key when matched then delete"},
		}}},
		{name: "project update", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "update projects set name = 'renamed' where key = 'project'"},
		}}},
		{name: "lock and notify beside an unrelated write", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "with locked as (select pg_advisory_xact_lock_shared(1, 2)) update project_settings set enabled = true from locked " +
				"where project_key = pg_notify('settings', 'project')::text"},
		}}},
		{name: "binding writer through a run-time table name", want: reaches(`api\.refreshSettings, which`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{"`update project_settings set enabled = true where project_key = 'project'`", "\"update \" + bindingTable() + \" set session = 'replacement' where project_key = 'project'\""},
			{helpers, helpers + "\n\nfunc bindingTable() string { return \"project_controllers\" }"},
		}}},
		{name: "binding writer through a SQL function", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that calls replace_project_controller`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "select replace_project_controller('project', 'replacement')"},
			}}},
		{name: "binding writer by copy", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "copy project_controllers (project_key, session) from stdin"},
			}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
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
			census := Census{ResultOnly: Stops.ResultOnly, ControllerBinding: ControllerBinding{Writers: []string{"api.storeProjectController"},
				Cascades: []BindingCascade{{Table: "projects", Delete: true}}}}
			if !test.unheld {
				census.Sites = map[string]map[string]SiteStop{controllerStop: {controllerStopCode: {Count: 1, Reason: "no route the controller rule admits writes the binding"}}}
			}
			found := slices.DeleteFunc(linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree), func(line string) bool {
				return !strings.Contains(line, "capabilitycensus: stop: controller-binding: ")
			})
			if len(test.want) == 0 {
				if len(found) != 0 {
					t.Fatalf("the controller binding guard failed a safe tree:\n%s", strings.Join(found, "\n"))
				}
				return
			}
			for _, want := range test.want {
				if !slices.ContainsFunc(found, regexp.MustCompile(want).MatchString) {
					t.Errorf("the guard reported no line matching %q after %s; findings:\n%s", want, test.name, strings.Join(found, "\n"))
				}
			}
		})
	}
}
