package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheReadsBeforeMigrateAndTheListsReachEachRowOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := writeTargetCopy(t)
	for _, title := range []string{"Hold the line", "Count every parcel", "Paint a fence"} {
		editTestOK(t, c.handler, "POST", "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": title, "spec": "# Spec\n\nThe service reads the queue.\n"})
	}
	for _, name := range []string{"notes.md", "plan.md", "log.md", "facts.md"} {
		editTestOK(t, c.handler, "POST", "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": name, "content": "# " + name + "\n\nA line.\n", "actor": map[string]any{"kind": "session", "id": "ses-writer"}})
	}
	c.exec(t, `update graph_nodes set state = 'gone' where kind = 'issue' and id = 'ED-2'`)
	count := func(sql string) string { return c.value(t, `select count(*)::text from `+sql) }
	node := func(kind, key string) string {
		return ` r where exists (select 1 from graph_nodes n where n.kind = '` + kind + `' and n.id = r.` + key + `::text and n.state <> 'gone')`
	}
	removable := `artifacts r join graph_nodes n on n.kind = 'artifact' and n.id = r.ref_key and n.state <> 'gone'
		where r.issue_key is not null and not r.is_primary and r.role is null and r.kind = 'doc'`
	stated := removable + ` and exists (select 1 from graph_tuples t where t.from_kind = 'artifact' and t.from_id = r.ref_key and t.kind = 'state' and t.to_kind = 'value')`
	want := ""
	for _, read := range [][3]string{
		{"the nodes of issues", "issues", "issues" + node("issue", "key")},
		{"the nodes of asks", "asks", "asks" + node("ask", "id")},
		{"the nodes of messages", "messages", "messages" + node("message", "id")},
		{"the nodes of artifacts", "artifacts", "artifacts" + node("artifact", "ref_key")},
		{"the statements of removable documents", removable, stated},
	} {
		want += fmt.Sprintf("%s: %s rows, %s of them found\n", read[0], count(read[1]), count(read[2]))
	}
	if strings.Contains(want, "documents: 0 rows") || strings.Contains(want, "issues: 0 rows") || count("issues") == count("issues"+node("issue", "key")) {
		t.Fatalf("the copy holds no issue, no removable document or no issue without a node, so the test shows nothing:\n%s", want)
	}

	pgFile := filepath.Join(t.TempDir(), "pg-url")
	if err := os.WriteFile(pgFile, []byte(c.url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sessions := range []string{"1", "3"} {
		var out bytes.Buffer
		if err := warmMigrateCommand(ctx, []string{"-pg-file", pgFile, "-sessions", sessions}, &out); err != nil {
			t.Fatalf("read for migrate in %s sessions: %v", sessions, err)
		}
		said := ""
		for line := range strings.Lines(out.String()) {
			line = strings.TrimPrefix(strings.TrimSpace(line), "loadgen warm-migrate: ")
			said += line[:max(strings.LastIndex(line, ", in "), 0)] + "\n"
		}
		if said != want {
			t.Errorf("%s sessions read\n%s, want\n%s", sessions, said, want)
		}
	}

	read := map[string]int64{}
	if err := warmForLists(ctx, c.url, func(done warmed) { read[done.Read] = done.Rows }); err != nil {
		t.Fatalf("read for the lists: %v", err)
	}
	for _, table := range warmListTables {
		if rows := fmt.Sprint(read[table]); rows != count(table) {
			t.Errorf("the read of %s before the lists reached %s rows, want %s", table, rows, count(table))
		}
	}
}
