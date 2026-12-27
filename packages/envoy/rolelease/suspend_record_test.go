package rolelease_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const suspendKey = "suspended.ses_01holder"

func suspendedRole(session, role string, count uint64) rolelease.SuspendedRole {
	push, scope := leasetest.Context(session, recProject)
	return rolelease.SuspendedRole{Role: role, ClientInstanceID: "proc-1", Pair: leasetest.Pair(3, count), ClaimedAt: recNow, LivePushContext: push, Context: &scope}
}

func suspendForm(n uint64, roles ...rolelease.SuspendedRole) rolelease.SuspendForm {
	return rolelease.SuspendForm{Owner: "legion", BindingGeneration: 2, N: n, Roles: append([]rolelease.SuspendedRole{}, roles...)}
}

// suspendRecord is a record of recSession; a lost one has INFRA.reviewer vacated.
func suspendRecord(state rolelease.SuspendState, form rolelease.SuspendForm, last *rolelease.SuspendForm) rolelease.SuspendRecord {
	record := rolelease.SuspendRecord{Session: recSession, State: state, Form: form, Last: last, MadeAt: recNow}
	if state == rolelease.SuspendLost {
		record.Vacated = []string{recRole}
	}
	return record
}

func largestSuspendForm(session string, roles int) rolelease.SuspendForm {
	push, scope := largestContext(session)
	form := rolelease.SuspendForm{Owner: strings.Repeat("o", native.MarkOwnerMaxBytes), BindingGeneration: rolelease.MaxCounter, N: rolelease.MaxCounter}
	longest := longestRoleKey()
	for n := range roles {
		form.Roles = append(form.Roles, rolelease.SuspendedRole{
			Role: fmt.Sprintf("%s%03d", longest[:len(longest)-3], n), ClientInstanceID: strings.Repeat(`"`, native.PresenceClientInstanceIDMaxBytes),
			Pair: leasetest.Pair(rolelease.MaxGeneration, rolelease.CountsPerGeneration-1), ClaimedAt: recNow, LivePushContext: push, Context: &scope, Leaving: true,
		})
	}
	return form
}

type suspendReads struct {
	last func(rolelease.SuspendRecord) *rolelease.SuspendForm
	read func(rolelease.Listing) ([]rolelease.HeldSuspendRecord, error)
}

