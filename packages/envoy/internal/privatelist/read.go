package privatelist

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	stream = "KV_" + bus.PrivateProjectsBucket
	prefix = "$KV." + bus.PrivateProjectsBucket + "."
)

// List is the list of private projects. Channels has the Slack channels of each project, and nil for one whose channels
// nobody knows. All who judge by a list share it, so nobody may change it.
type List struct {
	visible.PrivateList
	Channels map[string][]string
}

// ErrUnsynced means that the list has no key synced, so it may be short.
var ErrUnsynced = errors.New("privatelist: the private projects have no synced key")

// ErrProvenance means that the stored header of synced or of a delete does not show that Dispatch wrote it.
var ErrProvenance = errors.New("privatelist: a private project's completion or deletion has no valid conditional-write proof")

// Read reads the list at the leader of its stream. It gives a partial list beside ErrUnsynced and ErrProvenance, and an
// unread one beside another error: no list is short because a key that the index names could not be read.
func Read(ctx context.Context, api bus.JetStreamAPI) (List, error) {
	subjects, index, err := bus.ListSubjectsInfo(ctx, api, stream, prefix+">")
	if err != nil {
		return List{}, err
	}
	partial := List{PrivateList: visible.PrivateList{State: visible.ListPartial}}
	whole := List{visible.PrivateList{State: visible.ListWhole}, make(map[string][]string, len(subjects))}
	synced, last := false, index.State.LastSeq
	for _, subject := range subjects {
		key, ok := strings.CutPrefix(subject, prefix)
		if !ok {
			return List{}, fmt.Errorf("privatelist: the index returned %q", subject)
		}
		value, err := bus.LastValue(ctx, api, stream, subject, "privatelist")
		if err != nil {
			return List{}, err
		}
		if value.Seq == 0 {
			return List{}, fmt.Errorf("privatelist: the index lists %s, which holds neither a value nor a marker", subject)
		}
		last = max(last, value.Seq)
		if value.Marker || key == bus.PrivateProjectsSyncedKey {
			if err := checkProvenance(value); err != nil {
				return partial, err
			}
		}
		if value.Marker {
			continue
		}
		if key == bus.PrivateProjectsSyncedKey {
			synced = true
			continue
		}
		entry, ok := privacyentry.Decode(value.Data)
		if !ok {
			return List{}, fmt.Errorf("privatelist: the private project %s has an unknown value", key)
		}
		whole.Projects = append(whole.Projects, key)
		whole.Channels[key] = entry.SlackChannels
	}
	if !synced {
		return partial, ErrUnsynced
	}
	settled, err := bus.ReadStreamInfo(ctx, api, stream)
	switch {
	case err != nil:
		return List{}, err
	case settled.ID != index.ID:
		return List{}, bus.ErrStreamIdentityChanged
	case settled.State.LastSeq < last:
		return List{}, bus.ErrStreamWentBack
	case settled.State.LastSeq != index.State.LastSeq:
		return List{}, errors.New("privatelist: the list changed during the reading")
	}
	return whole, nil
}

func checkProvenance(value bus.StreamValue) error {
	if !value.Marker {
		if err := listenerwire.CheckOperatorEndKey(value.Header); err != nil {
			return fmt.Errorf("%w: %w", ErrProvenance, err)
		}
		return nil
	}
	const expected = "Nats-Expected-Last-Subject-Sequence"
	header, err := listenerwire.CheckStoredHeaderBlock(value.Header, []string{"KV-Operation", expected})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProvenance, err)
	}
	if len(header) != 2 || len(header["KV-Operation"]) != 1 || header["KV-Operation"][0] != "DEL" || len(header[expected]) != 1 {
		return ErrProvenance
	}
	if _, err := strconv.ParseUint(header[expected][0], 10, 62); err != nil {
		return fmt.Errorf("%w: %w", ErrProvenance, err)
	}
	return nil
}
