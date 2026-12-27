package roleepoch_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolenotice"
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

var lrTimeType = reflect.TypeFor[time.Time]()

func (d *lrDiff) wantAll(at string, code, model reflect.Value) {
	if code.Type().ConvertibleTo(lrTimeType) {
		c, m := code.Convert(lrTimeType).Interface().(time.Time), model.Convert(lrTimeType).Interface().(time.Time)
		if !c.Equal(m) {
			d.add("%s %s, the model's %s", at, c, m)
		}
		return
	}
	switch code.Kind() {
	case reflect.Pointer:
		if code.IsNil() || model.IsNil() {
			if code.IsNil() != model.IsNil() {
				d.add("%s %s, the model's %s", at, lrText(code), lrText(model))
			}
			return
		}
		d.wantAll(at, code.Elem(), model.Elem())
	case reflect.Struct:
		for i := range code.NumField() {
			d.wantAll(at+" "+code.Type().Field(i).Name, code.Field(i), model.Field(i))
		}
	case reflect.Map:
		keys := map[string]bool{}
		for _, key := range append(code.MapKeys(), model.MapKeys()...) {
			keys[key.String()] = true
		}
		for _, name := range slices.Sorted(maps.Keys(keys)) {
			c, m := code.MapIndex(reflect.ValueOf(name)), model.MapIndex(reflect.ValueOf(name))
			if !c.IsValid() || !m.IsValid() {
				d.add("%s %s %s, the model's %s", at, name, lrText(c), lrText(m))
				continue
			}
			d.wantAll(at+" "+name, c, m)
		}
	default:
		if !reflect.DeepEqual(code.Interface(), model.Interface()) {
			d.add("%s %v, the model's %v", at, code.Interface(), model.Interface())
		}
	}
}

func lrText(v reflect.Value) string {
	if !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		return "none"
	}
	data, err := json.Marshal(v.Interface())
	if err != nil {
		return fmt.Sprintf("%+v (%v)", v.Interface(), err)
	}
	return string(data)
}

