package delivery

import (
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const CICaseNotCompleted = "not_completed"

type CheckRunProof struct {
	Verdict string
	Case    string
}

func ProofOfCheckRun(conclusion string) CheckRunProof {
	switch cievidence.Conclusion(conclusion).Class() {
	case cievidence.ClassPass:
		return CheckRunProof{Verdict: model.CIStatePass}
	case cievidence.ClassFail:
		return CheckRunProof{Verdict: model.CIStateFail}
	case cievidence.ClassNotCompleted:
		return CheckRunProof{Case: CICaseNotCompleted}
	default:
		return CheckRunProof{Case: conclusion}
	}
}

type DeliveryWindowView struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}
