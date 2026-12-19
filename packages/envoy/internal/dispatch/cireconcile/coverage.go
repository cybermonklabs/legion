package cireconcile

import "errors"

// ErrCovered is the refusal a write of a head, or a delete of a request, meets where the intake
// processor has come to cover the head's repository since the pass or the verify loop took the
// head up (coverageGate, heads.go): nothing is sent, so a replica under DISPATCH_CI_LOOPS=intake
// writes no head of a covered repository however late in a read coverage begins.
var ErrCovered = errors.New("the intake processor covers this repository, so a Dispatch replica under DISPATCH_CI_LOOPS=intake writes none of its heads")

// covers reports whether the intake processor covers owner/repo (Reconciler.Covered), false for
// every repository where Covered is nil.
func (r *Reconciler) covers(owner, repo string) bool {
	return r.Covered != nil && r.Covered(owner+"/"+repo)
}

// gated is writer as a pass or a verify pass writes through it: writer itself where Covered is
// nil, and otherwise writer behind coverageGate, which lists no request of a covered repository
// and asks Covered again just before each write of a head and each delete of a request.
func (r *Reconciler) gated(writer Writer) Writer {
	if r.Covered == nil {
		return writer
	}
	return coverageGate{Writer: writer, covers: r.covers}
}
