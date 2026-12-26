package contractstore

import (
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestProducerMembershipRequiresPositiveTestIsolation(t *testing.T) {
	change := Change{Table: "entries", Column: "label", Kind: "dropped"}
	for _, row := range []struct {
		name, helper, command         string
		operator, test, unknownCaller bool
		wantRefusal                   bool
	}{
		{"shared test directory helper", "e2e/lib/db.sh", "psql -c \"$1\"", true, true, false, true},
		{"isolated test directory helper", "e2e/lib/db.sh", "psql -c \"$1\"", false, true, false, false},
		{"ordinary helper used only by test", "lib/database.sh", "psql -f \"$1\"", false, true, false, false},
		{"ordinary helper without callers", "lib/database.sh", "psql -f \"$1\"", false, false, false, true},
		{"test named operational helper", "lib/test_database.sh", "psql -f \"$1\"", true, true, false, true},
		{"unresolved incoming caller", "lib/database.sh", "psql -f \"$1\"", false, true, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{row.helper: {Data: []byte("#!/bin/sh\n" + row.command + "\n")}}
			build := ""
			if row.test {
				files["check.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\n. " + row.helper + "\n")}
				build += "sh_test(name = \"check\", srcs = [\"check.sh\"])\n"
			}
			if row.operator {
				files["operator.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\n. " + row.helper + "\n")}
				build += "sh_binary(name = \"operator\", srcs = [\"operator.sh\"])\n"
			}
			if row.unknownCaller {
				files["caller.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\n\"$runner\" \"$target\"\n")}
			}
			if build != "" {
				files["BUILD.bazel"] = &fstest.MapFile{Data: []byte(build)}
			}
			uses, err := ProducerUses(files, []Change{change})
			if (err != nil) != row.wantRefusal || len(uses) != 0 {
				t.Fatalf("uses=%+v, err=%v; want refusal=%t", uses, err, row.wantRefusal)
			}
			inventory := EnumerateProducers(files)
			found := false
			for _, site := range inventory.Sites {
				if site.Source != row.helper || site.Kind != "psql" {
					continue
				}
				found = true
				if len(site.Evidence) == 0 {
					t.Fatalf("membership lost its evidence: %+v", site)
				}
				if !row.wantRefusal && (site.Membership != "test-only" || site.Exclusion == "") {
					t.Fatalf("test-only sender lost its exclusion evidence: %+v", site)
				}
			}
			if !found {
				t.Fatal("helper sender disappeared from the enumeration")
			}
		})
	}
}

func TestProducerMembershipDoesNotInferIsolationFromNamesOrIncompleteBuilds(t *testing.T) {
	for _, row := range []struct{ name, build, caller string }{
		{"test suffix alone", "", ""},
		{"unresolved build inputs", "sh_test(name = \"check\", srcs = glob([\"*.sh\"]))\n", ""},
		{"unknown build macro", "custom_test(name = \"check\", srcs = [\"test_db.sh\"])\n", ""},
		{"dynamic source", "sh_test(name = \"check\", srcs = [\"check.sh\"])\n", ". \"$helper\"\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{"test_db.sh": {Data: []byte("psql -f \"$1\"\n")}}
			if row.build != "" {
				files["BUILD.bazel"] = &fstest.MapFile{Data: []byte(row.build)}
			}
			if row.caller != "" {
				files["check.sh"] = &fstest.MapFile{Data: []byte(row.caller)}
			}
			if uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}}); err == nil {
				t.Fatalf("unproved test isolation admitted: uses=%+v", uses)
			}
		})
	}
}

