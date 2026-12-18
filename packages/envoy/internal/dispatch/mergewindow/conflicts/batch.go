package conflicts

import "context"

// Batch answers validated requests directly, without an HTTP router or JSON transport.
// Its Git method, caches, bounds and maintenance are the HTTP worker's own.
// gitDir must be private worker scratch, never a captured source repository.
// Callers stop requests and wait for maintenance before removing that scratch.
// A Batch has no usable zero value.
type Batch handler

// NewBatch makes a canonical worker without allocating HTTP routes. origin has the
// same meaning as NewHandler's; an offline caller supplies only a private file:// origin.
func NewBatch(gitDir, origin string, parallel int) *Batch {
	return (*Batch)(newWorker(gitDir, origin, parallel, false))
}

// Conflicts preserves request validation and one bounded, identified answer per question.
// A Git failure is an error answer, not a clean verdict. Cancellation also returns ctx.Err().
func (b *Batch) Conflicts(ctx context.Context, raw Request) (Response, error) {
	req, err := parseConflicts(raw)
	if err != nil {
		return Response{}, err
	}
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	response := Response{Answers: make([]Answer, len(req.Questions))}
	(*handler)(b).answerAll(ctx, req, response.Answers)
	return response, ctx.Err()
}

// ForwardMerges preserves validation, pair order and the distinction between an
// error, an older answer with no merge list, and a successful complete merge list.
func (b *Batch) ForwardMerges(ctx context.Context, raw ForwardMergeRequest) (ForwardMergeResponse, error) {
	req, err := parseForwardMerges(raw)
	if err != nil {
		return ForwardMergeResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return ForwardMergeResponse{}, err
	}
	response := ForwardMergeResponse{Answers: make([]ForwardMergeAnswer, len(req.Pairs))}
	(*handler)(b).forwardAll(ctx, req, func(k int, a ForwardMergeAnswer) { response.Answers[k] = a })
	return response, ctx.Err()
}

// WaitMaintenance waits for the worker's already started passes. No request may
// run concurrently: otherwise that request could start another pass after this wait.
func (b *Batch) WaitMaintenance() {
	(*handler)(b).waitMaintenance()
}
