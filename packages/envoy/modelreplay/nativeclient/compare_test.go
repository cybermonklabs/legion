package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// expected is the model's Client record of one context in the machine's terms, with the
// tolerances where the two differ in shape. Every field of the record but offAt is compared.
type expected struct {
	held, subscribed, leaving bool
	stream                    string
	mseq, rseq, srcSeq        uint64
	pair                      native.ContextRetirementPair
	accountedAt               time.Time
	// voidAllowed: the machine's watermark may be void where the model keeps accAt.
	voidAllowed bool
	// compareRead: reading, gapFlag and live are compared; a stopped context's are not.
	compareRead bool
	reading     bool
	gapDue      bool
	// gapDueUnheard: the machine may not see the gap the model's clock gives; gapDueVoid: the
	// machine may see one the model does not.
	gapDueUnheard, gapDueVoid bool
	live                      []uint64
	// activated, when compareActivated, is the model's activated.
	compareActivated, activated bool
}

// expect maps the model's client of context c after the step to what the machine's View must
// show. The shapes differ in these places, and only these:
//
//   - st: "idle" is a context no machine holds (N before the scope change); "up" and "waiting" a
//     subscribed context, since a stalled host takes no frame and the replay holds its frames on
//     the wire (arrive), so the machine never meets a host answer of wait; "off" a context whose
//     connection is lost; "stopped" the old context of the scope change, which the machine still
//     holds while its retirement is in flight. A stopped context takes no new item and sends no
//     read (effect refuses a stopped context's read, tail request, copy and gap), so its read flag
//     and its buffer are inert: reading, gapFlag and live are compared for the other states only.
//   - offAt is the epoch the session went away, which only the model's absence retirement reads;
//     the machine holds no such value, so it is not compared.
//   - sid, mseq, rseq, srcSeq: the model's client restarts its view under a new mailbox_stream_id
//     at the next step of its read; the machine restarts at the tail answer that names the new
//     identity, which can come first. While the model's client holds an old sid and the machine
//     already holds the model's mailbox stream, the machine must show the restarted view: the new
//     stream, mailbox_seq, read_seq and source_seq 0.
//   - reg: the model's record position of the registration in force, whose pair is the one its
//     marker names (pairOf); position 0, a registration the profile starts with, has the pair of a
//     record that predates the model's stream.
//   - accAt: an epoch of the model's retention clock is epochTime of the catch-up service's clock,
//     and the model's -1 (none) the machine's void watermark. When the machine restarts its view
//     under a new identity it voids its watermark, whose sequence named the old stream, where the
//     model keeps accAt: from then until the machine's next completed read its watermark may be
//     void.
//   - gapFlag: the model's flag counts while its client reads, as the machine's GapDue does. The
//     machine applies the retention rule to the newest service time an answer gave it, the model
//     to its clock: until an answer names the epoch the model's clock is in, the machine may not
//     see a gap the model's flag holds, and its read's answer names it (the read's tail checks
//     that every retention gap the model gave was shown). A void watermark makes a gap due: while
//     the machine's watermark is void after a restarted view, it may see a gap the model's flag
//     does not.
//   - live: the model's buffered frames are the frames on the wire, then those the machine
//     discarded when a read's frame passed its buffer bound (the machine's bound counts a read's
//     frames beside the live ones, the model's window the live ones alone), then the republished
//     frames of the current stream the machine buffers, less those the model's full window
//     discarded where the machine's buffer had room. During a read neither side handles a live
//     frame, and at the read's tail both drop them all, so those two lists differ only inside a
//     read. A restore discards the frames of the old stream, which the machine drops once a tail
//     answer names the new identity.
//   - activated, the model's activated, is compared while both the model's client and the machine
//     hold the model's mailbox stream; before, the model's reads the stream the machine has not
//     learned yet.
func (r *replay) expect(c string) expected {
	k, post := r.post.clients[c], r.post
	v, _ := r.view(c)
	e := expected{
		held: k.st != "idle", subscribed: k.st != "off", leaving: k.st == "stopped",
		stream: streamName(k.sid), mseq: uint64(k.mseq), rseq: uint64(k.rseq), pair: pairOf(k.reg), srcSeq: uint64(k.srcSeq),
		accountedAt: epochTime(k.accAt), voidAllowed: r.voided[c],
		compareRead: k.st != "stopped", reading: k.reading, gapDue: k.reading && k.gapFlag,
	}
	if k.sid != post.sid && v.MailboxStreamID == streamName(post.sid) {
		e.stream, e.mseq, e.rseq, e.srcSeq = streamName(post.sid), 0, 0, 0
	}
	e.gapDueUnheard = e.gapDue && r.heard[c] < post.now
	e.gapDueVoid = !e.gapDue && k.reading && r.voided[c] && v.AccountedAt.IsZero()
	for _, f := range r.wire[c] {
		e.live = append(e.live, uint64(f.seq))
	}
	for _, seq := range r.dropped[c] {
		e.live = append(e.live, uint64(seq))
	}
	e.live = append(e.live, r.machineLive(c)...)
	if (k.st == "up" || k.st == "waiting") && k.sid == post.sid && v.MailboxStreamID == streamName(post.sid) {
		e.compareActivated, e.activated = true, post.activated(c)
	}
	return e
}

