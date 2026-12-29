package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// GroupsUsage is what Groups takes.
const GroupsUsage = `groups                       print the record of each group in both of its stores
groups note-loss             note that the leases were lost, as of now
groups note-restore          note that mail or links were lost or restored, as of now
groups list [<role>...]      give the small group these roles, each as <PROJECT>.<role>
groups write <small> <rest>  write both records whole, where the stores hold no good one
`

// ErrGroupsUsage says that Groups was called with other arguments than GroupsUsage names.
var ErrGroupsUsage = errors.New("the arguments of groups are wrong")

const groupsLimit = time.Minute

var groupKeys = []string{bus.RoleGroupSmall, bus.RoleGroupRest}

// Groups writes the records of the groups for an operator, in both of their stores and in the right order, and
// prints what it wrote. A person who writes them by hand can forget the number, and then nobody follows the record.
// It signs in as the service does, serves nothing and ends.
func Groups(ctx context.Context, values Values, args []string, out io.Writer, logger *slog.Logger) error {
	change, err := groupsChange(args, time.Now())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, groupsLimit)
	defer cancel()
	option, _ := natscred.RoleStorage(values.credential)
	conn, err := connect("envoy-role-service-groups", values.NATSURLs, option, natsgrant.RoleStorageInbox, logger)
	if err != nil {
		return fmt.Errorf("connect to NATS: %w", err)
	}
	defer conn.Close()
	stores, err := rolestore.OpenGroups(ctx, conn, logger)
	if err != nil {
		return err
	}
	if change != nil {
		if err := change(ctx, stores); err != nil {
			return err
		}
	}
	return printGroups(ctx, stores, out)
}

type groupsWrite func(ctx context.Context, stores roles.GroupStores) error

func groupsChange(args []string, now time.Time) (groupsWrite, error) {
	if len(args) == 0 {
		return nil, nil
	}
	verb, args := args[0], args[1:]
	switch {
	case verb == "note-loss" && len(args) == 0:
		return inBoth(func(g *roles.Group) { g.LeasesLostAt = now }), nil
	case verb == "note-restore" && len(args) == 0:
		return inBoth(func(g *roles.Group) { g.RestoredAt = now }), nil
	case verb == "list":
		return giveSmall(args)
	case verb == "write" && len(args) == 2:
		return writeWhole(args, now)
	}
	return nil, ErrGroupsUsage
}

func inBoth(note func(g *roles.Group)) groupsWrite {
	return func(ctx context.Context, stores roles.GroupStores) error {
		var failed []error
		for _, key := range groupKeys {
			_, err := stores.WriteGroup(ctx, key, func(before roles.Group, found bool) (roles.Group, error) {
				if !found {
					return roles.Group{}, roles.ErrNoGroup
				}
				note(&before)
				return before, nil
			})
			if err != nil {
				failed = append(failed, fmt.Errorf("%s has no such note yet, so run this again: %w", key, err))
			}
		}
		return errors.Join(failed...)
	}
}

func giveSmall(names []string) (groupsWrite, error) {
	for _, name := range names {
		if _, role := contracts.ParseRoleClaimKey(name); !roles.ValidClaimKey(name) || strings.HasPrefix(role, "legion-") {
			return nil, fmt.Errorf("%w: %q is no role of the small group: give each as <PROJECT>.<role>, and no Legion role", ErrGroupsUsage, name)
		}
	}
	return func(ctx context.Context, stores roles.GroupStores) error {
		rest, err := stores.ReadGroup(ctx, bus.RoleGroupRest)
		if err != nil {
			return err
		}
		_, err = stores.WriteGroup(ctx, bus.RoleGroupSmall, func(small roles.Group, found bool) (roles.Group, error) {
			for key, g := range map[string]roles.Group{bus.RoleGroupSmall: small, bus.RoleGroupRest: rest.Group} {
				if g.Side != roles.GroupListener || !g.StartedAt.IsZero() {
					return roles.Group{}, fmt.Errorf("the list changes only while both groups are with the listener and no move is begun, and %s is not", key)
				}
			}
			small.Roles = slices.Clone(names)
			return small, nil
		})
		return err
	}, nil
}

func writeWhole(texts []string, now time.Time) (groupsWrite, error) {
	given := map[string]roles.Group{}
	for i, key := range groupKeys {
		group, err := roles.DecodeGroup(key, []byte(texts[i]))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrGroupsUsage, err)
		}
		given[key] = group
	}
	return func(ctx context.Context, stores roles.GroupStores) error {
		var failed []error
		for _, key := range groupKeys {
			_, err := stores.WriteGroup(ctx, key, func(before roles.Group, found bool) (roles.Group, error) {
				group := given[key]
				switch {
				case !found:
					group.LeasesLostAt = now
				case group.Number <= before.Number:
					return roles.Group{}, fmt.Errorf("a store holds a good record with the number %d, so none is written over it", before.Number)
				}
				return group, nil
			})
			if err != nil {
				failed = append(failed, fmt.Errorf("%s is not written: %w", key, err))
			}
		}
		return errors.Join(failed...)
	}, nil
}

func printGroups(ctx context.Context, stores roles.GroupStores, out io.Writer) error {
	for _, key := range groupKeys {
		for _, at := range []struct {
			bucket string
			store  roles.GroupStore
		}{{bus.RoleGroupsBucket, stores.First}, {bus.RoleGroupsCopyBucket, stores.Copy}} {
			text, _, err := at.store.Read(ctx, key)
			switch {
			case err != nil:
				text = []byte("cannot be read: " + err.Error())
			case text == nil:
				text = []byte("no record")
			}
			if _, err := fmt.Fprintf(out, "%s %s %s\n", at.bucket, key, text); err != nil {
				return err
			}
		}
	}
	return nil
}
