package rolemailruns_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type scripted struct {
	w      *rolemailruns.Outside
	env    rolemailruns.Env
	mu     sync.Mutex
	epoch  uint64
	copies []native.RoleMailCopy
	gap    uint64
	offs   int
}

func (*scripted) Claim(rolemailruns.Role, bool) {}
func (*scripted) Release(rolemailruns.Role)     {}
func (*scripted) HandBack(rolemailruns.Role)    {}
func (*scripted) Rights(string)                 {}
func (*scripted) Down()                         {}
func (*scripted) Up()                           {}
func (*scripted) Push([]byte)                   {}
func (*scripted) Stop(time.Duration)            {}
func (*scripted) Crash()                        {}

func (c *scripted) held() native.HeldRole {
	c.mu.Lock()
	defer c.mu.Unlock()
	return native.HeldRole{Project: "OPS", Role: "reviewer", HolderEpoch: c.epoch}
}

func (c *scripted) send(verb string, body []byte, err error, answered func([]byte)) {
	if err != nil {
		panic(err)
	}
	c.w.Call(verb, c.env.Rights, body, answered)
}

type act struct {
	at time.Duration
	do func(*scripted)
}

func claims(mode string) func(*scripted) {
	return func(c *scripted) {
		body, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: "reviewer", Project: "OPS", ClientInstanceID: c.env.Process, Mode: mode})
		c.send(native.RoleCallVerbClaim, body, err, func(raw []byte) {
			if a, err := native.DecodeRoleClaimAnswer(raw); err == nil {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.epoch = a.HolderEpoch
			}
		})
	}
}

func looks(c *scripted) {
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "OPS"})
	c.send(native.RoleCallVerbRead, body, err, func([]byte) {})
}

func readsAnew(c *scripted) {
	c.mu.Lock()
	c.copies = nil
	c.mu.Unlock()
	readsMail(c)
}

func readsMail(c *scripted) {
	c.mu.Lock()
	var after uint64
	if n := len(c.copies); n > 0 {
		after = c.copies[n-1].Seq
	}
	c.mu.Unlock()
	body, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: c.held(), After: after})
	sent := time.Now()
	c.send(native.RoleCallVerbCatchup, body, err, func(raw []byte) {
		if a, err := native.DecodeRoleCatchupAnswer(raw); err == nil && time.Since(sent) < time.Second {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.copies, c.gap = a.Copies, max(c.gap, a.GapAt)
		}
	})
}

func (c *scripted) counts(a rolemailruns.Answer) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a == rolemailruns.NotNow {
		c.offs++
	}
	return c.offs
}

func gives(c *scripted) {
	c.w.Handle(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, c.copies[0], c.offs, c.counts)
}

func tellsTheGap(c *scripted) {
	c.w.Gap(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, c.gap, c.offs, c.counts)
}

func confirms(c *scripted) {
	body, err := native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: c.held(), Copy: c.copies[0].Copy, Seq: c.copies[0].Seq})
	c.send(native.RoleCallVerbReceipt, body, err, func([]byte) {})
}

func releases(c *scripted) {
	body, err := native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{HeldRole: c.held(), Mode: native.RoleReleaseModeRelease})
	c.send(native.RoleCallVerbRelease, body, err, func([]byte) {})
}

func TestAnAnswerSpeaksForItsOwnCall(t *testing.T) {
	t.Parallel()
	runs := read(t)
	fault := func(call, how string) rolemailruns.At {
		return rolemailruns.At{Call: call, Fault: runs.Faults[slices.IndexFunc(runs.Faults, func(f rolemailruns.Fault) bool { return f.Name == how })]}
	}
	soft := act{0, claims(native.RoleClaimModeSoft)}
	for _, order := range []struct {
		name   string
		script string
		faults []rolemailruns.At
		acts   []act
		says   string
		finds  bool
	}{
		{
			"a slow answer to the first look does not give the third one five seconds of its own",
			`{"slow": {"read b": 6}, "steps": [{"do": "start"}]}`, nil,
			[]act{soft, {10 * time.Second, looks}, {15 * time.Second, looks}, {20 * time.Second, looks}, {20500 * time.Millisecond, releases}},
			"a release of b goes out while a read has no answer", false,
		},
		{
			"a late look names the holder before this session",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "take", "role": "b"}, {"at": 3.5, "do": "store", "role": "b", "messages": ["plain"]}]}`,
			[]rolemailruns.At{fault("read b 1", "answer_late"), fault("receipt b 1", "request_lost")},
			[]act{{2900 * time.Millisecond, looks}, {3 * time.Second, claims(native.RoleClaimModeHard)}, {3800 * time.Millisecond, readsMail}, {4 * time.Second, gives}, {5100 * time.Millisecond, confirms}, {10200 * time.Millisecond, confirms}},
			"after an answer has named another holder", false,
		},
		{
			"the answer to a read that was given up comes beside a new one",
			`{"steps": [{"do": "start"}, {"at": 6, "do": "host_release", "role": "b"}, {"at": 7, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("catchup b 1", "answer_late")},
			[]act{soft, {5 * time.Second, readsMail}, {7200 * time.Millisecond, readsMail}, {9050 * time.Millisecond, readsMail}, {9120 * time.Millisecond, readsMail}},
			"a second read of b's mail goes out while one has no answer", true,
		},
		{
			"the end begins just after a look",
			`{"steps": [{"do": "start"}, {"at": 10.2, "do": "stop"}]}`, nil,
			[]act{soft, {10 * time.Second, looks}, {10250 * time.Millisecond, looks}},
			"the same read of b goes again", false,
		},
		{
			"a page of a read that was given up holds one more message",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 6, "do": "host_release", "role": "b"}, {"at": 7, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("catchup b 1", "answer_late"), fault("catchup b 2", "page_misses_one")},
			[]act{soft, {5 * time.Second, readsMail}, {7200 * time.Millisecond, readsMail}, {7400 * time.Millisecond, gives}, {9300 * time.Millisecond, readsMail}},
			"the next page of b's mail is read", false,
		},
		{
			"a new hold brings a gap before the message that came first",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 10, "do": "gap", "role": "b"}, {"at": 20, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {10200 * time.Millisecond, readsMail}, {22200 * time.Millisecond, soft.do}, {22400 * time.Millisecond, readsAnew}, {22600 * time.Millisecond, tellsTheGap}, {22700 * time.Millisecond, gives}, {32 * time.Second, gives}},
			"a gap that it put off before has not come again", false,
		},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			run := rolemailruns.Run{Faults: order.faults}
			if err := json.Unmarshal([]byte(order.script), &run.Script); err != nil {
				t.Fatal(err)
			}
			out := rolemailruns.Play(t, runs, run, sampleWaits, func(w *rolemailruns.Outside, env rolemailruns.Env) rolemailruns.Client {
				c := &scripted{w: w, env: env}
				for _, a := range order.acts {
					time.AfterFunc(a.at, func() { a.do(c) })
				}
				return c
			})
			if found := slices.ContainsFunc(out.Broken, func(s string) bool { return strings.Contains(s, order.says) }); found != order.finds {
				t.Errorf("%q is found %t, want %t:\n%s", order.says, found, order.finds, strings.Join(out.Log, "\n"))
			}
		})
	}
}
