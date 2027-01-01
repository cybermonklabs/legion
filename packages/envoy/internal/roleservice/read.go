package roleservice

import (
	"context"
	"errors"
	"slices"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/visible"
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
	facts rolelease.Facts
	by    rolelease.Caller
	epoch uint64
	page  map[rolemailbox.ID]native.RoleMailCopy
	list  *visible.PrivateList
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
	switch rolelease.MayAct(r.facts, r.by, r.epoch) {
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
	verdict := r.judge(ctx, c.Body)
	switch {
	case verdict.Answer == visible.NotNow:
		return rolemailbox.Unknown
	case verdict.Err != nil:
		return r.passOver(ctx, c, verdict.Err)
	case verdict.Answer == visible.Withheld:
		return rolemailbox.No
	}
	project := r.facts.Lease.Role.Project
	if project == contracts.NoProject {
		project = ""
	}
	r.page[c.ID] = native.RoleMailCopy{
		Copy: string(c.ID), Seq: c.Sequence, FirstAt: uint64(c.First.UnixMilli()), Repeat: r.facts.Lease.Repeat(c.First),
		PublicationDigest: record.Digest, OriginSubject: record.Origin, OriginProject: project, Body: string(verdict.Data),
	}
	return rolemailbox.Yes
}

func (r *reader) passOver(ctx context.Context, c rolemailbox.Copy, why error) rolemailbox.Answer {
	r.signals.passedOver.Inc()
	r.logger.ErrorContext(ctx, "a copy cannot be read, and its reader reads on after it", "role", r.facts.Lease.Role.Key(), "copy", c.ID, "error", why)
	return rolemailbox.No
}

func (r *reader) judge(ctx context.Context, body []byte) visible.Verdict {
	if !utf8.Valid(body) {
		return visible.Verdict{Answer: visible.Withheld, Err: errors.New("its text is no UTF-8")}
	}
	frame, refusal := copyrules.ReadStoredFrame(r.facts.Lease.Role.Mailbox(), body)
	if refusal != "" {
		return visible.Verdict{Answer: visible.Withheld, Err: visible.Refusal(refusal)}
	}
	copied := visible.CopyOf(frame, frame.Subject())
	copied.ProjectsKnown = true
	by := visible.Reader{Session: r.by.Session, Projects: r.by.Projects, RightsKnown: true, ScopeOpensMail: true, Member: visible.FullMember}
	if r.by.Limited || r.by.Ceiling.Known {
		by.Member = visible.LimitedMember
	}
	if r.by.Ceiling.Known {
		by.Projects = r.behindListener(visible.PrivateList{})
	}
	verdict := visible.Judge(by, visible.PrivateList{}, copied)
	if verdict.Answer == visible.Whole || verdict.Answer != visible.NotNow && r.by.Limited {
		return verdict
	}
	list := r.private(ctx)
	if r.by.Ceiling.Known {
		if list.State != visible.ListWhole {
			return visible.Verdict{Answer: visible.NotNow}
		}
		by.Projects = r.behindListener(list)
	}
<<<<<<< refs/keep/main-now
	text, err = read.Cut(frameprojects.Reader{
		Session: r.by.Session,
		Sees: func(project string) bool {
			answer := r.by.Sees(project, r.public(ctx))
			sure = sure && answer != rolelease.Unknown
			return answer == rolelease.Yes
		},
		SeesUnplaced: func() bool { return r.by.SeesAll }, SeesUnknownQuote: seesEvery, SeesCutReferences: seesEvery,
		SeesResult: func(project string) bool {
			return r.by.SeesAll || project != "" && (project == read.Owner || slices.Contains(r.by.Projects, project))
		},
		KeepsUnsourced: r.by.SeesAll,
	})
	if err != nil || !bytes.Equal(text, body) {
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
	text, _, err = frameprojects.WithoutListenerFields(text)
	return text, sure, err
=======
	return visible.Judge(by, list, copied)
>>>>>>> refs/keep/i8535
}

func (r *reader) behindListener(list visible.PrivateList) []string {
	public := func(project string) rolelease.Answer {
		switch {
		case list.State != visible.ListWhole:
			return rolelease.Unknown
		case slices.Contains(list.Projects, project):
			return rolelease.No
		}
		return rolelease.Yes
	}
	return slices.DeleteFunc(slices.Clone(r.by.Ceiling.Projects), func(project string) bool { return r.by.Sees(project, public) != rolelease.Yes })
}

func (r *reader) private(ctx context.Context) visible.PrivateList {
	if r.list == nil {
		projects, err := r.stores.Projects.Private(ctx)
		r.list = &visible.PrivateList{State: visible.ListWhole, Projects: projects}
		if err != nil {
			r.logger.WarnContext(ctx, "nobody can say which projects are private", "role", r.facts.Lease.Role.Key(), "error", err)
			r.list.State = visible.ListUnread
		}
	}
	return *r.list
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
	f, _, err := e.read(ctx, group, role)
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
	if gap := f.Lease.Gap(f.RestoredAt, f.Now); !gap.IsZero() {
		answer.GapAt = uint64(gap.UnixMilli())
	}
	for _, c := range page.Copies {
		answer.Copies = append(answer.Copies, r.page[c.ID])
	}
	return answer, nil
}
