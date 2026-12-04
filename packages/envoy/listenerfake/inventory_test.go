package listenerfake

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

func TestEveryAnswerOfTheFakeHasARow(t *testing.T) {
	t.Parallel()
	fakeanswers.CheckInventory(t, fakeanswers.Inventory{
		Path:         "testdata/answer-inventory.tsv",
		Answers:      fakeAnswers,
		ContractTest: "../cmd/listener/fake_listener_contract_test.go",
		FakeTest:     "fake_test.go",
		Capture:      fakeanswers.CaptureFiles("../cmd/listener/testdata/fake-listener-answers", nil),
	})
}
