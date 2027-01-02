package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// OpenOption sets how Open sends its requests.
type OpenOption func(*openOpts)

type openOpts struct{ requestWait time.Duration }

const registryRequestWait = 10 * time.Second

func WithRequestWait(d time.Duration) OpenOption {
	return func(o *openOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

// Registry writes and reads the records of the role claim bucket for the tests of code that still
// reads them. No program opens one.
type Registry struct{ roles bus.KeyValue }

// Open opens the interest and role claim buckets, and makes those that are missing.
func Open(ctx context.Context, conn *nats.Conn, options ...OpenOption) (*Registry, error) {
	opts := openOpts{requestWait: registryRequestWait}
	for _, option := range options {
		option(&opts)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		return nil, err
	}
	if _, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: nats.FileStorage}); err != nil {
		return nil, err
	}
	roles, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: nats.FileStorage})
	if err != nil {
		return nil, err
	}
	return &Registry{roles: roles}, nil
}

func (r *Registry) claim(ctx context.Context, role string) (claim RoleClaim, revision uint64, err error) {
	latest, err := r.roles.GetLatestFromLeader(ctx, role)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return RoleClaim{}, latest.Revision, nil
	}
	if err != nil {
		return RoleClaim{}, 0, fmt.Errorf("read role %s's claim: %w", role, err)
	}
	claim, err = DecodeRoleClaim(latest.Entry.Value())
	if err != nil {
		return RoleClaim{}, 0, err
	}
	claim.Revision = latest.Revision
	return claim, latest.Revision, nil
}

// RoleClaim is role's claim, and the zero claim for a role that no session holds.
func (r *Registry) RoleClaim(ctx context.Context, role string) (RoleClaim, error) {
	claim, _, err := r.claim(ctx, role)
	return claim, err
}

func (r *Registry) RoleHolder(role string) (string, error) {
	claim, err := r.RoleClaim(context.Background(), role)
	return claim.HolderSessionID, err
}

// SetRole gives role to sessionID, whichever session holds it, under a grant and a holder epoch of
// its own.
func (r *Registry) SetRole(sessionID, _, role string, _ bool) (Interest, RoleClaim, error) {
	ctx := context.Background()
	held, revision, err := r.claim(ctx, role)
	if err != nil {
		return Interest{}, RoleClaim{}, err
	}
	now := time.Now()
	epoch := max(uint64(now.UnixMicro()), held.HolderEpoch()+1)
	claim := RoleClaim{
		HolderSessionID: sessionID,
		ClaimedAt:       now.UnixMilli(),
		GrantID:         formatEpochGrantID(epoch, id.New()),
		RenewedAt:       now.UnixMilli(),
	}
	data, err := json.Marshal(claim)
	if err != nil {
		return Interest{}, RoleClaim{}, err
	}
	if claim.Revision, err = r.roles.UpdateWithin(ctx, role, data, revision); err != nil {
		return Interest{}, RoleClaim{}, fmt.Errorf("give role %s to %s: %w", role, sessionID, err)
	}
	return Interest{SessionID: sessionID, Topics: []string{contracts.RoleTopicPrefix + role}, UpdatedAt: now.UnixMilli()}, claim, nil
}

// RoleReleaseAuthority is what Remove releases a role's claim under. Without Force it releases none.
type RoleReleaseAuthority struct{ Force bool }

// Remove releases each role that a lane of topics names and sessionID holds, and answers those roles.
func (r *Registry) Remove(ctx context.Context, sessionID string, topics []string, release RoleReleaseAuthority, _ bus.Sent) ([]string, error) {
	if !release.Force {
		return nil, nil
	}
	var released []string
	for _, topic := range topics {
		role, ok := roleOfTopic(topic)
		if !ok || slices.Contains(released, role) {
			continue
		}
		claim, revision, err := r.claim(ctx, role)
		if err != nil {
			return released, err
		}
		if claim.HolderSessionID != sessionID {
			continue
		}
		if _, err := r.roles.DeleteAt(ctx, role, revision); err != nil {
			return released, fmt.Errorf("release role %s from %s: %w", role, sessionID, err)
		}
		released = append(released, role)
	}
	return released, nil
}
