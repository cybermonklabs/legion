package mergestate

import "errors"

// A legacy record is a pull request's record that an earlier release kept under another letter case
// of the pull request's canonical identity (Canonical), for example merge.CyberMonkLabs.Legion.
// pr6058.state where this release keeps merge.cybermonklabs.legion.pr6058.state. A legacy record is
// read-only history: this release never creates, owes, renews, prunes, publishes from or moves into
// one, and never creates or owes a record because one exists. It has one effect (noteLegacy).
// Dispatch still reads a legacy record that is due, while an earlier listener keeps it subscribed,
// and logs each such read (Reader), so a roll in either order loses no read and the log shows the
// reads stop after the roll. A later cleanup deletes legacy records.

// legacy reports whether r is a legacy record. A record under a configured former name is not one:
// a rename moves it (prepareMoves).
func (l *Listener) legacy(r Record) bool {
	return !r.TopicOnly && l.joined(r.PullRequest) != r.PullRequest
}

// noteLegacy is the one effect a legacy record has. Each scan remembers each legacy record's owed
// count (owed_seq). When a later scan of this process finds the count risen, an earlier release's
// writer owed the record a read: a head push, close or base push the earlier listener took, its
// scan's new subscriber, or an earlier Dispatch's topic resolution. The scan then owes the pull
// request's canonical record one read, as a head push of it does. An earlier listener's scan renews
// the legacy record's interest without raising the count, and owes nothing.
func (l *Listener) noteLegacy(recs []Record) error {
	seen := map[PullRequest]uint64{}
	var errs []error
	for _, r := range recs {
		if !l.legacy(r) || r.MovedTo != nil {
			continue
		}
		seen[r.PullRequest] = r.OwedSeq
		last, known := l.legacySeq[r.PullRequest]
		if !known || r.OwedSeq <= last {
			continue
		}
		if err := l.oweCanonical(l.canonical(r.PullRequest), r.Base); err != nil {
			seen[r.PullRequest] = last
			errs = append(errs, err)
		}
	}
	l.legacySeq = seen
	return errors.Join(errs...)
}

// oweCanonical owes canonical record p one read at base, and creates p when it has sessions, as a
// head push owes and creates it.
func (l *Listener) oweCanonical(p PullRequest, base string) error {
	interested := len(l.Subscribers.Sessions(p)) > 0
	now := l.now()
	_, _, err := update(l.Bucket, p, interested, func(r *Record) error {
		r.Owe(base)
		if interested {
			r.InterestUntil = max(r.InterestUntil, ms(now.Add(3*ScanInterval)))
		}
		return nil
	})
	return err
}
