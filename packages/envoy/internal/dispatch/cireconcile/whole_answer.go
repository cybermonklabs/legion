package cireconcile

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/cievidence"
)

// readPoint is where a whole read of head begins: the head's evidence sequence, read before the
// read of GitHub, and the time it begins. The read answers the head as of that sequence.
func (r *Reconciler) readPoint(ctx context.Context, writer Writer, owner, repo, sha string) (cievidence.ReadPoint, error) {
	boundary, err := writer.EvidenceSeq(ctx, cievidence.Head{Owner: owner, Repo: repo, SHA: sha})
	return cievidence.ReadPoint{Boundary: boundary, ReadAt: r.clock()}, err
}

// answerWhole writes a whole read of head that a reconcile pass, a verify request or a read request
// made as the head's read answer of the contract, at read: a partial one where the read did not take
// the statuses list or the workflow runs (headAnswer.unread), as ask writes it. A read whose check
// listing failed never reaches it: readWhole answers that failure. Until the listener answers only
// the contract's read requests, every whole read Dispatch makes is an answer, so the head owes no
// read for a cause it covers and no verify pass reads it again for one. It answers the sequence the
// answer committed, 0 where the writer has no evidence bucket. The caller writes what the read gave
// by the record's own rules after it (record), which names the pull request the answer cannot, and
// then deletes the requests it covers (dischargeWhole).
func (r *Reconciler) answerWhole(ctx context.Context, writer Writer, head pullHead, answer headAnswer, read cievidence.ReadPoint) (uint64, error) {
	if cause := answer.unread(); cause != "" {
		return writer.RecordPartialAnswer(ctx, r.readAnswer(head, answer, read), cause)
	}
	seq, _, err := writer.RecordAnswer(ctx, r.readAnswer(head, answer, read))
	return seq, err
}

// dischargeWhole deletes head's read requests of the contract that an answer at boundary covers
// (cistore.Writer.DoneAsking), where answered, the sequence answerWhole committed, says an answer
// was written, and keeps boundary for the verify loop's next pass of the contract's requests
// (wholeAnswers). A failed delete is named at WARN and costs the request one more read.
func (r *Reconciler) dischargeWhole(ctx context.Context, writer Writer, head pullHead, answered, boundary uint64) {
	if answered == 0 {
		return
	}
	evidence := cievidence.Head{Owner: head.owner, Repo: head.repo, SHA: head.sha}
	r.answered.note(evidence, boundary)
	if err := writer.DoneAsking(ctx, askedRead{ReadRequest: cievidence.ReadRequest{Head: evidence}}, boundary); err != nil {
		r.Logger.Warn("ci reconcile did not delete the read requests a whole read answered",
			"repository", head.repository(), "sha", head.sha, "record_seq", answered, "error", err)
	}
}

// wholeAnswers is the boundary of the newest whole read answer of each head since the verify loop
// last listed the contract's read requests (Reconciler.answered). A pass and Verify run beside each
// other, so it is guarded.
type wholeAnswers struct {
	mu         sync.Mutex
	boundaries map[cievidence.Head]uint64
}

func (w *wholeAnswers) note(head cievidence.Head, boundary uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.boundaries == nil {
		w.boundaries = map[cievidence.Head]uint64{}
	}
	w.boundaries[head] = max(w.boundaries[head], boundary)
}

// reset forgets every answer, at a listing of the contract's read requests: an answer before the
// listing deleted the requests it covered before the listing read them.
func (w *wholeAnswers) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.boundaries)
}

// covers reports whether a whole read answered since the listing covers asked, which its delete
// took: asked holds a seq the answer's boundary is at or above. A reader's request holds none.
func (w *wholeAnswers) covers(asked askedRead) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	boundary, ok := w.boundaries[asked.Head]
	return ok && asked.Seq != 0 && asked.Seq <= boundary
}
