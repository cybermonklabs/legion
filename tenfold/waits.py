"""waits.py <path of block_index_timed_test.go>: each row also prints how long the server held the lock in all and in how many
steps, and what an edit waited for the lock and took in all (median, 95th percentile, longest)."""
import sys
F = sys.argv[1]; s = open(F).read()
def one(s, a, b):
    assert s.count(a) == 1, (a[:80], s.count(a)); return s.replace(a, b)
import re
s = one(s, """	from, to time.Time
	err      error
}
""", """	from, to time.Time
	err      error
	waited   time.Duration
}

// writesFrom is the process that makes the edits, where it is another one than the one with the steps.
var (
	writesFrom *Service
	lastWait   time.Duration
)
""")
s, n = re.subn(r"""(	if err := store\.LockOwner\(ctx, tx, store\.IssueOwner\(lockHoldsIssue\)\); err != nil \{
		return \w+, err
	\}
)(	joined, ledger := service\.Join)""", r"""	asked := time.Now()
\1	lastWait = time.Since(asked)
\2""", s); assert n == 1, n
s = one(s, "			made = append(made, edit)\n", "			edit.waited = lastWait\n			made = append(made, edit)\n")
s = one(s, "h.writer(h.service, document, pause, next, stores)", "h.writer(cmp.Or(writesFrom, h.service), document, pause, next, stores)")
s = one(s, """	if len(m.writer) == 0 {
		return
	}
	var failed int
""", """	var all time.Duration
	for _, hold := range m.holds {
		all += hold.Held()
	}
	say("ROW %s, SUMS: the server held the lock for %s in %d steps, over %s", m.name(), rounded(all), len(m.holds), rounded(m.took))
	if len(m.writer) == 0 {
		return
	}
	var waits, takes []time.Duration
	for _, edit := range m.writer {
		waits, takes = append(waits, edit.waited), append(takes, edit.to.Sub(edit.from))
	}
	for what, spans := range map[string][]time.Duration{"waited for the lock": waits, "took in all": takes} {
		slices.Sort(spans)
		at := func(share float64) time.Duration { return rounded(spans[min(len(spans)-1, int(share*float64(len(spans))))]) }
		say("ROW %s, SUMS: %d edits %s: median %s, p95 %s, longest %s", m.name(), len(spans), what, at(0.5), at(0.95), at(1))
	}
	var failed int
""")
open(F, "w").write(s)
