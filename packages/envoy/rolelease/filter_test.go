package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	filtRole  = "reviewer"
	filtAlpha = "ALPHA"
	filtBravo = "BRAVO"
)

type filterImpl struct {
	scope  func(rolelease.ReadCaller) (rolelease.ReadScope, error)
	filter func(rolelease.ReadPath, rolelease.ReadScope, rolelease.Read) (rolelease.FilteredRead, error)
}

var filterReal = filterImpl{scope: rolelease.ReadCaller.Scope, filter: rolelease.FilterRead}

func filtRoleCopy(project string, seq uint64) rolelease.MailboxCopy {
	subject, err := native.RoleMailboxSubject(project, filtRole)
	if err != nil {
		panic(err)
	}
	origin := project
	if project == "_" {
		origin = ""
	}
	return rolelease.MailboxCopy{
		StreamID: succStreamID, Sequence: seq, StoredAt: time.Unix(1_800_000_000+int64(seq), 0).UTC(), Subject: subject,
		MsgID: "role-copy-" + strconv.FormatUint(seq, 10), PublicationID: "pub-" + strconv.FormatUint(seq, 10),
		Headers: succOrigin("notifications.role."+project+"."+filtRole, origin), Body: []byte("role payload " + strconv.FormatUint(seq, 10)),
	}
}

func filtSessionCopy(session, project string, seq uint64) rolelease.MailboxCopy {
	return rolelease.MailboxCopy{
		StreamID: succStreamID, Sequence: seq, StoredAt: time.Unix(1_800_000_000+int64(seq), 0).UTC(), Subject: succMailbox(session),
		MsgID: "session-copy-" + strconv.FormatUint(seq, 10), Headers: succOrigin("notifications.agent."+session, project),
		Body: []byte("session payload " + strconv.FormatUint(seq, 10)),
	}
}

func filtSequences(copies []rolelease.MailboxCopy) []uint64 {
	seqs := make([]uint64, 0, len(copies))
	for _, c := range copies {
		seqs = append(seqs, c.Sequence)
	}
	slices.Sort(seqs)
	return seqs
}

func filtWant(what string, read rolelease.FilteredRead, shown, withheld []uint64) error {
	if got := filtSequences(read.Copies); !slices.Equal(got, shown) {
		return fmt.Errorf("%s shows copies %v, want %v", what, got, shown)
	}
	if got := filtSequences(read.Withheld); !slices.Equal(got, withheld) {
		return fmt.Errorf("%s withholds copies %v, want %v", what, got, withheld)
	}
	return nil
}

func filtRead(impl filterImpl, caller rolelease.ReadCaller, path rolelease.ReadPath, copies ...rolelease.MailboxCopy) (rolelease.FilteredRead, error) {
	scope, err := impl.scope(caller)
	if err != nil {
		return rolelease.FilteredRead{}, err
	}
	return impl.filter(path, scope, rolelease.Read{Copies: copies})
}

func filtPrivateThenPublic() []rolelease.MailboxCopy {
	return []rolelease.MailboxCopy{filtRoleCopy(filtBravo, 1), filtRoleCopy(filtAlpha, 2), filtRoleCopy("_", 3)}
}

