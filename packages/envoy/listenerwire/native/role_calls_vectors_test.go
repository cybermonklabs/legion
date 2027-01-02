//go:build natslive

package native_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type roleCallVector struct {
	Name    string          `json:"name"`
	Body    string          `json:"body"`
	Decoded json.RawMessage `json:"decoded"`
	Refused bool            `json:"refused"`
	Reason  string          `json:"reason"`
	Splice  *byteSplice     `json:"splice"`
}

func roleCallVectors(t *testing.T) map[string][]roleCallVector {
	t.Helper()
	var tables map[string]json.RawMessage
	readVectors(t, "role-calls", &tables)
	vectors := map[string][]roleCallVector{}
	for name, raw := range tables {
		if name == "description" || name == "page_fits" {
			continue
		}
		var table []roleCallVector
		if err := json.Unmarshal(raw, &table); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		vectors[name] = table
	}
	return vectors
}

func roleCallCodec[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error), plain func(T) map[string]any) func(*testing.T, roleCallVector) {
	return func(t *testing.T, v roleCallVector) {
		value, err := decode(spliced(v.Body, v.Splice))
		if v.Refused {
			if err == nil || !strings.HasSuffix(err.Error(), v.Reason) {
				t.Fatalf("decoded %+v with error %v, want a refusal that ends in %q", value, err, v.Reason)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		var want, got any
		if err := json.Unmarshal(v.Decoded, &want); err != nil {
			t.Fatalf("the vector's decoded: %v", err)
		}
		raw, err := json.Marshal(plain(value))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded %s, want %s", raw, v.Decoded)
		}
		encoded, err := encode(value)
		if err != nil || string(encoded) != v.Body {
			t.Fatalf("encoded %s (%v), want %s", encoded, err, v.Body)
		}
	}
}

func orNull[T comparable](value T) any {
	var none T
	if value == none {
		return nil
	}
	return value
}

func plainHeldRole(h native.HeldRole) map[string]any {
	return map[string]any{"role": h.Role, "project": h.Project, "holder_epoch": h.HolderEpoch}
}

func plainReceipt(r native.RoleReceiptRequest) map[string]any {
	fields := plainHeldRole(r.HeldRole)
	fields["copy"], fields["seq"] = r.Copy, r.Seq
	return fields
}

func plainResult(result string, retryAfterMs uint64) map[string]any {
	fields := map[string]any{"result": result}
	if retryAfterMs != 0 {
		fields["retry_after_ms"] = retryAfterMs
	}
	return fields
}

func plainClaim(c native.RoleClaimRequest) map[string]any {
	fields := map[string]any{"role": c.Role, "project": c.Project, "client_instance_id": c.ClientInstanceID, "mode": c.Mode}
	if c.PreviousSessionID != "" {
		fields["previous_session_id"] = c.PreviousSessionID
	}
	if c.IfEpoch != nil {
		fields["if_epoch"] = *c.IfEpoch
	}
	return fields
}

func plainClaimAnswer(a native.RoleClaimAnswer) map[string]any {
	fields := plainResult(a.Result, a.RetryAfterMs)
	if a.HolderEpoch != 0 {
		fields["holder_epoch"] = a.HolderEpoch
	}
	if a.Reason != "" {
		fields["reason"] = a.Reason
	}
	if h := a.Holder; h != nil {
		fields["holder"] = map[string]any{
			"session": h.Session, "client_instance_id": h.ClientInstanceID, "holder_state": h.HolderState,
			"last_seen": h.LastSeen, "handed_back": h.HandedBack,
		}
	}
	return fields
}

func plainPage(a native.RoleCatchupAnswer) map[string]any {
	fields := plainResult(a.Result, a.RetryAfterMs)
	if a.Result != native.RoleCatchupResultPage {
		return fields
	}
	copies := []map[string]any{}
	for _, c := range a.Copies {
		copies = append(copies, map[string]any{
			"copy": c.Copy, "seq": c.Seq, "first_at": c.FirstAt, "repeat": c.Repeat,
			"publication_digest": c.PublicationDigest, "origin_subject": c.OriginSubject,
			"origin_project": c.OriginProject, "body": c.Body,
		})
	}
	fields["next"], fields["more"], fields["gap_at"], fields["copies"] = a.Next, a.More, orNull(a.GapAt), copies
	return fields
}

func plainRefuse(r native.RoleRefuseRequest) map[string]any {
	fields, reason := plainReceipt(r.RoleReceiptRequest), map[string]any{"kind": r.Reason.Kind}
	if r.Reason.Case != "" {
		reason["case"] = r.Reason.Case
	}
	fields["reason"] = reason
	return fields
}

func plainHolders(a native.RoleHoldersAnswer) map[string]any {
	fields := plainResult(a.Result, a.RetryAfterMs)
	if a.Result != native.RoleHoldersResultPage {
		return fields
	}
	holders := []map[string]any{}
	for _, h := range a.Holders {
		holder := plainHeldRole(h.HeldRole)
		holder["session"], holder["client_instance_id"] = h.Session, h.ClientInstanceID
		holders = append(holders, holder)
	}
	group := func(g native.RoleGroupState) map[string]any {
		return map[string]any{"side": g.Side, "number": g.Number}
	}
	fields["next"], fields["listener_serves_all"], fields["holders"] = orNull(a.Next), a.ListenerServesAll, holders
	fields["groups"] = map[string]any{"small": group(a.Small), "rest": group(a.Rest)}
	if a.Unreadable != nil {
		unreadable := []map[string]any{}
		for _, role := range a.Unreadable {
			unreadable = append(unreadable, map[string]any{"project": role.Project, "role": role.Role})
		}
		fields["unreadable"] = unreadable
	}
	return fields
}

func TestRoleCallVectors(t *testing.T) {
	codecs := map[string]func(*testing.T, roleCallVector){
		"claim_requests": roleCallCodec(native.DecodeRoleClaimRequest, native.EncodeRoleClaimRequest, plainClaim),
		"claim_answers":  roleCallCodec(native.DecodeRoleClaimAnswer, native.EncodeRoleClaimAnswer, plainClaimAnswer),
		"catchup_requests": roleCallCodec(native.DecodeRoleCatchupRequest, native.EncodeRoleCatchupRequest, func(c native.RoleCatchupRequest) map[string]any {
			fields := plainHeldRole(c.HeldRole)
			fields["after"] = c.After
			if c.Limit != 0 {
				fields["limit"] = c.Limit
			}
			return fields
		}),
		"catchup_answers":  roleCallCodec(native.DecodeRoleCatchupAnswer, native.EncodeRoleCatchupAnswer, plainPage),
		"receipt_requests": roleCallCodec(native.DecodeRoleReceiptRequest, native.EncodeRoleReceiptRequest, plainReceipt),
		"refuse_requests":  roleCallCodec(native.DecodeRoleRefuseRequest, native.EncodeRoleRefuseRequest, plainRefuse),
		"release_requests": roleCallCodec(native.DecodeRoleReleaseRequest, native.EncodeRoleReleaseRequest, func(c native.RoleReleaseRequest) map[string]any {
			fields := plainHeldRole(c.HeldRole)
			fields["mode"] = c.Mode
			return fields
		}),
		"end_answers": roleCallCodec(native.DecodeRoleEndAnswer, native.EncodeRoleEndAnswer, func(a native.RoleEndAnswer) map[string]any {
			return plainResult(a.Result, a.RetryAfterMs)
		}),
		"holders_requests": roleCallCodec(native.DecodeRoleHoldersRequest, native.EncodeRoleHoldersRequest, func(c native.RoleHoldersRequest) map[string]any {
			return map[string]any{"after": orNull(c.After)}
		}),
		"holders_answers": roleCallCodec(native.DecodeRoleHoldersAnswer, native.EncodeRoleHoldersAnswer, plainHolders),
	}
	tables := roleCallVectors(t)
	if len(tables) != len(codecs) {
		t.Errorf("the vectors hold %d tables, and %d codecs run", len(tables), len(codecs))
	}
	for table, run := range codecs {
		vectors := tables[table]
		refused := func(v roleCallVector) bool { return v.Refused }
		if !slices.ContainsFunc(vectors, refused) || !slices.ContainsFunc(vectors, func(v roleCallVector) bool { return !v.Refused }) {
			t.Errorf("%s holds no body that is read or none that is refused", table)
		}
		for _, v := range vectors {
			t.Run(table+"/"+v.Name, func(t *testing.T) { run(t, v) })
		}
	}
}

func TestRoleCopyFitsPageVectors(t *testing.T) {
	var vectors struct {
		PageFits []struct {
			Name string `json:"name"`
			Copy struct {
				Copy              string `json:"copy"`
				Seq               uint64 `json:"seq"`
				FirstAt           uint64 `json:"first_at"`
				Repeat            bool   `json:"repeat"`
				PublicationDigest string `json:"publication_digest"`
				OriginSubject     string `json:"origin_subject"`
				OriginProject     string `json:"origin_project"`
				Body              string `json:"body"`
			} `json:"copy"`
			MaxPayload int  `json:"max_payload"`
			Fits       bool `json:"fits"`
		} `json:"page_fits"`
	}
	readVectors(t, "role-calls", &vectors)
	atLeast(t, "page fits", len(vectors.PageFits), 6)
	for _, v := range vectors.PageFits {
		t.Run(v.Name, func(t *testing.T) {
			if got := native.RoleCopyFitsPage(native.RoleMailCopy(v.Copy), v.MaxPayload); got != v.Fits {
				t.Errorf("RoleCopyFitsPage at %d = %t, want %t", v.MaxPayload, got, v.Fits)
			}
		})
	}
}

func TestARolePageHoldsWhatFits(t *testing.T) {
	copies := make([]native.RoleMailCopy, native.RolePageMaxCopies+1)
	for i := range copies {
		copies[i] = native.RoleMailCopy{
			Copy: strings.Repeat("a", 64), Seq: uint64(i + 1), FirstAt: 1,
			PublicationDigest: strings.Repeat("b", 64), OriginSubject: "a", Body: "{}",
		}
	}
	page := func(held []native.RoleMailCopy) native.RoleCatchupAnswer {
		return native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: 101, Copies: held}
	}
	full, err := native.EncodeRoleCatchupAnswer(page(copies[:native.RolePageMaxCopies]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.EncodeRoleCatchupAnswer(page(copies)); err == nil {
		t.Error("a page of 101 copies was written")
	}
	if got := native.RolePageTake(copies, 1<<20); got != native.RolePageMaxCopies {
		t.Errorf("a page of 1 MiB holds %d copies, want %d", got, native.RolePageMaxCopies)
	}
	taken := native.RolePageTake(copies, len(full))
	text, err := native.EncodeRoleCatchupAnswer(page(copies[:taken]))
	if err != nil || taken <= 80 || taken >= native.RolePageMaxCopies || len(text) > len(full) {
		t.Errorf("a page of %d bytes holds %d copies in %d bytes (%v)", len(full), taken, len(text), err)
	}
}

func TestARoleMailBodyOfManyBracketsIsText(t *testing.T) {
	want := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: 1, Copies: []native.RoleMailCopy{{
		Copy: strings.Repeat("a", 64), Seq: 1, FirstAt: 1, PublicationDigest: strings.Repeat("b", 64), OriginSubject: "a",
		Body: strings.Repeat("[", 10001),
	}}}
	raw, err := native.EncodeRoleCatchupAnswer(want)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := native.DecodeRoleCatchupAnswer(raw); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the page came back as %+v (%v)", got, err)
	}
}

