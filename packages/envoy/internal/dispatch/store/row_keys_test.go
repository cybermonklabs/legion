//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func targetsLeftOut(table RowSecurityTable, held []string) []string {
	if !table.Unkeyed || table.TargetOnly || !table.HasTargets() {
		return nil
	}
	return slices.DeleteFunc([]string{"copied_project_keys", "copied_owner_required", "copied_parties", "target_owner_required", "target_parties"},
		func(column string) bool { return !slices.Contains(held, column) })
}

func TestTheKeyOfEveryTableCanBeReadFromItsParents(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	catalog := readCatalogRelations(t, database)
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if !table.Keyed() || table.View || table.PartitionOf != "" || len(table.Parents) == 0 && table.Owner == "" || table.Surface != "" && !table.Activated {
			continue
		}
		for _, column := range targetsLeftOut(table, catalog[name].Columns) {
			t.Errorf("%s is registered unkeyed, so its keys leave out the %s it stores", name, column)
		}
		if !table.TargetOnly && !table.Unkeyed {
			metadata := rowSecurityMetadataOf(t, name)
			stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
			for index, column := range metadata.Columns {
				stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
				expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
			}
			if _, err := database.Pool.Exec(t.Context(), "explain select from "+pgx.Identifier{"public", name}.Sanitize()+
				" t where row("+strings.Join(stored, ", ")+") is distinct from (select row("+
				strings.Join(expected, ", ")+") from ("+metadata.ExpectedKeys+") k) or ("+metadata.Complete+") is not true"); err != nil {
				t.Errorf("the keys of a row of %s cannot be read from its canonical metadata: %v", name, err)
			}
		}
		statement, err := classes.fillStatement(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, err := database.Pool.Exec(context.Background(), `explain `+strings.NewReplacer("$1", `'(0,0)'`, "$2", `'(1,0)'`).Replace(statement)); err != nil {
			t.Errorf("the key of a row of %s cannot be read: %v", name, err)
		}
	}
}