func (w *lrWorld) compare() error {
	if pub := lrReplaced(w.states, w.k); pub != 0 {
		delete(w.facts.answered, pub)
		delete(w.facts.created, pub)
	}
	w.facts.follow(w.state().Bucket.Records, w.now(), func(pub int64, r record) time.Time { return w.times.answeredAt(w.k, r.Original, pub) })
	for _, compare := range []func() error{w.compareLease, w.compareMailbox, w.compareRecords, w.compareIndex, w.compareScan, w.compareForward, w.compareComplete} {
		if err := compare(); err != nil {
			return err
		}
	}
	if w.recovered || w.states[0].Lease.State != "active" {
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

// compareComplete compares each complete key with the source of the move that wrote it and the stream
// identities of that time. The model knows only whether a generation is complete.
func (w *lrWorld) compareComplete() error {
	listing, err := w.leases.List(w.ctx, "complete.>")
	if err != nil {
		return err
	}
	code := map[string]rolelease.Complete{}
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		if code[e.Key], err = rolelease.DecodeComplete(e.Key, e.Value); err != nil {
			return err
		}
	}
	var d lrDiff
	d.wantAll("the key", reflect.ValueOf(code), reflect.ValueOf(w.facts.complete))
	return d.err("the complete keys")
}

// compareGuard compares what the lease key holds for a role to which the model gives no lease while the
// recovery runs: the recovery's own guard, decided unleased. Its activation id is random, so it is left out.
func (w *lrWorld) compareGuard(code rolelease.Lease) error {
	want := rolelease.Lease{Generation: w.gen, Role: lrRole, Activating: w.recovery.guard}
	if code.Activating != nil && want.Activating != nil {
		guard := *want.Activating
		guard.ActivationID = code.Activating.ActivationID
		want.Activating = &guard
	}
	var d lrDiff
	d.wantAll("the", reflect.ValueOf(code), reflect.ValueOf(want))
	return d.err("the guard " + w.leaseKey())
}

func (w *lrWorld) compareLease() error {
	m := w.state().Lease
	code, found, err := w.current()
	if err != nil {
		return fmt.Errorf("read %s: %w", w.leaseKey(), err)
	}
	var d lrDiff
	where := "the lease " + w.leaseKey()
	if m.State == "absent" && found && w.recovery != nil && !w.recovery.served {
		return w.compareGuard(code)
	}
	if !found || m.State == "absent" {
		d.want("a stored value", found, m.State != "absent")
		return d.err(where)
	}
	if code.Active != nil {
		for p, pr := range m.Projects {
			if slot := code.Active.Projects[lrProject(p)].Pending; slot != nil && pr.Slot.Kind != "" {
				w.nonces.match(pr.Slot.Nonce, lrSlotNonce(*slot))
			}
		}
	}
	want, err := w.codeLease(w.gen, m)
	if err != nil {
		return err
	}
	if code.Active != nil && want.Active != nil {
		for p, pr := range m.Projects {
			if _, held := code.Active.Projects[lrProject(p)]; held && pr == (project{}) {
				want.Active.Projects[lrProject(p)] = rolelease.ProjectState{StreamID: w.streamID()}
			}
		}
	}
	d.wantAll("the", reflect.ValueOf(code), reflect.ValueOf(want))
	if act := code.Activating; act != nil {
		d.want("deadline passed", !w.now().Before(time.Time(act.Deadline)), m.Activation.Expired)
	}
	return d.err(where)
}

type lrLeaseWrite struct {
	key      string
	revision uint64
}

func (w *lrWorld) leaseWrite() lrLeaseWrite {
	entry, ok := w.leases.Peek(w.leaseKey())
	if !ok || entry.Deleted {
		return lrLeaseWrite{key: w.leaseKey()}
	}
	if l, err := rolelease.DecodeLease(entry.Key, entry.Value); err == nil && l.Activating != nil &&
		(l.Activating.Phase == rolelease.PhaseGuard || l.Activating.Phase == rolelease.PhaseUnleased) {
		return lrLeaseWrite{key: w.leaseKey()}
	}
	return lrLeaseWrite{key: w.leaseKey(), revision: entry.Revision}
}

// compareLeaseWrite compares whether the step wrote the lease key. A generation move ends at another
// key, whose first revision is no rise of the old one, and a bucket that is lost or restored changes
// under the service.
func (w *lrWorld) compareLeaseWrite(before lrLeaseWrite) error {
	after := w.leaseWrite()
	if after.key != before.key || w.replaced == w.k {
		return nil
	}
	var d lrDiff
	d.want("a write of the key", after.revision != before.revision, w.state().Lease.Rev != w.before().Lease.Rev)
	return d.err("the lease " + after.key)
}

func lrSlotNonce(slot rolelease.PendingSlot) string {
	if slot.Notice != nil {
		return slot.Notice.Nonce
	}
	return slot.Refusal.Nonce
}

func (w *lrWorld) copyAt(p position) rolelease.StoredCopy {
	at := lrPlace{lrStream(p.History), uint64(p.Seq)}
	return rolelease.StoredCopy{StreamID: at.stream, Sequence: at.seq, StoredAt: w.placed[at]}
}

// codeRecord is the record that the code must hold for the model's record m. The model sends no keep-again
// message, so no record may be bound.
func (w *lrWorld) codeRecord(pub int64, m record, code rolelease.SendRecord) (rolelease.SendRecord, error) {
	caller, original, at := lrCaller(), w.copyAt(m.Original), w.copyAt(position{Seq: m.Seq, History: m.History})
	want := rolelease.SendRecord{
		State: rolelease.SendStored, PublicationID: lrPub(pub), OriginSubject: lrOrigin, StatedSender: lrSender,
		SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect, Caller: &caller, Role: lrRole, Project: lrProject(m.Project),
		Path: rolelease.PathCanonical, Message: lrEnvelope, Copy: &at, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
		AnsweredAt: w.facts.answered[pub], CreatedAt: original.StoredAt, ReadUnknown: m.Uncertain, Rebuilt: m.Rebuilt,
	}
	if at, known := w.facts.created[pub]; known {
		want.CreatedAt = at
	}
	if mail, staged := w.state().Replicas.Marks.Mail[pub]; staged {
		admitted := false
		for k, state := range w.states[:w.k+1] {
			if e := state.Replicas.Marks.Last; e.Kind == "markAdmit" && e.Pub == pub {
				want.CreatedAt, admitted = w.times.at[k], true
				break
			}
		}
		if !admitted {
			return want, fmt.Errorf("the model's message %d has no admission step", pub)
		}
		switch mail.Stage {
		case "admitted", "copied", "indexed":
			want.State, want.Copy = rolelease.SendAccepting, nil
			return want, nil
		case "stored":
		default:
			return want, fmt.Errorf("the model's message %d has unknown stage %q", pub, mail.Stage)
		}
	}
	if m.State == "accepting" {
		want.State, want.Copy = rolelease.SendAccepting, nil
		return want, nil
	}
	source, err := want.NoticeInputs()
	if err != nil {
		return want, err
	}
	want.Message, want.Source = "", &source
	if m.Original != (position{}) && m.Original != (position{Seq: m.Seq, History: m.History}) && !m.Bound {
		want.Original = &original
	}
	want.MarkerOnly = m.Bound && m.State != "lost"
	if m.Ended {
		want.State = rolelease.SendSettled
	}
	slot := w.state().Lease.Projects[m.Project].Slot
	pending := slot.Kind != "" && slot.Pub == pub
	switch m.State {
	case "open", "handled", "cancelled":
		return want, nil
	case "lost":
		want.State, want.Copy = rolelease.SendEnded, nil
		if !m.Bound && m.Original != (position{}) {
			want.Original = &original
		}
		want.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
	}
	if pending && !m.Owed {
		return want, nil
	}
	want.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeReason(m.State), Owed: m.Owed}
	for _, live := range liveDecisions(w.state().modelState) {
		if live.Pub != pub {
			continue
		}
		if code.Decision != nil {
			w.nonces.match(live.Nonce, code.Decision.Nonce)
		}
		want.Decision.Nonce, want.Decision.ReadState = w.fixtureNonce(live.Nonce), rolelease.ReadState(live.ReadState)
		if m.State == "refused" {
			want.Decision.Reason = rolelease.NoticeRefused
			want.Decision.Refusal = &rolelease.RefusalFacts{Reason: lrRefusalReason(pub), Holder: lrSession(live.By.Holder), Pair: lrPair(live.By.Pair)}
		}
	}
	if m.State == "lost" {
		want.Decision.Origin = rolelease.LossOrigin(m.Origin)
		if m.Seq > 0 {
			want.Decision.Evidence = &at
		}
	}
	return want, nil
}

