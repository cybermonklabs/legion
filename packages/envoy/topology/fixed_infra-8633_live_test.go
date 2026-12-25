//go:build natslive

package topology_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutstore "github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func TestEveryPersistedFanoutKindHasACapacityTerm(t *testing.T) {
	t.Parallel()
	const partition, sid, project = 3, "ses_a", "P01"
	ctx := strings.Repeat("0", 63) + "7"
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session mailbox subject: %v", err)
	}
	digest, err := native.ComputePublicationDigest("ses_b", native.PositionPublicationID("stream-a", 7), "notifications.agent._."+sid)
	if err != nil {
		t.Fatalf("the publication digest: %v", err)
	}
	copyID, err := native.CopyID(digest, mailbox)
	if err != nil {
		t.Fatalf("the copy id: %v", err)
	}
	markerID, err := native.FanoutMarkerID(native.FanoutMarker{
		Kind:                  native.MarkerRegistration,
		MailboxSubject:        mailbox,
		SourceStreamID:        "stream-a",
		SourceSeq:             7,
		RegistrationOrigin:    "c0ffee00c0ffee00c0ffee00c0ffee00",
		RegistrationRevision:  7,
		NotificationsStreamID: "1f0e2d3c4b5a69788796a5b4c3d2e1f0",
	})
	if err != nil {
		t.Fatalf("the marker id: %v", err)
	}
	authority, err := native.RepositoryAuthoritySubject("acme", "kinds")
	if err != nil {
		t.Fatalf("the authority subject: %v", err)
	}
	built := []struct{ store, key string }{
		{topology.FanoutStateBucket, fanoutstore.OwnerKey(partition)},
		{topology.FanoutStateBucket, listenerwire.CheckpointKey(partition)},
		{topology.FanoutStateBucket, fanoutstore.NonceKey(partition, copyID)},
		{topology.FanoutStateBucket, fanoutstore.NonceKey(partition, markerID)},
		{topology.FanoutStateBucket, fanoutstore.OwnerKey(listenerwire.RouterSlot)},
		{topology.FanoutStateBucket, listenerwire.CheckpointKey(listenerwire.RouterSlot)},
		{topology.FanoutStateBucket, fanoutstore.WakeKey(partition, sid)},
		// The scan package does not export its context and authority key builders.
		{topology.FanoutStateBucket, fanoutstore.ContextPrefix(partition) + sid + "." + ctx},
		{topology.FanoutStateBucket, fanoutstore.RoutingPrefix + sid + "." + ctx},
		{topology.FanoutStateBucket, "authority." + strconv.Itoa(partition) + "." + project},
		{topology.FanoutLivenessBucket, fanoutstore.LivenessKey(partition)},
		{topology.FanoutLivenessBucket, fanoutstore.LivenessKey(listenerwire.RouterSlot)},
		{bus.Stream, native.CopyFenceSubject(partition)},
		// The store package does not export the router slot's copy fence builder.
		{bus.Stream, native.CopyFencePrefix + "router"},
		{native.MailboxStream, native.MailboxFenceSubject(partition)},
		{native.MailboxStream, mailbox},
		{bus.Stream, authority},
		{bus.Stream, native.AuthorityPassSubject},
		{bus.Stream, native.AuthorityIndexSubject},
		// No shared builder names a retirement request's subject.
		{bus.Stream, "notifications.envoy.retire." + strconv.Itoa(partition)},
		{topology.ControlStream, fanoutstore.ControlFenceSubject},
		{topology.ControlStream, fanoutstore.ControlPassSubject},
		// The store package does not export the mark core's key builders.
		{topology.FanoutStateBucket, "markcopy." + sid},
		{topology.FanoutStateBucket, "markheld." + sid},
		{topology.FanoutStateBucket, "answered.legion." + sid},
		{topology.FanoutStateBucket, "answered.legion." + sid + ".op"},
		{topology.FanoutStateBucket, "marks-repair." + strconv.Itoa(partition)},
		{topology.FanoutStateBucket, "marks-repair"},
		{topology.FanoutStateBucket, "marks-identity"},
		{topology.FanoutStateBucket, "ends-identity"},
		{topology.FanoutStateBucket, "marks-reconciled"},
		{topology.FanoutStateBucket, "wake-key"},
	}

	kinds := topology.FanoutPersistedKinds()
	matched := make([]bool, len(kinds))
	var markers *topology.FanoutPersistedKind
	for _, b := range built {
		var of []int
		for i, kind := range kinds {
			if kind.Store == b.store && formMatches(kind.Form, b.key) {
				of = append(of, i)
			}
		}
		if len(of) != 1 {
			t.Errorf("%s of %s matches %d persisted kinds, want one: a kind fan-out persists with no capacity term", b.key, b.store, len(of))
			continue
		}
		matched[of[0]] = true
		if b.store == native.MailboxStream && b.key == mailbox {
			markers = &kinds[of[0]]
		}
	}
	bounds := map[string]int{
		topology.FanoutStateBucket:    int(topology.FanoutStateFixedSettings().Bucket.MaxValueSize),
		topology.FanoutLivenessBucket: int(topology.FanoutLivenessFixedSettings().Bucket.MaxValueSize),
		bus.Stream:                    natsserver.MAX_PAYLOAD_SIZE,
		native.MailboxStream:          natsserver.MAX_PAYLOAD_SIZE,
		topology.ControlStream:        natsserver.MAX_PAYLOAD_SIZE,
	}
	for i, kind := range kinds {
		bound, known := bounds[kind.Store]
		switch {
		case !known:
			t.Errorf("the persisted kind %s names the store %q, none of fan-out's", kind.Form, kind.Store)
		case !matched[i]:
			t.Errorf("the persisted kind %s of %s matches no key fan-out builds", kind.Form, kind.Store)
		case kind.Count == "" || kind.Source == "":
			t.Errorf("the persisted kind %s of %s has no capacity term: count %q, source %q", kind.Form, kind.Store, kind.Count, kind.Source)
		case kind.StoredMaxBytes != nil:
			if kind.MaxBytes != 0 || kind.Unresolved == "" {
				t.Errorf("the mailbox marker kind %s has body bound %d and unresolved inputs %q, want an empty body and the unmeasured 72-hour counts", kind.Form, kind.MaxBytes, kind.Unresolved)
			}
		case (kind.MaxBytes > 0) == (kind.Unresolved != ""):
			t.Errorf("the persisted kind %s of %s states the encoded maximum %d and the unresolved input %q, want exactly one", kind.Form, kind.Store, kind.MaxBytes, kind.Unresolved)
		case kind.MaxBytes > bound:
			t.Errorf("the persisted kind %s of %s has the encoded maximum %d, past its store's bound of %d", kind.Form, kind.Store, kind.MaxBytes, bound)
		}
	}
	if markers == nil || markers.StoredMaxBytes == nil {
		t.Fatalf("the mailbox marker kind is %+v, want one row with a complete stored-record size bound", markers)
	}
	wantCounts := map[string]topology.FanoutCount{
		native.MarkerRegistration:        topology.FanoutPerConfirmedRegistration,
		native.GapKindContextUnknown:     topology.FanoutPerUnknownContext,
		native.MarkerRebuildComplete:     topology.FanoutPerRebuiltMailbox,
		native.MarkerTerm:                topology.FanoutPerOwnerTermMailbox,
		native.GapKindRepositoryWithheld: topology.FanoutPerGapMarker,
		native.GapKindRetention:          topology.FanoutPerGapMarker,
		native.GapKindStreamReplaced:     topology.FanoutPerGapMarker,
	}
	if len(listenerwire.FanoutMarkerKinds) == 0 || len(markers.Counts) != len(listenerwire.FanoutMarkerKinds) {
		t.Errorf("the mailbox marker row counts %d kinds, want one count term for each of the %d marker kinds", len(markers.Counts), len(listenerwire.FanoutMarkerKinds))
	}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		switch got, want := markers.Counts[kind], wantCounts[kind]; {
		case got == "":
			t.Errorf("the %s marker kind has no count term", kind)
		case want == "":
			t.Errorf("the %s marker kind has count term %q, which no decided count names", kind, got)
		case got != want:
			t.Errorf("the %s marker kind has count term %q, want %q", kind, got, want)
		}
	}
	if faults := nonceTermFaults(kinds); len(faults) > 0 {
		t.Errorf("the persisted kinds lack a decided term:\n%s", strings.Join(faults, "\n"))
	}
	unmarked := topology.FanoutPersistedKinds()
	for _, kind := range unmarked {
		if kind.Store == topology.FanoutStateBucket && strings.HasPrefix(kind.Form, "nonce.") {
			delete(kind.Counts, "purge marker")
		}
	}
	if got := nonceTermFaults(unmarked); len(got) != 1 || !strings.Contains(got[0], "purge marker") {
		t.Errorf("control: with no purge-marker term the check names %q, want the nonce row alone", got)
	}
	t.Run("mailbox marker stored records", testFanoutMailboxMarkersFitTheirStoredRecordCapacity)
}

