package rolelease_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type wrapperCodec struct {
	encode func(envelope []byte, w rolelease.StoredRoleWrapper) ([]byte, error)
	decode func(data []byte) ([]byte, rolelease.StoredRoleWrapper, error)
	bound  func(publicationIDBytes, identityBytes int) int
}

const wrapperEnvelope = `{"topic":"roles.INFRA.reviewer", "payload":"caf\u00e9 \"held once\"","payload_summary":"s","dedupe_key":"dk-1"}`

const wrapperPayload = `caf\u00e9 \"held once\"`

func sessionWrapper() rolelease.StoredRoleWrapper {
	return rolelease.StoredRoleWrapper{
		PublicationID: "pub-1",
		Role:          recRole,
		Project:       recProject,
		SenderKind:    rolelease.CallerSession,
		Route:         rolelease.RouteListener,
		Caller:        &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender},
		Answer:        rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()},
	}
}

func daemonWrapper() rolelease.StoredRoleWrapper {
	return rolelease.StoredRoleWrapper{
		PublicationID: "daemon-notice-7",
		Role:          recRole,
		Project:       recProject,
		SenderKind:    rolelease.CallerDaemon,
		Route:         rolelease.RouteDirect,
		Caller:        &rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: "legion-daemon"},
		DaemonTopic:   "notifications.legion.INFRA.notice",
		Answer:        rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
	}
}

func importedWrapper() rolelease.StoredRoleWrapper {
	return rolelease.StoredRoleWrapper{
		PublicationID: "dk-9:notifications.envoy.kept.role.INFRA.reviewer",
		Role:          recRole,
		Project:       recProject,
		SenderKind:    rolelease.CallerDispatch,
		Route:         rolelease.RouteDirect,
		Answer:        rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
		Anchor:        &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 41, StoredAt: recAt(-70 * time.Hour), Fence: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 57}},
	}
}

func importedHolderWrapper() rolelease.StoredRoleWrapper {
	w := sessionWrapper()
	w.Answer = rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recImportedHolder()}
	return w
}

func largestWrapper(publicationIDBytes, identityBytes int) rolelease.StoredRoleWrapper {
	project := "ABCDEFGHIJ"
	return rolelease.StoredRoleWrapper{
		PublicationID: strings.Repeat(`"`, publicationIDBytes),
		Role:          project + "." + strings.Repeat("r", rolelease.WrapperRoleMaxBytes-len(project)-1),
		Project:       project,
		SenderKind:    rolelease.CallerDaemon,
		Route:         rolelease.RouteListener,
		Caller:        &rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: strings.Repeat(`"`, identityBytes), Session: strings.Repeat("s", native.NativeSessionIDMaxBytes)},
		DaemonTopic:   strings.Repeat(`"`, rolelease.DaemonTopicMaxBytes),
		Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{
			Session: strings.Repeat("h", native.NativeSessionIDMaxBytes),
			Process: strings.Repeat(`"`, native.PresenceClientInstanceIDMaxBytes),
			State:   rolelease.HolderUnresponsive,
			Pair:    leasetest.Pair(rolelease.MaxGeneration, rolelease.CountsPerGeneration-1),
		}},
	}
}

func wrapperRoundTrip(codec wrapperCodec, w rolelease.StoredRoleWrapper) error {
	data, err := codec.encode([]byte(wrapperEnvelope), w)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	envelope, decoded, err := codec.decode(data)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if !bytes.Equal(envelope, []byte(wrapperEnvelope)) {
		return fmt.Errorf("the extracted envelope is %q, want the canonical envelope's own bytes", envelope)
	}
	if count := bytes.Count(data, []byte(wrapperPayload)); count != 1 {
		return fmt.Errorf("the copy holds the payload %d times, want once", count)
	}
	if !reflect.DeepEqual(decoded, w) {
		return fmt.Errorf("the wrapper decodes as %+v, want %+v", decoded, w)
	}
	return nil
}