func TestRoleServiceFiltersEveryReadByCurrentProjects(t *testing.T) {
	rows := []recRow[filterImpl]{
		{"direct-caller", func(impl filterImpl) error {
			read, err := filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha}}, rolelease.ReadPathRole, filtPrivateThenPublic()...)
			if err != nil {
				return err
			}
			return filtWant("a role read by a caller that sees ALPHA", read, []uint64{2, 3}, []uint64{1})
		}},
		{"listener-delegation", func(impl filterImpl) error {
			caller := rolelease.ReadCaller{Projects: []string{filtAlpha, filtBravo}, Delegated: &rolelease.ReadCaller{Projects: []string{filtAlpha}}}
			read, err := filtRead(impl, caller, rolelease.ReadPathRole, filtPrivateThenPublic()...)
			if err != nil {
				return err
			}
			return filtWant("a role read that a listener seeing ALPHA and BRAVO delegates for a caller that sees ALPHA", read, []uint64{2, 3}, []uint64{1})
		}},
		{"grant-reduction", func(impl filterImpl) error {
			read, err := filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha, filtBravo}}, rolelease.ReadPathCatchup, filtPrivateThenPublic()...)
			if err != nil {
				return err
			}
			if err := filtWant("a catch-up read before the grant loses BRAVO", read, []uint64{1, 2, 3}, nil); err != nil {
				return err
			}
			if read, err = filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha}}, rolelease.ReadPathCatchup, filtPrivateThenPublic()...); err != nil {
				return err
			}
			return filtWant("a catch-up read after the grant loses BRAVO", read, []uint64{2, 3}, []uint64{1})
		}},
		{"session-mail-by-origin-project", func(impl filterImpl) error {
			read, err := filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha}}, rolelease.ReadPathLivePush,
				filtSessionCopy("ses_b", filtBravo, 1), filtSessionCopy("ses_b", filtAlpha, 2), filtSessionCopy("ses_b", "", 3))
			if err != nil {
				return err
			}
			return filtWant("a live push of session mail by origin project", read, []uint64{2, 3}, []uint64{1})
		}},
		{"unattributable-copy-is-withheld", func(impl filterImpl) error {
			marker := filtSessionCopy("ses_b", "", 1)
			marker.Headers = native.Headers{{Name: native.HeaderMarker, Value: native.MarkerRegistration}}
			deadLetter := filtSessionCopy("ses_b", filtAlpha, 2)
			subject, err := native.DeadLetterSubject("ses_b", succContext)
			if err != nil {
				return err
			}
			deadLetter.Subject = subject
			twice := filtSessionCopy("ses_b", filtAlpha, 3)
			twice.Headers = append(twice.Headers, native.HeaderField{Name: native.HeaderOriginProject, Value: filtBravo})
			read, err := filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha, filtBravo}}, rolelease.ReadPathCatchup, marker, deadLetter, twice)
			if err != nil {
				return err
			}
			return filtWant("a read of copies that name no one readable project", read, nil, []uint64{1, 2, 3})
		}},
		{"nested-delegation-refused", func(impl filterImpl) error {
			caller := rolelease.ReadCaller{Projects: []string{filtAlpha}, Delegated: &rolelease.ReadCaller{Projects: []string{filtAlpha}, Delegated: &rolelease.ReadCaller{Projects: []string{filtBravo}}}}
			if _, err := impl.scope(caller); err == nil {
				return fmt.Errorf("a delegation of a delegated caller gave a scope, want a refusal")
			}
			return nil
		}},
	}
	faults := []recFault[filterImpl]{
		{"listener-service-scope", "listener-delegation", filterImpl{
			scope: func(c rolelease.ReadCaller) (rolelease.ReadScope, error) {
				return rolelease.ReadCaller{Projects: c.Projects}.Scope()
			},
			filter: rolelease.FilterRead,
		}},
	}
	recRunRows(t, filterReal, rows, faults)
	recRunRows(t, s2Real(), []recRow[s2Impl]{
		{"receipt-and-deadline-notice", filtReceiptAndDeadlineNotice},
		{"no-project-mail-with-an-empty-scope", filtNoProjectMail},
	}, []recFault[s2Impl]{
		{"receipt private mail without its project's authority", "receipt-and-deadline-notice", filtAnyProject},
		{"look for no project in the caller's list", "no-project-mail-with-an-empty-scope", filtListedProjects},
	})
}

var filtListedProjects = s2Real().with(func(i *s2Impl) {
	i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
		if req.Project == "_" {
			return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptNotOwed}, nil
		}
		return rolelease.DecideReceipt(read, req, e, scan)
	}
})

