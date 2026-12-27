package rolelease_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	succContext   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	succStreamID  = "0123456789abcdef0123456789abcdef"
	succPrincipal = "principal-1"
	succOther     = "principal-2"
)

type succImpl struct {
	coverage   func(value []byte, found bool, now time.Time) rolelease.SuccessionCoverage
	chain      func(w *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionChain, error)
	sweep      func(w *succWorld, read rolelease.SuccessionRead) (rolelease.SuccessionSweep, error)
	checkpoint func(w *succWorld, read rolelease.Entry, found bool, pass rolelease.SuccessionPass) (rolelease.Batch, bool, error)
	delivery   func(chain rolelease.SuccessionChain, state rolelease.PresenceStateOf) ([]rolelease.ChainDelivery, error)
	mail       func(delivery []rolelease.ChainDelivery, scope rolelease.ReadScope, mail rolelease.SessionMail) ([]rolelease.PredecessorMail, error)
	handOff    func(receiver, stopped rolelease.ReadScope, copies []rolelease.MailboxCopy) (rolelease.FilteredRead, error)
}

var succReal = succImpl{
	coverage: rolelease.ReadSuccessionCoverage,
	chain: func(_ *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionChain, error) {
		return rolelease.ReadSuccessionChain(successor, read)
	},
	sweep: func(_ *succWorld, read rolelease.SuccessionRead) (rolelease.SuccessionSweep, error) {
		return rolelease.SweepSuccession(read)
	},
	checkpoint: func(_ *succWorld, read rolelease.Entry, found bool, pass rolelease.SuccessionPass) (rolelease.Batch, bool, error) {
		return rolelease.DecideSuccessionCheckpoint(read, found, pass)
	},
	delivery: rolelease.DecideSuccessionDelivery,
	mail:     rolelease.ReadSuccessionMail,
	handOff: func(receiver, _ rolelease.ReadScope, copies []rolelease.MailboxCopy) (rolelease.FilteredRead, error) {
		return rolelease.FilterRead(rolelease.ReadPathHandOff, receiver, rolelease.Read{Copies: copies})
	},
}

func (i succImpl) with(change func(*succImpl)) succImpl {
	change(&i)
	return i
}

func (i succImpl) withChain(transform func(w *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error)) succImpl {
	return i.with(func(v *succImpl) {
		v.chain = func(w *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionChain, error) {
			changed, err := transform(w, successor, read)
			if err != nil {
				return rolelease.SuccessionChain{}, err
			}
			return rolelease.ReadSuccessionChain(successor, changed)
		}
	})
}

type succWorld struct {
	t0         time.Time
	links      *leasetest.Bucket
	mailbox    *leasetest.Mailbox
	presence   *leasetest.Presence
	principals map[string]string
	written    map[string]time.Time
	remembered map[string]bool
	sightings  map[string]time.Time
	lastRead   time.Time
	published  int
}

func newSuccWorld() *succWorld {
	return &succWorld{
		t0:         time.Now().UTC(),
		links:      leasetest.NewBucket(rolelease.SuccessionBucket, nil),
		mailbox:    leasetest.NewMailbox("ENVOY_MAILBOXES", succStreamID, nil),
		presence:   leasetest.NewPresence(),
		principals: map[string]string{},
		written:    map[string]time.Time{},
		remembered: map[string]bool{},
		sightings:  map[string]time.Time{},
	}
}

func (w *succWorld) at(hours float64) time.Time {
	return w.t0.Add(time.Duration(hours * float64(time.Hour)))
}

func (w *succWorld) principal(principal string, sessions ...string) {
	for _, session := range sessions {
		w.principals[session] = principal
	}
}

func (w *succWorld) principalOf(session string) (string, error) {
	principal, ok := w.principals[session]
	if !ok {
		return "", rolelease.ErrNotFound
	}
	return principal, nil
}

func (w *succWorld) link(successor, predecessor string, created time.Time) error {
	batch, err := rolelease.DecideSuccessionLink(successor, predecessor, w.principalOf, created)
	if err != nil {
		return err
	}
	if _, err := w.links.Apply(context.Background(), batch); err != nil {
		return err
	}
	w.written[rolelease.SuccessionLinkKey(successor, predecessor)] = created
	return nil
}

func (w *succWorld) linked(chainLinks ...[2]string) error {
	for _, l := range chainLinks {
		if err := w.link(l[0], l[1], w.t0); err != nil {
			return err
		}
	}
	return nil
}

func (w *succWorld) store(subject string, headers native.Headers, storedAt time.Time) (rolelease.MailboxCopy, error) {
	w.published++
	w.mailbox.NextStoredAt(storedAt)
	published, err := w.mailbox.Publish(context.Background(), rolelease.Publish{
		Subject: subject,
		MsgID:   fmt.Sprintf("copy-%d", w.published),
		Headers: headers,
		Body:    fmt.Appendf(nil, "payload of copy %d", w.published),
	})
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return w.mailbox.Get(context.Background(), published.Sequence)
}

func succMailbox(session string) string {
	subject, err := native.SessionMailboxSubject(session, succContext)
	if err != nil {
		panic(err)
	}
	return subject
}

func succOrigin(originSubject, project string) native.Headers {
	return native.Headers{{Name: native.HeaderOriginSubject, Value: originSubject}, {Name: native.HeaderOriginProject, Value: project}}
}

func (w *succWorld) mail(session, project string, storedAt time.Time) (rolelease.MailboxCopy, error) {
	return w.store(succMailbox(session), succOrigin("notifications.agent."+session, project), storedAt)
}

func (w *succWorld) marker(session string, storedAt time.Time, headers ...native.HeaderField) (rolelease.MailboxCopy, error) {
	return w.store(succMailbox(session), headers, storedAt)
}

func (w *succWorld) sight(session string, at time.Time) {
	w.presence.Heartbeat(session, "", at)
	w.sightings[session] = at
}

func (w *succWorld) expire(now time.Time) {
	for _, c := range w.mailbox.Stored() {
		if !now.Before(c.StoredAt.Add(rolelease.SessionCopyTTL)) {
			_ = w.mailbox.Delete(c.Sequence)
		}
	}
}

func (w *succWorld) mailOf(session string) (rolelease.SessionCopies, error) {
	info, err := w.mailbox.Info(context.Background())
	if err != nil {
		return rolelease.SessionCopies{}, err
	}
	prefix := native.SessionMailboxPrefix + session + "."
	mail := rolelease.SessionCopies{Through: info.LastSequence, Tail: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}}
	for _, c := range w.mailbox.Stored() {
		if strings.HasPrefix(c.Subject, prefix) {
			mail.Copies = append(mail.Copies, c)
		}
	}
	return mail, nil
}

func (w *succWorld) checkpointEntry() (rolelease.Entry, bool, error) {
	entry, err := w.links.Get(context.Background(), rolelease.SuccessionCheckpointKey)
	switch {
	case errors.Is(err, rolelease.ErrNotFound):
		return rolelease.Entry{}, false, nil
	case err != nil:
		return rolelease.Entry{}, false, err
	}
	return entry, true, nil
}

func (w *succWorld) coverage(impl succImpl, now time.Time) (rolelease.SuccessionCoverage, error) {
	entry, found, err := w.checkpointEntry()
	if err != nil {
		return rolelease.SuccessionCoverage{}, err
	}
	return impl.coverage(entry.Value, found, now), nil
}

func (w *succWorld) read(impl succImpl, now time.Time) (rolelease.SuccessionRead, error) {
	w.expire(now)
	w.lastRead = now
	listing, err := w.links.List(context.Background(), "link.>")
	if err != nil {
		return rolelease.SuccessionRead{}, err
	}
	coverage, err := w.coverage(impl, now)
	if err != nil {
		return rolelease.SuccessionRead{}, err
	}
	return rolelease.SuccessionRead{Links: listing, Coverage: coverage, Principal: w.principalOf, Mail: w.mailOf, Now: now}, nil
}

func (w *succWorld) chain(impl succImpl, successor string, now time.Time) (rolelease.SuccessionChain, error) {
	read, err := w.read(impl, now)
	if err != nil {
		return rolelease.SuccessionChain{}, err
	}
	return impl.chain(w, successor, read)
}

func (w *succWorld) evaluate(impl succImpl, now time.Time) (rolelease.SuccessionSweep, error) {
	read, err := w.read(impl, now)
	if err != nil {
		return rolelease.SuccessionSweep{}, err
	}
	w.remembered = map[string]bool{}
	for _, e := range read.Links.Entries {
		w.remembered[e.Key] = !e.Deleted
	}
	sweep, err := impl.sweep(w, read)
	if err != nil {
		return sweep, err
	}
	for _, batch := range sweep.WriteBacks {
		if _, err := w.links.Apply(context.Background(), batch); err != nil {
			return sweep, err
		}
		for _, op := range batch.Ops {
			w.written[op.Key] = now
		}
	}
	return sweep, nil
}

func (w *succWorld) advance(impl succImpl, read rolelease.Entry, found bool, pass rolelease.SuccessionPass) error {
	batch, ok, err := impl.checkpoint(w, read, found, pass)
	if err != nil || !ok {
		return err
	}
	_, err = w.links.Apply(context.Background(), batch)
	return err
}

