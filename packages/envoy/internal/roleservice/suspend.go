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

func (e *Engine) passSuspended(ctx context.Context, marks map[rolelease.MarkName]rolelease.Mark, held []rolelease.Lease) (roles []markedRole, listErr, err error) {
	marked := map[string]bool{}
	for name, mark := range marks {
		if mark.Stands != rolelease.No {
			marked[name.Session] = true
		}
	}
	keys, listErr := twice(func() ([]string, error) { return e.stores.Links.Keys(ctx, rolelease.SuspendedKeys) })
	holders := map[rolelease.Role]rolelease.Holder{}
	for _, key := range keys {
		role, notRole := rolelease.ParseRole(strings.TrimPrefix(key, strings.TrimSuffix(rolelease.SuspendedKeys, ">")))
		if notRole != nil {
			listErr = errors.Join(listErr, notRole)
			continue
		}
		holders[role] = rolelease.Holder{}
	}
	for _, lease := range held {
		if lease.Holder != nil && marked[lease.Holder.Session] {
			holders[lease.Role] = *lease.Holder
		}
	}
	all := slices.SortedFunc(maps.Keys(holders), byProject)
	roles = make([]markedRole, len(all))
	return roles, listErr, e.each(ctx, len(all), func(i int) error {
		roles[i] = markedRole{role: all[i], holder: holders[all[i]]}
		return e.serve(ctx, all[i], func(ctx context.Context, group Group) error {
			tidied, err := e.tidyKey(ctx, group, all[i])
			if err == nil {
				roles[i] = tidied
			}
			return err
		})
	})
}

func (e *Engine) allMarks(ctx context.Context) (AllMarks, error) {
	all, err := twice(func() (AllMarks, error) { return e.stores.Marks.All(ctx) })
	for name, mark := range all.Marks {
		if mark.Stands == rolelease.Unknown {
			err = errors.Join(err, fmt.Errorf("the mark of session %s under owner %s cannot be read", name.Session, name.Owner))
		}
	}
	if err != nil {
		e.signals.marksRead.Set(0)
		return all, fmt.Errorf("read the suspend marks: %w", err)
	}
	e.signals.marksRead.Set(1)
	return all, nil
}

func (e *Engine) tidyKey(ctx context.Context, group Group, role rolelease.Role) (markedRole, error) {
	for range writeTries {
		f, err := e.read(ctx, group, role, keyBeforeLease)
		if err != nil {
			return markedRole{}, err
		}
		landed := true
		key, do := rolelease.TidyKey(f.Facts)
		switch do {
		case rolelease.Write:
			value, err := rolelease.EncodeSuspendedRole(key)
			if err != nil {
				return markedRole{}, err
			}
			if landed, err = e.stores.Links.Write(ctx, rolelease.SuspendedKey(role), value, f.key); err != nil {
				return markedRole{}, err
			}
		case rolelease.Delete:
			if landed, err = e.stores.Links.Delete(ctx, rolelease.SuspendedKey(role), f.key); err != nil {
				return markedRole{}, err
			}
		}
		if !landed {
			continue
		}
		tidied := markedRole{role: role, read: true, mark: f.Mark.Stands}
		if holder := f.Named(); holder != nil {
			tidied.holder = *holder
			tidied.keyed = do != rolelease.Delete && key.Session == holder.Session
		}
		return tidied, nil
	}
	return markedRole{}, errContended
}

func byProject(a, b rolelease.Role) int {
	return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name))
}
