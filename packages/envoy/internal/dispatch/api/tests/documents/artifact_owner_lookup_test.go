//go:build testhooks

package documents_test

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const artifactOwners, artifactsEach = 300, 10

func seedOwnersArtifacts(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "the projects", `
		insert into projects (key, name, default_assignee)
		select 'P' || n, 'Project ' || n, 'alice' from generate_series(1, $1::int) n`, artifactOwners)
	apitest.SeedExec(t, database, "an issue in each project", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'P' || n || '-1', 'P' || n, 1, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, $1::int) n`, artifactOwners)
	apitest.SeedExec(t, database, "the artifacts of each issue, project and conversation", `
		insert into artifacts (issue_key, project_key, session_id, slug, name, kind, created_by)
		select owner.issue_key, owner.project_key, owner.session_id, 'note-' || held || '-md', 'note-' || held || '.md', 'file',
		       '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::int) n
		cross join lateral (values
			('P' || n || '-1', 'P' || n, null),
			(null, 'P' || n, null),
			(null, null, 'session-' || n)) owner(issue_key, project_key, session_id)
		cross join generate_series(1, $2::int) held`, artifactOwners, artifactsEach)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "analyze artifacts"); err != nil {
		t.Fatalf("analyze the seeded artifacts: %v", err)
	}
}

func requireReadsOneOwner(t *testing.T, database *store.Store, statement explaintest.Statement, artifacts int) {
	t.Helper()
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, t.Context(), database.Pool, statement, mode, "json")
		reads := 0
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation != "artifacts" {
				continue
			}
			reads++
			if read.Node.Type == "Seq Scan" || read.RowsRead > float64(artifacts) {
				t.Errorf("under %s: %s, want an index read of no more than the owner's %d:\n%s\n%s",
					mode, read, artifacts, statement.SQL, plan)
			}
		}
		if reads == 0 {
			t.Errorf("under %s the plan reads no artifacts:\n%s\n%s", mode, statement.SQL, plan)
		}
	}
}

func TestAnUploadsLookupsReadOnlyTheirOwnersArtifacts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const largeProjectsArtifacts = 2000
	apitest.SeedExec(t, database, "a project of many artifacts", `
		insert into projects (key, name, default_assignee) values ('LARGE', 'Large', 'alice')`)
	apitest.SeedExec(t, database, "its artifacts", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		select 'LARGE', 'note-' || held || '-md', 'note-' || held || '.md', 'file', '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::int) held`, largeProjectsArtifacts)
	seedOwnersArtifacts(t, database)

	issue := "P7-1"
	for _, owner := range []struct {
		name      string
		target    core.ArtifactTarget
		artifacts int
	}{
		{"issue", core.ArtifactTarget{IssueKey: &issue}, artifactsEach},
		{"project", core.ArtifactTarget{Project: "P7"}, artifactsEach},
		{"project of many artifacts", core.ArtifactTarget{Project: "LARGE"}, largeProjectsArtifacts},
		{"conversation", core.ArtifactTarget{Session: "session-7"}, artifactsEach},
	} {
		t.Run(owner.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the upload's transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			upload := &explaintest.RecordedTx{Tx: tx}
			if _, err := core.LookupArtifactByNameOrSlug(ctx, upload, owner.target, "note-3.md"); err != nil {
				t.Fatalf("look up an artifact of the owner by its name: %v", err)
			}
			if slug, err := core.ServerNextArtifactSlugForTest(&core.Server{}, ctx, upload, owner.target, "new.md", nil); err != nil || slug != "new-md" {
				t.Fatalf("the slug of a new artifact = %q, %v; want new-md", slug, err)
			}
			if len(upload.Sent) != 2 {
				t.Fatalf("the two lookups sent %d statements, want one each: %v", len(upload.Sent), upload.Sent)
			}
			for _, statement := range upload.Sent {
				requireReadsOneOwner(t, database, statement, owner.artifacts)
			}
		})
	}
}