func filtNoProjectMail(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		private, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		open, err := w.send(ctx, "_", "")
		if err != nil {
			return err
		}
		read, err := rolelease.FilterRead(rolelease.ReadPathRole, succScope(), rolelease.Read{Copies: w.mailbox.Stored()})
		if err != nil {
			return err
		}
		if err := filtWant("a holder that names no project", read, []uint64{open.seq}, []uint64{private.seq}); err != nil {
			return err
		}
		stranger := filtSees(w, open)
		stranger.Session = "ses_09stranger"
		before := w.leases.LastSequence()
		refused, err := w.receipt(ctx, stranger, false)
		if err := errors.Join(err, s2NoWrite("a receipt of no-project mail by a session that does not hold the role", w, before)); err != nil || refused.Outcome == rolelease.ReceiptCommitted {
			return fmt.Errorf("a session that does not hold the role gets %q for no-project mail: %v", refused.Outcome, err)
		}
		hidden, err := w.receipt(ctx, filtSees(w, private), false)
		if err := errors.Join(err, s2Outcome("the receipt of a project's mail with an empty scope", hidden, rolelease.ReceiptNotOwed)); err != nil {
			return err
		}
		d, err := w.receipt(ctx, filtSees(w, open), false)
		if err := errors.Join(err, s2Outcome("the holder's receipt of no-project mail with an empty scope", d, rolelease.ReceiptCommitted)); err != nil {
			return err
		}
		if state := w.state("_"); state.Handled != open.seq {
			return fmt.Errorf("the receipt left the no-project position at %d, want %d", state.Handled, open.seq)
		}
		return nil
	})
}

var filtAnyProject = s2Real().with(func(i *s2Impl) {
	i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
		req.Scope = succScope(recProject, s2Bravo)
		return rolelease.DecideReceipt(read, req, e, scan)
	}
	i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
		req.Receipt.Scope = succScope(recProject, s2Bravo)
		return rolelease.DecideRefusal(read, req, e, scan)
	}
	i.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
		req.Scope = succScope(recProject, s2Bravo)
		return rolelease.DecideInputClaim(read, req, stored, record)
	}
})

func filtSees(w *s2World, m s2Msg, projects ...string) rolelease.ReceiptRequest {
	req := w.req(m)
	req.Scope = succScope(projects...)
	return req
}

func filtReceiptAndDeadlineNotice(impl s2Impl) error {
	var errs []error
	for _, then := range []string{"later-authorized-holder", "deadline-notice", "grant-reduction"} {
		errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			private, err := w.send(ctx, s2Bravo, "")
			if err != nil {
				return err
			}
			public, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			scope := []string{recProject}
			if then == "grant-reduction" {
				read, err := rolelease.FilterRead(rolelease.ReadPathRole, succScope(recProject, s2Bravo), rolelease.Read{Copies: w.mailbox.Stored()})
				if err != nil || len(read.Copies) != 2 {
					return fmt.Errorf("before the grant lost BRAVO the read shows %d copies: %v", len(read.Copies), err)
				}
			}
			read, err := rolelease.FilterRead(rolelease.ReadPathRole, succScope(scope...), rolelease.Read{Copies: w.mailbox.Stored()})
			if err != nil {
				return err
			}
			if err := filtWant("the holder's read", read, []uint64{public.seq}, []uint64{private.seq}); err != nil {
				return err
			}
			if d, err := w.receipt(ctx, filtSees(w, public, scope...), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
				return fmt.Errorf("the receipt of the public copy answers %q %v", d.Outcome, err)
			}
			before := w.leases.LastSequence()
			unseen, err := w.receipt(ctx, filtSees(w, private, scope...), false)
			if err := errors.Join(err, s2Outcome("the receipt of the private copy without its project", unseen, rolelease.ReceiptNotOwed), s2NoWrite("the unseen receipt", w, before)); err != nil {
				return err
			}
			if state := w.state(s2Bravo); state.Handled != 0 {
				return fmt.Errorf("the public receipt moved BRAVO to %d", state.Handled)
			}
			if then == "later-authorized-holder" {
				later, err := rolelease.FilterRead(rolelease.ReadPathCatchup, succScope(recProject, s2Bravo), rolelease.Read{Copies: w.mailbox.Stored()})
				if err != nil {
					return err
				}
				if err := filtWant("the later holder's catch-up", later, []uint64{private.seq, public.seq}, nil); err != nil {
					return err
				}
				d, err := w.receipt(ctx, filtSees(w, private, recProject, s2Bravo), false)
				return errors.Join(err, s2Outcome("the later authorized holder's receipt", d, rolelease.ReceiptCommitted))
			}
			synctest.Sleep(rolelease.ExpiryWindow)
			if _, err := w.expire(ctx, s2Bravo); err != nil {
				return err
			}
			return s2Expired(w, private, 0, rolelease.ReadUnread)
		}))
	}
	return errors.Join(errs...)
}

