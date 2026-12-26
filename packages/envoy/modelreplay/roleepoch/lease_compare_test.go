package roleepoch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type lrDiff []string

func (d *lrDiff) add(format string, args ...any) { *d = append(*d, fmt.Sprintf(format, args...)) }

func (d *lrDiff) want(what string, code, model any) {
	if code != model {
		d.add("%s %v, the model's %v", what, code, model)
	}
}

func (d lrDiff) err(where string) error {
	if len(d) == 0 {
		return nil
	}
	return fmt.Errorf("%s differs: %s", where, strings.Join(d, "; "))
}

func (w *lrWorld) compare() error {
	if err := w.compareLease(w.state().Lease); err != nil {
		return err
	}
	if err := w.compareMailbox(w.state().Mailbox); err != nil {
		return err
	}
	for pub, modeled := range w.state().Bucket.Records {
		record, err := w.findRecord(pub)
		if errors.Is(err, rolelease.ErrNotFound) && w.recovery != nil && !w.recovery.served && w.recovery.copy.Body.From != nil {
			key, _, found, lookupErr := rolelease.FindAdmission(w.ctx, w.leases, *w.recovery.copy.Body.From, lrIDHash(pub))
			if lookupErr != nil {
				return lookupErr
			}
			if found {
				record, _, err = w.admission(key)
			}
		}
		if err != nil {
			return fmt.Errorf("the model's admission of %s is missing: %w", lrPub(pub), err)
		}
		if !record.AnsweredAt.IsZero() != modeled.Answered {
			return fmt.Errorf("the admission of %s has first-answer evidence %t, the model's %t", lrPub(pub), !record.AnsweredAt.IsZero(), modeled.Answered)
		}
	}
	if w.state().Focus != "generation" {
		return nil
	}
	if err := w.compareGeneration(); err != nil {
		return err
	}
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return err
	}
	w.bodies[w.state().World.Object] = read.Body
	return nil
}

func (w *lrWorld) compareLease(m lease) error {
	code, found, err := w.current()
	if err != nil {
		return fmt.Errorf("read %s: %w", w.leaseKey(), err)
	}
	where := "the lease " + w.leaseKey()
	var d lrDiff
	switch {
	case m.State == "absent":
		if found {
			d.add("the code holds a value, the model none")
		}
		return d.err(where)
	case m.State == "activating":
		if !found || code.Activating == nil {
			d.add("the code holds no Activating value, the model's is %+v", m.Activation)
			return d.err(where)
		}
		act := code.Activating
		d.want("activation id", act.ActivationID, lrActivationID(m.Activation.ID))
		d.want("phase", string(act.Phase), m.Activation.Phase)
		d.want("deadline passed", !w.now().Before(time.Time(act.Deadline)), m.Activation.Expired)
		return d.err(where)
	case !found || code.Active == nil:
		d.add("the code holds no Active value")
		return d.err(where)
	}
	a := code.Active
	var holder, process string
	var marked bool
	if h := a.Holder; h != nil {
		holder, process, marked = h.Session, h.ClientInstanceID, h.HandBack != nil
	}
	d.want("holder", holder, lrSession(m.Holder))
	d.want("process", process, lrProcess(m.Process))
	d.want("pair", a.Pair, lrPair(m.Pair))
	d.want("hand-back mark", marked, m.Marked)
	d.want("side", a.Side, lrSide(m.Side))
	d.want("side sequence", a.SideSeq, uint64(m.SideSeq))
	d.want("legacy conservatism", a.LegacyConservative, m.Conservative)
	var captured uint64
	if b := a.PendingBoundary; b != nil && b.Captured != nil {
		captured = b.Captured.Sequence
	}
	if m.Conservative {
		d.want("boundary L", captured, uint64(m.Boundary))
	}
	for _, p := range slices.Sorted(maps.Keys(lrProjects)) {
		w.compareProject(&d, p, m.Projects[p], a.Projects[lrProject(p)])
	}
	for project := range a.Projects {
		if lrModelProject(project) == "" {
			d.add("the code holds project %s, which the model has not", project)
		}
	}
	return d.err(where)
}

func lrAbove(mark, handled uint64) uint64 {
	if mark <= handled {
		return 0
	}
	return mark
}

