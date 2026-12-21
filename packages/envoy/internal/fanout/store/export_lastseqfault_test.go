//go:build odatrace

package store

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RecordNonce is recordNonce for row C2 of the LoadLastSeq fault cases
// (lastseqfault_nonce_test.go), which run in the external test package beside the harness. A
// case names its subject before its writers run, and a copy store reaches recordNonce only under
// a copy id derived from a source the case's servers have not stored yet.
func (o *Owner) RecordNonce(ctx context.Context, id, nonce string, source uint64) (string, error) {
	return o.recordNonce(ctx, id, nonce, source)
}

// ProvedKeyRecord is, for row C5 of the LoadLastSeq fault cases (lastseqfault_authority_test.go),
// the sequence of the record of key's chain that partition 0's proof of its standing takes as the
// key's (AuthorityWriter.prove), 0 where it reaches none: the walk back from the subject's last
// message at ENVOY_NOTIFICATIONS' leader (readLast) past every validation record, and from a race
// write past its subject's last real message before it, through o's replica's checks of validation
// records (chainReader.keyBack). It stores no validation record of its own, which prove's walk
// starts below.
func (o *Owner) ProvedKeyRecord(ctx context.Context, key string) (uint64, error) {
	subject := native.AuthorityRecordPrefix + key
	last, found, err := readLast(ctx, o.h, o.log, bus.Stream, subject, subject)
	if err != nil || !found {
		return 0, err
	}
	c, err := newChainReader(ctx, o, "")
	if err != nil {
		return 0, err
	}
	c.keep(last)
	seq, _, err := c.keyBack(ctx, key, last.Sequence, last.Time, last.Sequence)
	return seq, err
}
