package roleservice

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/rolelease"
)

func (e *Engine) lease(ctx context.Context, role rolelease.Role) (rolelease.Lease, uint64, error) {
	record, err := e.stores.Leases.Read(ctx, role.Key())
	if err != nil || !record.Found {
		return rolelease.Lease{Role: role}, record.Revision, err
	}
	lease, err := rolelease.DecodeLease(role, record.Value)
	return lease, record.Revision, e.decoded(err)
}

func (e *Engine) decoded(err error) error {
	if err != nil {
		e.signals.UnreadableRecord()
	}
	return err
}

func (e *Engine) writeLease(ctx context.Context, next rolelease.Lease, read uint64) (bool, error) {
	value, err := rolelease.EncodeLease(next)
	if err != nil {
		return false, err
	}
	return e.stores.Leases.Write(ctx, next.Role.Key(), value, read)
}

func (e *Engine) suspendedRole(ctx context.Context, role rolelease.Role) (*rolelease.SuspendedRole, uint64, error) {
	record, err := e.stores.Links.Read(ctx, rolelease.SuspendedKey(role))
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	key, err := rolelease.DecodeSuspendedRole(role, record.Value)
	return &key, record.Revision, e.decoded(err)
}

// undecodable is the error of an answer that nobody can decode.
type undecodable struct{ error }

// answer is the answer that stands under key. One that nobody can decode comes beside its undecodable error: with its id
// alone, or as none if it names no mark. No other error comes with an answer.
func (e *Engine) answer(ctx context.Context, key string) (*native.Answer, uint64, error) {
	record, err := e.stores.Links.Read(ctx, key)
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	answer, err := native.DecodeAnswer(record.Value)
	if e.decoded(err) == nil {
		return &answer, record.Revision, nil
	}
	err = undecodable{fmt.Errorf("the answer at %s: %w", key, err)}
	if id := marks.AnswerID(record.Value); id != "" && id != rolelease.NoMark {
		return &native.Answer{ID: id}, record.Revision, err
	}
	return nil, record.Revision, err
}

func (e *Engine) writeAnswer(ctx context.Context, key string, next native.Answer, read uint64) (bool, error) {
	value, err := native.EncodeAnswer(next)
	if err != nil {
		return false, err
	}
	return e.stores.Links.Write(ctx, key, value, read)
}

func (e *Engine) answered(ctx context.Context) (*rolelease.Answered, uint64, error) {
	record, err := e.stores.Links.Read(ctx, rolelease.AnsweredKey)
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	answered, err := rolelease.DecodeAnswered(record.Value)
	return &answered, record.Revision, e.decoded(err)
}

func (e *Engine) writeLink(ctx context.Context, link rolelease.Link) (bool, error) {
	value, err := rolelease.EncodeLink(link)
	if err != nil {
		return false, err
	}
	_, revision, err := e.link(ctx, link.Key())
	if err != nil {
		return false, err
	}
	return e.stores.Links.Write(ctx, link.Key(), value, revision)
}

func (e *Engine) notedPasses(ctx context.Context) (rolelease.Passes, uint64, error) {
	record, err := e.stores.Links.Read(ctx, rolelease.PassesKey)
	if err != nil || !record.Found {
		return rolelease.Passes{}, record.Revision, err
	}
	noted, err := rolelease.DecodePasses(record.Value)
	return noted, record.Revision, e.decoded(err)
}

func (e *Engine) notePass(ctx context.Context) error {
	noted, revision, err := e.notedPasses(ctx)
	if err != nil {
		return fmt.Errorf("read the note of the passes: %w", err)
	}
	next := noted.Next(e.now())
	value, err := rolelease.EncodePasses(next)
	if err != nil {
		return err
	}
	landed, err := e.stores.Links.Write(ctx, rolelease.PassesKey, value, revision)
	if err != nil {
		return fmt.Errorf("note the pass: %w", err)
	}
	if landed {
		e.passed.Store(&next)
	}
	return nil
}

func (e *Engine) outcome(ctx context.Context, copyID string) (*rolelease.Outcome, uint64, error) {
	record, err := e.stores.Outcomes.Read(ctx, copyID)
	if err != nil || !record.Found {
		return nil, record.Revision, err
	}
	outcome, err := rolelease.DecodeOutcome(record.Value)
	return &outcome, record.Revision, e.decoded(err)
}

func (e *Engine) writeOutcome(ctx context.Context, copyID string, next rolelease.Outcome, read uint64) (bool, error) {
	value, err := rolelease.EncodeOutcome(next)
	if err != nil {
		return false, err
	}
	return e.stores.Outcomes.Write(ctx, copyID, value, read)
}
