package mergebot_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/testcheckout"
)

var requiredLine = regexp.MustCompile(`(?m)^BOT_READINESS_CHECKS = \((.*)\)$`)
var quotedCheck = regexp.MustCompile(`["']([^"']+)["']`)

func requiredCheckDifference(text string, actual []string) error {
	line := requiredLine.FindStringSubmatch(text)
	if line == nil {
		return fmt.Errorf("workflow_paths.py holds no BOT_READINESS_CHECKS line")
	}
	var expected []string
	for _, match := range quotedCheck.FindAllStringSubmatch(line[1], -1) {
		expected = append(expected, match[1])
	}
	expected = slices.Sorted(slices.Values(expected))
	actual = slices.Sorted(slices.Values(actual))
	if !slices.Equal(expected, actual) {
		return fmt.Errorf("workflow_paths.py required checks %v differ from bot %v", expected, actual)
	}
	return nil
}

func TestRepositoryRequiredChecksAreWorkflowPathsRequiredChecks(t *testing.T) {
	path := testcheckout.In(t, filepath.Join("..", "..", "..", "..", "..", ".github", "scripts", "workflow_paths.py"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := requiredCheckDifference(string(data), mergewindow.RepositoryRequiredChecks("cybermonklabs/legion")); err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), `BOT_READINESS_CHECKS = ("ci-ok", "pr-title", "private-names")`, `BOT_READINESS_CHECKS = ("ci-ok", "pr-title", "private-names", "legion-verdict")`, 1)
	if err := requiredCheckDifference(changed, mergewindow.RepositoryRequiredChecks("cybermonklabs/legion")); err == nil || !strings.Contains(err.Error(), "legion-verdict") {
		t.Fatalf("extra check control: %v", err)
	}
	if err := requiredCheckDifference("not a list", mergewindow.RepositoryRequiredChecks("cybermonklabs/legion")); err == nil || !strings.Contains(err.Error(), "workflow_paths.py holds no BOT_READINESS_CHECKS line") {
		t.Fatalf("missing line control: %v", err)
	}
}
