package mergebot

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

func TestParallel(t *testing.T) {
	t.Parallel()
}

func TestParallelUnderAnotherName(tt *testing.T) {
	tt.Parallel()
}

// TestSerialWithAReason has a doc comment above its marker.
//
//nolint:paralleltest // it sets the package variable mode.
func TestSerialWithAReason(t *testing.T) {
	mode = "serial"
	t.Run("subtest", func(t *testing.T) {
		t.Parallel()
	})
}

//nolint:paralleltest,staticcheck // it sets the package variable mode.
func TestSerialWithAReasonBesideAnotherLinter(t *testing.T) {
	mode = "serial"
}

//nolint:paralleltest // it sets the package variable mode.
func TestSerialWithAnUnnamedParameter(*testing.T) {
	mode = "serial"
}

func TestSetenvWithAReason(t *testing.T) {
	// Not parallel: t.Setenv of HOME.
	t.Setenv("HOME", "/nowhere")
}

func TestChdirWithAReason(t *testing.T) {
	// Not parallel: t.Chdir.
	t.Chdir(os.TempDir())
}

func TestSerial(t *testing.T) { // want `^paralleltest: TestSerial neither calls t\.Parallel\(\) nor states why it runs alone`
	mode = "serial"
}

func TestWithAnUnnamedParameter(*testing.T) { // want `^paralleltest: TestWithAnUnnamedParameter neither calls t\.Parallel\(\)`
	mode = "serial"
}

//nolint:paralleltest
func TestNolintWithNoReason(t *testing.T) { // want `^paralleltest: TestNolintWithNoReason carries //nolint:paralleltest with no reason`
	mode = "serial"
}

//nolint:paralleltest //
func TestNolintWithAnEmptyReason(t *testing.T) { // want `^paralleltest: TestNolintWithAnEmptyReason carries //nolint:paralleltest with no reason`
	mode = "serial"
}

//nolint:paralleltest // it sets the package variable mode.

func TestNolintAboveABlankLine(t *testing.T) { // want `^paralleltest: TestNolintAboveABlankLine neither calls t\.Parallel\(\)`
	mode = "serial"
}

//nolint:paralleltest // it reads the package variable mode.
func TestNolintAndAGuardedParallel(t *testing.T) { // want `^paralleltest: TestNolintAndAGuardedParallel says it runs alone and calls t\.Parallel\(\)`
	if mode == "" {
		t.Parallel()
	}
}

//nolint:paralleltest // it reads the package variable mode.
func TestNolintAndAParallelInAClosure(t *testing.T) { // want `^paralleltest: TestNolintAndAParallelInAClosure says it runs alone and calls t\.Parallel\(\)`
	parallel := func() { t.Parallel() }
	parallel()
}

func TestNotParallelAndParallel(t *testing.T) { // want `^paralleltest: TestNotParallelAndParallel says it runs alone and calls t\.Parallel\(\)`
	// Not parallel: t.Setenv of HOME.
	t.Parallel()
	t.Setenv("HOME", "/nowhere")
}

func TestNotParallelWithoutSetenv(t *testing.T) { // want `^paralleltest: TestNotParallelWithoutSetenv neither calls t\.Parallel\(\)`
	// Not parallel: it sets the package variable mode.
	mode = "serial"
}

func TestSetenvInABranch(t *testing.T) { // want `^paralleltest: TestSetenvInABranch neither calls t\.Parallel\(\)`
	// Not parallel: t.Setenv of HOME.
	if mode == "" {
		t.Setenv("HOME", "/nowhere")
	}
}

func TestSetenvWithNoReason(t *testing.T) { // want `^paralleltest: TestSetenvWithNoReason neither calls t\.Parallel\(\)`
	// Not parallel:
	t.Setenv("HOME", "/nowhere")
}

func TestSetenvWithoutTheComment(t *testing.T) { // want `^paralleltest: TestSetenvWithoutTheComment neither calls t\.Parallel\(\)`
	t.Setenv("HOME", "/nowhere")
}

func TestParallelInABranch(t *testing.T) { // want `^paralleltest: TestParallelInABranch neither calls t\.Parallel\(\)`
	if mode == "" {
		t.Parallel()
	}
}

func TestParallelAfterAnotherStatement(t *testing.T) { // want `^paralleltest: TestParallelAfterAnotherStatement calls t\.Parallel\(\) after another statement`
	_ = mode
	t.Parallel()
}

func TestParallelOnlyInASubtest(t *testing.T) { // want `^paralleltest: TestParallelOnlyInASubtest neither calls t\.Parallel\(\)`
	t.Run("subtest", func(t *testing.T) {
		t.Parallel()
	})
}

func Testlowercase(t *testing.T) {
	mode = "serial"
}

func BenchmarkSerial(b *testing.B) {
	mode = "serial"
}

func FuzzSerial(f *testing.F) {
	mode = "serial"
}

func ExampleSerial() {
	mode = "serial"
}

type suite struct{}

func (suite) TestMethod(t *testing.T) {
	mode = "serial"
}
