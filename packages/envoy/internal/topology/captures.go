package topology

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// Capture is the subjects a run of Apply would add to one stream.
type Capture struct {
	Stream   string
	Subjects []string
}

// AddedCaptures reads each store of stores through conn and returns, without a write, the subjects
// Apply would add to its stream under options: every subject of a stream it would make, its
// create-only captures included and its keyed lanes left out, and each subject its update would set
// on a stream that lacks it. A reserved stream Apply holds or does not make, a copied bucket and an
// unresolved store add nothing. It reads as Apply does, and does not ask options.Admit.
func AddedCaptures(ctx context.Context, conn Requester, stores []topology.Store, options Options) ([]Capture, error) {
	var added []Capture
	for _, store := range stores {
		name := store.Name()
		held, found, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
		if err != nil {
			return added, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		var subjects []string
		switch {
		case !found && store.Unresolved():
		case !found && store.Reserved:
			if options.Hold && options.BeforeCut {
				subjects = store.CreateConfig().Subjects
			}
		case !found:
			if !store.Copied {
				subjects = store.CreateConfig().Subjects
			}
		case !store.Reserved || !options.Hold:
			deployed, err := legacyConfig[nats.StreamConfig](held)
			if err != nil {
				return added, fmt.Errorf("read %s: %w", named(name, ""), err)
			}
			declared, _, _ := declaredSubjects(store, deployed.Subjects)
			subjects = addedSubjects(declared, deployed.Subjects)
		}
		if len(subjects) > 0 {
			added = append(added, Capture{Stream: name, Subjects: subjects})
		}
	}
	return added, nil
}

func addedSubjects(declared, deployed []string) []string {
	var added []string
	for _, subject := range declared {
		if !slices.Contains(deployed, subject) {
			added = append(added, subject)
		}
	}
	return added
}