func (w *succWorld) pass(impl succImpl, now time.Time) (rolelease.SuccessionSweep, error) {
	entry, found, err := w.checkpointEntry()
	if err != nil {
		return rolelease.SuccessionSweep{}, err
	}
	sweep, err := w.evaluate(impl, now)
	if err != nil {
		return sweep, err
	}
	return sweep, w.advance(impl, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{now}, CompletedAt: now, Complete: true})
}

func (w *succWorld) covered(impl succImpl, at time.Time) error {
	entry, found, err := w.checkpointEntry()
	if err != nil {
		return err
	}
	return w.advance(impl, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{at}, CompletedAt: at, Complete: true})
}

func (w *succWorld) coveredThrough() (time.Time, error) {
	entry, found, err := w.checkpointEntry()
	if err != nil || !found {
		return time.Time{}, err
	}
	checkpoint, err := rolelease.DecodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, entry.Value)
	return checkpoint.CoveredThrough, err
}

func (w *succWorld) storedLink(successor, predecessor string) (rolelease.SuccessionLink, error) {
	key := rolelease.SuccessionLinkKey(successor, predecessor)
	entry, ok := w.links.Peek(key)
	if !ok || entry.Deleted {
		return rolelease.SuccessionLink{}, fmt.Errorf("the bucket holds no link at %s", key)
	}
	return rolelease.DecodeSuccessionLink(key, entry.Value)
}

func (w *succWorld) hours(t time.Time) string {
	return fmt.Sprintf("hour %g", t.Sub(w.t0).Hours())
}

func (w *succWorld) delivered(impl succImpl, chain rolelease.SuccessionChain, scope rolelease.ReadScope, states map[string]rolelease.HolderState) ([]rolelease.PredecessorMail, error) {
	delivery, err := impl.delivery(chain, func(session string) (rolelease.HolderState, error) {
		if state, ok := states[session]; ok {
			return state, nil
		}
		return rolelease.HolderGone, nil
	})
	if err != nil {
		return nil, err
	}
	return impl.mail(delivery, scope, w.mailOf)
}

func succScope(projects ...string) rolelease.ReadScope {
	scope, err := rolelease.ReadCaller{Projects: projects}.Scope()
	if err != nil {
		panic(err)
	}
	return scope
}

func succIDs(copies ...rolelease.MailboxCopy) []string {
	ids := make([]string, 0, len(copies))
	for _, c := range copies {
		ids = append(ids, fmt.Sprintf("%s#%d %s %s", c.StreamID, c.Sequence, c.Subject, c.MsgID))
	}
	slices.Sort(ids)
	return ids
}

func succMailIDs(mail []rolelease.PredecessorMail) []string {
	var copies []rolelease.MailboxCopy
	for _, m := range mail {
		copies = append(copies, m.Copies...)
	}
	return succIDs(copies...)
}

func succWithheldIDs(mail []rolelease.PredecessorMail) []string {
	var copies []rolelease.MailboxCopy
	for _, m := range mail {
		copies = append(copies, m.Withheld...)
	}
	return succIDs(copies...)
}

func succSameIDs(what string, got, want []string) error {
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s: got %q, want %q", what, got, want)
	}
	return nil
}

func succFindEnd(chain rolelease.SuccessionChain, successor, predecessor string) (time.Time, bool) {
	for _, l := range chain.Links {
		if l.Link.Successor == successor && l.Link.Predecessor == predecessor {
			return l.End, true
		}
	}
	return time.Time{}, false
}

func (w *succWorld) wantEnd(chain rolelease.SuccessionChain, successor, predecessor string, want time.Time) error {
	end, ok := succFindEnd(chain, successor, predecessor)
	switch {
	case !ok:
		return fmt.Errorf("at %s the chain of %s holds no link %s to %s, want one that ends at %s", w.hours(w.lastRead), chain.Successor, successor, predecessor, w.hours(want))
	case !end.Equal(want):
		return fmt.Errorf("at %s the link %s to %s ends at %s, want %s", w.hours(w.lastRead), successor, predecessor, w.hours(end), w.hours(want))
	}
	return nil
}

func (w *succWorld) wantEnded(chain rolelease.SuccessionChain) error {
	if len(chain.Links) > 0 {
		return fmt.Errorf("at %s the chain of %s holds %d links, want none: its link has ended", w.hours(w.lastRead), chain.Successor, len(chain.Links))
	}
	return nil
}

func (w *succWorld) wantMail(impl succImpl, chain rolelease.SuccessionChain, want ...rolelease.MailboxCopy) error {
	mail, err := w.delivered(impl, chain, succScope(), nil)
	if err != nil {
		return err
	}
	return succSameIDs(fmt.Sprintf("the mail of %s's chain at %s", chain.Successor, w.hours(w.lastRead)), succMailIDs(mail), succIDs(want...))
}

func TestSuccessionReadsWholeSamePrincipalChain(t *testing.T) {
	rows := []recRow[succImpl]{
		{"replaced-twice", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
			before, err := w.mail("ses_a", "", w.at(1))
			if err != nil {
				return err
			}
			if err := w.link("ses_b", "ses_a", w.at(2)); err != nil {
				return err
			}
			if err := w.link("ses_c", "ses_b", w.at(3)); err != nil {
				return err
			}
			after, err := w.mail("ses_a", "", w.at(4))
			if err != nil {
				return err
			}
			ofB, err := w.mail("ses_b", "", w.at(5))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(6))
			if err != nil {
				return err
			}
			if err := w.wantMail(impl, chain, before, after, ofB); err != nil {
				return err
			}
			if stored := len(w.mailbox.Stored()); stored != 3 {
				return fmt.Errorf("the stream holds %d copies, want the 3 originals and no copy per hop", stored)
			}
			return nil
		}},
		{"late-mail-extends-the-successors-link", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
			if err := w.linked([2]string{"ses_b", "ses_a"}, [2]string{"ses_c", "ses_b"}); err != nil {
				return err
			}
			if err := w.covered(impl, w.at(60)); err != nil {
				return err
			}
			late, err := w.mail("ses_a", "", w.at(71))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(100))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c", "ses_b", w.at(143)); err != nil {
				return err
			}
			return w.wantMail(impl, chain, late)
		}},
		{"thousand-link-chain", func(impl succImpl) error {
			w := newSuccWorld()
			sessions := make([]string, 1001)
			for i := range sessions {
				sessions[i] = fmt.Sprintf("ses_%04d", i)
			}
			w.principal(succPrincipal, sessions...)
			for i := 1; i < len(sessions); i++ {
				if err := w.link(sessions[i], sessions[i-1], w.t0); err != nil {
					return err
				}
			}
			deepest, err := w.mail(sessions[0], "", w.at(1))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, sessions[1000], w.at(2))
			if err != nil {
				return err
			}
			if len(chain.Links) != 1000 {
				return fmt.Errorf("the chain holds %d links, want all 1000", len(chain.Links))
			}
			return w.wantMail(impl, chain, deepest)
		}},
		{"old-reads-decide-nothing", succOldReads},
	}
	faults := []recFault[succImpl]{
		{"immediate-predecessor-only", "replaced-twice", succReal.with(func(i *succImpl) {
			i.chain = func(_ *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionChain, error) {
				chain, err := rolelease.ReadSuccessionChain(successor, read)
				chain.Links = slices.DeleteFunc(chain.Links, func(l rolelease.LinkEnd) bool { return l.Link.Successor != successor })
				return chain, err
			}
		})},
		{"follow-the-links-of-an-old-listing", "old-reads-decide-nothing", succReal.withChain(func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			read.Links.Tail, read.Links.Filters = read.Links.LastSequence, nil
			return read, nil
		})},
		{"end-a-link-on-an-old-mail-read", "old-reads-decide-nothing", succReal.withChain(func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			read.Mail = succMailAsWhole(read.Mail)
			return read, nil
		})},
		{"deliver-an-old-mail-read", "old-reads-decide-nothing", succReal.with(func(i *succImpl) {
			i.mail = func(delivery []rolelease.ChainDelivery, scope rolelease.ReadScope, mail rolelease.SessionMail) ([]rolelease.PredecessorMail, error) {
				return rolelease.ReadSuccessionMail(delivery, scope, succMailAsWhole(mail))
			}
		})},
	}
	recRunRows(t, succReal, rows, faults)
}

func succMailAsWhole(mail rolelease.SessionMail) rolelease.SessionMail {
	return func(session string) (rolelease.SessionCopies, error) {
		read, err := mail(session)
		read.Tail = rolelease.StreamPosition{StreamID: succStreamID, Sequence: read.Through}
		return read, err
	}
}

