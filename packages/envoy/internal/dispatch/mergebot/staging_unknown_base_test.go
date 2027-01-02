package mergebot_test

import "testing"

// TestNoStagingStartsFromAGroupWhoseBaseIsNotKnown has the bot step on a group that was recorded while Dispatch did
// not know the newest commit of the default branch, and then on the next group, whose base is known.
func TestNoStagingStartsFromAGroupWhoseBaseIsNotKnown(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	known := r.group.BaseSHA
	r.group.BaseSHA = ""
	r.recordGroup(t)
	r.step(t)
	if got := r.all(t); len(got) != 0 {
		t.Fatalf("the bot started %+v from a group whose base is not known, want no staging", got)
	}
	r.group.BaseSHA = known
	r.recordGroup(t)
	r.step(t)
	if got := r.all(t); len(got) != 1 || got[0].BaseSHA != known {
		t.Errorf("the bot started %+v from the next group, want one staging at %s", got, known)
	}
}
