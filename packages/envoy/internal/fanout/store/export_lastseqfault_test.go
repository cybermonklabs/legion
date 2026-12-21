//go:build odatrace

package store

import (
	"context"
	"errors"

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

// AwaitStateRead is, for row C1 of the LoadLastSeq fault cases (lastseqfault_acquire_test.go), the
// join of the read of the partition's state that step 1 started (startStateRead), the write of its
// checkpoint witness among it, as Activate joins it, without the activation's write: it answers
// the read's error once the read ends, or ctx's.
func (c *Contender) AwaitStateRead(ctx context.Context) error {
	if c.stateRead == nil {
		return errors.New("store: no raw state read started")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.stateRead.done:
	}
	return c.stateRead.err
}

// Validate is, for row B9a of the LoadLastSeq fault cases (lastseqfault_authority_test.go), the
// validation record a's term stores on subject before its first record there (validate), made
// alone: a pass reads ENVOY_NOTIFICATIONS' newest message and its pass subject first, which share
// the block the case's fault makes unreadable, so a pass under a fault in place before its reads
// never reaches that record.
func (a *AuthorityWriter) Validate(ctx context.Context, subject string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, err := a.validate(ctx, subject)
	return err
}

// ProvedKeyRecord is, for row B9a of the LoadLastSeq fault cases (lastseqfault_authority_test.go),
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
