package topology

import (
	"fmt"
	"slices"
)

// WithMarkOwners returns the rows of stores with the three readers of each owner (OwnerReaders) on the
// rows that they read, sorted by owner. A caller joins all its owners in one call, since a second one
// does not see which owners the rows have already. An owner is refused where stores lacks a row that it
// reads: without that reader it would wait for an answer that never comes, and nothing would say so. The
// reader on SessionMarksBucket names the empty identity, since the store has none until it is made:
// whoever makes the store gives the reader its identity.
func WithMarkOwners(stores []Store, owners []string) ([]Store, error) {
	stores = slices.Clone(stores)
	owners = slices.Sorted(slices.Values(owners))
	for i, owner := range owners {
		if i > 0 && owners[i-1] == owner {
			return nil, fmt.Errorf("topology: mark owner %q is named two times", owner)
		}
		readers, err := OwnerReaders("", owner)
		if err != nil {
			return nil, err
		}
		for _, reader := range readers {
			index := slices.IndexFunc(stores, func(s Store) bool { return s.Name() == reader.Stream })
			if index < 0 {
				return nil, fmt.Errorf("topology: mark owner %q reads %s, and no row declares it", owner, reader.Stream)
			}
			stores[index].Consumers = append(slices.Clone(stores[index].Consumers), reader.Consumer)
		}
	}
	return stores, nil
}
