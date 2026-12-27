package docs

import (
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

const rowGroupsGuardChildEnv = "DOCS_TEST_ROW_GROUPS_GUARD_CASE"

func TestRowGroupsGuard(t *testing.T) {
	var ran atomic.Int32
	row := func(t *testing.T) { ran.Add(1) }
	leaf := func(t *testing.T, rows rowRunner) { rows.run(t, "row", row) }
	inner := func(t *testing.T, rows rowRunner) { rows.within(t, "inner", leaf) }
	tests := []struct {
		name        string
		listed      []string
		run         string
		wantFailure string
		wantRows    int32
		wantSkip    bool
		body        func(*testing.T, rowRunner)
	}{
		{
			name:        "renamed_group",
			listed:      []string{"outer/inner/row"},
			wantFailure: "no group lists a row below",
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outers", inner)
			},
		},
		{
			name:        "removed_group",
			listed:      []string{"outer/inner/row"},
			wantFailure: "which the body does not declare",
			body:        func(t *testing.T, rows rowRunner) {},
		},
		{
			name:        "renamed_nested_group",
			listed:      []string{"outer/inner/row"},
			wantFailure: "no group lists a row below",
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.within(t, "inners", leaf)
				})
			},
		},
		{
			name:        "removed_nested_group",
			listed:      []string{"outer/inner/row"},
			wantFailure: "which the body does not declare",
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {})
			},
		},
		{
			name:        "unknown_group",
			wantFailure: "no group lists a row below",
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "unknown", leaf)
			},
		},
		{
			name:        "unknown_nested_group",
			listed:      []string{"outer/row"},
			wantFailure: "no group lists a row below",
			wantRows:    1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					leaf(t, rows)
					rows.within(t, "unknown", leaf)
				})
			},
		},
		{
			name:        "missing_row",
			listed:      []string{"row"},
			wantFailure: "which the body does not declare",
			body:        func(t *testing.T, rows rowRunner) {},
		},
		{
			name:        "missing_nested_row",
			listed:      []string{"outer/inner/row"},
			wantFailure: "which the body does not declare",
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {})
				})
			},
		},
		{
			name:        "unowned_row",
			wantFailure: "is in no group",
			body:        leaf,
		},
		{
			name:        "duplicate_owner",
			listed:      []string{"other/row"},
			wantFailure: "is in the groups of",
			body:        func(t *testing.T, rows rowRunner) {},
		},
		{
			name:     "nested_rows",
			listed:   []string{"outer/inner/row"},
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", inner)
			},
		},
		{
			name:     "parallel_nested_rows",
			listed:   []string{"outer/inner/row"},
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					t.Parallel()
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {
						t.Parallel()
						rows.run(t, "row", func(t *testing.T) {
							t.Parallel()
							row(t)
						})
					})
				})
			},
		},
		{
			name:     "another_owner",
			listed:   []string{"row"},
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				leaf(t, rows)
				rows.within(t, "other", func(t *testing.T, rows rowRunner) {
					t.Fatal("another owner's callback ran")
				})
			},
		},
		{
			name:     "filtered_group",
			listed:   []string{"kept", "outer/inner/row"},
			run:      "/^kept$",
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				rows.run(t, "kept", row)
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					t.Fatal("filtered callback ran")
				})
			},
		},
		{
			name:     "filtered_nested_group",
			listed:   []string{"outer/kept", "outer/inner/deeper/row"},
			run:      "/^outer$/^kept$",
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.run(t, "kept", row)
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {
						t.Fatal("filtered callback ran")
					})
				})
			},
		},
		{
			name:     "filtered_row",
			listed:   []string{"outer/inner/first", "outer/inner/second"},
			run:      "/^outer$/^inner$/^first$",
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {
						rows.run(t, "first", row)
						rows.run(t, "second", row)
					})
				})
			},
		},
		{
			name:     "skipped_test",
			listed:   []string{"outer/inner/row"},
			wantSkip: true,
			body:     func(t *testing.T, rows rowRunner) { t.Skip("test unavailable") },
		},
		{
			name:     "skipped_group",
			listed:   []string{"outer/inner/row"},
			wantSkip: true,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					t.Skip("group unavailable")
				})
			},
		},
		{
			name:     "skipped_nested_group",
			listed:   []string{"outer/inner/deeper/row"},
			wantSkip: true,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {
						t.Skip("group unavailable")
					})
				})
			},
		},
		{
			name:     "skipped_ancestor_after_child",
			listed:   []string{"outer/inner/row", "outer/inner/missing"},
			wantRows: 1,
			wantSkip: true,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					inner(t, rows)
					t.Skip("group unavailable after its child")
				})
			},
		},
		{
			name:        "filtered_sibling_does_not_hide_missing_group",
			listed:      []string{"outer/kept", "outer/inner/deeper/row", "outer/missing/row"},
			run:         "/^outer$/^kept$",
			wantFailure: "which the body does not declare",
			wantRows:    1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.run(t, "kept", row)
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {
						t.Fatal("filtered callback ran")
					})
				})
			},
		},
		{
			name:        "skipped_sibling_does_not_hide_missing_group",
			listed:      []string{"outer/inner/row", "outer/missing/row"},
			wantFailure: "which the body does not declare",
			wantSkip:    true,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					rows.within(t, "inner", func(t *testing.T, rows rowRunner) {
						t.Skip("group unavailable")
					})
				})
			},
		},
		{
			name:     "slashed_group_name",
			listed:   []string{"outer/inner/row"},
			wantRows: 1,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer/inner", leaf)
			},
		},
		{
			name:        "renamed_to_another_owners_group",
			listed:      []string{"outer/inner/row"},
			wantFailure: "which the body does not declare",
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "other", func(t *testing.T, rows rowRunner) {
					t.Fatal("another owner's callback ran")
				})
			},
		},
		{
			name:     "skipped_group_cleanup",
			listed:   []string{"outer/inner/row"},
			wantSkip: true,
			body: func(t *testing.T, rows rowRunner) {
				rows.within(t, "outer", func(t *testing.T, rows rowRunner) {
					t.Cleanup(func() { t.Skip("group unavailable during cleanup") })
				})
			},
		},
	}
	if child := os.Getenv(rowGroupsGuardChildEnv); child != "" {
		for _, tc := range tests {
			if tc.name != child {
				continue
			}
			t.Cleanup(func() {
				if got := ran.Load(); got != tc.wantRows {
					t.Errorf("ran %d rows, want %d", got, tc.wantRows)
				}
			})
			rows := rowGroups{t.Name(): tc.listed, "another test": {"other/row"}}.runner(t)
			tc.body(t, rows)
			return
		}
		t.Fatalf("unknown row-groups guard case %q", child)
	}
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), executable, "-test.run=^TestRowGroupsGuard$"+tc.run, "-test.v", "-test.count=1", "-test.timeout=20s")
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				switch key {
				case rowGroupsGuardChildEnv, "TEST_SHARD_INDEX", "TEST_TOTAL_SHARDS", "TEST_SHARD_STATUS_FILE":
					continue
				}
				command.Env = append(command.Env, entry)
			}
			command.Env = append(command.Env, rowGroupsGuardChildEnv+"="+tc.name)
			output, err := command.CombinedOutput()
			text := string(output)
			if tc.wantFailure == "" {
				if err != nil {
					t.Fatalf("guard rejected the body: %v\n%s", err, text)
				}
			} else if err == nil || !strings.Contains(text, tc.wantFailure) {
				t.Fatalf("guard failure = %v, want %q\n%s", err, tc.wantFailure, text)
			}
			if strings.Contains(text, "ran ") {
				t.Fatalf("row execution count failed:\n%s", text)
			}
			if skipped := strings.Contains(text, "--- SKIP:"); skipped != tc.wantSkip {
				t.Fatalf("skipped = %v, want %v\n%s", skipped, tc.wantSkip, text)
			}
		})
	}
}
