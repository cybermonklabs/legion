package rolelease_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

var updateLeaseVectors = flag.Bool("update-lease-vectors", false, "write testdata/lease_vectors.json and testdata/stamp_vectors.json from the fixtures of this package's tests")

const (
	leaseStream  = "00112233445566778899aabbccddeeff"
	leaseStream2 = "ffeeddccbbaa99887766554433221100"
	leaseNonce   = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	leaseScan    = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	leaseKey     = "lease.7.PROJ.reviewer"
)

func leaseTime(second int) rolelease.RecordTime {
	return rolelease.RecordTime(time.Date(2026, 12, 24, 9, 0, second, 123456789, time.UTC))
}

type leaseVector struct {
	Name  string `json:"name"`
	Key   string `json:"key"`
	Value string `json:"value"`
}

type leaseSize struct {
	Name  string `json:"name"`
	Bytes int    `json:"bytes"`
}

type leaseVectorFile struct {
	Valid       []leaseVector `json:"valid"`
	Malformed   []leaseVector `json:"malformed"`
	Sizes       []leaseSize   `json:"sizes"`
	LongestKeys []leaseVector `json:"longest_keys"`
}

func checkLeaseVectorFile(t *testing.T, name string, generated leaseVectorFile) leaseVectorFile {
	t.Helper()
	path := filepath.Join("testdata", name)
	encoded, err := json.Marshal(generated, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	pretty := jsontext.Value(encoded)
	if err := pretty.Indent(jsontext.WithIndent("  ")); err != nil {
		t.Fatal(err)
	}
	pretty = append(pretty, '\n')
	if *updateLeaseVectors {
		if err := os.WriteFile(path, pretty, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (write it with -update-lease-vectors): %v", path, err)
	}
	if !bytes.Equal(stored, pretty) {
		t.Fatalf("%s differs from the vectors that the fixtures give; write it again with -update-lease-vectors", path)
	}
	var file leaseVectorFile
	if err := json.Unmarshal(stored, &file); err != nil {
		t.Fatal(err)
	}
	return file
}

func editLeaseJSON(t testing.TB, value []byte, edit func(doc map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(value, &doc); err != nil {
		t.Fatalf("the vector to edit is not a JSON object: %v", err)
	}
	edit(doc)
	out, err := json.Marshal(doc, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func leaseMemberParent(doc map[string]any, pointer string) (map[string]any, string) {
	names := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
	parent := doc
	for _, name := range names[:len(names)-1] {
		parent = parent[name].(map[string]any)
	}
	return parent, names[len(names)-1]
}

func setLeaseMember(t testing.TB, value []byte, pointer string, member any) []byte {
	t.Helper()
	return editLeaseJSON(t, value, func(doc map[string]any) {
		parent, name := leaseMemberParent(doc, pointer)
		parent[name] = member
	})
}

func dropLeaseMember(t testing.TB, value []byte, pointer string) []byte {
	t.Helper()
	return editLeaseJSON(t, value, func(doc map[string]any) {
		parent, name := leaseMemberParent(doc, pointer)
		if _, ok := parent[name]; !ok {
			t.Fatalf("the vector holds no member %s", pointer)
		}
		delete(parent, name)
	})
}

func leaseMailbox(project, role string) string {
	subject, err := native.RoleMailboxSubject(project, role)
	if err != nil {
		panic(err)
	}
	return subject
}

func leaseRange(project, role string, from, through uint64) string {
	return leaseRangeIn(leaseStream, project, role, from, through)
}

func leaseRangeIn(stream, project, role string, from, through uint64) string {
	id, err := native.GapRangeDigest(leaseMailbox(project, role), stream, from, through)
	if err != nil {
		panic(err)
	}
	return id
}

func everyMemberLease() rolelease.Lease {
	pair := leasetest.Pair(7, 41)
	push, scope := leasetest.Context("ses-holder", "PROJ", "OTHER")
	return rolelease.Lease{Generation: 7, Role: "PROJ.reviewer", Active: &rolelease.Active{
		Holder: &rolelease.Holder{
			Session: "ses-holder", ClientInstanceID: "proc-1", LivePushContext: push, Context: &scope,
			ClaimedAt: leaseTime(1), HandBack: &rolelease.HandBack{AgeBase: leaseTime(2)},
		},
		Pair:               pair,
		Side:               rolelease.SideRoleService,
		SideSeq:            3,
		AdapterCut:         &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 900}},
		LegacyConservative: true,
		PendingBoundary:    &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryCaptured, Captured: &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 880}},
		PendingImport: &rolelease.ImportDescriptor{
			ActivationID: leaseNonce, Boundary: rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 77},
			LegacyBase: rolelease.LegacyBase{Revision: 12}, ScanID: leaseScan, Recovery: &rolelease.RecoveryRef{Generation: 7, RecoveryID: "advance-7"},
		},
		Recovered:      &rolelease.RecoveryRef{Generation: 6, RecoveryID: "advance-6"},
		SweepWatermark: &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 500},
		OwedLinks:      []rolelease.OwedLink{{Successor: "ses-holder", Predecessor: "ses-earlier", ClaimedAt: leaseTime(1)}},
		Projects: map[string]rolelease.ProjectState{
			"PROJ": {
				Handled: 510, Floor: 505, StreamID: leaseStream, ExposedThrough: 530, UncertainThrough: 520,
				Owner: &rolelease.InputOwner{
					Session: "ses-holder", ClientInstanceID: "proc-1", Pair: pair, AttemptID: "attempt-1",
					PublicationID: "pub-1", Role: "PROJ.reviewer", Project: "PROJ", StreamID: leaseStream, Sequence: 530,
				},
				Pending: &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
					PublicationID: "pub-0", Digest: recDigest, IDHash: recDigest, Sequence: 505, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown,
					Nonce: leaseNonce, EvidenceStreamID: leaseStream,
				}},
				Retention: &rolelease.RetentionDescriptor{From: 400, Through: 480, StreamID: leaseStream, RangeID: leaseRange("PROJ", "reviewer", 400, 480)},
			},
			"OTHER": {
				Handled: 3, StreamID: leaseStream,
				Pending: &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
					PublicationID: "pub-9", Digest: recDigest, IDHash: recDigest, StreamID: leaseStream, Subject: leaseMailbox("OTHER", "reviewer"), Sequence: 4,
					Reason: "not for this holder", Nonce: leaseNonce, Holder: "ses-earlier", Pair: leasetest.Pair(7, 40),
				}},
			},
			"_": {StreamID: leaseStream},
		},
	}}
}

func quiescedActivating(evidence string) *rolelease.Activating {
	q := &rolelease.Quiesced{
		Boundary:   rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 77},
		LegacyBase: rolelease.LegacyBase{Revision: 12},
		FenceAck:   rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 80},
	}
	mover := rolelease.MoverFirstUse
	if evidence == "drain" {
		q.ListenerDrain = &rolelease.ListenerDrain{DrainAnswer: 44}
	} else {
		mover = rolelease.MoverOperator
		q.NoWriter = &rolelease.NoWriter{RoundsCertified: true}
		q.LegacyBase = rolelease.LegacyBase{Revision: 13, Absent: true}
	}
	return &rolelease.Activating{ActivationID: leaseNonce, Deadline: leaseTime(30), Mover: mover, Phase: rolelease.PhaseQuiesced, Quiesced: q}
}

func largestContext(session string) (string, rolelease.HolderScope) {
	var projects []string
	for n := range native.MarkProjectsMax {
		projects = append(projects, fmt.Sprintf("ABCDEFGH%02d", n))
	}
	id, scope, err := rolelease.NewHolderScope(session, strings.Repeat(`"`, rolelease.MaxContextScopeBytes), false, projects)
	if err != nil {
		panic(err)
	}
	return id, scope
}

func undecidedAt(lease rolelease.Lease, sequence uint64, loss bool) rolelease.Lease {
	lease.Undecided = &rolelease.Undecided{StreamID: leaseStream, Sequence: sequence, PossibleLoss: loss}
	return lease
}

