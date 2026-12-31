//go:build testhooks

package routes_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

const plantUp = `create or replace function public.search_upkeep_touch_slots(p_slots int[]) returns void
language plpgsql as $$
begin
  with locked as materialized (
    select s.slot from public.search_upkeep_window_slots s where s.slot = any(p_slots)
      and s.xmin <> pg_catalog.pg_current_xact_id()::xid
    order by s.slot for no key update
  )
  update public.search_upkeep_window_slots s set touched = s.touched + 2
  from locked where s.slot = locked.slot;
end $$;
`

func TestUseTheSideBySideCommand(t *testing.T) {
	command := func(t *testing.T, dir, name string, args ...string) (string, int) {
		t.Helper()
		made := exec.Command(name, args...)
		made.Dir, made.Env = dir, append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		out, _ := made.CombinedOutput()
		return string(out), made.ProcessState.ExitCode()
	}
	must := func(dir, name string, args ...string) string {
		out, exit := command(t, dir, name, args...)
		if exit != 0 {
			t.Fatalf("%s %q: exit %d: %s", name, args, exit, out)
		}
		return strings.TrimSpace(out)
	}
	work := t.TempDir()
	root := must(".", "git", "rev-parse", "--show-toplevel")
	tool, base, head := filepath.Join(work, "tool"), filepath.Join(work, "base"), filepath.Join(work, "head")
	must(filepath.Join(root, "packages", "envoy"), "go", "build", "-o", tool, "./cmd/dispatch-side-by-side")
	for _, tree := range []string{base, head} {
		must(root, "git", "worktree", "add", "--detach", tree, "HEAD")
	}
	const plant = "packages/envoy/internal/dispatch/store/migrations/20261231235900_planted_slots"
	for name, text := range map[string]string{plant + ".up.sql": plantUp, plant + ".down.sql": "select 1;\n"} {
		if err := os.WriteFile(filepath.Join(head, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(head, "git", "add", ".")
	must(head, "git", "-c", "commit.gpgsign=false", "commit", "-q", "--no-verify", "-m", "plant")
	subject := func(name, route string) string {
		path := filepath.Join(work, name)
		if err := os.WriteFile(path, []byte(`{"name":"asks","routes":["`+route+`"],"tables":["asks"]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, use := range []struct {
		name, head string
		args       []string
	}{
		{"wrong input", base, []string{"--route", "PATCH /api/v2/issues/{key}", "--subject", subject("wrong.json", "GET /api/v2/askz")}},
		{"one commit", base, []string{"--route", "PATCH *", "--route", "PUT *", "--subject", subject("asks.json", "ANY /api/v2/asks/{id}")}},
		{"planted", head, []string{"--route", "PATCH /api/v2/issues/{key}"}},
	} {
		t.Run(use.name, func(t *testing.T) {
			out := filepath.Join(work, "out "+use.name)
			said, exit := command(t, work, tool, append([]string{"--base", base, "--head", use.head, "--out", out, "--database-url", testpg.URL(t)}, use.args...)...)
			lines := strings.Split(strings.TrimSpace(said), "\n")
			report, _ := os.ReadFile(filepath.Join(out, "report.md"))
			var kept []string
			for _, line := range strings.Split(string(report), "\n") {
				if strings.HasPrefix(line, "**") || strings.Contains(line, "at the requests") || strings.HasPrefix(line, "Subject") || strings.Contains(line, "search_upkeep_window_slots") {
					kept = append(kept, line[:min(len(line), 260)])
				}
			}
			evidence, _ := os.ReadFile(filepath.Join(out, "differing.jsonl"))
			t.Errorf("EXIT %d, %d lines of evidence\nLAST: %s\n%s", exit, strings.Count(string(evidence), "\n"),
				strings.Join(lines[max(0, len(lines)-2):], "\n")[:min(900, len(strings.Join(lines[max(0, len(lines)-2):], "\n")))], strings.Join(kept[:min(len(kept), 6)], "\n"))
		})
	}
}