func TestASuspendRecordProvesOnlyItsLastCompleteForm(t *testing.T) {
	ctx := context.Background()
	readAll := func(listing rolelease.Listing) ([]rolelease.HeldSuspendRecord, error) {
		records, err := rolelease.ReadSuspendRecords(listing)
		if err != nil {
			return nil, err
		}
		return records.All()
	}
	real := suspendReads{last: rolelease.SuspendRecord.LastComplete, read: readAll}
	older, newer := suspendForm(4, suspendedRole(recSession, recRole, 1)), suspendForm(5)
	proves := func(record rolelease.SuspendRecord, n uint64) func(suspendReads) error {
		return func(r suspendReads) error {
			var got uint64
			if form := r.last(record); form != nil {
				got = form.N
			}
			if got != n {
				return fmt.Errorf("the %s record at N %d proves the form of N %d, want %d (0: none)", record.State, record.Form.N, got, n)
			}
			return nil
		}
	}
	bucket := func() *leasetest.Bucket {
		b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
		value, err := rolelease.EncodeSuspendRecord(suspendKey, suspendRecord(rolelease.SuspendComplete, older, nil))
		putValue(t, b, suspendKey, value, err)
		link, err := rolelease.EncodeSuccessionLink("link.ses_a.ses_b", rolelease.SuccessionLink{Successor: "ses_a", Predecessor: "ses_b", CreatedAt: recNow, End: recNow})
		putValue(t, b, "link.ses_a.ses_b", link, err)
		return b
	}

	rows := []recRow[suspendReads]{
		{"complete", proves(suspendRecord(rolelease.SuspendComplete, older, nil), 4)},
		{"made-again", proves(suspendRecord(rolelease.SuspendIncomplete, newer, &older), 4)},
		{"never-complete", proves(suspendRecord(rolelease.SuspendIncomplete, newer, nil), 0)},
		{"lost-when-complete", proves(suspendRecord(rolelease.SuspendLost, older, nil), 4)},
		{"lost-while-made-again", proves(suspendRecord(rolelease.SuspendLost, newer, &older), 4)},
		{"a-whole-listing", func(r suspendReads) error {
			for _, filters := range [][]string{{rolelease.SuspendRecordFilter}, {}} {
				listing, err := bucket().List(ctx, filters...)
				if err != nil {
					return err
				}
				held, err := r.read(listing)
				if err != nil || len(held) != 1 || held[0].Key != suspendKey || held[0].Revision != 1 || held[0].Form.N != 4 {
					return fmt.Errorf("the listing under %v holds the records %+v, %v", filters, held, err)
				}
			}
			return nil
		}},
		{"a-listing-that-is-not-whole", func(r suspendReads) error {
			listing, err := bucket().List(ctx, "link.>")
			if err != nil {
				return err
			}
			if held, err := r.read(listing); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
				return fmt.Errorf("a listing of the links reads as the records %+v, %v", held, err)
			}
			return nil
		}},
		{"a-record-that-does-not-decode", func(r suspendReads) error {
			b := bucket()
			b.Put("suspended.ses_other", []byte(`{}`))
			listing, err := b.List(ctx, rolelease.SuspendRecordFilter)
			if err != nil {
				return err
			}
			held, err := r.read(listing)
			if refused := recDecodeError(err, rolelease.KindSuspended); refused != nil {
				return fmt.Errorf("the read is %+v: %w", held, refused)
			}
			return nil
		}},
	}
	byForm := suspendReads{last: func(r rolelease.SuspendRecord) *rolelease.SuspendForm { return &r.Form }, read: real.read}
	byLast := suspendReads{last: func(r rolelease.SuspendRecord) *rolelease.SuspendForm { return r.Last }, read: real.read}
	recRunRows(t, real, rows, []recFault[suspendReads]{
		{"take-the-form-under-way", "made-again", byForm},
		{"let-a-record-that-never-was-complete-prove", "never-complete", byForm},
		{"take-a-lost-records-newer-form", "lost-while-made-again", byForm},
		{"let-a-lost-record-prove-nothing", "lost-when-complete", byLast},
		{"let-a-complete-record-prove-nothing", "complete", byLast},
		{"take-any-listing-for-all-records", "a-listing-that-is-not-whole", suspendReads{last: real.last, read: func(listing rolelease.Listing) ([]rolelease.HeldSuspendRecord, error) {
			listing.Filters = []string{rolelease.SuspendRecordFilter}
			return readAll(listing)
		}}},
		{"pass-over-a-record-that-does-not-decode", "a-record-that-does-not-decode", suspendReads{last: real.last, read: func(listing rolelease.Listing) ([]rolelease.HeldSuspendRecord, error) {
			listing.Entries = listing.Entries[:1]
			return readAll(listing)
		}}},
	})
	if held, err := (rolelease.SuspendRecords{}).All(); !errors.Is(err, rolelease.ErrIncompleteEvidence) {
		t.Errorf("records that were never read answer %+v, %v", held, err)
	}
}