func succOldReads(impl succImpl) error {
	w := newSuccWorld()
	w.principal(succPrincipal, "ses_c", "ses_b", "ses_a")
	if err := w.linked([2]string{"ses_b", "ses_a"}, [2]string{"ses_c", "ses_b"}); err != nil {
		return err
	}
	if _, err := w.mail("ses_a", "ALPHA", w.t0); err != nil {
		return err
	}
	if err := w.covered(impl, w.t0); err != nil {
		return err
	}
	behind := func(mail rolelease.SessionMail) rolelease.SessionMail {
		return func(session string) (rolelease.SessionCopies, error) {
			read, err := mail(session)
			read.Copies, read.Through = nil, read.Through-1
			return read, err
		}
	}
	var errs []error
	for name, c := range map[string]struct {
		change func(r *rolelease.SuccessionRead)
		want   error
	}{
		"a listing from before the successor's link": {func(r *rolelease.SuccessionRead) {
			r.Links.Entries = slices.DeleteFunc(r.Links.Entries, func(e rolelease.Entry) bool { return e.Key == rolelease.SuccessionLinkKey("ses_c", "ses_b") })
			r.Links.LastSequence--
		}, rolelease.ErrReadBehind},
		"a listing of one session's links": {func(r *rolelease.SuccessionRead) {
			r.Links.Entries = slices.DeleteFunc(r.Links.Entries, func(e rolelease.Entry) bool { return e.Key != rolelease.SuccessionLinkKey("ses_c", "ses_b") })
			r.Links.Filters = []string{"link.ses_c.*"}
		}, rolelease.ErrIncompleteEvidence},
		"mail read up to before its stream's tail": {func(r *rolelease.SuccessionRead) { r.Mail = behind(r.Mail) }, rolelease.ErrReadBehind},
	} {
		read, err := w.read(impl, w.at(1))
		if err != nil {
			return err
		}
		c.change(&read)
		chain, err := impl.chain(w, "ses_c", read)
		errs = append(errs, s3Expect(errors.Is(err, c.want), "the chain of ses_c over %s holds %d links and answers %v, want %v", name, len(chain.Links), err, c.want))
	}
	chain, err := w.chain(impl, "ses_c", w.at(1))
	if err != nil {
		return err
	}
	delivery, err := impl.delivery(chain, func(string) (rolelease.HolderState, error) { return rolelease.HolderGone, nil })
	if err != nil {
		return err
	}
	mail, err := impl.mail(delivery, succScope("ALPHA"), behind(w.mailOf))
	return errors.Join(append(errs, s3Expect(errors.Is(err, rolelease.ErrReadBehind), "a successor's read over an old read of its predecessors' mail delivers %d predecessors and answers %v", len(mail), err))...)
}

func succUnrolled(successor string, read rolelease.SuccessionRead, hops int) (rolelease.SuccessionRead, map[string]string, error) {
	bySuccessor := map[string][]rolelease.SuccessionLink{}
	for _, e := range read.Links.Entries {
		if e.Deleted {
			continue
		}
		link, err := rolelease.DecodeSuccessionLink(e.Key, e.Value)
		if err != nil {
			return read, nil, err
		}
		bySuccessor[link.Successor] = append(bySuccessor[link.Successor], link)
	}
	original := map[string]string{successor: successor}
	var links []rolelease.Entry
	frontier := []string{successor}
	for hop := 1; hop <= hops; hop++ {
		var next []string
		for _, alias := range frontier {
			for _, link := range bySuccessor[original[alias]] {
				to := fmt.Sprintf("%s-%d", link.Predecessor, hop)
				original[to] = link.Predecessor
				key := rolelease.SuccessionLinkKey(alias, to)
				value, err := rolelease.EncodeSuccessionLink(key, rolelease.SuccessionLink{Successor: alias, Predecessor: to, CreatedAt: link.CreatedAt, End: link.End})
				if err != nil {
					return read, nil, err
				}
				links = append(links, rolelease.Entry{Key: key, Value: value, Revision: uint64(len(links) + 1)})
				next = append(next, to)
			}
		}
		frontier = next
	}
	unrolled := read
	unrolled.Links = rolelease.Listing{Entries: links, LastSequence: uint64(len(links) + 1), Tail: uint64(len(links) + 1)}
	unrolled.Principal = func(session string) (string, error) { return read.Principal(original[session]) }
	unrolled.Mail = func(session string) (rolelease.SessionCopies, error) { return read.Mail(original[session]) }
	return unrolled, original, nil
}

func TestSuccessionCycleTerminatesWithoutDuplicateMail(t *testing.T) {
	rows := []recRow[succImpl]{
		{"three-session-cycle", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
			if err := w.linked([2]string{"ses_c", "ses_b"}, [2]string{"ses_b", "ses_a"}, [2]string{"ses_a", "ses_c"}); err != nil {
				return err
			}
			var stored []rolelease.MailboxCopy
			for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
				c, err := w.mail(session, "", w.at(1))
				if err != nil {
					return err
				}
				if session != "ses_c" {
					stored = append(stored, c)
				}
			}
			chain, err := w.chain(impl, "ses_c", w.at(2))
			if err != nil {
				return err
			}
			if len(chain.Links) > 3 {
				return fmt.Errorf("the walk of a 3-link cycle returned %d links: it did not stop at the visited session", len(chain.Links))
			}
			predecessors := map[string]int{}
			for _, l := range chain.Links {
				predecessors[l.Link.Predecessor]++
			}
			for session, n := range predecessors {
				if n > 1 || session == "ses_c" {
					return fmt.Errorf("the walk from ses_c names predecessor %s %d times", session, n)
				}
			}
			return w.wantMail(impl, chain, stored...)
		}},
		{"self-link", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_c")
			if _, err := rolelease.DecideSuccessionLink("ses_c", "ses_c", w.principalOf, w.t0); !errors.Is(err, rolelease.ErrLinkRefused) {
				return fmt.Errorf("the link check of a session to itself answered %v, want ErrLinkRefused", err)
			}
			key := rolelease.SuccessionLinkKey("ses_c", "ses_c")
			value, err := rolelease.EncodeSuccessionLink(key, rolelease.SuccessionLink{Successor: "ses_c", Predecessor: "ses_c", CreatedAt: w.t0, End: w.at(72)})
			if err != nil {
				return err
			}
			w.links.Put(key, value)
			if _, err := w.mail("ses_c", "", w.at(1)); err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(2))
			if err != nil {
				return err
			}
			if len(chain.Links) != 0 {
				return fmt.Errorf("the walk from ses_c over its own link returned %d links, want none", len(chain.Links))
			}
			return nil
		}},
	}
	faults := []recFault[succImpl]{
		{"no-visited-set", "three-session-cycle", succReal.with(func(i *succImpl) {
			i.chain = func(_ *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionChain, error) {
				unrolled, original, err := succUnrolled(successor, read, 9)
				if err != nil {
					return rolelease.SuccessionChain{}, err
				}
				chain, err := rolelease.ReadSuccessionChain(successor, unrolled)
				for n, l := range chain.Links {
					chain.Links[n].Link.Successor, chain.Links[n].Link.Predecessor = original[l.Link.Successor], original[l.Link.Predecessor]
				}
				return chain, err
			}
		})},
	}
	recRunRows(t, succReal, rows, faults)
}

func TestSuccessionStopsAtPrincipalChange(t *testing.T) {
	chainOfThree := func(impl succImpl, change func(w *succWorld)) (*succWorld, []rolelease.MailboxCopy, []rolelease.PredecessorMail, error) {
		w := newSuccWorld()
		w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
		if err := w.linked([2]string{"ses_c", "ses_b"}, [2]string{"ses_b", "ses_a"}); err != nil {
			return nil, nil, nil, err
		}
		var stored []rolelease.MailboxCopy
		for _, session := range []string{"ses_b", "ses_a"} {
			c, err := w.mail(session, "", w.at(1))
			if err != nil {
				return nil, nil, nil, err
			}
			stored = append(stored, c)
		}
		change(w)
		chain, err := w.chain(impl, "ses_c", w.at(2))
		if err != nil {
			return nil, nil, nil, err
		}
		mail, err := w.delivered(impl, chain, succScope(), nil)
		return w, stored, mail, err
	}
	rows := []recRow[succImpl]{
		{"intermediate-principal-change", func(impl succImpl) error {
			_, _, mail, err := chainOfThree(impl, func(w *succWorld) { w.principal(succOther, "ses_b") })
			if err != nil {
				return err
			}
			return succSameIDs("the mail past ses_b's principal change", succMailIDs(mail), nil)
		}},
		{"deeper-principal-change", func(impl succImpl) error {
			_, stored, mail, err := chainOfThree(impl, func(w *succWorld) { w.principal(succOther, "ses_a") })
			if err != nil {
				return err
			}
			return succSameIDs("the mail before ses_a's principal change", succMailIDs(mail), succIDs(stored[0]))
		}},
		{"no-recorded-principal", func(impl succImpl) error {
			_, _, mail, err := chainOfThree(impl, func(w *succWorld) { delete(w.principals, "ses_b") })
			if err != nil {
				return err
			}
			return succSameIDs("the mail past a session with no principal", succMailIDs(mail), nil)
		}},
		{"link-check-refuses-another-principal", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_c")
			w.principal(succOther, "ses_x")
			for _, pair := range [][2]string{{"ses_c", "ses_x"}, {"ses_c", "ses_none"}, {"ses_none", "ses_c"}, {"ses_c", "ses_c"}} {
				if _, err := rolelease.DecideSuccessionLink(pair[0], pair[1], w.principalOf, w.t0); !errors.Is(err, rolelease.ErrLinkRefused) {
					return fmt.Errorf("the link check of %s to %s answered %v, want ErrLinkRefused", pair[0], pair[1], err)
				}
			}
			unread := errors.New("the known-session read got no answer")
			_, err := rolelease.DecideSuccessionLink("ses_c", "ses_x", func(string) (string, error) { return "", unread }, w.t0)
			if !errors.Is(err, unread) || errors.Is(err, rolelease.ErrLinkRefused) {
				return fmt.Errorf("the link check with an unanswered principal read answered %v, want that error and no refusal", err)
			}
			return nil
		}},
	}
	faults := []recFault[succImpl]{
		{"ignore-principal-change", "intermediate-principal-change", succReal.withChain(func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			read.Principal = func(string) (string, error) { return succPrincipal, nil }
			return read, nil
		})},
	}
	recRunRows(t, succReal, rows, faults)
}