func TestActualAutodeployRetainsWrappedPSQLAndDumpEndpoints(t *testing.T) {
	data, err := os.ReadFile("../../../../deploy/scripts/autodeploy.sh")
	if err != nil {
		t.Fatal(err)
	}
	const source = "packages/envoy/deploy/scripts/autodeploy.sh"
	files := fstest.MapFS{source: {Data: data}}
	inventory := EnumerateProducers(files)
	clients := map[string]bool{"psql": false, "pg_dump": false}
	for _, site := range inventory.Sites {
		if _, ok := clients[site.Kind]; ok && site.Source == source && site.Line > 0 {
			clients[site.Kind] = true
		}
	}
	for client, found := range clients {
		if !found {
			t.Errorf("real deployment %s endpoint disappeared: %+v", client, inventory)
		}
	}
	uses, err := ProducerUses(files, []Change{{Table: "schema_migrations", Column: "version", Kind: "dropped"}})
	if err == nil {
		t.Fatalf("real deployment authorized version contraction: uses=%+v", uses)
	}
	for _, want := range []string{source + ":", "schema_migrations.version", "psql", "pg_dump", "provenance"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("deployment refusal %q does not identify %q", err, want)
		}
	}
}

func TestPythonSubprocessLiteralClientRetainsUnknownSQLInput(t *testing.T) {
	const source = "operator.py"
	files := fstest.MapFS{source: {Data: []byte("import subprocess, sys\nurl = sys.argv[2]\nsubprocess.run([\"psql\", url, \"-f\", sys.argv[1]])\n")}}
	uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}})
	if err == nil {
		t.Fatalf("Python client input authorized contraction: uses=%+v", uses)
	}
	for _, want := range []string{source + ":3", "psql", "entries.label", "provenance"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Python refusal %q does not identify %q", err, want)
		}
	}
}

func TestProducerEnumerationKeepsAllSitesErrorsAndExclusions(t *testing.T) {
	files := fstest.MapFS{
		"bin/database":      {Data: []byte("#!/bin/sh\npsql -f \"$1\"\npg_dump \"$DATABASE_URL\"\n")},
		"broken.sh":         {Data: []byte("psql -c \"$1\"\nquery='select label from entries\n")},
		"schema/broken.sql": {Data: []byte("select label from entries where")},
	}
	inventory := EnumerateProducers(files)
	want := map[string]bool{"bin/database:2:psql": false, "bin/database:3:pg_dump": false, "broken.sh:1:psql": false}
	parseError, exclusion := false, false
	for _, site := range inventory.Sites {
		key := site.Source + ":" + strconv.Itoa(site.Line) + ":" + site.Kind
		if _, ok := want[key]; ok {
			want[key] = true
		}
		if site.Source == "broken.sh" && len(site.Unknown) != 0 {
			for _, reason := range site.Unknown {
				parseError = parseError || strings.Contains(reason, "unterminated")
			}
		}
		if site.Source == "schema/broken.sql" && site.Exclusion != "" && len(site.Evidence) != 0 && len(site.Unknown) != 0 {
			exclusion = true
		}
	}
	for key, found := range want {
		if !found {
			t.Errorf("candidate %s disappeared: %+v", key, inventory)
		}
	}
	if !parseError || !exclusion {
		t.Errorf("parse or schema-exclusion evidence disappeared: %+v", inventory)
	}
	_, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}, {Table: "other", Column: "id"}})
	if err == nil {
		t.Fatal("unresolved senders admitted")
	}
	for _, want := range []string{"bin/database:2", "bin/database:3", "broken.sh:1", "unterminated", "entries.label", "other.id"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("aggregate refusal %q does not identify %q", err, want)
		}
	}
}

func TestProducerEnumerationRetainsUnreadClientFiles(t *testing.T) {
	files := producerUnreadFS{FS: fstest.MapFS{
		"operator": {Data: []byte("#!/bin/sh\npsql -c \"$1\"\n")},
		"other.sh": {Data: []byte("pg_dump \"$DATABASE_URL\"\n")},
	}, unread: "operator"}
	inventory := EnumerateProducers(files)
	if len(inventory.Diagnostics) == 0 || !strings.Contains(strings.Join(inventory.Diagnostics, "; "), "operator") {
		t.Fatalf("unread extensionless client disappeared: %+v", inventory)
	}
	_, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}})
	if err == nil || !strings.Contains(err.Error(), "operator") || !strings.Contains(err.Error(), "other.sh:1") {
		t.Fatalf("unread and unresolved clients need aggregate refusal: %v", err)
	}
}

