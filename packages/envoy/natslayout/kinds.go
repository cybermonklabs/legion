package natslayout

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natsgrant"
)

// KindsVariable is the setting that names the kinds of program that have changed over into their
// own accounts, with a space between them, and for a kind that changes over at a moment, that
// moment. Every program that answers a NATS server's sign-ins reads it with ParseKinds, so a sign-in
// stands in the same account whichever of them answered.
const KindsVariable = "BROKER_NATS_OWN_ACCOUNT_KINDS"

const (
	momentMark  = "@"
	untilPrefix = "until:"
	momentForm  = "2006-01-02T15:04:05Z"
)

// Kinds is a stack's setting of the kinds of program that change over from the global account into
// their own. Which of them have changed over is a question of a time (At). The zero value names none.
type Kinds struct{ words []kindWord }

type kindWord struct {
	text, kind string
	moment     time.Time
	until      bool
}

func (w kindWord) changedAt(at time.Time) bool {
	return w.moment.IsZero() || at.Before(w.moment) == w.until
}

// String is the kinds as the setting names them.
func (k Kinds) String() string {
	words := make([]string, len(k.words))
	for i, word := range k.words {
		words[i] = word.text
	}
	return strings.Join(words, " ")
}

// At is what has changed over at a time.
func (k Kinds) At(at time.Time) Changed { return Changed{kinds: k, at: at} }

// Changed are the kinds of program that have changed over at one time. The zero value is none.
type Changed struct {
	kinds Kinds
	at    time.Time
}

// Has reports whether kind has changed over.
func (c Changed) Has(kind string) bool {
	return slices.ContainsFunc(c.kinds.words, func(word kindWord) bool { return word.kind == kind && word.changedAt(c.at) })
}

// Until is the moment at which kind next leaves the account that it stands in now, zero where the
// setting names none that is still to come. A login of the kind that outlasts it keeps its program in
// the account that every other program of the kind has left.
func (c Changed) Until(kind string) time.Time {
	for _, word := range c.kinds.words {
		if word.kind == kind && word.moment.After(c.at) {
			return word.moment
		}
	}
	return time.Time{}
}

var (
	listenerKinds = []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener, natsgrant.KindDispatchListener}
	senderKinds   = append([]string{natsgrant.KindDispatch}, listenerKinds...)
	nativeKinds   = append([]string{KindSession}, senderKinds...)
)

// NativeReady reports whether a session on the native path may sign in at a server with the
// session step: whether the sessions, each kind of listener and Dispatch have changed over, since
// one of them that sits in the global account reaches no store or service of that path. A kind that
// goes back at a moment counts as gone back before it too: a session let in until then would lose
// its mail at the moment.
func (c Changed) NativeReady() bool {
	return !slices.ContainsFunc(nativeKinds, func(kind string) bool {
		return !slices.ContainsFunc(c.kinds.words, func(word kindWord) bool {
			return word.kind == kind && !word.until && word.changedAt(c.at)
		})
	})
}

// NativeEnds is the first word of the setting that takes back, at a moment, a kind that a session
// on the native path needs, and "" where none does. A stack that has such a word offers native to
// nobody.
func (k Kinds) NativeEnds() string {
	for _, word := range k.words {
		if word.until && slices.Contains(nativeKinds, word.kind) {
			return word.text
		}
	}
	return ""
}

func (c Changed) ordered() error {
	for _, sender := range senderKinds {
		if c.Has(sender) && !c.Has(KindSession) {
			return fmt.Errorf("names %s without %s, which has to change over first: it would hear nothing more of what %s sends", sender, KindSession, sender)
		}
	}
	if c.Has(natsgrant.KindTopology) && !c.Has(natsgrant.KindJSRead) {
		return fmt.Errorf("names %s without %s, which has to change over first: a reader in %s reaches no store that %s makes in an account of its own", natsgrant.KindTopology, natsgrant.KindJSRead, SourceGlobal, natsgrant.KindTopology)
	}
	return nil
}

// ParseKinds reads a value of KindsVariable, no words for no kind. Each word is KindSession or a
// natsgrant kind with an account of its own at the session step, named once; any other is refused,
// naming it. A word alone says that the kind has changed over. kind@2027-01-20T12:00:00Z says that it
// changes over at that moment, and kind@until:2027-01-20T12:00:00Z that it goes back then. A login
// ends at a whole second, so a moment is one, in UTC. The sessions take none.
//
// Whoever hears a message that no store keeps changes over before whoever sends it, so a listener
// or Dispatch without the sessions is refused. The readers change over before the provisioning job,
// so topology without jsread is refused: from then on the job makes its new stores in accounts that
// a reader in the global account does not reach. ParseKinds judges both for the time before the first
// moment and from each moment on, never by the clock, so a program that started with a value starts
// with it again.
func ParseKinds(setting string) (Kinds, error) {
	known := changingKinds()
	var k Kinds
	times := []time.Time{{}}
	for text := range strings.FieldsSeq(setting) {
		kind, moment, timed := strings.Cut(text, momentMark)
		word := kindWord{text: text, kind: kind}
		if !slices.Contains(known, kind) {
			return Kinds{}, fmt.Errorf("natslayout: %s names %q, which is no kind with an account of its own; the kinds, with a space between them, are %s", KindsVariable, text, strings.Join(known, " "))
		}
		if slices.ContainsFunc(k.words, func(other kindWord) bool { return other.kind == kind }) {
			return Kinds{}, fmt.Errorf("natslayout: %s names %s twice", KindsVariable, kind)
		}
		if timed {
			if kind == KindSession {
				return Kinds{}, fmt.Errorf("natslayout: %s names %q, and %s takes no moment", KindsVariable, text, KindSession)
			}
			moment, word.until = strings.CutPrefix(moment, untilPrefix)
			var err error
			if word.moment, err = time.Parse(momentForm, moment); err != nil || word.moment.Format(momentForm) != moment {
				return Kinds{}, fmt.Errorf("natslayout: %s names %q, whose moment is not one in UTC and whole seconds, such as %s%s2027-01-20T12:00:00Z or %s%s%s2027-01-20T12:00:00Z", KindsVariable, text, kind, momentMark, kind, momentMark, untilPrefix)
			}
			times = append(times, word.moment)
		}
		k.words = append(k.words, word)
	}
	slices.SortFunc(times, time.Time.Compare)
	for i, at := range times {
		if err := k.At(at).ordered(); err != nil {
			when := ""
			switch {
			case i > 0:
				when = "from " + at.Format(momentForm) + " on, "
			case len(times) > 1:
				when = "before " + times[1].Format(momentForm) + ", "
			}
			return Kinds{}, fmt.Errorf("natslayout: %s%s %w", when, KindsVariable, err)
		}
	}
	return k, nil
}

func changingKinds() []string {
	var kinds []string
	for _, p := range placements(StepContainment, storeAccountsOf(StepContainment)) {
		if p.Kind != KindStatic && p.Account != SystemAccount && !slices.Contains(kinds, p.Kind) {
			kinds = append(kinds, p.Kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}