func (w *lrWorld) compareProject(d *lrDiff, p string, m project, c rolelease.ProjectState) {
	at := "project " + lrProject(p) + "'s "
	d.want(at+"handled position", c.Handled, uint64(m.Handled))
	d.want(at+"floor", c.Floor, uint64(m.Floor))
	d.want(at+"E above the handled position", lrAbove(c.ExposedThrough, c.Handled), lrAbove(uint64(m.Exposed), uint64(m.Handled)))
	d.want(at+"K above the handled position", lrAbove(c.UncertainThrough, c.Handled), lrAbove(uint64(m.Uncertain), uint64(m.Handled)))
	if c != (rolelease.ProjectState{}) && c.StreamID != w.streamID() {
		d.add("%sstream identity %s, the current history's %s", at, c.StreamID, w.streamID())
	}
	switch o := c.Owner; {
	case o == nil && m.Owner.Attempt != "":
		d.add("%sO none, the model's %+v", at, m.Owner)
	case o != nil && (o.AttemptID != m.Owner.Attempt || o.Session != lrSession(m.Owner.Session) || o.Sequence != uint64(m.Owner.Seq)):
		d.add("%sO %s of %s at %d, the model's %+v", at, o.AttemptID, o.Session, o.Sequence, m.Owner)
	}
	w.compareSlot(d, at, m.Slot, c.Pending)
	switch r := c.Retention; {
	case r == nil && m.Range.Through > 0:
		d.add("%sdescriptor none, the model's %+v", at, m.Range)
	case r != nil && m.Range.Through == 0:
		d.add("%sdescriptor (%d, %d], the model's none", at, r.From, r.Through)
	case r != nil:
		d.want(at+"descriptor from", r.From, uint64(m.Range.From))
		d.want(at+"descriptor through", r.Through, uint64(m.Range.Through))
		d.want(at+"descriptor stream", r.StreamID, lrStream(m.Range.Identity.History))
		if !w.ranges.match(m.Range.Identity, r.RangeID) {
			d.add("%sdescriptor range identity %s, which another model identity than %+v names", at, r.RangeID, m.Range.Identity)
		}
	}
}

func (w *lrWorld) compareSlot(d *lrDiff, at string, m slot, c *rolelease.PendingSlot) {
	switch {
	case c == nil && m.Kind == "":
		return
	case c == nil:
		d.add("%spending slot empty, the model's %+v", at, m)
		return
	case m.Kind == "":
		d.add("%spending slot %+v, the model's empty", at, lrSlotText(c))
		return
	}
	var kind, pub, nonce, readState string
	var seq uint64
	if n := c.Notice; n != nil {
		kind, pub, nonce, readState, seq = string(n.Reason), n.PublicationID, n.Nonce, string(n.ReadState), n.Sequence
	} else {
		kind, pub, nonce, seq = "refused", c.Refusal.PublicationID, c.Refusal.Nonce, c.Refusal.Sequence
		d.want(at+"pending refusal reason", c.Refusal.Reason, lrRefusalReason(m.Pub))
		if e := c.Refusal.Evidence; e.Sequence > 0 {
			seq = e.Sequence
		}
	}
	d.want(at+"pending kind", kind, m.Kind)
	d.want(at+"pending publication", pub, lrPub(m.Pub))
	d.want(at+"pending sequence", seq, uint64(m.Seq))
	d.want(at+"pending read state", readState, m.ReadState)
	if !w.nonces.match(m.Nonce, nonce) {
		d.add("%spending nonce %s, which another model nonce than %d names", at, nonce, m.Nonce)
	}
}

func lrSlotText(c *rolelease.PendingSlot) string {
	if c.Notice != nil {
		return fmt.Sprintf("%+v", *c.Notice)
	}
	return fmt.Sprintf("%+v", *c.Refusal)
}

type lrStored struct {
	kind, project string
	pub           int64
}

