//go:build natslive

package native_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRoleLeaseReadRequestVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Requests []struct {
			Name           string                       `json:"name"`
			Request        string                       `json:"request"`
			MailboxSubject string                       `json:"mailbox_subject"`
			Decoded        *native.RoleLeaseReadRequest `json:"decoded"`
			Refused        bool                         `json:"refused"`
			Splice         *byteSplice                  `json:"splice"`
		} `json:"requests"`
	}
	readVectors(t, "role-lease-read", &vectors)
	atLeast(t, "lease read requests", len(vectors.Requests), 26)
	for _, vector := range vectors.Requests {
		t.Run(vector.Name, func(t *testing.T) {
			request, err := native.DecodeRoleLeaseReadRequest(spliced(vector.Request, vector.Splice))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v, want refused", request)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeRoleLeaseReadRequest: %v", err)
			}
			if vector.Decoded == nil {
				t.Fatal("the vector is neither decoded nor refused")
			}
			if request != *vector.Decoded {
				t.Fatalf("request = %+v, want %+v", request, *vector.Decoded)
			}
			if subject, err := request.MailboxSubject(); err != nil || subject != vector.MailboxSubject {
				t.Fatalf("MailboxSubject = %q, %v; want %q", subject, err, vector.MailboxSubject)
			}
			encoded, err := native.EncodeRoleLeaseReadRequest(request)
			if err != nil || string(encoded) != vector.Request {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Request)
			}
		})
	}
	for name, bad := range map[string]native.RoleLeaseReadRequest{
		"a project that is no project key": {Role: "legion-infra-controller", Project: "infra"},
		"a role holding a dot":             {Role: "a.b", Project: "INFRA"},
		"a role that is not UTF-8":         {Role: "\xff", Project: "INFRA"},
	} {
		if raw, err := native.EncodeRoleLeaseReadRequest(bad); err == nil {
			t.Errorf("EncodeRoleLeaseReadRequest of %s = %s, want a refusal", name, raw)
		}
	}
}

func TestRoleLeaseReadVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Reads []struct {
			Name    string `json:"name"`
			Read    string `json:"read"`
			Decoded *struct {
				Result native.LeaseResult `json:"result"`
				Holder *struct {
					Session          string             `json:"session"`
					ClientInstanceID string             `json:"client_instance_id"`
					HolderState      native.HolderState `json:"holder_state"`
					LastSeen         *int64             `json:"last_seen"`
					HandedBack       bool               `json:"handed_back"`
				} `json:"holder"`
				HolderEpoch  uint64 `json:"holder_epoch"`
				RetryAfterMs uint64 `json:"retry_after_ms"`
			} `json:"decoded"`
			Refused bool        `json:"refused"`
			Splice  *byteSplice `json:"splice"`
		} `json:"reads"`
	}
	readVectors(t, "role-lease-read", &vectors)
	atLeast(t, "lease reads", len(vectors.Reads), 98)
	for _, vector := range vectors.Reads {
		t.Run(vector.Name, func(t *testing.T) {
			read, err := native.DecodeRoleLeaseRead(spliced(vector.Read, vector.Splice))
			if vector.Refused {
				if err == nil {
					t.Fatalf("taken as %+v (holder %+v), want refused", read, read.Holder)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeRoleLeaseRead: %v", err)
			}
			if vector.Decoded == nil {
				t.Fatal("the vector is neither decoded nor refused")
			}
			want := native.RoleLeaseRead{
				Result:       vector.Decoded.Result,
				HolderEpoch:  vector.Decoded.HolderEpoch,
				RetryAfterMs: vector.Decoded.RetryAfterMs,
			}
			if h := vector.Decoded.Holder; h != nil {
				want.Holder = &native.RoleLeaseHolder{
					Session:          h.Session,
					ClientInstanceID: h.ClientInstanceID,
					HolderState:      h.HolderState,
					LastSeen:         h.LastSeen,
					HandedBack:       h.HandedBack,
				}
			}
			if !read.Equal(want) {
				t.Fatalf("read = %+v (holder %+v), want %+v (holder %+v)", read, read.Holder, want, want.Holder)
			}
			encoded, err := native.EncodeRoleLeaseRead(read)
			if err != nil || string(encoded) != vector.Read {
				t.Fatalf("encoded %s (%v), want %s", encoded, err, vector.Read)
			}
		})
	}
	holder := native.RoleLeaseHolder{Session: "ses_a", HolderState: native.HolderLive}
	held := func(change func(*native.RoleLeaseHolder)) native.RoleLeaseRead {
		changed := holder
		change(&changed)
		return native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: &changed, HolderEpoch: 1}
	}
	for name, bad := range map[string]native.RoleLeaseRead{
		"no lease with a holder":            {Result: native.LeaseResultNoLease, Holder: &holder},
		"no lease with an epoch":            {Result: native.LeaseResultNoLease, HolderEpoch: 8},
		"no lease with a retry_after_ms":    {Result: native.LeaseResultNoLease, RetryAfterMs: 1000},
		"not allowed with a holder":         {Result: native.LeaseResultNotAllowed, Holder: &holder},
		"not allowed with an epoch":         {Result: native.LeaseResultNotAllowed, HolderEpoch: 8},
		"not allowed with a retry_after_ms": {Result: native.LeaseResultNotAllowed, RetryAfterMs: 1000},
		"unavailable with a holder":         {Result: native.LeaseResultUnavailable, RetryAfterMs: 1000, Holder: &holder},
		"unavailable with an epoch":         {Result: native.LeaseResultUnavailable, RetryAfterMs: 1000, HolderEpoch: 8},
		"a lease with a retry_after_ms":     {Result: native.LeaseResultLease, HolderEpoch: 8, RetryAfterMs: 1000},
		"unavailable at retry_after_ms 0":   {Result: native.LeaseResultUnavailable},
		"a retry_after_ms past the largest JSON one": {
			Result: native.LeaseResultUnavailable, RetryAfterMs: native.JSONSequenceMax + 1,
		},
		"a holder whose session is no id": held(func(h *native.RoleLeaseHolder) { h.Session = "ses.a" }),
		"a client instance id past 64": held(func(h *native.RoleLeaseHolder) {
			h.ClientInstanceID = strings.Repeat("a", native.PresenceClientInstanceIDMaxBytes+1)
		}),
		"a holder with no holder state": held(func(h *native.RoleLeaseHolder) { h.HolderState = "" }),
		"a negative last_seen":          held(func(h *native.RoleLeaseHolder) { h.LastSeen = new(int64(-1)) }),
		"a last_seen past the largest JSON one": held(func(h *native.RoleLeaseHolder) {
			h.LastSeen = new(int64(native.JSONSequenceMax + 1))
		}),
		"a held lease at epoch 0":            {Result: native.LeaseResultLease, Holder: &holder},
		"a released lease at epoch 0":        {Result: native.LeaseResultLease},
		"an epoch past the largest JSON one": {Result: native.LeaseResultLease, HolderEpoch: native.JSONSequenceMax + 1},
		"an unknown result":                  {Result: "listener"},
	} {
		if raw, err := native.EncodeRoleLeaseRead(bad); err == nil {
			t.Errorf("EncodeRoleLeaseRead of %s = %s, want a refusal", name, raw)
		}
	}
}