func TestARoleCallEncoderRefusesWhatItsDecoderRefuses(t *testing.T) {
	copied := native.RoleMailCopy{Copy: strings.Repeat("a", 64), Seq: 1, FirstAt: 1, PublicationDigest: strings.Repeat("b", 64), OriginSubject: "a"}
	past := copied
	past.Seq = native.JSONSequenceMax + 1
	page := func(copies ...native.RoleMailCopy) error {
		_, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: native.JSONSequenceMax, Copies: copies})
		return err
	}
	claim := func(c native.RoleClaimRequest) error {
		_, err := native.EncodeRoleClaimRequest(c)
		return err
	}
	if err := page(copied); err != nil {
		t.Fatal(err)
	}
	_, held := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld})
	for name, err := range map[string]error{
		"a soft claim with if_epoch":      claim(native.RoleClaimRequest{Role: "r", Project: "ACME", Mode: native.RoleClaimModeSoft, IfEpoch: new(uint64(1))}),
		"a hard claim with an epoch of 0": claim(native.RoleClaimRequest{Role: "r", Project: "ACME", Mode: native.RoleClaimModeHard, IfEpoch: new(uint64)}),
		"a role that is not UTF-8":        claim(native.RoleClaimRequest{Role: "\xff", Project: "ACME", Mode: native.RoleClaimModeSoft}),
		"a held role with no epoch":       held,
		"a page that repeats a sequence":  page(copied, copied),
		"a sequence past 2^53 - 1":        page(past),
	} {
		if err == nil {
			t.Errorf("%s was written", name)
		}
	}
}

func TestAPageOfHoldersNamesAtMost100UnreadableRoles(t *testing.T) {
	t.Parallel()
	roles := make([]native.RoleName, native.RoleHoldersMaxUnreadable+1)
	for i := range roles {
		roles[i] = native.RoleName{Project: "ACME", Role: fmt.Sprintf("role-%03d", i)}
	}
	page := func(unreadable []native.RoleName) native.RoleHoldersAnswer {
		group := native.RoleGroupState{Side: native.RoleGroupSideService, Number: 9}
		return native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage, Small: group, Rest: group, Unreadable: unreadable}
	}
	if _, err := native.EncodeRoleHoldersAnswer(page(roles[1:])); err != nil {
		t.Errorf("100 unreadable roles are refused: %v", err)
	}
	if _, err := native.EncodeRoleHoldersAnswer(page(roles)); err == nil || !strings.HasSuffix(err.Error(), "101 unreadable roles, more than 100") {
		t.Errorf("101 unreadable roles are refused with %v", err)
	}
}