// nonceTermFaults names the nonce row of kinds where it lacks a count of its keys or of their purge
// markers: each settled nonce key leaves a marker that stays its one-second Nats-TTL, so the row
// holds both kinds (decision 30).
func nonceTermFaults(kinds []topology.FanoutPersistedKind) []string {
	var faults []string
	nonces := 0
	for _, kind := range kinds {
		if kind.Store != topology.FanoutStateBucket || !strings.HasPrefix(kind.Form, "nonce.") {
			continue
		}
		nonces++
		if kind.Counts["nonce key"] == "" || kind.Counts["purge marker"] == "" {
			faults = append(faults, fmt.Sprintf("the nonce row %s counts %v, want a nonce key and a purge marker term", kind.Form, kind.Counts))
		}
	}
	if nonces != 1 {
		faults = append(faults, fmt.Sprintf("the kinds hold %d nonce rows, want 1", nonces))
	}
	return faults
}

func testFanoutMailboxMarkersFitTheirStoredRecordCapacity(t *testing.T) {
	t.Helper()
	ctx := strings.Repeat("e", 64)
	mailbox, err := native.SessionMailboxSubject(strings.Repeat("s", native.NativeSessionIDMaxBytes), ctx)
	if err != nil {
		t.Fatalf("the largest session mailbox subject: %v", err)
	}
	var capacity topology.FanoutPersistedKind
	matches := 0
	for _, kind := range topology.FanoutPersistedKinds() {
		if kind.Store == native.MailboxStream && formMatches(kind.Form, mailbox) {
			capacity = kind
			matches++
		}
	}
	if matches != 1 || capacity.StoredMaxBytes == nil {
		t.Fatalf("the mailbox marker matches %d capacity rows with stored-record bound %v, want one with a bound", matches, capacity.StoredMaxBytes != nil)
	}
	if len(listenerwire.FanoutMarkerKinds) == 0 {
		t.Fatal("FanoutMarkerKinds names no marker kind")
	}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		t.Run(kind, func(t *testing.T) {
			marker := native.FanoutMarker{
				Kind:            kind,
				MailboxSubject:  mailbox,
				MailboxStreamID: strings.Repeat("m", native.StreamIDMaxBytes),
				FencePartition:  ^uint64(0),
				FenceSeq:        ^uint64(0),
				Nonce:           "00112233445566778899aabbccddeeff",
			}
			switch kind {
			case native.MarkerRegistration:
				marker.SourceStreamID, marker.SourceSeq = strings.Repeat("s", native.StreamIDMaxBytes), ^uint64(0)
				marker.RegistrationOrigin, marker.RegistrationRevision = "c0ffee00c0ffee00c0ffee00c0ffee00", native.JSONSequenceMax
				marker.NotificationsStreamID = strings.Repeat("n", native.StreamIDMaxBytes)
			case native.MarkerRebuildComplete:
				marker.RecoveryID = "restore-2026-12-01T08:00Z"
			case native.MarkerTerm:
				marker.FencePartition, marker.FenceSeq = 0, 0
				marker.ExpectedSeq = ^uint64(0)
			case native.GapKindContextUnknown:
				marker.GapContext, marker.GapLoss = ctx, strings.Repeat("d", 64)
			default:
				marker.GapStreamID, marker.GapFirstSeq = strings.Repeat("s", native.StreamIDMaxBytes), ^uint64(0)
			}
			headers, err := native.BuildFanoutMarkerHeader(marker)
			if err != nil {
				t.Fatalf("the %s marker's header: %v", kind, err)
			}
			block, err := native.EncodeHeaderBlock(headers)
			if err != nil {
				t.Fatalf("encoding the %s marker's header: %v", kind, err)
			}
			stored := uint64(topology.StoredRecordBytes(len(mailbox), len(block), 0))
			for _, cap := range []int{1, 8, native.SessionContextsMaxIDs} {
				bound, err := capacity.StoredMaxBytes(cap)
				if err != nil {
					t.Fatalf("the %s marker's stored-record capacity at cap %d: %v", kind, cap, err)
				}
				if want := 6843 + 65*cap; bound != want || stored > uint64(bound) {
					t.Errorf("the %s marker takes %d stored bytes at cap %d with capacity %d, want capacity %d covering the record", kind, stored, cap, bound, want)
				}
				headerBound, err := native.CopyHeaderMaxBytes(cap)
				if err != nil || len(block) > headerBound {
					t.Errorf("the %s marker's %d header bytes exceed cap %d's copy-header bound %d: %v", kind, len(block), cap, headerBound, err)
				}
			}
		})
	}
	for _, cap := range []int{0, native.SessionContextsMaxIDs + 1} {
		if bound, err := capacity.StoredMaxBytes(cap); err == nil {
			t.Errorf("the marker capacity accepts context cap %d with bound %d", cap, bound)
		}
	}
}

func formMatches(form, key string) bool {
	want, got := strings.Split(form, "."), strings.Split(key, ".")
	if len(want) != len(got) {
		return false
	}
	for i, token := range want {
		switch {
		case token == "<partition>":
			if _, err := strconv.ParseUint(got[i], 10, 32); err != nil {
				return false
			}
		case strings.HasPrefix(token, "<") && strings.HasSuffix(token, ">"):
			if got[i] == "" {
				return false
			}
		case token != got[i]:
			return false
		}
	}
	return true
}