func (w *lrWorld) compareMailbox(m mailbox) error {
	var d lrDiff
	data := map[int64]lrStored{}
	var markers, wantMarkers []string
	for _, c := range w.mailbox.Stored() {
		project, _ := rolelease.CopyProject(c)
		stored := lrStored{kind: "data", project: lrModelProject(project), pub: w.modelPub(c.PublicationID)}
		if !lrIsMarker(c) {
			data[int64(c.Sequence)] = stored
			continue
		}
		stored.kind, stored.pub = "marker", w.digests[c.Digest]
		for _, h := range c.Headers {
			if h.Name == native.HeaderGapKind && h.Value == native.GapKindLost {
				stored.kind = "loss"
			}
		}
		markers = append(markers, fmt.Sprintf("%+v", stored))
	}
	for _, seq := range slices.Sorted(maps.Keys(m.Entries)) {
		e := m.Entries[seq]
		if e.Kind != "data" {
			if e.Present {
				wantMarkers = append(wantMarkers, fmt.Sprintf("%+v", lrStored{kind: e.Kind, project: e.Project, pub: e.Pub}))
			}
			continue
		}
		got, ok := data[seq]
		switch {
		case e.Present && !ok:
			d.add("the code stores no data copy at %d, the model publication %d", seq, e.Pub)
		case !e.Present && ok:
			d.add("the code stores %+v at %d, which the model deleted", got, seq)
		case ok && got != (lrStored{kind: e.Kind, project: e.Project, pub: e.Pub}):
			d.add("the code stores %+v at %d, the model %s publication %d", got, seq, e.Project, e.Pub)
		}
		delete(data, seq)
	}
	for _, seq := range slices.Sorted(maps.Keys(data)) {
		d.add("the code stores %+v at %d, the model no data copy", data[seq], seq)
	}
	slices.Sort(markers)
	slices.Sort(wantMarkers)
	if !slices.Equal(markers, wantMarkers) {
		d.add("the code stores the markers %v, the model %v", markers, wantMarkers)
	}
	w.compareNotices(&d, m.Notices)
	var deadLetters []int64
	for _, c := range w.notes.Stored() {
		if strings.HasPrefix(c.Subject, native.RoleDeadLetterPrefix) {
			pub := w.modelPub(c.PublicationID)
			deadLetters = append(deadLetters, pub)
			stored, err := native.DecodeDeadLetter(c.Body)
			if err != nil {
				d.add("the dead-letter record of publication %d cannot decode: %v", pub, err)
				continue
			}
			reason := native.DeadLetterReason{Kind: lrRefusalReason(pub)}
			if reason.Kind == native.AgentInputRefused {
				reason.Case = native.AgentInputRefusalRoleMailbox
			}
			d.want(fmt.Sprintf("publication %d's dead-letter reason", pub), stored.Reason, reason)
		}
	}
	slices.Sort(deadLetters)
	want := slices.Sorted(slices.Values(m.DeadLetters))
	if !slices.Equal(deadLetters, want) {
		d.add("dead-letter records of publications %v, the model's %v", deadLetters, want)
	}
	return d.err("the mailbox")
}

func (w *lrWorld) compareNotices(d *lrDiff, m []notice) {
	type codeNotice struct{ pub, nonce, reason, readState string }
	var code []codeNotice
	for _, c := range w.notes.Stored() {
		rest, ok := strings.CutPrefix(c.MsgID, "role-expired:")
		if !ok {
			continue
		}
		pub, nonce, _ := strings.Cut(rest, ":")
		var body map[string]string
		if err := json.Unmarshal(c.Body, &body); err != nil {
			d.add("the notice %s has the body %q", c.MsgID, c.Body)
			continue
		}
		code = append(code, codeNotice{pub: pub, nonce: nonce, reason: body["reason"], readState: body["read_state"]})
	}
	if len(code) != len(m) {
		d.add("%d sender notices %+v, the model's %d %+v", len(code), code, len(m), m)
		return
	}
	for _, n := range m {
		reason := n.Reason
		if reason == "refused" {
			reason = "recipient_refused"
		}
		found := slices.ContainsFunc(code, func(c codeNotice) bool {
			return c.pub == lrPub(n.Pub) && c.reason == reason && c.readState == n.ReadState && w.nonces.match(n.Nonce, c.nonce)
		})
		if !found {
			d.add("no sender notice matches the model's %+v among %+v", n, code)
		}
	}
}