func largestLease(projects int) rolelease.Lease {
	role := longestRoleKey()
	escaped := strings.Repeat(`"`, 1024)
	session := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	instance := strings.Repeat(`\`, native.PresenceClientInstanceIDMaxBytes)
	maxPos := rolelease.StreamPosition{StreamID: leaseStream, Sequence: rolelease.MaxCounter}
	late := rolelease.RecordTime(time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC))
	pair := leasetest.Pair(rolelease.MaxGeneration, rolelease.CountsPerGeneration-1)
	recovery := rolelease.RecoveryRef{Generation: rolelease.MaxGeneration, RecoveryID: strings.Repeat(`"`, rolelease.MaxRecoveryIDBytes)}
	push, scope := largestContext(session)
	var owed []rolelease.OwedLink
	for n := range rolelease.MaxOwedLinks {
		owed = append(owed, rolelease.OwedLink{Successor: session, Predecessor: fmt.Sprintf("%02d%s", n, session[2:]), ClaimedAt: late})
	}
	lease := rolelease.Lease{Generation: rolelease.MaxGeneration, Role: role, Active: &rolelease.Active{
		Holder: &rolelease.Holder{
			Session: session, ClientInstanceID: instance, LivePushContext: push, Context: &scope,
			ClaimedAt: late, HandBack: &rolelease.HandBack{AgeBase: late},
		},
		Pair: pair, Side: rolelease.SideRoleService, SideSeq: rolelease.MaxCounter,
		AdapterCut:         &rolelease.AdapterCut{Barrier: maxPos},
		LegacyConservative: true,
		PendingBoundary:    &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryCaptured, Captured: &maxPos},
		PendingImport: &rolelease.ImportDescriptor{
			ActivationID: leaseNonce, Boundary: maxPos, LegacyBase: rolelease.LegacyBase{Revision: rolelease.MaxCounter, Absent: true}, ScanID: leaseScan, Recovery: &recovery,
		},
		Recovered:      &recovery,
		SweepWatermark: &maxPos,
		OwedLinks:      owed,
		Projects:       map[string]rolelease.ProjectState{},
	}}
	for i := range projects {
		project := "ABCDEFGHI" + string(rune('J'+i))
		lease.Active.Projects[project] = rolelease.ProjectState{
			Handled: rolelease.MaxCounter, Floor: rolelease.MaxCounter, StreamID: leaseStream,
			ExposedThrough: rolelease.MaxCounter, UncertainThrough: rolelease.MaxCounter,
			Owner: &rolelease.InputOwner{
				Session: session, ClientInstanceID: instance, Pair: pair, AttemptID: escaped, PublicationID: escaped,
				Role: role, Project: project, StreamID: leaseStream, Sequence: rolelease.MaxCounter,
			},
			Pending: &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
				PublicationID: escaped, Digest: recDigest, IDHash: recDigest, StreamID: leaseStream, Subject: leaseMailbox(project, strings.TrimPrefix(role, "ABCDEFGHIJ.")),
				Sequence: rolelease.MaxCounter, Reason: escaped, Nonce: leaseNonce, Holder: session, Pair: pair, Evidence: maxPos,
			}},
			Retention: &rolelease.RetentionDescriptor{
				From: rolelease.MaxCounter - 1, Through: rolelease.MaxCounter, StreamID: leaseStream,
				RangeID: leaseRange(project, strings.TrimPrefix(role, "ABCDEFGHIJ."), rolelease.MaxCounter-1, rolelease.MaxCounter),
			},
		}
	}
	return lease
}

type leaseFixture struct {
	name  string
	lease rolelease.Lease
}

func leaseFixtures() []leaseFixture {
	vacantFirst := rolelease.Lease{Generation: 1, Role: "reviewer", Active: &rolelease.Active{
		Pair: leasetest.Pair(1, 0), Side: rolelease.SideListener, Projects: map[string]rolelease.ProjectState{},
	}}
	emptyID := everyMemberLease()
	emptyID.Active.Holder.ClientInstanceID = ""
	emptyID.Active.Holder.HandBack = nil
	owner := *emptyID.Active.Projects["PROJ"].Owner
	owner.ClientInstanceID = ""
	project := emptyID.Active.Projects["PROJ"]
	project.Owner = &owner
	emptyID.Active.Projects = map[string]rolelease.ProjectState{"PROJ": project}

	released := everyMemberLease()
	released.Active.Holder = nil
	released.Active.Pair = leasetest.Pair(7, 42)
	kept := released.Active.Projects["PROJ"]
	kept.Owner = nil
	kept.UncertainThrough = 530
	released.Active.Projects = map[string]rolelease.ProjectState{"PROJ": kept}
	released.Active.SweepWatermark = nil

	gateClosed := everyMemberLease()
	gateClosed.Active.PendingBoundary = &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryGateClosed}
	gateClosed.Active.Side, gateClosed.Active.SideSeq, gateClosed.Active.AdapterCut = rolelease.SideListener, 0, nil
	drained := everyMemberLease()
	drained.Active.PendingBoundary = &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryDrained}
	drained.Active.PendingImport = nil

	copyless := everyMemberLease()
	lost := copyless.Active.Projects["PROJ"]
	lost.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
		PublicationID: "pub-old", Digest: recDigest, IDHash: recDigest, Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: leaseStream,
	}}
	copyless.Active.Projects["PROJ"] = lost

	evidenced := everyMemberLease()
	other := evidenced.Active.Projects["OTHER"]
	refusal := *other.Pending.Refusal
	refusal.Evidence = rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 5}
	other.Pending = &rolelease.PendingSlot{Refusal: &refusal}
	evidenced.Active.Projects["OTHER"] = other

	holderless := everyMemberLease()
	unknown := holderless.Active.Projects["OTHER"]
	facts := *unknown.Pending.Refusal
	facts.Reason, facts.Holder, facts.Pair = "", "", rolelease.Pair{}
	unknown.Pending = &rolelease.PendingSlot{Refusal: &facts}
	holderless.Active.Projects["OTHER"] = unknown

	refusedEarlier := everyMemberLease()
	past := refusedEarlier.Active.Projects["OTHER"]
	earlier := *past.Pending.Refusal
	earlier.Pair = leasetest.Pair(6, 40)
	past.Pending = &rolelease.PendingSlot{Refusal: &earlier}
	refusedEarlier.Active.Projects["OTHER"] = past

	moved := everyMemberLease()
	moved.Active.Holder.LivePushContext, moved.Active.Holder.Context, moved.Active.Holder.HandBack = rolelease.UnknownContext, nil, nil
	moved.Active.PendingImport.Recovery, moved.Active.Recovered = nil, nil
	guarding := func(phase rolelease.ActivationPhase) rolelease.Lease {
		return rolelease.Lease{Generation: 7, Role: "PROJ.reviewer", Activating: &rolelease.Activating{
			ActivationID: leaseNonce, Phase: phase, GuardedAt: leaseTime(30), Recovery: &rolelease.RecoveryRef{Generation: 7, RecoveryID: "advance-7"},
		}}
	}

	return []leaseFixture{
		{"activating prepared by the operator", rolelease.Lease{Generation: 7, Role: "PROJ.reviewer", Activating: &rolelease.Activating{
			ActivationID: leaseNonce, Deadline: leaseTime(30), Mover: rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
		}}},
		{"activating quiesced by a first use with the listener drain", rolelease.Lease{Generation: 7, Role: "PROJ.reviewer", Activating: quiescedActivating("drain")}},
		{"activating quiesced by the operator with no-writer evidence", rolelease.Lease{Generation: 7, Role: "PROJ.reviewer", Activating: quiescedActivating("no-writer")}},
		{leaseGuard, guarding(rolelease.PhaseGuard)},
		{leaseDecided, guarding(rolelease.PhaseUnleased)},
		{"active vacant at the first pair", vacantFirst},
		{"active held with every member", everyMemberLease()},
		{"active held by an empty-id process", emptyID},
		{leaseUnknownPush, moved},
		{"active vacant after a release keeps its evidence", released},
		{"active with a pending boundary whose gate closed", gateClosed},
		{"active with a pending boundary whose issuers drained", drained},
		{"active with the lost notice of a record with no copy", copyless},
		{leaseEvidenced, evidenced},
		{"active with a recipient refusal whose holder no surviving write names", holderless},
		{"active with a recipient refusal by a holder of an earlier generation", refusedEarlier},
		{"active with every member under an undecided mark", undecidedAt(everyMemberLease(), 512, true)},
		{leaseBareMark, undecidedAt(rolelease.Lease{Generation: 7, Role: "PROJ.reviewer"}, 512, false)},
		{"largest undecided mark alone", undecidedAt(rolelease.Lease{Generation: rolelease.MaxGeneration, Role: longestRoleKey()}, rolelease.MaxCounter, false)},
		{"largest active lease with one project", largestLease(1)},
		{"largest active lease with two projects", largestLease(2)},
	}
}

