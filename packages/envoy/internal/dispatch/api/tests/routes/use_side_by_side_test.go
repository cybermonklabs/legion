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
  insert into public.search_upkeep_window_slots as s (slot, touched)
  select distinct taken.slot, 1
  from pg_catalog.unnest(p_slots) as taken (slot)
  where taken.slot is not null and not exists (
    select from public.search_upkeep_window_slots held
    where held.slot = taken.slot and held.xmin = pg_catalog.pg_current_xact_id()::xid
  )
  order by taken.slot
  on conflict (slot) do update set touched = s.touched + 2;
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
	clip := func(text string, most int) string { return text[:min(len(text), most)] }
	for _, use := range []struct {
		name, head string
		before     bool
		args       []string
	}{
		{"wrong input", base, false, []string{"--route", "PATCH /api/v2/issues/{key}", "--subject", subject("wrong.json", "GET /api/v2/askz")}},
		{"planted", head, false, []string{"--route", "PATCH /api/v2/issues/{key}"}},
		{"planted, the tool before the repairs", head, true, []string{"--route", "PATCH /api/v2/issues/{key}"}},
		{"one commit", base, false, []string{"--route", "PATCH /api/v2/issues/{key}", "--route", "PATCH /api/v2/artifacts/{id}", "--route", "POST /api/v2/artifacts/{id}/edits",
			"--route", "POST /api/v2/artifacts/{id}/versions", "--subject", subject("asks.json", "PATCH /api/v2/issues/{key}")}},
	} {
		t.Run(use.name, func(t *testing.T) {
			by := tool
			if use.before {
				old := filepath.Join(work, "old")
				must(root, "git", "worktree", "add", "--detach", old, "HEAD^")
				by = filepath.Join(work, "oldtool")
				must(filepath.Join(old, "packages", "envoy"), "go", "build", "-o", by, "./cmd/dispatch-side-by-side")
			}
			out := filepath.Join(work, "out "+use.name)
			said, exit := command(t, work, by, append([]string{"--base", base, "--head", use.head, "--out", out, "--database-url", testpg.URL(t)}, use.args...)...)
			lines := strings.Split(strings.TrimSpace(said), "\n")
			report, _ := os.ReadFile(filepath.Join(out, "report.md"))
			var tally, rules, heads []string
			tallied := false
			for _, line := range strings.Split(string(report), "\n") {
				if strings.HasPrefix(line, "## ") {
					tallied = strings.HasPrefix(line, "## Differences by where")
				}
				switch {
				case tallied && strings.HasPrefix(line, "- "):
					tally = append(tally, clip(line, 160))
				case strings.HasPrefix(line, "**") || strings.HasPrefix(line, "Subject"):
					heads = append(heads, clip(line, 140))
				case strings.Contains(line, "at the requests"):
					rules = append(rules, clip(line, 110)+" ... "+line[max(0, len(line)-60):])
				}
			}
			evidence, _ := os.ReadFile(filepath.Join(out, "differing.jsonl"))
			t.Errorf("EXIT %d, %d lines of evidence\nLAST: %s\nHEADS\n%s\nTALLY\n%s\nRULES (%d)\n%s", exit, strings.Count(string(evidence), "\n"),
				clip(lines[len(lines)-1], 400), strings.Join(heads[:min(len(heads), 3)], "\n"), strings.Join(tally[:min(len(tally), 5)], "\n"), len(rules), strings.Join(rules[:min(len(rules), 4)], "\n"))
		})
	}
}
