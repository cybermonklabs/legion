package roleservice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/rolelease"
)

// passSuspended brings the key of each suspended role in step with its lease, so that a loss of the leases
// does not open the role to a soft claim. The marks are listed before the leases, so the leases have each
// role that a session claimed before its mark.
func (e *Engine) passSuspended(ctx context.Context, standing map[string]rolelease.Mark, held []rolelease.Lease) error {
	keys, err := twice(func() ([]string, error) { return e.stores.Links.Keys(ctx, rolelease.SuspendedKeys) })
	roles := map[rolelease.Role]bool{}
	for _, key := range keys {
		role, notRole := rolelease.ParseRole(strings.TrimPrefix(key, strings.TrimSuffix(rolelease.SuspendedKeys, ">")))
		if notRole != nil {
			err = errors.Join(err, notRole)
			continue
		}
		roles[role] = true
	}
	for _, lease := range held {
		if lease.Holder != nil && standing[lease.Holder.Session].Stands == rolelease.Yes {
			roles[lease.Role] = true
		}
	}
	all := slices.SortedFunc(maps.Keys(roles), byProject)
	return errors.Join(err, e.each(ctx, len(all), func(i int) error {
		return e.serve(ctx, all[i], func(ctx context.Context, group Group) error { return e.tidyKey(ctx, group, all[i]) })
	}))
}

func (e *Engine) standingMarks(ctx context.Context) (map[string]rolelease.Mark, error) {
	standing, err := twice(func() (map[string]rolelease.Mark, error) { return e.stores.Marks.Standing(ctx) })
	if err != nil {
		e.signals.marksRead.Set(0)
		return nil, fmt.Errorf("list the suspend marks: %w", err)
	}
	e.signals.marksRead.Set(1)
	return standing, nil
}

func (e *Engine) tidyKey(ctx context.Context, group Group, role rolelease.Role) error {
	f, err := e.read(ctx, group, role, true)
	if err != nil {
		return err
	}
	switch key, do := rolelease.TidyKey(f.Facts); do {
	case rolelease.Write:
		value, err := rolelease.EncodeSuspendedRole(key)
		if err != nil {
			return err
		}
		_, err = e.stores.Links.Write(ctx, rolelease.SuspendedKey(role), value, f.key)
		return err
	case rolelease.Delete:
		_, err := e.stores.Links.Delete(ctx, rolelease.SuspendedKey(role), f.key)
		return err
	}
	return nil
}

func byProject(a, b rolelease.Role) int {
	return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name))
}