type leaseMalformation struct {
	name, base string
	edit       func(t testing.TB, value []byte) []byte
}

const (
	leaseEveryMember = "active held with every member"
	leaseEvidenced   = "active with a recipient refusal that a recovery evidenced"
	leaseGuard       = "a recovery's guard"
	leaseDecided     = "a recovery's guard decided for no lease"
	leaseBareMark    = "an undecided mark alone"
	leaseUnknownPush = "active held since a first move whose old claim named no context"
	leaseOverMax     = 9007199254740992
)

func leaseMalformations() []leaseMalformation {
	set := func(pointer string, member any) func(testing.TB, []byte) []byte {
		return func(t testing.TB, value []byte) []byte { return setLeaseMember(t, value, pointer, member) }
	}
	drop := func(pointer string) func(testing.TB, []byte) []byte {
		return func(t testing.TB, value []byte) []byte { return dropLeaseMember(t, value, pointer) }
	}
	raw := func(text string) func(testing.TB, []byte) []byte {
		return func(testing.TB, []byte) []byte { return []byte(text) }
	}
	const (
		everyMember = leaseEveryMember
		prepared    = "activating prepared by the operator"
		drainArm    = "activating quiesced by a first use with the listener drain"
		guard       = leaseGuard
		decided     = leaseDecided
		overMax     = leaseOverMax
	)
	project := "/active/projects/PROJ"
	owner := project + "/owner"
	notice := project + "/pending/notice"
	refusal := "/active/projects/OTHER/pending/refusal"
	const (
		bare        = leaseBareMark
		unknownPush = leaseUnknownPush
		context     = "/active/holder/context"
		noted       = "2026-12-24T09:00:01.123456789Z"
	)
	mark := map[string]any{"stream_id": leaseStream, "sequence": 512, "possible_loss": false}
	owes := func(successor, predecessor string) map[string]any {
		return map[string]any{"successor": successor, "predecessor": predecessor, "claimed_at": noted}
	}
	var tooManyOwed []any
	for n := range rolelease.MaxOwedLinks + 1 {
		tooManyOwed = append(tooManyOwed, owes("ses-holder", fmt.Sprintf("ses-%d", n)))
	}
	rescoped := func(scope string, projects []string) func(testing.TB, []byte) []byte {
		return func(t testing.TB, value []byte) []byte {
			id, err := native.ContextID("ses-holder", scope, false, projects)
			if err != nil {
				t.Fatal(err)
			}
			value = setLeaseMember(t, value, "/active/holder/live_push_context", id)
			return setLeaseMember(t, value, context, map[string]any{"scope": scope, "read_only": false, "projects": projects})
		}
	}
	var tooManyProjects []string
	for n := range native.MarkProjectsMax + 1 {
		tooManyProjects = append(tooManyProjects, fmt.Sprintf("P%02d", n))
	}
	return []leaseMalformation{
		{"an empty value", everyMember, raw("")},
		{"a value that is not JSON", everyMember, raw("lease")},
		{"a JSON value that is not an object", everyMember, raw(`["lease"]`)},
		{"text after the value", everyMember, func(t testing.TB, v []byte) []byte { return append(v, " {}"...) }},
		{"a null member", everyMember, set("/active/holder", nil)},
		{"a repeated member", everyMember, func(t testing.TB, v []byte) []byte { return append([]byte(`{"generation":7,`), v[1:]...) }},
		{"an unknown member", everyMember, set("/x_unknown", 1)},
		{"an unknown member in a project", everyMember, set(project+"/x_unknown", 1)},
		{"an unknown variant", everyMember, func(t testing.TB, v []byte) []byte {
			return setLeaseMember(t, dropLeaseMember(t, v, "/active"), "/retired", map[string]any{})
		}},
		{"no variant", everyMember, drop("/active")},
		{"both variants", everyMember, set("/activating", map[string]any{"activation_id": leaseNonce, "deadline": "2026-12-24T09:00:30.123456789Z", "mover": "operator", "phase": "prepared"})},
		{"Activating fields in an Active lease", everyMember, set("/active/phase", "prepared")},
		{"a missing generation", everyMember, drop("/generation")},
		{"a missing role", everyMember, drop("/role")},
		{"a missing holder epoch", everyMember, drop("/active/holder_epoch")},
		{"a missing holder generation", everyMember, drop("/active/holder_generation")},
		{"a missing side", everyMember, drop("/active/side")},
		{"a missing side sequence", everyMember, drop("/active/side_seq")},
		{"a missing legacy conservatism", everyMember, drop("/active/legacy_conservative")},
		{"a missing projects member", everyMember, drop("/active/projects")},
		{"a missing handled position", everyMember, drop(project + "/handled")},
		{"a missing expiry floor", everyMember, drop(project + "/floor")},
		{"a missing exposure stream identity", everyMember, drop(project + "/stream_id")},
		{"a missing E", everyMember, drop(project + "/exposed_through")},
		{"a missing K", everyMember, drop(project + "/uncertain_through")},
		{"a missing claimed_at", everyMember, drop("/active/holder/claimed_at")},
		{"a missing live-push context", everyMember, drop("/active/holder/live_push_context")},
		{"a missing client_instance_id", everyMember, drop("/active/holder/client_instance_id")},
		{"a hand-back mark with no age base", everyMember, drop("/active/holder/hand_back/age_base")},
		{"a missing owner attempt id", everyMember, drop(owner + "/attempt_id")},
		{"a missing owner sequence", everyMember, drop(owner + "/sequence")},
		{"a missing pending nonce", everyMember, drop(notice + "/nonce")},
		{"a missing pending evidence stream", everyMember, drop(notice + "/evidence_stream_id")},
		{"a missing pending read state", everyMember, drop(notice + "/read_state")},
		{"a missing descriptor range identity", everyMember, drop(project + "/retention/range_id")},
		{"a missing descriptor through", everyMember, drop(project + "/retention/through")},
		{"a missing import scan id", everyMember, drop("/active/pending_import/scan_id")},
		{"a missing cut barrier", everyMember, drop("/active/adapter_cut/barrier")},
		{"a holder epoch below its generation's range", everyMember, set("/active/holder_epoch", leasetest.Count(7, 0)-1)},
		{"a holder epoch above its generation's range", everyMember, set("/active/holder_epoch", leasetest.Count(8, 0))},
		{"a handled position above 2^53-1", everyMember, set(project+"/handled", overMax)},
		{"an expiry floor above 2^53-1", everyMember, set(project+"/floor", overMax)},
		{"an E above 2^53-1", everyMember, set(project+"/exposed_through", overMax)},
		{"a K above 2^53-1", everyMember, set(project+"/uncertain_through", overMax)},
		{"a side sequence above 2^53-1", everyMember, set("/active/side_seq", overMax)},
		{"a pending sequence above 2^53-1", everyMember, set(notice+"/sequence", overMax)},
		{"a descriptor through above 2^53-1", everyMember, set(project+"/retention/through", overMax)},
		{"a cut barrier above 2^53-1", everyMember, set("/active/adapter_cut/barrier/sequence", overMax)},
		{"a negative expiry floor", everyMember, set(project+"/floor", -1)},
		{"a fractional expiry floor", everyMember, set(project+"/floor", 1.5)},
		{"an expiry floor as text", everyMember, set(project+"/floor", "505")},
		{"a value naming another generation than its key", everyMember, set("/generation", 8)},
		{"a value naming another role than its key", everyMember, set("/role", "PROJ.other")},
		{"a holder generation above the key's generation", everyMember, set("/active/holder_generation", 8)},
		{"a holder generation below the key's generation", everyMember, set("/active/holder_generation", 6)},
		{"a holder generation of 0", everyMember, set("/active/holder_generation", 0)},
		{"a side of no adapter", everyMember, set("/active/side", "both")},
		{"a side sequence with no adapter cut", everyMember, drop("/active/adapter_cut")},
		{"an adapter cut at side sequence 0", everyMember, set("/active/side_seq", 0)},
		{"a pending boundary without legacy conservatism", everyMember, set("/active/legacy_conservative", false)},
		{"a captured boundary with no L", everyMember, drop("/active/pending_boundary/captured")},
		{"a boundary of an unknown phase", everyMember, set("/active/pending_boundary/phase", "open")},
		{"a boundary with a short id", everyMember, set("/active/pending_boundary/id", "0123")},
		{"a descriptor whose interval is empty", everyMember, set(project+"/retention/from", 480)},
		{"a descriptor with an uppercase range identity", everyMember, set(project+"/retention/range_id", strings.ToUpper(leaseRange("PROJ", "reviewer", 400, 480)))},
		{"a descriptor with the range identity of another interval", everyMember, set(project+"/retention/range_id", leaseRange("PROJ", "reviewer", 400, 481))},
		{"a descriptor with the range identity of another project's mailbox", everyMember, set(project+"/retention/range_id", leaseRange("OTHER", "reviewer", 400, 480))},
		{"a descriptor with the range identity of another stream history", everyMember, set(project+"/retention/range_id", leaseRangeIn(leaseStream2, "PROJ", "reviewer", 400, 480))},
		{"a descriptor with a short stream identity", everyMember, set(project+"/retention/stream_id", "0011")},
		{"an owner of another session than the holder", everyMember, set(owner+"/session", "ses-other")},
		{"an owner at another pair", everyMember, set(owner+"/holder_epoch", leasetest.Count(7, 40))},
		{"an owner of another role", everyMember, set(owner+"/role", "PROJ.other")},
		{"an owner of another project", everyMember, set(owner+"/project", "OTHER")},
		{"an owner of another stream history", everyMember, set(owner+"/stream_id", leaseStream2)},
		{"an owner above E", everyMember, set(owner+"/sequence", 531)},
		{"an owner at sequence 0", everyMember, set(owner+"/sequence", 0)},
		{"an owner with an empty publication id", everyMember, set(owner+"/publication_id", "")},
		{"an owner on a vacant lease", everyMember, drop("/active/holder")},
		{"a pending slot with both a notice and a refusal", everyMember, set(project+"/pending/refusal", map[string]any{
			"publication_id": "pub-9", "sequence": 4, "reason": "no", "nonce": leaseNonce, "holder": "ses-holder", "holder_generation": 7, "holder_epoch": leasetest.Count(7, 41),
		})},
		{"an empty pending slot", everyMember, set(project+"/pending", map[string]any{})},
		{"a pending notice of an unknown reason", everyMember, set(notice+"/reason", "late")},
		{"a pending notice of an unknown read state", everyMember, set(notice+"/read_state", "read")},
		{"a pending notice with an uppercase nonce", everyMember, set(notice+"/nonce", strings.ToUpper(leaseNonce))},
		{"a pending notice with no publication id", everyMember, set(notice+"/publication_id", "")},
		{"a pending notice at sequence 0", everyMember, set(notice+"/sequence", 0)},
		{"a lost notice with no sequence and known unread", everyMember, func(t testing.TB, v []byte) []byte {
			return set(notice+"/read_state", "unread")(t, set(notice+"/reason", "lost")(t, set(notice+"/sequence", 0)(t, v)))
		}},
		{"a pending notice with no publication digest", everyMember, drop(notice + "/publication_digest")},
		{"a pending notice whose publication digest is uppercase", everyMember, set(notice+"/publication_digest", strings.ToUpper(recDigest))},
		{"a pending notice with no id-hash", everyMember, drop(notice + "/id_hash")},
		{"a pending notice whose id-hash is short", everyMember, set(notice+"/id_hash", recDigest[:63])},
		{"a pending refusal with no publication digest", everyMember, drop(refusal + "/publication_digest")},
		{"a pending refusal with no id-hash", everyMember, drop(refusal + "/id_hash")},
		{"a pending refusal with no reason", everyMember, set("/active/projects/OTHER/pending/refusal/reason", "")},
		{"a pending refusal with a short nonce", everyMember, set("/active/projects/OTHER/pending/refusal/nonce", "0f1e")},
		{"a pending refusal with no holder", everyMember, drop("/active/projects/OTHER/pending/refusal/holder")},
		{"a pending refusal whose holder is not a session id", everyMember, set("/active/projects/OTHER/pending/refusal/holder", "ses earlier")},
		{"a pending refusal with no pair", everyMember, drop("/active/projects/OTHER/pending/refusal/holder_epoch")},
		{"a pending refusal at holder generation 0", everyMember, set("/active/projects/OTHER/pending/refusal/holder_generation", 0)},
		{"a pending refusal above the key's generation", everyMember, func(t testing.TB, v []byte) []byte {
			return set(refusal+"/holder_generation", 8)(t, set(refusal+"/holder_epoch", leasetest.Count(8, 1))(t, v))
		}},
		{"a pending refusal above the lease's pair", everyMember, set("/active/projects/OTHER/pending/refusal/holder_epoch", leasetest.Count(7, 42))},
		{"a pending refusal of an earlier generation with a count of the lease's", everyMember, set(refusal+"/holder_generation", 6)},
		{"a pending refusal with a count of an earlier generation", everyMember, set(refusal+"/holder_epoch", leasetest.Count(6, 40))},
		{"a pending refusal with no stream identity", everyMember, drop(refusal + "/stream_id")},
		{"a pending refusal whose stream identity is uppercase", everyMember, set(refusal+"/stream_id", strings.ToUpper(leaseStream))},
		{"a pending refusal with no subject", everyMember, drop(refusal + "/subject")},
		{"a pending refusal whose subject is another project's mailbox", everyMember, set(refusal+"/subject", leaseMailbox("PROJ", "reviewer"))},
		{"a pending refusal with no sequence", everyMember, drop(refusal + "/sequence")},
		{"an evidenced pending refusal with no stream identity", leaseEvidenced, drop(refusal + "/stream_id")},
		{"an evidenced pending refusal with no subject", leaseEvidenced, drop(refusal + "/subject")},
		{"an evidenced pending refusal with no sequence", leaseEvidenced, drop(refusal + "/sequence")},
		{"a pending refusal with evidence at sequence 0", everyMember, set("/active/projects/OTHER/pending/refusal/evidence", map[string]any{"stream_id": leaseStream, "sequence": 0})},
		{"a pending refusal with evidence of no stream identity", everyMember, set("/active/projects/OTHER/pending/refusal/evidence", map[string]any{"stream_id": "", "sequence": 5})},
		{"a time that is not UTC", everyMember, set("/active/holder/claimed_at", "2026-12-24T10:00:01.123456789+01:00")},
		{"a time with six fraction digits", everyMember, set("/active/holder/claimed_at", "2026-12-24T09:00:01.123456Z")},
		{"a time with a comma before its fraction", everyMember, set("/active/holder/claimed_at", "2026-12-24T09:00:01,123456789Z")},
		{"a time with a one-digit hour", everyMember, set("/active/holder/claimed_at", "2026-12-24T9:00:01.123456789Z")},
		{"a live-push context that is not a context id", everyMember, set("/active/holder/live_push_context", "ctx")},
		{"an empty live-push context", everyMember, set("/active/holder/live_push_context", "")},
		{"a holder session that is not a session id", everyMember, set("/active/holder/session", "ses holder")},
		{"a client_instance_id with a control character", everyMember, set("/active/holder/client_instance_id", "proc\u0007")},
		{"a project that is not a project key", everyMember, func(t testing.TB, v []byte) []byte {
			return editLeaseJSON(t, v, func(doc map[string]any) {
				projects := doc["active"].(map[string]any)["projects"].(map[string]any)
				projects["proj"] = projects["_"]
			})
		}},
		{"an import with an uppercase activation id", everyMember, set("/active/pending_import/activation_id", strings.ToUpper(leaseNonce))},
		{"an import with a short boundary stream", everyMember, set("/active/pending_import/boundary/stream_id", "00")},
		{"an activating lease with an uppercase activation id", prepared, set("/activating/activation_id", strings.ToUpper(leaseNonce))},
		{"an activating lease with no deadline", prepared, drop("/activating/deadline")},
		{"an activating lease of an unknown mover", prepared, set("/activating/mover", "someone")},
		{"an activating lease of an unknown phase", prepared, set("/activating/phase", "committed")},
		{"a prepared lease with quiescence facts", prepared, set("/activating/quiesced", map[string]any{
			"boundary":       map[string]any{"stream_id": leaseStream2, "sequence": 77},
			"legacy_base":    map[string]any{"revision": 12, "absent": false},
			"fence_ack":      map[string]any{"stream_id": leaseStream2, "sequence": 80},
			"listener_drain": map[string]any{"drain_answer": 44},
		})},
		{"a quiesced lease with no quiescence facts", drainArm, drop("/activating/quiesced")},
		{"a quiesced lease with both kinds of evidence", drainArm, set("/activating/quiesced/no_writer", map[string]any{"legacy_role_route": false, "rounds_certified": true})},
		{"a quiesced lease with no evidence", drainArm, drop("/activating/quiesced/listener_drain")},
		{"a quiesced lease without the fence acknowledgement", drainArm, drop("/activating/quiesced/fence_ack")},
		{"a quiesced lease without its boundary", drainArm, drop("/activating/quiesced/boundary")},
		{"a quiesced lease without its legacy-base reference", drainArm, drop("/activating/quiesced/legacy_base")},
		{"a quiesced lease whose drain answer is above 2^53-1", drainArm, set("/activating/quiesced/listener_drain/drain_answer", overMax)},
		{"a guard that names no recovery", guard, drop("/activating/recovery")},
		{"a guard of a recovery into another generation", guard, set("/activating/recovery/generation", 6)},
		{"a guard whose recovery has no id", guard, set("/activating/recovery/recovery_id", "")},
		{"a guard whose recovery id is over its bound", guard, set("/activating/recovery/recovery_id", strings.Repeat("r", rolelease.MaxRecoveryIDBytes+1))},
		{"a guard whose recovery id holds a control character", guard, set("/activating/recovery/recovery_id", "advance\n8")},
		{"a guard with no time", guard, drop("/activating/guarded_at")},
		{"an undecided mark beside an Activating value", guard, set("/undecided", mark)},
		{"an undecided mark with no stream identity", bare, drop("/undecided/stream_id")},
		{"an undecided mark with no sequence", bare, drop("/undecided/sequence")},
		{"an undecided mark that does not say whether a record can be lost", bare, drop("/undecided/possible_loss")},
		{"an undecided mark of sequence 0", bare, set("/undecided/sequence", 0)},
		{"an undecided mark above 2^53-1", bare, set("/undecided/sequence", overMax)},
		{"an undecided mark of a short stream identity", bare, set("/undecided/stream_id", "0011")},
		{"an undecided mark whose possible loss is a text", bare, set("/undecided/possible_loss", "false")},
		{"an undecided mark with another member", bare, set("/undecided/role", "PROJ.reviewer")},
		{"a null undecided mark", everyMember, set("/undecided", nil)},
		{"a bare mark that names a holder's pair", bare, set("/holder_epoch", 1)},
		{"a context that names no scope", everyMember, drop(context)},
		{"an unknown context with a scope", unknownPush, set(context, map[string]any{"scope": "named", "read_only": false, "projects": []any{}})},
		{"a context with no scope text", everyMember, drop(context + "/scope")},
		{"a context with no read-only flag", everyMember, drop(context + "/read_only")},
		{"a context with no projects", everyMember, drop(context + "/projects")},
		{"a context with another member", everyMember, set(context+"/visibility", "public")},
		{"a context whose scope is not its id's", everyMember, set(context+"/scope", "public")},
		{"a context whose read-only flag is not its id's", everyMember, set(context+"/read_only", true)},
		{"a context whose projects are not its id's", everyMember, set(context+"/projects", []any{"PROJ"})},
		{"a context whose projects are out of order", everyMember, set(context+"/projects", []any{"PROJ", "OTHER"})},
		{"a context that names a project twice", everyMember, set(context+"/projects", []any{"OTHER", "OTHER", "PROJ"})},
		{"a context that names no project key", everyMember, rescoped("named", []string{"OTHER", "PROJ", "_"})},
		{"a context of more projects than its bound", everyMember, rescoped("named", tooManyProjects)},
		{"a context whose scope text is past its bound", everyMember, rescoped(strings.Repeat("s", rolelease.MaxContextScopeBytes+1), []string{})},
		{"an empty list of owed links", everyMember, set("/active/owed_links", []any{})},
		{"an owed link with no predecessor", everyMember, set("/active/owed_links", []any{map[string]any{"successor": "ses-a", "claimed_at": noted}})},
		{"an owed link with no successor", everyMember, set("/active/owed_links", []any{map[string]any{"predecessor": "ses-a", "claimed_at": noted}})},
		{"an owed link with no time", everyMember, set("/active/owed_links", []any{map[string]any{"successor": "ses-a", "predecessor": "ses-b"}})},
		{"an owed link with another member", everyMember, set("/active/owed_links", []any{map[string]any{"successor": "ses-a", "predecessor": "ses-b", "claimed_at": noted, "end": noted}})},
		{"an owed link of a session to itself", everyMember, set("/active/owed_links", []any{owes("ses-a", "ses-a")})},
		{"an owed link of no session", everyMember, set("/active/owed_links", []any{owes("ses.a", "ses-b")})},
		{"an owed link noted twice for one claim", everyMember, set("/active/owed_links", []any{owes("ses-a", "ses-b"), owes("ses-a", "ses-b")})},
		{"more owed links than the bound", everyMember, set("/active/owed_links", tooManyOwed)},
		{"a guard with a mover", guard, set("/activating/mover", "operator")},
		{"a decided guard with a deadline", decided, set("/activating/deadline", "2026-12-24T09:00:01.123456789Z")},
		{"a decided guard that names no recovery", decided, drop("/activating/recovery")},
		{"a guard whose recovery does not say what it kept", guard, drop("/activating/recovery/kept")},
		{"a prepared lease that names a recovery", prepared, set("/activating/recovery", map[string]any{"generation": 7, "recovery_id": "advance-7", "kept": false})},
		{"a prepared lease with a guard's time", prepared, set("/activating/guarded_at", "2026-12-24T09:00:01.123456789Z")},
		{"an import of a recovery into a later generation", everyMember, set("/active/pending_import/recovery/generation", 8)},
		{"an import whose recovery has no generation", everyMember, drop("/active/pending_import/recovery/generation")},
		{"an import whose recovery id is empty", everyMember, set("/active/pending_import/recovery/recovery_id", "")},
		{"a completed recovery into generation 0", everyMember, set("/active/recovered/generation", 0)},
		{"a completed recovery into a later generation", everyMember, set("/active/recovered/generation", 8)},
		{"a completed recovery with no id", everyMember, drop("/active/recovered/recovery_id")},
		{"an active lease that names a recovery as a guard does", everyMember, set("/active/recovery", map[string]any{"generation": 7, "recovery_id": "advance-7", "kept": false})},
	}
}

