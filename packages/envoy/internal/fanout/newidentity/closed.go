package newidentity

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	stores "github.com/sjawhar/envoy/topology"
)

// ClosedHub reaches the stores after two servers of one set lost their disks, while that set takes the administrator
// alone. Closed has a login for each stream that the closed servers hold, and Servers names those servers. Open
// reaches the mailboxes where they stand on servers that stayed open, and is nil elsewhere.
type ClosedHub struct {
	Closed  map[string]topology.Requester
	Servers []string
	Open    topology.Requester
	Notes   func(context.Context) ([]Note, error)
}

// ReadClosed works out the plan for a loss that no note tells of: the last messages that the servers confirmed can
// have stood on the two lost disks alone. Nobody has written since, so each store counts up to its last number. Every
// store of the closed servers that carries an identity gets a new one. Where only the log's servers are closed, the
// mailboxes get theirs on the open ones. The mailboxes come after all stores but the log, and the log comes last: a
// fan-out that reaches the servers reads the identities of the others once the mailboxes have a new one, and then
// waits for the log.
//
// A store for which a note counts stays as it is: fan-out stays stopped by the note, and Read gives the plan once the
// servers are open.
func ReadClosed(ctx context.Context, hub ClosedHub) (*Plan, error) {
	plan := &Plan{reach: hub.reach, notes: hub.Notes}
	streams, err := hub.streams(plan)
	if err != nil {
		return nil, err
	}
	if plan.Notes, err = hub.Notes(ctx); err != nil {
		return nil, fmt.Errorf("every note has to be readable first: %w", err)
	}
	copied, err := readCopied(ctx, hub.reach(native.MailboxStream))
	if err != nil {
		return nil, err
	}
	for _, stream := range streams {
		s := &store{conn: hub.reach(stream), copied: copied}
		if s.Identity, err = readIdentity(ctx, s.conn, stream); err != nil {
			return nil, err
		}
		if hub.Closed[stream] != nil {
			for _, server := range s.Servers {
				if !slices.Contains(hub.Servers, server) {
					return nil, fmt.Errorf("%s stands on %s too, and nothing shows that this server is closed: name each of the closed servers by an address of its own", stream, server)
				}
			}
		}
		if err := s.takeNotes(plan.Notes); err != nil {
			return nil, err
		}
		if len(s.notes) != 0 {
			plan.Stopped = append(plan.Stopped, stream)
			continue
		}
		renewal, err := s.renewal(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the messages of %s: %w", stream, err)
		}
		isRenewed, err := hub.isRenewed(ctx, s.Identity, renewal.Recovery)
		if err != nil {
			return nil, err
		}
		if !isRenewed {
			plan.Renewals = append(plan.Renewals, renewal)
		}
	}
	return plan, nil
}

func (h ClosedHub) reach(stream string) topology.Requester {
	if h.Open != nil && stream == native.MailboxStream {
		return h.Open
	}
	return h.Closed[stream]
}

func (h ClosedHub) streams(plan *Plan) ([]string, error) {
	isMail, isLog := h.Closed[native.MailboxStream] != nil, h.Closed[bus.Stream] != nil
	switch {
	case !isMail && !isLog:
		return nil, fmt.Errorf("the closed servers hold neither %s nor %s: copy the lost stores back first", native.MailboxStream, bus.Stream)
	case isMail && h.Open != nil:
		return nil, errors.New("the closed servers hold the mailboxes too: leave NATIVE_NATS_URLS and the two token files out")
	case !isMail && h.Open == nil:
		return nil, errors.New("the mailboxes stand on other servers, and get their new identity before the log: give NATIVE_NATS_URLS and the two token files too")
	}
	var streams []string
	for _, row := range stores.Declared() {
		stream := row.Name()
		set, err := stores.ServersOf(stream)
		if err != nil || !row.CarriesStreamID() || stream == native.MailboxStream || set == stores.NativeServers && !isMail || set == stores.LogServers && !isLog {
			continue
		}
		if h.Closed[stream] == nil {
			plan.Absent = append(plan.Absent, stream)
			continue
		}
		streams = append(streams, stream)
	}
	streams = append(streams, native.MailboxStream)
	if isLog {
		streams = append(streams, bus.Stream)
	}
	return streams, nil
}

func (h ClosedHub) isRenewed(ctx context.Context, now topology.Identity, next topology.Recovery) (bool, error) {
	if now.Before == "" || now.Through != next.Through || !now.At.Equal(next.At) {
		return false, nil
	}
	const bucket = "KV_" + native.FanoutBucket
	if now.Stream != native.MailboxStream || h.Closed[bucket] == nil {
		return true, nil
	}
	key, err := native.FanoutLossKey(native.FanoutLossStoreMailboxes)
	if err != nil {
		return false, err
	}
	value, err := bus.LastValue(ctx, bus.JetStreamAPI{Requests: h.Closed[bucket]}, bucket, "$KV."+native.FanoutBucket+"."+key, "")
	if err != nil {
		return false, fmt.Errorf("read which identity of the mailboxes fan-out took up: %w", err)
	}
	if value.Seq == 0 {
		return true, nil
	}
	loss, err := native.DecodeFanoutLoss(value.Data)
	if err != nil {
		return false, fmt.Errorf("read which identity of the mailboxes fan-out took up: %w", err)
	}
	return loss.StreamID != now.ID, nil
}