type readPathFilter func(rolelease.ReadPath, rolelease.ReadScope, rolelease.Read) (rolelease.FilteredRead, error)

func filtPathFilters(filter readPathFilter, path rolelease.ReadPath) error {
	read := rolelease.Read{
		Copies: []rolelease.MailboxCopy{
			filtRoleCopy(filtBravo, 1), filtRoleCopy(filtAlpha, 2),
			filtSessionCopy("ses_b", filtBravo, 3), filtSessionCopy("ses_b", filtAlpha, 4),
		},
		Sessions: []rolelease.ReadSession{
			{Session: "ses_bravo", Projects: []string{filtBravo}},
			{Session: "ses_alpha", Projects: []string{filtAlpha}},
			{Session: "ses_both", Projects: []string{filtBravo, filtAlpha}},
		},
	}
	filtered, err := filter(path, succScope(filtAlpha), read)
	if err != nil {
		return err
	}
	if err := filtWant(fmt.Sprintf("the %s read by a token that sees ALPHA", path), filtered, []uint64{2, 4}, []uint64{1, 3}); err != nil {
		return err
	}
	named := map[string][]string{}
	for _, s := range filtered.Sessions {
		named[s.Session] = s.Projects
	}
	if want := map[string][]string{"ses_alpha": {filtAlpha}, "ses_both": {filtAlpha}}; !maps.EqualFunc(named, want, slices.Equal) {
		return fmt.Errorf("the %s read by a token that sees ALPHA names sessions with their projects %v, want %v", path, named, want)
	}
	if held := read.Sessions[2].Projects; !slices.Equal(held, []string{filtBravo, filtAlpha}) {
		return fmt.Errorf("the %s read changed the projects that it holds to %v", path, held)
	}
	return nil
}

func TestEveryRoleServiceReadPathFiltersByCurrentProjects(t *testing.T) {
	var rows []recRow[readPathFilter]
	for _, path := range rolelease.ReadPaths() {
		rows = append(rows, recRow[readPathFilter]{string(path), func(filter readPathFilter) error { return filtPathFilters(filter, path) }})
	}
	rows = append(rows, recRow[readPathFilter]{"unregistered-path-refuses", func(filter readPathFilter) error {
		if _, err := filter("unregistered_read", succScope(filtAlpha, filtBravo), rolelease.Read{Copies: filtPrivateThenPublic()}); err == nil {
			return fmt.Errorf("a read of a path outside the registry was filtered, want a refusal")
		}
		return nil
	}})
	faults := []recFault[readPathFilter]{
		{"missing-registered-filter", string(rolelease.ReadPathHandOff), func(path rolelease.ReadPath, scope rolelease.ReadScope, read rolelease.Read) (rolelease.FilteredRead, error) {
			if path == rolelease.ReadPathHandOff {
				return rolelease.FilteredRead{Copies: read.Copies, Sessions: read.Sessions}, nil
			}
			return rolelease.FilterRead(path, scope, read)
		}},
		{"name-a-sessions-other-projects", string(rolelease.ReadPathSuccessors), func(path rolelease.ReadPath, scope rolelease.ReadScope, read rolelease.Read) (rolelease.FilteredRead, error) {
			filtered, err := rolelease.FilterRead(path, scope, read)
			for n, s := range filtered.Sessions {
				for _, held := range read.Sessions {
					if held.Session == s.Session {
						filtered.Sessions[n] = held
					}
				}
			}
			return filtered, err
		}},
	}
	recRunRows[readPathFilter](t, rolelease.FilterRead, rows, faults)
}

