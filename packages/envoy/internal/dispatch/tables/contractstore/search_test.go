package contractstore

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func sourceFiles(files map[string]string) fstest.MapFS {
	tree := fstest.MapFS{}
	for name, text := range files {
		tree[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return tree
}

func packed(t *testing.T, plan string) string {
	t.Helper()
	var written bytes.Buffer
	compressed := gzip.NewWriter(&written)
	archive := tar.NewWriter(compressed)
	if err := errors.Join(archive.WriteHeader(&tar.Header{Name: "plan", Mode: 0o644, Size: int64(len(plan))}), second(archive.Write([]byte(plan))), archive.Close(), compressed.Close()); err != nil {
		t.Fatal(err)
	}
	return written.String()
}

func second(_ int, err error) error { return err }

const (
	operatorScript = "packages/envoy/scripts/count.sh"
	runsScript     = "```sh\npackages/envoy/scripts/count.sh\n```\n"
)

// TestSourceUses judges the drop of the table label_fill and of the column entries.label. A refusal is
// a use or a gap.
func TestSourceUses(t *testing.T) {
	const admits, refuses = false, true
	for _, row := range []struct {
		name          string
		files         map[string]string
		table, column bool
	}{
		{"no source writes the name", map[string]string{operatorScript: "psql \"$1\" -c 'select id from entries'\n"}, admits, admits},
		{"a statement uses the table", map[string]string{operatorScript: "psql \"$1\" -c 'delete from label_fill'\n"}, refuses, admits},
		{"a statement uses the column", map[string]string{operatorScript: "psql \"$1\" -c 'select label from entries'\n"}, admits, refuses},
		{"a statement reads a column of the same name in another table", map[string]string{operatorScript: "psql \"$1\" -c 'select label from notes'\n"}, admits, admits},
		{"another case, quotes and a schema", map[string]string{operatorScript: "psql \"$1\" -c 'vacuum PUBLIC.\"Label_Fill\", $x'\n"}, refuses, refuses},
		{"the name is inside a longer one", map[string]string{operatorScript: "psql \"$1\" -c 'vacuum label_fill_default, '$x\n"}, refuses, refuses},
		{"a document's inline code", map[string]string{"docs/guide.md": "Then run `update entries set label = null, x = $1 where` by hand.\n"}, admits, refuses},
		{"a document's prose", map[string]string{"docs/guide.md": "The table label_fill and the column label are gone.\n"}, admits, admits},
		{"a document's block of SQL", map[string]string{"docs/guide.md": "```sql\ndelete from label_fill;\n```\n"}, refuses, admits},
		{"history", map[string]string{"packages/envoy/CHANGELOG.md": "`label_fill` is gone.\n", "docs/plans/old.md": "```sql\ndelete from label_fill;\n```\n"}, admits, admits},
		{"the schema", map[string]string{"packages/envoy/internal/dispatch/store/migrations/1_x.up.sql": "create table label_fill (label text);\n"}, admits, admits},
		{"a file of data", map[string]string{"packages/envoy/scripts/tables.txt": "notes\nlabel_fill\n"}, refuses, refuses},
		{"a manifest", map[string]string{"deploy/jobs/clean.yaml": "apiVersion: v1\nargs: [\"truncate label_fill\"]\n"}, refuses, refuses},
		{"a packed file that a script reads", map[string]string{operatorScript: "tar -xzf packages/envoy/scripts/plans.tgz\n", "packages/envoy/scripts/plans.tgz": "\x1f\x8b\x00"}, refuses, refuses},
		{"an archive that a script reads and that names no table", map[string]string{operatorScript: "tar -xzf packages/envoy/scripts/plans.tgz\n", "packages/envoy/scripts/plans.tgz": packed(t, "delete from notes;")}, admits, admits},
		{"an archive that a script reads and that names the table", map[string]string{operatorScript: "tar -xzf packages/envoy/scripts/plans.tgz\n", "packages/envoy/scripts/plans.tgz": packed(t, "delete from label_fill; select label from entries;")}, refuses, refuses},
		{"an archive in an archive", map[string]string{operatorScript: "tar -xzf packages/envoy/scripts/plans.tgz\n", "packages/envoy/scripts/plans.tgz": packed(t, packed(t, "delete from label_fill; select label from entries;"))}, refuses, refuses},
		{"bytes that are no text and no archive", map[string]string{operatorScript: "cat packages/envoy/scripts/plans.bin\n", "packages/envoy/scripts/plans.bin": "\x00\xffdelete from notes\x00"}, admits, admits},
		{"bytes that hold the name", map[string]string{operatorScript: "cat packages/envoy/scripts/plans.bin\n", "packages/envoy/scripts/plans.bin": "\x00\xffdelete from label_fill; label\x00"}, refuses, refuses},
		{"a packed file that nothing reads", map[string]string{"packages/envoy/scripts/plans.tgz": "\x1f\x8b\x00"}, admits, admits},
		{"a picture", map[string]string{operatorScript: "cp packages/envoy/scripts/logo.png \"$1\"\n", "packages/envoy/scripts/logo.png": "\x89PNG\x00"}, admits, admits},
		{"a script that Go renders", map[string]string{"packages/envoy/infra/aws/scripts.go": "package aws\n\nconst script = `\npsql \"$DATABASE_URL\" -c 'truncate label_fill'\n`\n"}, refuses, refuses},
		{"a name that Go puts into a script", map[string]string{"packages/envoy/infra/main.go": "package main\n\nimport \"fmt\"\n\nconst setting = \"DATABASE_URL\"\n\nfunc script(client, table string) string {\n\treturn fmt.Sprintf(\"%s -c 'truncate %s'\", client, table)\n}\n"}, refuses, refuses},
		{"Go of another product", map[string]string{"packages/daemon/cmd/legiond/main.go": "package main\n\nconst clean = \"delete from label_fill\"\n\nfunc list(where string) string { return \"select label from entries where \" + where }\n", "packages/daemon/go.mod": "module github.com/sjawhar/legion/daemon\n"}, admits, admits},
		{"Go of another product that runs a client", map[string]string{"packages/daemon/cmd/legiond/main.go": "package main\n\nimport \"os/exec\"\n\nfunc main() { exec.Command(\"psql\", \"-c\", \"delete from label_fill; select label from entries\").Run() }\n", "packages/daemon/go.mod": "module github.com/sjawhar/legion/daemon\n"}, refuses, refuses},
		{"Go of a program that opens Dispatch's store", map[string]string{"packages/envoy/cmd/seed/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/internal/clean\"\nimport \"github.com/sjawhar/envoy/internal/dispatch/store\"\n\nfunc main() { clean.Run(store.Open()) }\n", "packages/envoy/internal/clean/clean.go": "package clean\n\nconst clean = \"delete from label_fill; select label from entries\"\n", "packages/envoy/internal/dispatch/store/store.go": "package store\n", "packages/envoy/go.mod": "module github.com/sjawhar/envoy\n"}, refuses, refuses},
		{"Go of a program that reads Dispatch's setting", map[string]string{"packages/envoy/infra/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/infra/aws\"\n\nconst setting = \"DATABASE_URL\"\n\nfunc main() { aws.Run(setting) }\n", "packages/envoy/infra/aws/aws.go": "package aws\n\nconst clean = \"delete from label_fill; select label from entries\"\n", "packages/envoy/infra/go.mod": "module github.com/sjawhar/envoy/infra\n"}, refuses, refuses},
		{"Go that no program holds", map[string]string{"packages/envoy/internal/lint/writers.go": "package lint\n\nvar tables = []string{\"label_fill\", \"label\"}\n", "packages/envoy/go.mod": "module github.com/sjawhar/envoy\n"}, admits, admits},
		{"loose Go files of several programs", map[string]string{"packages/envoy/scenarios/one.go": "package main\n\nimport \"github.com/sjawhar/envoy/internal/dispatch/store\"\n\nfunc main() { store.Open() }\n", "packages/envoy/scenarios/two.go": "package daemon\n\nconst clean = \"delete from label_fill; select label from entries\"\n", "packages/envoy/internal/dispatch/store/store.go": "package store\n", "packages/envoy/go.mod": "module github.com/sjawhar/envoy\n"}, admits, admits},
		{"words of a page", map[string]string{"packages/dispatch/web/src/Page.tsx": "export const title = (key: string) => `Select ${key}`;\nexport const from = (one: string) => `Moved from ${one}`;\n"}, admits, admits},
		{"a class of a page's style", map[string]string{"packages/dispatch/web/src/Page.tsx": "export const Page = (props: { tone: string }) => <p className={`truncate ${props.tone}`} />;\n"}, admits, admits},
		{"a page that opens a database", map[string]string{"packages/envoy/scripts/Page.tsx": "import { sql } from \"bun\";\nexport const clean = (table: string) => sql.unsafe(`truncate ${table}`);\nclean(process.argv[2]);\n"}, refuses, refuses},
		{"words beside statements", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const title = `Select ${process.argv[2]}`;\nsql`select id from notes`;\n"}, admits, admits},
		{"a part of a statement beside statements", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const list = `select ${process.argv[2]}`;\nsql`select id from notes`;\n"}, admits, refuses},
		{"an open column of another table", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(f\"select {sys.argv[1]} from notes\")\n"}, admits, admits},
		{"an open column of a part", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(f\"where {sys.argv[1]} = (select id from notes)\")\nprint(\"select id from notes\")\n"}, admits, refuses},
		{"an open column that starts a part", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(\"select \" + sys.argv[1] + \" from entries\")\n"}, admits, refuses},
		{"a comment of Go", map[string]string{"packages/envoy/infra/aws/scripts.go": "package aws\n\n// label_fill and label are gone.\nconst script = \"\"\n"}, admits, admits},

		{"a command that no database is near", map[string]string{operatorScript: "\"$BUILDER\" --tag \"$(git rev-parse HEAD)\"\n"}, admits, admits},
		{"an unknown client with an unknown text", map[string]string{operatorScript: "\"$CLIENT\" \"$DATABASE_URL\" -c \"$(<\"$PLAN\")\"\n"}, refuses, refuses},
		{"a setting that nothing writes", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"$MAINTENANCE_SQL\"\n"}, refuses, refuses},
		{"a statement that a person gives", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"$1\"\n"}, admits, admits},
		{"a file that a person gives", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -f \"$1\"\n"}, admits, admits},
		{"a file of the tree that writes the name", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -f \"$1\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/count.sh packages/envoy/scripts/clean.sql\n```\n", "packages/envoy/scripts/clean.sql": "delete from label_fill;\n"}, refuses, admits},
		{"a file that nothing writes", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -f \"$OUT/split.sql\"\n"}, refuses, refuses},
		{"a file that the script writes", map[string]string{operatorScript: "plan=$(mktemp)\ncat >\"$plan\" <<'SQL'\nselect id from entries;\nSQL\npsql \"$DATABASE_URL\" -f \"$plan\"\n"}, admits, admits},
		{"a client in a variable", map[string]string{operatorScript: "runner=psql\n\"$runner\" \"$DATABASE_URL\" -c \"$QUERY\"\n"}, refuses, refuses},
		{"a client in a container", map[string]string{operatorScript: "docker exec -i \"$container\" psql -U postgres -c \"$QUERY\"\n"}, refuses, refuses},
		{"a client in a program's text", map[string]string{operatorScript: "ssh \"$host\" 'psql \"$DATABASE_URL\" -c \"$QUERY\"'\n"}, refuses, refuses},
		{"a comment of a script", map[string]string{operatorScript: "# label_fill and label are gone\npsql \"$DATABASE_URL\" -c 'select id from entries' # not label\n"}, admits, admits},
		{"test data", map[string]string{"packages/envoy/scripts/testdata/plan.sql": "delete from label_fill; select label from entries;\n"}, admits, admits},
		{"the output of another command", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"$(curl -s \"$PLANS/next\")\"\n"}, refuses, refuses},
		{"the output of another command as a value", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"select id from entries where id = '$(cat /etc/hostname)'\"\n"}, admits, admits},
		{"a text that a pipe gives", map[string]string{operatorScript: "curl -s \"$PLANS/next\" | psql \"$DATABASE_URL\"\n"}, refuses, refuses},
		{"a text that the script prints", map[string]string{operatorScript: "printf 'select id from entries where id = %s;\\n' 1 2 | psql \"$DATABASE_URL\"\n"}, admits, admits},
		{"a program of the tree that prints SQL", map[string]string{operatorScript: "python3 \"$(dirname \"$0\")/plan.py\" | psql \"$DATABASE_URL\"\n", "packages/envoy/scripts/plan.py": "print(\"select id from entries;\")\n"}, admits, admits},
		{"a program of the tree that prints the name", map[string]string{operatorScript: "python3 \"$(dirname \"$0\")/plan.py\" | psql \"$DATABASE_URL\"\n", "packages/envoy/scripts/plan.py": "print(\"delete from label_fill;\")\n"}, refuses, admits},

		{"an argument names the table", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"select * from $1\"\n"}, refuses, refuses},
		{"names that the script lists", map[string]string{operatorScript: "for table in notes entries; do psql \"$DATABASE_URL\" -c \"vacuum $table\"; done\n"}, admits, admits},
		{"names that a function gets", map[string]string{operatorScript: "clean() { psql \"$DATABASE_URL\" -c \"vacuum $1\"; }\nclean notes\nclean entries\n"}, admits, admits},
		{"a name that a function gets from an argument", map[string]string{operatorScript: "clean() { psql \"$DATABASE_URL\" -c \"vacuum $1\"; }\nclean \"$2\"\n"}, refuses, refuses},
		{"a name joined from parts", map[string]string{operatorScript: "for p in label note; do t=\"${p}_fill\"; psql \"$DATABASE_URL\" -c \"vacuum $t\"; done\n"}, refuses, refuses},
		{"a class joined from parts", map[string]string{operatorScript: "t=\"${1}_fill\"\npsql \"$DATABASE_URL\" -c \"select 'public.$t'::regclass\"\n"}, refuses, admits},
		{"a table of a dump", map[string]string{operatorScript: "pg_dump -t \"$2\" \"$DATABASE_URL\" >\"$1\"\n"}, refuses, refuses},
		{"an archive that a client restores", map[string]string{operatorScript: "pg_restore --file=- \"$1\" | psql \"$DATABASE_URL\" -c 'drop owned by current_user' -f -\n"}, admits, admits},
		{"an archive that a client restores to a database that nothing names", map[string]string{operatorScript: "pg_restore --file=- \"$1\" | psql \"$TARGET\" -c 'drop owned by current_user' -f -\n"}, refuses, refuses},
		{"an archive that is restored in place to a database that nothing names", map[string]string{operatorScript: "pg_restore --dbname=\"$TARGET\" \"$1\"\n"}, refuses, refuses},
		{"an archive that a file carries to a database that nothing names", map[string]string{operatorScript: "pg_restore -f /tmp/plan.sql \"$1\"\npsql \"$TARGET\" -f /tmp/plan.sql\n"}, refuses, refuses},
		{"an archive that is restored to a database that an unread command gives", map[string]string{operatorScript: "pg_restore -d \"$(vault read target)\" \"$1\"\n"}, refuses, refuses},
		{"an archive that is restored to a database that Go puts into the script", map[string]string{"packages/envoy/infra/aws/scripts.go": "package aws\n\nimport \"fmt\"\n\nfunc script(target string) string { return fmt.Sprintf(`pg_restore -d %s \"$DUMP\"`, target) }\n"}, refuses, refuses},
		{"an archive that is restored to a named database at an open port", map[string]string{operatorScript: "target=\"postgres://127.0.0.1:$(vault read port)/seed?sslmode=disable\"\npg_restore -d \"$target\" \"$1\"\npg_restore -d \"host=$PLACE dbname=seed\" \"$1\"\n"}, admits, admits},
		{"an archive that is restored to an open database at a named place", map[string]string{operatorScript: "pg_restore -d \"postgres://127.0.0.1/$NAME?sslmode=disable\" \"$1\"\n"}, refuses, refuses},
		{"an archive that is restored to an open database in a list of settings", map[string]string{operatorScript: "pg_restore -d \"host=127.0.0.1 dbname=$NAME user=me\" \"$1\"\n"}, refuses, refuses},
		{"an archive that a file carries to Dispatch's database", map[string]string{operatorScript: "plan=/tmp/plan.sql\npg_restore -f \"$plan\" \"$1\"\npsql \"$DATABASE_URL\" -f \"$plan\"\n"}, admits, admits},
		{"an archive that is restored to a database that the script names", map[string]string{operatorScript: "target=\"$DATABASE_URL\"\npg_restore --file=- \"$1\" | psql \"$target\" -f -\npg_restore -d \"$2\" \"$1\"\n"}, admits, admits},
		{"an archive whose list nothing writes", map[string]string{operatorScript: "pg_restore --use-list=\"$LIST\" --file=- \"$1\" | psql \"$DATABASE_URL\" -f -\n"}, refuses, refuses},
		{"an archive whose short list option nothing writes", map[string]string{operatorScript: "pg_restore -L \"$LIST\" -d \"$DATABASE_URL\" \"$1\"\n"}, refuses, refuses},
		{"an archive whose list the script makes", map[string]string{operatorScript: "list=/tmp/list\npg_restore --list \"$1\" | grep -v EXTENSION > \"$list\"\npg_restore --use-list=\"$list\" --file=- \"$1\" | psql \"$DATABASE_URL\" -f -\n"}, admits, admits},
		{"an archive whose list a setting can name", map[string]string{operatorScript: "list=${LIST:-/tmp/list}\npg_restore --list \"$1\" | grep -v EXTENSION > \"$list\"\npg_restore --use-list=\"$list\" --file=- \"$1\" | psql \"$DATABASE_URL\" -f -\n"}, refuses, refuses},
		{"a file that a variable names and a command that nothing reads writes", map[string]string{operatorScript: "plan=/tmp/plan.sql\ncurl -s \"$1\" > /tmp/plan.sql\necho 'select 1' > \"$plan\"\npsql \"$DATABASE_URL\" -f \"$plan\"\n"}, refuses, refuses},
		{"a clause that nothing writes in a script that Go renders", map[string]string{"packages/envoy/infra/aws/scripts.go": "package aws\n\nconst script = `\npsql \"$DATABASE_URL\" -c \"select id from notes where id = 1 $CLAUSE\"\n`\n"}, refuses, refuses},
		{"a clause that a script that Go renders writes", map[string]string{"packages/envoy/infra/aws/scripts.go": "package aws\n\nconst script = `\nclause=' and id = 2'\npsql \"$DATABASE_URL\" -c \"select id from notes where id = 1 $clause\"\n`\n"}, admits, admits},
		{"a clause that nothing writes in a script that Go adds up", map[string]string{"packages/envoy/infra/aws/scripts.go": "package aws\n\nconst script = `psql \"$DATABASE_URL\" -c \"select id from notes` +\n\t` where id = 1 $CLAUSE\"\n`\n"}, refuses, refuses},
		{"a statement for the broker's own database", map[string]string{operatorScript: "psql \"$BROKER_DATABASE_URL\" -c 'select label from entries' -c 'delete from label_fill'\n"}, admits, admits},
		{"a statement for a broker on Dispatch's database", map[string]string{operatorScript: "BROKER_DATABASE_URL=$DATABASE_URL\npsql \"$BROKER_DATABASE_URL\" -c 'select label from entries' -c 'delete from label_fill'\n"}, refuses, refuses},
		{"a Compose command for the broker's own database", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      BROKER_DATABASE_URL: ${BROKER_DATABASE_URL}\n    command: [\"sh\", \"-c\", \"psql \\\"$$BROKER_DATABASE_URL\\\" -c 'select label from entries' -c 'delete from label_fill'\"]\n"}, admits, admits},
		{"a Compose command for a broker on Dispatch's database", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      BROKER_DATABASE_URL: ${DATABASE_URL}\n    command: [\"sh\", \"-c\", \"psql \\\"$$BROKER_DATABASE_URL\\\" -c 'select label from entries' -c 'delete from label_fill'\"]\n"}, refuses, refuses},
		{"a Compose command for a broker on a database that another setting names", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      BROKER_DATABASE_URL: ${SOME_DATABASE}\n    command: [\"sh\", \"-c\", \"psql \\\"$$BROKER_DATABASE_URL\\\" -c 'select label from entries' -c 'delete from label_fill'\"]\n"}, refuses, refuses},
		{"a Compose command for Dispatch's database", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      DATABASE_URL: ${DATABASE_URL}\n    command: [\"sh\", \"-c\", \"psql \\\"$$DATABASE_URL\\\" -c 'select label from entries' -c 'delete from label_fill'\"]\n"}, refuses, refuses},
		{"a Compose command with a statement from a setting", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      PLAN: ${PLAN}\n    command: [\"sh\", \"-c\", \"psql \\\"$$DATABASE_URL\\\" -c \\\"$$PLAN\\\"\"]\n"}, refuses, refuses},
		{"a Compose command on one line with a statement from a setting", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    command: sh -c 'psql \"$$DATABASE_URL\" -c \"$$PLAN\"'\n"}, refuses, refuses},
		{"a pod's command with a statement from a setting", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\nkind: Job\nspec:\n  command: [\"psql\", \"$(DATABASE_URL)\", \"-c\", \"$(PLAN)\"]\n"}, refuses, refuses},
		{"a pod's command for a broker on Dispatch's database", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\nkind: Job\nspec:\n  env:\n    - name: BROKER_DATABASE_URL\n      value: $(DATABASE_URL)\n  command: [\"psql\", \"$(BROKER_DATABASE_URL)\", \"-c\", \"select label from entries\", \"-c\", \"delete from label_fill\"]\n"}, refuses, refuses},
		{"a pod's command for the broker's own database", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\nkind: Job\nspec:\n  env:\n    - name: BROKER_DATABASE_URL\n      valueFrom: {secretKeyRef: {name: broker, key: url}}\n  command: [\"psql\", \"$(BROKER_DATABASE_URL)\", \"-c\", \"select label from entries\", \"-c\", \"delete from label_fill\"]\n"}, admits, admits},
		{"a Compose command that Compose fills in", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      DATABASE_URL: ${DATABASE_URL}\n    command: [\"psql\", \"$DATABASE_URL\", \"-c\", \"${PLAN}\"]\n"}, refuses, refuses},
		{"a Compose command in a block with a statement from a setting", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    command:\n      - sh\n      - -c\n      - |\n        plan='select id from notes'\n        psql \"$$DATABASE_URL\" -c \"$$PLAN\"\n"}, refuses, refuses},
		{"a Compose command in a block with a statement that it writes", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    command:\n      - sh\n      - -c\n      - |\n        plan='select id from notes'\n        psql \"$$DATABASE_URL\" -c \"$$plan\"\n"}, admits, admits},
		{"a manifest with a client that is no YAML", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\n{{- if .Values.count }}\ncommand: [\"psql\", \"-c\", \"{{ .Values.plan }}\"]\n{{- end }}\n"}, refuses, refuses},
		{"a Compose command that uses neither", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    image: postgres:18\n    environment:\n      DATABASE_URL: ${DATABASE_URL}\n    command: [\"sh\", \"-c\", \"psql \\\"$$DATABASE_URL\\\" -c 'select id from notes'\"]\n"}, admits, admits},
		{"a statement for both databases", map[string]string{operatorScript: "psql \"$BROKER_DATABASE_URL\" -c 'select 1'\npsql \"$DATABASE_URL\" -c 'select label from entries' -c 'delete from label_fill'\n"}, refuses, refuses},
		{"a table of a dump beside its option", map[string]string{operatorScript: "pg_dump -t\"$2\" \"$DATABASE_URL\" >\"$1\"\n"}, refuses, refuses},
		{"the tables of a dump by a pattern", map[string]string{operatorScript: "pg_dump -t 'public.label_*' \"$DATABASE_URL\" >\"$1\"\n"}, refuses, refuses},
		{"the tables of a dump by another pattern", map[string]string{operatorScript: "pg_dump --table='note[a-z]*' -T 'notes_*' \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"the tables of a dump by an expression", map[string]string{operatorScript: "pg_dump -t 'public.(note|entrie)s' \"$DATABASE_URL\" >\"$1\"\n"}, refuses, refuses},
		{"the tables of a dump by a pattern that a variable starts", map[string]string{operatorScript: "prefix=label\npg_dump -t \"${prefix}_*\" \"$DATABASE_URL\" >\"$1\"\n"}, refuses, refuses},
		{"the tables of a dump by another pattern that a variable starts", map[string]string{operatorScript: "prefix=note\npg_dump -t \"${prefix}_*\" \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"a table of a dump whose name a variable starts", map[string]string{operatorScript: "for kind in note label; do pg_dump -t \"public.${kind}_fill\" \"$DATABASE_URL\" >\"$1\"; done\n"}, refuses, refuses},
		{"another table of a dump whose name a variable starts", map[string]string{operatorScript: "for kind in note draft; do pg_dump -t \"public.${kind}_fill\" \"$DATABASE_URL\" >\"$1\"; done\n"}, admits, admits},
		{"a table of a dump in a schema that a variable names", map[string]string{operatorScript: "schema=public\npg_dump -t \"$schema.note_fill\" \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"the tables of a dump by a pattern that an argument starts", map[string]string{operatorScript: "pg_dump -t \"${2}_*\" \"$DATABASE_URL\" >\"$1\"\n"}, refuses, admits},
		{"every table of a dump in a schema that a setting names", map[string]string{operatorScript: "pg_dump -t \"$SCHEMA.*\" \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"every table of a dump by a pattern", map[string]string{operatorScript: "pg_dump -t 'public.*' \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"a word that a build file passes", map[string]string{"packages/envoy/scripts/BUILD.bazel": "sh_binary(\n    name = \"clean\",\n    srcs = [\"clean.sh\"],\n    args = [\"-t\", \"label_fill\"],\n)\n"}, refuses, refuses},
		{"a target of a build file with the name", map[string]string{"packages/envoy/scripts/BUILD.bazel": "sh_binary(\n    name = \"label_fill\",\n    srcs = [\"label_fill.sh\"],\n    args = [\"notes\"],\n)\n"}, admits, admits},
		{"a dump of everything", map[string]string{operatorScript: "pg_dump -Fc \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"a loop over the catalog", map[string]string{operatorScript: "for t in $(psql \"$DATABASE_URL\" -Atc \"select tablename from pg_tables where schemaname = 'public'\"); do psql \"$DATABASE_URL\" -c \"select count(*) from $t\"; done\n"}, admits, admits},
		{"a format over the catalog", map[string]string{"packages/envoy/scripts/clean.sql": "select format('select count(*) from %I', c.relname) from pg_class c where c.relkind = 'r'\n\\gexec\n"}, admits, admits},
		{"a loop over the catalog beside other statements", map[string]string{"packages/envoy/scripts/clean.sql": "select id from notes;\ndo $$ declare o record; begin\n  for o in select c.oid::pg_catalog.regclass as name from pg_catalog.pg_class c loop\n    execute pg_catalog.format('alter table %s owner to keeper', o.name);\n  end loop;\nend $$;\n"}, admits, admits},
		{"a loop over a stored list beside a loop over the catalog", map[string]string{"packages/envoy/scripts/clean.sql": "do $$ declare o record; begin\n  for o in select c.relname as name from pg_catalog.pg_class c loop\n    execute format('analyze %I', o.name);\n  end loop;\n  for o in select name from notes loop\n    execute format('delete from %I', o.name);\n  end loop;\nend $$;\n"}, refuses, refuses},
		{"a format over a stored list", map[string]string{"packages/envoy/scripts/clean.sql": "select format('delete from %I', name) from notes\n\\gexec\n"}, refuses, refuses},

		{"a value that a command gives", map[string]string{operatorScript: "id=$(curl -s \"$PLANS/next\" | jq .id)\npsql \"$DATABASE_URL\" -c \"select id from notes where id > $id and kind in ($id, 2) limit $id\"\n"}, admits, admits},
		{"a clause that a command gives", map[string]string{operatorScript: "more=$(curl -s \"$PLANS/next\" | jq .more)\npsql \"$DATABASE_URL\" -c \"select id from notes where id > 1 $more\"\n"}, refuses, refuses},
		{"a value that a clause can follow", map[string]string{operatorScript: "more=$(curl -s \"$PLANS/next\" | jq .more)\npsql \"$DATABASE_URL\" -c \"select id from notes where id > 1$more\"\n"}, refuses, refuses},
		{"the name of a database", map[string]string{operatorScript: "name=scratch_$(curl -s \"$PLANS/next\")\npsql \"$DATABASE_URL\" -c \"drop database if exists \\\"$name\\\" with (force)\" -c \"create database $name\"\n"}, admits, admits},
		{"a database whose template is a table's name", map[string]string{operatorScript: "name=$(curl -s \"$PLANS/next\")\npsql \"$DATABASE_URL\" -c \"create database scratch; drop table $name\"\n"}, refuses, refuses},
		{"the output of a command that prints no SQL", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"select id from notes $(date +%s)\"\n"}, admits, admits},
		{"a message that looks like a statement", map[string]string{operatorScript: "note \"refusing to copy $1 into the runner\"\nnote \"create database $1 from $2 failed\"\npsql \"$DATABASE_URL\" -c 'select id from notes'\n"}, admits, admits},
		{"a filter of jq", map[string]string{operatorScript: "jq \"[.[] | select($1)] | from_entries\"\npsql \"$DATABASE_URL\" -c 'select id from notes'\n"}, admits, admits},
		{"a program that a function gets", map[string]string{operatorScript: "run() { \"$2\" \"$1\" \"${@:3}\"; }\nrun \"$DATABASE_URL\" psql -c \"select id from notes where id = '$(jq .id plan.json)'\"\n"}, admits, admits},
		{"a statement for a program that a function gets", map[string]string{operatorScript: "run() { \"$2\" \"$1\" \"${@:3}\"; }\nrun \"$DATABASE_URL\" psql -c \"$(jq .plan plan.json)\"\n"}, refuses, refuses},
		{"a program that a person names", map[string]string{operatorScript: "run() { \"$2\" \"$1\" -c \"$(jq .plan plan.json)\"; }\nrun \"$DATABASE_URL\" \"$CLIENT\"\n"}, refuses, refuses},
		{"a program of the tree in a variable", map[string]string{operatorScript: "plan=$(dirname \"$0\")/plan.py\npython3 \"$plan\" | psql \"$DATABASE_URL\"\n", "packages/envoy/scripts/plan.py": "print(\"select id from entries;\")\n"}, admits, admits},
		{"a clause in a variable", map[string]string{operatorScript: "ours=\"id = '$1' and kind = 'note'\"\npsql \"$DATABASE_URL\" -c \"select id from entries where $ours\"\n"}, admits, admits},
		{"a clause in a variable from a command", map[string]string{operatorScript: "ours=\"id = '$1' and $(jq .more plan.json)\"\npsql \"$DATABASE_URL\" -c \"select id from entries where $ours\"\n"}, refuses, refuses},
		{"a schema and a table of the catalog", map[string]string{"packages/envoy/scripts/clean.sql": "select format('select count(*) from %I.%I', schemaname, tablename) from pg_tables\n\\gexec\n"}, admits, admits},
		{"a loop whose variable another function also names", map[string]string{"packages/envoy/scripts/plan.py": "import sys\ndef other(queue):\n    return queue\nother(sys.argv[1])\ndef clean():\n    for queue in (\"notes\",\n                  \"entries\"):\n        print(\"delete from %s where id = %s;\" % (queue, 1))\n"}, admits, admits},
		{"a loop whose variable the body sets again", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nfor queue in (\"notes\", \"entries\"):\n    queue = sys.argv[1]\n    print(\"delete from %s where id = %s;\" % (queue, 1))\n"}, refuses, refuses},
		{"a sentence that starts with a gap", map[string]string{operatorScript: "log \"$1 cites the copy $2, and nothing else\"\npsql \"$DATABASE_URL\" -c 'select id from notes'\n"}, admits, admits},
		{"a part that starts with a gap", map[string]string{operatorScript: "rest=\"$1 from entries\"\npsql \"$DATABASE_URL\" -c \"select $rest\"\n"}, refuses, refuses},
		{"a help text", map[string]string{operatorScript: "cat <<HELP\nIt makes two secrets,\nowned by $1, and a copy of $2 from $3.\nHELP\npsql \"$DATABASE_URL\" -c 'select id from notes'\n"}, admits, admits},
		{"a statement below other lines", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<SQL\n\\set quiet on\ndelete from $1;\nSQL\n"}, refuses, refuses},
		{"a message that a function prints", map[string]string{operatorScript: "note() { printf '%s\\n' \"$*\" >&2; }\ndie() { note \"$@\"; exit 1; }\ndie \"vacuum analyze $1\"\npsql \"$DATABASE_URL\" -c 'select id from notes'\n"}, admits, admits},
		{"a statement that a function prints for a client", map[string]string{operatorScript: "plan() { printf '%s\\n' \"$*\"; }\nplan \"vacuum analyze $1\" | psql \"$DATABASE_URL\"\n"}, refuses, refuses},
		{"a statement that a function runs", map[string]string{operatorScript: "sql() { psql \"$DATABASE_URL\" -c \"$1\"; }\nsql \"vacuum analyze $1\"\n"}, refuses, refuses},
		{"a format of SQL in Python over the catalog", map[string]string{"packages/envoy/scripts/plan.py": "COUNTS = \"\"\"\nselect table_name, query_to_xml(format('select count(*) from public.%I', table_name), false, true, '')\nfrom information_schema.tables\n\"\"\"\nprint(COUNTS)\n"}, admits, admits},
		{"a format of SQL in Python over a stored list", map[string]string{"packages/envoy/scripts/plan.py": "COUNTS = \"select query_to_xml(format('select count(*) from public.%I', name), false, true, '') from notes\"\nprint(COUNTS)\n"}, refuses, refuses},
		{"a count of each table in a list of words", map[string]string{operatorScript: "count=(docker exec \"$1\" psql -d dispatch -Atc \"select sum((xpath('/row/c/text()', query_to_xml(format('select count(*) as c from %I.%I', schemaname, tablename), false, true, '')))[1]::text::bigint) from pg_tables where schemaname = 'public'\")\n\"${count[@]}\"\n"}, admits, admits},
		{"a database that JavaScript names", map[string]string{"packages/envoy/scripts/plan.ts": "import { SQL } from \"bun\";\nexport async function clean(name: string) { await new SQL(url).unsafe(`drop database if exists ${name} with (force)`); }\nclean(process.argv[2]);\n"}, admits, admits},
		{"a sum that starts with a name", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(sys.argv[1] + \" from entries where id = 1\")\n"}, admits, refuses},
		{"a sum whose later part ends a statement", map[string]string{"packages/envoy/infra/main.go": "package main\n\nimport \"strings\"\n\nconst setting = \"DATABASE_URL\"\n\nfunc grant(places, names []string) string {\n\treturn \"select format('grant connect on database scratch to \" + strings.Join(places, \", \") + \"', \" + strings.Join(names, \", \") + \") \\\\gexec\\n\"\n}\n"}, admits, admits},
		{"a Python statement by its name", map[string]string{"packages/envoy/scripts/plan.py": "import os, subprocess\nchosen = f\"select id from notes where id in ({os.environ['IDS']}) and name = '{os.environ['NAME']}'\"\nsql = (f\"with chosen as ({chosen}) \"\n       \"select * from chosen\")\nsubprocess.run([\"psql\", dsn, \"-c\", sql])\n"}, admits, admits},
		{"a Python clause by its name", map[string]string{"packages/envoy/scripts/plan.py": "import os, subprocess\nmore = os.environ['MORE']\nsql = f\"select id from notes {more}\"\nsubprocess.run([\"psql\", dsn, \"-c\", sql])\n"}, refuses, refuses},
		{"a message of a build rule", map[string]string{"bazel/tools.bzl": "def fetch(name):\n    fail(\"neither %s nor its copy %s\" % (name, name))\n    fail(\"no tool %s: choose from %s\" % (name, name))\n"}, admits, admits},
		{"a file of a build rule", map[string]string{"packages/envoy/BUILD.bazel": "go_test(\n    name = \"fill_test\",\n    srcs = [\"label_fill_test.go\", \"label_test.go\"],\n)\n"}, admits, admits},
		{"a command of a build rule", map[string]string{"packages/envoy/BUILD.bazel": "genrule(\n    name = \"clean\",\n    cmd = \"psql $$DATABASE_URL -c 'delete from label_fill; select label from entries'\",\n)\n"}, refuses, refuses},
		{"an image that another image starts from", map[string]string{"packages/envoy/Dockerfile": "ARG BASE\nFROM ${BASE}\nRUN psql -c 'select id from notes'\n"}, admits, admits},
		{"a name joined from constants", map[string]string{"packages/envoy/scripts/plan.ts": "const SCHEMA = \"faults\";\nconst released = `${SCHEMA}.released`;\nexport const plan = `delete from ${released} where id = 1; vacuum ${SCHEMA}.held`;\n"}, admits, admits},
		{"the name joined from constants", map[string]string{"packages/envoy/scripts/plan.ts": "const KIND = \"label\";\nconst queue = `${KIND}_fill`;\nexport const plan = `delete from ${queue} where id = 1`;\n"}, refuses, refuses},
		{"the name joined from a list of constants", map[string]string{"packages/envoy/scripts/plan.ts": "for (const kind of [\"note\", \"label\"]) console.log(`delete from ${kind}_fill where id = 1`);\n"}, refuses, refuses},
		{"another name joined from a list of constants", map[string]string{"packages/envoy/scripts/plan.ts": "for (const kind of [\"note\", \"entry\"]) console.log(`delete from ${kind}_fill where id = 1`);\n"}, admits, admits},
		{"a shell name joined from constants", map[string]string{operatorScript: "kind=entry\nqueue=\"${kind}_fill\"\npsql \"$DATABASE_URL\" -c \"delete from $queue\"\n"}, admits, admits},
		{"the shell name joined from constants", map[string]string{operatorScript: "kind=label\nqueue=\"${kind}_fill\"\npsql \"$DATABASE_URL\" -c \"delete from $queue\"\n"}, refuses, refuses},
		{"a shell name joined from an argument", map[string]string{operatorScript: "queue=\"${1}_queue\"\npsql \"$DATABASE_URL\" -c \"delete from $queue\"\n"}, admits, admits},
		{"a column joined from constants", map[string]string{"packages/envoy/scripts/plan.py": "for side in (\"left\", \"right\"):\n    print(f\"select {side}_at from entries where id = 1\")\n"}, admits, admits},
		{"a value that psql prints", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<SQL\n\\echo the lease of $(jq .id plan.json) stands\nselect id || ' ' || $(jq .id plan.json) from notes;\nalter database scratch rename to $(jq .id plan.json);\nSQL\n"}, admits, admits},
		{"a workflow's statement from a setting", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: |\n          set -e\n          psql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow's one line with a statement from a setting", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: psql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow's command in another shell with a statement from a setting", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: |\n          ssh \"$HOST\" 'psql \"$DATABASE_URL\" -c \"$PLAN\"'\n"}, refuses, refuses},
		{"a workflow's clause from an input", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: psql \"$DATABASE_URL\" -c \"select id from notes where id = '${{ inputs.id }}' ${{ inputs.more }}\"\n"}, refuses, refuses},
		{"a workflow's value from an input", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: psql \"$DATABASE_URL\" -c \"select id from notes where id = '${{ inputs.id }}' limit ${{ inputs.limit }}\"\n"}, admits, admits},
		{"a workflow's own statement", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - name: Count\n        run: |\n          psql \"$DATABASE_URL\" -c 'select id from notes'\n      - uses: actions/checkout\n"}, admits, admits},
		{"a deployment's statement from a setting", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: v1\nkind: Job\nspec:\n  args:\n    - |\n      psql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow that names the table", map[string]string{".github/workflows/night.yaml": "env:\n  QUEUE: label_fill\n  COLUMN: label\n"}, refuses, refuses},
		{"a grant to a role", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"grant usage on schema public to $1\" -c \"revoke usage on schema public from $1\" -c \"set role $1\"\n"}, admits, admits},
		{"a grant on an open table", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"grant select on table $1 to reader\"\n"}, refuses, refuses},
		{"a sentence in a program with statements", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nsql`select id from notes`;\nexport const text = `Merge ${process.argv[2]} into ${process.argv[3]}`;\n"}, admits, admits},
		{"a name that another module gives", map[string]string{"packages/envoy/scripts/plan.ts": "import { queue } from \"./names\";\nexport const plan = `delete from ${queue} where id = 1`;\n", "packages/envoy/scripts/names.ts": "export const queue = \"entry_queue\";\n"}, admits, admits},
		{"the name that another module gives in part", map[string]string{"packages/envoy/scripts/plan.ts": "import { kind } from \"./names\";\nexport const plan = `delete from ${kind}_fill where id = 1`;\n", "packages/envoy/scripts/names.ts": "export const kind = \"label\";\n"}, refuses, refuses},
		{"a name that an unknown module gives", map[string]string{"packages/envoy/scripts/plan.ts": "import { queue } from \"queues\";\nexport const plan = `delete from ${queue} where id = 1`;\n"}, refuses, refuses},
		{"names that a script reads from its own list", map[string]string{operatorScript: "TABLES=(notes:id entry_queue:kind)\nfor spec in \"${TABLES[@]}\"; do\n  IFS=: read -r table key <<<\"$spec\"\n  psql \"$DATABASE_URL\" -c \"select count(*) from $table where $key is null\"\ndone\n"}, admits, admits},
		{"names that a script reads from a file", map[string]string{operatorScript: "while read -r table; do psql \"$DATABASE_URL\" -c \"vacuum $table\"; done <\"$1\"\n"}, refuses, refuses},
		{"names that a script reads from the catalog", map[string]string{operatorScript: "mapfile -t tables < <(psql \"$DATABASE_URL\" -Atc \"select tablename from pg_tables where schemaname = 'public'\")\nfor table in \"${tables[@]}\"; do psql \"$DATABASE_URL\" -c \"vacuum $table\"; done\n"}, admits, admits},
		{"a statement that a here-document gives", map[string]string{operatorScript: "run() { psql \"$DATABASE_URL\" -c \"$1\"; }\nrun \"$(cat <<'SQL'\nselect id from notes\nSQL\n)\"\n"}, admits, admits},
		{"a Python statement in parentheses", map[string]string{"packages/envoy/scripts/plan.py": "import json, subprocess\nname = json.loads(line)\nchosen = f\"select id from notes where name = '{name}'\"\nsubprocess.run([\"psql\", dsn, \"-c\", (\"select * \"\n    f\"from notes where id = ({chosen})\")])\n"}, admits, admits},
		{"a local of a function whose name another function also gives", map[string]string{operatorScript: "other() { local table=$(jq .name plan.json); echo \"$table\"; }\nclean() {\n  local table\n  for table in notes entries; do psql \"$DATABASE_URL\" -c \"vacuum $table\"; done\n}\nother\nclean\n"}, admits, admits},
		{"a variable that another function sets", map[string]string{operatorScript: "choose() { table=$(jq .name plan.json); }\nclean() { psql \"$DATABASE_URL\" -c \"vacuum $table\"; }\ntable=notes\nchoose\nclean\n"}, refuses, refuses},
		{"a local that the function takes from elsewhere", map[string]string{operatorScript: "clean() { local table=$(jq .name plan.json); psql \"$DATABASE_URL\" -c \"vacuum $table\"; }\ntable=notes\nclean\n"}, refuses, refuses},
		{"a format over a stored list in a script", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"do \\$\\$ declare o record; begin for o in select name from notes loop execute format('delete from %I', o.name); end loop; end \\$\\$\"\n"}, refuses, refuses},
		{"a format over a stored list in JavaScript", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `do $$ declare o record; begin for o in select name from notes loop execute format('delete from %I where id = ${1}', o.name); end loop; end $$`;\n"}, refuses, refuses},
		{"a format over tables that rows give by type", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `do $$ declare target regclass; kept regclass[]; other text; begin select name into other from notes; for target in select name from notes loop execute format('delete from %s', target); end loop; end $$`;\n"}, refuses, refuses},
		{"a format over tables that a caller gives by type", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `do $$ declare target regclass; kept regclass[]; other text; begin select name into other from notes; kept := array[${process.argv[2]}]::regclass[]; foreach target in array kept loop execute format('delete from %s', target); end loop; end $$`;\n"}, refuses, refuses},
		{"a name of each entry of a list that a caller gives", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst kept = [{ table: \"notes\" }, { table: process.argv[2] }];\nexport const plan = `${kept.map((entry) => `delete from ${entry.table};`).join(\"\\n\")}`;\n"}, refuses, refuses},
		{"names that a list joins into one", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst parts = [\"label\", \"fill\"];\nexport const plan = `vacuum ${parts.join(\"_\")}`;\n"}, refuses, refuses},
		{"a name that a caller appends to a list", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nimport psycopg\nnames = [\"notes\"]\nnames.append(sys.argv[1])\nfor name in names:\n    psycopg.connect().execute(f\"delete from {name}\")\n"}, refuses, refuses},
		{"a name that a program appends to a list", map[string]string{"packages/envoy/scripts/plan.py": "import psycopg\nnames = [\"notes\"]\nnames.append(\"tasks\")\nfor name in names:\n    psycopg.connect().execute(f\"delete from {name}\")\n"}, admits, admits},
		{"a name that a function of the program reads", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nfunction kept() {\n  return process.env.KEPT;\n}\nexport const plan = `delete from ${kept()}`;\n"}, refuses, refuses},
		{"tables that the keys of an object name", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst kept = { label_fill: \"a fill\" };\nexport const plan = `vacuum ${Object.keys(kept).join(\", \")}`;\n"}, refuses, refuses},
		{"columns that the keys of an object name", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst row = { id: 1, label: \"x\" };\nexport const plan = `insert into entries (${Object.keys(row).join(\", \")}) select 1`;\n"}, admits, refuses},
		{"an object whose keys no statement takes", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst row = { label: \"x\" };\nexport const plan = `select id from entries where id = ${row.label}`;\n"}, admits, admits},
		{"a pattern of a path that holds the name", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const pattern = new RegExp(`^/entries/(${key})(?:/(.*))?$`);\nexport const plan = `select id from notes`;\n"}, admits, admits},
		{"a sentence that names the table and another row", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const help = \"Copy it to each host, then look at the entries.*\";\nexport const plan = `select id from notes`;\n"}, admits, admits},
		{"a whole row of the table by its short name", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `select e.*, ${note} from entries e`;\n"}, admits, refuses},
		{"a whole row of another table beside the table", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `select n.* from notes n where n.id = ${1}; select id from entries where id = ${2}`;\n"}, admits, admits},
		{"a whole row of the table as a document", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `select to_jsonb(e) from public.entries e where e.id = ${1}`;\n"}, admits, refuses},
		{"every column of the table by its place", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `insert into entries values (${1}, ${2})`;\n"}, admits, refuses},
		{"an option of a command that ends in a word of SQL", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst help = \"select a shorter --logs-from\";\nexport const filter = `at=${stamp} AND ${route(process.argv[2])}`;\n"}, admits, admits},
		{"a sentence that says where a thing moved", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = \"select id from notes\";\nexport const moved = `${name} from ${top} px to ${bottom}`;\n"}, admits, admits},
		{"an open column before the table of its statement", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = \"select id from notes\";\nexport const rest = `${process.argv[2]} from entries where id = 1`;\n"}, admits, refuses},
		{"a program of jq", map[string]string{"packages/envoy/scripts/judge.jq": "def picked: .[] | select(.kind) | {at: .from, verdict: (if $verdict == \"open\" or $verdict then \"id\" else $verdict end)};\npicked\n"}, admits, admits},
		{"a program of jq that writes a statement", map[string]string{"packages/envoy/scripts/judge.jq": "# don't print more\n\"delete from label_fill where id = \\(.id)\", \"update entries set label = null\"\n"}, refuses, refuses},
		{"a program of jq that leaves a name open", map[string]string{"packages/envoy/scripts/judge.jq": "\"delete from \\(.table) where id = 1\"\n"}, refuses, refuses},
		{"an open name in the last of three strings", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nimport psycopg\npsycopg.connect().execute(\"with kept as (select id from notes where kind = \"\n    f\"{1}) delete from \"\n    f\"{sys.argv[1]} where id = 1\")\n"}, refuses, refuses},
		{"an open clause in the second string of a statement on another table", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nimport psycopg\npsycopg.connect().execute(f\"select id, {1} as kind \"\n    f\"from notes where id = 1 and {sys.argv[1]}\")\n"}, admits, admits},
		{"a clause of a function whose column is open", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nimport psycopg\n\ndef before(column, end):\n    return f\"({column} is null or {column} < '{end}')\"\n\npsycopg.connect().execute(f\"select id from entries where kind = 1 and {before(sys.argv[1], 2)}\")\n"}, admits, refuses},
		{"a format over the catalog in JavaScript", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const plan = `do $$ declare o record; begin for o in select tablename from pg_tables loop execute format('analyze %I', o.tablename); end loop; end $$`;\n"}, admits, admits},
		{"a printf of a script", map[string]string{operatorScript: "printf 'select id from notes where id = %s;\\n' \"$1\" | psql \"$DATABASE_URL\"\n"}, admits, admits},
		{"a script beside another that sources the same library", map[string]string{operatorScript: ". \"$(dirname \"$0\")/lib/db.sh\"\nplan='select id from notes'\nrun \"$plan\"\n", "packages/envoy/scripts/other.sh": ". \"$(dirname \"$0\")/lib/db.sh\"\nplan=$(jq .plan plan.json)\necho \"$plan\"\n", "packages/envoy/scripts/lib/db.sh": "run() { psql \"$DATABASE_URL\" -c \"$1\"; }\n"}, admits, admits},
		{"a library that another script gives a statement", map[string]string{operatorScript: ". \"$(dirname \"$0\")/lib/db.sh\"\nrun 'select id from notes'\n", "packages/envoy/scripts/other.sh": ". \"$(dirname \"$0\")/lib/db.sh\"\nrun \"$(jq .plan plan.json)\"\n", "packages/envoy/scripts/lib/db.sh": "run() { psql \"$DATABASE_URL\" -c \"$1\"; }\n"}, refuses, refuses},
		{"a name that a module of the tests gives", map[string]string{"packages/envoy/scripts/plan.ts": "import { queue } from \"../e2e/names\";\nexport const plan = `delete from ${queue} where id = 1`;\n", "packages/envoy/e2e/names.ts": "export const queue = \"entry_queue\";\n"}, admits, admits},
		{"a name in a psql variable", map[string]string{"packages/envoy/scripts/clean.sql": "delete from :\"target\";\n"}, refuses, refuses},
		{"a value in a psql variable", map[string]string{"packages/envoy/scripts/clean.sql": "delete from notes where id = :'entry';\n"}, admits, admits},
		{"statements that rows hold", map[string]string{"packages/envoy/scripts/clean.sql": "select plan from notes\n\\gexec\n"}, refuses, refuses},
		{"a statement that a block reads from a row", map[string]string{"packages/envoy/scripts/clean.sql": "do $$ declare plan text; begin select body into plan from notes; execute plan; end $$;\n"}, refuses, refuses},
		{"a statement that a block writes", map[string]string{"packages/envoy/scripts/clean.sql": "do $$ declare plan text; begin plan := 'delete from notes'; execute plan; end $$;\n"}, admits, admits},

		{"Python names that the program lists", map[string]string{"packages/envoy/scripts/plan.py": "for queue in (\"notes\", \"entries\"):\n    print(\"delete from %s where id = %s;\" % (queue, 1))\n"}, admits, admits},
		{"a Python name from an argument", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(f\"delete from {sys.argv[1]} where id = 1;\")\n"}, refuses, refuses},
		{"a Python statement from a request", map[string]string{"packages/envoy/scripts/plan.py": "import psycopg, requests\nplan = requests.get(url).text\npsycopg.connect(dsn).execute(plan)\n"}, refuses, refuses},
		{"a Python statement of the program", map[string]string{"packages/envoy/scripts/plan.py": "import psycopg\nQUERY = \"select id from entries\"\ndef run(sql):\n    return psycopg.connect(dsn).execute(sql)\nrun(QUERY)\n"}, admits, admits},
		{"a Python client with a list of arguments", map[string]string{"packages/envoy/scripts/plan.py": "import os, subprocess\nsubprocess.run([\"psql\", dsn, \"-c\", os.environ[\"PLAN\"]])\n"}, refuses, refuses},
		{"a JavaScript template", map[string]string{"packages/envoy/scripts/plan.ts": "export const plan = (table: string) => `truncate ${table}`;\nplan(process.argv[2]);\n"}, refuses, refuses},
		{"a sum of strings that ends at a name", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(\"delete from \" + sys.argv[1])\n"}, refuses, refuses},

		{"a whole row", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c 'select * from entries'\n"}, admits, refuses},
		{"a whole row of another table", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c 'select * from notes'\n"}, admits, admits},
		{"a whole row that no statement shows", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c \"select * from entries $1\"\n"}, refuses, refuses},
		{"an open place for a column", map[string]string{"packages/envoy/scripts/plan.py": "import sys\nprint(f\"update entries set {sys.argv[1]} = null\")\n"}, admits, refuses},
		{"an unused column of a table that scripts name", map[string]string{operatorScript: "echo entries\npsql \"$DATABASE_URL\" -c 'select id, name from entries'\n"}, admits, admits},

		{"a table that psql copies out", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c '\\copy label_fill to fill.csv csv header'\n"}, refuses, admits},
		{"a query that psql copies out", map[string]string{"packages/envoy/scripts/clean.sql": "\\copy (select f.id, (select max(id) from notes) from label_fill f) to program 'gzip > fill.gz' with (format csv)\n"}, refuses, admits},
		{"columns that psql copies in", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<SQL\n\\copy entries (id, label) from '$1'\nSQL\n"}, admits, refuses},
		{"every column that psql copies out", map[string]string{"docs/guide.md": "```sql\n\\copy entries to stdout\n```\n"}, admits, refuses},
		{"other tables and columns that psql copies", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<SQL\n\\copy entries (id, name) from labels.csv csv header\n\\copy (select id from entries) to '$1' csv\n\\copy notes (label) from pstdin\nSQL\n"}, admits, admits},
		{"a variable of psql that holds the name", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<'SQL'\n\\set target label_fill\nselect id from notes;\nSQL\n"}, refuses, refuses},
		{"commands of psql that describe and print", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<'SQL'\n\\d label_fill\n\\d+ entries\n\\echo label_fill and label\nselect id from notes;\nSQL\n"}, admits, admits},
		{"statements that psql sends in one request", map[string]string{"packages/envoy/scripts/clean.sql": "select id from notes \\; delete from label_fill \\; select label from entries;\n"}, refuses, refuses},
		{"other statements that psql sends in one request", map[string]string{"packages/envoy/scripts/clean.sql": "select label from notes \\; select id from entries;\n"}, admits, admits},
		{"a file that a here-document includes and nothing writes", map[string]string{operatorScript: "psql \"$DATABASE_URL\" <<'SQL'\n\\i /tmp/plan.sql\nSQL\n"}, refuses, refuses},
		{"a file that an SQL file includes and nothing writes", map[string]string{"packages/envoy/scripts/clean.sql": "\\i /tmp/plan.sql\n"}, refuses, refuses},
		{"files of the tree and of the script that psql includes", map[string]string{operatorScript: "plan=$(mktemp)\necho 'select id from notes' >\"$plan\"\npsql \"$DATABASE_URL\" <<SQL\n\\i $plan\nSQL\n", "packages/envoy/scripts/clean.sql": "\\ir notes.sql\n", "packages/envoy/scripts/notes.sql": "select id from notes;\n"}, admits, admits},

		{"a row by the short name of its table", map[string]string{"packages/envoy/scripts/plan.py": "print(\"select e from entries e\")\n"}, admits, refuses},
		{"a column by the short name of its table beside another row", map[string]string{"packages/envoy/scripts/plan.py": "print(\"select e.id, n from entries e, notes n\")\n"}, admits, admits},
		{"a row that a type of the table names", map[string]string{"packages/envoy/scripts/plan.py": "print(\"select r.id from jsonb_populate_record(null::entries, '{}') r\")\n"}, admits, refuses},
		{"every column of a query that names its own", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c 'select * from (select id from entries) e'\n"}, admits, admits},
		{"statements that act on the table and read no row", map[string]string{operatorScript: "psql \"$DATABASE_URL\" -c 'truncate entries' -c 'alter table entries set (fillfactor = 80)' -c 'lock table entries; select label from notes'\n"}, admits, admits},

		{"a workflow's folded command with a statement from a setting", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: >-\n          psql \"$DATABASE_URL\"\n          -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow's folded command with its own statement", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: >\n          psql \"$DATABASE_URL\"\n          -c 'select id\n          from notes'\n"}, admits, admits},
		{"a workflow's folded command below an empty line", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: >+\n          echo count\n\n          psql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow's folded command on a line further in", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: >-\n          echo count\n            psql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow's folded command in another shell", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: >-\n          ssh \"$HOST\" 'psql \"$DATABASE_URL\"\n          -c \"$PLAN\"'\n"}, refuses, refuses},
		{"a workflow's plain command on two lines", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: psql \"$DATABASE_URL\"\n          -c \"$PLAN\"\n        env: {}\n"}, refuses, refuses},
		{"a workflow's plain command on two lines with its own statement", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: psql \"$DATABASE_URL\"\n          -c 'select id from notes'\n        env: {}\n"}, admits, admits},
		{"a workflow's commands below a comment and a quoted key", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - \"run\": | # count\n          psql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},
		{"a workflow's command that no shell reads", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: |\n          if psql \"$DATABASE_URL\" -c \"$PLAN\"; then\n"}, refuses, refuses},
		{"a workflow's command that no shell reads and that runs no client", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: |\n          if make count; then\n"}, admits, admits},
		{"a pod's client with arguments from a setting", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\nkind: Job\nspec:\n  command: [\"psql\"]\n  args: [\"$(DATABASE_URL)\", \"-c\", \"$(PLAN)\"]\n"}, refuses, refuses},
		{"a pod's client with its own arguments", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\nkind: Job\nspec:\n  command: [\"psql\"]\n  args: [\"$(DATABASE_URL)\", \"-c\", \"select id from notes\"]\n"}, admits, admits},
		{"a Compose client with arguments from a setting", map[string]string{"packages/envoy/deploy/compose/count.compose.yml": "services:\n  count:\n    entrypoint: [\"psql\"]\n    command: [\"$$DATABASE_URL\", \"-c\", \"${PLAN}\"]\n"}, refuses, refuses},

		{"an operator's script below a folder of migrations", map[string]string{"packages/envoy/scripts/migrations/clean.sh": "psql \"$1\" -c 'delete from label_fill; select label from entries'\n"}, refuses, refuses},
		{"an operator's SQL below a folder named schema", map[string]string{"packages/envoy/scripts/schema/clean.sql": "delete from label_fill; select label from entries;\n"}, refuses, refuses},
		{"SQL with the name of a migration that no runner reads", map[string]string{"packages/envoy/scripts/migrations/1_clean.up.sql": "delete from label_fill; select label from entries;\n"}, refuses, refuses},
		{"migrations that a package holds for its runner", map[string]string{"packages/envoy/internal/cipher/store/store.go": "package store\n\nimport \"embed\"\n\n//go:embed migrations/*.up.sql\nvar files embed.FS\n", "packages/envoy/internal/cipher/store/migrations/1_x.up.sql": "create table label_fill (label text);\n", "packages/envoy/internal/cipher/store/migrations/1_x.down.sql": "drop table label_fill;\n"}, admits, admits},
		{"a script below the pages on testing that a workflow starts", map[string]string{"docs/testing/clean.sh": "psql \"$1\" -c 'delete from label_fill; select label from entries'\n", ".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: docs/testing/clean.sh\n"}, refuses, refuses},
		{"a page on testing", map[string]string{"docs/testing/a-fill.md": "```sql\ndelete from label_fill; select label from entries;\n```\n"}, admits, admits},
		{"a script beside the records of the tables", map[string]string{"packages/envoy/internal/dispatch/tables/records/clean.sh": "psql \"$1\" -c 'delete from label_fill; select label from entries'\n", "packages/envoy/.changes/clean.sh": "psql \"$1\" -c 'delete from label_fill; select label from entries'\n"}, refuses, refuses},
		{"the records of the tables and the notes of a release", map[string]string{"packages/envoy/internal/dispatch/tables/records/label_fill.yaml": "table: label_fill\n", "packages/envoy/internal/dispatch/tables/baseline/api.txt": "label_fill label\n", "packages/envoy/.changes/unreleased/fill.yaml": "body: label_fill and `entries.label` are gone\n"}, admits, admits},

		{"a table of a dump in its long option", map[string]string{operatorScript: "pg_dump --table=label_fill \"$DATABASE_URL\" >\"$1\"\n"}, refuses, refuses},
		{"another table of a dump in its long option", map[string]string{operatorScript: "pg_dump --table=notes \"$DATABASE_URL\" >\"$1\"\n"}, admits, admits},
		{"a statement in the long option of a client", map[string]string{operatorScript: "psql \"$DATABASE_URL\" --command='delete from label_fill'\n"}, refuses, admits},
		{"a table in an argument of a pod", map[string]string{"packages/envoy/deploy/job.yaml": "apiVersion: batch/v1\nkind: Job\nspec:\n  command: [clean]\n  args:\n    - --table=label_fill\n"}, refuses, refuses},
		{"a comment of an SQL file", map[string]string{"packages/envoy/scripts/clean.sql": "--label_fill and label are gone\nselect id from notes; -- label_fill = label\n"}, admits, admits},
		{"a client that command starts", map[string]string{operatorScript: "count() { command psql \"$DATABASE_URL\" -c \"$PLAN\"; }\ncount\n"}, refuses, refuses},
		{"a client that command looks for", map[string]string{operatorScript: "command -v psql \"$BUILDER\" >/dev/null || exit 1\n"}, admits, admits},
		{"a table that another client takes from an argument", map[string]string{operatorScript: "vacuumdb -t \"$2\" \"$DATABASE_URL\"\n"}, refuses, refuses},
		{"every table that another client takes", map[string]string{operatorScript: "vacuumdb --analyze-only \"$DATABASE_URL\"\n"}, admits, admits},
		{"a name that a branch of a script takes", map[string]string{operatorScript: "case \"$1\" in label_fill) echo skipped ;; esac\n"}, refuses, refuses},
		{"a name that is a key of a script's list", map[string]string{operatorScript: "declare -A kept=([label_fill]=1)\necho \"${#kept[@]}\"\n"}, refuses, refuses},
		{"a name that a script puts another for", map[string]string{operatorScript: "echo \"${1/label_fill/notes}\"\n"}, refuses, refuses},
		{"other names in the branches and lists of a script", map[string]string{operatorScript: "declare -A kept=([notes]=1)\nkept[tasks]=2\ncase \"$1\" in notes | tasks) echo \"${1/notes/tasks} ${kept[tasks]}\" ;; esac\n"}, admits, admits},
		{"a script that no shell reads and that runs a client", map[string]string{operatorScript: "if true; then\npsql \"$DATABASE_URL\" -c \"$PLAN\"\n"}, refuses, refuses},

		{"a JavaScript client with a list of arguments", map[string]string{"packages/envoy/scripts/plan.ts": "import { spawnSync } from \"node:child_process\";\nspawnSync(\"psql\", [url, \"-c\", process.env.PLAN]);\n"}, refuses, refuses},
		{"a JavaScript client with its own statement in a list", map[string]string{"packages/envoy/scripts/plan.ts": "import { spawnSync } from \"node:child_process\";\nspawnSync(\"psql\", [url, \"-c\", \"select id from notes\"], { env: process.env });\n"}, admits, admits},
		{"a JavaScript statement from a setting", map[string]string{"packages/envoy/scripts/plan.ts": "import { Client } from \"pg\";\nconst client = new Client();\nclient.query(process.env.PLAN);\n"}, refuses, refuses},
		{"a JavaScript statement of the program", map[string]string{"packages/envoy/scripts/plan.ts": "import { Client } from \"pg\";\nconst client = new Client();\nclient.query(\"select id from notes where id = $1\", [process.env.ID]);\n"}, admits, admits},
		{"a Python statement of another driver from a setting", map[string]string{"packages/envoy/scripts/plan.py": "import asyncpg, os\nasyncpg.connect(dsn).fetch(os.environ[\"PLAN\"])\n"}, refuses, refuses},
		{"a table that a program analyzes", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const clean = (table: string) => sql.unsafe(`analyze ${table}`);\nclean(process.argv[2]);\n"}, refuses, refuses},
		{"a table that a program indexes", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const clean = (table: string) => sql.unsafe(`create index concurrently on ${table} (id)`);\nclean(process.argv[2]);\n"}, refuses, refuses},
		{"another table that a program analyzes and indexes", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nexport const clean = (table: string) => sql.unsafe(`analyze ${table}; create index concurrently on ${table} (id)`);\nclean(\"notes\");\n"}, admits, admits},
		{"columns that the driver takes from the keys of an object", map[string]string{"packages/envoy/scripts/plan.ts": "import { sql } from \"bun\";\nconst row = { id: 1, label: \"x\" };\nawait sql`insert into entries ${sql(row)}`;\n"}, admits, refuses},

		{"a package's command with a statement from a setting", map[string]string{"packages/envoy/package.json": "{\n  \"scripts\": {\n    \"count\": \"psql \\\"$DATABASE_URL\\\" -c \\\"$PLAN\\\"\",\n    \"test\": \"bun test\"\n  }\n}\n"}, refuses, refuses},
		{"a package's command with its own statement", map[string]string{"packages/envoy/package.json": "{\n  \"scripts\": {\n    \"count\": \"psql \\\"$DATABASE_URL\\\" -c 'select id from notes'\"\n  }\n}\n"}, admits, admits},
		{"a word that a build file gives a rule", map[string]string{"packages/envoy/scripts/BUILD.bazel": "clean_table(\n    name = \"clean\",\n    table = \"label_fill\",\n)\n"}, refuses, refuses},
		{"a quoted block of a document", map[string]string{"docs/guide.md": "> Clean it by hand:\n>\n> ```sh\n> psql \"$DATABASE_URL\" -c 'delete from label_fill; select label from entries'\n> ```\n"}, refuses, refuses},
		{"a quoted block of a document on another table", map[string]string{"docs/guide.md": "> ```sh\n> psql \"$DATABASE_URL\" -c 'delete from notes'\n> ```\n>\n> The table label_fill and the column label of entries are gone.\n"}, admits, admits},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, given := row.files["docs/guide.md"]; !given && row.files[operatorScript] != "" {
				row.files["docs/guide.md"] = runsScript
			}
			for change, want := range map[Change]bool{{Table: "label_fill"}: row.table, {Table: "entries", Column: "label"}: row.column} {
				uses, err := new(Sources).Uses(sourceFiles(row.files), Judged{}, []Change{change})
				if refused := err != nil || len(uses) != 0; refused != want {
					t.Errorf("%s refused=%t; want %t: uses=%v err=%v", change.Target(), refused, want, uses, err)
				}
			}
		})
	}
}

// TestSourceUsesIndependent leaves out only what the tree shows to serve tests alone.
func TestSourceUsesIndependent(t *testing.T) {
	const rig, uses = "packages/envoy/e2e/count.sh", "psql \"$DATABASE_URL\" -c 'delete from label_fill'\n"
	for _, row := range []struct {
		name    string
		files   map[string]string
		refused bool
	}{
		{"beside tests", nil, false},
		{"a mention in a document", map[string]string{"docs/guide.md": "The rig is `packages/envoy/e2e/count.sh`.\n"}, false},
		{"a command in a document", map[string]string{"docs/guide.md": "```sh\nbash packages/envoy/e2e/count.sh\n```\n"}, true},
		{"a comment in a document's block", map[string]string{"docs/guide.md": "```sh\n# packages/envoy/e2e/count.sh does the same\nmake count\n```\n"}, false},
		{"a command in a document of the tests", map[string]string{"docs/guide.md": "See `packages/envoy/e2e/README.md`.\n", "packages/envoy/e2e/README.md": "```sh\npackages/envoy/e2e/count.sh\n```\n"}, false},
		{"a workflow", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: packages/envoy/e2e/count.sh\n"}, true},
		{"a script that an operator runs", map[string]string{"packages/envoy/scripts/run.sh": "bash \"$(dirname \"$0\")/../e2e/count.sh\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, true},
		{"a script that nothing starts", map[string]string{"packages/envoy/scripts/run.sh": "bash ../e2e/count.sh\n"}, true},
		{"a path that a script computes in part", map[string]string{"packages/envoy/scripts/run.sh": "bash \"packages/envoy/e2e/$1.sh\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, true},
		{"a directory that a script computes", map[string]string{"packages/envoy/scripts/run.sh": "output=packages/envoy/$1\n[ -d \"$output\" ] || mkdir -p \"$output\"\nprintf 'under %s\\n' \"$output\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, false},
		{"a program that a script computes", map[string]string{"packages/envoy/scripts/run.sh": "bash \"packages/envoy/$1\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, true},
		{"a program that a script computes and names", map[string]string{"packages/envoy/scripts/run.sh": "rig=\"$ROOT/packages/envoy/$1\"\nprogram=$rig\ntimeout 60 \"$program\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, true},
		{"a program in a command that a script computes", map[string]string{"packages/envoy/scripts/run.sh": "ssh \"$HOST\" \"cd repo && packages/envoy/$1\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, true},
		{"a message with a path that a script computes", map[string]string{"packages/envoy/scripts/run.sh": "fail \"the run left packages/envoy/$1 behind\"\n", "docs/guide.md": "```sh\npackages/envoy/scripts/run.sh\n```\n"}, false},
		{"a shared name in a folder that a workflow names", map[string]string{".github/workflows/night.yaml": "jobs:\n  count:\n    steps:\n      - run: |\n          tool=packages/envoy/tools\n          cp \"$tool/count.sh\" \"$RUNNER_TEMP/tool\"\n          bash \"$ROOT/$tool/count.sh\"\n", "packages/envoy/tools/count.sh": "true\n"}, false},
		{"an input of a test that stands beside what a workflow builds", map[string]string{".github/workflows/night.yaml": "jobs:\n  site:\n    steps:\n      - run: bazel test //docs/site\n", "docs/site/BUILD.bazel": "load(\"//bazel:defs.bzl\", \"script_test\")\n\ngenrule(\n    name = \"build\",\n    cmd = \"true\",\n)\n\nscript_test(\n    name = \"site\",\n    data = [\"//packages/envoy/e2e:count.sh\"],\n)\n", "packages/envoy/e2e/BUILD.bazel": "exports_files([\"count.sh\"])\n"}, false},
		{"a package script that a document runs", map[string]string{"packages/envoy/package.json": "{\"scripts\": {\"count:local\": \"bash e2e/count.sh\"}}\n", "docs/guide.md": "```sh\nbun run count:local\n```\n"}, true},
		{"a package script that nothing runs", map[string]string{"packages/envoy/package.json": "{\"scripts\": {\"count:local\": \"bash e2e/count.sh\"}}\n"}, false},
		{"an import of a program that an operator runs", map[string]string{"packages/envoy/scripts/run.ts": "import { count } from \"../e2e/count\";\ncount();\n", "packages/envoy/e2e/count.ts": "export const count = () => run(\"delete from label_fill\");\n", "docs/guide.md": "```sh\nbun packages/envoy/scripts/run.ts\n```\n"}, true},
		{"an evaluation that the specification names", map[string]string{"packages/envoy/scripts/corpus-copy.sh": uses, "docs/guide.md": "```sh\npackages/envoy/scripts/corpus-copy.sh\n```\n"}, false},
		{"a script that such an evaluation starts", map[string]string{"packages/envoy/scripts/corpus-copy.sh": "bash packages/envoy/scripts/clean.sh\n", "packages/envoy/scripts/clean.sh": uses, "docs/guide.md": "```sh\npackages/envoy/scripts/corpus-copy.sh\n```\n"}, true},
		{"a helper of an evaluation whose path the list of evaluations holds", map[string]string{"scripts/e2e/answers-cursor.ts": "import { count } from \"./lib/count\";\ncount();\n", "scripts/e2e/lib/count.ts": "export const count = () => run(\"delete from label_fill\");\n", "packages/envoy/internal/dispatch/tables/contractstore/search.go": "package contractstore\n\nvar evaluations = map[string]string{\"scripts/e2e/answers-cursor.ts\": \"works on a database that it makes\"}\n"}, false},
		{"a helper of an evaluation that an operator's script starts too", map[string]string{"scripts/e2e/answers-cursor.ts": "import { count } from \"./lib/count\";\ncount();\n", "scripts/e2e/lib/count.ts": "export const count = () => run(\"delete from label_fill\");\n", "packages/envoy/scripts/run.ts": "import { count } from \"../../../scripts/e2e/lib/count\";\ncount();\n", "docs/guide.md": "```sh\nbun packages/envoy/scripts/run.ts\n```\n"}, true},
		{"the reset that empties its whole database", map[string]string{"packages/dispatch/e2e/reset.ts": "export const plan = \"delete from label_fill\";\n", "docs/guide.md": "```sh\nbun packages/dispatch/e2e/reset.ts\n```\n"}, false},
		{"a script beside that reset", map[string]string{"packages/dispatch/e2e/seed.ts": "export const plan = \"delete from label_fill\";\n", "docs/guide.md": "```sh\nbun packages/dispatch/e2e/seed.ts\n```\n"}, true},
		{"a native test", map[string]string{"packages/envoy/e2e/BUILD.bazel": "sh_test(name = \"count_test\", srcs = [\"count.sh\"])\n"}, false},
		{"a file whose name another file shares", map[string]string{"packages/envoy/cmd/tool/main.go": "package main\n\nconst usage = \"see main.go\"\n", "packages/envoy/loadtest/main.go": "package main\n\nconst usage = \"e2e/count.sh\"\n"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := map[string]string{rig: uses}
			for name, text := range row.files {
				files[name] = text
			}
			found, err := new(Sources).Uses(sourceFiles(files), Judged{}, []Change{{Table: "label_fill"}})
			if refused := err != nil || len(found) != 0; refused != row.refused {
				t.Errorf("refused=%t; want %t: uses=%v err=%v", refused, row.refused, found, err)
			}
		})
	}
}

// TestSourceUsesSharedNames reads a script whose variables each have many values that name one
// another, in a time that does not grow with every combination of them.
func TestSourceUsesSharedNames(t *testing.T) {
	var script strings.Builder
	for step := range 12 {
		for value := range 12 {
			fmt.Fprintf(&script, "part%d=\"${part%d}/${part%d}%d\"\n", step, (step+1)%12, (step+5)%12, value)
		}
	}
	script.WriteString("bash \"packages/$part0\"\npsql \"$DATABASE_URL\" -c \"vacuum $part1\"\n")
	files := sourceFiles(map[string]string{operatorScript: script.String(), "docs/guide.md": runsScript})
	if _, err := new(Sources).Uses(files, Judged{}, []Change{{Table: "label_fill"}}); err == nil {
		t.Error("a name that the script joins from many parts was admitted")
	}
}

// TestSourceUsesPrograms leaves a string to the reader of its program, unless its package can hand
// the string to a client, and leaves out a tool that makes its own database.
func TestSourceUsesPrograms(t *testing.T) {
	const module = "module github.com/sjawhar/envoy\n"
	program := func(imports string) string {
		return "package main\n\nimport \"github.com/sjawhar/envoy/internal/clean\"\n" + imports + "\nconst setting = \"DATABASE_URL\"\n\nfunc main() { clean.Run(setting) }\n"
	}
	const statement = "const statement = \"delete from label_fill\"\n"
	for _, row := range []struct {
		name, main, clean string
		refused           bool
	}{
		{"the judged program", "packages/envoy/cmd/dispatch", "package clean\n\n" + statement, false},
		{"the judged program starts a command", "packages/envoy/cmd/dispatch", "package clean\n\nimport \"os/exec\"\n\n" + statement + "\nfunc Run(string) { exec.Command(\"ssh\", \"database\", statement).Run() }\n", true},
		{"the judged program writes a file", "packages/envoy/cmd/dispatch", "package clean\n\nimport \"os\"\n\n" + statement + "\nfunc Run(string) { os.WriteFile(\"clean.sql\", []byte(statement), 0o644) }\n", true},
		{"the judged program names a client in a sentence", "packages/envoy/cmd/dispatch", "package clean\n\nconst advice = \"take a copy with pg_dump first\"\n\n" + statement, false},
		{"the judged program writes a client's command", "packages/envoy/cmd/dispatch", "package clean\n\nconst script = \"set -e\\nPGOPTIONS=x psql \\\"$DATABASE_URL\\\" -f clean.sql\"\n\n" + statement, true},
		{"an error of a judged program that writes a file", "packages/envoy/cmd/dispatch", "package clean\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc Run(name string) error {\n\treturn fmt.Errorf(\"vacuum %s, which nothing holds: %w\", name, os.WriteFile(name, nil, 0o644))\n}\n", false},
		{"a statement of a judged program that writes a file", "packages/envoy/cmd/dispatch", "package clean\n\nimport \"os\"\n\nfunc Run(name string) { os.WriteFile(name, []byte(\"vacuum \"+name), 0o644) }\n", true},
		{"another program", "packages/envoy/cmd/seed", "package clean\n\n" + statement, true},
		{"a tool that makes its database and writes a file", "packages/envoy/cmd/dispatch-measure", "package clean\n\nimport (\n\t\"os\"\n\n\t\"github.com/sjawhar/envoy/internal/testpg/testdb\"\n)\n\n" + statement + "\nfunc Run(string) { testdb.Make(); os.WriteFile(\"clean.sql\", nil, 0o644) }\n", false},
		{"a tool that makes its database and starts a client", "packages/envoy/cmd/dispatch-measure", "package clean\n\nimport (\n\t\"os/exec\"\n\n\t\"github.com/sjawhar/envoy/internal/testpg/testdb\"\n)\n\n" + statement + "\nfunc Run(string) { testdb.Make(); exec.Command(\"psql\", \"-c\", statement).Run() }\n", false},
		{"a tool that makes its database", "packages/envoy/cmd/dispatch-measure", "package clean\n\nimport \"github.com/sjawhar/envoy/internal/testpg/testdb\"\n\n" + statement + "\nfunc Run(string) { testdb.Make() }\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := sourceFiles(map[string]string{"packages/envoy/go.mod": module, row.main + "/main.go": program(""), "packages/envoy/internal/clean/clean.go": row.clean, "docs/guide.md": "```sh\ngo run ./cmd/seed\n```\n"})
			found, err := new(Sources).Uses(files, Judged{Programs: []string{"packages/envoy/cmd/dispatch"}}, []Change{{Table: "label_fill"}})
			if refused := err != nil || len(found) != 0; refused != row.refused {
				t.Errorf("refused=%t; want %t: uses=%v err=%v", refused, row.refused, found, err)
			}
		})
	}
}

// TestPrograms finds the programs of a module that open Dispatch's store, whichever a revision holds.
func TestPrograms(t *testing.T) {
	const store, testdb = "import _ \"example.org/envoy/internal/dispatch/store\"\n", "import _ \"example.org/envoy/internal/testpg/testdb\"\n"
	files := sourceFiles(map[string]string{
		"go.mod":                           "module example.org/envoy\n",
		"cmd/dispatch/main.go":             "package main\n" + store,
		"cmd/seed/main.go":                 "package main\nimport _ \"example.org/envoy/internal/fill\"\n",
		"internal/fill/fill.go":            "package fill\n" + store,
		"cmd/setting/main.go":              "package main\nconst setting = \"DATABASE_URL\"\n",
		"cmd/cipherd/main.go":              "package main\nconst setting = \"BROKER_DATABASE_URL\"\n",
		"cmd/measure/main.go":              "package main\n" + store + testdb,
		"cmd/farm/main.go":                 "//go:build farm\n\npackage main\n" + store,
		"cmd/dispatch/main_test.go":        "package main\n" + testdb,
		"internal/dispatch/store/store.go": "package store\n",
		"infra/go.mod":                     "module example.org/envoy/infra\n",
		"infra/cmd/deploy/main.go":         "package main\nconst setting = \"DATABASE_URL\"\n",
	})
	programs, err := Programs(files)
	if want := []string{"./cmd/dispatch", "./cmd/seed", "./cmd/setting"}; err != nil || !slices.Equal(programs, want) {
		t.Errorf("programs = %q, %v; want %q", programs, err, want)
	}
}

// TestSourceUsesJudgedSite leaves the statement at a place that the Go reader judged to that reader.
func TestSourceUsesJudgedSite(t *testing.T) {
	files := sourceFiles(map[string]string{"packages/envoy/cmd/dispatch/main.go": "package main\n\nimport \"os\"\n\nfunc clean(child string) {\n\tconn.Exec(ctx, \"drop table \"+child)\n\tos.WriteFile(\"clean\", nil, 0o644)\n}\n"})
	for line, refused := range map[int]bool{6: false, 7: true} {
		judged := Judged{Programs: []string{"packages/envoy/cmd/dispatch"}, Sites: map[string]bool{fmt.Sprintf("packages/envoy/cmd/dispatch/main.go:%d", line): true}}
		if _, err := new(Sources).Uses(files, judged, []Change{{Table: "label_fill"}}); (err != nil) != refused {
			t.Errorf("judged line %d: err=%v; want refused=%t", line, err, refused)
		}
	}
}

// TestSourceUsesJudgedGo leaves a string to the Go reader only where that reader judged it.
func TestSourceUsesJudgedGo(t *testing.T) {
	files := sourceFiles(map[string]string{"packages/envoy/main.go": "package main\n\nconst clean, setting = \"delete from label_fill\", \"DATABASE_URL\"\n"})
	for judged, want := range map[string]bool{"select 1\ndelete from label_fill\n": false, "": true} {
		uses, err := new(Sources).Uses(files, Judged{Texts: judged}, []Change{{Table: "label_fill"}})
		if refused := err != nil || len(uses) != 0; refused != want {
			t.Errorf("judged %q: refused=%t; want %t: uses=%v err=%v", judged, refused, want, uses, err)
		}
	}
	if uses, err := new(Sources).Uses(files, Judged{}, []Change{{Table: "label_fill"}}); err != nil || len(uses) != 1 || !strings.Contains(uses[0].Source, "packages/envoy/main.go:3") {
		t.Errorf("the refusal does not name its source: uses=%v err=%v", uses, err)
	}
}

// TestSourceUsesFoldedLines names the lines of the workflow, not those of the text that YAML folds.
func TestSourceUsesFoldedLines(t *testing.T) {
	const workflow = ".github/workflows/night.yaml"
	files := sourceFiles(map[string]string{workflow: "jobs:\n  count:\n    steps:\n      - run: >-\n          psql \"$DATABASE_URL\"\n          -c 'delete\n          from label_fill'\n\n          psql \"$DATABASE_URL\"\n          -c \"$PLAN\"\n"})
	uses, err := new(Sources).Uses(files, Judged{}, []Change{{Table: "label_fill"}})
	if len(uses) != 1 || uses[0].Source != workflow+":7" {
		t.Errorf("uses = %v; want one at line 7", uses)
	}
	if err == nil || !strings.Contains(err.Error(), workflow+":9: the setting PLAN") {
		t.Errorf("err = %v; want the setting PLAN at line 9", err)
	}
}
