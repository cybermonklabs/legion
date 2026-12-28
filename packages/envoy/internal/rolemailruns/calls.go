package rolemailruns

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// call is one request of the library, read once.
type call struct {
	verb, l, copyOf   string
	epoch, seq        uint64
	after             uint64
	mode              string
	ifEpoch           *uint64
	process, previous string
	body              string
}

func key(verb, l, copyOf string) string { return verb + " " + l + " " + copyOf }

func (c call) key() string { return key(c.verb, c.l, c.copyOf) }

// answer is one answer to the library, read once. One that cannot be read has no word.
type answer struct {
	word, reason string
	retry        time.Duration
	epoch        uint64
	holder       *native.RoleLeaseHolder
	page         native.RoleCatchupAnswer
}

func (w *world) readCall(verb string, body []byte) (call, error) {
	c := call{verb: verb, body: string(body)}
	var role Role
	var err error
	held := func(h native.HeldRole) { role, c.epoch = Role{h.Project, h.Role}, h.HolderEpoch }
	switch verb {
	case native.RoleCallVerbClaim:
		var r native.RoleClaimRequest
		r, err = native.DecodeRoleClaimRequest(body)
		role = Role{r.Project, r.Role}
		c.mode, c.ifEpoch, c.process, c.previous = r.Mode, r.IfEpoch, r.ClientInstanceID, r.PreviousSessionID
	case native.RoleCallVerbRead:
		var r native.RoleLeaseReadRequest
		r, err = native.DecodeRoleLeaseReadRequest(body)
		role = Role{r.Project, r.Role}
	case native.RoleCallVerbCatchup:
		var r native.RoleCatchupRequest
		r, err = native.DecodeRoleCatchupRequest(body)
		held(r.HeldRole)
		c.after = r.After
	case native.RoleCallVerbReceipt:
		var r native.RoleReceiptRequest
		r, err = native.DecodeRoleReceiptRequest(body)
		held(r.HeldRole)
		c.copyOf, c.seq = r.Copy, r.Seq
	case native.RoleCallVerbRefuse:
		var r native.RoleRefuseRequest
		r, err = native.DecodeRoleRefuseRequest(body)
		held(r.HeldRole)
		c.copyOf, c.seq = r.Copy, r.Seq
	case native.RoleCallVerbRelease:
		var r native.RoleReleaseRequest
		r, err = native.DecodeRoleReleaseRequest(body)
		held(r.HeldRole)
		c.mode = r.Mode
	default:
		err = errors.New("no such call")
	}
	if c.l = w.letter(role); err == nil && c.l == "" {
		err = errors.New("no such role")
	}
	return c, err
}

func readAnswer(c call, raw []byte) answer {
	ms := func(n uint64) time.Duration { return time.Duration(n) * time.Millisecond }
	switch c.verb {
	case native.RoleCallVerbClaim:
		if a, err := native.DecodeRoleClaimAnswer(raw); err == nil {
			return answer{word: a.Result, reason: a.Reason, retry: ms(a.RetryAfterMs), epoch: a.HolderEpoch, holder: a.Holder}
		}
	case native.RoleCallVerbRead:
		if a, err := native.DecodeRoleLeaseRead(raw); err == nil {
			return answer{word: string(a.Result), retry: ms(a.RetryAfterMs), epoch: a.HolderEpoch, holder: a.Holder}
		}
	case native.RoleCallVerbCatchup:
		if a, err := native.DecodeRoleCatchupAnswer(raw); err == nil && (!a.More || a.Next > c.after) {
			return answer{word: a.Result, retry: ms(a.RetryAfterMs), page: a}
		}
	default:
		if a, err := native.DecodeRoleEndAnswer(raw); err == nil {
			return answer{word: a.Result, retry: ms(a.RetryAfterMs)}
		}
	}
	return answer{}
}

func (c call) String() string {
	out := c.verb + " " + c.l
	if c.epoch != 0 {
		out += fmt.Sprintf(" epoch …%06d", c.epoch%1e9/1e3)
	}
	if c.copyOf != "" {
		out += " copy " + strings.TrimLeft(c.copyOf, "0")
	}
	if c.verb == native.RoleCallVerbCatchup {
		out += fmt.Sprintf(" after %d", c.after)
	}
	if c.mode != "" {
		out += " " + c.mode
	}
	return out
}

func must(raw []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return raw
}

func unavailable(verb string, after time.Duration) []byte {
	ms := uint64(after.Milliseconds())
	switch verb {
	case native.RoleCallVerbClaim:
		return must(native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms}))
	case native.RoleCallVerbRead:
		return must(native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: ms}))
	case native.RoleCallVerbCatchup:
		return must(native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: ms}))
	}
	return must(native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: ms}))
}

func unreadable(c call) []byte {
	if c.verb == native.RoleCallVerbCatchup && c.after > 0 {
		return must(native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: c.after, More: true}))
	}
	return []byte(`{"protocol":1,"result":"a_later_word"}`)
}
