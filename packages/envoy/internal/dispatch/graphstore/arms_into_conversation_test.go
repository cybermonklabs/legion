package graphstore

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestArmsRefuseATupleOrAClaimIntoARequirementOrACheck(t *testing.T) {
	t.Parallel()
	who := model.Actor{Kind: "user", ID: "alice"}
	tuple := func(toKind string) Tuple {
		return Tuple{
			FromKind: KindRisk, FromID: "risk-1", Kind: "informs", ToKind: toKind, ToID: "target-1",
			At: time.Now(), Who: who, SourceEvent: NoEvent, Asserted: true,
		}
	}
	claim := func(toKind string) Claim {
		return Claim{FromKind: KindRisk, FromID: "risk-1", Kind: "informs", ToKind: toKind, ToID: "target-1"}
	}
	for _, kind := range []string{KindRequirement, KindCheck} {
		if _, _, err := WriteArms(1, nil, []Tuple{tuple(kind)}, nil); err == nil || !strings.Contains(err.Error(), "into the "+kind) {
			t.Fatalf("arms of a tuple into a %s: %v, want a refusal naming it", kind, err)
		}
		if _, _, err := WriteArms(1, nil, nil, []Claim{claim(kind)}); err == nil || !strings.Contains(err.Error(), "into the "+kind) {
			t.Fatalf("arms of a claim into a %s: %v, want a refusal naming it", kind, err)
		}
	}
	if _, _, err := WriteArms(1, nil, []Tuple{tuple(KindAsk)}, []Claim{claim(KindAsk)}); err != nil {
		t.Fatalf("arms of a tuple and a claim into an ask: %v, want them written", err)
	}
}
