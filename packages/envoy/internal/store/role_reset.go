package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

// ClaimReset holds the claim snapshot at an acknowledged reset revision.
type ClaimReset struct {
	Revision uint64
	Absent   bool
	Claim    RoleClaim
}

// ResetRoleClaim fences earlier conditional claim writes on its own fresh connection.
// Its snapshot belongs to the reset acknowledgement, not to a later claim read.
// The caller must separately stop issuers that can read again and issue new writes.
func ResetRoleClaim(ctx context.Context, owner *bus.Client, role string) (ClaimReset, error) {
	if err := ctx.Err(); err != nil {
		return ClaimReset{}, err
	}
	if _, err := rolelease.LeaseKey(1, role); err != nil {
		return ClaimReset{}, fmt.Errorf("reset role claim %q: %w", role, err)
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	attempt, err := owner.NewAttempt(ctx)
	if err != nil {
		return ClaimReset{}, fmt.Errorf("open role claim reset connection: %w", err)
	}
	defer attempt.Close()
	roles, err := bus.OpenKeyValue(ctx, attempt.Connection(), attempt.JS(), bus.RoleClaimBucket)
	if err != nil {
		return ClaimReset{}, fmt.Errorf("open role claim reset bucket: %w", err)
	}
	before, err := roleResetHistory(ctx, attempt)
	if err != nil {
		return ClaimReset{}, err
	}
	const stream = "KV_" + bus.RoleClaimBucket
	subject := "$KV." + bus.RoleClaimBucket + "." + role
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: attempt.APIRequester()}, stream, subject, "role_claim_reset")
	if err != nil {
		return ClaimReset{}, fmt.Errorf("read role %s before reset: %w", role, err)
	}
	result := ClaimReset{Absent: true}
	var body []byte
	var header nats.Header
	if read.Listed {
		if read.Seq == 0 {
			return ClaimReset{}, fmt.Errorf("reset role %s: the leader listed its key without a revision", role)
		}
		raw, answered, err := bus.BoundedOn(ctx, roles, func() (*nats.RawStreamMsg, error) {
			return attempt.JS().GetMsg(stream, read.Seq, nats.Context(ctx))
		})
		if err != nil || !answered {
			return ClaimReset{}, fmt.Errorf("read role %s at reset revision %d: %w", role, read.Seq, err)
		}
		if raw == nil || raw.Sequence != read.Seq || raw.Subject != subject {
			return ClaimReset{}, fmt.Errorf("reset role %s: its indexed revision did not return the same key and revision", role)
		}
		for _, name := range [...]string{"Status", nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp, "Nats-Stream-Source"} {
			if raw.Header.Get(name) != "" {
				return ClaimReset{}, fmt.Errorf("%w: role %s's reset revision was written by the server", ErrMalformedRoleClaim, role)
			}
		}
		switch operation := raw.Header.Get("KV-Operation"); operation {
		case "", "PUT":
			if read.Marker {
				return ClaimReset{}, fmt.Errorf("reset role %s: its indexed marker revision returned a value", role)
			}
			result.Claim, err = DecodeRoleClaim(raw.Data)
			if err != nil {
				return ClaimReset{}, err
			}
			result.Claim.Revision = read.Seq
			result.Absent = false
			body = raw.Data
		case "DEL", "PURGE":
			if !read.Marker || len(raw.Data) != 0 {
				return ClaimReset{}, fmt.Errorf("%w: role %s's reset revision holds an inconsistent marker", ErrMalformedRoleClaim, role)
			}
			if values, exists := raw.Header[roleEpochHeader]; exists {
				if len(values) != 1 {
					return ClaimReset{}, fmt.Errorf("%w: role %s's reset marker has multiple holder epochs", ErrMalformedRoleClaim, role)
				}
				if _, ok := positiveDecimal(values[0]); !ok {
					return ClaimReset{}, fmt.Errorf("%w: role %s's reset marker has an invalid holder epoch", ErrMalformedRoleClaim, role)
				}
			}
			header = make(nats.Header, len(raw.Header))
			for name, values := range raw.Header {
				if !strings.HasPrefix(name, "Nats-") {
					header[name] = values
				}
			}
		default:
			return ClaimReset{}, fmt.Errorf("%w: role %s's reset revision has KV operation %q", ErrMalformedRoleClaim, role, operation)
		}
	}
	mutation := roleMutation{
		kind:       roleMutationReset,
		role:       role,
		revision:   read.Seq,
		epochFloor: parseHeaderEpoch(header),
		body:       body,
		header:     header,
	}
	if !result.Absent {
		mutation.before = knownRoleClaim(result.Claim)
		mutation.after = knownRoleClaim(result.Claim)
		mutation.epochFloor = result.Claim.epochFloor()
	}
	revision, err := writeRoleMutation(ctx, roles, mutation)
	if err != nil {
		return ClaimReset{}, fmt.Errorf("write role %s's claim reset: %w", role, err)
	}
	if revision <= max(read.Seq, before.State.LastSeq) {
		return ClaimReset{}, fmt.Errorf("%w: role %s's reset did not acknowledge a new revision", bus.ErrUnacknowledged, role)
	}
	after, err := roleResetHistory(ctx, attempt)
	if err != nil {
		return ClaimReset{}, err
	}
	if !before.Created.Equal(after.Created) ||
		before.Config.Metadata[bus.StreamIDMetadataKey] != after.Config.Metadata[bus.StreamIDMetadataKey] ||
		after.State.FirstSeq < before.State.FirstSeq || after.State.LastSeq < revision ||
		roleResetRaftGroup(before) != roleResetRaftGroup(after) {
		return ClaimReset{}, fmt.Errorf("reset role %s: the claim stream's history changed during the reset", role)
	}
	if err := ctx.Err(); err != nil {
		return ClaimReset{}, err
	}
	result.Revision = revision
	if !result.Absent {
		result.Claim.Revision = revision
	}
	return result, nil
}

func roleResetHistory(ctx context.Context, attempt *bus.Client) (*nats.StreamInfo, error) {
	const stream = "KV_" + bus.RoleClaimBucket
	reply, err := attempt.APIRequester().RequestWithContext(ctx, "$JS.API.STREAM.INFO."+stream, nil)
	if err != nil {
		return nil, fmt.Errorf("read claim reset stream history: %w", err)
	}
	var response struct {
		Error *nats.APIError `json:"error"`
		*nats.StreamInfo
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return nil, fmt.Errorf("decode claim reset stream history: %w", err)
	}
	if response.Error != nil {
		return nil, fmt.Errorf("read claim reset stream history: %w", response.Error)
	}
	info := response.StreamInfo
	if info == nil || info.Config.Name != stream || info.Created.IsZero() {
		return nil, errors.New("claim reset stream history has no stream identity")
	}
	if info.Cluster == nil {
		if attempt.Connection().ConnectedClusterName() != "" || info.Config.Replicas > 1 {
			return nil, errors.New("claim reset stream history names no leader")
		}
		return info, nil
	}
	if info.Cluster.Leader == "" || info.Config.Replicas > 1 && info.Cluster.LeaderSince == nil ||
		slices.ContainsFunc(info.Cluster.Replicas, func(peer *nats.PeerInfo) bool {
			return peer != nil && peer.Name == info.Cluster.Leader
		}) {
		return nil, errors.New("claim reset stream history did not come from a serving leader")
	}
	return info, nil
}

func roleResetRaftGroup(info *nats.StreamInfo) string {
	if info.Cluster == nil {
		return ""
	}
	return info.Cluster.RaftGroup
}
