//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7180
package delivery

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cistore"
)

// HubCIRecords decodes the CI record owner's values without exposing the hub's private reader.
type HubCIRecords struct {
	read    *envoybus.CIRecords
	settler bool
}

// NewHubCIRecords selects the exact repository spelling or the settler's matching spellings.
func NewHubCIRecords(publisher *envoybus.Publisher, settler bool, c clock.Clock) *HubCIRecords {
	return &HubCIRecords{read: publisher.CIRecords(settler, c), settler: settler}
}

// Head preserves the CI record owner's values and error distinctions.
func (r *HubCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	records, maxAge, err := r.read.Head(ctx, owner, repo, number, sha)
	if err != nil {
		return cistore.State{}, false, err
	}
	if r.settler {
		return cistore.FoldHeadRecords(owner, repo, number, sha, maxAge, records)
	}
	return cistore.DecodeHeadRecord(owner, repo, number, sha, records)
}

// BoundedHeadReads bounds the entire head read and preserves timeout classification.
func (r *HubCIRecords) BoundedHeadReads() CIRecords { return boundedHubCIRecords{reader: r} }

type boundedHubCIRecords struct{ reader *HubCIRecords }

func (r boundedHubCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, envoybus.RequestTimeout)
	defer cancel()
	state, held, err := r.reader.Head(ctx, owner, repo, number, sha)
	if errors.Is(err, nats.ErrTimeout) {
		return state, held, hubHeadTimeout{err}
	}
	return state, held, err
}

type hubHeadTimeout struct{ error }

func (e hubHeadTimeout) Timeout() bool { return true }
func (e hubHeadTimeout) Unwrap() error { return e.error }
