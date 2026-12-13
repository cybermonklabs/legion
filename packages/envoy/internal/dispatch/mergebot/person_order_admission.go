package mergebot

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// personOrderAdmission returns the member's admission after any person's covered
// order in force lifts a window hold. An error means the order state could not be
// read, and the landing fails closed. The person-order change (INFRA-7964 R11)
// supplies the reader; until it joins, no order is in force and the admission is
// the window's own.
func (b *Bot) personOrderAdmission(_ context.Context, _ string, _ evaluated, admission mergewindow.Admission) (mergewindow.Admission, error) {
	return admission, nil
}