func generatedLeaseVectors(t testing.TB) leaseVectorFile {
	t.Helper()
	var file leaseVectorFile
	encoded := map[string][]byte{}
	for _, f := range leaseFixtures() {
		key, err := f.lease.Key()
		if err != nil {
			t.Fatalf("%s: %v", f.name, err)
		}
		value, err := rolelease.EncodeLease(f.lease)
		if err != nil {
			t.Fatalf("%s does not encode: %v", f.name, err)
		}
		encoded[f.name] = value
		file.Valid = append(file.Valid, leaseVector{Name: f.name, Key: key, Value: string(value)})
	}
	for _, m := range leaseMalformations() {
		base := everyMemberLease()
		for _, f := range leaseFixtures() {
			if f.name == m.base {
				base = f.lease
			}
		}
		key, _ := base.Key()
		file.Malformed = append(file.Malformed, leaseVector{Name: m.name, Key: key, Value: string(m.edit(t, encoded[m.base]))})
	}
	one, two := encoded["largest active lease with one project"], encoded["largest active lease with two projects"]
	file.Sizes = []leaseSize{
		{Name: "largest active lease with one project", Bytes: len(one)},
		{Name: "each further project of the largest lease", Bytes: len(two) - len(one)},
	}
	file.Sizes = append(file.Sizes, leaseEvidenceSizes(t)...)
	longest, _ := largestLease(1).Key()
	file.LongestKeys = []leaseVector{{Name: "longest lease key", Key: longest, Value: ""}}
	return file
}

