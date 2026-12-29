package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (e *Engine) heldLeases(ctx context.Context) ([]rolelease.Lease, error) {
	records, err := twice(func() (map[string][]byte, error) { return e.stores.Held.All(ctx) })
	if err != nil {
		return nil, fmt.Errorf("the copy of the leases: %w", err)
	}
	leases := make([]rolelease.Lease, 0, len(records))
	var undecodable []error
	for _, key := range slices.Sorted(maps.Keys(records)) {
		role, err := rolelease.ParseRole(key)
		if err != nil {
			continue
		}
		lease, err := rolelease.DecodeLease(role, records[key])
		if err != nil {
			undecodable = append(undecodable, e.decoded(err))
			continue
		}
		leases = append(leases, lease)
	}
	return leases, errors.Join(undecodable...)
}

func (e *Engine) tidy(ctx context.Context, held []rolelease.Lease) error {
	leases := e.each(ctx, len(held), func(i int) error {
		role := held[i].Role
		return e.serve(ctx, role, func(ctx context.Context, group Group) error { return e.tidyLease(ctx, group, role) })
	})
	links, err := e.stores.Links.Keys(ctx, rolelease.Links)
	if err != nil {
		return errors.Join(leases, fmt.Errorf("list the links: %w", err))
	}
	slices.Sort(links)
	return errors.Join(leases, e.each(ctx, len(links), func(i int) error { return e.tidyLink(ctx, links[i]) }), e.tidyAnswers(ctx))
}

// tidyAnswers deletes the answers without a mark on which nothing rests any more: their session has no role, no key of
// one, and no link, so no mail can come for it and nobody asks for its chain. An answer is read before what could rest
// on it, and is deleted at that revision, so one that a pass or a claim has written since stays.
func (e *Engine) tidyAnswers(ctx context.Context) error {
	keys, err := e.stores.Links.Keys(ctx, rolelease.AnswerKeys)
	if err != nil {
		return fmt.Errorf("list the answers to the suspend marks: %w", err)
	}
	type unmarked struct {
		key, session string
		revision     uint64
	}
	found := make([]unmarked, len(keys))
	failed := e.each(ctx, len(keys), func(i int) error {
		name, ok := native.ParseMarkKey(keys[i])
		if !ok {
			return nil
		}
		answer, revision, err := e.answer(ctx, keys[i])
		if err == nil && answer != nil && e.mark(ctx, rolelease.MarkName{Owner: name.Owner, Session: name.Session}).Stands == rolelease.No {
			found[i] = unmarked{keys[i], name.Session, revision}
		}
		return err
	})
	found = slices.DeleteFunc(found, func(u unmarked) bool { return u.key == "" })
	if len(found) == 0 {
		return failed
	}
	busy, err := e.sessionsAtRoles(ctx)
	if err != nil {
		return errors.Join(failed, err)
	}
	return errors.Join(failed, e.each(ctx, len(found), func(i int) error {
		if busy[found[i].session] {
			return nil
		}
		_, err := e.stores.Links.Delete(ctx, found[i].key, found[i].revision)
		return err
	}))
}

// sessionsAtRoles is every session that a lease, the key of a suspended role or a link names.
func (e *Engine) sessionsAtRoles(ctx context.Context) (map[string]bool, error) {
	busy := map[string]bool{}
	held, err := e.heldLeases(ctx)
	if err != nil {
		return nil, err
	}
	for _, lease := range held {
		if lease.Holder != nil {
			busy[lease.Holder.Session] = true
		}
	}
	var mu sync.Mutex
	names := func(sessions ...string) {
		mu.Lock()
		defer mu.Unlock()
		for _, session := range sessions {
			busy[session] = true
		}
	}
	suspended, keysErr := e.stores.Links.Keys(ctx, rolelease.SuspendedKeys)
	links, linksErr := e.stores.Links.Keys(ctx, rolelease.Links)
	if err := errors.Join(keysErr, linksErr); err != nil {
		return nil, fmt.Errorf("list the keys of suspended roles and the links: %w", err)
	}
	return busy, errors.Join(e.each(ctx, len(suspended), func(i int) error {
		role, err := rolelease.ParseSuspendedKey(suspended[i])
		if err != nil {
			return err
		}
		key, _, err := e.suspendedRole(ctx, role)
		if err == nil && key != nil {
			names(key.Session)
		}
		return err
	}), e.each(ctx, len(links), func(i int) error {
		link, _, err := e.link(ctx, links[i])
		if err == nil && link != nil {
			names(link.Session, link.Replaced)
		}
		return err
	}))
}

func (e *Engine) tidyLease(ctx context.Context, group Group, role rolelease.Role) error {
	f, err := e.read(ctx, group, role, keyIfWanted)
	if err != nil {
		return err
	}
	next, do := rolelease.TidyLease(f.Facts, false)
	if do == rolelease.Delete {
		box, failed := e.mailboxOf(ctx, role)
		next, do = rolelease.TidyLease(f.Facts, failed != nil || len(box.Copies)+box.Unreadable > 0)
		err = failed
	}
	switch do {
	case rolelease.Write:
		_, err = e.writeLease(ctx, next, f.lease)
	case rolelease.Delete:
		var landed bool
		if landed, err = e.stores.Leases.Delete(ctx, role.Key(), f.lease); landed && f.Lease.Holder != nil {
			e.changed(ctx, f.Lease, rolelease.Lease{Role: role})
		}
	}
	return err
}

func (e *Engine) tidyLink(ctx context.Context, key string) error {
	link, revision, err := e.link(ctx, key)
	if err != nil || link == nil || !link.Over(e.now()) {
		return err
	}
	_, err = e.stores.Links.Delete(ctx, key, revision)
	return err
}
