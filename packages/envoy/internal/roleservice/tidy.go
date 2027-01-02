package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/rolelease"
)

func (e *Engine) heldLeases(ctx context.Context) (leases []rolelease.Lease, unreadable []rolelease.Role, err error) {
	records, err := twice(func() (map[string][]byte, error) { return e.stores.Held.All(ctx) })
	if err != nil {
		return nil, nil, fmt.Errorf("the copy of the leases: %w", err)
	}
	leases = make([]rolelease.Lease, 0, len(records))
	var undecodable []error
	for _, key := range slices.Sorted(maps.Keys(records)) {
		role, err := rolelease.ParseRole(key)
		if err != nil {
			continue
		}
		lease, err := rolelease.DecodeLease(role, records[key])
		if err != nil {
			unreadable, undecodable = append(unreadable, role), append(undecodable, e.decoded(err))
			continue
		}
		leases = append(leases, lease)
	}
	return leases, unreadable, errors.Join(undecodable...)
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
	return errors.Join(leases, e.each(ctx, len(links), func(i int) error { return e.tidyLink(ctx, links[i]) }))
}

func (e *Engine) tidyLease(ctx context.Context, group Group, role rolelease.Role) error {
	f, revision, err := e.facts(ctx, group, role)
	if err != nil {
		return err
	}
	next, do := rolelease.TidyLease(f, false)
	if do == rolelease.Delete {
		var waits bool
		waits, err = e.mailWaits(ctx, role)
		next, do = rolelease.TidyLease(f, waits)
	}
	switch do {
	case rolelease.Write:
		_, err = e.writeLease(ctx, next, revision)
	case rolelease.Delete:
		var landed bool
		if landed, err = e.stores.Leases.Delete(ctx, role.Key(), revision); landed && f.Lease.Holder != nil {
			e.changed(ctx, f.Lease, rolelease.Lease{Role: role})
		}
	}
	return err
}

func (e *Engine) mailWaits(ctx context.Context, role rolelease.Role) (bool, error) {
	for range 2 {
		box, err := e.mailboxOf(ctx, role)
		if err != nil || len(box.Copies)+box.Unreadable > 0 {
			return true, err
		}
	}
	return false, nil
}

func (e *Engine) tidyLink(ctx context.Context, key string) error {
	link, revision, err := e.link(ctx, key)
	if err != nil || link == nil || !link.Over(e.now()) {
		return err
	}
	_, err = e.stores.Links.Delete(ctx, key, revision)
	return err
}