func TestAProjectsUnlinkedListReadsOnlyItsOwnArtifacts(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCrossRankRig(t, nil)
	seedOwnersArtifacts(t, rig.Db)
	apitest.SeedExec(t, rig.Db, "a deleted artifact of the project", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from artifacts where ref_key = 'P7/note-3-md'`)

	for _, list := range []struct {
		name, query string
		deleted     bool
		artifacts   int
	}{
		{"without the deleted", "", false, artifactsEach - 1},
		{"with the deleted", "&include_deleted=true", true, artifactsEach},
	} {
		t.Run(list.name, func(t *testing.T) {
			ctx := t.Context()
			target := "/api/v1/projects/P7/artifacts?unlinked=true" + list.query
			response := <-rig.Send(ctx, target, http.MethodGet, target, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			var listed []string
			for _, artifact := range apitest.DecodeBody[[]model.Artifact](t, response) {
				listed = append(listed, artifact.ID)
			}
			rows, err := rig.Db.Pool.Query(ctx, `
				select id::text from artifacts
				where project_key = 'P7' and issue_key is null
				and ($1 or not exists (select 1 from artifact_deletions d where d.artifact_id = artifacts.id and d.deleted_at is not null))
				order by created_at, id`, list.deleted)
			if err != nil {
				t.Fatalf("read the project's artifacts of no issue: %v", err)
			}
			held, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the project's artifacts of no issue: %v", err)
			}
			if len(held) != list.artifacts || !slices.Equal(listed, held) {
				t.Errorf("GET %s = %v, want the project's %d artifacts of no issue %v", target, listed, list.artifacts, held)
			}

			var statements []explaintest.Statement
			for _, sent := range rig.Trace.Of(target) {
				if strings.Contains(sent.SQL, "where project_key = $1 and not is_primary") {
					statements = append(statements, explaintest.Statement{SQL: sent.SQL, Args: sent.Args})
				}
			}
			if len(statements) != 1 {
				t.Fatalf("GET %s sent %d list statements, want 1: %v", target, len(statements), rig.Trace.Of(target))
			}
			requireReadsOneOwner(t, rig.Db, statements[0], artifactsEach)
		})
	}
}

type uploadOwner struct {
	name, key string
	target    core.ArtifactTarget
}

type uploadAnswer struct {
	found   string
	deleted bool
	next    string
}

func TestAnUploadsLookupsAnswerAsTheOwnerExpressionDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedExec(t, database, "the projects", `
		insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice'), ('OTHER', 'Other', 'alice')`)
	apitest.SeedExec(t, database, "the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'TEST-' || n, 'TEST', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 2) n`)
	apitest.SeedExec(t, database, "the same artifacts for each kind of owner", `
		insert into artifacts (issue_key, project_key, session_id, slug, name, kind, created_by, created_at)
		select owner.issue_key, owner.project_key, owner.session_id, held.slug, held.name, 'file', '{"kind":"user","id":"alice"}',
		       timestamptz '2025-01-01T00:00:00Z' + held.n * interval '1 day'
		from (values ('TEST-1', 'TEST', null), (null, 'TEST', null), (null, null, $1::text)) owner(issue_key, project_key, session_id)
		cross join (values
			(1, 'notes-md-2', 'notes-md'),
			(2, 'notes-md', 'notes.md'),
			(3, 'agenda-md', 'minutes.md'),
			(4, 'old-md', 'old.md')) held(n, slug, name)
		order by held.n`, apitest.AgentSession)
	apitest.SeedExec(t, database, "the deletions", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', 1 from artifacts where slug = 'old-md'`)
	apitest.SeedExec(t, database, "the artifacts of one owner alone", `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values
			('TEST-1', 'TEST', 'spec-md', 'spec.md', 'file', '{"kind":"user","id":"alice"}'),
			('TEST-1', 'TEST', 'draft-md', 'draft.md', 'file', '{"kind":"user","id":"alice"}'),
			(null, 'TEST', 'runbook-md', 'runbook.md', 'file', '{"kind":"user","id":"alice"}')`)
	apitest.SeedExec(t, database, "a move to another issue under another slug", `
		update artifacts set issue_key = 'TEST-2', slug = 'moved-md', name = 'moved.md' where ref_key = 'TEST-1/draft-md'`)
	apitest.SeedExec(t, database, "two artifacts of one name, the newer stored first", `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		select owner.issue_key, 'TEST', held.slug, 'report.md', 'file', '{"kind":"user","id":"alice"}', held.created_at
		from (values ('TEST-1'), (null)) owner(issue_key)
		cross join (values
			(1, 'newer-report-md', timestamptz '2026-01-02T00:00:00Z'),
			(2, 'older-report-md', timestamptz '2026-01-01T00:00:00Z')) held(n, slug, created_at)
		order by held.n`)

	issue := func(name, key string) uploadOwner {
		return uploadOwner{name, key, core.ArtifactTarget{IssueKey: &key}}
	}
	project := func(name, key string) uploadOwner {
		return uploadOwner{name, key, core.ArtifactTarget{Project: key}}
	}
	conversation := func(name, session string) uploadOwner {
		return uploadOwner{name, "agent/" + session, core.ArtifactTarget{Session: session}}
	}
	check := func(owner uploadOwner, name, reference string, want uploadAnswer) {
		t.Run(owner.name+"/"+name, func(t *testing.T) {
			requireUploadAnswer(t, database, owner, reference, want)
		})
	}

	for _, owner := range []uploadOwner{
		issue("issue", "TEST-1"),
		project("project", "TEST"),
		conversation("conversation", apitest.AgentSession),
	} {
		check(owner, "a name", "notes.md", uploadAnswer{found: "notes-md", next: "notes-md-3"})
		check(owner, "a slug before an older artifact's name", "notes-md", uploadAnswer{found: "notes-md", next: "notes-md-3"})
		check(owner, "a name under another slug", "minutes.md", uploadAnswer{found: "agenda-md", next: "minutes-md"})
		check(owner, "a slug under another name", "agenda.md", uploadAnswer{next: "agenda-md-2"})
		check(owner, "a deleted artifact", "old.md", uploadAnswer{found: "old-md", deleted: true, next: "old-md-2"})
		check(owner, "a name of nothing", "absent.md", uploadAnswer{next: "absent-md"})
	}

	check(issue("issue", "TEST-1"), "its own artifact beside its project's key", "spec.md", uploadAnswer{found: "spec-md", next: "spec-md-2"})
	check(project("project", "TEST"), "an artifact of its issue", "spec.md", uploadAnswer{next: "spec-md"})
	check(issue("another issue", "TEST-2"), "an artifact of the first issue", "spec.md", uploadAnswer{next: "spec-md"})
	check(project("project", "TEST"), "its own artifact", "runbook.md", uploadAnswer{found: "runbook-md", next: "runbook-md-2"})
	check(issue("issue", "TEST-1"), "an artifact of its project", "runbook.md", uploadAnswer{next: "runbook-md"})
	check(issue("issue", "TEST-1"), "an artifact that moved away", "draft.md", uploadAnswer{next: "draft-md"})
	check(issue("another issue", "TEST-2"), "an artifact that moved here", "moved.md", uploadAnswer{found: "moved-md", next: "moved-md-2"})
	check(project("another project", "OTHER"), "an artifact of the first project", "notes.md", uploadAnswer{next: "notes-md"})
	check(issue("an unknown issue", "TEST-9"), "a name", "notes.md", uploadAnswer{next: "notes-md"})
	check(project("an unknown project", "NONE"), "a name", "notes.md", uploadAnswer{next: "notes-md"})
	check(conversation("an unknown conversation", "unknown"), "a name", "notes.md", uploadAnswer{next: "notes-md"})
	for _, owner := range []uploadOwner{issue("issue", "TEST-1"), project("project", "TEST")} {
		check(owner, "the older of two of one name", "report.md", uploadAnswer{found: "older-report-md", next: "report-md"})
	}

	t.Run("project/a slug held by an issue of the project's own key", func(t *testing.T) {
		apitest.SeedExec(t, database, "an issue whose key is its project's", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('TEST', 'TEST', 3, 'Issue 3', '{"kind":"user","id":"alice"}', 'U3')`)
		apitest.SeedExec(t, database, "that issue's artifact", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('TEST', 'TEST', 'glossary-md', 'glossary.md', 'file', '{"kind":"user","id":"alice"}')`)
		next, err := core.ServerNextArtifactSlugForTest(&core.Server{}, t.Context(), database.Pool, core.ArtifactTarget{Project: "TEST"}, "glossary.md", nil)
		if err != nil || next != "glossary-md-2" {
			t.Errorf("the slug of a new artifact beside TEST/glossary-md = %q, %v; want glossary-md-2", next, err)
		}
	})
}

func requireUploadAnswer(t *testing.T, database *store.Store, owner uploadOwner, reference string, want uploadAnswer) {
	t.Helper()
	ctx := t.Context()
	const ofOwner = ` where coalesce(issue_key, project_key, 'agent/' || session_id) = $1`
	refKey, wantErr := "", pgx.ErrNoRows
	if want.found != "" {
		refKey, wantErr = owner.key+"/"+want.found, nil
	}
	expressed, expressedErr := docs.ScanArtifact(database.Pool.QueryRow(ctx,
		`select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+ofOwner+
			` and $2 in (name, slug) order by slug = $2 desc, created_at, id limit 1`, owner.key, reference))
	found, foundErr := core.LookupArtifactByNameOrSlug(ctx, database.Pool, owner.target, reference)
	for _, answer := range []struct {
		by       string
		artifact model.Artifact
		err      error
	}{
		{"the owner expression", expressed, expressedErr},
		{"the upload's lookup", found, foundErr},
	} {
		if answer.artifact.RefKey != refKey || (answer.artifact.DeletedAt != nil) != want.deleted || !errors.Is(answer.err, wantErr) {
			t.Errorf("%q by %s = %q (deleted at %v), %v; want %q (deleted: %t), %v",
				reference, answer.by, answer.artifact.RefKey, answer.artifact.DeletedAt, answer.err, refKey, want.deleted, wantErr)
		}
	}
	if !reflect.DeepEqual(found, expressed) {
		t.Errorf("%q by the upload's lookup = %+v\nby the owner expression = %+v", reference, found, expressed)
	}

	next, err := core.ServerNextArtifactSlugForTest(&core.Server{}, ctx, database.Pool, owner.target, reference, nil)
	if err != nil || next != want.next {
		t.Errorf("the slug of a new artifact %q = %q, %v; want %q", reference, next, err, want.next)
	}
	for _, slug := range []string{model.ArtifactSlug(reference), want.next} {
		var taken bool
		if err := database.Pool.QueryRow(ctx, `select exists(select 1 from artifacts`+ofOwner+` and slug = $2)`, owner.key, slug).Scan(&taken); err != nil {
			t.Fatalf("ask by the owner expression whether %s is taken: %v", slug, err)
		}
		if taken != (slug != want.next) {
			t.Errorf("%s is taken by the owner expression = %t, want %t", slug, taken, slug != want.next)
		}
	}
}
