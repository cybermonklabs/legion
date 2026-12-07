package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestStoredOrderExportReadsADeltaVersionThroughTheSQLAccessor drives stored_order_export in
// loadtest/cluster/cluster.sh against a migrated Dispatch database holding a delta version
// (markdown IS NULL, its form row in artifact_version_forms with text_form = 2), a whole version,
// and a file version.
//
// Every reader of version text in Go and SQL under packages/envoy, the load test included, goes
// through the accessor. A query that reads artifact_versions.markdown with
// `markdown is not null` silently returns no row for a delta version and leaves version-<n>.md out
// of the stored-order mismatch evidence with no error.
func TestStoredOrderExportReadsADeltaVersionThroughTheSQLAccessor(t *testing.T) {
	t.Parallel()
	for _, bin := range []string{"bash", "base64", "curl", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("required tool %q not on PATH: %v", bin, err)
		}
	}

	ctx := context.Background()
	s := openMigratedTestStore(t, latestVersion)

	var artifactID string
	if err := s.Pool.QueryRow(ctx, `
		with p as (insert into projects (key, name, default_assignee) values ('SOEX', 'Stored order export', 'alice@d.example') returning key),
		i as (insert into issues (key, project_key, number, title, created_by, rank)
		      select 'SOEX-1', key, 1, 'Spec', '{"kind":"user","id":"alice"}', 'U' from p returning key),
		a as (insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		      select key, 'SOEX', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id)
		select id::text from a
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed artifact: %v", err)
	}

	wholeText := "# Version two\n\nwhole body\n"
	deltaText := "# Version one\n\ndelta body — 日本語\n"
	deltaBytes := []byte(deltaText)
	deltaSum := sha256.Sum256(deltaBytes)
	deltaJSON, err := json.Marshal([]any{deltaText})
	if err != nil {
		t.Fatalf("marshal delta: %v", err)
	}

	// Version 2: whole row (delta base for version 1), with its form row.
	if _, err := s.Pool.Exec(ctx, `
		with v as (
			insert into artifact_versions (artifact_id, number, markdown, authors, named)
			values ($1::uuid, 2, $2, '[]'::jsonb, false)
			returning id)
		insert into artifact_version_forms (version_id, schema_version) select id, 1 from v
	`, artifactID, wholeText); err != nil {
		t.Fatalf("insert whole version 2: %v", err)
	}
	// Version 1: delta row against version 2 (markdown is NULL, its form row's text_form = 2).
	if _, err := s.Pool.Exec(ctx, `
		with v as (
			insert into artifact_versions (artifact_id, number, markdown, authors, named)
			values ($1::uuid, 1, null, '[]'::jsonb, false)
			returning id)
		insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version)
		select id, 2, 2, $2::jsonb, $3, $4, 1 from v
	`, artifactID, string(deltaJSON), deltaSum[:], len(deltaBytes)); err != nil {
		t.Fatalf("insert delta version 1: %v", err)
	}
	// Version 3: file row (no markdown and no form row; must produce no version-3.md).
	fileSum := sha256.Sum256([]byte("raw"))
	if _, err := s.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, size, mime, sha256, authors, named)
		values ($1::uuid, 3, $2, 3, 'text/plain', $3, '[]'::jsonb, false)
	`, artifactID, []byte("raw"), fmt.Sprintf("%x", fileSum)); err != nil {
		t.Fatalf("insert file version 3: %v", err)
	}

	// Serve SQL statements that stored_order_export passes to stored_order_psql directly against
	// this test's migrated Postgres pool, formatting rows as psql tuples-only unaligned output.
	sqlServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadRequest)
			return
		}
		var stmts []string
		if err := json.Unmarshal(body, &stmts); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var out bytes.Buffer
		for _, stmt := range stmts {
			trimmed := strings.TrimSpace(stmt)
			if trimmed == "" || strings.HasPrefix(trimmed, `\`) {
				continue
			}
			rows, qErr := s.Pool.Query(r.Context(), trimmed)
			if qErr != nil {
				http.Error(w, qErr.Error(), http.StatusInternalServerError)
				return
			}
			for rows.Next() {
				vals, vErr := rows.Values()
				if vErr != nil {
					rows.Close()
					http.Error(w, vErr.Error(), http.StatusInternalServerError)
					return
				}
				cols := make([]string, len(vals))
				for i, v := range vals {
					switch x := v.(type) {
					case nil:
						cols[i] = ""
					case []byte:
						cols[i] = string(x)
					default:
						cols[i] = fmt.Sprint(x)
					}
				}
				out.WriteString(strings.Join(cols, "|"))
				out.WriteByte('\n')
			}
			if rowsErr := rows.Err(); rowsErr != nil {
				rows.Close()
				http.Error(w, rowsErr.Error(), http.StatusInternalServerError)
				return
			}
			rows.Close()
		}
		_, _ = w.Write(out.Bytes())
	}))
	defer sqlServer.Close()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	clusterScript := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "loadtest", "cluster", "cluster.sh"))
	if _, err := os.Stat(clusterScript); err != nil {
		t.Fatalf("locate cluster.sh at %s: %v", clusterScript, err)
	}

	outDir := filepath.Join(t.TempDir(), "export")
	bashScript := `
set -euo pipefail
source "$1"
stored_order_csv() { :; }
stored_order_psql() {
  local _seconds=$1 out=$2 _db=$3
  shift 3
  local payload
  payload=$(jq -nc '$ARGS.positional' --args "$@")
  local code
  code=$(curl -sS -o "$out" -w '%{http_code}' -H 'Content-Type: application/json' --data-binary "$payload" "$SQL_BRIDGE_URL") || return 1
  if [ "$code" != "200" ]; then
    cp "$out" "$out.err"
    : >"$out"
    return 1
  fi
}
stored_order_export "$2" "$3" $((EPOCHSECONDS + 60)) "2026-01-01T00:00:00Z" "dispatch_seed" 1 2 3
`
	cmd := exec.CommandContext(ctx, "bash", "-c", bashScript, "stored-order-test", clusterScript, artifactID, outDir)
	cmd.Env = append(os.Environ(), "SQL_BRIDGE_URL="+sqlServer.URL)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("stored_order_export failed: %v\nstdout: %s\nstderr: %s", err, stdout.String(), stderr.String())
	}

	var report struct {
		Artifact string   `json:"artifact"`
		Versions []int    `json:"versions"`
		Error    []string `json:"error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode stored_order_export output %q: %v", stdout.String(), err)
	}
	if len(report.Error) > 0 {
		t.Errorf("stored_order_export reported errors: %v", report.Error)
	}
	if !slices.Equal(report.Versions, []int{1, 2}) {
		t.Errorf("stored_order_export exported versions %v, want [1 2] (delta version 1 and whole version 2; file version 3 omitted)", report.Versions)
	}

	gotDelta, err := os.ReadFile(filepath.Join(outDir, "version-1.md"))
	if err != nil {
		t.Errorf("delta version-1.md missing from export: %v", err)
	} else if string(gotDelta) != deltaText {
		t.Errorf("version-1.md = %q, want %q", string(gotDelta), deltaText)
	}

	gotWhole, err := os.ReadFile(filepath.Join(outDir, "version-2.md"))
	if err != nil {
		t.Errorf("whole version-2.md missing from export: %v", err)
	} else if string(gotWhole) != wholeText {
		t.Errorf("version-2.md = %q, want %q", string(gotWhole), wholeText)
	}

	if _, err := os.Stat(filepath.Join(outDir, "version-3.md")); !os.IsNotExist(err) {
		t.Errorf("file version-3.md should not be exported (stat err = %v)", err)
	}
}
