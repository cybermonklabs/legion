//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type issueReadCostShape struct {
	name                    string
	project                 string
	docs                    int
	deepestVersions         int
	comments                int
	openAsks                int
	children                int
	backlinks               int
	raceVersion995BeforeCut bool
}

type seededCostIssue struct {
	shape      issueReadCostShape
	key        string
	deepestID  string
	citerID    string
	cutAtV990  time.Time
	cutRFC3339 string
}

type artifactVersionStats struct {
	indexEntries int64
	tableRows    int64
}

func readArtifactVersionStats(t *testing.T, pool *store.Pool) artifactVersionStats {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush connection statistics: %v", err)
	}
	var got artifactVersionStats
	if err := pool.QueryRow(ctx, `
		select coalesce((select sum(idx_tup_read) from pg_stat_user_indexes where relname = 'artifact_versions'), 0),
		       coalesce((select seq_tup_read + idx_tup_fetch from pg_stat_user_tables where relname = 'artifact_versions'), 0)
	`).Scan(&got.indexEntries, &got.tableRows); err != nil {
		t.Fatalf("read artifact_versions statistics: %v", err)
	}
	return got
}

func documentRowsRead(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush connection statistics: %v", err)
	}
	var rows int64
	if err := pool.QueryRow(ctx, `
		select seq_tup_read + coalesce(idx_tup_fetch, 0) from pg_stat_user_tables where relname = 'artifacts'
	`).Scan(&rows); err != nil {
		t.Fatalf("read artifacts statistics: %v", err)
	}
	return rows
}

func (after artifactVersionStats) sub(before artifactVersionStats) artifactVersionStats {
	return artifactVersionStats{
		indexEntries: after.indexEntries - before.indexEntries,
		tableRows:    after.tableRows - before.tableRows,
	}
}