func TestLivePredecessorDelaysSuccessorMail(t *testing.T) {
	deliveredWith := func(impl succImpl, states map[string]rolelease.HolderState) ([]string, map[string]string, error) {
		w := newSuccWorld()
		w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
		if err := w.linked([2]string{"ses_c", "ses_b"}, [2]string{"ses_b", "ses_a"}); err != nil {
			return nil, nil, err
		}
		ids := map[string]string{}
		for _, session := range []string{"ses_b", "ses_a"} {
			c, err := w.mail(session, "", w.at(1))
			if err != nil {
				return nil, nil, err
			}
			ids[session] = succIDs(c)[0]
		}
		chain, err := w.chain(impl, "ses_c", w.at(2))
		if err != nil {
			return nil, nil, err
		}
		mail, err := w.delivered(impl, chain, succScope(), states)
		return succMailIDs(mail), ids, err
	}
	rows := []recRow[succImpl]{
		{"live-predecessor-waits", func(impl succImpl) error {
			got, _, err := deliveredWith(impl, map[string]rolelease.HolderState{"ses_b": rolelease.HolderLive})
			if err != nil {
				return err
			}
			if err := succSameIDs("the mail while ses_b is live", got, nil); err != nil {
				return err
			}
			got, ids, err := deliveredWith(impl, map[string]rolelease.HolderState{"ses_b": rolelease.HolderUnresponsive})
			if err != nil {
				return err
			}
			return succSameIDs("the mail once ses_b is unresponsive", got, succIDs2(ids["ses_a"], ids["ses_b"]))
		}},
		{"live-deeper-predecessor-waits", func(impl succImpl) error {
			got, ids, err := deliveredWith(impl, map[string]rolelease.HolderState{"ses_a": rolelease.HolderLive})
			if err != nil {
				return err
			}
			return succSameIDs("the mail while ses_a is live", got, succIDs2(ids["ses_b"]))
		}},
		{"gone-predecessors-deliver", func(impl succImpl) error {
			got, ids, err := deliveredWith(impl, map[string]rolelease.HolderState{"ses_a": rolelease.HolderGone, "ses_b": rolelease.HolderGone})
			if err != nil {
				return err
			}
			return succSameIDs("the mail once every predecessor is gone", got, succIDs2(ids["ses_a"], ids["ses_b"]))
		}},
		{"live-predecessor-on-another-path-waits", func(impl succImpl) error {
			diamond := [][2]string{{"ses_x", "ses_b"}, {"ses_x", "ses_c"}, {"ses_b", "ses_a"}, {"ses_c", "ses_a"}}
			for name, c := range map[string]struct {
				links   [][2]string
				ended   [2]string
				live    string
				waiting []string
			}{
				"a diamond, live on the first path":  {links: diamond, live: "ses_b", waiting: []string{"ses_a", "ses_b"}},
				"a diamond, live on the second path": {links: diamond, live: "ses_c", waiting: []string{"ses_a", "ses_c"}},
				"a direct link beside the live path": {links: [][2]string{{"ses_x", "ses_a"}, {"ses_x", "ses_c"}, {"ses_c", "ses_a"}}, live: "ses_c", waiting: []string{"ses_a", "ses_c"}},
				"a live session two links up":        {links: [][2]string{{"ses_x", "ses_b"}, {"ses_x", "ses_c"}, {"ses_b", "ses_a"}, {"ses_a", "ses_z"}, {"ses_c", "ses_d"}, {"ses_d", "ses_a"}}, live: "ses_c", waiting: []string{"ses_a", "ses_c", "ses_d", "ses_z"}},
				"a cycle back to the successor":      {links: [][2]string{{"ses_x", "ses_b"}, {"ses_x", "ses_c"}, {"ses_c", "ses_x"}}, live: "ses_c", waiting: []string{"ses_c"}},
				"a live path that has ended":         {links: diamond, ended: [2]string{"ses_c", "ses_a"}, live: "ses_c", waiting: []string{"ses_c"}},
			} {
				w := newSuccWorld()
				w.principal(succPrincipal, "ses_x", "ses_a", "ses_b", "ses_c", "ses_d", "ses_z")
				reached := map[string]rolelease.MailboxCopy{}
				for _, link := range c.links {
					created := w.at(72)
					if link == c.ended {
						created = w.t0
					}
					if err := w.link(link[0], link[1], created); err != nil {
						return err
					}
					if _, stored := reached[link[1]]; !stored && link[1] != "ses_x" {
						copied, err := w.mail(link[1], "", w.at(73))
						if err != nil {
							return err
						}
						reached[link[1]] = copied
					}
				}
				if err := w.covered(impl, w.at(73)); err != nil {
					return err
				}
				chain, err := w.chain(impl, "ses_x", w.at(74))
				if err != nil {
					return err
				}
				for _, live := range []bool{true, false} {
					states, want := map[string]rolelease.HolderState{}, []rolelease.MailboxCopy{}
					if live {
						states[c.live] = rolelease.HolderLive
					}
					for session, copied := range reached {
						if !live || !slices.Contains(c.waiting, session) {
							want = append(want, copied)
						}
					}
					mail, err := w.delivered(impl, chain, succScope(), states)
					if err != nil {
						return err
					}
					if err := succSameIDs(fmt.Sprintf("%s: the mail of ses_x with %s live %t", name, c.live, live), succMailIDs(mail), succIDs(want...)); err != nil {
						return err
					}
				}
			}
			return nil
		}},
	}
	faults := []recFault[succImpl]{
		{"follow-one-path-to-each-session", "live-predecessor-on-another-path-waits", succReal.with(func(i *succImpl) {
			i.delivery = func(chain rolelease.SuccessionChain, state rolelease.PresenceStateOf) ([]rolelease.ChainDelivery, error) {
				chain.Joins = nil
				return rolelease.DecideSuccessionDelivery(chain, state)
			}
		})},
		{"decide-the-waiting-in-one-pass", "live-predecessor-on-another-path-waits", succReal.with(func(i *succImpl) {
			i.delivery = func(chain rolelease.SuccessionChain, state rolelease.PresenceStateOf) ([]rolelease.ChainDelivery, error) {
				delivery, err := rolelease.DecideSuccessionDelivery(chain, state)
				waits := map[string]bool{}
				for n, d := range delivery {
					session := d.Link.Predecessor
					waits[session] = d.State == rolelease.HolderLive || waits[d.Link.Successor] || slices.ContainsFunc(chain.Joins, func(join rolelease.LinkEnd) bool {
						return join.Link.Predecessor == session && waits[join.Link.Successor]
					})
					delivery[n].Waits = waits[session]
				}
				return delivery, err
			}
		})},
		{"deliver-while-live", "live-predecessor-waits", succReal.with(func(i *succImpl) {
			i.delivery = func(chain rolelease.SuccessionChain, state rolelease.PresenceStateOf) ([]rolelease.ChainDelivery, error) {
				delivery, err := rolelease.DecideSuccessionDelivery(chain, state)
				for n := range delivery {
					delivery[n].Waits = false
				}
				return delivery, err
			}
		})},
	}
	recRunRows(t, succReal, rows, faults)
}

func succIDs2(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

func succMarkersAsData(marker string) func(*succWorld, string, rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
	return func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
		mail := read.Mail
		read.Mail = func(session string) (rolelease.SessionCopies, error) {
			read, err := mail(session)
			for n, c := range read.Copies {
				if slices.Contains(c.Headers, native.HeaderField{Name: native.HeaderMarker, Value: marker}) {
					read.Copies[n].Headers = succOrigin("notifications.agent."+session, "")
				}
			}
			return read, err
		}
		return read, nil
	}
}

