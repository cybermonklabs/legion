package markcheck

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/marks"
)

// A process has read the row of a cleanup. Another one ends that cleanup and removes the row, and a new answer makes the next row.
func TestASaveOfARowThatWasRemovedIsRefused(t *testing.T) {
	t.Parallel()
	hears := func(now *entry) { now.Agent = now.Hears() }
	rests := func(now *entry) { now.Agent = marks.Agent{} }
	for name, isRemoved := range map[string]bool{"the row was made again": true, "the row has changed": false} {
		b := newBook()
		absent := b.see("gone")
		require.True(t, b.changes("gone", absent, hears), name)
		read := b.see("gone")
		require.True(t, b.changes("gone", b.see("gone"), rests), name)
		if isRemoved {
			b.forgets("gone", b.see("gone"))
			require.Zero(t, b.see("gone"), name)
		}
		require.True(t, b.changes("gone", b.see("gone"), hears), name)
		require.False(t, b.changes("gone", read, rests), name)
		require.False(t, b.changes("gone", absent, rests), "%s: a process that has found none", name)
		require.True(t, b.see("gone").MayHaveAnswers, name)
	}
	live := newBook(&agent{session: "a1"})
	require.False(t, live.changes("a1", entry{}, rests), "a process that read it before the agent was made")
}

func TestTheProgramLeavesARowThatIsGone(t *testing.T) {
	t.Parallel()
	require.False(t, (&owner{book: newBook()}).decides("gone"))
}
