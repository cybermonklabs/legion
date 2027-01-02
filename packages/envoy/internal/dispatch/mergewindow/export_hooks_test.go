//go:build testhooks

package mergewindow

// EvaluateJudged is Evaluate without render's publication of a base-settled run as a conflict
// with the default branch (windowHooks.judgedOnly): the verdicts and admissions the window judged, for
// the tests that compare them with what it publishes.
func EvaluateJudged(s Snapshot, a Answers) Evaluation {
	w := newWindow(s)
	w.judgedOnly = true
	return w.evaluate(a)
}