func filtStoredRoleMail() (*leasetest.Mailbox, error) {
	mailbox := leasetest.NewMailbox("ENVOY_MAILBOXES", succStreamID, nil)
	for _, c := range []rolelease.MailboxCopy{filtRoleCopy(filtBravo, 1), filtRoleCopy(filtAlpha, 2)} {
		if _, err := mailbox.Publish(context.Background(), rolelease.Publish{Subject: c.Subject, MsgID: c.MsgID, PublicationID: c.PublicationID, Headers: c.Headers, Body: c.Body}); err != nil {
			return nil, err
		}
	}
	return mailbox, nil
}

func TestLaterAuthorizedHolderReceivesEarlierPrivateMessage(t *testing.T) {
	rows := []recRow[filterImpl]{
		{"later-authorized-holder", func(impl filterImpl) error {
			mailbox, err := filtStoredRoleMail()
			if err != nil {
				return err
			}
			first := rolelease.ReadCaller{Projects: []string{filtAlpha}}
			read, err := filtRead(impl, first, rolelease.ReadPathRole, mailbox.Stored()...)
			if err != nil {
				return err
			}
			if err := filtWant("the first holder's role read", read, []uint64{2}, []uint64{1}); err != nil {
				return err
			}
			private, err := mailbox.Get(context.Background(), 1)
			if err != nil {
				return err
			}
			if read, err = filtRead(impl, first, rolelease.ReadPathLivePush, private); err != nil {
				return err
			}
			if err := filtWant("the first holder's live push of the private copy", read, nil, []uint64{1}); err != nil {
				return err
			}
			later := rolelease.ReadCaller{Projects: []string{filtAlpha, filtBravo}}
			if read, err = filtRead(impl, later, rolelease.ReadPathCatchup, mailbox.Stored()...); err != nil {
				return err
			}
			return filtWant("the later holder's catch-up", read, []uint64{1, 2}, nil)
		}},
		{"reduced-grant", func(impl filterImpl) error {
			mailbox, err := filtStoredRoleMail()
			if err != nil {
				return err
			}
			read, err := filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha, filtBravo}}, rolelease.ReadPathRole, mailbox.Stored()...)
			if err != nil {
				return err
			}
			if err := filtWant("a role read before the grant loses BRAVO", read, []uint64{1, 2}, nil); err != nil {
				return err
			}
			if read, err = filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha}}, rolelease.ReadPathRole, mailbox.Stored()...); err != nil {
				return err
			}
			return filtWant("the same holder's role read after its grant loses BRAVO", read, []uint64{2}, []uint64{1})
		}},
	}
	recRunRows(t, filterReal, rows, nil)
	recRunRows(t, s2Real(), []recRow[s2Impl]{{"unseen-project", filtUnseenProject}}, []recFault[s2Impl]{
		{"check only the holder and the pair", "unseen-project", filtAnyProject},
		{"answer an unseen project's receipt or refusal with another answer", "unseen-project", s2Real().with(func(i *s2Impl) {
			unseenAs := func(d rolelease.ReceiptDecision, err error) (rolelease.ReceiptDecision, error) {
				if d.Outcome == rolelease.ReceiptNotOwed {
					d.Outcome = rolelease.ReceiptOtherPair
				}
				return d, err
			}
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return unseenAs(rolelease.DecideReceipt(read, req, e, scan))
			}
			i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return unseenAs(rolelease.DecideRefusal(read, req, e, scan))
			}
		})},
		{"check the token against the request's named project", "unseen-project", s2Real().with(func(i *s2Impl) {
			named := func(req rolelease.ReceiptRequest, e rolelease.CopyEvidence) rolelease.CopyEvidence {
				if e.Stored != nil {
					c := *e.Stored
					c.Subject = s2Subject(req.Project)
					e.Stored = &c
				}
				return e
			}
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return rolelease.DecideReceipt(read, req, named(req, e), scan)
			}
			i.refusal = func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return rolelease.DecideRefusal(read, req, named(req.Receipt, e), scan)
			}
		})},
		{"answer the no-op success for a gone copy whose project progress does not pass it", "unseen-project", s2Real().with(func(i *s2Impl) {
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if e.Stored == nil && e.Record == nil {
					return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptSettled, Position: req.Sequence}, nil
				}
				return rolelease.DecideReceipt(read, req, e, scan)
			}
		})},
		{"validate the input claim's binding without the current project grant", "unseen-project", s2Real().with(func(i *s2Impl) { i.inputClaim = filtAnyProject.inputClaim })},
		{"move all projects at one receipt", "unseen-project", s2Real().with(func(i *s2Impl) { i.receipt = filtAllProjects })},
	})
}

