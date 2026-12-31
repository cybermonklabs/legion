package notice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const (
	presenceStream   = "KV_" + native.PresenceBucket
	readServiceKey   = "$KV." + native.PresenceBucket + "." + native.ReadServiceKey
	readServiceStale = 90 * time.Second
)

// ReadService is the record that the service which writes the presences keeps of itself, with the time
// at which the server stored it. A zero StoredAt means that there is none.
type ReadService struct {
	native.ReadServiceRecord
	StoredAt time.Time
}

func (s ReadService) isContinuous(now time.Time) bool {
	since := s.StoredAt
	if rested := s.StoredAt.Sub(s.Previous); !s.Since.IsZero() && rested >= 0 && rested <= readServiceStale {
		since = s.Since
	}
	return now.Sub(s.StoredAt) <= readServiceStale && now.Sub(since) >= contracts.SessionLiveWindow
}

func isLive(newest, now time.Time) bool { return now.Sub(newest) <= contracts.SessionLiveWindow }

// Reader reads the store of presences at its leader.
type Reader struct {
	js     jetstream.JetStream
	leader nats.JetStreamContext
}

// NewReader reads the presences through js.
func NewReader(js jetstream.JetStream) (*Reader, error) {
	leader, err := bus.JetStreamOn(js.Conn())
	if err != nil {
		return nil, err
	}
	return &Reader{js: js, leader: leader}, nil
}

// ReadService reads the record of the service that writes the presences. A deleted one reads as none.
func (r *Reader) ReadService(ctx context.Context) (ReadService, error) {
	stored, err := r.leader.GetLastMsg(presenceStream, readServiceKey, nats.Context(ctx))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return ReadService{}, nil
	}
	if err != nil {
		return ReadService{}, fmt.Errorf("notice: read the record of the presences' writer: %w", err)
	}
	if stored.Header.Get("KV-Operation") != "" || stored.Header.Get(jetstream.MarkerReasonHeader) != "" {
		return ReadService{}, nil
	}
	record, err := native.DecodeReadServiceRecord(stored.Data)
	if err != nil {
		return ReadService{}, fmt.Errorf("notice: read the record of the presences' writer: %w", err)
	}
	return ReadService{ReadServiceRecord: record, StoredAt: stored.Time}, nil
}

// Newest reads when the server stored the newest presence of session. It is zero where there is none.
func (r *Reader) Newest(ctx context.Context, session string) (time.Time, error) {
	read, err := presence.ReadSession(ctx, r.js, session)
	var newest time.Time
	for _, entry := range read.Entries {
		if entry.StoredAt.After(newest) {
			newest = entry.StoredAt
		}
	}
	return newest, err
}