func leaseEvidenceSizes(t testing.TB) []leaseSize {
	t.Helper()
	const project = "ABCDEFGHIJ"
	at := "/active/projects/" + project
	encode := func(lease rolelease.Lease) []byte {
		value, err := rolelease.EncodeLease(lease)
		if err != nil {
			t.Fatalf("the sizing lease does not encode: %v", err)
		}
		return value
	}
	largest := encode(largestLease(1))
	noOwner, noBoundary := largestLease(1), largestLease(1)
	state := noOwner.Active.Projects[project]
	state.Owner = nil
	noOwner.Active.Projects[project] = state
	noBoundary.Active.PendingBoundary = nil
	noRecovery := largestLease(1)
	noRecovery.Active.PendingImport.Recovery, noRecovery.Active.Recovered = nil, nil
	noContext, owesNone := largestLease(1), largestLease(1)
	noContext.Active.Holder.LivePushContext, noContext.Active.Holder.Context = rolelease.UnknownContext, nil
	owesNone.Active.OwedLinks = nil

	claimable := largestLease(1)
	state = claimable.Active.Projects[project]
	state.Handled, state.Floor = rolelease.MaxCounter-3, rolelease.MaxCounter-3
	state.ExposedThrough, state.UncertainThrough = rolelease.MaxCounter-1, rolelease.MaxCounter-1
	state.Owner.Sequence = rolelease.MaxCounter - 1
	state.Pending.Refusal.Sequence = rolelease.MaxCounter - 2
	if state.Pending.Refusal.Evidence.Sequence > 0 {
		state.Pending.Refusal.Evidence.Sequence = rolelease.MaxCounter - 2
	}
	state.Retention = &rolelease.RetentionDescriptor{
		From: rolelease.MaxCounter - 5, Through: rolelease.MaxCounter - 4, StreamID: leaseStream,
		RangeID: leaseRange(project, strings.TrimPrefix(claimable.Role, project+"."), rolelease.MaxCounter-5, rolelease.MaxCounter-4),
	}
	claimable.Active.Projects[project] = state
	key, err := claimable.Key()
	if err != nil {
		t.Fatal(err)
	}
	read := func(lease rolelease.Lease) rolelease.LeaseRead {
		return rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: encode(lease), Revision: 9}}
	}
	h := claimable.Active.Holder
	scope, err := rolelease.ReadCaller{Projects: []string{project}}.Scope()
	if err != nil {
		t.Fatal(err)
	}
	binding := rolelease.InputBinding{
		AttemptID: strings.Repeat(`\`, 1024), PublicationID: strings.Repeat(`"`, 1024), Role: claimable.Role,
		Project: project, StreamID: leaseStream, Sequence: rolelease.MaxCounter,
	}
	stored, record, err := storedMail(claimable.Role, project, binding.PublicationID, binding.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := rolelease.DecideInputClaim(read(claimable), rolelease.InputClaimRequest{
		Session: h.Session, ClientInstanceID: h.ClientInstanceID, Pair: claimable.Active.Pair, Scope: scope, Binding: binding,
	}, &stored, &record)
	if err != nil || claim.Write == nil {
		t.Fatalf("the sizing input claim answers %q with no write: %v", claim.Outcome, err)
	}
	cleared, err := rolelease.DecideOwnerClear(read(*claim.Lease), *claim.Owner, rolelease.AttemptsJoined)
	if err != nil || cleared.Write == nil {
		t.Fatalf("the sizing owner clear answers %q with no write: %v", cleared.Outcome, err)
	}
	writeBytes := func(b *rolelease.Batch) int { return len(b.Ops[0].Key) + len(b.Ops[0].Value) }
	return []leaseSize{
		{Name: "E of a project at its maximum", Bytes: len(largest) - len(dropLeaseMember(t, largest, at+"/exposed_through"))},
		{Name: "K of a project at its maximum", Bytes: len(largest) - len(dropLeaseMember(t, largest, at+"/uncertain_through"))},
		{Name: "O of a project at its maximum", Bytes: len(largest) - len(encode(noOwner))},
		{Name: "the pending boundary at its maximum", Bytes: len(largest) - len(encode(noBoundary))},
		{Name: "the recovery references of the largest lease", Bytes: len(largest) - len(encode(noRecovery))},
		{Name: "the known context of the largest lease", Bytes: len(largest) - len(encode(noContext))},
		{Name: "the owed links of the largest lease", Bytes: len(largest) - len(encode(owesNone))},
		{Name: "the largest lease with one project under an undecided mark", Bytes: len(encode(undecidedAt(largestLease(1), rolelease.MaxCounter, false)))},
		{Name: "an input claim's write of the largest lease, key and value", Bytes: writeBytes(claim.Write)},
		{Name: "an owner clear's write of the largest lease, key and value", Bytes: writeBytes(cleared.Write)},
	}
}

func firstActiveLeaseVector(t testing.TB) (string, []byte) {
	t.Helper()
	for _, v := range generatedLeaseVectors(t).Valid {
		if v.Name == "active vacant at the first pair" {
			return v.Key, []byte(v.Value)
		}
	}
	t.Fatal("no first Active lease vector")
	return "", nil
}

func TestLeaseCodecRoundTripsEveryVariantAndRefusesMalformedValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		file := checkLeaseVectorFile(t, "lease_vectors.json", generatedLeaseVectors(t))
		fixtures := map[string]rolelease.Lease{}
		for _, f := range leaseFixtures() {
			fixtures[f.name] = f.lease
		}
		for _, v := range file.Valid {
			lease, err := rolelease.DecodeLease(v.Key, []byte(v.Value))
			if err != nil {
				t.Errorf("%s does not decode: %v", v.Name, err)
				continue
			}
			if !reflect.DeepEqual(lease, fixtures[v.Name]) {
				t.Errorf("%s decodes to %+v, not its fixture", v.Name, lease)
			}
			again, err := rolelease.EncodeLease(lease)
			if err != nil || string(again) != v.Value {
				t.Errorf("%s does not encode back to its own bytes: %v", v.Name, err)
			}
		}
		for _, v := range file.Malformed {
			lease, err := rolelease.DecodeLease(v.Key, []byte(v.Value))
			var refused *rolelease.DecodeError
			if !errors.As(err, &refused) || refused.Kind != rolelease.KindLease || !errors.Is(err, rolelease.ErrMalformed) {
				t.Errorf("%s: DecodeLease = %+v, %v; want a refusal of kind lease", v.Name, lease, err)
			}
			if lease.Active != nil || lease.Activating != nil || lease.Generation != 0 {
				t.Errorf("%s: the refusal still returns a lease %+v", v.Name, lease)
			}
		}

		largest, err := rolelease.EncodeLease(largestLease(1))
		if err != nil {
			t.Fatal(err)
		}
		two, err := rolelease.EncodeLease(largestLease(2))
		if err != nil {
			t.Fatal(err)
		}
		recorded := map[string]int{}
		for _, s := range file.Sizes {
			recorded[s.Name] = s.Bytes
		}
		if got := recorded["largest active lease with one project"]; got != len(largest) {
			t.Errorf("the recorded size of the largest lease is %d bytes; it encodes to %d", got, len(largest))
		}
		if got := recorded["each further project of the largest lease"]; got != len(two)-len(largest) {
			t.Errorf("the recorded size of a further project is %d bytes; it adds %d", got, len(two)-len(largest))
		}
		longest, _ := largestLease(1).Key()
		if len(file.LongestKeys) != 1 || file.LongestKeys[0].Key != longest {
			t.Errorf("the recorded longest lease key is not the %d-byte key of the longest role", len(longest))
		}
		for _, size := range leaseEvidenceSizes(t) {
			if got := recorded[size.Name]; got != size.Bytes {
				t.Errorf("the recorded size of %s is %d bytes; it encodes to %d", size.Name, got, size.Bytes)
			}
		}
		if _, err := rolelease.LeaseKey(rolelease.MaxGeneration, longestRoleKey()+"x"); err == nil {
			t.Errorf("a lease key one byte longer than the recorded longest one is accepted")
		}
	})
}