func (w *lrWorld) compareRecords() error {
	records := w.state().Bucket.Records
	for _, pub := range slices.Sorted(maps.Keys(records)) {
		code, err := w.findRecord(pub)
		if err != nil {
			return fmt.Errorf("the model's admission of %s is missing: %w", lrPub(pub), err)
		}
		want, err := w.codeRecord(pub, records[pub], code)
		if err != nil {
			return err
		}
		var d lrDiff
		d.wantAll("the", reflect.ValueOf(code), reflect.ValueOf(want))
		if err := d.err("the admission of " + lrPub(pub)); err != nil {
			return err
		}
	}
	listing, err := w.admissions()
	if err != nil {
		return err
	}
	for _, e := range listing.Entries {
		if e.Deleted {
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
		switch {
		case err != nil:
			return err
		case record.Control != nil:
			return fmt.Errorf("the code holds a CONTROL record at %s, %+v, which the model has not", e.Key, *record.Control)
		}
		pub := w.modelPub(record.Send.PublicationID)
		_, held := records[pub]
		_, forwarded := w.state().Forward.Sends[pub]
		if !held && !forwarded || e.Key != lrAdmissionKey(w.gen, pub) {
			return fmt.Errorf("the code holds an admission of %s at %s, %+v, which the model has not", record.Send.PublicationID, e.Key, *record.Send)
		}
	}
	return nil
}

func (w *lrWorld) compareIndex() error {
	var d lrDiff
	if w.state().Replicas.Recovering {
		return nil
	}
	for _, seq := range slices.Sorted(maps.Keys(w.state().Mailbox.Entries)) {
		e := w.state().Mailbox.Entries[seq]
		if r := w.state().Bucket.Records[e.Pub]; e.Kind != "data" || !e.Present || r.State != "open" && r.State != "accepting" {
			continue
		}
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: w.gen, Role: lrRole, Project: lrProject(e.Project), Sequence: uint64(seq)})
		if err != nil {
			return err
		}
		index, found := w.leases.Peek(key)
		d.want(fmt.Sprintf("the index key of the copy at %d", seq), found && !index.Deleted, e.Indexed)
	}
	return d.err("the index")
}

