package api

// Scratch renderer for INFRA-4847 R9's production read of the issue listing at a cut, the AFTER
// set. Never committed to the pull request (rendered on a throwaway branch): it writes the
// statement GET /api/v1/issues?as_of=<cut>&limit=250 sends on this head, bound to the cut
// (asof.Bind) with every argument inlined as a literal, as one SQL file per project scenario that
// INFRA's controller can run (SELECT and EXPLAIN only). It copies the before-set renderer with the
// same cuts, arguments and page, so the after-set compares against the before-set apples to apples.
// It prints each file between markers so a remote --go run can capture it, and also writes the
// files when ZZ_OUT_DIR names a directory.

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func zzListingLiteral(t *testing.T, value any) string {
	t.Helper()
	switch v := value.(type) {
	case string:
		return "'" + strings.ReplaceAll(v, "'", "''") + "'::text"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return fmt.Sprint(v)
	case *time.Time:
		if v == nil {
			return "null::timestamptz"
		}
		return "'" + v.UTC().Format(time.RFC3339Nano) + "'::timestamptz"
	case []string:
		if len(v) == 0 {
			return "'{}'::text[]"
		}
		quoted := make([]string, len(v))
		for i, s := range v {
			quoted[i] = "'" + strings.ReplaceAll(s, "'", "''") + "'"
		}
		return "array[" + strings.Join(quoted, ", ") + "]::text[]"
	case []int16:
		if len(v) == 0 {
			return "'{}'::int2[]"
		}
		parts := make([]string, len(v))
		for i, n := range v {
			parts[i] = fmt.Sprint(n)
		}
		return "array[" + strings.Join(parts, ", ") + "]::int2[]"
	default:
		t.Fatalf("no literal for %T", value)
		return ""
	}
}

func zzInline(t *testing.T, sql string, arguments []any) string {
	t.Helper()
	for index := len(arguments); index >= 1; index-- {
		pattern := regexp.MustCompile(`\$` + fmt.Sprint(index) + `\b`)
		literal := zzListingLiteral(t, arguments[index-1])
		sql = pattern.ReplaceAllLiteralString(sql, literal)
	}
	if regexp.MustCompile(`\$[0-9]+\b`).MatchString(sql) {
		t.Fatalf("a placeholder is left after inlining %d arguments", len(arguments))
	}
	return sql
}

func TestZZRenderINFRA4847ListingAtCut(t *testing.T) {
	out := os.Getenv("ZZ_OUT_DIR")
	cuts := []string{"2026-12-17T22:00:00Z", "2026-12-11T22:00:00Z", "2026-11-20T00:00:00Z"}
	statuses := parseStatusFilter(nil)
	labels, err := normalizeLabels(nil, labelFilterLimit)
	if err != nil {
		t.Fatal(err)
	}
	labelsFrom, labelsTo := labelFoldMap(labels)
	priorities, unsetPriority, err := parsePriorityFilter(nil)
	if err != nil {
		t.Fatal(err)
	}
	advances, noAdvances, anyAdvances, err := parseAdvancesFilter(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct{ name, project string }{{"infra", "INFRA"}, {"all-projects", ""}} {
		// The arguments in the order listIssues builds them, then the page's limit and offset.
		arguments := []any{scenario.project, statuses, "", store.MicrosecondCeiling(nil), labels, false, priorities, unsetPriority,
			store.MicrosecondCeiling(nil), store.MicrosecondCeiling(nil), advances, noAdvances, anyAdvances, false, false,
			labelsFrom, labelsTo, 250, 0}
		var b strings.Builder
		fmt.Fprintf(&b, "-- INFRA-4847 R9: the issue listing at a cut, GET /api/v1/issues?as_of=<cut>&limit=250")
		if scenario.project != "" {
			fmt.Fprintf(&b, "&project=%s", scenario.project)
		}
		fmt.Fprintf(&b, ", as the head of legion/INFRA-4847.listing-at-cut sends it (listIssuesPageQueryAtCut bound by asof.Bind).\n")
		fmt.Fprintf(&b, "-- Read-only: EXPLAIN only, one transaction, no psql commands and no settings.\n")
		for index, raw := range cuts {
			cut, err := asof.ParseCut(raw)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := asof.Bind(listIssuesPageQueryAtCut, cut)
			if err != nil {
				t.Fatalf("bind at %s: %v", raw, err)
			}
			if index == 0 {
				fmt.Fprintf(&b, "\n-- generic plan at %s\nexplain (generic_plan) %s;\n", raw, strings.TrimSpace(bound))
			}
			fmt.Fprintf(&b, "\n-- cut %s\nexplain (analyze, buffers, settings) %s;\n", raw, strings.TrimSpace(zzInline(t, bound, arguments)))
		}
		name := "r9-listing-after-" + scenario.name + ".sql"
		fmt.Printf("@@@@BEGIN %s\n%s\n@@@@END %s\n", name, b.String(), name)
		if out != "" {
			if err := os.WriteFile(out+"/"+name, []byte(b.String()), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("wrote %s/%s (%d bytes)", out, name, b.Len())
		}
	}
}
