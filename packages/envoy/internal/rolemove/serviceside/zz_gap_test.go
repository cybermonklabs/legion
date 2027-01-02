package serviceside

import (
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/rolemove"
)

func TestZZTheGap(t *testing.T) {
	c := startOnThree(t)
	f := c.fixture()
	first := f.cut(mailAt, 7, 0)
	f.copies(first, "before")
	c.rollTo(f, "2.blk")
	f.copies(first, "lost")
	c.rollTo(f, "3.blk")
	behind := f.cut(mailAt, 8, first.Revision)
	f.copies(behind, "behind")
	c.Servers[0].Stop(t)
	if err := os.Remove(c.block(0, "2.blk")); err != nil {
		t.Fatal(err)
	}
	c.Servers[0].Start(t)
	c.AwaitReady(t)
	c.settle()
	for _, member := range []int{0, 1, 0, 2} {
		f = c.ledBy(member)
		read := f.side.Read(t.Context(), f.ask(behind))
		t.Logf("server %d leads: state %d %q unread %q, unreadable %+v, position %+v", member, read.State, read.Cause, ids(read), read.Unreadable, read.Positions[number])
		if read.State != rolemove.ReadFound || !slices.Contains(ids(read), "lost") && len(read.Unreadable) == 0 {
			t.Errorf("server %d leads: nothing says that the copy is missing", member)
		}
	}
}