func TestARepositorysNewOwnerReachesItsRows(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "branch_commits")
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "repo_projects", map[string]any{"repo": "org/owned", "project": "ALPHA"})
	for sha := range 300 {
		plant(t, database, "branch_commits", map[string]any{"repo": "org/owned", "branch": "main", "sha": fmt.Sprint(sha)})
	}
	plant(t, database, "branch_commits", map[string]any{"repo": "org/nobodys", "branch": "main", "sha": "a"})
	keyRows(t, database, classes, "branch_commits")
	wantBelongings(t, database, classes, map[string]string{
		"branch_commits where sha = '299'":          "ALPHA - -",
		"branch_commits where repo = 'org/nobodys'": "- deployment {}",
	})

	owned := map[string]string{"repo": "org/owned"}
	changeRow(t, database, `update repo_projects set project = 'BETA' where repo = 'org/owned'`)
	if err := classes.copyKeys(ctx, database.Pool, "repo_projects", owned); err != nil {
		t.Fatalf("give the repository's rows their new owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"branch_commits where repo = 'org/nobodys'": "- deployment {}"})
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from branch_commits where repo = 'org/owned' and project_key is distinct from 'BETA'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d commits of the repository kept another key than its new owner's (%v)", left, err)
	}

	changeRow(t, database, `delete from repo_projects where repo = 'org/owned'`)
	if err := classes.copyKeys(ctx, database.Pool, "repo_projects", owned); err != nil {
		t.Fatalf("take the repository's rows from their owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"branch_commits where sha = '0'": "- deployment {}"})
}

func TestAWorkflowNodesNewPlaceReachesItsTuples(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	plant(t, database, "workflow_nodes", map[string]any{"kind": "step", "id": "s1", "made_by": map[string]any{"kind": "session", "id": "maker"}})
	plant(t, database, "workflow_tuples", map[string]any{"from_kind": "step", "from_id": "s1", "kind": "role", "to_kind": "value", "to_id": "tester"})
	keyRows(t, database, classes, "workflow_nodes", "workflow_tuples")
	wantBelongings(t, database, classes, map[string]string{
		"workflow_nodes where id = 's1'":      "- session:maker {}",
		"workflow_tuples where kind = 'role'": "- session:maker {} {} false {}",
	})

	plant(t, database, "workflow_tuples", map[string]any{"from_kind": "step", "from_id": "s1", "kind": "part_of", "to_kind": "issue", "to_id": "ALPHA-1", "asserted": true})
	changeRow(t, database, `update workflow_nodes set project_key = 'ALPHA', owner = null, parties = null where id = 's1'`)
	if err := classes.copyKeys(ctx, database.Pool, "workflow_nodes", map[string]string{"kind": "step", "id": "s1"}); err != nil {
		t.Fatalf("give the node's tuples its new place: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"workflow_tuples where kind = 'role'":    "ALPHA - - {} false {}",
		"workflow_tuples where kind = 'part_of'": "ALPHA - - {ALPHA} false {}",
	})
}

func TestTheFactsOfAWorkRecordFollowItsNodeInTheGraph(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	maker := map[string]any{"kind": "session", "id": "maker"}
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	for id, kind := range map[string]string{"s1": "step", "m1": "milestone", "r1": "risk", "p1": "priority"} {
		plant(t, database, "graph_nodes", map[string]any{"kind": kind, "id": id, "made_by": maker})
		plant(t, database, "graph_tuples", map[string]any{"from_kind": kind, "from_id": id, "kind": "of-" + id, "to_kind": "value", "to_id": "v", "who": maker})
	}
	plant(t, database, "graph_tuples", map[string]any{"from_kind": "issue", "from_id": "ALPHA-1", "kind": "advances", "to_kind": "priority", "to_id": "p1", "who": maker, "asserted": true})
	keyRows(t, database, classes, "graph_nodes", "graph_tuples")
	wantBelongings(t, database, classes, map[string]string{
		"graph_nodes where id = 's1'":          "- session:maker {} {} false {}",
		"graph_nodes where id = 'p1'":          "- deployment {} {} false {}",
		"graph_nodes where id = 'm1'":          "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-s1'":    "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-m1'":    "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-r1'":    "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-p1'":    "- deployment {} {} false {}",
		"graph_tuples where kind = 'advances'": "ALPHA - - {} true {}",
	})

	for id, kind := range map[string]string{"s1": "step", "m1": "milestone", "r1": "risk"} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			return inReplicaRole(t.Context(), tx, `update graph_nodes set project_key = 'ALPHA', subject_project = 'ALPHA', owner = null where id = '`+id+`'`)
		}); err != nil {
			t.Fatalf("give %s its new place: %v", id, err)
		}
		if err := classes.copyKeys(context.Background(), database.Pool, "graph_nodes", map[string]string{"kind": kind, "id": id}); err != nil {
			t.Fatalf("give the facts of %s its new place: %v", id, err)
		}
	}
	wantBelongings(t, database, classes, map[string]string{
		"graph_tuples where kind = 'of-s1'": "ALPHA - - {} false {}",
		"graph_tuples where kind = 'of-m1'": "ALPHA - - {} false {}",
		"graph_tuples where kind = 'of-r1'": "- session:maker {} {} false {}",
		"graph_tuples where kind = 'of-p1'": "- deployment {} {} false {}",
	})
}