type sweepCodec struct {
	decode  func(key string, value []byte) (rolelease.Lease, error)
	encode  func(rolelease.Lease) ([]byte, error)
	sweep   func(a *rolelease.Active, streamID string) uint64
	claim   func(read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error)
	release func(read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error)
	cut     func(read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error)
	copy    func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error)
	receipt func(read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error)
}

func realSweepCodec() sweepCodec {
	presence := leasetest.NewPresence()
	return sweepCodec{
		decode: rolelease.DecodeLease,
		encode: rolelease.EncodeLease,
		sweep:  (*rolelease.Active).SweepWatermarkFor,
		claim: func(read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			return rolelease.DecideClaim(context.Background(), read, req, presence, leasetest.NoMarkOf(read), noSuspendRecord(read), rolelease.ProjectUnread, time.Time(leaseTime(40)), false)
		},
		release: func(read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
			return rolelease.DecideRelease(context.Background(), read, req, presence, noSuspendRecord(read))
		},
		cut:     rolelease.DecideAdapterCut,
		copy:    rcMoveCopy,
		receipt: rolelease.DecideReceipt,
	}
}

func leaseWatermarks(t testing.TB, batch *rolelease.Batch) []*rolelease.StreamPosition {
	if batch == nil {
		return nil
	}
	var marks []*rolelease.StreamPosition
	for _, op := range batch.Ops {
		if info, err := rolelease.ParseKey(op.Key); err != nil || info.Kind != rolelease.KindLease {
			continue
		}
		lease, err := rolelease.DecodeLease(op.Key, op.Value)
		if err != nil {
			t.Fatal(err)
		}
		marks = append(marks, lease.Active.SweepWatermark)
	}
	return marks
}