func TestTheSuspendRecordsCodecIsStrict(t *testing.T) {
	recBubble(t, "vectors", func(t *testing.T) {
		vectors := recVectors{Kind: rolelease.KindSuspended}
		leaving := suspendedRole(recSession, recRole, 3)
		leaving.Leaving = true
		unknown := suspendedRole(recSession, "INFRA.writer", 4)
		unknown.LivePushContext, unknown.Context = rolelease.UnknownContext, nil
		older := suspendForm(4, leaving)
		noted := suspendRecord(rolelease.SuspendComplete, suspendForm(5), nil)
		noted.AbsentSince = recAt(time.Hour)
		unnamed := suspendRecord(rolelease.SuspendLost, older, nil)
		unnamed.Vacated = []string{"INFRA.author", recRole}
		long := strings.Repeat("s", native.NativeSessionIDMaxBytes)
		largest := func(roles int) rolelease.SuspendRecord {
			last := largestSuspendForm(long, roles)
			record := rolelease.SuspendRecord{Session: long, State: rolelease.SuspendLost, Form: last, Last: &last, MadeAt: recNow, AbsentSince: recNow}
			for _, role := range last.Roles {
				record.Vacated = append(record.Vacated, role.Role)
			}
			return record
		}
		values := map[string][]byte{}
		for _, named := range []struct {
			name, key string
			record    rolelease.SuspendRecord
		}{
			{"complete", suspendKey, suspendRecord(rolelease.SuspendComplete, suspendForm(5, leaving, unknown), nil)},
			{"made-again", suspendKey, suspendRecord(rolelease.SuspendIncomplete, suspendForm(5, leaving), &older)},
			{"lost", suspendKey, suspendRecord(rolelease.SuspendLost, older, nil)},
			{"lost-for-a-role-that-no-form-names", suspendKey, unnamed},
			{"of-no-role-with-the-note", suspendKey, noted},
			{"largest-with-one-role", "suspended." + long, largest(1)},
		} {
			value, err := rolelease.EncodeSuspendRecord(named.key, named.record)
			vectors.valid(named.name, named.key, value, err)
			values[named.name] = value
		}
		size := func(roles int) int {
			value, err := rolelease.EncodeSuspendRecord("suspended."+long, largest(roles))
			if err != nil {
				t.Fatalf("the largest record of %d roles: %v", roles, err)
			}
			return len(value)
		}
		one, two := size(1), size(2)
		vectors.Sizes = []recSize{
			{Name: "each further role in both forms and vacated", Bytes: two - one},
			{Name: "the largest record of the most roles", Bytes: size(rolelease.MaxSuspendedRoles)},
		}
		if _, err := rolelease.EncodeSuspendRecord("suspended."+long, largest(rolelease.MaxSuspendedRoles+1)); recDecodeError(err, rolelease.KindSuspended) != nil {
			t.Errorf("a record of %d roles encodes: %v", rolelease.MaxSuspendedRoles+1, err)
		}

		tooMany := suspendRecord(rolelease.SuspendLost, older, nil)
		tooMany.Vacated = nil
		for n := range rolelease.MaxSuspendedRoles + 1 {
			tooMany.Vacated = append(tooMany.Vacated, fmt.Sprintf("INFRA.r%03d", n))
		}
		if _, err := rolelease.EncodeSuspendRecord(suspendKey, tooMany); recDecodeError(err, rolelease.KindSuspended) != nil {
			t.Errorf("a record of %d vacated roles encodes: %v", len(tooMany.Vacated), err)
		}

		complete, again, lost := values["complete"], values["made-again"], values["lost"]
		refuses := func(name string, value []byte) { vectors.malformed(name, suspendKey, string(value)) }
		inRole := func(value []byte, form string, n int, edit func(role map[string]any)) []byte {
			var doc map[string]any
			if err := json.Unmarshal(value, &doc); err != nil {
				t.Fatal(err)
			}
			edit(doc[form].(map[string]any)["roles"].([]any)[n].(map[string]any))
			out, err := json.Marshal(doc, json.Deterministic(true))
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		for _, member := range []string{"session", "state", "form", "made_at"} {
			refuses("no-"+member, recSet(t, complete, member, recDelete))
		}
		for _, member := range []string{"owner", "binding_generation", "n", "roles"} {
			refuses("a-form-with-no-"+member, recSet(t, complete, "form."+member, recDelete))
		}
		for _, member := range []string{"role", "client_instance_id", "holder_generation", "holder_epoch", "claimed_at", "live_push_context", "context"} {
			refuses("a-role-with-no-"+member, inRole(complete, "form", 0, func(role map[string]any) { delete(role, member) }))
		}
		for _, member := range []string{"scope", "read_only", "projects"} {
			refuses("a-context-with-no-"+member, inRole(complete, "form", 0, func(role map[string]any) { delete(role["context"].(map[string]any), member) }))
		}
		refuses("unknown-member", recSet(t, complete, "lane", "legion"))
		refuses("unknown-member-of-a-form", recSet(t, complete, "form.marked_at", rolelease.FormatFixedTime(recNow)))
		refuses("unknown-member-of-a-role", inRole(complete, "form", 0, func(role map[string]any) { role["session"] = recSession }))
		refuses("unknown-state", recSet(t, complete, "state", "leaving"))
		refuses("the-session-of-another-key", recSet(t, complete, "session", "ses_other"))
		refuses("a-complete-record-with-an-earlier-form", recSet(t, again, "state", "complete"))
		refuses("an-owner-that-is-no-token", recSet(t, complete, "form.owner", "Legion"))
		refuses("n-of-0", recSet(t, complete, "form.n", 0))
		refuses("n-above-2^53-1", recSet(t, complete, "form.n", 9007199254740992))
		refuses("a-binding-generation-above-2^53-1", recSet(t, complete, "form.binding_generation", 9007199254740992))
		refuses("made-at-in-seconds", recSet(t, complete, "made_at", "2026-12-24T17:33:01Z"))
		refuses("an-empty-note", recSet(t, complete, "absent_since", ""))
		refuses("roles-out-of-order", inRole(complete, "form", 0, func(role map[string]any) { role["role"] = "INFRA.zeta" }))
		refuses("a-role-named-twice", inRole(complete, "form", 0, func(role map[string]any) { role["role"] = "INFRA.writer" }))
		refuses("a-role-that-is-no-key", inRole(complete, "form", 0, func(role map[string]any) { role["role"] = "INFRA.a.b" }))
		refuses("a-pair-outside-its-generations-range", inRole(complete, "form", 0, func(role map[string]any) { role["holder_epoch"] = leasetest.Count(4, 0) }))
		refuses("the-pair-of-a-vacant-lease", inRole(complete, "form", 0, func(role map[string]any) { role["holder_epoch"] = leasetest.Count(3, 0) }))
		refuses("a-generation-above-the-bound", inRole(complete, "form", 0, func(role map[string]any) { role["holder_generation"] = rolelease.MaxGeneration + 1 }))
		refuses("a-leaving-mark-of-false", inRole(complete, "form", 0, func(role map[string]any) { role["leaving"] = false }))
		refuses("a-context-that-is-not-its-scopes", inRole(complete, "form", 0, func(role map[string]any) { role["context"].(map[string]any)["scope"] = "public" }))
		refuses("a-context-of-another-session", inRole(complete, "form", 0, func(role map[string]any) {
			role["live_push_context"] = clContext("ses_other", 1)
		}))
		refuses("an-unknown-context-with-a-scope", inRole(complete, "form", 1, func(role map[string]any) {
			role["context"] = map[string]any{"scope": "named", "read_only": false, "projects": []any{}}
		}))
		refuses("a-process-past-its-bound", inRole(complete, "form", 0, func(role map[string]any) {
			role["client_instance_id"] = strings.Repeat("p", native.PresenceClientInstanceIDMaxBytes+1)
		}))
		refuses("a-malformed-earlier-form", inRole(again, "last_complete", 0, func(role map[string]any) { delete(role, "holder_epoch") }))
		refuses("a-null-earlier-form", recSet(t, complete, "last_complete", nil))
		refuses("a-lost-record-that-names-no-vacated-role", recSet(t, lost, "vacated", recDelete))
		refuses("a-lost-record-with-an-empty-list", recSet(t, lost, "vacated", []any{}))
		refuses("a-complete-record-with-a-vacated-role", recSet(t, complete, "vacated", []any{recRole}))
		refuses("an-incomplete-record-with-a-vacated-role", recSet(t, again, "vacated", []any{recRole}))
		refuses("vacated-roles-out-of-order", recSet(t, lost, "vacated", []any{recRole, "INFRA.author"}))
		refuses("a-role-vacated-twice", recSet(t, lost, "vacated", []any{recRole, recRole}))
		refuses("a-vacated-role-that-is-no-key", recSet(t, lost, "vacated", []any{"INFRA.a.b"}))
		vectors.malformed("a-key-of-two-sessions", "suspended.ses_a.ses_b", string(complete))
		refuses("empty", nil)
		recCheckVectors(t, vectors, func(key string, value []byte) ([]byte, error) {
			record, err := rolelease.DecodeSuspendRecord(key, value)
			if err != nil {
				return nil, err
			}
			return rolelease.EncodeSuspendRecord(key, record)
		})
	})
}