func TestSightingDoesNotExtendSuccession(t *testing.T) {
	endsAt72 := func(impl succImpl, happen func(w *succWorld) error) error {
		w := newSuccWorld()
		w.principal(succPrincipal, "ses_b", "ses_c")
		if err := w.covered(impl, w.t0); err != nil {
			return err
		}
		if err := w.link("ses_c", "ses_b", w.t0); err != nil {
			return err
		}
		if err := happen(w); err != nil {
			return err
		}
		chain, err := w.chain(impl, "ses_c", w.at(72))
		if err != nil {
			return err
		}
		if err := w.wantEnded(chain); err != nil {
			return err
		}
		link, err := w.storedLink("ses_c", "ses_b")
		if err != nil {
			return err
		}
		if !link.End.Equal(w.at(72)) {
			return fmt.Errorf("the stored link ends at %s, want hour 72", w.hours(link.End))
		}
		return nil
	}
	rows := []recRow[succImpl]{
		{"registration-marker", func(impl succImpl) error {
			return endsAt72(impl, func(w *succWorld) error {
				_, err := w.marker("ses_b", w.at(71), native.HeaderField{Name: native.HeaderMarker, Value: native.MarkerRegistration})
				return err
			})
		}},
		{"presence-sighting", func(impl succImpl) error {
			return endsAt72(impl, func(w *succWorld) error {
				w.sight("ses_b", w.at(71))
				return nil
			})
		}},
		{"link-rewrite", func(impl succImpl) error {
			return endsAt72(impl, func(w *succWorld) error {
				err := w.link("ses_c", "ses_b", w.at(71))
				if !errors.Is(err, rolelease.ErrConditionFailed) {
					return fmt.Errorf("a second registration's link write answered %v, want a failed create condition", err)
				}
				key := rolelease.SuccessionLinkKey("ses_c", "ses_b")
				entry, _ := w.links.Peek(key)
				rewrite := rolelease.NewBatch(rolelease.SuccessionBucket, []rolelease.WriteKind{rolelease.WriteSuccessionEnd}, rolelease.UpdateOp(key, entry.Value, entry.Revision))
				if _, err := w.links.Apply(context.Background(), rewrite); err != nil {
					return err
				}
				w.written[key] = w.at(71)
				return nil
			})
		}},
		{"project-cut-dropped-copy", func(impl succImpl) error {
			return endsAt72(impl, func(w *succWorld) error {
				_, err := w.marker("ses_b", w.at(71),
					native.HeaderField{Name: native.HeaderMarker, Value: native.MarkerGap},
					native.HeaderField{Name: native.HeaderGapKind, Value: native.GapKindWithheld})
				return err
			})
		}},
		{"eligible-copy-extends", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_b", "ses_c")
			if err := w.covered(impl, w.t0); err != nil {
				return err
			}
			if err := w.link("ses_c", "ses_b", w.t0); err != nil {
				return err
			}
			if _, err := w.mail("ses_b", "", w.at(71)); err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(72))
			if err != nil {
				return err
			}
			return w.wantEnd(chain, "ses_c", "ses_b", w.at(143))
		}},
	}
	faults := []recFault[succImpl]{
		{"extend-from-registrations", "registration-marker", succReal.withChain(succMarkersAsData(native.MarkerRegistration))},
		{"extend-from-sightings", "presence-sighting", succReal.withChain(func(w *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			mail := read.Mail
			read.Mail = func(session string) (rolelease.SessionCopies, error) {
				read, err := mail(session)
				if at, ok := w.sightings[session]; ok {
					read.Copies = append(read.Copies, rolelease.MailboxCopy{StreamID: succStreamID, Sequence: 1 << 40, StoredAt: at, Subject: succMailbox(session), Headers: succOrigin("notifications.agent."+session, "")})
				}
				return read, err
			}
			return read, nil
		})},
		{"extend-from-rewrites", "link-rewrite", succReal.withChain(func(w *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			links := slices.Clone(read.Links.Entries)
			for n, e := range links {
				link, err := rolelease.DecodeSuccessionLink(e.Key, e.Value)
				if err != nil {
					return read, err
				}
				if end := w.written[e.Key].Add(rolelease.SessionCopyTTL); end.After(link.End) {
					link.End = end
				}
				if links[n].Value, err = rolelease.EncodeSuccessionLink(e.Key, link); err != nil {
					return read, err
				}
			}
			read.Links.Entries = links
			return read, nil
		})},
		{"extend-from-dropped-copies", "project-cut-dropped-copy", succReal.withChain(succMarkersAsData(native.MarkerGap))},
	}
	recRunRows(t, succReal, rows, faults)
}

type succPositionRule func(presence *leasetest.Presence, session string, lastWrite, now time.Time) bool

func TestSessionPositionRetained72HoursAfterLastWrite(t *testing.T) {
	real := func(_ *leasetest.Presence, _ string, lastWrite, now time.Time) bool {
		return rolelease.SessionPositionRetained(lastWrite, now)
	}
	wantRetained := func(rule succPositionRule, presence *leasetest.Presence, lastWrite time.Time, want bool) error {
		if got := rule(presence, "ses_b", lastWrite, time.Now()); got != want {
			return fmt.Errorf("%s after its last write, the position reads retained %t, want %t", time.Since(lastWrite), got, want)
		}
		return nil
	}
	sleepUntil := func(at time.Time) { synctest.Sleep(time.Until(at)) }
	rows := []recRow[succPositionRule]{
		{"retained-after-session-death", func(rule succPositionRule) error {
			presence := leasetest.NewPresence()
			start := time.Now()
			presence.Heartbeat("ses_b", "", start)
			lastWrite := start.Add(30 * time.Minute)
			sleepUntil(start.Add(2 * time.Hour))
			if _, err := presence.Read(context.Background(), "ses_b", ""); !errors.Is(err, rolelease.ErrNotFound) {
				return fmt.Errorf("the session's presence answered %v two hours after its last heartbeat, want it gone", err)
			}
			if err := wantRetained(rule, presence, lastWrite, true); err != nil {
				return err
			}
			sleepUntil(lastWrite.Add(rolelease.SessionCopyTTL - time.Nanosecond))
			if err := wantRetained(rule, presence, lastWrite, true); err != nil {
				return err
			}
			sleepUntil(lastWrite.Add(rolelease.SessionCopyTTL))
			return wantRetained(rule, presence, lastWrite, false)
		}},
		{"a-later-write-restarts-the-72-hours", func(rule succPositionRule) error {
			presence := leasetest.NewPresence()
			first := time.Now()
			later := first.Add(50 * time.Hour)
			sleepUntil(first.Add(rolelease.SessionCopyTTL))
			if err := wantRetained(rule, presence, later, true); err != nil {
				return err
			}
			sleepUntil(later.Add(rolelease.SessionCopyTTL))
			return wantRetained(rule, presence, later, false)
		}},
	}
	faults := []recFault[succPositionRule]{
		{"expire-positions-at-session-death", "retained-after-session-death", func(presence *leasetest.Presence, session string, lastWrite, now time.Time) bool {
			if _, err := presence.Read(context.Background(), session, ""); errors.Is(err, rolelease.ErrNotFound) {
				return false
			}
			return real(presence, session, lastWrite, now)
		}},
	}
	recRunRows[succPositionRule](t, real, rows, faults)
}