func TestAConversationFilesNewVersionMovesTheRowsMadeFromItsText(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "refs")
	ctx := context.Background()
	const (
		file    = "11111111-1111-4111-8111-111111111111"
		comment = "22222222-2222-4222-8222-222222222222"
		citing  = "33333333-3333-4333-8333-333333333333"
	)
	changeRow(t, database, `alter table comment_watermarks disable trigger comment_watermarks_guard`)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA", "number": 1})
	plant(t, database, "artifacts", map[string]any{"id": file, "session_id": "ses", "slug": "note", "kind": "doc", "ref_key": "agent/ses/note"})
	for _, number := range []int{1, 2} {
		plant(t, database, "artifact_versions", map[string]any{"artifact_id": file, "number": number})
	}
	plant(t, database, "document_blocks", map[string]any{"artifact_id": file, "block_id": "b1"})
	plant(t, database, "document_block_texts", map[string]any{"artifact_id": file, "block_id": "b1", "version": 1})
	plant(t, database, "comments", map[string]any{"id": comment, "issue_key": "BETA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "comments", map[string]any{"id": citing, "issue_key": "BETA-1", "author": map[string]any{"kind": "user", "id": "carol"}})
	plant(t, database, "refs", map[string]any{"from_kind": "artifact", "from_id": file, "to_kind": "comment", "to_id": comment})
	plant(t, database, "refs", map[string]any{"from_kind": "comment", "from_id": citing, "to_kind": "artifact", "to_id": "agent/ses/note"})
	plant(t, database, "graph_nodes", map[string]any{"kind": "block", "id": "agent/ses/note#b1"})
	keyRows(t, database, classes, "artifact_versions", "artifacts", "document_blocks", "document_block_texts", "comments", "refs", "graph_nodes")
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":    "- session:ses {}",
		"document_blocks where block_id = 'b1'": "- session:ses {}",
		"refs where from_kind = 'comment'":      "BETA - - {} true {}",
		"graph_nodes where kind = 'block'":      "- session:ses {} {} false {}",
	})

	changeRow(t, database, `update artifact_versions set authors = '[{"kind":"session","id":"ses","project":"ALPHA"}]' where number = 2`)
	if err := classes.copyKeys(ctx, database.Pool, "artifact_versions", map[string]string{"artifact_id": file, "number": "2"}); err != nil {
		t.Fatalf("give the file's rows the key of its newest version: %v", err)
	}
	if err := classes.copyKeys(ctx, database.Pool, "artifacts", map[string]string{"id": file}); err != nil {
		t.Fatalf("give the file's derived rows its newest key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":     "ALPHA - -",
		"document_blocks where block_id = 'b1'":  "ALPHA - -",
		"graph_nodes where kind = 'block'":       "ALPHA - - {} false {}",
		"refs where from_kind = 'artifact'":      "ALPHA - - {BETA} false {}",
		"refs where from_kind = 'comment'":       "BETA - - {ALPHA} false {}",
		"artifact_versions where number = 1":     "- session:ses {}",
		"document_block_texts where version = 1": "- session:ses {}",
	})

	plant(t, database, "document_block_texts", map[string]any{"artifact_id": file, "block_id": "b1", "version": 2, "project_key": "ALPHA"})
	plant(t, database, "doc_snapshots", map[string]any{"artifact_id": file, "name": "private", "version": 2})
	keyRows(t, database, classes, "doc_snapshots")
	plant(t, database, "artifact_versions", map[string]any{"artifact_id": file, "number": 3, "owner": "session:ses", "parties": "{}"})
	if err := classes.copyKeys(ctx, database.Pool, "artifact_versions", map[string]string{"artifact_id": file, "number": "3"}); err != nil {
		t.Fatalf("give the file's rows the next writer's key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"artifacts where session_id = 'ses'":     "- session:ses {}",
		"document_blocks where block_id = 'b1'":  "- session:ses {}",
		"graph_nodes where kind = 'block'":       "- session:ses {} {} false {}",
		"refs where from_kind = 'artifact'":      "- session:ses {} {BETA} false {}",
		"refs where from_kind = 'comment'":       "BETA - - {} true {}",
		"artifact_versions where number = 2":     "ALPHA - -",
		"document_block_texts where version = 2": "ALPHA - -",
		"doc_snapshots where name = 'private'":   "ALPHA - -",
	})
}

