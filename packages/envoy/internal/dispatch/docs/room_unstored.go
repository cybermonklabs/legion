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

func (instance *roomInstance) listParked(class *queuedClass) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.parked = append(instance.parked, class)
}

func (instance *roomInstance) unlistParked(class *queuedClass) {
	if instance == nil || class == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	if index := slices.Index(instance.parked, class); index >= 0 {
		instance.parked = slices.Delete(instance.parked, index, index+1)
	}
	instance.delivery.stored.wake()
}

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
	return slices.Concat(instance.unstored, instance.parked)
}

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