func filtAllProjects(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
	d, err := rolelease.DecideReceipt(read, req, e, scan)
	if d.Write != nil {
		d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
			for project, state := range l.Active.Projects {
				state.Handled = max(state.Handled, req.Sequence)
				l.Active.Projects[project] = state
			}
		})
	}
	return d, err
}

func filtRefuses(w *s2World, what string, req rolelease.ReceiptRequest) error {
	ctx := context.Background()
	before := w.leases.LastSequence()
	receipt, err := w.receipt(ctx, req, false)
	if err != nil {
		return err
	}
	refusal, err := w.refuse(ctx, req, false)
	if err != nil {
		return err
	}
	_, receiptShared := receipt.Answer(req.Sequence)
	_, refusalShared := refusal.Answer(req.Sequence)
	return errors.Join(
		s2Outcome(what+": the receipt", receipt, rolelease.ReceiptNotOwed), s2Outcome(what+": the refusal", refusal, rolelease.ReceiptNotOwed),
		s2Expect(!receiptShared && !refusalShared, "%s maps not_owed onto a reason of the shared receipt answer", what),
		s2Expect(receipt.Position == 0 && receipt.Lease == nil && refusal.Position == 0 && refusal.Lease == nil, "%s names a position or a lease state", what),
		s2NoWrite(what, w, before),
	)
}

func filtUnseenProject(impl s2Impl) error {
	setup := func(ctx context.Context, w *s2World) ([]s2Msg, s2Msg, error) {
		bravo, err := s2Sends(ctx, w, s2Bravo, 2)
		if err != nil {
			return nil, s2Msg{}, err
		}
		alpha, err := w.send(ctx, recProject, "")
		if err != nil {
			return nil, s2Msg{}, err
		}
		if d, err := w.receipt(ctx, w.req(bravo[0]), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
			return nil, s2Msg{}, fmt.Errorf("the receipt of BRAVO's first copy while the token saw BRAVO answers %q %v", d.Outcome, err)
		}
		return bravo, alpha, nil
	}
	unseen := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		bravo, alpha, err := setup(ctx, w)
		if err != nil {
			return err
		}
		before := w.state(s2Bravo)
		for i, m := range bravo {
			if err := filtRefuses(w, fmt.Sprintf("BRAVO's copy %d %s its position, from a token that lost BRAVO", m.seq, []string{"at", "above"}[i]), filtSees(w, m, recProject)); err != nil {
				return err
			}
		}
		named := filtSees(w, bravo[1], recProject)
		named.Project = recProject
		if err := filtRefuses(w, "BRAVO's copy named as ALPHA's", named); err != nil {
			return err
		}
		d, err := w.receipt(ctx, filtSees(w, alpha, recProject), false)
		return errors.Join(err, s2Outcome("the receipt of ALPHA's copy", d, rolelease.ReceiptCommitted),
			s2Expect(w.state(s2Bravo) == before, "BRAVO moved from %+v to %+v", before, w.state(s2Bravo)))
	})
	claim := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		bravo, _, err := setup(ctx, w)
		if err != nil {
			return err
		}
		before := w.state(s2Bravo)
		for _, m := range bravo {
			req := w.inputReq(m, "attempt-held")
			req.Scope = succScope(recProject)
			revision := w.leases.LastSequence()
			d, err := w.claimInput(ctx, req)
			if err := errors.Join(s2Input("the input claim of BRAVO's copy after the token lost BRAVO", d, err, rolelease.InputForbidden), s2NoWrite("the refused input claim", w, revision)); err != nil {
				return err
			}
		}
		read, err := rolelease.FilterRead(rolelease.ReadPathCatchup, succScope(recProject, s2Bravo), rolelease.Read{Copies: w.mailbox.Stored()})
		if err != nil {
			return err
		}
		delivery, err := impl.deliver(w.lease(), bravo[1].copy, w.recordOf(bravo[1].copy))
		return errors.Join(err,
			s2Expect(w.state(s2Bravo) == before, "BRAVO's state moved from %+v to %+v", before, w.state(s2Bravo)),
			s2Expect(slices.ContainsFunc(read.Copies, func(c rolelease.MailboxCopy) bool { return c.Sequence == bravo[1].seq }) && delivery.Data, "a later holder that sees BRAVO does not receive its copy"),
		)
	})
	gone := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		bravo, _, err := setup(ctx, w)
		if err != nil {
			return err
		}
		m := bravo[1]
		if err := w.mailbox.Delete(m.seq); err != nil {
			return err
		}
		if err := s2Purge(ctx, w, m); err != nil {
			return err
		}
		return errors.Join(
			filtRefuses(w, "the gone copy from a token that lost BRAVO", filtSees(w, m, recProject)),
			filtRefuses(w, "the gone copy above BRAVO's progress", filtSees(w, m, recProject, s2Bravo)),
		)
	})
	return errors.Join(unseen, claim, gone)
}

