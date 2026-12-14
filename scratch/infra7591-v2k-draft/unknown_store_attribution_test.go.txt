package sourcetest

import (
	"strings"
	"testing"
)

const unknownStoreAttributionSource = `package reader
type batch struct{}
func (b *batch) Queue(label, sql string, args ...any) {}
type statement struct { sql string; args []any }
func (s statement) queueWrite(b *batch) { b.Queue("statement", s.sql, s.args...) }
type plan struct { statements []statement }
func (p *plan) add(s statement) { p.statements = append(p.statements, s) }
type ledger struct { queue []func(*batch) error; noted []string; sealed bool }
func queueFor(l *ledger) *ledger {
	if l == nil || l.sealed { return nil }
	return l
}
func runWrite(step func(*batch) error) error { return step(&batch{}) }
func runUnknown(step func(*batch) error) error
func write(l *ledger, step func(*batch) error) error {
	if queued := queueFor(l); queued != nil {
		queued.queue = append(queued.queue, step)
		return nil
	}
	return runWrite(step)
}
func (l *ledger) runQueue() error {
	l.sealed = true
	queue := l.queue
	l.queue = nil
	for _, step := range queue {
		if err := step(&batch{}); err != nil { return err }
	}
	return nil
}
func (p *plan) send(l *ledger) error {
	if len(p.statements) == 0 { return nil }
	return write(l, func(b *batch) error {
		for _, s := range p.statements { s.queueWrite(b) }
		return nil
	})
}
func fill(l *ledger, p *plan, bind any) error {
	p.add(statement{sql: "select key from issues", args: []any{bind}})
	if queued := queueFor(l); queued != nil { queued.noted = append(queued.noted, "pending") }
	return nil
}
func root(l *ledger, bind any) error {
	var known, other ledger
	_ = other
	var p plan
	if err := fill(&known, &p, bind); err != nil { return err }
	if err := p.send(l); err != nil { return err }
	return l.runQueue()
}
func nilStore(bind any) error {
	var known ledger
	var p plan
	if err := fill(&known, &p, bind); err != nil { return err }
	return p.send(nil)
}
`

// The unknown store of root admits two worlds: a live ledger that keeps the callback, and a nil or
// sealed ledger whose write runs it at once. Only the second world's source invocation is proved.
func TestSQLRetainedCallbackAttributesImmediateStorePath(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, root, fallback string
		clean                bool
		unresolved           bool
	}{
		{"unknown store with an immediate fallback", "root", "return runWrite(step)", true, true},
		{"unknown store without an immediate fallback", "root", "return nil", false, true},
		{"unknown store whose fallback has no source", "root", "return runUnknown(step)", false, true},
		{"nil store reaches only the immediate fallback", "nilStore", "return runWrite(step)", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := strings.Replace(unknownStoreAttributionSource, "\treturn runWrite(step)\n}", "\t"+test.fallback+"\n}", 1)
			fixture := newSourceFlowFixture(t, source)
			clean, unresolved := copiedSQLCandidates(t, fixture.sends(t, test.root, "send", 0, "queueWrite").candidates)
			if copied, found := clean["select key from issues"]; copied || len(clean) > 1 || found != test.clean || (unresolved != 0) != test.unresolved {
				t.Errorf("store paths = %v, %d unresolved; want clean %t, unresolved %t", clean, unresolved, test.clean, test.unresolved)
			}
		})
	}
}
