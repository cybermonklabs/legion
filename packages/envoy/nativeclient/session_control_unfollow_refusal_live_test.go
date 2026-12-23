//go:build natslive

package nativeclient_test

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// go-v-control-unfollow-refusal, case 3, on real NATS: frames.json's decode vector "a republished
// marker of kind refusal, a kind no reader takes" reaches the live rig's session, after its connect
// read on the real catch-up service, as a live frame of its own mailbox. The test stores the
// vector's stored headers in the context's mailbox, with the stream's identity as their
// Envoy-Mailbox-Stream-Id, and ENVOY_MAILBOXES' RePublish adds the rest of the vector's header
// block. The session's frame acceptance refuses the frame invalid_header, drops it and counts it:
// no position and no buffered frame reaches it, and the host gets no copy, gap or withheld count.
// The session's count names the reason alone, so the header comes from the library's frame
// decoder, which the acceptance runs first, on the frame as it crossed the session's wire: it
// refuses it invalid_header on Envoy-Marker, as the vector does. Catches: a library that takes the
// marker kind refusal as a marker it handles, and passes it, or that gives the host a copy, a gap
// or a withheld count from it.
func TestGoVControlUnfollowRefusalCase3ALiveRefusalMarkerIsRefusedAndDropped(t *testing.T) {
	t.Parallel()
	const name = "a republished marker of kind refusal, a kind no reader takes"
	vector, _, decoded := frameVector(t, "frames", "decodes", name)
	var refused struct{ Reason, Header string }
	if err := json.Unmarshal(vectorRow(t, filepath.Join(nativeVectorDir, "frames.json"), "decodes", name)["refused"], &refused); err != nil || decoded != nil || refused.Reason == "" {
		t.Fatalf("frames.json's %q decodes to %v and is refused as %+v (%v), want a refusal", name, decoded, refused, err)
	}
	r := newLiveRig(t, true)
	r.position()
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	r.view(s, "the connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })

	stored := nats.Header{}
	for header, values := range vector {
		switch header {
		case native.HeaderNatsStream, native.HeaderNatsSubject, native.HeaderNatsSequence, native.HeaderNatsTimeStamp, native.HeaderNatsLastSequence:
			// ENVOY_MAILBOXES' RePublish writes these on the live frame.
		case native.HeaderMailboxStreamID:
			stored[header] = []string{r.writer.MailboxIdentity()}
		default:
			stored[header] = values
		}
	}
	seq := storeMessage(t, r, &nats.Msg{Subject: r.mailbox, Header: stored})

	live, _, _ := r.subjects()
	delivered := awaitRecorded(t, "the marker's live frame on the session's wire", tap.carried, func(all []carried) (wireMessage, bool) {
		for _, m := range messagesOf(all, false) {
			if m.subject == live {
				return m, true
			}
		}
		return wireMessage{}, false
	})
	header := headerLines(delivered.header)
	if got, want := slices.Sorted(maps.Keys(header)), slices.Sorted(maps.Keys(vector)); !slices.Equal(got, want) || !slices.Equal(header[native.HeaderMarker], vector[native.HeaderMarker]) {
		t.Fatalf("the live frame carried the headers %q, want the vector's %q with its %s", header, want, native.HeaderMarker)
	}

	count := testwait.Until(t, "the marker's frame refused", func() (nativeclient.Count, bool) {
		dropped(t, r, s, seq)
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountFrameRefused {
				return c, true
			}
		}
		return nativeclient.Count{}, false
	})
	if count.Context != r.ctx || count.Detail != refused.Reason {
		t.Fatalf("the marker's frame was counted %+v, want context %s's frame refused for the vector's reason %s", count, r.ctx, refused.Reason)
	}
	dropped(t, r, s, seq)
	_, err := native.DecodeFrame(header, delivered.body)
	if fe := (*native.FrameError)(nil); !errors.As(err, &fe) || *fe != (native.FrameError{Reason: refused.Reason, Header: refused.Header}) {
		t.Fatalf("the library's frame decoder refuses the delivered frame as %v, want the vector's %s on %s", err, refused.Reason, refused.Header)
	}
}

// dropped fails t when session s has taken the frame at seq: its host has been shown a copy or a
// gap or told of a withheld copy, or its position or its buffer has reached seq.
func dropped(t *testing.T, r *liveRig, s *nativeclient.Session, seq uint64) {
	t.Helper()
	calls, told := r.host.calls.all(), r.host.withheld.all()
	v, err := s.View(testwait.Context(t))
	if err != nil {
		t.Fatalf("the session's view: %v", err)
	}
	if len(calls) != 0 || len(told) != 0 || v.MailboxSeq >= seq || v.ReadSeq >= seq || slices.Contains(v.Live, seq) {
		t.Fatalf("the host was shown %+v and told %+v, and the session holds mailbox_seq %d, read_seq %d and the live frames %v, want nothing at or past the marker %d", calls, told, v.MailboxSeq, v.ReadSeq, v.Live, seq)
	}
}

// headerLines is each value of block, a NATS header block as it crossed the wire, by header name.
func headerLines(block string) map[string][]string {
	lines := map[string][]string{}
	for _, line := range strings.Split(block, "\r\n")[1:] {
		if header, value, ok := strings.Cut(line, ":"); ok {
			lines[header] = append(lines[header], strings.TrimSpace(value))
		}
	}
	return lines
}
