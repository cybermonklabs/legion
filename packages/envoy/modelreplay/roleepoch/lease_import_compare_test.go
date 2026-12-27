package roleepoch_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// compare compares what the stores hold with the model's state after each step.
func (w *imWorld) compare() error {
	var errs []error
	for _, compare := range []func() error{
		w.compareGeneration, w.compareAuthority, w.compareCopies, w.compareRecords, w.comparePlans, w.compareLanes, w.compareEvents,
	} {
		errs = append(errs, compare())
	}
	return errors.Join(errs...)
}

func imWant(what string, code, model any) error {
	if fmt.Sprint(code) == fmt.Sprint(model) {
		return nil
	}
	return fmt.Errorf("%s: the code has %v, the model %v", what, code, model)
}

func (w *imWorld) compareGeneration() error {
	s := w.cur()
	stamp, err := rolelease.DecodeStamp(rolelease.StampKey, w.stampRead().Entry.Value)
	if err != nil {
		return err
	}
	key, err := rolelease.CompleteKey(w.gen)
	if err != nil {
		return err
	}
	read := w.keyRead(key)
	errs := []error{
		imWant("generation", w.gen, s.Generation), imWant("stamp", stamp.State, s.Stamp.State), imWant("stamp generation", stamp.Generation, s.Generation),
		imWant("complete key", read.Found, s.Bucket.Complete == s.Generation),
	}
	if read.Found {
		complete, err := rolelease.DecodeComplete(key, read.Entry.Value)
		errs = append(errs, err, imWant("complete bucket", complete.StreamID, imBucket(s.Bucket.CompleteStream)))
	}
	if s.Job.Kind == "recovery" {
		errs = append(errs, imWant("possible loss", w.basis.Lossy, s.Lossy))
	}
	return errors.Join(errs...)
}

func (w *imWorld) compareAuthority() error {
	s := w.cur().Bucket
	lease, err := w.lease()
	if err != nil {
		return err
	}
	state := map[rolelease.RecordState]string{
		rolelease.RecordAbsent: "absent", rolelease.RecordPrepared: "prepared", rolelease.RecordQuiesced: "prepared",
		rolelease.RecordGuarded: "guard", rolelease.RecordUnleased: "guard", rolelease.RecordActive: "active",
	}[lease.State]
	errs := []error{imWant("lease", state, s.Lease), imWant("decision for no lease", lease.State == rolelease.RecordUnleased, s.Decided)}
	var pending string
	var recovery uint64
	recovered := false
	if guard := lease.Lease.Activating; guard != nil && guard.Recovery != nil {
		recovery = guard.Recovery.Generation
	}
	if a := lease.Authority(); a != nil {
		if a.PendingImport != nil {
			pending = a.PendingImport.ActivationID
			if a.PendingImport.Recovery != nil {
				recovery = a.PendingImport.Recovery.Generation
			}
		}
		recovered = a.Recovered != nil && a.Recovered.Generation == w.gen
		project := a.Projects[imProject]
		errs = append(errs, imWant("handled position", project.Handled, w.mail[s.Handled]), imWant("expiry floor", project.Floor, w.mail[s.Expired]))
	}
	return errors.Join(append(errs, imWant("pending import", pending, w.activation(s.Pending)), imWant("recovery of the import", recovery, s.Recovery),
		imWant("completed recovery", recovered, s.Completed == w.cur().Generation))...)
}

