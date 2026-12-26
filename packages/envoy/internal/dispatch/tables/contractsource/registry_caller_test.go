package contractsource_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

func TestRegistryCallerImmutablePublication(t *testing.T) {
	const ranged = "\tfor _, command := range commands {\n"
	const guarded = "\t\tif command.name == input[0] {\n\t\t\tcommand.run(ctx, conn, input[1:])\n\t\t\treturn\n\t\t}\n"
	const routed = "\troute(context.Background(), conn, os.Args[1:])"
	baseline := externalInputReplace(t, externalInputFixture,
		externalInputEntry, externalInputRegistry,
		"func main() {}", externalInputMain)
	rows := []struct {
		name   string
		refuse bool
		edits  []string
		extra  string
	}{
		{"immutable", false, nil, ""},
		{"renamed", false, []string{"var commands =", "var dispatchers =", "range commands", "range dispatchers", "name string", "selector string", "command.name", "command.selector", "run  func", "perform func", "command.run", "command.perform"}, ""},
		{"unrelated_writer", false, nil, "func writeUnrelated(path string) error { return os.WriteFile(path, []byte(\"unrelated\"), 0o600) }"},
		{"record_pointer", false, []string{ranged, "\tfor index := range commands {\n\t\tcommand := &commands[index]\n"}, ""},
		{"inverted_guard", false, []string{guarded, "\t\tif command.name != input[0] {\n\t\t\tcontinue\n\t\t}\n\t\tcommand.run(ctx, conn, input[1:])\n\t\treturn\n"}, ""},
		{"selected_writer", true, []string{"{ applyRecords(ctx, conn, fetchRecords(input[0])) }", "{ _ = os.WriteFile(input[0], []byte(\"{\\\"statement\\\":\\\"select label from entries\\\"}\"), 0o600); applyRecords(ctx, conn, fetchRecords(input[0])) }"}, ""},
		{"whole_slice", true, nil, "func replaceRegistry() { commands = []command{{\"load\", replacement}} }\nvar replacement func(context.Context, *pgconn.PgConn, []string)"},
		{"whole_record", true, nil, "func replaceRecord() { commands[0] = commands[1] }"},
		{"alias_field", true, nil, "func replaceAlias() { alias := commands; alias[0].run = replacement }\nvar replacement func(context.Context, *pgconn.PgConn, []string)"},
		{"backing_array", true, nil, "func replaceBackingArray() { alias := commands[:0]; _ = append(alias, command{\"load\", replacement}) }\nvar replacement func(context.Context, *pgconn.PgConn, []string)"},
		{"captured_alias", true, nil, "func replaceCaptured() { alias := commands; change := func() { alias[0].run = replacement }; change() }\nvar replacement func(context.Context, *pgconn.PgConn, []string)"},
		{"global_alias", true, nil, "var aliases = commands\nfunc replaceGlobalAlias() { aliases[0] = aliases[1] }"},
		{"address_escape", true, nil, "func escapeRegistry() { unknownRegistry(&commands) }\nfunc unknownRegistry(*[]command)"},
		{"element_escape", true, nil, "func escapeElement() { unknownRecord(&commands[0]) }\nfunc unknownRecord(*command)"},
		{"unknown_function", true, []string{"var commands = []command{\n", "var commands = []command{\n\t{\"other\", unknownFunction},\n"}, "var unknownFunction func(context.Context, *pgconn.PgConn, []string)"},
		{"shared_record", true, []string{"var commands = []command{\n", "var commands = []command{\n\t*shared,\n"}, "var shared = &command{\"other\", func(context.Context, *pgconn.PgConn, []string) {}}\nfunc replaceShared() { shared.run = replacement }\nvar replacement func(context.Context, *pgconn.PgConn, []string)"},
		{"missing_function", true, []string{"var commands = []command{\n", "var commands = []command{\n\t{name: \"other\"},\n"}, ""},
		{"duplicate_label", true, []string{"{\"export\", func", "{\"load\", func"}, ""},
		{"reassigned_record", true, []string{"\t\t\tcommand.run(ctx, conn, input[1:])", "\t\t\tcommand = commands[0]\n\t\t\tcommand.run(ctx, conn, input[1:])"}, ""},
		{"late_record", true, []string{ranged, "\tvar command command\n\tfor index := range commands {\n", "\t\t\tcommand.run(ctx, conn, input[1:])", "\t\t\tcommand = commands[index]\n\t\t\tcommand.run(ctx, conn, input[1:])"}, ""},
		{"republished_array", true, nil, "func publishAnotherAlias() { other = commands }; var other []command"},
		{"every_command", true, []string{guarded, "\t\tcommand.run(ctx, conn, input[1:])\n"}, ""},
		{"no_return", true, []string{"\t\t\treturn\n", ""}, ""},
		{"unknown_guard", true, []string{"command.name == input[0]", "guardAllows(command.name, input[0])"}, "func guardAllows(string, string) bool"},
		{"unknown_input_writer", true, []string{routed, "\tunknownInput(os.Args[1:])\n" + routed}, "func unknownInput([]string)"},
		{"two_invocations", true, []string{routed, routed + "\n" + routed}, ""},
		{"direct_load_beside_dispatch", true, []string{routed, routed + "\n\tapplyRecords(context.Background(), conn, fetchRecords(os.Args[2]))"}, ""},
		{"wrong_discriminant", true, []string{"command.name == input[0]", "command.name == input[1]"}, ""},
		{"unresolved_discriminant", true, []string{"command.name == input[0]", "command.name == transformed(input[0])"}, "func transformed(string) string"},
		{"full_discriminant_input", true, []string{"command.run(ctx, conn, input[1:])", "command.run(ctx, conn, input)"}, ""},
		{"wrong_tail", true, []string{"command.run(ctx, conn, input[1:])", "command.run(ctx, conn, input[:])"}, ""},
		{"converted_record", true, nil, "type otherCommand command\nfunc rewriteConverted() { (*otherCommand)(&commands[0]).run = replacement }\nvar replacement func(context.Context, *pgconn.PgConn, []string)"},
	}
	files := map[string]string{}
	for _, row := range rows {
		files[row.name+"/main.go"] = externalInputReplace(t, baseline, row.edits...) + "\n" + row.extra + "\n"
	}
	result := loadExternalInput(t, files)
	if len(result.artifact.Summary.Unknown) != 0 {
		t.Fatalf("registry fixture lost independent execution coverage: %v", result.artifact.Summary.Unknown)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			sites := externalInputSites(result, row.name)
			if len(sites) < 3 {
				t.Fatalf("registry fixture executions = %d; want at least 3", len(sites))
			}
			var statements []contractsource.Site
			for _, site := range sites {
				if site.Key.Declaration.Name == "transmit" {
					statements = append(statements, site)
				}
			}
			if len(statements) != 2 {
				t.Fatalf("registry fixture lost transmit executions: %+v", sites)
			}
			for _, site := range statements {
				if !strings.HasSuffix(site.Location.File, row.name+"/main.go") {
					t.Errorf("registry refusal lost selected source: %+v", site.Location)
				}
				refused := len(site.Unknown) != 0 || externalSiteUses(t, site, "entries", "label")
				if refused != row.refuse {
					t.Errorf("selected statement refusal=%v; want %v: %+v", refused, row.refuse, site)
				}
			}
			if !row.refuse && slices.ContainsFunc(sites, func(site contractsource.Site) bool { return len(site.Unknown) != 0 }) {
				t.Errorf("immutable registry did not resolve all fixture execution sites: %+v", sites)
			}
		})
	}
}