func TestACopiedKeyReachesARowThatAnotherTransactionWasKeying(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "commit_pull_reads")
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "repo_projects", map[string]any{"repo": "org/repo", "project": "ALPHA"})
	plant(t, database, "commit_pull_reads", map[string]any{"repo": "org/repo", "sha": "a"})
	filling, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer filling.Rollback(ctx)
	if _, err := filling.Exec(ctx, `update commit_pull_reads set project_key = 'ALPHA'`); err != nil {
		t.Fatalf("key the row by its repository's first owner: %v", err)
	}
	changeRow(t, database, `update repo_projects set project = 'BETA'`)

	copier, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer copier.Rollback(ctx)
	copied := make(chan error, 1)
	go func() {
		copied <- errors.Join(classes.copyKeys(ctx, copier, "repo_projects", map[string]string{"repo": "org/repo"}), copier.Commit(ctx))
	}()
	copierPID := BackendPID(copier)
	testwait.Eventually(t, "the copy to wait for the row that the fill holds", func() bool {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select $1::int = any(select pid from pg_locks where not granted)`, copierPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := filling.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the copy of the new owner's key", copied); err != nil {
		t.Fatalf("give the repository's rows their new owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"commit_pull_reads where sha = 'a'": "BETA - -"})
}

func TestAQuotedRowsNewKeyLeavesTheQuotingRowItsWritersKey(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t, "refs")
	ctx := context.Background()
	const (
		quoted  = "11111111-1111-4111-8111-111111111111"
		quoting = "22222222-2222-4222-8222-222222222222"
		other   = "33333333-3333-4333-8333-333333333333"
	)
	author := map[string]any{"kind": "session", "id": "ses"}
	for _, project := range []string{"ALPHA", "BETA", "GAMMA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "messages", map[string]any{"id": quoted, "target": "session:other", "author": map[string]any{"kind": "session", "id": "ses", "project": "ALPHA"}, "project_key": "ALPHA"})
	plant(t, database, "messages", map[string]any{"id": quoting, "target": "session:ses", "author": map[string]any{"kind": "session", "id": "ses", "project": "BETA"}, "in_reply_to": quoted,
		"replies_to_quote": "the quoted words", "project_key": "BETA"})
	plant(t, database, "messages", map[string]any{"id": other, "target": "session:other", "author": map[string]any{"kind": "session", "id": "ses", "project": "GAMMA"}, "project_key": "GAMMA"})
	plant(t, database, "refs", map[string]any{"from_kind": "message", "from_id": quoting, "to_kind": "message", "to_id": quoted})
	keyRows(t, database, classes, "messages", "refs")
	plant(t, database, "message_deliveries", map[string]any{"message_id": quoting, "attempt": 1, "delivery": "btw", "state": "sent"})
	plant(t, database, "events", map[string]any{"type": "message.created", "payload": map[string]any{"id": quoting}, "actor": author})
	keyRows(t, database, classes, "message_deliveries", "events")
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {} - -",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA} false {}",
	})

	changeRow(t, database, `update messages set body = 'again', author = '{"kind":"session","id":"ses","project":"GAMMA"}' where id = $1`, quoted)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]string{"id": quoted}); err != nil {
		t.Fatalf("copy the quoted message's new key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {} - -",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA,GAMMA} false {}",
	})

	changeRow(t, database, `update refs set to_id = $1 where from_kind = 'message'`, other)
	changeRow(t, database, `update messages set body = 'elsewhere', author = '{"kind":"session","id":"other"}' where id = $1`, quoted)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]string{"id": quoted}); err != nil {
		t.Fatalf("copy the quoted message's owner: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "BETA - - {ALPHA} false {}",
		"refs where from_kind = 'message'":      "BETA - - {ALPHA,GAMMA} false {}",
	})

	changeRow(t, database, `update messages set body = 'again', author = '{"kind":"session","id":"ses","project":"GAMMA"}' where id = $1`, quoting)
	if err := classes.copyKeys(ctx, database.Pool, "messages", map[string]string{"id": quoting}); err != nil {
		t.Fatalf("copy the quoting message's writer key: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{
		"messages where id = '" + quoting + "'": "GAMMA - - {ALPHA} false {}",
		"message_deliveries where attempt = 1":  "BETA - - {ALPHA} false {}",
		"events where type = 'message.created'": "BETA - - {ALPHA} false {} - -",
		"refs where from_kind = 'message'":      "GAMMA - - {ALPHA,GAMMA} false {}",
	})
}