type producerUnreadFS struct {
	fs.FS
	unread string
}

func (files producerUnreadFS) Open(name string) (fs.File, error) {
	if name == files.unread {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return files.FS.Open(name)
}

func TestProducerEnumerationKeepsUnresolvedProcessInputs(t *testing.T) {
	for _, row := range []struct{ source, text string }{
		{"operator.sh", "#!/bin/sh\n\"$runner\" \"$1\"\n"},
		{"operator.py", "import subprocess, sys\nsubprocess.run(sys.argv[1:])\n"},
	} {
		t.Run(row.source, func(t *testing.T) {
			uses, err := ProducerUses(fstest.MapFS{row.source: {Data: []byte(row.text)}}, []Change{{Table: "entries", Column: "label"}})
			if err == nil || !strings.Contains(err.Error(), row.source+":2") {
				t.Fatalf("unresolved process input authorized contraction: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

func TestProducerEnumerationKeepsEveryQuotedSender(t *testing.T) {
	files := fstest.MapFS{
		"operator.sh": {Data: []byte("#!/bin/sh\npg_client 0 'psql -f \"$1\"; pg_dump \"$DATABASE_URL\"'\n")},
		"operator.py": {Data: []byte("import subprocess\nsubprocess.run([\"psql\", url, \"-f\", source])\nsubprocess.run([\"pg_dump\", url])\n")},
	}
	inventory := EnumerateProducers(files)
	for _, source := range []string{"operator.sh", "operator.py"} {
		for _, client := range []string{"psql", "pg_dump"} {
			found := false
			for _, site := range inventory.Sites {
				found = found || site.Source == source && site.Kind == client
			}
			if !found {
				t.Errorf("%s %s disappeared: %+v", source, client, inventory)
			}
		}
	}
}

func TestProducerMembershipFollowsBuildDependencyEdges(t *testing.T) {
	for _, operational := range []bool{false, true} {
		t.Run(strconv.FormatBool(operational), func(t *testing.T) {
			build := "filegroup(name = \"database\", srcs = [\"lib/db.sh\"])\nsh_test(name = \"check\", srcs = [\"check.sh\"], data = [\":database\"])\n"
			if operational {
				build += "sh_binary(name = \"operator\", srcs = [\"operator.sh\"], data = [\":database\"])\n"
			}
			files := fstest.MapFS{
				"BUILD.bazel": {Data: []byte(build)},
				"lib/db.sh":   {Data: []byte("psql -f \"$1\"\n")},
				"check.sh":    {Data: []byte("true\n")},
			}
			if operational {
				files["operator.sh"] = &fstest.MapFile{Data: []byte("true\n")}
			}
			uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}})
			if (err != nil) != operational || len(uses) != 0 {
				t.Fatalf("build dependency membership: uses=%+v, err=%v; operational=%t", uses, err, operational)
			}
		})
	}
}

func TestProducerMembershipDoesNotHideOperationalCallerParseFailures(t *testing.T) {
	files := fstest.MapFS{
		"BUILD.bazel": {Data: []byte("sh_test(name = \"check\", srcs = [\"check.sh\"])\n")},
		"check.sh":    {Data: []byte(". lib/db.sh\n")},
		"lib/db.sh":   {Data: []byte("psql -f \"$1\"\n")},
		"operator.sh": {Data: []byte("query='unterminated\n")},
	}
	uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}})
	if err == nil || !strings.Contains(err.Error(), "operator.sh:1") || !strings.Contains(err.Error(), "lib/db.sh:1") {
		t.Fatalf("incomplete caller inventory authorized test isolation: uses=%+v, err=%v", uses, err)
	}
}

func TestProducerEnumerationReportsEachSQLStatement(t *testing.T) {
	inventory := EnumerateProducers(fstest.MapFS{
		"queries.sql": {Data: []byte("select label from entries;\nselect id from other;")},
		"broken.sql":  {Data: []byte("select label from entries where")},
	})
	count, parseFailure := 0, false
	for _, site := range inventory.Sites {
		if site.Source == "queries.sql" && site.Kind == "sql" {
			count++
		}
		parseFailure = parseFailure || site.Source == "broken.sql" && len(site.Unknown) != 0
	}
	if count != 2 || !parseFailure {
		t.Fatalf("SQL statement/parse evidence disappeared: %+v", inventory)
	}
}

func TestProducerShellDataDoesNotInventExecutionSites(t *testing.T) {
	for _, row := range []struct{ name, text string }{
		{"parameter assignment", "work=${1:-\"${GITHUB_WORKSPACE:?checkout required}/go.work\"}\n"},
		{"quoted parameter assignment", "config=\"${RUNNER_TEMP:?temporary directory required}/bazel-downloader.cfg\"\n"},
		{"echo assignment syntax", "echo \"go-version=$version\" >>\"${GITHUB_OUTPUT:?output required}\"\n"},
		{"echo command text", "echo 'psql -f \"$1\"; pg_dump \"$DATABASE_URL\"'\n"},
		{"printf command text", "printf '%s\\n' 'psql pg_dump pg_dumpall'\n"},
		{"test operands", "[ \"${TESTED_SHA:-}\" = \"$expected\" ]\n"},
		{"extended test operands", "[[ ${TESTED_SHA:-} =~ ^[0-9a-f]{40}$ ]]\n"},
		{"client test operand", "[ \"$client\" = psql ]\n"},
		{"argument count condition", "[ $# -gt 0 ] && echo \"$#\"\n"},
		{"arithmetic condition", "(( $# > 0 )) && echo \"$#\"\n"},
		{"redirected group", "{ echo \"common --downloader_config=$config\"; } > \"$HOME/.bazelrc\"\n"},
		{"redirection without command", "> \"$destination\"\n"},
		{"client redirection target", "echo ready > psql\n"},
		{"loop operands", "for client in psql pg_dump \"$other\"; do echo \"$client\"; done\n"},
		{"quoted heredoc data", "echo <<'DATA'\npsql -f \"$1\"\n$(pg_dump \"$DATABASE_URL\")\nDATA\n"},
		{"client lookup", "command -v psql\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{"operator.sh": {Data: []byte(row.text)}}
			inventory := EnumerateProducers(files)
			if len(inventory.Sites) != 0 || len(inventory.Diagnostics) != 0 {
				t.Fatalf("shell data invented execution: %+v", inventory)
			}
			if uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}}); err != nil || len(uses) != 0 {
				t.Fatalf("shell data refused contraction: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

func TestProducerShellCommandPositionsRetainExecution(t *testing.T) {
	for _, row := range []struct {
		name, text, kind string
		line             int
	}{
		{"dynamic executable", "#!/bin/sh\n\"$runner\" \"$target\"\n", "unresolved-process", 2},
		{"dynamic argument command", "#!/bin/sh\necho ready; ${runner} \"$target\"\n", "unresolved-process", 2},
		{"assignment substitution", "#!/bin/sh\nwork=$(\"$runner\" \"$target\")\n", "unresolved-process", 2},
		{"nested substitution", "#!/bin/sh\necho \"$(printf '%s' \"$(\"$runner\" \"$target\")\")\"\n", "unresolved-process", 2},
		{"parameter default substitution", "#!/bin/sh\nwork=${value:-$(\"$runner\" \"$target\")}\n", "unresolved-process", 2},
		{"redirection substitution", "#!/bin/sh\necho ready > \"$(\"$runner\" \"$target\")\"\n", "unresolved-process", 2},
		{"condition substitution", "#!/bin/sh\n[[ $(\"$runner\" \"$target\") = ready ]]\n", "unresolved-process", 2},
		{"process substitution", "#!/bin/bash\necho <(\"$runner\" \"$target\")\n", "unresolved-process", 2},
		{"heredoc substitution", "#!/bin/sh\necho <<DATA\n$(\"$runner\" \"$target\")\nDATA\n", "unresolved-process", 3},
		{"loop body command", "#!/bin/sh\nfor target in \"$@\"; do \"$runner\" \"$target\"; done\n", "unresolved-process", 2},
		{"source input", "#!/bin/sh\n. \"$source\"\n", "process-input", 2},
		{"command input", "#!/bin/sh\ncommand \"$runner\" \"$target\"\n", "process-input", 2},
		{"heredoc client input", "#!/bin/sh\nssh host sh <<'COMMANDS'\npsql -f \"$1\"\nCOMMANDS\n", "psql", 3},
		{"here string client input", "#!/bin/bash\nbash <<< 'pg_dump \"$DATABASE_URL\"'\n", "pg_dump", 2},
		{"backtick sender", "#!/bin/sh\nquery=`psql \"$DATABASE_URL\" -c \"$QUERY\"`\n", "psql", 2},
		{"environment assignment", "#!/bin/sh\nPGOPTIONS=\"$options\" psql -f \"$source\"\n", "psql", 2},
		{"quoted executable", "#!/bin/sh\n'psql' -f \"$source\"\n", "psql", 2},
		{"escaped executable", "#!/bin/sh\np\\sql -f \"$source\"\n", "psql", 2},
		{"conditional sender", "#!/bin/sh\n[ $# -gt 0 ] && psql -f \"$1\"\n", "psql", 2},
		{"extended conditional sender", "#!/bin/bash\nif [[ ${TESTED_SHA:-} ]]; then pg_dump \"$DATABASE_URL\"; fi\n", "pg_dump", 2},
		{"eval input", "#!/bin/sh\neval \"$command\"\n", "process-input", 2},
		{"interpreter input", "#!/bin/sh\nbash \"$source\"\n", "process-input", 2},
		{"exec input", "#!/bin/sh\nexec \"$runner\" \"$target\"\n", "process-input", 2},
		{"client assignment", "#!/bin/sh\nrunner=psql\n\"$runner\" \"$target\"\n", "psql", 2},
		{"quoted command assignment", "#!/bin/sh\nmessage='psql -f \"$1\"; pg_dump \"$DATABASE_URL\"'\n", "psql", 2},
		{"wrapper interpreter input", "#!/bin/sh\ntimeout \"$1\" docker run \"$PG_DUMP_IMAGE\" sh -c \"$2\"\n", "process-input", 2},
		{"external plan loader", "#!/bin/sh\nloader load-card-corpus \"$source\"\n", "load-card-corpus", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{"operator.sh": {Data: []byte(row.text)}}
			inventory := EnumerateProducers(files)
			found := false
			for _, site := range inventory.Sites {
				if site.Source == "operator.sh" && site.Line == row.line && site.Kind == row.kind && site.Exclusion == "" && len(site.Unknown) != 0 {
					found = true
				}
			}
			if !found {
				t.Fatalf("actual command disappeared: want line=%d kind=%s, inventory=%+v", row.line, row.kind, inventory)
			}
			uses, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}})
			if err == nil || len(uses) != 0 || !strings.Contains(err.Error(), "operator.sh:"+strconv.Itoa(row.line)) {
				t.Fatalf("actual command admitted contraction: uses=%+v, err=%v", uses, err)
			}
		})
	}
}