func encodeRequirementDocUpdate(t *testing.T, markdown string) []byte {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse spec markdown: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(tr *crdt.Transaction) error {
		return pmdoc.UpdateHolding(tr, fragment, tree, nil)
	}); err != nil {
		t.Fatalf("encode spec Yjs tree: %v", err)
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func seedCostShape(t *testing.T, pool *store.Pool, shape issueReadCostShape, specMarkdown string, specUpdate []byte) seededCostIssue {
	t.Helper()
	ctx := context.Background()
	const actor = `{"kind":"user","id":"alice"}`
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	issueKey := shape.project + "-1"
	hostKey := shape.project + "-2"

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed %s: %v", shape.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed %s (%s): %v", shape.name, what, err)
		}
	}

	exec("project", `
		insert into projects (key, name, default_assignee, created_at)
		values ($1, $2, 'alice', $3)
	`, shape.project, "Cost "+shape.name, base.Add(-2*time.Minute))

	if err := issuestest.WithIssueFixtureTriggers(ctx, tx, nil, func(seed func(string, ...any)) {
		seed(`
			insert into issues (key, project_key, number, title, parent_key, created_by, rank, created_at, updated_at)
			select $1 || '-' || n, $1, n, 'Cost ' || $2 || ' issue ' || n,
			       case when n between 3 and 2 + $3 then $4 end,
			       $5::jsonb, 'U', $6, $6
			from generate_series(1, 2 + $3) n
		`, shape.project, shape.name, shape.children, issueKey, actor, base.Add(-time.Minute))
		seed(`
			select priority_members_recompute(keys, null, false), issue_resolved_recompute(keys, false)
			from (select array_agg(key) as keys from issues where project_key = $1) seeded
		`, shape.project)
	}, nil); err != nil {
		t.Fatalf("seed %s (issues and children): %v", shape.name, err)
	}

	// These fresh comments and asks have no dependent rows to restamp.
	exec("pause fixture scope scans and propagation to unseeded rows", `
		alter table artifacts disable trigger artifacts_scope_marks;
		alter table comments disable trigger comments_scope_marks, disable trigger zz_row_security_propagate;
		alter table asks disable trigger asks_scope_marks, disable trigger zz_row_security_propagate
	`)

	exec("documents", `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		select $1, $2,
		       case when n = 1 then 'spec' else 'doc-' || n end,
		       case when n = 1 then 'spec.md' else 'doc-' || n || '.md' end,
		       'doc', n = 1, $3::jsonb, $4
		from generate_series(1, $5) n
	`, issueKey, shape.project, actor, base, shape.docs)

	var deepestID string
	if err := tx.QueryRow(ctx, `
		select id::text from artifacts where issue_key = $1 and is_primary
	`, issueKey).Scan(&deepestID); err != nil {
		t.Fatalf("seed %s: read deepest doc id: %v", shape.name, err)
	}

	exec("batch version-derived fixture rows", `
		alter table artifact_versions disable trigger artifact_versions_question_revisions_written,
			disable trigger artifact_versions_document_search,
			disable trigger search_coverage_artifact_versions_rows,
			disable trigger zz_row_security_propagate
	`)
	exec("versions", `
		insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named, created_at)
		select a.id, v,
		       case when a.is_primary then $2 else '# Doc ' || a.slug || ' v' || v || E'\n' end,
		       'text/markdown',
		       jsonb_build_array($3::jsonb),
		       'Version ' || v,
		       v = 1,
		       $4::timestamptz + make_interval(secs => v - 1)
		from artifacts a
		cross join lateral generate_series(1, case when a.is_primary then $5 else 1 end) v
		where a.issue_key = $1
	`, issueKey, specMarkdown, actor, base, shape.deepestVersions)
	exec("write one question revision per new document", `
		select question_document_bump(a.id) from artifacts a where a.issue_key = $1
	`, issueKey)
	exec("write the new version revisions", `
		insert into question_version_revisions (artifact_id, number, weight)
		select v.artifact_id, v.number, 1
		from artifact_versions v join artifacts a on a.id = v.artifact_id
		where a.issue_key = $1
	`, issueKey)
	exec("write the newest search row for each document", `
		insert into document_search (artifact_id, number, created_at, search)
		select distinct on (v.artifact_id) v.artifact_id, v.number, v.created_at, v.search
		from artifact_versions v join artifacts a on a.id = v.artifact_id
		where a.issue_key = $1
		order by v.artifact_id, v.number desc
	`, issueKey)
	exec("refresh search coverage once for the new issue versions", `
		select public.search_coverage_issue_refresh($1) where not public.search_upkeep_has_switched()
	`, issueKey)
	exec("restore version projections", `
		set constraints task_progress_owe_versions immediate;
		alter table artifact_versions enable trigger artifact_versions_question_revisions_written,
			enable trigger artifact_versions_document_search,
			enable trigger search_coverage_artifact_versions_rows,
			enable trigger zz_row_security_propagate;
		set constraints task_progress_owe_versions deferred
	`)

	if shape.raceVersion995BeforeCut {
		exec("race version 995 timestamp", `
			update artifact_versions
			set created_at = $2
			where artifact_id = $1::uuid and number = 995
		`, deepestID, base.Add(989*time.Second+250*time.Millisecond))
	}

	exec("spec doc_updates", `
		insert into doc_updates (artifact_id, version, update, content_changed)
		values ($1::uuid, 1, $2, true)
	`, deepestID, specUpdate)
	specNodeID := issueKey + "/spec#b-r1"
	exec("spec requirement block", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'r1', $2, 'requirement', 'sha-r1', 'The issue read stays flat.', $3, $4)
	`, deepestID, specNodeID, shape.deepestVersions, base)

	exec("own comments", `
		insert into comments (issue_key, author, body, created_at)
		select $1, $2::jsonb, 'Own comment ' || n, $3
		from generate_series(1, $4) n
	`, issueKey, actor, base, shape.comments)

	exec("open asks", `
		with inserted as (
			insert into asks (issue_key, author, question, created_at)
			select $1, $2::jsonb, 'Open question ' || n || '?', $3
			from generate_series(1, $4) n
			returning id, question
		), numbered as (
			select id, question, row_number() over (order by id) as seq from inserted
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, seq, 'ask.opened', $2::jsonb,
		       jsonb_build_object('id', id::text, 'issue_key', $1, 'question', question, 'state', 'open', 'author', $2::jsonb),
		       false, $3
		from numbered
	`, issueKey, actor, base, shape.openAsks)
	exec("issue last_seq", `
		update issues set last_seq = $2 where key = $1
	`, issueKey, shape.openAsks)

	exec("backlinks", `
		with citing as (
			insert into comments (issue_key, author, body, created_at)
			select $1, $2::jsonb, 'See ' || $3 || ' #' || n, $4
			from generate_series(1, $5) n
			returning id
		)
		insert into refs (from_kind, from_id, to_kind, to_id)
		select 'comment', id::text, 'issue', $3 from citing
	`, hostKey, actor, issueKey, base, shape.backlinks)
	var citerID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, $2, 'citer', 'citer.md', 'doc', false, $3::jsonb, $4)
		returning id::text
	`, hostKey, shape.project, actor, base).Scan(&citerID); err != nil {
		t.Fatalf("seed %s (citer document): %v", shape.name, err)
	}
	exec("citer version", `
		insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named, created_at)
		values ($1::uuid, 1, $2, 'text/markdown', jsonb_build_array($3::jsonb), 'Version 1', true, $4)
	`, citerID, "See dispatch://"+issueKey+"/artifact/spec.\n", actor, base)
	exec("citer outgoing ref", `
		insert into refs (from_kind, from_id, to_kind, to_id)
		values ('artifact', $1, 'artifact', $2)
	`, citerID, issueKey+"/spec")

	exec("mark the new specification's issue threads", `
		select public.comment_list_mark_document($1::uuid, $2)
	`, deepestID, issueKey)

	exec("restore scope and propagation triggers", `
		set constraints all immediate;
		alter table asks enable always trigger asks_scope_marks, enable trigger zz_row_security_propagate;
		alter table comments enable always trigger comments_scope_marks, enable trigger zz_row_security_propagate;
		alter table artifacts enable always trigger artifacts_scope_marks
	`)

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed %s: %v", shape.name, err)
	}

	cut := base.Add(989*time.Second + 500*time.Millisecond)
	return seededCostIssue{
		shape:      shape,
		key:        issueKey,
		deepestID:  deepestID,
		citerID:    citerID,
		cutAtV990:  cut,
		cutRFC3339: cut.UTC().Format(time.RFC3339Nano),
	}
}

