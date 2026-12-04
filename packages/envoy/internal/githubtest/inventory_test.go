package githubtest

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

// emptyListBaseCapture maps the two GitHub empty-list shapes that GitHub cannot be brought to
// answer empty on demand to the nonempty base capture whose envelope object they compare against
// (testdata/captured/README.md).
var emptyListBaseCapture = map[string]string{
	"installation-repositories-empty.json": "installation-repositories.json",
	"tree-empty.json":                      "tree.json",
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func TestEveryAnswerOfTheFakeHasARow(t *testing.T) {
	t.Parallel()
	fakeanswers.CheckInventory(t, fakeanswers.Inventory{
		Path:         "testdata/answer-inventory.tsv",
		Answers:      fakeAnswers,
		ContractTest: "contract_test.go",
		FakeTest:     "fake_test.go",
		Capture:      fakeanswers.CaptureFiles(captureDir, emptyListBaseCapture),
	})
}
