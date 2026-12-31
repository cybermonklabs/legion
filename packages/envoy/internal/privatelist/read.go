package privatelist

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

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

// ErrUnknownValue means that nobody can read the value of a private project.
var ErrUnknownValue = errors.New("privatelist: a private project has an unknown value")

type version struct {
	store   string
	last    uint64
	written time.Time
}

func versionOf(info bus.StreamInfo) version {
	return version{info.ID, info.State.LastSeq, info.State.LastTime.UTC()}
}

type reading struct {
	version
	asked time.Time
	List
}

func read(ctx context.Context, api bus.JetStreamAPI, now func() time.Time, stored func(store string, value bus.StreamValue)) (reading, error) {
	asked := now()
	subjects, index, err := bus.ListSubjectsInfo(ctx, api, stream, prefix+">")
	if err != nil {
		return reading{}, err
	}
	got := reading{version: versionOf(index), asked: asked}
	whole := List{visible.PrivateList{State: visible.ListWhole}, make(map[string][]string, len(subjects))}
	var unfinished, unknown []error
	synced, last := false, index.State.LastSeq
	for _, subject := range subjects {
		key, ok := strings.CutPrefix(subject, prefix)
		if !ok {
			return reading{}, fmt.Errorf("privatelist: the index returned %q", subject)
		}
		value, err := bus.LastValue(ctx, api, stream, subject, "privatelist")
		if err != nil {
			return reading{}, err
		}
		if value.Seq == 0 {
			return reading{}, fmt.Errorf("privatelist: the index lists %s, which holds neither a value nor a marker", subject)
		}
		stored(index.ID, value)
		last = max(last, value.Seq)
		if value.Marker || key == bus.PrivateProjectsSyncedKey {
			if err := checkProvenance(value); err != nil {
				unfinished = append(unfinished, fmt.Errorf("the key %s: %w", key, err))
			}
			synced = synced || !value.Marker
			continue
		}
		entry, ok := privacyentry.Decode(value.Data)
		if !ok {
			unknown = append(unknown, fmt.Errorf("the key %s: %w", key, ErrUnknownValue))
		}
		whole.Projects = append(whole.Projects, key)
		whole.Channels[key] = entry.SlackChannels
	}
	if !synced {
		unfinished = append(unfinished, ErrUnsynced)
	}
	switch {
	case len(unfinished) != 0:
		got.State = visible.ListPartial
		return got, errors.Join(append(unfinished, unknown...)...)
	case len(unknown) != 0:
		return got, errors.Join(unknown...)
	}
	got.asked = now()
	settled, err := bus.ReadStreamInfo(ctx, api, stream)
	switch {
	case err != nil:
		return reading{}, err
	case settled.ID != got.store:
		return reading{}, bus.ErrStreamIdentityChanged
	case settled.State.LastSeq < last:
		return reading{}, bus.ErrStreamWentBack
	case versionOf(settled) != got.version:
		return reading{}, errors.New("privatelist: the list changed during the reading")
	}
	got.List = whole
	return got, nil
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
