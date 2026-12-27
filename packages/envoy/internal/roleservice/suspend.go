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

// toldMark names a mark. Its number starts again with each actor and with each binding of one.
type toldMark struct {
	actor           string
	binding, number uint64
}

type keySight struct {
	session string
	// kept says that a loss of the lease would leave the role with the session.
	kept bool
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

// passSuspended brings the key of each suspended role in step with its lease. Then it answers the owner
// of each session whose roles all have their key and no mail. The keys go first: from the answer on, a
// loss of the leases must not open a role to a soft claim. No owner is answered while a lease or a key
// that cannot be read may be of any session, or while a listener may hold roles and mail of the session.
// listErr is that of the lists of the marks and of the leases.
func (e *Engine) passSuspended(ctx context.Context, standing map[string]rolelease.Mark, held []rolelease.Lease, listErr error, servesAll bool) error {
	keys, keysErr := twice(func() ([]string, error) { return e.stores.Links.Keys(ctx, rolelease.SuspendedKeys) })
	holders := map[rolelease.Role]string{}
	for _, key := range keys {
		role, err := rolelease.ParseRole(strings.TrimPrefix(key, strings.TrimSuffix(rolelease.SuspendedKeys, ">")))
		if err != nil {
			keysErr = errors.Join(keysErr, err)
			continue
		}
		holders[role] = ""
	}
	for _, lease := range held {
		if lease.Holder != nil && standing[lease.Holder.Session].Stands == rolelease.Yes {
			holders[lease.Role] = lease.Holder.Session
		}
	}
	roles := slices.SortedFunc(maps.Keys(holders), byProject)
	sights := make([]keySight, len(roles))
	rolesErr := e.each(ctx, len(roles), func(i int) error {
		sights[i].session = holders[roles[i]]
		return e.serve(ctx, roles[i], func(ctx context.Context, group Group) error {
			sight, err := twice(func() (keySight, error) { return e.tidyKey(ctx, group, roles[i]) })
			if err == nil {
				sights[i] = sight
			}
			return err
		})
	})
	of, open := map[string][]rolelease.Role{}, map[string]bool{"": !servesAll || listErr != nil || keysErr != nil}
	for i, sight := range sights {
		of[sight.session] = append(of[sight.session], roles[i])
		open[sight.session] = open[sight.session] || !sight.kept
	}
	err := errors.Join(listErr, keysErr, rolesErr)
	if open[""] {
		return err
	}
	return errors.Join(err, e.answerOwners(ctx, standing, of, open))
}

func (e *Engine) tidyKey(ctx context.Context, group Group, role rolelease.Role) (keySight, error) {
	f, err := e.read(ctx, group, role, true)
	if err != nil {
		return keySight{}, err
	}
	key, do := rolelease.TidyKey(f.Facts)
	landed := true
	switch do {
	case rolelease.Write:
		value, err := rolelease.EncodeSuspendedRole(key)
		if err != nil {
			return keySight{}, err
		}
		if landed, err = e.stores.Links.Write(ctx, rolelease.SuspendedKey(role), value, f.key); err != nil {
			return keySight{}, err
		}
	case rolelease.Delete:
		if landed, err = e.stores.Links.Delete(ctx, rolelease.SuspendedKey(role), f.key); err != nil {
			return keySight{}, err
		}
	}
	holder := f.Named()
	if holder == nil {
		return keySight{kept: true}, nil
	}
	return keySight{holder.Session, landed && f.Mark.Stands == rolelease.Yes}, nil
}

func (e *Engine) answerOwners(ctx context.Context, standing map[string]rolelease.Mark, of map[string][]rolelease.Role, open map[string]bool) error {
	sessions := slices.Sorted(maps.Keys(standing))
	told := make([]toldMark, len(sessions))
	err := e.each(ctx, len(sessions), func(i int) error {
		session := sessions[i]
		mark := standing[session]
		now := toldMark{mark.Actor, mark.Binding, mark.Number}
		if e.pass.told[session] == now {
			told[i] = now
			return nil
		}
		if open[session] {
			return nil
		}
		none, err := e.noneWaits(ctx, mark, of[session])
		if err != nil || !none {
			return err
		}
		if err := e.tellNoneWaits(ctx, session, mark); err != nil {
			return fmt.Errorf("answer the owner of session %s: %w", session, err)
		}
		told[i] = now
		return nil
	})
	e.pass.told = map[string]toldMark{}
	for i, session := range sessions {
		e.pass.told[session] = told[i]
	}
	return err
}

func (e *Engine) noneWaits(ctx context.Context, mark rolelease.Mark, roles []rolelease.Role) (bool, error) {
	for _, role := range roles {
		none := false
		if err := e.serve(ctx, role, func(ctx context.Context, _ Group) error {
			box, err := e.mailboxOf(ctx, role)
			if err != nil {
				return err
			}
			mail, unreadable := e.unread(ctx, role, box)
			none = unreadable == 0 && rolelease.NoneWaits(mark, mail, e.public(ctx)) == rolelease.Yes
			return nil
		}); err != nil || !none {
			return false, err
		}
	}
	return true, nil
}

func byProject(a, b rolelease.Role) int {
	return cmp.Or(strings.Compare(a.Project, b.Project), strings.Compare(a.Name, b.Name))
}