func filtPrivateRecordKept(impl s2Impl) error {
	var errs []error
	for _, then := range []string{"deadline-notice", "later-authorized-holder"} {
		errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			private, err := w.send(ctx, s2Bravo, "")
			if err != nil {
				return err
			}
			public, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			if d, err := w.receipt(ctx, filtSees(w, public, recProject), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
				return fmt.Errorf("the receipt of the later public copy answers %q %v", d.Outcome, err)
			}
			index, ok := w.leases.Peek(rolelease.IndexKey(s3Gen, recRole, s2Bravo, private.seq))
			if err := errors.Join(
				s2Expect(w.state(s2Bravo).Handled == 0, "the public receipt moved the private copy's position to %d", w.state(s2Bravo).Handled),
				s2Expect(ok && !index.Deleted, "the private copy's index key is gone"),
				s2Expect(w.recordState(private) == rolelease.SendStored, "the private copy's record is %s", w.recordState(private)),
			); err != nil {
				return err
			}
			if then == "later-authorized-holder" {
				read, err := rolelease.FilterRead(rolelease.ReadPathCatchup, succScope(recProject, s2Bravo), rolelease.Read{Copies: w.mailbox.Stored()})
				if err != nil {
					return err
				}
				if n := len(slices.DeleteFunc(read.Copies, func(c rolelease.MailboxCopy) bool { return c.Sequence != private.seq })); n != 1 {
					return fmt.Errorf("the later authorized holder's catch-up shows the private copy %d times", n)
				}
				if d, err := w.receipt(ctx, filtSees(w, private, recProject, s2Bravo), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("the later authorized holder's receipt answers %q %v", d.Outcome, err)
				}
			}
			synctest.Sleep(rolelease.ExpiryWindow)
			if _, err := w.expire(ctx, s2Bravo); err != nil {
				return err
			}
			if then == "later-authorized-holder" {
				return s2NoNotice(w, private)
			}
			return s2Expired(w, private, 0, rolelease.ReadUnread)
		}))
	}
	return errors.Join(errs...)
}