func (w *lrWorld) compareScan() error {
	m := w.state().Replicas.Scan
	var d lrDiff
	d.want("a kept continuation", w.scan != nil, m.Target > 0)
	if w.scan != nil && m.Target > 0 {
		d.want("project", w.scan.Project, lrProject(m.Project))
		d.want("target", w.scan.Target, uint64(m.Target))
		d.want("next sequence", w.scan.Next, uint64(m.Position)+1)
	}
	return d.err("the prefix continuation")
}

type lrStored struct {
	kind, project, stream, ttl string
	seq, pub                   int64
}

func lrHeader(c rolelease.MailboxCopy, name string) string {
	for _, h := range c.Headers {
		if h.Name == name {
			return h.Value
		}
	}
	return ""
}

func (w *lrWorld) compareMailbox() error {
	m := w.state().Mailbox
	var d lrDiff
	var stored, want []lrStored
	for _, c := range w.mailbox.Stored() {
		project, _ := rolelease.CopyProject(c)
		s := lrStored{
			kind: "data", project: lrModelProject(project), stream: lrHeader(c, native.HeaderMailboxStreamID), ttl: lrHeader(c, native.HeaderNatsTTL),
			seq: int64(c.Sequence), pub: w.modelPub(c.PublicationID),
		}
		if lrIsMarker(c) {
			s.kind, s.pub = "marker", w.digests[c.Digest]
			if slices.Contains(c.Headers, native.HeaderField{Name: native.HeaderGapKind, Value: native.GapKindLost}) {
				s.kind = map[bool]string{true: "bound", false: "loss"}[strings.HasSuffix(c.MsgID, ":expired")]
			}
		}
		stored = append(stored, s)
	}
	for _, seq := range slices.Sorted(maps.Keys(m.Entries)) {
		if e := m.Entries[seq]; e.Present {
			want = append(want, lrStored{kind: e.Kind, project: e.Project, stream: lrStream(e.History), ttl: e.TTL, seq: seq, pub: e.Pub})
		}
	}
	if !slices.Equal(stored, want) {
		d.add("the code stores %+v, the model %+v", stored, want)
	}
	w.compareNotices(&d, m.Notices)
	w.compareDeadLetters(&d, m.DeadLetters)
	return d.err("the mailbox")
}

func lrLetterText(pub int64, letter native.DeadLetter) string {
	holder := "nobody"
	if h := letter.DeadLetterHolder; h != nil {
		holder = fmt.Sprintf("%+v", *h)
	}
	letter.DeadLetterHolder = nil
	return fmt.Sprintf("publication %d: %+v refused by %s", pub, letter, holder)
}