func sentStatementsSince(t *testing.T, sent *storetest.SentStatements, mark int) []storetest.SentStatement {
	t.Helper()
	if blind := sent.Blind(); len(blind) > 0 {
		t.Fatalf("SentStore was blind to %d event(s): %v", len(blind), blind)
	}
	all := sent.Statements()
	out := make([]storetest.SentStatement, 0, len(all)-mark)
	for _, stmt := range all[mark:] {
		sql := strings.TrimSpace(stmt.SQL)
		if sql == storetest.PoolPing || stmt.ConnectHook() {
			continue
		}
		out = append(out, stmt)
	}
	return out
}

func TestIssueReadCostDoesNotGrowWithTheIssue(t *testing.T) {
	t.Parallel()

	database := storetest.Open(t)
	single := storetest.SingleConnection(t, database)
	ctx := context.Background()
	if _, err := single.Pool.Exec(ctx, `alter table artifact_versions set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("disable autovacuum on artifact_versions: %v", err)
	}

	const specMarkdown = "# Spec\n\n:::requirement{#r1}\nThe issue read stays flat.\n:::\n"
	specUpdate := encodeRequirementDocUpdate(t, specMarkdown)

	shapes := []issueReadCostShape{
		{name: "small", project: "CSML", docs: 1, deepestVersions: 1, comments: 1, openAsks: 1, children: 1, backlinks: 1},
		{name: "medium", project: "CMED", docs: 100, deepestVersions: 100, comments: 100, openAsks: 100, children: 100, backlinks: 100},
		{name: "large", project: "CLRG", docs: 1000, deepestVersions: 1000, comments: 1000, openAsks: 1000, children: 1000, backlinks: 1000},
		{name: "deep", project: "CDEP", docs: 1, deepestVersions: 1000, comments: 1, openAsks: 1, children: 1, backlinks: 1},
		{name: "wide", project: "CWID", docs: 1000, deepestVersions: 1, comments: 1, openAsks: 1, children: 1, backlinks: 1},
	}
	raceShape := issueReadCostShape{
		name: "race", project: "CRAC", docs: 1, deepestVersions: 1000, comments: 1, openAsks: 1, children: 1, backlinks: 1,
		raceVersion995BeforeCut: true,
	}

	seeded := make([]seededCostIssue, len(shapes))
	byName := map[string]seededCostIssue{}
	for index, shape := range shapes {
		seeded[index] = seedCostShape(t, single.Pool, shape, specMarkdown, specUpdate)
		byName[shape.name] = seeded[index]
	}
	raceIssue := seedCostShape(t, single.Pool, raceShape, specMarkdown, specUpdate)

	if _, err := single.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze seeded shapes: %v", err)
	}

	singleHandler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store:         single,
		DocumentClock: clocktest.Held(),
	})
	_ = readArtifactVersionStats(t, single.Pool)

	t.Run("control count(*) exceeds bound", func(t *testing.T) {
		deep := byName["deep"]
		before := readArtifactVersionStats(t, single.Pool)
		var count int
		if err := single.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1::uuid`, deep.deepestID).Scan(&count); err != nil {
			t.Fatalf("control count(*): %v", err)
		}
		delta := readArtifactVersionStats(t, single.Pool).sub(before)
		t.Logf("control count(*) on deep (%d versions): idx_tup_read=%d table_rows=%d", count, delta.indexEntries, delta.tableRows)
		if count != 1000 {
			t.Fatalf("control count(*) = %d, want 1000", count)
		}
		if delta.indexEntries <= 2 && delta.tableRows <= 2 {
			t.Fatalf("control count(*) read idx_tup_read=%d table_rows=%d, want > 2 so counters distinguish a scan from a probe",
				delta.indexEntries, delta.tableRows)
		}
	})

	type costRow struct {
		name            string
		sizes           []string
		path            func(seededCostIssue) string
		maxVersionStats func(issue seededCostIssue, body []byte) (maxIdx, maxRows int64)
		checkResponse   func(t *testing.T, issue seededCostIssue, respHeader http.Header, body []byte)
	}

	expectedDownloadName := func(issue seededCostIssue, version int) string {
		if version >= issue.shape.deepestVersions {
			return "spec.md"
		}
		return fmt.Sprintf("spec-v%d.md", version)
	}
	checkVersionJSON := func(wantNumber int) func(*testing.T, seededCostIssue, http.Header, []byte) {
		return func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
			t.Helper()
			var decoded documents.ArtifactVersionTextForTest
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("%s: decode version JSON: %v", issue.shape.name, err)
			}
			if decoded.Number != wantNumber {
				t.Errorf("%s: answered version %d, want %d", issue.shape.name, decoded.Number, wantNumber)
			}
		}
	}
	checkVersionDownload := func(wantFilename func(seededCostIssue) string) func(*testing.T, seededCostIssue, http.Header, []byte) {
		return func(t *testing.T, issue seededCostIssue, header http.Header, _ []byte) {
			t.Helper()
			want := documents.AttachmentDispositionForTest(wantFilename(issue))
			if got := header.Get("Content-Disposition"); got != want {
				t.Errorf("%s: Content-Disposition = %q, want %q", issue.shape.name, got, want)
			}
		}
	}

	perDocBound := func(issue seededCostIssue, _ []byte) (int64, int64) {
		return int64(issue.shape.docs), int64(issue.shape.docs)
	}
	zeroVersionBound := func(seededCostIssue, []byte) (int64, int64) {
		return 0, 0
	}
	oneDocBound := func(seededCostIssue, []byte) (int64, int64) {
		return 1, 1
	}
	listedDocsBound := func(_ seededCostIssue, body []byte) (int64, int64) {
		var listed struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(body, &listed)
		n := int64(len(listed.Items))
		return n, n
	}
	presentVersionBound := func(seededCostIssue, []byte) (int64, int64) {
		return 2, 2
	}

	rows := []costRow{
		{
			name: "v1 issue read",
			path: func(in seededCostIssue) string { return "/api/v1/issues/" + in.key },
		},
		{
			name:            "v2 issue read",
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key },
			maxVersionStats: perDocBound,
		},
		{
			name:            "v2 issue read exclude=artifacts",
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key + "?exclude=artifacts" },
			maxVersionStats: zeroVersionBound,
		},
		{
			name: "v1 coverage",
			path: func(in seededCostIssue) string { return "/api/v1/issues/" + in.key + "/coverage" },
			checkResponse: func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
				t.Helper()
				var cov displaymodel.IssueCoverage
				if err := json.Unmarshal(body, &cov); err != nil {
					t.Fatalf("%s: decode coverage: %v", issue.shape.name, err)
				}
				if len(cov.Requirements) != 1 || cov.Requirements[0].BlockID != "r1" {
					t.Errorf("%s: coverage requirements = %+v, want [r1]", issue.shape.name, cov.Requirements)
				}
			},
		},
		{
			name:            "v2 artifact row",
			path:            func(in seededCostIssue) string { return "/api/v2/artifacts/" + in.deepestID },
			maxVersionStats: oneDocBound,
		},
		{
			name:            "v2 issue artifact list",
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key + "/artifacts" },
			maxVersionStats: listedDocsBound,
		},
		{
			name:  "v2 project artifact list include=text,blocks",
			sizes: []string{"medium", "large", "wide"},
			path: func(in seededCostIssue) string {
				return "/api/v2/projects/" + in.shape.project + "/artifacts?include=text,blocks&limit=20"
			},
			checkResponse: func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
				t.Helper()
				var listed struct {
					Items []map[string]json.RawMessage `json:"items"`
				}
				if err := json.Unmarshal(body, &listed); err != nil {
					t.Fatalf("%s: decode the project's documents: %v", issue.shape.name, err)
				}
				if len(listed.Items) != 20 {
					t.Fatalf("%s: the page lists %d documents, want 20", issue.shape.name, len(listed.Items))
				}
				for index, item := range listed.Items {
					if item["markdown"] == nil || item["blocks"] == nil {
						t.Fatalf("%s: listed document %d carries no markdown or no blocks", issue.shape.name, index)
					}
				}
			},
		},
		{
			name: "v2 outgoing references",
			path: func(in seededCostIssue) string {
				return "/api/v2/artifacts/" + in.citerID + "/references?direction=out"
			},
			maxVersionStats: oneDocBound,
			checkResponse: func(t *testing.T, issue seededCostIssue, _ http.Header, body []byte) {
				t.Helper()
				var listed struct {
					Items []struct {
						Kind     string          `json:"kind"`
						ToID     string          `json:"to_id"`
						Artifact json.RawMessage `json:"artifact"`
					} `json:"items"`
				}
				if err := json.Unmarshal(body, &listed); err != nil {
					t.Fatalf("%s: decode outgoing references: %v", issue.shape.name, err)
				}
				if len(listed.Items) != 1 || listed.Items[0].Kind != "artifact" || listed.Items[0].ToID != issue.key+"/spec" {
					t.Fatalf("%s: outgoing references = %+v, want one edge to %s/spec", issue.shape.name, listed.Items, issue.key)
				}
				var row map[string]json.RawMessage
				if err := json.Unmarshal(listed.Items[0].Artifact, &row); err != nil {
					t.Fatalf("%s: decode cited artifact row: %v", issue.shape.name, err)
				}
				facts := apitest.NewestVersionFactsOf(t, row)
				if facts.Count == nil || *facts.Count != issue.shape.deepestVersions {
					t.Errorf("%s: cited artifact version_count = %v, want %d", issue.shape.name, facts.Count, issue.shape.deepestVersions)
				}
				if facts.Number == nil || *facts.Number != issue.shape.deepestVersions {
					t.Errorf("%s: cited artifact latest_version = %v, want %d", issue.shape.name, facts.Number, issue.shape.deepestVersions)
				}
			},
		},
		{
			name:            "v1 version 1 JSON",
			path:            func(in seededCostIssue) string { return "/api/v1/artifacts/" + in.deepestID + "/versions/1" },
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(1),
		},
		{
			name: "v1 version 1 download",
			path: func(in seededCostIssue) string {
				return "/api/v1/artifacts/" + in.deepestID + "/versions/1?download=true"
			},
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 1) }),
		},
		{
			name:            "v2 version 1 JSON",
			path:            func(in seededCostIssue) string { return "/api/v2/artifacts/" + in.deepestID + "/versions/1" },
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(1),
		},
		{
			name: "v2 version 1 download",
			path: func(in seededCostIssue) string {
				return "/api/v2/artifacts/" + in.deepestID + "/versions/1?download=true"
			},
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 1) }),
		},
		{
			name:            "v1 version 990 JSON",
			sizes:           []string{"large", "deep"},
			path:            func(in seededCostIssue) string { return "/api/v1/artifacts/" + in.deepestID + "/versions/990" },
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(990),
		},
		{
			name:  "v1 version 990 download",
			sizes: []string{"large", "deep"},
			path: func(in seededCostIssue) string {
				return "/api/v1/artifacts/" + in.deepestID + "/versions/990?download=true"
			},
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 990) }),
		},
		{
			name:            "v2 version 990 JSON",
			sizes:           []string{"large", "deep"},
			path:            func(in seededCostIssue) string { return "/api/v2/artifacts/" + in.deepestID + "/versions/990" },
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionJSON(990),
		},
		{
			name:  "v2 version 990 download",
			sizes: []string{"large", "deep"},
			path: func(in seededCostIssue) string {
				return "/api/v2/artifacts/" + in.deepestID + "/versions/990?download=true"
			},
			maxVersionStats: presentVersionBound,
			checkResponse:   checkVersionDownload(func(in seededCostIssue) string { return expectedDownloadName(in, 990) }),
		},
	}

	for _, member := range []string{
		"blocks", "comment_count", "open_asks", "children", "progress",
		"design_gates", "reach", "referenced_by_count", "legion", "pull_request", "approval_gate", "conversation_nodes",
	} {
		member := member
		rows = append(rows, costRow{
			name:            "v2 issue read include=" + member,
			path:            func(in seededCostIssue) string { return "/api/v2/issues/" + in.key + "?include=" + member },
			maxVersionStats: perDocBound,
		})
	}

	type singleMeasure struct {
		stats  artifactVersionStats
		header http.Header
		body   []byte
	}
	measuredStats := map[string]map[string]singleMeasure{}
	resolveIssues := func(names []string) []seededCostIssue {
		if len(names) == 0 {
			return seeded
		}
		out := make([]seededCostIssue, 0, len(names))
		for _, name := range names {
			out = append(out, byName[name])
		}
		return out
	}

	for _, row := range rows {
		measuredStats[row.name] = map[string]singleMeasure{}
		for _, issue := range resolveIssues(row.sizes) {
			before := readArtifactVersionStats(t, single.Pool)
			resp := apitest.DispatchRequest(t, singleHandler, http.MethodGet, row.path(issue), nil, "alice")
			delta := readArtifactVersionStats(t, single.Pool).sub(before)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s on %s (SingleConnection): status=%d body=%s", row.name, issue.shape.name, resp.Code, resp.Body.String())
			}
			measuredStats[row.name][issue.shape.name] = singleMeasure{
				stats:  delta,
				header: resp.Header().Clone(),
				body:   append([]byte(nil), resp.Body.Bytes()...),
			}
		}
	}

	type cutCase struct {
		name         string
		issue        seededCostIssue
		version      int
		download     bool
		maxIdx       int64
		maxRows      int64
		wantFilename string
	}
	deep := byName["deep"]
	cutCases := []cutCase{
		{
			name:     "v1 version 990 JSON at cut",
			issue:    deep,
			version:  990,
			download: false,
			maxIdx:   2 + 11,
			maxRows:  2 + 11,
		},
		{
			name:         "v1 version 990 download at cut",
			issue:        deep,
			version:      990,
			download:     true,
			maxIdx:       2 + 11,
			maxRows:      2 + 11,
			wantFilename: "spec.md",
		},
		{
			name:     "v1 version 1 JSON at cut",
			issue:    deep,
			version:  1,
			download: false,
			maxIdx:   2 + 1,
			maxRows:  2 + 1,
		},
		{
			name:         "v1 version 1 download at cut",
			issue:        deep,
			version:      1,
			download:     true,
			maxIdx:       2 + 1,
			maxRows:      2 + 1,
			wantFilename: "spec-v1.md",
		},
		{
			name:         "v1 version 990 download at cut (race: version 995 before cut)",
			issue:        raceIssue,
			version:      990,
			download:     true,
			maxIdx:       2 + 11,
			maxRows:      2 + 11,
			wantFilename: "spec-v990.md",
		},
	}
	cutPath := func(c cutCase) string {
		q := url.Values{}
		q.Set("as_of", c.issue.cutRFC3339)
		if c.download {
			q.Set("download", "true")
		}
		return fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?%s", c.issue.deepestID, c.version, q.Encode())
	}
	cutMeasures := make([]singleMeasure, len(cutCases))
	for index, tc := range cutCases {
		before := readArtifactVersionStats(t, single.Pool)
		resp := apitest.DispatchRequest(t, singleHandler, http.MethodGet, cutPath(tc), nil, "alice")
		delta := readArtifactVersionStats(t, single.Pool).sub(before)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s (SingleConnection): status=%d body=%s", tc.name, resp.Code, resp.Body.String())
		}
		cutMeasures[index] = singleMeasure{
			stats:  delta,
			header: resp.Header().Clone(),
			body:   append([]byte(nil), resp.Body.Bytes()...),
		}
	}

	sent := &storetest.SentStatements{}
	sentStore := storetest.SentStore(t, database, sent)
	sentHandler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store:         sentStore,
		DocumentClock: clocktest.Held(),
	})
	if warm := apitest.DispatchRequest(t, sentHandler, http.MethodGet, "/api/v1/issues/"+byName["small"].key, nil, "alice"); warm.Code != http.StatusOK {
		t.Fatalf("warm-up read on SentStore: status=%d body=%s", warm.Code, warm.Body.String())
	}

	for _, row := range rows {
		row := row
		t.Run(row.name, func(t *testing.T) {
			issues := resolveIssues(row.sizes)
			var baselineCount int
			var baselineSize string
			for index, issue := range issues {
				mark := len(sent.Statements())
				resp := apitest.DispatchRequest(t, sentHandler, http.MethodGet, row.path(issue), nil, "alice")
				stmts := sentStatementsSince(t, sent, mark)
				if resp.Code != http.StatusOK {
					t.Fatalf("%s on %s: status=%d body=%s", row.name, issue.shape.name, resp.Code, resp.Body.String())
				}
				m := measuredStats[row.name][issue.shape.name]
				t.Logf("%-36s size=%-6s stmts=%-2d idx_tup_read=%-5d table_rows=%-5d",
					row.name, issue.shape.name, len(stmts), m.stats.indexEntries, m.stats.tableRows)

				if index == 0 {
					baselineCount = len(stmts)
					baselineSize = issue.shape.name
				} else if len(stmts) != baselineCount {
					t.Errorf("%s: statement count grew across sizes: %s=%d, %s=%d",
						row.name, baselineSize, baselineCount, issue.shape.name, len(stmts))
				}

				if row.maxVersionStats != nil {
					maxIdx, maxRows := row.maxVersionStats(issue, m.body)
					if m.stats.indexEntries > maxIdx || m.stats.tableRows > maxRows {
						t.Errorf("%s on %s: artifact_versions idx_tup_read=%d (max %d), table_rows=%d (max %d)",
							row.name, issue.shape.name, m.stats.indexEntries, maxIdx, m.stats.tableRows, maxRows)
					}
				}

				if row.checkResponse != nil {
					row.checkResponse(t, issue, m.header, m.body)
				}
			}
		})
	}

	for index, tc := range cutCases {
		index, tc := index, tc
		t.Run(tc.name, func(t *testing.T) {
			mark := len(sent.Statements())
			resp := apitest.DispatchRequest(t, sentHandler, http.MethodGet, cutPath(tc), nil, "alice")
			stmts := sentStatementsSince(t, sent, mark)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", tc.name, resp.Code, resp.Body.String())
			}
			m := cutMeasures[index]
			t.Logf("%-62s stmts=%-2d idx_tup_read=%-5d table_rows=%-5d",
				tc.name, len(stmts), m.stats.indexEntries, m.stats.tableRows)
			if m.stats.indexEntries > tc.maxIdx || m.stats.tableRows > tc.maxRows {
				t.Errorf("%s: artifact_versions idx_tup_read=%d (max %d), table_rows=%d (max %d)",
					tc.name, m.stats.indexEntries, tc.maxIdx, m.stats.tableRows, tc.maxRows)
			}
			if tc.download {
				want := documents.AttachmentDispositionForTest(tc.wantFilename)
				if got := m.header.Get("Content-Disposition"); got != want {
					t.Errorf("%s: Content-Disposition = %q, want %q", tc.name, got, want)
				}
			} else {
				checkVersionJSON(tc.version)(t, tc.issue, m.header, m.body)
			}
		})
	}
}