func TestFilteredPrivateRoleMessageKeepsPendingExpiryRecord(t *testing.T) {
	rows := []recRow[filterImpl]{
		{"private-copy-withheld-not-dropped", func(impl filterImpl) error {
			mailbox, err := filtStoredRoleMail()
			if err != nil {
				return err
			}
			read, err := filtRead(impl, rolelease.ReadCaller{Projects: []string{filtAlpha}}, rolelease.ReadPathRole, mailbox.Stored()...)
			if err != nil {
				return err
			}
			if err := filtWant("a role read by a holder that does not see BRAVO", read, []uint64{2}, []uint64{1}); err != nil {
				return err
			}
			stored, err := mailbox.Get(context.Background(), 1)
			if err != nil {
				return fmt.Errorf("the private copy left the stream after a read that withheld it: %w", err)
			}
			if got := read.Withheld[0]; got.PublicationID != stored.PublicationID || got.Subject != stored.Subject || got.Sequence != stored.Sequence {
				return fmt.Errorf("the read withholds %+v, want the stored private copy %+v", got, stored)
			}
			return nil
		}},
	}
	recRunRows(t, filterReal, rows, nil)
	recRunRows(t, s2Real(), []recRow[s2Impl]{{"public-receipt-keeps-private-record", filtPrivateRecordKept}},
		[]recFault[s2Impl]{{"move all projects at one receipt", "public-receipt-keeps-private-record", s2Real().with(func(i *s2Impl) { i.receipt = filtAllProjects })}})
}

var succPredecessorProjects = map[string][]string{"ses_b": {filtAlpha, filtBravo}, "ses_a": {filtBravo}}

func TestSuccessionFiltersEveryPredecessorByCurrentProjects(t *testing.T) {
	rows := []recRow[succImpl]{
		{"each-predecessor-by-the-successors-token", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
			if err := w.linked([2]string{"ses_c", "ses_b"}, [2]string{"ses_b", "ses_a"}); err != nil {
				return err
			}
			stored := map[string]rolelease.MailboxCopy{}
			for _, m := range [][3]string{{"b-alpha", "ses_b", filtAlpha}, {"b-bravo", "ses_b", filtBravo}, {"a-bravo", "ses_a", filtBravo}, {"a-none", "ses_a", ""}} {
				c, err := w.mail(m[1], m[2], w.at(1))
				if err != nil {
					return err
				}
				stored[m[0]] = c
			}
			chain, err := w.chain(impl, "ses_c", w.at(2))
			if err != nil {
				return err
			}
			mail, err := w.delivered(impl, chain, succScope(filtAlpha), nil)
			if err != nil {
				return err
			}
			if err := succSameIDs("the succession mail of a token that sees ALPHA", succMailIDs(mail), succIDs(stored["b-alpha"], stored["a-none"])); err != nil {
				return err
			}
			return succSameIDs("the succession mail withheld from a token that sees ALPHA", succWithheldIDs(mail), succIDs(stored["b-bravo"], stored["a-bravo"]))
		}},
		{"stopped-agent-hand-off", func(impl succImpl) error {
			copies := []rolelease.MailboxCopy{filtSessionCopy("ses_s", filtAlpha, 1), filtSessionCopy("ses_s", filtBravo, 2), filtSessionCopy("ses_s", "", 3)}
			read, err := impl.handOff(succScope(filtAlpha), succScope(filtAlpha, filtBravo), copies)
			if err != nil {
				return err
			}
			return filtWant("a stopped agent's hand-off to a token that sees ALPHA", read, []uint64{1, 3}, []uint64{2})
		}},
	}
	faults := []recFault[succImpl]{
		{"predecessor-projects", "each-predecessor-by-the-successors-token", succReal.with(func(i *succImpl) {
			i.mail = func(delivery []rolelease.ChainDelivery, _ rolelease.ReadScope, mail rolelease.SessionMail) ([]rolelease.PredecessorMail, error) {
				var all []rolelease.PredecessorMail
				for _, d := range delivery {
					one, err := rolelease.ReadSuccessionMail([]rolelease.ChainDelivery{d}, succScope(succPredecessorProjects[d.Link.Predecessor]...), mail)
					if err != nil {
						return nil, err
					}
					all = append(all, one...)
				}
				return all, nil
			}
		})},
		{"stopped-agent-projects", "stopped-agent-hand-off", succReal.with(func(i *succImpl) {
			i.handOff = func(_, stopped rolelease.ReadScope, copies []rolelease.MailboxCopy) (rolelease.FilteredRead, error) {
				return rolelease.FilterRead(rolelease.ReadPathHandOff, stopped, rolelease.Read{Copies: copies})
			}
		})},
	}
	recRunRows(t, succReal, rows, faults)
}