func (w *lrWorld) pubProject(pub int64) string {
	for _, s := range w.states[:w.k+1] {
		if r, held := s.Bucket.Records[pub]; held {
			return lrProject(r.Project)
		}
	}
	return ""
}

func (w *lrWorld) compareDeadLetters(d *lrDiff, m []deadLetter) {
	var stored, want []string
	for _, c := range w.notes.Stored() {
		if !strings.HasPrefix(c.Subject, native.RoleDeadLetterPrefix) {
			continue
		}
		pub := w.modelPub(c.PublicationID)
		letter, err := native.DecodeDeadLetter(c.Body)
		if err != nil {
			d.add("the dead-letter record of publication %d cannot decode: %v", pub, err)
			continue
		}
		stored = append(stored, lrLetterText(pub, letter))
	}
	for _, x := range m {
		reason := native.DeadLetterReason{Kind: lrRefusalReason(x.Pub)}
		if reason.Kind == native.AgentInputRefused {
			reason.Case = native.AgentInputRefusalRoleMailbox
		}
		project := w.pubProject(x.Pub)
		want = append(want, lrLetterText(x.Pub, native.DeadLetter{
			Form: native.DeadLetterFormRole, Identity: native.DeadLetterCopyIdentity{MailboxSubject: lrSubject(project), MailboxSeq: uint64(x.Seq)},
			Recipient:        native.DeadLetterRecipient{Project: project, Role: lrRoleName},
			DeadLetterHolder: &native.DeadLetterHolder{Holder: lrSession(x.By.Holder), HolderGeneration: uint64(x.By.Pair.Generation), HolderEpoch: uint64(x.By.Pair.Count)},
			MailboxStreamID:  lrStream(x.History), Reason: reason, SenderRouting: native.DeadLetterSenderRouting{SessionID: lrSender, Subject: lrNoticeTopic},
		}))
	}
	slices.Sort(stored)
	slices.Sort(want)
	if !slices.Equal(stored, want) {
		d.add("dead-letter records %v, the model's %v", stored, want)
	}
}

func lrStated(p *rolelease.StreamPosition) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprintf("%s:%d", p.StreamID, p.Sequence)
}

func (w *lrWorld) statedCopy(n notice) *rolelease.StreamPosition {
	if n.Original == (position{}) {
		return nil
	}
	return &rolelease.StreamPosition{StreamID: lrStream(n.Original.History), Sequence: uint64(n.Original.Seq)}
}

func (w *lrWorld) compareNotices(d *lrDiff, m []notice) {
	type codeNotice struct{ pub, nonce, reason, readState, original string }
	var code []codeNotice
	for _, c := range w.notes.Stored() {
		rest, ok := strings.CutPrefix(c.MsgID, "role-expired:")
		if !ok {
			continue
		}
		pub, nonce, _ := strings.Cut(rest, ":")
		if w.state().Replicas.Marks.Corpus != "" {
			letter, err := rolenotice.DecodeSenderNotice(c.Subject, c.Body)
			if err != nil {
				d.add("the notice %s cannot decode: %v", c.MsgID, err)
				continue
			}
			reason, err := rolenotice.SenderNoticeReason(c.Subject, c.Body)
			if err != nil {
				d.add("the notice %s states no decision: %v", c.MsgID, err)
				continue
			}
			state := string(rolelease.ReadUnread)
			if letter.ReadState != nil {
				state = *letter.ReadState
			}
			var original *rolelease.StreamPosition
			if letter.OriginalCopy.StreamID != "" {
				original = &rolelease.StreamPosition{StreamID: letter.OriginalCopy.StreamID, Sequence: uint64(letter.OriginalCopy.Sequence)}
			}
			if lrHeader(c, native.HeaderPublicationDigest) != lrDigest(w.modelPub(pub)) {
				d.add("the notice %s carries another publication digest", c.MsgID)
			}
			code = append(code, codeNotice{pub: pub, nonce: nonce, reason: string(reason), readState: state, original: lrStated(original)})
			continue
		}
		var body lrNoticeBody
		if err := json.Unmarshal(c.Body, &body); err != nil {
			d.add("the notice %s has the body %q", c.MsgID, c.Body)
			continue
		}
		code = append(code, codeNotice{pub: pub, nonce: nonce, reason: body.Reason, readState: body.ReadState, original: lrStated(body.Original)})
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
			return c.pub == lrPub(n.Pub) && c.reason == reason && c.readState == n.ReadState && c.original == lrStated(w.statedCopy(n)) && w.nonces.match(n.Nonce, c.nonce)
		})
		if !found {
			d.add("no sender notice matches the model's %+v among %+v", n, code)
		}
	}
}

