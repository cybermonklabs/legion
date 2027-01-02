package serviceside

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/rolelease"
)

func deletion(f atleader.Found) bool {
	return f.Header.Get("KV-Operation") != "" || f.Header.Get("Nats-Marker-Reason") != ""
}

func isRecord(value []byte) bool {
	var record struct {
		V *int64 `json:"v"`
	}
	return json.Unmarshal(value, &record) == nil && record.V != nil
}

// leaseOf is the lease in the newest good value, as the role service reads it. It is false if nobody has a record there.
func leaseOf(role rolelease.Role, values []atleader.Found) (rolelease.Lease, bool, error) {
	for _, f := range slices.Backward(values) {
		switch {
		case deletion(f):
			return rolelease.Lease{}, false, nil
		case isRecord(f.Data):
			lease, err := rolelease.DecodeLease(role, f.Data)
			return lease, err == nil, err
		}
	}
	if len(values) == 0 {
		return rolelease.Lease{}, false, nil
	}
	return rolelease.Lease{}, false, fmt.Errorf("%w: each of its %d values is spoiled", rolelease.ErrUnreadable, len(values))
}

func (s *Side) readLeases(ctx context.Context, q question) (cutoff rolemove.CutoffRead, holders []rolemove.Holder, err error) {
	at := rolemove.Store{Kind: rolemove.StoreLeases}
	subject := leaseSubjects + contracts.CutoffKey(s.group)
	_, lost, err := s.leases.catchUp(ctx, func() bool {
		last, _ := s.leases.newest(subject)
		return last.Seq >= q.after[at]
	})
	if err != nil {
		return cutoff, nil, err
	}
	if len(lost) > 0 {
		return cutoff, nil, fmt.Errorf("the leader of %s lists %s and cannot read it", s.leases.from.Name, strings.Join(lost, ", "))
	}
	cutoff = rolemove.CutoffRead{Store: at, Keeps: leasesKeep}
	for subject, values := range s.leases.held {
		key := strings.TrimPrefix(subject, leaseSubjects)
		if key == contracts.CutoffKey(s.group) {
			for _, f := range values {
				said := contracts.ReadCutoff(f.Data)
				cutoff.Values = append(cutoff.Values, rolemove.CutoffValue{Number: said.Number, Revision: f.Seq, At: f.At, Foreign: !said.Ours})
			}
			continue
		}
		role, noRole := rolelease.ParseRole(key)
		if contracts.IsCutoffKey(key) || noRole != nil || !q.asks(role) {
			continue
		}
		lease, stands, err := leaseOf(role, values)
		if err != nil {
			return cutoff, nil, fmt.Errorf("the lease of role %s: %w", key, err)
		}
		if stands {
			holders = append(holders, rolemove.Holder{Lease: lease})
		}
	}
	slices.SortFunc(holders, func(a, b rolemove.Holder) int { return cmp.Compare(a.Lease.Role.Key(), b.Lease.Role.Key()) })
	return cutoff, holders, nil
}