// compare checks every context's view against the model's client, and the machine's outcomes
// against the model's fate.
func (r *replay) compare() error {
	for _, c := range contexts {
		if err := r.compareContext(c); err != nil {
			return fmt.Errorf("context %s: %w", c, err)
		}
	}
	return r.compareFate()
}

func (r *replay) compareContext(c string) error {
	k := r.post.clients[c]
	e := r.expect(c)
	v, held := r.view(c)
	if held != e.held {
		return fmt.Errorf("the machine holds it: %t, the model's client is %s", held, k.st)
	}
	if !held {
		return nil
	}
	if v.Subscribed != e.subscribed {
		return fmt.Errorf("subscribed: machine %t, the model's client is %s", v.Subscribed, k.st)
	}
	if r.leaving[c] != e.leaving {
		return fmt.Errorf("the replay stopped it: %t, the model's client is %s", r.leaving[c], k.st)
	}
	if v.HostWaiting {
		return fmt.Errorf("the machine's host waits, and the replay's host never answers wait")
	}
	for _, f := range []struct {
		name           string
		machine, model any
	}{
		{"mailbox_stream_id (sid)", v.MailboxStreamID, e.stream},
		{"mailbox_seq (mseq)", v.MailboxSeq, e.mseq},
		{"read_seq (rseq)", v.ReadSeq, e.rseq},
		{"registration pair (reg)", native.ContextRetirementPair{Seq: v.RegistrationSeq, Stream: v.RegistrationStream}, e.pair},
		{"source_seq (srcSeq)", v.SourceSeq, e.srcSeq},
	} {
		if f.machine != f.model {
			return fmt.Errorf("%s: machine %v, model %v", f.name, f.machine, f.model)
		}
	}
	if !v.AccountedAt.Equal(e.accountedAt) && !(e.voidAllowed && v.AccountedAt.IsZero()) {
		return fmt.Errorf("accounted_at (accAt): machine %s, model epoch %d (%s)", stamp(v.AccountedAt), k.accAt, stamp(e.accountedAt))
	}
	if e.compareRead {
		if v.Reading != e.reading {
			return fmt.Errorf("reading: machine %t, model %t", v.Reading, e.reading)
		}
		if v.GapDue != e.gapDue && !(e.gapDueUnheard && !v.GapDue) && !(e.gapDueVoid && v.GapDue) {
			return fmt.Errorf("gap due (gapFlag): machine %t, model %t (clock epoch %d, the machine heard epoch %d)", v.GapDue, e.gapDue, r.post.now, r.heard[c])
		}
		if !slices.Equal(toUint(k.live), e.live) {
			return fmt.Errorf("live: machine buffers %v with %v on the wire, model %v", v.Live, wireSeqs(r.wire[c]), k.live)
		}
	} else if len(r.wire[c]) > 0 || len(k.live) > 0 {
		return fmt.Errorf("live: %v on the wire, model %v, for a stopped context", wireSeqs(r.wire[c]), k.live)
	}
	if e.compareActivated && v.Activated != e.activated {
		return fmt.Errorf("activated: machine %t, model %t (activation point %d)", v.Activated, e.activated, r.post.actPoint(c))
	}
	return nil
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "void"
	}
	return t.Format(time.RFC3339)
}

func toUint(in []int) []uint64 {
	out := make([]uint64, 0, len(in))
	for _, i := range in {
		out = append(out, uint64(i))
	}
	return out
}

func wireSeqs(w []wireFrame) []int {
	out := make([]int, 0, len(w))
	for _, f := range w {
		out = append(out, f.seq)
	}
	return out
}

// compareFate checks that the machine's deliveries and gaps give the model's fate: the model's
// retention gaps of a read the machine has not shown yet are pending until it does.
func (r *replay) compareFate() error {
	want := maps.Clone(r.fate)
	for _, keys := range r.pending {
		for _, k := range keys {
			if _, ok := want[k]; !ok {
				want[k] = "retention"
			}
		}
	}
	if maps.Equal(want, r.post.fate) {
		return nil
	}
	var diff []string
	for _, k := range sortedKeys(want, r.post.fate) {
		if want[k] != r.post.fate[k] {
			diff = append(diff, fmt.Sprintf("(%s, %d): machine %q, model %q", k.session, k.src, want[k], r.post.fate[k]))
		}
	}
	return fmt.Errorf("fate: %s", strings.Join(diff, "; "))
}

func sortedKeys(a, b map[fateKey]string) []fateKey {
	var keys []fateKey
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(x, y fateKey) int {
		if x.session != y.session {
			return strings.Compare(x.session, y.session)
		}
		return x.src - y.src
	})
	return keys
}