func TestTheComparisonReadsEveryPersistedField(t *testing.T) {
	for name, value := range map[string]reflect.Value{
		"lease":        lrFilled(reflect.TypeFor[rolelease.Lease]()),
		"record":       lrFilled(reflect.TypeFor[rolelease.SendRecord]()),
		"complete key": lrFilled(reflect.TypeFor[rolelease.Complete]()),
	} {
		t.Run(name, func(t *testing.T) {
			same := lrFilled(value.Type())
			var d lrDiff
			d.wantAll("the", value, same)
			if len(d) > 0 {
				t.Fatalf("two equal values differ: %v", d)
			}
			lrEachField(value, "the", func() {}, func(at string, field reflect.Value, commit func()) {
				kept := reflect.New(field.Type()).Elem()
				kept.Set(field)
				field.SetZero()
				commit()
				var d lrDiff
				d.wantAll("the", value, same)
				if len(d) != 1 || !strings.HasPrefix(d[0], at+" ") {
					t.Errorf("with %s changed, the comparison finds %v", at, d)
				}
				field.Set(kept)
				commit()
			})
		})
	}
}

func lrFilled(of reflect.Type) reflect.Value {
	v := reflect.New(of).Elem()
	switch {
	case of.ConvertibleTo(lrTimeType):
		v.Set(reflect.ValueOf(lrBase).Convert(of))
	case of.Kind() == reflect.Pointer:
		v.Set(reflect.New(of.Elem()))
		v.Elem().Set(lrFilled(of.Elem()))
	case of.Kind() == reflect.Struct:
		for i := range of.NumField() {
			v.Field(i).Set(lrFilled(of.Field(i).Type))
		}
	case of.Kind() == reflect.Map:
		v.Set(reflect.MakeMap(of))
		v.SetMapIndex(reflect.ValueOf("key"), lrFilled(of.Elem()))
	case of.Kind() == reflect.String:
		v.SetString("filled")
	case of.Kind() == reflect.Bool:
		v.SetBool(true)
	case v.CanUint():
		v.SetUint(1)
	default:
		panic(fmt.Sprintf("a persisted field has the type %s, which the filler does not know", of))
	}
	return v
}

func lrEachField(v reflect.Value, at string, commit func(), visit func(string, reflect.Value, func())) {
	switch {
	case v.Type().ConvertibleTo(lrTimeType):
		visit(at, v, commit)
	case v.Kind() == reflect.Pointer:
		visit(at, v, commit)
		lrEachField(v.Elem(), at, commit, visit)
	case v.Kind() == reflect.Struct:
		for i := range v.NumField() {
			lrEachField(v.Field(i), at+" "+v.Type().Field(i).Name, commit, visit)
		}
	case v.Kind() == reflect.Map:
		for _, key := range v.MapKeys() {
			item := reflect.New(v.Type().Elem()).Elem()
			item.Set(v.MapIndex(key))
			lrEachField(item, at+" "+key.String(), func() { v.SetMapIndex(key, item); commit() }, visit)
		}
	default:
		visit(at, v, commit)
	}
}
