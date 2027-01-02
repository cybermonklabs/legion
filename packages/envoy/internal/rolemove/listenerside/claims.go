package listenerside

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/rolelease"
)

const knownSubjects = "$KV." + bus.KnownSessionBucket + "."

type claimsRead struct {
	from leader
	last uint64
	held map[string]found
}

func newClaimsRead(from leader) *claimsRead {
	return &claimsRead{from: from, held: map[string]found{}}
}

func (c *claimsRead) catchUp(ctx context.Context, cutoff string, after []rolemove.OwnCutoff) error {
	holds := func() bool {
		return !slices.ContainsFunc(after, func(own rolemove.OwnCutoff) bool {
			return own.Store.Kind == rolemove.StoreClaims && c.held[cutoff].seq < own.Revision
		})
	}
	var patience atleader.Patience
	for compared := 0; ; {
		if err := c.readOn(ctx); err != nil {
			return err
		}
		if !holds() {
			if err := patience.Pause(ctx); err != nil {
				return fmt.Errorf("the leader of %s shows nothing of a write that it confirmed before: %w", c.from.stream, err)
			}
			continue
		}
		state, err := c.from.state(ctx)
		if err != nil {
			return err
		}
		held := uint64(len(c.held))
		switch compared++; {
		case held == state.Messages && state.Last >= c.last:
			return nil
		case compared < readCompare:
		case held > state.Messages:
			*c = *newClaimsRead(c.from)
			return errors.New("holder records that were read are gone, so the next reading starts anew")
		default:
			return fmt.Errorf("the leader of %s holds %d records, and %d of them can be read", c.from.stream, state.Messages, held)
		}
	}
}

func (c *claimsRead) readOn(ctx context.Context) error {
	for {
		f, err := c.from.next(ctx, c.last+1, claimSubjects+">")
		if noMessage(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("the holder records are read up to %d: %w", c.last, err)
		}
		if f.seq <= c.last {
			return fmt.Errorf("the leader of %s answered with message %d, which was not asked for", c.from.stream, f.seq)
		}
		c.held[f.subject], c.last = f, f.seq
	}
}

func holderOf(role rolelease.Role, f found) (rolemove.Holder, error) {
	if len(f.data) == 0 {
		return rolemove.Holder{Lease: rolelease.Lease{Role: role, Epoch: store.ReleasedRoleEpoch(f.header), ReleasedAt: f.at}}, nil
	}
	claim, err := store.DecodeRoleClaim(f.data)
	if err != nil {
		return rolemove.Holder{}, err
	}
	return rolemove.Holder{
		Lease: rolelease.Lease{Role: role, Epoch: claim.HolderEpoch(), Holder: &rolelease.Holder{
			Session: claim.HolderSessionID, Process: claim.ClientInstanceID, ClaimedAt: moment(claim.ClaimedAt),
		}},
		HandedBack: claim.HandedBack, RenewedAt: moment(claim.LastAnsweredAt()), NoProcess: claim.RenewedWithoutProcess,
	}, nil
}

func moment(millis int64) time.Time {
	if millis == 0 {
		return time.Time{}
	}
	return time.UnixMilli(millis)
}

func (c *claimsRead) holders(q question) ([]rolemove.Holder, error) {
	var holders []rolemove.Holder
	for subject, f := range c.held {
		key := strings.TrimPrefix(subject, claimSubjects)
		if contracts.IsCutoffKey(key) {
			continue
		}
		role, err := rolelease.ParseRole(key)
		if err != nil {
			return nil, fmt.Errorf("the holder record %q names no role: %w", key, err)
		}
		if !q.asks(role) {
			continue
		}
		holder, err := holderOf(role, f)
		if err != nil {
			return nil, fmt.Errorf("the holder record of role %s: %w", key, err)
		}
		holders = append(holders, holder)
	}
	slices.SortFunc(holders, func(a, b rolemove.Holder) int { return cmp.Compare(a.Lease.Role.Key(), b.Lease.Role.Key()) })
	return holders, nil
}

type registrations func(ctx context.Context, sessionID string) (session.KnownSession, error)

type registered struct {
	principal string
	sees      rolelease.Visibility
}

func registrationOf(record session.KnownSession) registered {
	if !record.ScopeRecorded() {
		return registered{}
	}
	broker, known := record.ScopeCredential()
	if !known {
		return registered{}
	}
	said := registered{principal: rolelease.PrincipalDigest(record.Principal), sees: rolelease.Visibility{Known: true}}
	if broker {
		projects := session.TokenProjects{Named: record.ScopeProjects(), Refused: record.ScopeRefusedProjects()}.Received()
		slices.Sort(projects)
		said.sees.Projects = slices.Compact(projects)
	}
	return said
}

type knownRead struct {
	from leader
	last uint64
	said map[string]registered
}

func (k *knownRead) catchUp(ctx context.Context, again bool) error {
	if again || k.last == 0 {
		state, err := k.from.state(ctx)
		if err != nil {
			return fmt.Errorf("the store %s cannot be read, and only it says which person is behind a session that holds a role: %w", k.from.stream, err)
		}
		k.last, k.said = state.Last, map[string]registered{}
		return nil
	}
	for {
		f, err := k.from.next(ctx, k.last+1, knownSubjects+">")
		if noMessage(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("the registrations are read up to %d: %w", k.last, err)
		}
		if f.seq <= k.last {
			return fmt.Errorf("the leader of %s answered with message %d, which was not asked for", k.from.stream, f.seq)
		}
		delete(k.said, strings.TrimPrefix(f.subject, knownSubjects))
		k.last = f.seq
	}
}

func (s *Side) register(ctx context.Context, holders []rolemove.Holder, again bool) error {
	if err := s.known.catchUp(ctx, again); err != nil {
		return err
	}
	var names []string
	for _, h := range holders {
		if h.Lease.Holder == nil {
			continue
		}
		if _, known := s.known.said[h.Lease.Holder.Session]; !known {
			names = append(names, h.Lease.Holder.Session)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	said := make([]registered, len(names))
	reads, ctx := errgroup.WithContext(ctx)
	reads.SetLimit(atOnce)
	for i, name := range names {
		reads.Go(func() error {
			ctx, cancel := context.WithTimeout(ctx, atleader.AnswerLimit)
			defer cancel()
			record, err := s.sessions(ctx, name)
			if errors.Is(err, nats.ErrKeyNotFound) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read the registration of session %s: %w", name, err)
			}
			said[i] = registrationOf(record)
			return nil
		})
	}
	if err := reads.Wait(); err != nil {
		return err
	}
	for i, name := range names {
		s.known.said[name] = said[i]
	}
	for _, h := range holders {
		if h.Lease.Holder != nil {
			said := s.known.said[h.Lease.Holder.Session]
			h.Lease.Holder.Principal, h.Lease.Holder.Sees = said.principal, said.sees
		}
	}
	return nil
}
