package distinct

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"github.com/cybermonklabs/legion/packages/envoy/testgo"
)

func references() []string {
	values := make([]string, 0, 10943)
	for n := 10; len(values) < 10943; n++ {
		values = append(values, "#"+strconv.Itoa(n))
	}
	return values
}

// If this test fails because it is brittle, delete it.
func TestAddingEachValueThreeTimesKeepsItOnce(t *testing.T) {
	values := references()
	kept := New()
	for _, value := range values {
		kept.Add(value, value)
	}
	kept.Add(values...)
	list := kept.List()
	if len(list) != len(values) || len(kept.seen) != len(values) {
		t.Fatalf("adding %d distinct values three times each kept %d in the list and %d in the set, want %d in each", len(values), len(list), len(kept.seen), len(values))
	}
	for i, value := range values {
		if list[i] != value {
			t.Fatalf("the list holds %q at %d, want %q: the order first added", list[i], i, value)
		}
		if _, held := kept.seen[value]; !held {
			t.Fatalf("the set does not hold %q, which the list does", value)
		}
	}
	if New().List() == nil {
		t.Errorf("an empty Strings lists nil, want an empty list: delivery stores a nil input as one it never read")
	}
}

const stepsAValue = 4

const childMargin = 5 * time.Second

// If this test fails because it is brittle, delete it.
func TestAddingCostsAConstantNumberOfStepsAValue(t *testing.T) {
	const added = 3 * 10943
	self := reflect.TypeFor[Strings]().PkgPath()
	profile := filepath.Join(t.TempDir(), "cover.out")
	ctx, timeout := context.Background(), "0"
	if deadline, ok := t.Deadline(); ok {
		end := deadline.Add(-childMargin)
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
		timeout = max(time.Until(end), time.Millisecond).String()
	}
	var child *exec.Cmd
	const run = "^TestAddingEachValueThreeTimesKeepsItOnce$"
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		rel := os.Getenv("DISTINCT_COUNTED_BINARY")
		if rel == "" {
			t.Fatal("DISTINCT_COUNTED_BINARY is unset; Bazel must supply the counting child")
		}
		child = exec.CommandContext(ctx, filepath.Join(root, filepath.FromSlash(rel)),
			"-test.count=1", "-test.timeout="+timeout, "-test.run", run, "-test.coverprofile="+profile)
	} else {
		child = exec.CommandContext(ctx, "go", "test", "-tags", testcheckout.Tags, "-count=1", "-timeout="+timeout, "-run", run,
			"-coverpkg=slices,"+self, "-covermode=atomic", "-coverprofile="+profile, ".")
		child.Dir = testcheckout.Dir(t)
	}
	out, err := testgo.Output(child)
	if ctx.Err() != nil {
		if err == nil {
			err = fmt.Errorf("%s exited 0; its standard output:\n%s", child, out)
		}
		t.Fatalf("UNKNOWN: the counting child go test did not end %s before the test binary's deadline, so nothing was counted: %v\n%v", childMargin, ctx.Err(), err)
	}
	if err != nil {
		t.Fatalf("UNKNOWN: the counting child go test failed, so nothing was counted: %v", err)
	}
	file, err := os.Open(profile)
	if err != nil {
		t.Fatalf("UNKNOWN: the child wrote no profile, so nothing was counted: %v", err)
	}
	defer file.Close()
	var ownBlocks, slicesBlocks, own, inSlices int
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) != 3 {
			continue
		}
		count, err := strconv.Atoi(fields[2])
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(fields[0], self+"/"):
			ownBlocks++
			own += count
		case strings.HasPrefix(fields[0], "slices/"):
			slicesBlocks++
			inSlices += count
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatalf("UNKNOWN: reading the child's profile: %v", err)
	}
	t.Logf("adding %d values ran %d blocks of this package (%d blocks in the profile) and %d of slices (%d blocks in the profile)", added, own, ownBlocks, inSlices, slicesBlocks)
	if ownBlocks == 0 || slicesBlocks == 0 || own == 0 {
		t.Fatalf("UNKNOWN: the child's profile holds %d blocks of this package, which ran %d times, and %d blocks of slices: a count that saw no block measured nothing", ownBlocks, own, slicesBlocks)
	}
	if most := stepsAValue * added; own+inSlices > most {
		t.Errorf("adding %d values ran %d blocks of this package and %d of slices, want at most %d (%d a value): adding a value scans the values already held", added, own, inSlices, most, stepsAValue)
	}
}
