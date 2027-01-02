package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// TestHolderMarks runs the cases of the marks of holders. open gives a store without a mark for each case.
func TestHolderMarks(t *testing.T, open func(t *testing.T) roleservice.HolderMarks) {
	const role, other = bucketKey, "ACME.architect"
	at := time.UnixMilli(time.Now().UnixMilli())
	move := func(role, previous, next string) roleservice.HolderMove {
		return roleservice.HolderMove{Role: role, Previous: previous, Next: next, At: at, GiveUpAt: at.Add(15 * time.Second)}
	}
	for name, run := range map[string]func(c *holdersCase){
		"a role without a mark has none": func(c *holdersCase) {
			c.last(role, roleservice.HolderMark{})
		},
		"the first mark is written after none, and read back": func(c *holdersCase) {
			first := c.write(move(role, "", "ses_a"), 0)
			c.last(role, roleservice.HolderMark{Sequence: first, Next: "ses_a", GiveUpAt: at.Add(15 * time.Second)})
			second := c.write(move(role, "ses_a", ""), first)
			if second <= first {
				c.t.Errorf("the second mark has sequence %d, after the first at %d", second, first)
			}
			c.last(role, roleservice.HolderMark{Sequence: second, GiveUpAt: at.Add(15 * time.Second)})
		},
		"a mark after one that is not the last stores nothing": func(c *holdersCase) {
			first := c.write(move(role, "", "ses_a"), 0)
			second := c.write(move(role, "ses_a", "ses_b"), first)
			c.refused(move(role, "ses_a", "ses_c"), first)
			c.last(role, roleservice.HolderMark{Sequence: second, Next: "ses_b", GiveUpAt: at.Add(15 * time.Second)})
		},
		"a mark that expects none stores nothing once the first is there": func(c *holdersCase) {
			first := c.write(move(role, "", "ses_a"), 0)
			c.refused(move(role, "", "ses_b"), 0)
			c.last(role, roleservice.HolderMark{Sequence: first, Next: "ses_a", GiveUpAt: at.Add(15 * time.Second)})
		},
		"two roles do not touch each other": func(c *holdersCase) {
			mine := c.write(move(role, "", "ses_a"), 0)
			theirs := c.write(move(other, "", "ses_b"), 0)
			c.last(role, roleservice.HolderMark{Sequence: mine, Next: "ses_a", GiveUpAt: at.Add(15 * time.Second)})
			c.last(other, roleservice.HolderMark{Sequence: theirs, Next: "ses_b", GiveUpAt: at.Add(15 * time.Second)})
		},
	} {
		t.Run(name, func(t *testing.T) { run(&holdersCase{t: t, marks: open(t)}) })
	}
}

type holdersCase struct {
	t     *testing.T
	marks roleservice.HolderMarks
}

func (c *holdersCase) write(move roleservice.HolderMove, after uint64) uint64 {
	c.t.Helper()
	sequence, err := c.marks.Write(c.t.Context(), move, after)
	if err != nil || sequence == 0 {
		c.t.Fatalf("Write(%+v, %d) = %d (%v), want a sequence", move, after, sequence, err)
	}
	return sequence
}

func (c *holdersCase) refused(move roleservice.HolderMove, after uint64) {
	c.t.Helper()
	if sequence, err := c.marks.Write(c.t.Context(), move, after); !errors.Is(err, roleservice.ErrHolderMoved) {
		c.t.Fatalf("Write(%+v, %d) = %d (%v), want %v", move, after, sequence, err, roleservice.ErrHolderMoved)
	}
}

func (c *holdersCase) last(role string, want roleservice.HolderMark) {
	c.t.Helper()
	got, err := c.marks.Last(c.t.Context(), role)
	if err != nil || got.Sequence != want.Sequence || got.Next != want.Next || !got.GiveUpAt.Equal(want.GiveUpAt) {
		c.t.Fatalf("Last(%s) = %+v (%v), want %+v", role, got, err, want)
	}
}