func recovery(t *testing.T, w rolelease.StoredRoleWrapper) []byte {
	t.Helper()
	data, err := rolelease.EncodeStoredRoleCopy([]byte(`{}`), w)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(bytes.TrimPrefix(data, []byte(`{"envelope":{},"recovery":`)), []byte(`}`))
}

func storedCopy(recoveryJSON []byte) []byte {
	return []byte(`{"envelope":` + wrapperEnvelope + `,"recovery":` + string(recoveryJSON) + `}`)
}

func TestStoredRoleRecoveryWrapperCodecIsStrict(t *testing.T) {
	real := wrapperCodec{encode: rolelease.EncodeStoredRoleCopy, decode: rolelease.DecodeStoredRoleCopy, bound: rolelease.StoredRoleWrapperMaxBytes}
	noCallerNoAnchor := recSet(t, recovery(t, sessionWrapper()), "caller", recDelete)
	anchorJSON := map[string]any{"stream_id": recStream, "sequence": 3, "stored_at": rolelease.FormatFixedTime(recNow), "fence": map[string]any{"stream_id": recStream, "sequence": 9}}
	longestKept := strings.Repeat("d", 64<<10) + ":notifications.envoy.kept.role." + recRole + ":attempt:99999"

	rows := []recRow[wrapperCodec]{
		{"round-trip", func(codec wrapperCodec) error {
			for _, w := range []rolelease.StoredRoleWrapper{sessionWrapper(), daemonWrapper(), importedHolderWrapper()} {
				if err := wrapperRoundTrip(codec, w); err != nil {
					return err
				}
			}
			return nil
		}},
		{"imported-no-caller", func(codec wrapperCodec) error { return wrapperRoundTrip(codec, importedWrapper()) }},
		{"anchor-names-its-fence", func(codec wrapperCodec) error {
			base := recovery(t, importedWrapper())
			var errs []error
			for name, value := range map[string][]byte{
				"no fence":                         recSet(t, base, "import_anchor.fence", recDelete),
				"a fence of no stream":             recSet(t, base, "import_anchor.fence.stream_id", recDelete),
				"a fence at 0":                     recSet(t, base, "import_anchor.fence.sequence", 0),
				"a fence that names a time beside": recSet(t, base, "import_anchor.fence.stored_at", rolelease.FormatFixedTime(recNow)),
			} {
				_, _, err := codec.decode(storedCopy(value))
				if refusal := recDecodeError(err, rolelease.KindStoredRoleWrapper); refusal != nil {
					errs = append(errs, fmt.Errorf("an anchor with %s: %w", name, refusal))
				}
			}
			return errors.Join(errs...)
		}},
		{"no-caller-no-anchor", func(codec wrapperCodec) error {
			_, _, err := codec.decode(storedCopy(noCallerNoAnchor))
			return recDecodeError(err, rolelease.KindStoredRoleWrapper)
		}},
		{"daemon-topic-required", func(codec wrapperCodec) error {
			data := storedCopy(recSet(t, recovery(t, daemonWrapper()), "daemon_topic", recDelete))
			_, _, err := codec.decode(data)
			return recDecodeError(err, rolelease.KindStoredRoleWrapper)
		}},
		{"no-credential", func(codec wrapperCodec) error {
			base := recovery(t, sessionWrapper())
			for name, value := range map[string][]byte{
				"a credential":          recSet(t, base, "credential", "secret"),
				"the caller's process":  recSet(t, base, "caller.process", "proc-1"),
				"the caller's listener": recSet(t, base, "caller.listener", "listener-1"),
				"a copy of the payload": recSet(t, base, "payload", "café"),
			} {
				if _, _, err := codec.decode(storedCopy(value)); recDecodeError(err, rolelease.KindStoredRoleWrapper) != nil {
					return fmt.Errorf("a wrapper with %s: %v", name, recDecodeError(err, rolelease.KindStoredRoleWrapper))
				}
			}
			return nil
		}},
		{"upper-bound", func(codec wrapperCodec) error {
			for _, sizes := range [][2]int{{1, 1}, {64, 256}, {len(longestKept), native.RoleChainIdentityMaxBytes}} {
				data, err := codec.encode([]byte(wrapperEnvelope), largestWrapper(sizes[0], sizes[1]))
				if err != nil {
					return err
				}
				if got, bound := len(data)-len(wrapperEnvelope), codec.bound(sizes[0], sizes[1]); got != bound {
					return fmt.Errorf("the largest wrapper for a %d-byte publication id and a %d-byte identity has %d wrapper bytes, and the stated bound is %d", sizes[0], sizes[1], got, bound)
				}
			}
			return nil
		}},
		{"longest-kept-id", func(codec wrapperCodec) error {
			w := importedWrapper()
			w.PublicationID = longestKept
			return wrapperRoundTrip(codec, w)
		}},
		{"imported-keeps-the-original-sender", func(codec wrapperCodec) error {
			for _, stated := range []string{recSender, ""} {
				envelope := `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1"}`
				if stated != "" {
					envelope = strings.TrimSuffix(envelope, "}") + `,"sender":{"session_id":"` + stated + `"}}`
				}
				imported := importedWrapper()
				record := rolelease.SendRecord{
					State: rolelease.SendAccepting, PublicationID: imported.PublicationID, OriginSubject: importSubject, StatedSender: stated,
					SenderKind: imported.SenderKind, Route: imported.Route, Role: recRole, Project: recProject, Path: rolelease.PathCanonical,
					Message: envelope, CreatedAt: recNow, Anchor: imported.Anchor,
				}
				publish, err := rolelease.SendCopy(record, recStream, 0)
				if err != nil {
					return err
				}
				body, w, err := rolelease.DecodeStoredRoleCopy(publish.Body)
				if err != nil {
					return err
				}
				data, err := codec.encode(body, w)
				if err != nil {
					return err
				}
				kept, decoded, err := codec.decode(data)
				if err != nil {
					return err
				}
				var origin string
				for _, h := range publish.Headers {
					if h.Name == native.HeaderOriginSubject {
						origin = h.Value
					}
				}
				digest, err := native.ComputePublicationDigest(native.StatedSender(kept), native.MsgIDPublicationID(decoded.PublicationID), origin)
				if err != nil {
					return err
				}
				switch {
				case decoded.Caller != nil || decoded.Anchor == nil:
					return fmt.Errorf("the imported wrapper decodes with caller %+v and anchor %+v, want no caller and its anchor", decoded.Caller, decoded.Anchor)
				case native.RoleCopyMsgIDPrefix+digest.String() != publish.MsgID:
					return fmt.Errorf("the digest over the kept envelope's sender %q is %s, and the copy is %s", native.StatedSender(kept), digest, publish.MsgID)
				case bytes.Contains(data, []byte("origin")):
					return fmt.Errorf("the wrapper %s holds an origin subject", data)
				}
			}
			return nil
		}},
	}
	faults := []recFault[wrapperCodec]{
		{"accept-daemon-without-notice-topic", "daemon-topic-required", wrapperCodec{
			encode: real.encode, bound: real.bound,
			decode: func(data []byte) ([]byte, rolelease.StoredRoleWrapper, error) {
				start := bytes.Index(data, []byte(`,"recovery":`)) + len(`,"recovery":`)
				patched := recSet(t, data[start:len(data)-1], "daemon_topic", daemonWrapper().DaemonTopic)
				return real.decode(append(append([]byte{}, data[:start]...), append(patched, '}')...))
			},
		}},
		{"duplicate-payload", "round-trip", wrapperCodec{
			encode: func(envelope []byte, w rolelease.StoredRoleWrapper) ([]byte, error) {
				data, err := rolelease.EncodeStoredRoleCopy(envelope, w)
				return bytes.Replace(data, []byte(`,"recovery":{`), []byte(`,"recovery":{"payload":"`+wrapperPayload+`",`), 1), err
			},
			decode: real.decode, bound: real.bound,
		}},
		{"mutate-extracted-envelope", "round-trip", wrapperCodec{
			encode: func(envelope []byte, w rolelease.StoredRoleWrapper) ([]byte, error) {
				var fields map[string]any
				if err := json.Unmarshal(envelope, &fields); err != nil {
					return nil, err
				}
				canonical, err := json.Marshal(fields, json.Deterministic(true))
				if err != nil {
					return nil, err
				}
				return rolelease.EncodeStoredRoleCopy(canonical, w)
			},
			decode: real.decode, bound: real.bound,
		}},
		{"omit-verified-sending-caller", "round-trip", wrapperCodec{
			encode: func(envelope []byte, w rolelease.StoredRoleWrapper) ([]byte, error) {
				data, err := rolelease.EncodeStoredRoleCopy(envelope, w)
				if err != nil {
					return nil, err
				}
				start := bytes.Index(data, []byte(`,"caller":{`))
				end := bytes.Index(data[start+1:], []byte(`}`)) + start + 2
				return append(data[:start:start], data[end:]...), nil
			},
			decode: real.decode, bound: real.bound,
		}},
		{"omit-imported-anchor", "imported-no-caller", wrapperCodec{
			encode: func(envelope []byte, w rolelease.StoredRoleWrapper) ([]byte, error) {
				w.Anchor = nil
				w.Caller = &rolelease.SendingCaller{Kind: w.SenderKind, Identity: "rebuilt"}
				return rolelease.EncodeStoredRoleCopy(envelope, w)
			},
			decode: real.decode, bound: real.bound,
		}},
		{"take-an-anchor-without-its-fence", "anchor-names-its-fence", wrapperCodec{
			encode: real.encode, bound: real.bound,
			decode: func(data []byte) ([]byte, rolelease.StoredRoleWrapper, error) {
				if envelope, w, err := rolelease.DecodeStoredRoleCopy(data); err == nil {
					return envelope, w, nil
				}
				start := bytes.Index(data, []byte(`,"recovery":`)) + len(`,"recovery":`)
				patched := recSet(t, data[start:len(data)-1], "import_anchor.fence", map[string]any{"stream_id": recStream, "sequence": 9})
				return rolelease.DecodeStoredRoleCopy(append(append([]byte{}, data[:start]...), append(patched, '}')...))
			},
		}},
		{"accept-missing-caller-without-anchor", "no-caller-no-anchor", wrapperCodec{
			encode: real.encode,
			decode: func(data []byte) ([]byte, rolelease.StoredRoleWrapper, error) {
				envelope, w, err := rolelease.DecodeStoredRoleCopy(data)
				if err == nil {
					return envelope, w, nil
				}
				start := bytes.Index(data, []byte(`,"recovery":`)) + len(`,"recovery":`)
				patched := recSet(t, data[start:len(data)-1], "import_anchor", anchorJSON)
				return rolelease.DecodeStoredRoleCopy(append(append([]byte{}, data[:start]...), append(patched, '}')...))
			},
			bound: real.bound,
		}},
		{"bound-below-maximum", "upper-bound", wrapperCodec{
			encode: real.encode, decode: real.decode,
			bound: func(p, i int) int { return rolelease.StoredRoleWrapperMaxBytes(p, i) - 1 },
		}},
		{"publication-id-length-cap", "longest-kept-id", wrapperCodec{
			encode: real.encode,
			decode: func(data []byte) ([]byte, rolelease.StoredRoleWrapper, error) {
				envelope, w, err := rolelease.DecodeStoredRoleCopy(data)
				if err == nil && len(w.PublicationID) > 1024 {
					return nil, rolelease.StoredRoleWrapper{}, errors.New("publication id past 1024 bytes")
				}
				return envelope, w, err
			},
			bound: real.bound,
		}},
		{"rewrite-the-stated-sender-of-an-imported-envelope", "imported-keeps-the-original-sender", wrapperCodec{
			encode: func(envelope []byte, w rolelease.StoredRoleWrapper) ([]byte, error) {
				var fields map[string]any
				if err := json.Unmarshal(envelope, &fields); err != nil {
					return nil, err
				}
				fields["sender"] = map[string]any{"session_id": "ses_09rewritten"}
				rewritten, err := json.Marshal(fields, json.Deterministic(true))
				if err != nil {
					return nil, err
				}
				return rolelease.EncodeStoredRoleCopy(rewritten, w)
			},
			decode: real.decode, bound: real.bound,
		}},
	}
	recRunRows(t, real, rows, faults)

	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindStoredRoleWrapper}
		for _, named := range []struct {
			name    string
			wrapper rolelease.StoredRoleWrapper
		}{{"session", sessionWrapper()}, {"daemon", daemonWrapper()}, {"imported", importedWrapper()}, {"delivered-to-an-imported-holder", importedHolderWrapper()}, {"largest", largestWrapper(64, 64)}} {
			data, err := rolelease.EncodeStoredRoleCopy([]byte(wrapperEnvelope), named.wrapper)
			vectors.valid(named.name, "", data, err)
		}
		stating, err := rolelease.EncodeStoredRoleCopy([]byte(`{"event_id":"e-9","sender":{"session_id":"`+recSender+`"},"topic":"roles.INFRA.reviewer","payload":"hello"}`), importedWrapper())
		vectors.valid("imported-stating-a-sender", "", stating, err)
		base := recovery(t, sessionWrapper())
		vectors.malformed("no-caller-no-anchor", "", string(storedCopy(noCallerNoAnchor)))
		vectors.malformed("caller-and-anchor", "", string(storedCopy(recSet(t, base, "import_anchor", anchorJSON))))
		vectors.malformed("anchor-without-fence", "", string(storedCopy(recSet(t, recovery(t, importedWrapper()), "import_anchor.fence", recDelete))))
		vectors.malformed("anchor-fence-at-0", "", string(storedCopy(recSet(t, recovery(t, importedWrapper()), "import_anchor.fence.sequence", 0))))
		vectors.malformed("unknown-member", "", string(storedCopy(recSet(t, base, "credential", "secret"))))
		vectors.malformed("refused-answer", "", string(storedCopy(recSet(t, base, "answer", map[string]any{"outcome": "refused", "reason": "unclaimed"}))))
		vectors.malformed("topic-on-a-session-send", "", string(storedCopy(recSet(t, base, "daemon_topic", "notifications.x"))))
		vectors.malformed("daemon-without-topic", "", string(storedCopy(recSet(t, recovery(t, daemonWrapper()), "daemon_topic", recDelete))))
		vectors.malformed("no-role-key", "", string(storedCopy(recSet(t, base, "role", "INFRA.Reviewer"))))
		vectors.malformed("no-sender", "", string(storedCopy(recSet(t, base, "sender", recDelete))))
		vectors.malformed("null-member", "", strings.Replace(string(storedCopy(base)), `"project":"INFRA"`, `"project":null`, 1))
		vectors.malformed("envelope-not-object", "", `{"envelope":"text","recovery":`+string(base)+`}`)
		vectors.malformed("no-recovery", "", `{"envelope":`+wrapperEnvelope+`}`)
		vectors.malformed("trailing-text", "", string(storedCopy(base))+` {}`)
		vectors.malformed("empty", "", "")
		recCheckVectors(t, vectors, func(_ string, value []byte) ([]byte, error) {
			envelope, w, err := rolelease.DecodeStoredRoleCopy(value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeStoredRoleCopy(envelope, w)
		})
	})
}