func dropLeaseWatermarks(t testing.TB, batch *rolelease.Batch) {
	if batch == nil {
		return
	}
	for i, op := range batch.Ops {
		if info, err := rolelease.ParseKey(op.Key); err == nil && info.Kind == rolelease.KindLease {
			batch.Ops[i].Value = dropLeaseMember(t, op.Value, "/active/sweep_watermark")
		}
	}
}

func sweepWatermarkFailures(t testing.TB, c sweepCodec) []string {
	var failed []string
	base := everyMemberLease()
	value, err := c.encode(base)
	if err != nil {
		t.Fatal(err)
	}

	lease, err := c.decode(leaseKey, value)
	if err != nil || lease.Active.SweepWatermark == nil || *lease.Active.SweepWatermark != *base.Active.SweepWatermark || c.sweep(lease.Active, leaseStream) != 500 {
		failed = append(failed, "a watermark round-trips with its stream identity")
	}

	without := everyMemberLease()
	without.Active.SweepWatermark = nil
	value, _ = c.encode(without)
	if lease, err := c.decode(leaseKey, value); err != nil || lease.Active.SweepWatermark != nil || c.sweep(lease.Active, leaseStream) != 0 {
		failed = append(failed, "a lease without the field reads the watermark as 0")
	}

	other := everyMemberLease()
	other.Active.SweepWatermark = &rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 900}
	value, _ = c.encode(other)
	if lease, err := c.decode(leaseKey, value); err != nil || c.sweep(lease.Active, leaseStream) != 0 || !reflect.DeepEqual(lease, other) {
		failed = append(failed, "a watermark of another stream identity reads as absent and leaves the other fields unchanged")
	}

	value, _ = c.encode(base)
	for _, bad := range []any{
		map[string]any{"stream_id": leaseStream},
		map[string]any{"sequence": 500},
		map[string]any{"stream_id": leaseStream, "sequence": 500, "extra": 1},
		map[string]any{"stream_id": leaseStream, "sequence": "500"},
		map[string]any{"stream_id": leaseStream, "sequence": leaseOverMax},
		map[string]any{"stream_id": "0011", "sequence": 500},
		"500",
		500,
		[]any{leaseStream, 500},
	} {
		if _, err := c.decode(leaseKey, setLeaseMember(t, value, "/active/sweep_watermark", bad)); !errors.Is(err, rolelease.ErrMalformed) {
			failed = append(failed, "a malformed watermark refuses")
			break
		}
	}

	value, _ = c.encode(base)
	rewritten, err := c.decode(leaseKey, value)
	kept := err == nil
	if kept {
		rewritten.Active.Holder.ClaimedAt = leaseTime(9)
		project := rewritten.Active.Projects["PROJ"]
		project.Handled++
		rewritten.Active.Projects["PROJ"] = project
		value, err = c.encode(rewritten)
		again, decodeErr := c.decode(leaseKey, value)
		kept = err == nil && decodeErr == nil && again.Active.SweepWatermark != nil && *again.Active.SweepWatermark == *base.Active.SweepWatermark
	}
	if !kept {
		failed = append(failed, "a rewrite of the lease's other fields keeps the watermark")
	}

	value, _ = c.encode(base)
	read := rolelease.LeaseRead{Key: leaseKey, Found: true, Entry: rolelease.Entry{Key: leaseKey, Value: value, Revision: 9}}
	keeps := func(row string, batch *rolelease.Batch, err error) {
		marks := leaseWatermarks(t, batch)
		if err != nil || len(marks) != 1 || marks[0] == nil || *marks[0] != *base.Active.SweepWatermark {
			failed = append(failed, row)
		}
	}
	a := base.Active
	claim, err := c.claim(read, claimIn(rolelease.ClaimRequest{Session: "ses-other", ClientInstanceID: "proc-2", Projects: []string{"PROJ"}, Mode: rolelease.ClaimHard, Coordinator: true}, 1))
	keeps("a claim keeps the watermark", claim.Write, err)
	release, err := c.release(read, rolelease.ReleaseRequest{Session: a.Holder.Session, ClientInstanceID: a.Holder.ClientInstanceID})
	keeps("a release keeps the watermark", release.Write, err)
	cut, err := c.cut(read, rolelease.CutRequest{Pair: a.Pair, Side: a.Side, SideSeq: a.SideSeq, To: rolelease.SideListener, Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 950}})
	keeps("an adapter cut keeps the watermark", cut.Write, err)
	from := base.Generation
	moving := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: from + 1, RecoveryID: "advance-8", State: rolelease.GenerationMoving, From: &from}, Token: "token-8"}
	plan, err := c.copy(moving, 1, rolelease.Listing{Entries: []rolelease.Entry{read.Entry}, LastSequence: 9}, time.Time(leaseTime(40)))
	var copied *rolelease.Batch
	if len(plan.Batches) == 1 {
		copied = &plan.Batches[0]
	}
	keeps("a generation copy keeps the watermark", copied, err)
	stored, record, err := storedMail(base.Role, "PROJ", "pub-520", 520)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := rolelease.ReadCaller{Projects: []string{"PROJ"}}.Scope()
	if err != nil {
		t.Fatal(err)
	}
	scan, err := rolelease.NewPrefixScan(base, "PROJ", stored.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	held, err := read.Record()
	if err != nil {
		t.Fatal(err)
	}
	if scan, err = rolelease.ScanPrefix(context.Background(), leasetest.NewBucket(rolelease.LeaseBucket, nil), held, leasetest.NewMailbox("ENVOY_MAILBOXES", leaseStream, nil), scan, 8); err != nil {
		t.Fatal(err)
	}
	receipt, err := c.receipt(read, rolelease.ReceiptRequest{
		Session: a.Holder.Session, ClientInstanceID: a.Holder.ClientInstanceID, Pair: a.Pair, Scope: scope,
		Project: "PROJ", PublicationID: stored.PublicationID, Sequence: stored.Sequence,
	}, rolelease.CopyEvidence{Stored: &stored, Record: &record}, scan)
	keeps("a receipt keeps the watermark", receipt.Write, err)
	return failed
}

