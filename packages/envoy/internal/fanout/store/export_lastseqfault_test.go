//go:build odatrace

package store

import (
	"context"
	"errors"
	"fmt"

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

// Validate is, for rows B9a and B9b of the LoadLastSeq fault cases (lastseqfault_authority_test.go),
// the validation record a's term stores on subject before its first record there (validate), made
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

// PassLead is, for row B9b of the LoadLastSeq fault cases (lastseqfault_authority_test.go), what
// partition 0's takeover reads of both pass subjects and decides from them before it writes
// (takeOverLocked): R, ENVOY_NOTIFICATIONS' pass subject's last message, and N, the newest pass at
// or before it, each 0 for none, and the lead it classifies (classify), named as leadNames names
// it.
type PassLead struct {
	R, Newest uint64
	Lead      string
}

// LeadZero is PassLead's Lead where ENVOY_CONTROL's newest copy is ENVOY_NOTIFICATIONS' newest
// pass, so the takeover repairs nothing.
const LeadZero = "a lead of zero, so nothing is repaired"

var leadNames = map[leadKind]string{
	leadRestored: "a restore of ENVOY_NOTIFICATIONS since its newest pass, so no copy is written",
	leadBehind:   "ENVOY_CONTROL behind, so no copy is written",
	leadZero:     LeadZero,
	leadOne:      "a lead of one, which the takeover repairs by storing ENVOY_CONTROL's newest copy as a pass",
	leadBroken:   "a broken lead, at which the owner stops",
}

// ReadPassLead is PassLead as a's takeover reads it, writing nothing: both pass subjects together
// (readBothLocked), then ENVOY_CONTROL's side from its pass subject's last message as read, where
// the takeover reads it from the message its validation record there proved the last.
func (a *AuthorityWriter) ReadPassLead(ctx context.Context) (PassLead, error) {
	return a.readPassLead(ctx, nil)
}

// ReadPassLeadStartingAtZero is ReadPassLead through row B9b's planted takeover reader, which takes
// a validation record naming no predecessor as the pass chain's start (newestPassStartingAtZero).
func (a *AuthorityWriter) ReadPassLeadStartingAtZero(ctx context.Context) (PassLead, error) {
	return a.readPassLead(ctx, func(ctx context.Context, r bus.SubjectMessage) (*passLinkAt, error) {
		c, err := newChainReader(ctx, a.owner, "")
		if err != nil {
			return nil, err
		}
		return newestPassStartingAtZero(ctx, c, r)
	})
}

// readPassLead is ReadPassLead with N walked again from R by newest where it is not nil.
func (a *AuthorityWriter) readPassLead(ctx context.Context, newest func(context.Context, bus.SubjectMessage) (*passLinkAt, error)) (PassLead, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tip, s, err := a.readBothLocked(ctx)
	if err != nil {
		return PassLead{}, err
	}
	if newest != nil && s.r != nil {
		if s.n, err = newest(ctx, *s.r); err != nil {
			return PassLead{}, err
		}
	}
	var from uint64
	if tip.found {
		from = tip.msg.Sequence
	}
	if err := a.readControlLead(ctx, &s, from); err != nil {
		return PassLead{}, err
	}
	lead := PassLead{Lead: leadNames[s.classify()]}
	if s.r != nil {
		lead.R = s.r.Sequence
	}
	if s.n != nil {
		lead.Newest = s.n.seq
	}
	return lead, nil
}

// newestPassStartingAtZero is row B9b's planted takeover reader: newestPassFrom, except that a
// validation record naming no predecessor ends the walk as the chain's start with no check of its
// claim, so a race write expecting 0 over the newest pass hides every pass before it.
func newestPassStartingAtZero(ctx context.Context, c *chainReader, r bus.SubjectMessage) (*passLinkAt, error) {
	src := c.keep(r)
	for {
		link, err := passLink(src)
		switch {
		case err != nil:
			return nil, fmt.Errorf("the pass subject's message at %d: %w", src.Seq, err)
		case !link.Validation:
			return &passLinkAt{seq: src.Seq, rec: link.Record}, nil
		case link.Names == 0:
			return nil, nil
		}
		named, err := c.past(ctx, src, true, link.Names)
		if err != nil || named == 0 {
			return nil, err
		}
		next, found, err := c.at(ctx, named, native.AuthorityPassSubject, src.StoredAt)
		if err != nil || !found {
			return nil, err
		}
		src = next
	}
}
