package conversationnodes

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// Refusal is a write refused for a reason of its caller's: Code answers it, Detail says why. A
// NODE_CHANGED refusal names the node and its current revision, and a REQUIREMENT_HAS_CHECKS one the
// checks that would serve nothing.
type Refusal struct {
	Code            apicode.Code
	Detail          string
	Node            string
	CurrentRevision string
	Checks          []string
}

func (r *Refusal) Error() string { return r.Detail }

func refuse(code apicode.Code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

func opRefusal(index int, op NodeOperation, err error) error {
	err = StoreRefusal(err)
	var refusal *Refusal
	if errors.As(err, &refusal) {
		named := *refusal
		named.Detail = fmt.Sprintf("op %d (%s): %s", index+1, op.Op, refusal.Detail)
		return &named
	}
	if refused, ok := err.(*apicode.Refused); ok {
		named := *refused
		named.Message = fmt.Sprintf("op %d (%s): %s", index+1, op.Op, refused.Message)
		return &named
	}
	lead := fmt.Sprintf("op %d (%s): ", index+1, op.Op)
	var led interface{ Led(lead string) error }
	if errors.As(err, &led) {
		return led.Led(lead)
	}
	return fmt.Errorf("%s%w", lead, err)
}

// StoreRefusal is err as a refusal of its caller's where the store's writer refused a write of a
// requirement or a check for a reason of the caller's: a state the credential may not give
// (SETTLE_NOT_PERMITTED, DELETE_NOT_PERMITTED), a move no write makes (NODE_NOT_PROPOSED,
// NODE_GONE), a part_of to no source or a check under a requirement it does not serve
// (NODE_NEEDS_SOURCE), a serves to no requirement (NODE_OPERATION_INPUT), and checks left serving
// no requirement that is not gone (409 REQUIREMENT_HAS_CHECKS, naming them). So is a refusal of the
// state or of a pointer of any other node: a state outside its values (INVALID_ATTRIBUTE_VALUE), a
// pointer its kind does not allow (INVALID_POINTER), one its type rule keeps
// (POINTER_ALREADY_ASSERTED) and a retarget of one the node does not hold (NOT_FOUND). Any other
// error is err itself.
func StoreRefusal(err error) error {
	var permission *graphstore.ConversationPermissionError
	var move *graphstore.ConversationMoveError
	var link *graphstore.ConversationLinkError
	var unserved *graphstore.CheckUnservedError
	var stranded *graphstore.ChecksServingNothingError
	var value *graphstore.InvalidAttributeValueError
	var pointer *graphstore.InvalidPointerError
	var asserted *graphstore.PointerAlreadyAssertedError
	switch {
	case errors.As(err, &value):
		return &Refusal{Code: apicode.InvalidAttributeValue, Detail: value.Error()}
	case errors.As(err, &pointer):
		return &Refusal{Code: apicode.InvalidPointer, Detail: pointer.Error()}
	case errors.As(err, &asserted):
		return &Refusal{Code: apicode.PointerAlreadyAsserted, Detail: asserted.Error()}
	case errors.Is(err, graphstore.ErrPointerNotHeld):
		return &Refusal{Code: apicode.NotFound, Detail: graphstore.ErrPointerNotHeld.Error()}
	case errors.As(err, &permission):
		code := apicode.SettleNotPermitted
		if permission.To == graphstore.StateGone || permission.From == graphstore.StateGone {
			code = apicode.DeleteNotPermitted
		}
		return &Refusal{Code: code, Detail: permission.Error()}
	case errors.As(err, &move):
		code := apicode.NodeNotProposed
		if move.From == graphstore.StateGone {
			code = apicode.NodeGone
		}
		return &Refusal{Code: code, Detail: move.Error()}
	case errors.As(err, &link) && link.Link == graphstore.TupleServes:
		return &Refusal{Code: apicode.NodeOperationInput, Detail: link.Error()}
	case errors.As(err, &link):
		return &Refusal{Code: apicode.NodeNeedsSource, Detail: link.Error()}
	case errors.As(err, &unserved):
		return refuse(apicode.NodeNeedsSource, "the check %s stands under the requirement %s, which it does not serve: "+
			"a check stands under a requirement only one it serves", Address(graphstore.KindCheck, unserved.ID),
			Address(graphstore.KindRequirement, unserved.Requirement))
	case errors.As(err, &stranded):
		checks := make([]string, len(stranded.Checks))
		for index, id := range stranded.Checks {
			checks[index] = Address(graphstore.KindCheck, id)
		}
		return &Refusal{
			Code: apicode.RequirementHasChecks, Checks: checks,
			Detail: fmt.Sprintf("this write leaves checks of %s that serve no requirement that is not gone: %s; "+
				"delete or move them in the same write, or keep a requirement they serve", stranded.Issue, strings.Join(checks, ", ")),
		}
	}
	return err
}