func TestLeaseSweepWatermarkCodec(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		real := realSweepCodec()
		if failed := sweepWatermarkFailures(t, real); len(failed) > 0 {
			t.Fatalf("the codec fails the rows %q", failed)
		}

		malformedAsZero := real
		malformedAsZero.decode = func(key string, value []byte) (rolelease.Lease, error) {
			lease, err := rolelease.DecodeLease(key, value)
			if err != nil && bytes.Contains(value, []byte(`"sweep_watermark"`)) {
				return rolelease.DecodeLease(key, dropLeaseMember(t, value, "/active/sweep_watermark"))
			}
			return lease, err
		}
		otherAsCurrent := real
		otherAsCurrent.sweep = func(a *rolelease.Active, _ string) uint64 {
			if a.SweepWatermark == nil {
				return 0
			}
			return a.SweepWatermark.Sequence
		}
		dropOnWrite := real
		dropOnWrite.encode = func(lease rolelease.Lease) ([]byte, error) {
			if lease.Active != nil {
				active := *lease.Active
				active.SweepWatermark = nil
				lease.Active = &active
			}
			return rolelease.EncodeLease(lease)
		}
		dropInClaim := real
		dropInClaim.claim = func(read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			d, err := real.claim(read, req)
			dropLeaseWatermarks(t, d.Write)
			return d, err
		}
		dropInRelease := real
		dropInRelease.release = func(read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
			d, err := real.release(read, req)
			dropLeaseWatermarks(t, d.Write)
			return d, err
		}
		dropInCut := real
		dropInCut.cut = func(read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error) {
			d, err := real.cut(read, req)
			dropLeaseWatermarks(t, d.Write)
			return d, err
		}
		dropInCopy := real
		dropInCopy.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			plan, err := real.copy(copy, movingAck, listing, at)
			for i := range plan.Batches {
				dropLeaseWatermarks(t, &plan.Batches[i])
			}
			return plan, err
		}
		dropInReceipt := real
		dropInReceipt.receipt = func(read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := real.receipt(read, req, e, scan)
			dropLeaseWatermarks(t, d.Write)
			return d, err
		}
		for _, fault := range []struct {
			name, row string
			codec     sweepCodec
		}{
			{"read a malformed watermark as 0", "a malformed watermark refuses", malformedAsZero},
			{"read another identity's watermark as current", "a watermark of another stream identity reads as absent and leaves the other fields unchanged", otherAsCurrent},
			{"drop the watermark in a lifecycle write", "a rewrite of the lease's other fields keeps the watermark", dropOnWrite},
			{"drop the watermark in a claim", "a claim keeps the watermark", dropInClaim},
			{"drop the watermark in a release", "a release keeps the watermark", dropInRelease},
			{"drop the watermark in an adapter cut", "an adapter cut keeps the watermark", dropInCut},
			{"drop the watermark in a generation copy", "a generation copy keeps the watermark", dropInCopy},
			{"drop the watermark in a receipt", "a receipt keeps the watermark", dropInReceipt},
		} {
			failed := sweepWatermarkFailures(t, fault.codec)
			if !strings.Contains(strings.Join(failed, "\n"), fault.row) {
				t.Errorf("the fault %q passes the row %q; it fails %q", fault.name, fault.row, failed)
			}
		}
	})
}

type roomCheck struct {
	room   func(a *rolelease.Active) error
	encode func(lease rolelease.Lease) ([]byte, error)
}

func TestALeaseHoldsABoundedNumberOfOwedLinks(t *testing.T) {
	note := func(n int) rolelease.OwedLink {
		return rolelease.OwedLink{Successor: "ses-holder", Predecessor: fmt.Sprintf("ses-%d", n), ClaimedAt: leaseTime(n)}
	}
	owing := func(notes int) rolelease.Lease {
		lease := everyMemberLease()
		lease.Active.OwedLinks = nil
		for n := range notes {
			lease.Active.OwedLinks = append(lease.Active.OwedLinks, note(n))
		}
		return lease
	}
	rows := []recRow[roomCheck]{
		{"full-then-one-cleared-then-room", func(c roomCheck) error {
			lease := owing(rolelease.MaxOwedLinks)
			if _, err := c.encode(lease); err != nil {
				return fmt.Errorf("a lease with %d notes does not encode: %w", rolelease.MaxOwedLinks, err)
			}
			if err := c.room(lease.Active); !errors.Is(err, rolelease.ErrOwedLinksFull) {
				return fmt.Errorf("a full lease answers %v, want ErrOwedLinksFull", err)
			}
			lease.Active.OwedLinks = append(lease.Active.OwedLinks[1:], note(rolelease.MaxOwedLinks))
			if _, err := c.encode(lease); err != nil {
				return fmt.Errorf("with one note cleared the take's note does not encode: %w", err)
			}
			if err := c.room(owing(rolelease.MaxOwedLinks - 1).Active); err != nil {
				return fmt.Errorf("with one note cleared the lease has no room: %w", err)
			}
			return nil
		}},
		{"no-write-past-the-bound", func(c roomCheck) error {
			if value, err := c.encode(owing(rolelease.MaxOwedLinks + 1)); !errors.Is(err, rolelease.ErrOwedLinksFull) || value != nil {
				return fmt.Errorf("a lease with one note too many encodes to %d bytes, %v; want no value and ErrOwedLinksFull", len(value), err)
			}
			return nil
		}},
	}
	real := roomCheck{room: (*rolelease.Active).RoomForOwedLink, encode: rolelease.EncodeLease}
	recRunRows(t, real, rows, []recFault[roomCheck]{
		{"ask-only-the-codec", "full-then-one-cleared-then-room", roomCheck{encode: real.encode, room: func(a *rolelease.Active) error {
			_, err := rolelease.EncodeLease(rolelease.Lease{Generation: 7, Role: "PROJ.reviewer", Active: a})
			return err
		}}},
		{"drop-the-oldest-note-at-the-bound", "no-write-past-the-bound", roomCheck{room: real.room, encode: func(lease rolelease.Lease) ([]byte, error) {
			if owed := lease.Active.OwedLinks; len(owed) > rolelease.MaxOwedLinks {
				lease.Active.OwedLinks = owed[1:]
			}
			return rolelease.EncodeLease(lease)
		}}},
	})
}
