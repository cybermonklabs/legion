package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/rolelease"
)

// heldLeases decodes the copy of the leases, in the order of their keys, and passes over a key that is no
// role. A lease that cannot be decoded is an error beside the others. It gives nil for no copy at all.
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
			undecodable = append(undecodable, err)
			continue
		}
		leases = append(leases, lease)
	}
	return leases, errors.Join(undecodable...)
}

// tidy is the hourly clean-up of the leases and the links. The keys of suspended roles are in step
// after each pass already.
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
	f, err := e.read(ctx, group, role, false)
	if err != nil {
		return err
	}
	next, do := rolelease.TidyLease(f.Facts, false)
	if do == rolelease.Delete {
		mail, unreadable, failed := e.unread(ctx, role)
		next, do = rolelease.TidyLease(f.Facts, failed != nil || len(mail)+unreadable > 0)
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