func TestSuccessionExpires72HoursAfterLastEligibleMessage(t *testing.T) {
	oneLink := func(impl succImpl) (*succWorld, error) {
		w := newSuccWorld()
		w.principal(succPrincipal, "ses_b", "ses_c")
		return w, w.link("ses_c", "ses_b", w.t0)
	}
	twoHistories := func(impl succImpl) (*succWorld, error) {
		w := newSuccWorld()
		w.principal(succPrincipal, "ses_b1", "ses_c1", "ses_b2", "ses_c2")
		return w, w.linked([2]string{"ses_c1", "ses_b1"}, [2]string{"ses_c2", "ses_b2"})
	}
	rows := []recRow[succImpl]{
		{"new-empty-link-ends-at-creation-plus-ttl", func(impl succImpl) error {
			w, err := oneLink(impl)
			if err != nil {
				return err
			}
			if err := w.covered(impl, w.t0); err != nil {
				return err
			}
			link, err := w.storedLink("ses_c", "ses_b")
			if err != nil {
				return err
			}
			if !link.CreatedAt.Equal(w.t0) || !link.End.Equal(w.at(72)) {
				return fmt.Errorf("a new link is created at %s and ends at %s, want hour 0 and hour 72", w.hours(link.CreatedAt), w.hours(link.End))
			}
			chain, err := w.chain(impl, "ses_c", w.at(72).Add(-time.Nanosecond))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c", "ses_b", w.at(72)); err != nil {
				return err
			}
			if chain, err = w.chain(impl, "ses_c", w.at(72)); err != nil {
				return err
			}
			if err := w.wantEnded(chain); err != nil {
				return err
			}
			key := rolelease.SuccessionLinkKey("ses_c", "ses_b")
			entry, _ := w.links.Peek(key)
			sweep, err := w.evaluate(impl, w.at(72))
			if err != nil {
				return err
			}
			if len(sweep.WriteBacks) != 0 || len(sweep.Deletes) != 1 {
				return fmt.Errorf("the sweep at hour 72 writes back %d ends and deletes %d links, want no write-back and one delete", len(sweep.WriteBacks), len(sweep.Deletes))
			}
			del := sweep.Deletes[0]
			if del.Class != "" || len(del.Ops) != 1 || del.Ops[0].Op != rolelease.OpDelete || del.Ops[0].Key != key || del.Ops[0].Revision != entry.Revision {
				return fmt.Errorf("the sweep's delete is %+v, want one delete of %s at revision %d with no class", del, key, entry.Revision)
			}
			if _, err := w.links.Apply(context.Background(), del); err != nil {
				return err
			}
			if chain, err = w.chain(impl, "ses_c", w.at(72).Add(100*time.Second)); err != nil {
				return err
			}
			if err := w.wantEnded(chain); err != nil {
				return err
			}
			read, err := w.read(impl, w.at(73))
			if err != nil {
				return err
			}
			read.Links.Entries = slices.DeleteFunc(read.Links.Entries, func(e rolelease.Entry) bool { return e.Deleted })
			if chain, err = impl.chain(w, "ses_c", read); err != nil {
				return err
			}
			return w.wantEnded(chain)
		}},
		{"mail-1ms-before-the-end", func(impl succImpl) error {
			w, err := oneLink(impl)
			if err != nil {
				return err
			}
			if err := w.covered(impl, w.t0); err != nil {
				return err
			}
			stored, err := w.mail("ses_b", "", w.at(72).Add(-time.Millisecond))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(72))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c", "ses_b", w.at(144).Add(-time.Millisecond)); err != nil {
				return err
			}
			if err := w.wantMail(impl, chain, stored); err != nil {
				return err
			}
			late, err := oneLink(impl)
			if err != nil {
				return err
			}
			if err := late.covered(impl, late.t0); err != nil {
				return err
			}
			if _, err := late.mail("ses_b", "", late.at(72)); err != nil {
				return err
			}
			if chain, err = late.chain(impl, "ses_c", late.at(72)); err != nil {
				return err
			}
			return late.wantEnded(chain)
		}},
		{"outage-across-the-end", func(impl succImpl) error {
			w, err := oneLink(impl)
			if err != nil {
				return err
			}
			if _, err := w.pass(impl, w.at(60)); err != nil {
				return err
			}
			stored, err := w.mail("ses_b", "", w.at(72).Add(-time.Millisecond))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(100))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c", "ses_b", w.at(144).Add(-time.Millisecond)); err != nil {
				return err
			}
			return w.wantMail(impl, chain, stored)
		}},
		{"two-histories-without-coverage", func(impl succImpl) error {
			for _, checkpoint := range []bool{false, true} {
				w, err := twoHistories(impl)
				if err != nil {
					return err
				}
				var unsweptFrom time.Time
				if checkpoint {
					unsweptFrom = w.at(1)
					if err := w.covered(impl, unsweptFrom); err != nil {
						return err
					}
				}
				if _, err := w.mail("ses_b1", "", w.at(71)); err != nil {
					return err
				}
				retained := map[string]rolelease.MailboxCopy{}
				for _, session := range []string{"ses_b1", "ses_b2"} {
					if retained[session], err = w.mail(session, "", w.at(142)); err != nil {
						return err
					}
				}
				for _, history := range [][2]string{{"ses_c1", "ses_b1"}, {"ses_c2", "ses_b2"}} {
					chain, err := w.chain(impl, history[0], w.at(145))
					if err != nil {
						return err
					}
					if err := w.wantEnd(chain, history[0], history[1], w.at(214)); err != nil {
						return fmt.Errorf("with a checkpoint %t: %w", checkpoint, err)
					}
					if err := w.wantMail(impl, chain, retained[history[1]]); err != nil {
						return err
					}
					want := rolelease.SuccessionRecovery{Successor: history[0], Predecessor: history[1], RecordedEnd: w.at(72), End: w.at(214), UnsweptFrom: unsweptFrom, UnsweptThrough: w.at(145)}
					if err := succWantRecoveries(chain.Recoveries, want); err != nil {
						return err
					}
				}
			}
			return nil
		}},
		{"two-histories-with-a-sweep-at-100", func(impl succImpl) error {
			w, err := twoHistories(impl)
			if err != nil {
				return err
			}
			if _, err := w.mail("ses_b1", "", w.at(71)); err != nil {
				return err
			}
			sweep, err := w.pass(impl, w.at(100))
			if err != nil {
				return err
			}
			link, err := w.storedLink("ses_c1", "ses_b1")
			if err != nil {
				return err
			}
			if !link.End.Equal(w.at(143)) {
				return fmt.Errorf("after the sweep at hour 100 the first history's link ends at %s, want hour 143", w.hours(link.End))
			}
			if len(sweep.Deletes) != 1 || sweep.Deletes[0].Ops[0].Key != rolelease.SuccessionLinkKey("ses_c2", "ses_b2") {
				return fmt.Errorf("the sweep at hour 100 deletes %+v, want only the second history's ended link", sweep.Deletes)
			}
			retained := map[string]rolelease.MailboxCopy{}
			for _, session := range []string{"ses_b1", "ses_b2"} {
				if retained[session], err = w.mail(session, "", w.at(142)); err != nil {
					return err
				}
			}
			chain, err := w.chain(impl, "ses_c1", w.at(145))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c1", "ses_b1", w.at(214)); err != nil {
				return err
			}
			if err := w.wantMail(impl, chain, retained["ses_b1"]); err != nil {
				return err
			}
			if _, err := w.storedLink("ses_c2", "ses_b2"); err != nil {
				return err
			}
			if chain, err = w.chain(impl, "ses_c2", w.at(145)); err != nil {
				return err
			}
			return w.wantEnded(chain)
		}},
		{"long-pass-65-70-66-137-142", func(impl succImpl) error {
			w, err := oneLink(impl)
			if err != nil {
				return err
			}
			entry, found, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			if _, err := w.evaluate(impl, w.at(65)); err != nil {
				return err
			}
			if _, err := w.mail("ses_b", "", w.at(66)); err != nil {
				return err
			}
			if err := w.advance(impl, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(65)}, CompletedAt: w.at(70), Complete: true}); err != nil {
				return err
			}
			later, err := w.mail("ses_b", "", w.at(137))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c", w.at(142))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c", "ses_b", w.at(209)); err != nil {
				return err
			}
			if err := w.wantMail(impl, chain, later); err != nil {
				return err
			}
			covered, err := w.coveredThrough()
			if err != nil {
				return err
			}
			if !covered.Equal(w.at(65)) {
				return fmt.Errorf("the pass that read at hour 65 and completed at hour 70 records coverage at %s, want hour 65", w.hours(covered))
			}
			return nil
		}},
		{"partial-failed-and-crashed-passes-keep-coverage", func(impl succImpl) error {
			w := newSuccWorld()
			wantCoverage := func(after string, want time.Time) error {
				covered, err := w.coveredThrough()
				if err != nil {
					return err
				}
				if !covered.Equal(want) {
					return fmt.Errorf("after %s the coverage is at %s, want %s", after, w.hours(covered), w.hours(want))
				}
				return nil
			}
			if err := w.covered(impl, w.at(10)); err != nil {
				return err
			}
			for name, pass := range map[string]rolelease.SuccessionPass{
				"a partial pass": {SourceReads: []time.Time{w.at(20)}, CompletedAt: w.at(21)},
				"a failed pass":  {SourceReads: []time.Time{w.at(25)}, CompletedAt: w.at(26)},
			} {
				entry, found, err := w.checkpointEntry()
				if err != nil {
					return err
				}
				if err := w.advance(impl, entry, found, pass); err != nil {
					return err
				}
				if err := wantCoverage(name, w.at(10)); err != nil {
					return err
				}
			}
			entry, found, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			if _, _, err := impl.checkpoint(w, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(30)}, CompletedAt: w.at(31), Complete: true}); err != nil {
				return err
			}
			if err := wantCoverage("a crash before the checkpoint write", w.at(10)); err != nil {
				return err
			}
			stale, staleFound, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			if err := w.advance(impl, stale, staleFound, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(50)}, CompletedAt: w.at(51), Complete: true}); err != nil {
				return err
			}
			err = w.advance(impl, stale, staleFound, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(40)}, CompletedAt: w.at(52), Complete: true})
			if !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("the slower pass's checkpoint write on the revision it read answered %v, want a failed condition", err)
			}
			if err := wantCoverage("two passes raced", w.at(50)); err != nil {
				return err
			}
			current, currentFound, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			if _, ok, err := impl.checkpoint(w, current, currentFound, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(45)}, CompletedAt: w.at(60), Complete: true}); err != nil || ok {
				return fmt.Errorf("a complete pass with coverage below the checkpoint's decides a write %t, %v; want none", ok, err)
			}
			return nil
		}},
		{"crash-after-the-link-delete-and-the-checkpoint", func(impl succImpl) error {
			ctx := context.Background()
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_c", "ses_b")
			if err := w.link("ses_c", "ses_b", w.t0); err != nil {
				return err
			}
			key := rolelease.SuccessionLinkKey("ses_c", "ses_b")
			read, err := w.read(impl, w.at(72))
			if err != nil {
				return err
			}
			sweep, err := impl.sweep(w, read)
			if err != nil {
				return err
			}
			if len(sweep.Deletes) != 1 {
				return fmt.Errorf("the sweep at hour 72 deletes %d links, want one", len(sweep.Deletes))
			}
			w.links.LoseNextAnswer()
			if _, err := w.links.Apply(ctx, sweep.Deletes[0]); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the link delete whose answer was lost answers %v", err)
			}
			if read, err = w.read(impl, w.at(73)); err != nil {
				return err
			}
			again, err := impl.sweep(w, read)
			if err != nil {
				return err
			}
			entry, _ := w.links.Peek(key)
			chain, err := w.chain(impl, "ses_c", w.at(73))
			if err != nil {
				return err
			}
			pass := rolelease.SuccessionPass{SourceReads: []time.Time{w.at(80)}, CompletedAt: w.at(81), Complete: true}
			checkpoint, found, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			batch, ok, err := impl.checkpoint(w, checkpoint, found, pass)
			if err != nil || !ok {
				return fmt.Errorf("the complete pass's checkpoint decides a write %t, %v", ok, err)
			}
			w.links.LoseNextAnswer()
			if _, err := w.links.Apply(ctx, batch); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the checkpoint write whose answer was lost answers %v", err)
			}
			covered, err := w.coveredThrough()
			if err != nil {
				return err
			}
			if checkpoint, found, err = w.checkpointEntry(); err != nil {
				return err
			}
			_, rewrite, err := impl.checkpoint(w, checkpoint, found, pass)
			return errors.Join(err, w.wantEnded(chain),
				s2Expect(len(again.Deletes) == 0 && entry.Deleted, "after the delete's lost answer the link is deleted %t and the restarted sweep deletes %d links", entry.Deleted, len(again.Deletes)),
				s2Expect(covered.Equal(w.at(80)), "after the checkpoint's lost answer the coverage is at %s, want hour 80", w.hours(covered)),
				s2Expect(!rewrite, "the restarted pass decides another checkpoint write over the landed one"),
			)
		}},
		{"links-created-during-a-pass", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_b1", "ses_c1", "ses_b2", "ses_c2")
			if err := w.link("ses_c1", "ses_b1", w.t0); err != nil {
				return err
			}
			entry, found, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			if _, err := w.evaluate(impl, w.at(9)); err != nil {
				return err
			}
			direct, err := w.mail("ses_b2", "", w.at(10))
			if err != nil {
				return err
			}
			if err := w.link("ses_c2", "ses_b2", w.at(10)); err != nil {
				return err
			}
			topic, err := w.store(succMailbox("ses_b2"), succOrigin("notifications.dispatch.issue.ALPHA-1.updated", "ALPHA"), w.at(10))
			if err != nil {
				return err
			}
			deadLetter, err := native.DeadLetterSubject("ses_b2", succContext)
			if err != nil {
				return err
			}
			if _, err := w.store(deadLetter, succOrigin("notifications.agent.ses_b2", ""), w.at(10)); err != nil {
				return err
			}
			if err := w.advance(impl, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(9)}, CompletedAt: w.at(11), Complete: true}); err != nil {
				return err
			}
			link, err := w.storedLink("ses_c2", "ses_b2")
			if err != nil {
				return err
			}
			if !link.CreatedAt.Equal(w.at(10)) || !link.End.Equal(w.at(82)) {
				return fmt.Errorf("the link created during the pass is created at %s and ends at %s, want hour 10 and hour 82", w.hours(link.CreatedAt), w.hours(link.End))
			}
			later, err := w.mail("ses_b2", "", w.at(70))
			if err != nil {
				return err
			}
			chain, err := w.chain(impl, "ses_c2", w.at(80))
			if err != nil {
				return err
			}
			if err := w.wantEnd(chain, "ses_c2", "ses_b2", w.at(142)); err != nil {
				return err
			}
			mail, err := w.delivered(impl, chain, succScope("ALPHA"), nil)
			if err != nil {
				return err
			}
			return succSameIDs("the mail of the link created during the pass", succMailIDs(mail), succIDs(direct, topic, later))
		}},
		{"out-of-order-stored-times", func(impl succImpl) error {
			for _, order := range [][]float64{{71, 130, 60}, {60, 71, 130}, {60, 130, 71}, {71, 60, 130}, {130, 60, 71}, {130, 71, 60}} {
				for _, exact := range []bool{true, false} {
					w, err := oneLink(impl)
					if err != nil {
						return err
					}
					if exact {
						if err := w.covered(impl, w.at(100)); err != nil {
							return err
						}
					}
					for _, hour := range order {
						if _, err := w.mail("ses_b", "", w.at(hour)); err != nil {
							return err
						}
					}
					chain, err := w.chain(impl, "ses_c", w.at(131))
					if err != nil {
						return err
					}
					if err := w.wantEnd(chain, "ses_c", "ses_b", w.at(202)); err != nil {
						return fmt.Errorf("stored times %v by rising sequence, exact mode %t: %w", order, exact, err)
					}
				}
			}
			return nil
		}},
		{"converging-paths", func(impl succImpl) error {
			var errs []error
			for _, deepest := range []string{"ses_a", "ses_z"} {
				for _, cyclic := range []bool{false, true} {
					if err := succConverging(impl, deepest, cyclic); err != nil {
						errs = append(errs, fmt.Errorf("the deepest session %s, a cycle %t: %w", deepest, cyclic, err))
					}
				}
			}
			return errors.Join(errs...)
		}},
		{"three-hop-fixed-point", func(impl succImpl) error {
			w := newSuccWorld()
			w.principal(succPrincipal, "ses_a", "ses_b", "ses_c")
			if err := w.linked([2]string{"ses_c", "ses_b"}, [2]string{"ses_b", "ses_a"}); err != nil {
				return err
			}
			if err := w.covered(impl, w.at(100)); err != nil {
				return err
			}
			var stored []rolelease.MailboxCopy
			for _, hour := range []float64{71, 142} {
				c, err := w.mail("ses_a", "", w.at(hour))
				if err != nil {
					return err
				}
				stored = append(stored, c)
			}
			chain, err := w.chain(impl, "ses_c", w.at(142.5))
			if err != nil {
				return err
			}
			for _, link := range [][2]string{{"ses_c", "ses_b"}, {"ses_b", "ses_a"}} {
				if err := w.wantEnd(chain, link[0], link[1], w.at(214)); err != nil {
					return err
				}
			}
			return w.wantMail(impl, chain, stored...)
		}},
		{"retained-only-evaluation-data", func(impl succImpl) error {
			w, err := oneLink(impl)
			if err != nil {
				return err
			}
			stored, err := w.mail("ses_b", "", w.at(100))
			if err != nil {
				return err
			}
			want := rolelease.SuccessionRecovery{Successor: "ses_c", Predecessor: "ses_b", RecordedEnd: w.at(72), End: w.at(172), UnsweptThrough: w.at(110)}
			chain, err := w.chain(impl, "ses_c", w.at(110))
			if err != nil {
				return err
			}
			if err := succWantRecoveries(chain.Recoveries, want); err != nil {
				return err
			}
			sweep, err := w.evaluate(impl, w.at(110))
			if err != nil {
				return err
			}
			if err := succWantRecoveries(sweep.Recoveries, want); err != nil {
				return err
			}
			if text := fmt.Sprintf("%+v %+v", chain.Recoveries, sweep.Recoveries); strings.Contains(text, string(stored.Body)) {
				return fmt.Errorf("the evaluation data holds the message payload: %s", text)
			}
			recovery := reflect.TypeFor[rolelease.SuccessionRecovery]()
			for field := range recovery.Fields() {
				if field.Type != reflect.TypeFor[string]() && field.Type != reflect.TypeFor[time.Time]() {
					return fmt.Errorf("the evaluation data's field %s is a %s, which can hold a payload", field.Name, field.Type)
				}
			}
			if err := w.covered(impl, w.at(110)); err != nil {
				return err
			}
			if chain, err = w.chain(impl, "ses_c", w.at(111)); err != nil {
				return err
			}
			if len(chain.Recoveries) != 0 {
				return fmt.Errorf("an exact read returned evaluation data %+v, want none", chain.Recoveries)
			}
			return nil
		}},
		{"complete-checkpoint-alone-ends-fallback", func(impl succImpl) error {
			w, err := oneLink(impl)
			if err != nil {
				return err
			}
			wantMode := func(at float64, extra time.Duration, want rolelease.SuccessionMode) error {
				coverage, err := w.coverage(impl, w.at(at).Add(extra))
				if err != nil {
					return err
				}
				if coverage.Mode != want {
					return fmt.Errorf("at %s the mode is %s, want %s", w.hours(w.at(at).Add(extra)), coverage.Mode, want)
				}
				return nil
			}
			if err := wantMode(10, 0, rolelease.SuccessionRetainedOnly); err != nil {
				return err
			}
			if _, err := w.evaluate(impl, w.at(10)); err != nil {
				return err
			}
			entry, found, err := w.checkpointEntry()
			if err != nil {
				return err
			}
			if err := w.advance(impl, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(10)}, CompletedAt: w.at(11)}); err != nil {
				return err
			}
			if err := wantMode(12, 0, rolelease.SuccessionRetainedOnly); err != nil {
				return err
			}
			if err := w.advance(impl, entry, found, rolelease.SuccessionPass{SourceReads: []time.Time{w.at(20)}, CompletedAt: w.at(21), Complete: true}); err != nil {
				return err
			}
			if err := wantMode(21, 0, rolelease.SuccessionExact); err != nil {
				return err
			}
			if err := wantMode(92, 0, rolelease.SuccessionExact); err != nil {
				return err
			}
			return wantMode(92, time.Nanosecond, rolelease.SuccessionRetainedOnly)
		}},
	}
	faults := []recFault[succImpl]{
		{"link-ttl-or-bucket-age", "outage-across-the-end", succReal.withChain(func(w *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			read.Links.Entries = slices.DeleteFunc(slices.Clone(read.Links.Entries), func(e rolelease.Entry) bool {
				written, ok := w.written[e.Key]
				return ok && !read.Now.Before(written.Add(rolelease.SessionCopyTTL))
			})
			return read, nil
		})},
		{"exact-mode-without-fresh-coverage", "two-histories-without-coverage", succReal.with(func(i *succImpl) {
			i.coverage = func(value []byte, found bool, now time.Time) rolelease.SuccessionCoverage {
				coverage := rolelease.ReadSuccessionCoverage(value, found, now)
				coverage.Mode = rolelease.SuccessionExact
				return coverage
			}
		})},
		{"revive-ended-link-with-late-mail", "two-histories-with-a-sweep-at-100", succReal.withChain(func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			links := slices.Clone(read.Links.Entries)
			for n, e := range links {
				if e.Deleted {
					continue
				}
				link, err := rolelease.DecodeSuccessionLink(e.Key, e.Value)
				if err != nil {
					return read, err
				}
				mail, err := read.Mail(link.Predecessor)
				if err != nil {
					return read, err
				}
				for _, c := range mail.Copies {
					if end := c.StoredAt.Add(rolelease.SessionCopyTTL); end.After(link.End) {
						link.End = end
					}
				}
				if links[n].Value, err = rolelease.EncodeSuccessionLink(e.Key, link); err != nil {
					return read, err
				}
			}
			read.Links.Entries = links
			return read, nil
		})},
		{"wall-completion-as-coverage", "long-pass-65-70-66-137-142", succReal.with(func(i *succImpl) {
			i.checkpoint = func(_ *succWorld, read rolelease.Entry, found bool, pass rolelease.SuccessionPass) (rolelease.Batch, bool, error) {
				pass.SourceReads = []time.Time{pass.CompletedAt}
				return rolelease.DecideSuccessionCheckpoint(read, found, pass)
			}
		})},
		{"advance-partial-checkpoint", "partial-failed-and-crashed-passes-keep-coverage", succReal.with(func(i *succImpl) {
			i.checkpoint = func(_ *succWorld, read rolelease.Entry, found bool, pass rolelease.SuccessionPass) (rolelease.Batch, bool, error) {
				pass.Complete = true
				return rolelease.DecideSuccessionCheckpoint(read, found, pass)
			}
		})},
		{"ignore-checkpoint-revision", "partial-failed-and-crashed-passes-keep-coverage", succReal.with(func(i *succImpl) {
			i.checkpoint = func(w *succWorld, read rolelease.Entry, found bool, pass rolelease.SuccessionPass) (rolelease.Batch, bool, error) {
				batch, ok, err := rolelease.DecideSuccessionCheckpoint(read, found, pass)
				if current, stored := w.links.Peek(rolelease.SuccessionCheckpointKey); ok && stored {
					batch.Ops = []rolelease.KeyOp{rolelease.UpdateOp(rolelease.SuccessionCheckpointKey, batch.Ops[0].Value, current.Revision)}
				}
				return batch, ok, err
			}
		})},
		{"skip-concurrently-created-links", "links-created-during-a-pass", succReal.withChain(func(w *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			read.Links.Entries = slices.DeleteFunc(slices.Clone(read.Links.Entries), func(e rolelease.Entry) bool { return !w.remembered[e.Key] })
			return read, nil
		})},
		{"last-sequence-time", "out-of-order-stored-times", succReal.withChain(func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			mail := read.Mail
			read.Mail = func(session string) (rolelease.SessionCopies, error) {
				read, err := mail(session)
				if len(read.Copies) > 0 {
					read.Copies = []rolelease.MailboxCopy{slices.MaxFunc(read.Copies, func(x, y rolelease.MailboxCopy) int { return cmp.Compare(x.Sequence, y.Sequence) })}
				}
				return read, err
			}
			return read, nil
		})},
		{"one-non-fixed-point-pass", "three-hop-fixed-point", succReal.withChain(func(_ *succWorld, _ string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
			recorded := map[string]time.Time{}
			for _, e := range read.Links.Entries {
				link, err := rolelease.DecodeSuccessionLink(e.Key, e.Value)
				if err != nil {
					return read, err
				}
				if link.End.After(recorded[link.Predecessor]) {
					recorded[link.Predecessor] = link.End
				}
			}
			mail := read.Mail
			read.Mail = func(session string) (rolelease.SessionCopies, error) {
				read, err := mail(session)
				read.Copies = slices.DeleteFunc(read.Copies, func(c rolelease.MailboxCopy) bool { return !c.StoredAt.Before(recorded[session]) })
				return read, err
			}
			return read, nil
		})},
		{"first-path-only", "converging-paths", succReal.withChain(succFirstPath)},
		{"immediate-mail-only", "three-hop-fixed-point", succReal.with(func(i *succImpl) {
			i.chain = func(_ *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionChain, error) {
				full, err := rolelease.ReadSuccessionChain(successor, read)
				if err != nil {
					return full, err
				}
				var kept []rolelease.LinkEnd
				for _, l := range full.Links {
					alone := read
					alone.Links.Entries = slices.DeleteFunc(slices.Clone(read.Links.Entries), func(e rolelease.Entry) bool {
						return e.Key != rolelease.SuccessionLinkKey(l.Link.Successor, l.Link.Predecessor)
					})
					one, err := rolelease.ReadSuccessionChain(l.Link.Successor, alone)
					if err != nil {
						return full, err
					}
					kept = append(kept, one.Links...)
				}
				full.Links = kept
				return full, nil
			}
		})},
	}
	recRunRows(t, succReal, rows, faults)
}

