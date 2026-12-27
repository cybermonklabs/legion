// Package sample is the verdict's own fixture: one test that passes, one that fails through the
// EDITCOST-EXPECTED marker a test of new behaviour prints before the assertion the base fails,
// one that fails without it, one that skips, one that panics, a benchmark that reports B/op,
// allocs/op and a custom metric, and a TestMain that can fail the package after its tests pass.
// The verdict's fixtures under scripts/edit-cost-job/verdict/testdata/
// are captured from runs of this package, each with the command written beside it in the
// verdict's test.
//
// The package sits under testdata, which ./... never builds, so its failing and panicking samples
// run only when a command names this directory.
package sample

import (
	"os"
	"strings"
	"testing"
)

// TestMain fails the package after its tests when EDITCOST_SAMPLE_FAIL_AFTER is 1, as a package
// whose TestMain reports a leaked service or an undeclared write fails after its named tests pass.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 && os.Getenv("EDITCOST_SAMPLE_FAIL_AFTER") == "1" {
		code = 1
	}
	os.Exit(code)
}

// expected prints the marker the Job's tests of new behaviour print before the row the base
// fails on, so the verdict can tell an expected base failure from any other one.
func expected(t *testing.T, check, row string) {
	t.Helper()
	t.Logf("EDITCOST-EXPECTED %s %s", check, row)
}

func TestSamplePasses(t *testing.T) {
	t.Parallel()
	if got := strings.Repeat("a", 3); got != "aaa" {
		t.Fatalf("Repeat wrote %q", got)
	}
}

func TestSampleFailsNamed(t *testing.T) {
	t.Parallel()
	expected(t, "c-edit-cost", "the sample's named row")
	t.Fatalf("the sample's named row: want 1, got 2")
}

func TestSampleFailsOther(t *testing.T) {
	t.Parallel()
	t.Fatalf("the sample failed for another reason: want 1, got 2")
}

func TestSampleSkips(t *testing.T) {
	t.Parallel()
	t.Skip("the sample skips: DISPATCH_TEST_DATABASE_URL is unset")
}

func TestSamplePanics(t *testing.T) {
	t.Parallel()
	expected(t, "c-edit-cost", "the sample's panicking row")
	var rows []string
	_ = rows[1]
}

// BenchmarkSample reports a custom metric beside -benchmem's columns, as BenchmarkAgentEdit
// reports markdown-bytes beside B/op, and takes the row names and the two markdown lengths of
// BenchmarkAgentEdit's fixtures (101,112 and 1,048,360 bytes), so the captured fixture drives the
// verdict's bound arithmetic as well as its reading of the rows.
func BenchmarkSample(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{{"100KiB", 101112}, {"1MiB", 1048360}} {
		markdown := strings.Repeat("x", size.bytes)
		// copies is what the row allocates: a cold edit pays for its load and its render beside
		// the edit, so cold less load and render is one copy, as warm is.
		for _, row := range []struct {
			name   string
			copies int
		}{{"warm", 1}, {"cold", 3}, {"load", 1}, {"render", 1}} {
			b.Run("size="+size.name+"/"+row.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					for range row.copies {
						sink = strings.Clone(markdown)
					}
				}
				b.ReportMetric(float64(len(markdown)), "markdown-bytes")
			})
		}
	}
}

var sink string
