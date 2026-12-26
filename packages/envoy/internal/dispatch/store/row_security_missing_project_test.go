package store

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestMissingHeldProjectStaysOutsideProjectAcrossPublicAndPrivateCreation(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{"public", "private"} {
		t.Run("later_"+visibility+"_project", func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			ctx := context.Background()
			plant(t, database, "projects", map[string]any{"key": "ALPHA"})
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
				values ('broker-alpha', 'ALPHA', true, '{}')`)

			request, err := OpenRequestPool(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(request.Close)

			unplacedID := uuid.NewString()
			brokerID := uuid.NewString()
			spoofID := uuid.NewString()

			writerCtx := WithViewer(ctx, Viewer{Sees: []string{"ALPHA"}, Person: "carol", HeldTo: "BRK", Open: true})
			if _, err := request.Exec(writerCtx, `insert into messages (id, target, author, body) values ($1, 'person:carol', '{"kind":"user","id":"carol"}', 'before BRK existed')`, unplacedID); err != nil {
				t.Fatalf("insert unplaced message under nonexistent held project: %v", err)
			}
			if _, err := request.Exec(writerCtx, `insert into messages (id, target, author, body) values ($1, 'person:carol', '{"kind":"session","id":"broker-alpha"}', 'broker session fallback')`, brokerID); err != nil {
				t.Fatalf("insert broker-session message under nonexistent held project: %v", err)
			}

			// Spoofing control: an INSERT naming writer_origin = 'missing-project' for an existing project ALPHA is ignored.
			alphaWriterCtx := WithViewer(ctx, Viewer{Sees: []string{"ALPHA"}, Person: "carol", HeldTo: "ALPHA", Open: true})
			if _, err := request.Exec(alphaWriterCtx, `insert into messages (id, target, author, body, writer_origin) values ($1, 'person:carol', '{"kind":"user","id":"carol"}', 'spoof attempt', 'missing-project')`, spoofID); err != nil {
				t.Fatalf("insert spoofing control: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, spoofID),
				`{"project_key":"ALPHA","owner":null,"parties":null,"writer_project":"ALPHA","writer_recorded":true,"writer_decides":true,"writer_origin":"credential"}`)

			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, unplacedID),
				`{"project_key":null,"owner":"person:carol","parties":["person:carol"],"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, brokerID),
				`{"project_key":"ALPHA","owner":null,"parties":null,"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)

			// Now create BRK with the tested visibility.
			changeRow(t, database, fmt.Sprintf(`insert into projects (key, name, default_assignee, visibility) values ('BRK', 'Broker', 'alice@example.com', '%s')`, visibility))

			// Stored-vs-computed key comparison finds no difference after BRK is created.
			requireRowSecurityExpectedKeys(t, database, []string{"messages"})

			// Control: comparison without the stored writer_origin reports both rows.
			expectedSQL, err := RowSecurityExpectedKeys(RowSecurityClasses, "messages")
			if err != nil {
				t.Fatal(err)
			}
			withoutOriginSQL := strings.Replace(expectedSQL, ", t.writer_origin)", ", null::text)", 1)
			if withoutOriginSQL == expectedSQL {
				t.Fatal("control failed to strip t.writer_origin from RowSecurityExpectedKeys")
			}
			for _, tc := range []struct {
				name, id, wantStored, wantControl string
			}{
				{"no-project row", unplacedID, "", "BRK"},
				{"broker-session fallback row", brokerID, "ALPHA", "BRK"},
			} {
				var stored, computed string
				if err := database.Pool.QueryRow(ctx, `select coalesce(t.project_key, ''), coalesce(k.key_project_key, '')
					from public.messages t cross join lateral (`+withoutOriginSQL+`) k where t.id = $1::uuid`, tc.id).Scan(&stored, &computed); err != nil {
					t.Fatalf("control query for %s: %v", tc.name, err)
				}
				if stored != tc.wantStored || computed != tc.wantControl {
					t.Fatalf("control for %s: stored=%q computed=%q, want %q vs %q", tc.name, stored, computed, tc.wantStored, tc.wantControl)
				}
			}

			if err := database.FillKeys(ctx, discardLog); err != nil {
				t.Fatalf("FillKeys after BRK creation: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, unplacedID),
				`{"project_key":null,"owner":"person:carol","parties":["person:carol"],"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, brokerID),
				`{"project_key":"ALPHA","owner":null,"parties":null,"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)

			// Access rules while the row remains unplaced: full member outsider reads it; limited party reads it; limited non-party does not.
			readCount := func(viewer Viewer, id string) int {
				t.Helper()
				var n int
				if err := request.QueryRow(WithViewer(ctx, viewer), `select count(*) from messages where id = $1`, id).Scan(&n); err != nil {
					t.Fatalf("read message %s as %+v: %v", id, viewer, err)
				}
				return n
			}
			outsiderFull := Viewer{Sees: []string{"ALPHA"}, Person: "dave", Open: true}
			limitedNonParty := Viewer{Sees: []string{"ALPHA"}, Person: "dave", Open: false}
			limitedParty := Viewer{Sees: []string{"ALPHA"}, Person: "carol", Open: false}
			if got := readCount(outsiderFull, unplacedID); got != 1 {
				t.Fatalf("full member outsider read count = %d, want 1", got)
			}
			if got := readCount(limitedParty, unplacedID); got != 1 {
				t.Fatalf("limited party read count = %d, want 1", got)
			}
			if got := readCount(limitedNonParty, unplacedID); got != 0 {
				t.Fatalf("limited non-party read count = %d, want 0", got)
			}

			// A later replacing write of the same row by the same BRK credential decides again and now places it in BRK.
			afterBRKCtx := WithViewer(ctx, Viewer{Sees: []string{"ALPHA", "BRK"}, Person: "carol", HeldTo: "BRK", Open: true})
			if _, err := request.Exec(afterBRKCtx, `update messages set body = 'after BRK existed', edited_at = now() where id = $1`, unplacedID); err != nil {
				t.Fatalf("replacing update after BRK creation: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, unplacedID),
				`{"project_key":"BRK","owner":null,"parties":null,"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"credential"}`)
			requireRowSecurityExpectedKeys(t, database, []string{"messages"})

			if visibility == "private" {
				if got := readCount(outsiderFull, unplacedID); got != 0 {
					t.Fatalf("outsider full member still read row after replacing write into private BRK: count=%d, want 0", got)
				}
				if got := readCount(Viewer{Sees: []string{"ALPHA", "BRK"}, Person: "carol", Open: true}, unplacedID); got != 1 {
					t.Fatalf("authorized BRK member read count = %d, want 1", got)
				}
			} else {
				if got := readCount(Viewer{Sees: []string{"ALPHA", "BRK"}, Person: "dave", Open: true}, unplacedID); got != 1 {
					t.Fatalf("full member read count on public BRK = %d, want 1", got)
				}
			}
		})
	}
}

var (
	deleteProjectsPattern = regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?(?:"?public"?\.)?"?projects"?(?:\s|$|;)`)
	updateProjectsPattern = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?(?:"?public"?\.)?"?projects"?(?:\s+[a-z_][a-z0-9_]*)?\s+set\b([^;]+)`)
	assignKeyPattern      = regexp.MustCompile(`(?is)(?:^|,)\s*"?key"?\s*=`)
)

func projectLifecycleViolations(text string) []string {
	var hits []string
	if match := deleteProjectsPattern.FindString(text); match != "" {
		hits = append(hits, "delete projects: "+strings.Join(strings.Fields(match), " "))
	}
	for _, match := range updateProjectsPattern.FindAllStringSubmatch(text, -1) {
		setClause := match[1]
		if idx := strings.Index(strings.ToLower(setClause), " where "); idx >= 0 {
			setClause = setClause[:idx]
		}
		if idx := strings.Index(strings.ToLower(setClause), " from "); idx >= 0 {
			setClause = setClause[:idx]
		}
		if idx := strings.Index(strings.ToLower(setClause), " returning "); idx >= 0 {
			setClause = setClause[:idx]
		}
		if assignKeyPattern.MatchString(setClause) {
			hits = append(hits, "update projects.key: "+strings.Join(strings.Fields(match[0]), " "))
		}
	}
	return hits
}

func TestServerCodeNeitherDeletesAProjectNorChangesItsKey(t *testing.T) {
	t.Parallel()
	// Failing controls: synthetic statements that delete a project or rename projects.key must be caught.
	for _, control := range []struct {
		name, sql string
	}{
		{"delete project", `delete from projects where key = $1`},
		{"delete public project", `DELETE FROM ONLY public.projects WHERE key = 'OLD'`},
		{"update project key directly", `update projects set key = $2 where key = $1`},
		{"update aliased project key after another column", `update public.projects p set name = $1, "key" = $2 where p.key = $3`},
	} {
		if hits := projectLifecycleViolations(control.sql); len(hits) == 0 {
			t.Fatalf("control %q was not caught by projectLifecycleViolations", control.name)
		}
	}
	// Passing control: ordinary project updates (visibility, owner, next_number) must not trigger.
	if hits := projectLifecycleViolations(`update projects set visibility = 'private', owner = $2 where key = $1`); len(hits) != 0 {
		t.Fatalf("benign project update falsely triggered: %v", hits)
	}

	envoyRoot := filepath.Join("..", "..", "..")
	roots := []string{
		filepath.Join(envoyRoot, "cmd", "dispatch"),
		filepath.Join(envoyRoot, "internal", "dispatch"),
	}
	var violations []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			name := entry.Name()
			if strings.HasSuffix(name, "_test.go") {
				return nil
			}
			switch {
			case strings.HasSuffix(name, ".go"):
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, path, nil, 0)
				if err != nil {
					return fmt.Errorf("parse %s: %w", path, err)
				}
				ast.Inspect(file, func(node ast.Node) bool {
					lit, ok := node.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						return true
					}
					value, err := strconv.Unquote(lit.Value)
					if err != nil {
						return true
					}
					for _, hit := range projectLifecycleViolations(value) {
						pos := fset.Position(lit.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d: %s", path, pos.Line, hit))
					}
					return true
				})
			case strings.HasSuffix(name, ".sql"):
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				for _, hit := range projectLifecycleViolations(string(data)) {
					violations = append(violations, fmt.Sprintf("%s: %s", path, hit))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	slices.Sort(violations)
	if len(violations) != 0 {
		t.Fatalf("server code deletes a project or changes projects.key:\n%s", strings.Join(violations, "\n"))
	}
}
