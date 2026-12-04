package embedtest

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

func TestEveryAnswerOfTheFakeHasARow(t *testing.T) {
	t.Parallel()
	fakeanswers.CheckInventory(t, fakeanswers.Inventory{
		Path:         "testdata/answer-inventory.tsv",
		Answers:      fakeAnswers,
		ContractTest: "../bedrock_fake_contract_test.go",
		FakeTest:     "fake_test.go",
		Capture: func(id, capture string) string {
			if capture != "no capture" {
				return fmt.Sprintf("Bedrock contract row %q must have capture 'no capture', got %q", id, capture)
			}
			return ""
		},
	})
}
