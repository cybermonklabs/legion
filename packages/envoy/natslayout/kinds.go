package natslayout

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/natsgrant"
)

// KindsVariable is the setting that names the kinds of program that have changed over into their
// own accounts, separated by commas. Every program that answers a NATS server's sign-ins reads it
// with ParseKinds, so a sign-in stands in the same account whichever of them answered.
const KindsVariable = "BROKER_NATS_CHANGED_KINDS"

// Kinds are the kinds of program that have changed over from the global account into their own, as
// a stack's setting names them. The zero value names none.
type Kinds struct{ names []string }

// String is the kinds as the setting names them.
func (k Kinds) String() string { return strings.Join(k.names, ",") }

// Has reports whether kind has changed over.
func (k Kinds) Has(kind string) bool { return slices.Contains(k.names, kind) }

var listenerKinds = []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener}

// NativeReady reports whether a session on the native path may sign in at a server with the
// session step: whether the sessions, each kind of listener and Dispatch have changed over, since
// one of them that still sits in the global account reaches no store or service of that path.
func (k Kinds) NativeReady() bool {
	return !slices.ContainsFunc(slices.Concat([]string{KindSession, natsgrant.KindDispatch}, listenerKinds), func(kind string) bool { return !k.Has(kind) })
}

// ParseKinds reads a value of KindsVariable, "" for none. Each word is KindSession or a natsgrant
// kind with an account of its own at the session step; any other is refused, naming it. Whoever
// hears a message that no store keeps changes over before whoever sends it, so the daemons without
// the sessions are refused, and so is a listener or Dispatch without the sessions and the daemons.
// It judges the setting alone, so a program that started with a value starts with it again.
func ParseKinds(setting string) (Kinds, error) {
	if setting == "" {
		return Kinds{}, nil
	}
	known := changingKinds()
	var k Kinds
	for word := range strings.SplitSeq(setting, ",") {
		if !slices.Contains(known, word) {
			return Kinds{}, fmt.Errorf("natslayout: %s names %q, which is no kind with an account of its own; the kinds are %s", KindsVariable, word, strings.Join(known, ", "))
		}
		k.names = append(k.names, word)
	}
	for _, later := range slices.Concat([]string{natsgrant.KindDaemon, natsgrant.KindDispatch}, listenerKinds) {
		for _, first := range []string{KindSession, natsgrant.KindDaemon} {
			if later != first && k.Has(later) && !k.Has(first) {
				return Kinds{}, fmt.Errorf("natslayout: %s names %s without %s, which has to change over first: it would hear nothing more of what %s sends", KindsVariable, later, first, later)
			}
		}
	}
	return k, nil
}

func changingKinds() []string {
	var kinds []string
	for _, p := range placements(storeAccountNames()) {
		if !p.Always && !slices.Contains(kinds, p.Kind) {
			kinds = append(kinds, p.Kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}
