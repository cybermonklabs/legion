package rolelease_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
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
			{Session: "ses_both", Projects: []string{filtAlpha, filtBravo}},
		},
	}
	filtered, err := filter(path, succScope(filtAlpha), read)
	if err != nil {
		return err
	}
	if err := filtWant(fmt.Sprintf("the %s read by a token that sees ALPHA", path), filtered, []uint64{2, 4}, []uint64{1, 3}); err != nil {
		return err
	}
	var sessions []string
	for _, s := range filtered.Sessions {
		sessions = append(sessions, s.Session)
	}
	slices.Sort(sessions)
	if want := []string{"ses_alpha", "ses_both"}; !slices.Equal(sessions, want) {
		return fmt.Errorf("the %s read by a token that sees ALPHA names sessions %v, want %v", path, sessions, want)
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
