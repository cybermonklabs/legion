package asking

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// MaxQuestionUnits is the length of a new ask's question, in UTF-16 code units.
const MaxQuestionUnits = 1000

// RefuseEmptyQuestion refuses a question without words.
func RefuseEmptyQuestion(question string) error {
	if strings.TrimSpace(question) == "" {
		return apicode.Refuse(apicode.InvalidAsk, "ask question is required")
	}
	return nil
}

// RefuseOverlong refuses the words of a new ask that are longer than MaxQuestionUnits. field names
// them.
func RefuseOverlong(words, field string) error {
	if len(words) <= MaxQuestionUnits {
		return nil
	}
	if units := text.Units16(words); units > MaxQuestionUnits {
		err := apiform.CapExceeded(field, units, MaxQuestionUnits)
		err.Message += fmt.Sprintf(". Shorten the %s to 1,000 characters or fewer (UTF-16 code units). Put supporting facts in the issue or in a document it links to.", field)
		return err
	}
	return nil
}

// RefuseLongWording refuses a question and options that together are longer than an event may hold.
func RefuseLongWording(question string, options []model.AskOption) error {
	if units := asks.WordingUnits(question, options); units > contracts.DispatchEventBodyMax {
		return apiform.CapExceeded("question and options", units, contracts.DispatchEventBodyMax)
	}
	return nil
}
