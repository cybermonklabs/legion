package roleservice

import (
	"bytes"
	"context"
	"errors"
	"slices"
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

type refused string

func (r refused) Error() string { return "the call is answered " + string(r) }

type reader struct {
	*Engine
	facts facts
	by    rolelease.Caller
	epoch uint64
	may   func(f rolelease.Facts, by rolelease.Caller, epoch uint64) rolelease.Standing
	page  map[rolemailbox.ID]native.RoleMailCopy
	list  *privateList
}

type privateList struct {
	projects []string
	known    bool
}

// MayAct needs the role's project for a page alone. A holder that lost it hears that its receipt is
// done, so that it has nothing to repeat.
func (r *reader) MayAct(ctx context.Context) error {
	if r.page != nil {
		switch r.by.Sees(r.facts.Lease.Role.Project, r.public(ctx)) {
		case rolelease.No:
			return refused(native.RoleCatchupResultNotAllowed)
		case rolelease.Unknown:
			return errProject
		}
	}
	switch r.may(r.facts.Facts, r.by, r.epoch) {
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
	answer := rolelease.MaySee(record.Mentions, r.by, r.public(ctx))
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

func (r *reader) cut(ctx context.Context, body []byte) (text []byte, sure bool, err error) {
	if !utf8.Valid(body) {
		return nil, false, errors.New("its text is no UTF-8")
	}
	sure = true
	read := frameprojects.Read(body)
	ceiling := r.by.Ceiling
	seesAll := r.by.SeesAll && !ceiling.Known
	names := func(project string) bool {
		return (r.by.SeesAll || slices.Contains(r.by.Projects, project)) && (!ceiling.Known || slices.Contains(ceiling.Projects, project))
	}
	seesEvery := func() bool {
		if seesAll || ceiling.Known {
			return seesAll
		}
		list := r.private(ctx)
		sure = sure && list.known
		return list.known && !slices.ContainsFunc(list.projects, func(project string) bool { return !slices.Contains(r.by.Projects, project) })
	}
	text, err = read.Cut(frameprojects.Reader{
		Session: r.by.Session,
		Sees: func(project string) bool {
			answer := r.by.Sees(project, r.public(ctx))
			sure = sure && answer != rolelease.Unknown
			return answer == rolelease.Yes
		},
		SeesUnplaced: func() bool { return seesAll }, SeesUnknownQuote: seesEvery, SeesCutReferences: seesEvery,
		SeesResult: func(project string) bool {
			return seesAll || project != "" && (project == read.Owner || names(project))
		},
		KeepsUnsourced: seesAll,
	})
	if (err != nil || !bytes.Equal(text, body)) && !ceiling.Known {
		switch list := r.private(ctx); {
		case !list.known:
			return nil, false, nil
		case len(list.projects) == 0:
			text, sure, err = body, true, nil
		}
	}
	if err != nil {
		return nil, sure, err
	}
	text, err = frameprojects.WithoutListenerFields(text)
	return text, sure, err
}

func (r *reader) private(ctx context.Context) privateList {
	if r.list == nil {
		list := r.listPrivate(ctx)
		r.list = &list
	}
	return *r.list
}

func (r *reader) listPrivate(ctx context.Context) privateList {
	named, err := r.stores.Projects.Named(ctx)
	if err != nil {
		r.logger.WarnContext(ctx, "nobody can say which projects are private", "role", r.facts.Lease.Role.Key(), "error", err)
		return privateList{}
	}
	list, public := privateList{known: true}, r.public(ctx)
	for _, project := range named {
		switch public(project) {
		case rolelease.Unknown:
			return privateList{}
		case rolelease.No:
			list.projects = append(list.projects, project)
		}
	}
	return list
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
	r := &reader{Engine: e, facts: f, by: by, epoch: ask.HolderEpoch, may: rolelease.MayDecide, page: map[rolemailbox.ID]native.RoleMailCopy{}}
	page, err := e.mail.Page(ctx, rolemailbox.Name(role.Mailbox()), r, ask.After, ask.Limit)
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