func TestTheBootReadReadsNoMoreDocumentsOfALargerIssue(t *testing.T) {
	t.Parallel()

	single := storetest.SingleConnection(t, storetest.Open(t))
	const maxDocumentRows = 10
	const smallDocuments, largeDocuments = 20, 1000
	forms := []struct {
		name          string
		roleDocuments bool
		small, large  string
	}{
		{name: "with the three documents", roleDocuments: true, small: "BOOT-1", large: "BOOT-2"},
		{name: "with a spec alone", small: "BOOT-3", large: "BOOT-4"},
	}

	apitest.SeedExec(t, single, "leave the counters to the reads", `alter table artifacts set (autovacuum_enabled = false)`)
	apitest.SeedExec(t, single, "the projects", `
		insert into projects (key, name, default_assignee) values ('BOOT', 'Boot', 'alice'), ('HIDE', 'Hide', 'alice')`)
	apitest.SeedExec(t, single, "the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'BOOT-' || n, 'BOOT', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, 4) n`)
	for _, form := range forms {
		for key, documents := range map[string]int{form.small: smallDocuments, form.large: largeDocuments} {
			apitest.SeedExec(t, single, "the documents of "+key, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
				select $1, 'BOOT', named.slug, named.slug, 'doc', named.slug = 'spec', named.role, '{"kind":"user","id":"alice"}'
				from (
					select 'spec' as slug, null as role
					union all
					select slug, role from (values ('verification-md', 'verification'), ('plan-md', 'plan'), ('decisions-md', 'decisions')) d (slug, role) where $3
					union all
					select 'doc-' || n, null from generate_series(case when $3 then 5 else 2 end, $2::int) n
				) named`, key, documents, form.roleDocuments)
		}
	}
	apitest.SeedExec(t, single, "the planner's statistics", `analyze`)

	for _, private := range []bool{false, true} {
		statement := "no private project"
		if private {
			statement = "another project private"
			apitest.SeedExec(t, single, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)
		}
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: single, DocumentClock: clocktest.Held()})
		read := func(key string) int64 {
			t.Helper()
			before := documentRowsRead(t, single.Pool)
			if resp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?exclude=artifacts", nil, "alice"); resp.Code != http.StatusOK {
				t.Fatalf("the boot read of %s with %s: status=%d body=%s", key, statement, resp.Code, resp.Body.String())
			}
			return documentRowsRead(t, single.Pool) - before
		}
		read(forms[0].small)
		for _, form := range forms {
			small, large := read(form.small), read(form.large)
			t.Logf("%s, %s: %d document rows at %d documents, %d at %d", form.name, statement, small, smallDocuments, large, largeDocuments)
			if small < 1 || small > maxDocumentRows || large != small {
				t.Errorf("%s, %s: the boot read reads %d document rows of an issue with %d documents and %d with %d, want one count from 1 to %d for both",
					form.name, statement, small, smallDocuments, large, largeDocuments, maxDocumentRows)
			}
		}
	}
}
