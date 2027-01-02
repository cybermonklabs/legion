package look

import (
	"math"
	"strings"
)

// Identity is a store's complete identity, written "<stream>.<loss>": the id that its stream keeps for
// life, and the loss value that fan-out draws again after each loss. A number means a message only under
// both.
type Identity struct{ Stream, Loss string }

// ParseIdentity reads a complete identity. A stream id can hold dots and a loss value cannot.
func ParseIdentity(text string) (Identity, bool) {
	at := strings.LastIndexByte(text, '.')
	if at <= 0 || at == len(text)-1 {
		return Identity{}, false
	}
	return Identity{Stream: text[:at], Loss: text[at+1:]}, true
}

func (i Identity) String() string { return i.Stream + "." + i.Loss }

// Ancestry is a store's present identity and, for each part, the one before it with the last number that
// means the same message under both: the stream's from its recovery metadata, the loss value's from its
// loss key. An empty before is of no use to any identity.
type Ancestry struct {
	Now           Identity
	StreamBefore  string
	StreamThrough uint64
	LossBefore    string
	LossThrough   uint64
}

// Bound is the highest number under the identity of that means the same message now. A part that did not
// change adds no bound, and each part that did adds its own. known is false where a changed part is not
// the one before the present one: no number under of means anything now.
func (a Ancestry) Bound(of Identity) (through uint64, known bool) {
	through = math.MaxUint64
	for _, part := range []struct {
		of, now, before string
		through         uint64
	}{
		{of.Stream, a.Now.Stream, a.StreamBefore, a.StreamThrough},
		{of.Loss, a.Now.Loss, a.LossBefore, a.LossThrough},
	} {
		switch part.of {
		case part.now:
		case "":
			return 0, false
		case part.before:
			through = min(through, part.through)
		default:
			return 0, false
		}
	}
	return through, true
}