func (w *imWorld) compareCopies() error {
	s := w.cur()
	stored := map[uint64]rolelease.MailboxCopy{}
	for _, c := range w.mailbox.Stored() {
		if c.Subject == lrSubject(imProject) && !lrIsMarker(c) {
			stored[c.Sequence] = c
		}
	}
	var errs []error
	for k, m := range s.Copies {
		seq := w.mail[m.Seq]
		c, ok := stored[seq]
		if delete(stored, seq); !ok {
			errs = append(errs, fmt.Errorf("copy %d: the mailbox holds none at %d", k, seq))
			continue
		}
		_, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
		if err != nil {
			return err
		}
		var anchor uint64
		if wrapper.Anchor != nil {
			anchor = wrapper.Anchor.Sequence
		}
		_, activation, _ := native.ParseRoleCopyMsgID(c.MsgID)
		message, err := imMessageOf(c)
		after, parseErr := strconv.ParseUint(lrHeader(c, native.HeaderRolePredecessor), 10, 64)
		if marker, err := w.mailbox.Get(w.ctx, after); err == nil && lrIsMarker(marker) {
			after = w.mail[m.After]
		}
		what := fmt.Sprintf("copy %d: ", k)
		errs = append(errs, err, parseErr, imWant(what+"publication", c.PublicationID, w.publicationID(m.Publication)), imWant(what+"message", message, m.Message),
			imWant(what+"anchor", anchor, w.note[m.Anchor]), imWant(what+"activation", activation, w.activation(m.Activation)), imWant(what+"predecessor", after, w.mail[m.After]))
		if slices.Contains(s.Bucket.Claimed, m.Seq) {
			errs = append(errs, w.compareClaim(seq))
		}
	}
	for seq := range stored {
		errs = append(errs, fmt.Errorf("the mailbox holds a copy at %d that the model lacks", seq))
	}
	return errors.Join(errs...)
}

func (w *imWorld) compareClaim(seq uint64) error {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: w.gen, Role: lrRole, Project: imProject, Sequence: seq})
	if err != nil {
		return err
	}
	index, err := rolelease.DecodeIndexEntry(key, w.keyRead(key).Entry.Value)
	if err == nil && !index.Disposed {
		err = fmt.Errorf("the copy at %d is not claimed for its disposal", seq)
	}
	return err
}

// decision is how record ended, as the lease's slot or the record says, and whether its sender's notice is
// not stored yet. A decision can owe its position or its dead letter after that, which the model leaves out.
func (w *imWorld) decision(record rolelease.SendRecord) (string, bool, error) {
	lease, err := w.lease()
	if err != nil {
		return "", false, err
	}
	var reason rolelease.NoticeReason
	var nonce string
	owed := false
	if d := record.Decision; d != nil {
		reason, nonce, owed = d.Reason, d.Nonce, d.Owed
	}
	if a := lease.Authority(); a != nil {
		switch slot := a.Projects[imProject].Pending; {
		case slot == nil:
		case slot.Notice != nil && slot.Notice.PublicationID == record.PublicationID:
			reason, nonce, owed = slot.Notice.Reason, slot.Notice.Nonce, true
		case slot.Refusal != nil && slot.Refusal.PublicationID == record.PublicationID:
			reason, nonce, owed = rolelease.NoticeRefused, slot.Refusal.Nonce, true
		}
	}
	if reason == "" && record.State == rolelease.SendSettled {
		return "handled", false, nil
	}
	id := rolelease.NoticeMsgID(record.PublicationID, nonce)
	told := slices.ContainsFunc(w.notes.Stored(), func(c rolelease.MailboxCopy) bool { return c.MsgID == id })
	return lrDecisionKind(reason), owed && !told, nil
}

func (w *imWorld) compareRecords() error {
	s := w.cur()
	var errs []error
	want := map[string]bool{}
	for pub, m := range s.Bucket.Records {
		want[w.hash(pub)] = true
		record, _, err := w.record(pub)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var anchor, seq uint64
		if record.Anchor != nil {
			anchor = record.Anchor.Sequence
		}
		if original := record.OriginalCopy(); original != nil {
			seq = original.Sequence
		}
		what := fmt.Sprintf("record %d: ", pub)
		errs = append(errs, imWant(what+"anchor", anchor, w.note[m.Anchor]), imWant(what+"debt", record.StageDebt && record.Decision == nil, m.Debt))
		if _, held := s.Copies[pub]; held || seq != 0 {
			errs = append(errs, imWant(what+"copy", seq, w.mail[m.Seq]))
		}
		if ahead := s.Bucket.Pending != 0 && m.Staged == s.Bucket.Pending && record.StagedBy == ""; ahead {
			continue
		}
		kind, owed, err := w.decision(record)
		errs = append(errs, err, imWant(what+"stage", record.StagedBy, w.activation(m.Staged)), imWant(what+"decision", kind, m.Decision), imWant(what+"owed notice", owed, m.Owed))
		if g, held := s.Bucket.Groups[pub]; held && g.Staged == m.Staged {
			errs = append(errs, w.compareGroup(what, record, g))
		}
	}
	listing, err := w.leases.List(w.ctx, fmt.Sprintf("adm.%d.*", w.gen))
	if err != nil {
		return err
	}
	for _, entry := range listing.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return err
		}
		if !entry.Deleted && !want[info.IDHash] && !slices.Contains(slices.Collect(maps.Values(w.legacy)), info.IDHash) {
			errs = append(errs, fmt.Errorf("the bucket holds %s, which the model lacks", entry.Key))
		}
	}
	return errors.Join(errs...)
}

