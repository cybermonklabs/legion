package docs

import (
	"context"
	"slices"
)

func (instance *roomInstance) listUnstored(class *queuedClass) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.unstored = append(instance.unstored, class)
}

// unlistUnstored takes class off the instance's unstored updates once its append has returned,
// whichever writer stored it, and reports whether class left the list unstored. Such a class was
// dropped - with a failed room, by the append gate's refusal, or with its failed append - and the
// store will never hold it through this instance, which fails (failDelivery). A nil instance is a
// class nothing listed.
func (instance *roomInstance) unlistUnstored(class *queuedClass) (dropped bool) {
	if instance == nil {
		return false
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if index := slices.Index(instance.unstored, class); index >= 0 {
		instance.unstored = slices.Delete(instance.unstored, index, index+1)
	}
	dropped = !class.stored.Load()
	if dropped {
		instance.failDeliveryLocked(errStoreDropped)
	}
	instance.delivery.stored.wake()
	return dropped
}

// classifiedThrough records that a drain of the room's update log has classified every commit of
// the instance through position seq (classifyDrained), and wakes every wait on its stores. A nil
// instance is a rendering state no room load made.
func (instance *roomInstance) classifiedThrough(seq uint64) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.classified = max(instance.delivery.classified, seq)
	instance.delivery.stored.wake()
}

func (instance *roomInstance) unstoredUpdates() []*queuedClass {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	return slices.Clone(instance.unstored)
}

// awaitAppended waits until each of classes, updates the instance listed as unstored, is stored,
// and answers true; or until one leaves the list unstored, or the instance fails, and answers
// false: an update a committed transaction holds is told from one that was dropped, which only the
// mark the appending transaction set (queuedClass.stored) tells apart once both have left the list.
// It looks again only when the instance's notification wakes it (roomDelivery.stored), and returns
// ctx's error once ctx ends first.
func awaitAppended(ctx context.Context, instance *roomInstance, classes []*queuedClass) (appended bool, err error) {
	if instance == nil {
		return true, nil
	}
	for {
		instance.unstoredMu.Lock()
		failed := instance.delivery.failure != nil
		waiting := !failed && slices.ContainsFunc(classes, func(class *queuedClass) bool {
			return !class.stored.Load() && slices.Contains(instance.unstored, class)
		})
		var wake <-chan struct{}
		if waiting {
			wake = instance.delivery.stored.wait()
		}
		instance.unstoredMu.Unlock()
		if !waiting {
			return !failed && !slices.ContainsFunc(classes, func(class *queuedClass) bool { return !class.stored.Load() }), nil
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}
