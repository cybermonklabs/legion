package topology

import (
	"context"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/topology"
)

// Capture is the subjects a run of Apply would add to one stream.
type Capture struct {
	Stream   string
	Subjects []string
}

// AddedCaptures reads each store of stores through conn and returns, without a write, the subjects
// Apply would add to its stream under options: every subject of a stream it would make, its keyed
// lanes left out, and each subject its update would set on a stream that lacks it. A reserved stream
// Apply holds, a store it names missing, one that waits for the hub's accounts and an unresolved one add
// nothing. It reads as Apply does, and does not ask options.Withheld.
func AddedCaptures(ctx context.Context, conn Requester, stores []topology.Store, options Options) ([]Capture, error) {
	var added []Capture
	for _, store := range stores {
		name := store.Name()
		held, found, code, err := readConfig(ctx, conn, streamInfoSubject(name), errCodeStreamNotFound)
		eventline.APIErrorCode("AddedCaptures", "STREAM.INFO", code)
		if err != nil {
			return added, fmt.Errorf("read %s: %w", named(name, ""), err)
		}
		var subjects []string
		switch {
		case !found && store.Unresolved():
		case !found:
			if options.makes(store) {
				subjects = store.CreateConfig().Subjects
			}
		case !store.Reserved || !options.Hold:
			deployed, err := legacyConfig[nats.StreamConfig](held.config)
			if err != nil {
				return added, fmt.Errorf("read %s: %w", named(name, ""), err)
			}
			declared, _ := declaredSubjects(store, deployed.Subjects)
			for _, subject := range declared {
				if !slices.Contains(deployed.Subjects, subject) {
					subjects = append(subjects, subject)
				}
			}
		}
		if len(subjects) > 0 {
			added = append(added, Capture{Stream: name, Subjects: subjects})
		}
	}
	return added, nil
}