func (w *imWorld) compareGroup(what string, record rolelease.SendRecord, m importGroup) error {
	group, err := w.group(record)
	if err != nil {
		return err
	}
	if group == nil {
		return errors.New(what + "no import group names its copy")
	}
	var of, wantOf []uint64
	for _, o := range group.Occurrences {
		of = append(of, o.Sequence)
	}
	for _, seq := range m.Of {
		wantOf = append(wantOf, w.note[seq])
	}
	slices.Sort(of)
	slices.Sort(wantOf)
	return imWant(what+"group", of, wantOf)
}

// comparePlans compares the import that the core planned from its last complete read, until its commit.
func (w *imWorld) comparePlans() error {
	s := w.cur()
	if !s.Job.Planned || s.Bucket.Pending == s.Job.ID || s.Bucket.Completed == s.Generation {
		return nil
	}
	errs := []error{imWant("planned imports", len(w.pass.plans), len(s.Job.Plans))}
	for message, m := range s.Job.Plans {
		p, err := w.planned(m.Publication)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var target uint64
		if p.Target != nil {
			target = p.Target.Sequence
		}
		errs = append(errs, imWant(fmt.Sprintf("plan of message %d: event", message), p.Candidate.Evidence.EventID, imEventID(message)))
		if m.Target != 0 {
			if c, ok := s.Copies[m.Target]; ok {
				errs = append(errs, imWant(fmt.Sprintf("plan of message %d: target", message), target, w.mail[c.Seq]))
			} else if target == 0 {
				errs = append(errs, fmt.Errorf("plan of message %d: target: the code has 0, the model keeps copy %d", message, m.Target))
			}
		} else {
			errs = append(errs, imWant(fmt.Sprintf("plan of message %d: target", message), target, uint64(0)))
		}
	}
	return errors.Join(errs...)
}

func (w *imWorld) compareLanes() error {
	s := w.cur()
	var errs []error
	for seq, f := range s.Frames {
		real, ok := w.note[seq]
		c, err := w.notes.Get(w.ctx, real)
		present := ok && err == nil && w.noteOf[real] == seq && lrHeader(c, imKindHeader) != ""
		errs = append(errs, imWant(fmt.Sprintf("frame %d stored", seq), present, f.Present))
	}
	log, err := w.fenceLog(w.notes, lrRole)
	if err != nil {
		return err
	}
	var code, model []string
	for _, m := range log.Messages {
		code = append(code, fmt.Sprintf("%s %s at %d", m.Kind, m.ActivationID, m.Sequence))
	}
	for _, m := range s.Log {
		model = append(model, fmt.Sprintf("%s %s at %d", m.Kind, w.activation(m.ID), w.note[m.Seq]))
	}
	return errors.Join(append(errs, imWant("fence subject", code, model))...)
}

func (w *imWorld) compareEvents() error {
	count := func(events []importEvent) map[string]int {
		counts := map[string]int{}
		for _, e := range events {
			if e.Kind == "data" || e.Kind == "notice" {
				counts[fmt.Sprintf("%s %s of message %d", e.Path, e.Kind, e.Message)]++
			}
		}
		return counts
	}
	return imWant("what reached holders and senders", count(w.events), count(w.cur().Events))
}