func TestProducerShellQuotedWrappersKeepEachSenderLocation(t *testing.T) {
	const text = "#!/bin/sh\npg_client 0 'psql -f \"$1\";\npg_dump \"$DATABASE_URL\";\npg_dumpall \"$DATABASE_URL\"'\n"
	inventory := EnumerateProducers(fstest.MapFS{"operator.sh": {Data: []byte(text)}})
	for _, row := range []struct {
		kind string
		line int
	}{{"psql", 2}, {"pg_dump", 3}, {"pg_dumpall", 4}} {
		found := false
		for _, site := range inventory.Sites {
			found = found || site.Kind == row.kind && site.Line == row.line && site.Exclusion == "" && len(site.Unknown) != 0
		}
		if !found {
			t.Errorf("wrapped %s at line %d disappeared: %+v", row.kind, row.line, inventory)
		}
	}
}

func TestProducerShellKeepsMultilineSQLGeneration(t *testing.T) {
	for _, text := range []string{
		"query='select label\nfrom entries'\n",
		"query=\"select ${column}\nfrom entries\"\n",
		"printf '%s\\n' 'select label\nfrom entries'\n",
		"echo <<'SQL'\nselect label\nfrom entries;\nSQL\n",
	} {
		files := fstest.MapFS{"operator.sh": {Data: []byte(text)}}
		inventory := EnumerateProducers(files)
		found := false
		for _, site := range inventory.Sites {
			found = found || site.Kind == "sql-generation" && site.Exclusion == "" && len(site.Unknown) != 0
		}
		if !found {
			t.Fatalf("SQL generation disappeared: %+v", inventory)
		}
		if _, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}}); err == nil {
			t.Fatal("SQL generation authorized contraction")
		}
	}
}

