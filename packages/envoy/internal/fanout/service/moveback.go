package service

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// moveBackRefusal is the error a request that is no move back retire is answered with.
const moveBackRefusal = "the request is not a move back retire: an op retire with a session and a run id"

// MoveBackHandler is the move back's handler, which the replica registers (RegisterMoveBack): it
// answers a request that does not decode as a retire with an error and does nothing, and otherwise
// retires the session through ops and answers done only where ops.Retire reports done, and
// not_done for every other outcome, an error of the retire step or of its forward to the owning
// partition, which no responder answered, among them, for the move tool to send retire again.
func MoveBackHandler(ctx context.Context, req []byte, ops MoveOps) ([]byte, error) {
	retire, err := native.DecodeMoveBackRequest(req)
	if err != nil {
		return native.EncodeMoveBackReply(native.MoveBackReply{Error: moveBackRefusal})
	}
	answer := native.MoveBackRetireNotDone
	if done, err := ops.Retire(ctx, retire.Session); err == nil && done {
		answer = native.MoveBackRetireDone
	}
	return native.EncodeMoveBackReply(native.MoveBackReply{Retire: answer})
}