func succWantRecoveries(got []rolelease.SuccessionRecovery, want rolelease.SuccessionRecovery) error {
	same := len(got) == 1 &&
		got[0].Successor == want.Successor && got[0].Predecessor == want.Predecessor &&
		got[0].RecordedEnd.Equal(want.RecordedEnd) && got[0].End.Equal(want.End) &&
		got[0].UnsweptFrom.Equal(want.UnsweptFrom) && got[0].UnsweptThrough.Equal(want.UnsweptThrough)
	if !same {
		return fmt.Errorf("the retained-only evaluation data is %+v, want one evaluation %+v", got, want)
	}
	return nil
}

func succConverging(impl succImpl, a string, cyclic bool) error {
	const b, c, d = "ses_b", "ses_c", "ses_d"
	w := newSuccWorld()
	w.principal(succPrincipal, a, b, c, d)
	created := map[[2]string]float64{{b, a}: 0, {c, a}: 10, {b, c}: 10, {d, b}: 10}
	ended := []string{rolelease.SuccessionLinkKey(b, a)}
	if cyclic {
		created[[2]string{a, d}] = 10
		ended = append(ended, rolelease.SuccessionLinkKey(a, d))
	}
	for link, hour := range created {
		if err := w.link(link[0], link[1], w.at(hour)); err != nil {
			return err
		}
	}
	if err := w.covered(impl, w.at(100)); err != nil {
		return err
	}
	var stored []rolelease.MailboxCopy
	for _, hour := range []float64{75, 140} {
		copied, err := w.mail(a, "", w.at(hour))
		if err != nil {
			return err
		}
		stored = append(stored, copied)
	}
	chain, err := w.chain(impl, d, w.at(145))
	if err != nil {
		return err
	}
	errs := []error{
		w.wantEnd(chain, d, b, w.at(212)), w.wantEnd(chain, b, c, w.at(212)), w.wantEnd(chain, c, a, w.at(212)),
		s2Expect(len(chain.Links) == 3, "the chain of %s holds %d links, want the 3 in force and not the ended %s to %s", d, len(chain.Links), b, a),
		w.wantMail(impl, chain, stored...),
	}
	sweep, err := w.evaluate(impl, w.at(145))
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	var deleted []string
	for _, batch := range sweep.Deletes {
		deleted = append(deleted, batch.Ops[0].Key)
	}
	slices.Sort(ended)
	slices.Sort(deleted)
	return errors.Join(append(errs, s2Expect(slices.Equal(deleted, ended) && len(sweep.WriteBacks) == 3, "the sweep deletes %q and writes back %d ends, want %q and the 3 extended ends", deleted, len(sweep.WriteBacks), ended))...)
}

func succFirstPath(_ *succWorld, successor string, read rolelease.SuccessionRead) (rolelease.SuccessionRead, error) {
	links := slices.SortedFunc(slices.Values(read.Links.Entries), func(x, y rolelease.Entry) int { return strings.Compare(x.Key, y.Key) })
	read.Links.Entries = nil
	visited := map[string]bool{successor: true}
	for queue := []string{successor}; len(queue) > 0; queue = queue[1:] {
		for _, e := range links {
			info, err := rolelease.ParseKey(e.Key)
			if err != nil {
				return read, err
			}
			if info.Successor == queue[0] && !visited[info.Predecessor] {
				visited[info.Predecessor] = true
				read.Links.Entries = append(read.Links.Entries, e)
				queue = append(queue, info.Predecessor)
			}
		}
	}
	return read, nil
}