func TestProducerShellSyntaxErrorsRemainDiagnostic(t *testing.T) {
	for _, text := range []string{
		"psql -f \"$1\"\nquery='unterminated\n",
		"psql -f \"$1\"\n)\n",
		"psql -f \"$1\"\necho <<SQL\nunterminated\n",
	} {
		files := fstest.MapFS{"operator.sh": {Data: []byte(text)}}
		inventory := EnumerateProducers(files)
		sender, failure := false, false
		for _, site := range inventory.Sites {
			sender = sender || site.Kind == "psql" && site.Line == 1
			failure = failure || site.Kind == "parse-error" && site.Line == 2 && len(site.Unknown) != 0
		}
		if !sender || !failure {
			t.Fatalf("syntax failure hid a sender or became unused input: %+v", inventory)
		}
		if _, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}}); err == nil {
			t.Fatal("shell syntax failure authorized contraction")
		}
	}
}

func TestProducerShellCallerUncertaintyStillPreventsIsolation(t *testing.T) {
	for _, caller := range []string{
		"custom-loader \"$source\"\n",
		"helper=lib/db.sh\n. \"$helper\"\n",
		". lib/db.sh > \"$log\"\n",
		"psql \"$DATABASE_URL\" --file=query.sql\n",
		"bash -c \"$script\"\n",
		"eval \"$script\"\n",
		"if true; then . lib/db.sh; fi\n",
	} {
		files := fstest.MapFS{
			"BUILD.bazel": {Data: []byte("sh_test(name = \"check\", srcs = [\"check.sh\"])\n")},
			"check.sh":    {Data: []byte(caller)},
			"lib/db.sh":   {Data: []byte("psql -f \"$1\"\n")},
		}
		inventory := EnumerateProducers(files)
		if !strings.Contains(strings.Join(inventory.MembershipUnknown, "\n"), "check.sh:") {
			t.Fatalf("unresolved caller provenance disappeared: %+v", inventory)
		}
		if _, err := ProducerUses(files, []Change{{Table: "entries", Column: "label"}}); err == nil {
			t.Fatalf("unresolved caller %q authorized test isolation", caller)
		}
	}
}

func TestProducerShellOptionReferencesRetainOperationalMembership(t *testing.T) {
	files := fstest.MapFS{
		"BUILD.bazel": {Data: []byte("sh_test(name = \"check\", srcs = [\"check.sh\"], data = [\"query.sql\"])\nsh_binary(name = \"operator\", srcs = [\"operator.sh\"])\n")},
		"check.sh":    {Data: []byte("true\n")},
		"operator.sh": {Data: []byte("psql --file=query.sql\n")},
		"query.sql":   {Data: []byte("select label from entries;\n")},
	}
	inventory := EnumerateProducers(files)
	for _, site := range inventory.Sites {
		if site.Source == "query.sql" && site.Kind == "sql" {
			if site.Membership != "operational" || site.Exclusion != "" {
				t.Fatalf("shell option dropped its operational edge: %+v", site)
			}
			return
		}
	}
	t.Fatalf("SQL source disappeared: %+v", inventory)
}