func TestRoleLeaseReadsAreEqualByTheirFields(t *testing.T) {
	t.Parallel()
	read := func(change func(*native.RoleLeaseRead)) native.RoleLeaseRead {
		r := native.RoleLeaseRead{
			Result:      native.LeaseResultLease,
			Holder:      &native.RoleLeaseHolder{Session: "ses_a", ClientInstanceID: "i", HolderState: native.HolderLive, LastSeen: new(int64(7))},
			HolderEpoch: 1,
		}
		change(&r)
		return r
	}
	same := func(*native.RoleLeaseRead) {}
	if !read(same).Equal(read(same)) {
		t.Error("two reads of the same fields are unequal")
	}
	for name, change := range map[string]func(*native.RoleLeaseRead){
		"result":             func(r *native.RoleLeaseRead) { r.Result = native.LeaseResultNoLease },
		"holder_epoch":       func(r *native.RoleLeaseRead) { r.HolderEpoch = 2 },
		"retry_after_ms":     func(r *native.RoleLeaseRead) { r.RetryAfterMs = 1000 },
		"no holder":          func(r *native.RoleLeaseRead) { r.Holder = nil },
		"session":            func(r *native.RoleLeaseRead) { r.Holder.Session = "ses_b" },
		"client_instance_id": func(r *native.RoleLeaseRead) { r.Holder.ClientInstanceID = "j" },
		"holder_state":       func(r *native.RoleLeaseRead) { r.Holder.HolderState = native.HolderGone },
		"last_seen":          func(r *native.RoleLeaseRead) { r.Holder.LastSeen = new(int64(8)) },
		"no last_seen":       func(r *native.RoleLeaseRead) { r.Holder.LastSeen = nil },
		"handed_back":        func(r *native.RoleLeaseRead) { r.Holder.HandedBack = true },
	} {
		if a, b := read(same), read(change); a.Equal(b) || b.Equal(a) {
			t.Errorf("reads that differ in %s are equal", name)
		}
	}
}

func legionPlanted854() {
	x := 854
	x = x // planted 854
	_ = x
}
