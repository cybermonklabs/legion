package roleservice

import (
	"context"
	"errors"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var (
	errStanding = errors.New("nobody can say now who holds the role")
	errProject  = errors.New("nobody can say now whether the role's project is public")
)

// refused is the result of a call whose caller may not act as the holder.
type refused string

func (r refused) Error() string { return "the call is answered " + string(r) }

// reader says what the caller of one request may do and see. It keeps the copies of a page as its
// caller may see them.
type reader struct {
	*Engine
	facts facts
	by    rolelease.Caller
	epoch uint64
	page  map[rolemailbox.ID]native.RoleMailCopy
}

// MayAct needs the role's project for a page alone. A holder that lost it hears that its receipt is
// done, so that it has nothing to repeat.
func (r *reader) MayAct(ctx context.Context, do rolemailbox.Act) error {
	if do == rolemailbox.Read {
		switch r.by.Sees(r.facts.Lease.Role.Project, r.public(ctx)) {
		case rolelease.No:
			return refused(native.RoleCatchupResultNotAllowed)
		case rolelease.Unknown:
			return errProject
		}
	}
	switch rolelease.MayAct(r.facts.Facts, r.by, r.epoch) {
	case rolelease.StandingHeld:
		return nil
	case rolelease.StandingSuperseded:
		return refused(native.RoleCatchupResultSuperseded)
	case rolelease.StandingClaimAgain:
		return refused(native.RoleCatchupResultClaimAgain)
	}
	return errStanding
}

func (r *reader) MaySee(ctx context.Context, c rolemailbox.Copy) rolemailbox.Answer {
	record, err := copyRecord(c)
	if err != nil {
		return r.passOver(ctx, c, err)
	}
	answer := rolelease.MaySee(record, r.by, r.public(ctx))
	if answer != rolelease.Yes || r.page == nil {
		return rolemailbox.Answer(answer)
	}
	if _, err := native.ParsePublicationDigest(string(c.ID)); err != nil {
		return r.passOver(ctx, c, err)
	}
	text, sure, err := r.cut(ctx, c.Body)
	switch {
	case err != nil:
		return r.passOver(ctx, c, err)
	case !sure:
		return rolemailbox.Unknown
	}
	project := r.facts.Lease.Role.Project
	if project == contracts.NoProject {
		project = ""
	}
	r.page[c.ID] = native.RoleMailCopy{
		Copy: string(c.ID), Seq: c.Sequence, FirstAt: uint64(c.First.UnixMilli()), Repeat: r.facts.Lease.Repeat(c.First),
		PublicationDigest: record.Digest, OriginSubject: record.Origin, OriginProject: project, Body: string(text),
	}
	return rolemailbox.Yes
}

func (r *reader) passOver(ctx context.Context, c rolemailbox.Copy, why error) rolemailbox.Answer {
	r.signals.passedOver.Inc()
	r.logger.ErrorContext(ctx, "a copy cannot be read, and its reader reads on after it", "role", r.facts.Lease.Role.Key(), "copy", c.ID, "error", why)
	return rolemailbox.No
}

// cut takes out of a Dispatch event what it says of other projects that the reader does not see. It is
// not sure while nobody can judge one of them.
func (r *reader) cut(ctx context.Context, body []byte) (text []byte, sure bool, err error) {
	if !utf8.Valid(body) {
		return nil, false, errors.New("its text is no UTF-8")
	}
	sure = true
	text, err = frameprojects.Read(body).Cut(func(project string) bool {
		answer := r.by.Sees(project, r.public(ctx))
		sure = sure && answer != rolelease.Unknown
		return answer == rolelease.Yes
	}, func() bool { return r.by.SeesAll })
	return text, sure, err
}

// Page gives the holder of a role its unread messages in stored order.
func (e *Engine) Page(ctx context.Context, by rolelease.Caller, ask native.RoleCatchupRequest) native.RoleCatchupAnswer {
	answer, err := e.page(ctx, by, ask)
	if refusal, ok := errors.AsType[refused](err); ok {
		return native.RoleCatchupAnswer{Result: string(refusal)}
	}
	if err != nil {
		return native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: e.later(ctx, native.RoleCallVerbCatchup, ask.Role, err)}
	}
	return answer
}

func (e *Engine) page(ctx context.Context, by rolelease.Caller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return native.RoleCatchupAnswer{}, err
	}
	ctx, end, group, err := e.begin(ctx, role, false)
	if err != nil {
		return native.RoleCatchupAnswer{}, err
	}
	defer end()
	f, err := e.read(ctx, group, role, false)
	if err != nil {
		return native.RoleCatchupAnswer{}, err
	}
	r := &reader{Engine: e, facts: f, by: by, epoch: ask.HolderEpoch, page: map[rolemailbox.ID]native.RoleMailCopy{}}
	page, err := e.mail.Page(ctx, rolemailbox.Name(role.Mailbox()), r, ask.After)
	if err != nil {
		return native.RoleCatchupAnswer{}, err
	}
	answer := native.RoleCatchupAnswer{
		Result: native.RoleCatchupResultPage, Next: page.Next, More: page.More, Copies: make([]native.RoleMailCopy, 0, len(page.Copies)),
	}
	if gap := f.Lease.Gap(group.RestoredAt, f.Now); !gap.IsZero() {
		answer.GapAt = uint64(gap.UnixMilli())
	}
	for _, c := range page.Copies {
		answer.Copies = append(answer.Copies, r.page[c.ID])
	}
	return answer, nil
}
