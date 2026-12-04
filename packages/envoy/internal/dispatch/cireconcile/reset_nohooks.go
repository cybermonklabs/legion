//go:build !testhooks

package cireconcile

// testReset is empty: the production build has no test reset hook, so it owes the reconciler's
// loops no reset.
type testReset struct{}

// takePassReset does nothing: the production build owes the pass no reset.
func (r *Reconciler) takePassReset() {}

// takeVerifyReset does nothing: the production build owes the verify loop no reset.
func (r *Reconciler) takeVerifyReset() {}
