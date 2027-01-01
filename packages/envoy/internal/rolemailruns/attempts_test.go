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
	older  uint64
	found  uint64
	offs   int

	patience time.Duration
	changed  func(*scripted)
	putOff   func(*scripted)
}

func (*scripted) Claim(rolemailruns.Role, bool) {}
func (*scripted) Release(rolemailruns.Role)     {}
func (*scripted) HandBack(rolemailruns.Role)    {}
func (*scripted) Down()                         {}
func (*scripted) Up()                           {}
func (*scripted) Push([]byte)                   {}
func (*scripted) Stop(time.Duration)            {}
func (*scripted) Crash()                        {}

func (c *scripted) Rights(rights string) {
	c.mu.Lock()
	c.env.Rights = rights
	changed := c.changed
	c.changed = nil
	c.mu.Unlock()
	if changed != nil {
		changed(c)
	}
}

func (c *scripted) held() native.HeldRole {
	c.mu.Lock()
	defer c.mu.Unlock()
	return native.HeldRole{Project: "OPS", Role: "reviewer", HolderEpoch: c.epoch}
}

func (c *scripted) send(verb string, body []byte, err error, answered func([]byte)) {
	if err != nil {
		panic(err)
	}
	c.mu.Lock()
	rights := c.env.Rights
	c.mu.Unlock()
	c.w.Call(verb, rights, body, answered)
}

type act struct {
	at time.Duration
	do func(*scripted)
}

func in(process string, acts ...act) []act {
	for i, a := range acts {
		acts[i].do = func(c *scripted) {
			if c.env.Process == process {
				a.do(c)
			}
		}
	}
	return acts
}

func waits(c *scripted) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.patience = time.Minute
}

func onRights(do func(*scripted)) func(*scripted) {
	return func(c *scripted) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.changed = do
	}
}

func onPutOff(do func(*scripted)) func(*scripted) {
	return func(c *scripted) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.putOff = do
	}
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

func claimsWhatItFound(c *scripted) {
	c.mu.Lock()
	found := c.found
	c.mu.Unlock()
	body, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: "reviewer", Project: "OPS", ClientInstanceID: c.env.Process, Mode: native.RoleClaimModeHard, IfEpoch: &found})
	c.send(native.RoleCallVerbClaim, body, err, func([]byte) {})
}

func looks(c *scripted) {
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "OPS"})
	c.send(native.RoleCallVerbRead, body, err, func(raw []byte) {
		if a, err := native.DecodeRoleLeaseRead(raw); err == nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.found = a.HolderEpoch
		}
	})
}

func readsAnew(c *scripted) { c.reads(0) }

func readsMail(c *scripted) {
	c.mu.Lock()
	var after uint64
	if n := len(c.copies); n > 0 {
		after = c.copies[n-1].Seq
	}
	c.mu.Unlock()
	c.reads(after)
}

func (c *scripted) reads(after uint64) {
	body, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: c.held(), After: after})
	sent := time.Now()
	c.send(native.RoleCallVerbCatchup, body, err, func(raw []byte) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if a, err := native.DecodeRoleCatchupAnswer(raw); err == nil && time.Since(sent) < c.patience {
			switch {
			case a.GapAt > c.gap:
				c.older, c.gap = c.gap, a.GapAt
			case a.GapAt > 0 && a.GapAt < c.gap:
				c.older = a.GapAt
			}
			c.copies = a.Copies
		}
	})
}

func (c *scripted) counts(a rolemailruns.Answer) int {
	c.mu.Lock()
	var putOff func(*scripted)
	if a == rolemailruns.NotNow {
		c.offs++
		putOff, c.putOff = c.putOff, nil
	}
	offs := c.offs
	c.mu.Unlock()
	if putOff != nil {
		putOff(c)
	}
	return offs
}

func (c *scripted) knows() (first native.RoleMailCopy, gap uint64, offs int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.copies) > 0 {
		first = c.copies[0]
	}
	return first, c.gap, c.offs
}

func gives(c *scripted) {
	first, _, offs := c.knows()
	c.w.Handle(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, first, offs, c.counts)
}

func givesAll(c *scripted) {
	c.mu.Lock()
	copies, offs := c.copies, c.offs
	c.mu.Unlock()
	for _, m := range copies {
		c.w.Handle(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, m, offs, c.counts)
	}
}

func tellsSilent(c *scripted) {
	c.w.Tell(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, rolemailruns.ToldSilent)
}

func tellsLost(c *scripted) {
	c.w.Tell(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, rolemailruns.ToldLost)
}

func saysPending(c *scripted) {
	c.w.Tell(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, rolemailruns.ToldPending)
}

func tellsTheGap(c *scripted) {
	_, gap, offs := c.knows()
	c.w.Gap(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, gap, offs, c.counts)
}

func tellsTheOlderGap(c *scripted) {
	_, _, offs := c.knows()
	c.w.Gap(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, c.older, offs, c.counts)
}

func beats(c *scripted) { c.w.Heartbeat(false, func(rolemailruns.Beat, time.Duration) {}) }

func saysHeld(c *scripted) {
	c.w.Tell(rolemailruns.Role{Project: "OPS", Name: "reviewer"}, rolemailruns.ToldHeld)
}

func ends(c *scripted) { c.w.Heartbeat(true, func(rolemailruns.Beat, time.Duration) {}) }

func looksAndConfirmsInItsAnswer(c *scripted) {
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: "reviewer", Project: "OPS"})
	c.send(native.RoleCallVerbRead, body, err, func([]byte) { confirms(c) })
}

func confirms(c *scripted) {
	first, _, _ := c.knows()
	body, err := native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: c.held(), Copy: first.Copy, Seq: first.Seq})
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
		needs  []string
		says   string
		finds  bool
	}{
		{
			"a slow answer to the first look does not give the third one five seconds of its own",
			`{"slow": {"read b": 6}, "steps": [{"do": "start"}]}`, nil,
			[]act{soft, {10 * time.Second, looks}, {15 * time.Second, looks}, {20 * time.Second, looks}, {20500 * time.Millisecond, releases}},
			[]string{"read b: lease", "release b epoch"},
			"a release of b goes out while a read has no answer", false,
		},
		{
			"a late look names the holder before this session",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "take", "role": "b"}, {"at": 3.5, "do": "store", "role": "b", "messages": ["plain"]}]}`,
			[]rolemailruns.At{fault("read b 1", "answer_late"), fault("receipt b 1", "request_lost")},
			[]act{{2900 * time.Millisecond, looks}, {3 * time.Second, claims(native.RoleClaimModeHard)}, {3800 * time.Millisecond, readsMail}, {4 * time.Second, gives}, {5100 * time.Millisecond, confirms}, {10200 * time.Millisecond, confirms}},
			[]string{"fault: answer_late", "read b: lease", "receipt b epoch"},
			"after an answer has named another holder", false,
		},
		{
			"the answer to a read that was given up comes beside a new one",
			`{"steps": [{"do": "start"}, {"at": 6, "do": "host_release", "role": "b"}, {"at": 7, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("catchup b 1", "answer_late")},
			[]act{soft, {5 * time.Second, readsMail}, {7200 * time.Millisecond, readsMail}, {9050 * time.Millisecond, readsMail}, {9120 * time.Millisecond, readsMail}},
			[]string{"fault: answer_late", "catchup b: page", "catchup b epoch"},
			"a second read of b's mail goes out while one has no answer", true,
		},
		{
			"the end begins just after a look",
			`{"steps": [{"do": "start"}, {"at": 10.2, "do": "stop"}]}`, nil,
			[]act{soft, {10 * time.Second, looks}, {10250 * time.Millisecond, looks}},
			[]string{"== stop", "read b"},
			"the same read of b goes again", false,
		},
		{
			"a page of a read that was given up holds one more message",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 6, "do": "host_release", "role": "b"}, {"at": 7, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("catchup b 1", "answer_late"), fault("catchup b 2", "page_misses_one")},
			[]act{soft, {5 * time.Second, readsMail}, {7200 * time.Millisecond, readsMail}, {7400 * time.Millisecond, gives}, {9300 * time.Millisecond, readsMail}},
			[]string{"fault: answer_late", "fault: page_misses_one", "host gets b2", "catchup b: page", "catchup b epoch"},
			"the next page of b's mail is read", false,
		},
		{
			"a new hold brings a gap before the message that came first",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 10, "do": "gap", "role": "b"}, {"at": 20, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {10200 * time.Millisecond, readsAnew}, {22200 * time.Millisecond, soft.do}, {22400 * time.Millisecond, readsAnew}, {22600 * time.Millisecond, tellsTheGap}, {22700 * time.Millisecond, gives}, {32 * time.Second, gives}},
			[]string{"host answers gap b", "host answers b1: not now", "host gets b1"},
			"a gap that it put off before has not come again", false,
		},
		{
			"a new read from the start has no answer, and the old page still waits",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}]}`,
			[]rolemailruns.At{fault("catchup b 2", "request_lost")},
			[]act{soft, {5 * time.Second, readsMail}, {6 * time.Second, readsAnew}, {11500 * time.Millisecond, readsMail}},
			[]string{"catchup b: page", "fault: request_lost", "catchup b epoch"},
			"the next page of b's mail is read", true,
		},
		{
			"a put-off gap comes behind its message on a new connection",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 6, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {2500 * time.Millisecond, gives}, {8200 * time.Millisecond, soft.do}, {8400 * time.Millisecond, readsAnew}, {15 * time.Second, gives}},
			[]string{"host answers gap b", "host answers b1: not now", "it is up again", "host gets b1"},
			"a gap that it put off before has not come again", true,
		},
		{
			"a newer gap comes while the answer to the older one is on its way, and the host puts both off",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}, {"at": 2.6, "do": "gap", "role": "b"}]}`,
			[]rolemailruns.At{fault("host b 3", "host_fails")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {2800 * time.Millisecond, readsAnew}, {3750 * time.Millisecond, tellsTheGap}, {12 * time.Second, tellsTheOlderGap}, {13350 * time.Millisecond, tellsTheGap}},
			[]string{"fault: host_fails", "host gets a gap of b", "host answers gap b 946684802600: not now"},
			"and not an older one that this session knows", false,
		},
		{
			"the call for an older gap fails, and the host puts the newer one off with it",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}, {"at": 2.6, "do": "gap", "role": "b"}]}`,
			[]rolemailruns.At{fault("host b 3", "host_fails"), fault("host b 5", "host_fails")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {2800 * time.Millisecond, readsAnew}, {3 * time.Second, tellsTheGap}, {11 * time.Second, tellsTheOlderGap}, {11200 * time.Millisecond, tellsTheGap}, {20 * time.Second, tellsTheOlderGap}, {20200 * time.Millisecond, tellsTheGap}},
			[]string{"fault: host_fails", "fault: host_fails", "host answers gap b 946684802600: not now"},
			"and not an older one that this session knows", false,
		},
		{
			"a message is given again in vain on a new connection, and the next page is read without it",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 6, "do": "break"}]}`,
			[]rolemailruns.At{fault("catchup b 2", "answer_late"), fault("host b 2", "host_not_given")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {8200 * time.Millisecond, soft.do}, {8400 * time.Millisecond, readsAnew}, {12500*time.Millisecond - 50*time.Millisecond, readsAnew}, {12500*time.Millisecond + 20*time.Millisecond, gives}, {12500*time.Millisecond + 500*time.Millisecond, readsMail}},
			[]string{"fault: answer_late", "the host does not get b1", "catchup b: page", "catchup b epoch"},
			"the next page of b's mail is read", true,
		},
		{
			"the end is lost before the first heartbeat, and the rights change before it would go again",
			`{"steps": [{"do": "start"}, {"at": 0.05, "do": "stop"}, {"at": 1, "do": "rights", "rights": "other"}]}`,
			[]rolemailruns.At{fault("end 1", "request_lost")},
			[]act{{60 * time.Millisecond, ends}}, []string{"== stop", "fault: request_lost", "== rights"},
			"the end without an answer has not gone again", false,
		},
		{
			"a message was given in the hold before, and the next page is read without it",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 6, "do": "host_release", "role": "b"}, {"at": 7, "do": "host_claim", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {6100 * time.Millisecond, releases}, {7100 * time.Millisecond, soft.do}, {7400 * time.Millisecond, readsAnew}, {7700 * time.Millisecond, readsMail}},
			[]string{"host answers b1: not now", "release b: done", "claim b: held", "catchup b: page", "catchup b epoch"},
			"the next page of b's mail is read", true,
		},
		{
			"a message is put off while a read is out, and the page after that one is read without it",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {3650 * time.Millisecond, readsAnew}, {3900 * time.Millisecond, readsMail}},
			[]string{"catchup b epoch", "host answers b1: not now", "catchup b: page", "catchup b epoch"},
			"the next page of b's mail is read", false,
		},
		{
			"a message could not be handed over, and the next page is read",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}]}`,
			[]rolemailruns.At{fault("host b 1", "host_not_given")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {8400 * time.Millisecond, readsMail}},
			[]string{"catchup b: page", "the host does not get b1", "catchup b epoch"},
			"the next page of b's mail is read", true,
		},
		{
			"a message could not be handed over, and the next page is read in the same moment",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}]}`,
			[]rolemailruns.At{fault("host b 1", "host_not_given")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {2400 * time.Millisecond, readsMail}},
			[]string{"catchup b: page", "the host does not get b1"},
			"the next page of b's mail is read", true,
		},
		{
			"the answer to a message comes in before the page of a new read, and the next page is read without it",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {5150 * time.Millisecond, readsAnew}, {5400 * time.Millisecond, readsMail}},
			[]string{"host answers b1: not now", "catchup b epoch", "catchup b: page", "catchup b epoch"},
			"the next page of b's mail is read", true,
		},
		{
			"a new read brings a message that is still with the host, and the next page is read",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {2600 * time.Millisecond, readsAnew}, {2900 * time.Millisecond, readsMail}},
			[]string{"host gets b1", "catchup b: page", "catchup b epoch", "host answers b1: handled"},
			"the next page of b's mail is read", false,
		},
		{
			"a new read does not bring a message of the read before it, and the next page is read",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 3, "do": "break"}]}`,
			[]rolemailruns.At{fault("catchup b 2", "page_misses_one")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {5200 * time.Millisecond, soft.do}, {5500 * time.Millisecond, readsAnew}, {5900 * time.Millisecond, gives}, {6200 * time.Millisecond, readsMail}},
			[]string{"catchup b: page", "it is up again", "fault: page_misses_one", "host gets b2", "catchup b epoch"},
			"the next page of b's mail is read", false,
		},
		{
			"a page left a message out, and the message comes before a gap that a later page named",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 5, "do": "gap", "role": "b"}, {"at": 8, "do": "break"}]}`,
			[]rolemailruns.At{fault("catchup b 1", "page_misses_one")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {5200 * time.Millisecond, readsMail}, {5400 * time.Millisecond, tellsTheGap}, {10200 * time.Millisecond, soft.do}, {10500 * time.Millisecond, readsAnew}, {13 * time.Second, gives}},
			[]string{"fault: page_misses_one", "host gets b2", "host answers gap b", "it is up again", "host gets b1"},
			"a gap that it put off before has not come again", false,
		},
		{
			"a gap comes before a message that an earlier page has brought",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}},
			[]string{"catchup b: page", "catchup b epoch", "host gets a gap of b"},
			"the host gets a gap of b before b1", true,
		},
		{
			"a page of older rights has brought a message, and it comes again before a gap that was put off",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 2.25, "do": "rights", "rights": "other"}, {"at": 2.5, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2600 * time.Millisecond, soft.do}, {2900 * time.Millisecond, readsAnew}, {3200 * time.Millisecond, tellsTheGap}, {3400 * time.Millisecond, gives}, {12 * time.Second, gives}},
			[]string{"rights  other", "catchup b: page", "host answers gap b", "host answers b1: not now", "host gets b1"},
			"a gap that it put off before has not come again", true,
		},
		{
			"a gap comes again before the new read has come as far as the page that named it",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 8, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2500 * time.Millisecond, readsMail}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {10200 * time.Millisecond, soft.do}, {10500 * time.Millisecond, readsAnew}, {10900 * time.Millisecond, tellsTheGap}},
			[]string{"host answers gap b", "it is up again", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", true,
		},
		{
			"a gap comes again once the new read is over, whatever it has reached",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 8, "do": "break"}, {"at": 8.2, "do": "take", "role": "b"}, {"at": 9.5, "do": "let_go", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2500 * time.Millisecond, readsMail}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {10200 * time.Millisecond, soft.do}, {10500 * time.Millisecond, readsAnew}, {10900 * time.Millisecond, tellsTheGap}},
			[]string{"host answers gap b", "it is up again", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", false,
		},
		{
			"a gap comes again before the new read has come as far as the message that it stood behind",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain", "put_off"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 8, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2500 * time.Millisecond, readsMail}, {2900 * time.Millisecond, gives}, {3200 * time.Millisecond, readsAnew}, {3500 * time.Millisecond, tellsTheGap}, {10200 * time.Millisecond, soft.do}, {10500 * time.Millisecond, readsAnew}, {10900 * time.Millisecond, tellsTheGap}},
			[]string{"host gets b3", "host gets a gap of b", "host answers b3: not now", "host answers gap b", "it is up again", "host gets a gap of b"},
			"the read has not come as far as its place", true,
		},
		{
			"a gap comes again before a copy of its own page",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 8, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {2600 * time.Millisecond, tellsTheGap}, {10200 * time.Millisecond, soft.do}, {10500 * time.Millisecond, readsAnew}, {10900 * time.Millisecond, tellsTheGap}},
			[]string{"host answers b1: not now", "host answers gap b", "it is up again", "host gets a gap of b"},
			"the host gets a gap of b before b1", false,
		},
		{
			"a page of a read that was given up has brought a message, and it comes again before a gap that was put off",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 2.25, "do": "host_release", "role": "b"}, {"at": 2.27, "do": "host_claim", "role": "b"}, {"at": 2.5, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2600 * time.Millisecond, soft.do}, {2900 * time.Millisecond, readsAnew}, {3200 * time.Millisecond, tellsTheGap}, {3400 * time.Millisecond, gives}, {12 * time.Second, gives}},
			[]string{"catchup b: page", "catchup b: page", "host answers gap b", "host answers b1: not now", "host gets b1"},
			"a gap that it put off before has not come again", true,
		},
		{
			"the late page of an older try has named a gap first, and the gap comes again from there",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "gap", "role": "b"}, {"at": 1.5, "do": "store", "role": "b", "messages": ["plain", "plain", "plain"]}, {"at": 14, "do": "break"}]}`,
			[]rolemailruns.At{fault("catchup b 1", "answer_late")},
			[]act{soft, {2200 * time.Millisecond, readsAnew}, {6250 * time.Millisecond, func(c *scripted) { c.reads(3) }}, {6600 * time.Millisecond, tellsTheGap}, {16200 * time.Millisecond, soft.do}, {16500 * time.Millisecond, readsAnew}, {16900 * time.Millisecond, tellsTheGap}},
			[]string{"fault: answer_late", "host answers gap b", "it is up again", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", false,
		},
		{
			"the host puts off a message from before the break, and a gap comes before the read that it causes",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["off_late", "plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 5, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {2500 * time.Millisecond, readsMail}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {7200 * time.Millisecond, soft.do}, {7500 * time.Millisecond, readsAnew}, {7700 * time.Millisecond, readsMail}, {15 * time.Second, tellsTheGap}},
			[]string{"it is up again", "catchup b: page", "catchup b: page", "host answers b1: not now", "host answers gap b", "host gets a gap of b"},
			"the read has not come as far as its place", true,
		},
		{
			"a gap comes again before a message of its own page, older than the one that it stood behind",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 2.5, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, func(c *scripted) { c.reads(1) }}, {2400 * time.Millisecond, gives}, {2600 * time.Millisecond, readsAnew}, {2900 * time.Millisecond, tellsTheGap}, {12 * time.Second, tellsTheGap}},
			[]string{"host gets b2", "host gets a gap of b", "host answers b2: handled", "host answers gap b", "host gets a gap of b"},
			"the host gets a gap of b before b1", false,
		},
		{
			"another process had put the gap off, and now it stood behind a message of an earlier page",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "gap", "role": "b"}, {"at": 6, "do": "crash"}, {"at": 18.5, "do": "store", "role": "b", "messages": ["off_late"]}, {"at": 18.6, "do": "gap", "role": "b"}, {"at": 31, "do": "break"}]}`,
			[]rolemailruns.At{fault("catchup b 2", "answer_late"), fault("host b 3", "host_fails")},
			slices.Concat(
				in("process-1", act{0, claims(native.RoleClaimModeSoft)}, act{2200 * time.Millisecond, readsMail}, act{2400 * time.Millisecond, tellsTheGap}),
				in("process-2", act{0, waits}, act{0, claims(native.RoleClaimModeSoft)}, act{2200 * time.Millisecond, readsAnew}, act{2800 * time.Millisecond, readsAnew}, act{5 * time.Second, gives}, act{6600 * time.Millisecond, tellsTheOlderGap},
					act{17200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, act{17500 * time.Millisecond, readsAnew}, act{17900 * time.Millisecond, tellsTheOlderGap}),
			),
			[]string{"host answers gap b", "process-2 starts", "host gets b1", "host gets a gap of b", "it is up again", "catchup b: page", "host gets a gap of b"},
			"the host gets a gap of b before b1", true,
		},
		{
			"a gap comes again while the connection is down",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "gap", "role": "b"}, {"at": 8, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {9 * time.Second, tellsTheGap}},
			[]string{"host answers gap b", "the connection breaks", "host gets a gap of b", "it is up again"},
			"while the connection is down", true,
		},
		{
			"a gap that stood only behind a copy of its own page comes again before the first page of a new connection",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 8, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {2600 * time.Millisecond, tellsTheGap}, {10200 * time.Millisecond, soft.do}, {10400 * time.Millisecond, tellsTheGap}},
			[]string{"host answers b1: not now", "host answers gap b", "it is up again", "host gets a gap of b"},
			"order: the host gets a gap of b", false,
		},
		{
			"the host puts off a message from before the break, and the read goes on instead of from the start",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["off_late", "plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 5, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {2500 * time.Millisecond, readsMail}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {7200 * time.Millisecond, soft.do}, {7500 * time.Millisecond, readsAnew}, {13 * time.Second, func(c *scripted) { c.reads(2) }}, {15 * time.Second, tellsTheGap}},
			[]string{"it is up again", "host answers b1: not now", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", true,
		},
		{
			"the host puts off a message from before the break while a read from the start is out, and a gap comes once that read is over",
			`{"slow": {"catchup b": 1.5}, "steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["off_late", "plain", "plain"]}, {"at": 5, "do": "gap", "role": "b"}, {"at": 8.5, "do": "break"}]}`, nil,
			[]act{{0, waits}, soft, {2200 * time.Millisecond, readsMail}, {4 * time.Second, gives}, {4100 * time.Millisecond, readsMail}, {6 * time.Second, readsMail}, {8 * time.Second, tellsTheGap}, {10700 * time.Millisecond, soft.do}, {11 * time.Second, readsAnew}, {13 * time.Second, readsMail}, {20 * time.Second, tellsTheGap}},
			[]string{"it is up again", "host answers b1: not now", "catchup b epoch", "catchup b: page", "catchup b epoch", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", false,
		},
		{
			"the host puts off two messages from before the break in one moment, and the read from the start goes out between them",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["off_late", "off_late"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 5, "do": "break"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, givesAll}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {7200 * time.Millisecond, soft.do}, {9 * time.Second, onPutOff(readsAnew)}, {16 * time.Second, tellsTheGap}},
			[]string{"it is up again", "host answers b1: not now", "host answers b2: not now", "host answers gap b", "catchup b epoch", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", false,
		},
		{
			"the host puts off messages from before the break, and a late page comes from behind what has been read again",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["off_late", "plain", "off_late", "plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 5, "do": "break"}]}`,
			[]rolemailruns.At{fault("catchup b 7", "answer_late")},
			[]act{
				soft, {2200 * time.Millisecond, readsAnew}, {2400 * time.Millisecond, gives}, {2500 * time.Millisecond, readsMail}, {2700 * time.Millisecond, gives}, {2900 * time.Millisecond, readsMail},
				{3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {7200 * time.Millisecond, soft.do}, {7500 * time.Millisecond, readsAnew}, {7700 * time.Millisecond, readsMail}, {8 * time.Second, readsMail},
				{11 * time.Second, readsAnew}, {14 * time.Second, tellsTheGap},
			},
			[]string{"it is up again", "fault: answer_late", "host answers b1: not now", "host answers b3: not now", "catchup b: page", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", true,
		},
		{
			"the rights change three times in one moment, and a page of the first change brings a message",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}, {"at": 2.25, "do": "rights", "rights": "other"}, {"at": 2.25, "do": "rights", "rights": "narrow"}, {"at": 2.25, "do": "rights", "rights": "other"}]}`, nil,
			[]act{soft, {time.Second, saysHeld}, {2 * time.Second, onRights(readsAnew)}, {2600 * time.Millisecond, gives}},
			[]string{"rights  other", "catchup b epoch", "rights  narrow", "rights  other", "catchup b: page", "host gets b1"},
			"which no page brought in the present hold, connection and rights", true,
		},
		{
			"the rights change three times in one moment, and a page of the first change reaches the place of a gap",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain", "plain"]}, {"at": 3, "do": "gap", "role": "b"}, {"at": 8, "do": "rights", "rights": "other"}, {"at": 8, "do": "rights", "rights": "narrow"}, {"at": 8, "do": "rights", "rights": "other"}]}`, nil,
			[]act{soft, {time.Second, saysHeld}, {2200 * time.Millisecond, readsMail}, {3200 * time.Millisecond, readsMail}, {3500 * time.Millisecond, tellsTheGap}, {7 * time.Second, onRights(readsAnew)}, {9 * time.Second, tellsTheGap}},
			[]string{"host answers gap b", "rights  other", "catchup b epoch", "rights  narrow", "rights  other", "catchup b: page", "host gets a gap of b"},
			"the read has not come as far as its place", true,
		},
		{
			"the rights change three times in one moment, and a page of the first change names a gap that a newer one replaces",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "gap", "role": "b"}, {"at": 2.25, "do": "rights", "rights": "other"}, {"at": 2.25, "do": "rights", "rights": "narrow"}, {"at": 2.25, "do": "rights", "rights": "other"}, {"at": 2.4, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {time.Second, saysHeld}, {2 * time.Second, onRights(readsAnew)}, {2600 * time.Millisecond, readsAnew}, {3 * time.Second, tellsTheGap}},
			[]string{"rights  other", "catchup b epoch", "rights  narrow", "rights  other", "catchup b: page", "catchup b: page", "host gets a gap of b"},
			"and not an older one that this session knows", false,
		},
		{
			"a late answer says that the role is held, and the first read of that hold brings a message",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}]}`,
			[]rolemailruns.At{fault("claim b 1", "answer_late"), fault("claim b 2", "request_lost")},
			[]act{soft, {2 * time.Second, soft.do}, {4500 * time.Millisecond, saysHeld}, {5 * time.Second, readsMail}, {5300 * time.Millisecond, gives}},
			[]string{"claim b: held", "host is told: b held", "catchup b: page", "host gets b1"},
			"which no page brought in the present hold, connection and rights", false,
		},
		{
			"a message was given, and only a later try to give it again fails",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}]}`,
			[]rolemailruns.At{fault("host b 2", "host_not_given")},
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {10 * time.Second, gives}, {16 * time.Second, readsMail}},
			[]string{"host answers b1: not now", "the host does not get b1", "catchup b epoch"},
			"the next page of b's mail is read", false,
		},
		{
			"one of two put-off gaps has come again, and a message behind the other one comes",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 2.5, "do": "store", "role": "b", "messages": ["put_off"]}, {"at": 2.6, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {2800 * time.Millisecond, readsAnew}, {3 * time.Second, tellsTheGap}, {3100 * time.Millisecond, gives}, {10 * time.Second, tellsTheOlderGap}, {10200 * time.Millisecond, gives}},
			[]string{"host answers b1: not now", "host gets a gap of b", "host gets b1"},
			"a gap that it put off before has not come again", true,
		},
		{
			"a new look goes beside a release that goes again, long after a look of its own",
			`{"slow": {"read b": 200, "release b": 200}, "steps": [{"do": "start"}]}`, nil,
			[]act{soft, {time.Second, releases}, {3 * time.Second, looks}, {63 * time.Second, releases}, {63200 * time.Millisecond, looks}, {63600 * time.Millisecond, releases}},
			[]string{"release b epoch", "read b", "release b epoch", "read b", "release b epoch"},
			"a release of b goes out while a read has no answer", true,
		},
		{
			"the end is lost before the first heartbeat, and goes no second time",
			`{"steps": [{"do": "start"}, {"at": 0.05, "do": "stop"}]}`,
			[]rolemailruns.At{fault("end 1", "request_lost")},
			[]act{{60 * time.Millisecond, ends}}, []string{"== stop", "end", "fault: request_lost"},
			"the end without an answer has not gone again", true,
		},
		{
			"a gap comes while the answer to a message is on its way, and stands behind that message",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 1, "do": "store", "role": "b", "messages": ["put_off"]}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {4500 * time.Millisecond, tellsTheGap}, {14 * time.Second, gives}},
			[]string{"host answers b1: not now", "host gets a gap of b", "host answers gap b", "host gets b1"},
			"a gap that it put off before has not come again", false,
		},
		{
			"a newer gap comes while the answer to the older one is on its way",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 2.6, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {2800 * time.Millisecond, readsAnew}, {4 * time.Second, tellsTheGap}},
			[]string{"host answers gap b", "host gets a gap of b"},
			"and not an older one that this session knows", false,
		},
		{
			"a newer gap comes once the answer to the older one has arrived",
			`{"steps": [{"do": "start"}, {"at": 0.5, "do": "gap", "role": "b"}, {"at": 2.6, "do": "gap", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, tellsTheGap}, {2800 * time.Millisecond, readsAnew}, {5500 * time.Millisecond, tellsTheGap}},
			[]string{"host answers gap b", "host gets a gap of b"},
			"and not an older one that this session knows", true,
		},
		{
			"the program ends before its first heartbeat",
			`{"steps": [{"do": "start"}, {"at": 0.05, "do": "stop"}]}`, nil, nil, []string{"== stop"},
			"no end has gone out", true,
		},
		{
			"the program ends in one second before its first heartbeat",
			`{"steps": [{"do": "start"}, {"at": 0.05, "do": "stop", "within": 1}]}`, nil, nil, []string{"== stop", "the program is gone"},
			"no end went out", true,
		},
		{
			"the host had handled a message before another holder was named",
			`{"steps": [{"do": "start"}, {"at": 1, "do": "store", "role": "b", "messages": ["plain"]}, {"at": 3.9, "do": "take", "role": "b"}]}`, nil,
			[]act{soft, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {4 * time.Second, looks}, {6 * time.Second, confirms}},
			[]string{"host answers b1: handled", "read b: lease", "receipt b epoch"},
			"after an answer has named another holder", true,
		},
		{
			"a new look goes beside a release, and the release goes again beside it",
			`{"slow": {"read b": 60, "release b": 60}, "steps": [{"do": "start"}]}`, nil,
			[]act{soft, {time.Second, looks}, {6500 * time.Millisecond, releases}, {11600 * time.Millisecond, releases}, {12 * time.Second, looks}, {12050 * time.Millisecond, releases}},
			[]string{"read b", "release b epoch", "read b", "release b epoch"},
			"a release of b goes out while a read has no answer", true,
		},
		{
			"a claim without an answer goes again after five seconds each time",
			`{"slow": {"claim b": 60}, "steps": [{"do": "start"}]}`, nil,
			[]act{{300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {5400 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {10500 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "claim b soft", "claim b soft"},
			"a claim of b goes out while a claim has no answer", false,
		},
		{
			"a claim without an answer goes again each second after five",
			`{"slow": {"claim b": 60}, "steps": [{"do": "start"}]}`, nil,
			[]act{{300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {5400 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {6400 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {7400 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "claim b soft", "claim b soft"},
			"a claim of b goes out while a claim has no answer", true,
		},
		{
			"a look names a session that keeps the role while a claim of seven seconds ago has no answer, and the last one has to wait",
			`{"steps": [{"do": "take", "role": "b"}, {"at": 1, "do": "start"}, {"at": 6, "do": "claims_wait", "for": 400}]}`, []rolemailruns.At{{Call: "claim b 1", Fault: rolemailruns.Fault{Name: "request_lost"}}},
			[]act{soft, {5100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {7 * time.Second, looks}},
			[]string{"claim b: unavailable", "read b: lease"},
			"calls for the word lost", false,
		},
		{
			"a look names a session that keeps the role while a claim of eleven seconds ago has no answer, and the last one has to wait",
			`{"steps": [{"do": "take", "role": "b"}, {"at": 1, "do": "start"}, {"at": 6, "do": "claims_wait", "for": 400}]}`, []rolemailruns.At{{Call: "claim b 1", Fault: rolemailruns.Fault{Name: "request_lost"}}},
			[]act{soft, {5100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11 * time.Second, looks}},
			[]string{"claim b: unavailable", "read b: lease"},
			"calls for the word lost", true,
		},
		{
			"a refusal names a session that keeps the role, and the host hears it only once a claim of ten seconds ago is settled",
			`{"steps": [{"do": "take", "role": "b"}, {"at": 1, "do": "start"}]}`, []rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{soft, {3 * time.Second, claims(native.RoleClaimModeSoft)}, {9900 * time.Millisecond, looks}, {10100 * time.Millisecond, tellsLost}},
			[]string{"claim b: refused", "read b: lease", "host is told: b lost"},
			"calls for the word lost", false,
		},
		{
			"the host hears lost at the start of the program while a claim of two seconds ago has no answer",
			`{"steps": [{"do": "take", "role": "b"}, {"at": 1, "do": "start"}]}`, []rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{soft, {2 * time.Second, looks}, {2300 * time.Millisecond, tellsLost}},
			[]string{"read b: lease", "host is told: b lost"},
			"before can still win", true,
		},
		{
			"the host hears lost after a hold and a pending while a claim has no answer",
			`{"steps": [{"do": "start"}, {"at": 10, "do": "take", "role": "b"}]}`, []rolemailruns.At{fault("claim b 2", "request_lost")},
			[]act{soft, {200 * time.Millisecond, saysHeld}, {11 * time.Second, claims(native.RoleClaimModeSoft)}, {11200 * time.Millisecond, saysPending}, {12 * time.Second, looks}, {12200 * time.Millisecond, tellsLost}},
			[]string{"host is told: b held", "host is told: b pending", "host is told: b lost"},
			"before can still win", false,
		},
		{
			"the host hears lost by a look while a claim of four seconds ago has no answer, and no claim follows",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "claims_wait", "for": 20}, {"at": 1, "do": "start"}, {"at": 1.2, "do": "host_claim", "role": "b"}, {"at": 10, "do": "let_go", "role": "b"}]}`, []rolemailruns.At{{Call: "claim b 1", Fault: rolemailruns.Fault{Name: "request_lost"}}},
			[]act{{300 * time.Millisecond, soft.do}, {3300 * time.Millisecond, soft.do}, {4300 * time.Millisecond, looks}, {4600 * time.Millisecond, tellsLost}},
			[]string{"claim b: unavailable", "read b: lease", "host is told: b lost"},
			"the host wants role b and nobody else holds it", true,
		},
		{
			"the host hears lost by a look while a claim of six seconds ago has no answer, and no claim follows",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "claims_wait", "for": 20}, {"at": 1, "do": "start"}, {"at": 1.2, "do": "host_claim", "role": "b"}, {"at": 10, "do": "let_go", "role": "b"}]}`, []rolemailruns.At{{Call: "claim b 1", Fault: rolemailruns.Fault{Name: "request_lost"}}},
			[]act{{300 * time.Millisecond, soft.do}, {5400 * time.Millisecond, soft.do}, {6400 * time.Millisecond, looks}, {6700 * time.Millisecond, tellsLost}},
			[]string{"claim b: unavailable", "read b: lease", "host is told: b lost"},
			"the host wants role b and nobody else holds it", false,
		},
		{
			"a look from before the host's second word names a holder that keeps the role, and no claim follows that word",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "start"}, {"at": 6, "do": "host_claim", "role": "b"}, {"at": 7.2, "do": "host_claim", "role": "b"}, {"at": 80, "do": "let_go", "role": "b"}]}`, []rolemailruns.At{fault("claim b 2", "answer_unavailable")},
			[]act{{0, beats}, {200 * time.Millisecond, soft.do}, {400 * time.Millisecond, tellsLost}, {6100 * time.Millisecond, soft.do}, {6900 * time.Millisecond, looks}, {7300 * time.Millisecond, tellsLost}},
			[]string{"claim b: unavailable", "read b: lease", "host_claim b", "host is told: b lost"},
			"no claim has gone out for it", true,
		},
		{
			"a look from before the host's second word names a holder that keeps the role, and the claim for that word goes after its wait",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "start"}, {"at": 6, "do": "host_claim", "role": "b"}, {"at": 7.2, "do": "host_claim", "role": "b"}, {"at": 80, "do": "let_go", "role": "b"}]}`, []rolemailruns.At{fault("claim b 2", "answer_unavailable")},
			[]act{{0, beats}, {200 * time.Millisecond, soft.do}, {400 * time.Millisecond, tellsLost}, {6100 * time.Millisecond, soft.do}, {6900 * time.Millisecond, looks}, {18500 * time.Millisecond, soft.do}, {18700 * time.Millisecond, tellsLost}},
			[]string{"claim b: unavailable", "read b: lease", "host_claim b", "claim b soft", "host is told: b lost"},
			"no claim has gone out for it", false,
		},
		{
			"the host asks again, and its claim goes beside one that is out for longer than five seconds",
			`{"slow": {"claim b": 60}, "steps": [{"do": "start"}, {"at": 6, "do": "host_claim", "role": "b"}]}`, nil,
			[]act{{300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {5400 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {6050 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11200 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "claim b soft", "claim b soft"},
			"a claim of b goes out while a claim has no answer", false,
		},
		{
			"a look goes at the superseded of a receipt's next try, beside a release",
			`{"slow": {"receipt b": 7, "release b": 20}, "steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"do": "start"}, {"at": 9, "do": "take", "role": "b"}]}`,
			nil,
			[]act{soft, {time.Second, readsMail}, {10 * time.Second, confirms}, {15500 * time.Millisecond, confirms}, {20 * time.Second, releases}, {22620 * time.Millisecond, looks}},
			[]string{"receipt b: superseded", "release b", "receipt b: superseded"},
			"a read of b goes out while a release has no answer", false,
		},
		{
			"a look goes between the two, beside the release",
			`{"slow": {"receipt b": 7, "release b": 20}, "steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"do": "start"}, {"at": 9, "do": "take", "role": "b"}]}`,
			nil,
			[]act{soft, {time.Second, readsMail}, {10 * time.Second, confirms}, {15500 * time.Millisecond, confirms}, {20 * time.Second, releases}, {21000 * time.Millisecond, looks}},
			[]string{"receipt b: superseded", "release b", "receipt b: superseded"},
			"a read of b goes out while a release has no answer", true,
		},
		{
			"a look has gone since the first superseded, and one more goes at the second",
			`{"slow": {"receipt b": 7, "release b": 20}, "steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"do": "start"}, {"at": 9, "do": "take", "role": "b"}]}`,
			nil,
			[]act{soft, {time.Second, readsMail}, {10 * time.Second, confirms}, {15500 * time.Millisecond, confirms}, {20 * time.Second, releases}, {18000 * time.Millisecond, looks}, {22620 * time.Millisecond, looks}},
			[]string{"receipt b: superseded", "release b", "receipt b: superseded"},
			"a read of b goes out while a release has no answer", true,
		},
		{
			"a page says claim_again just after the claim has gone again",
			`{"slow": {"claim b": 1}, "steps": [{"do": "start"}, {"at": 20, "do": "lose_leases"}]}`,
			[]rolemailruns.At{fault("claim b 2", "request_lost"), fault("claim b 3", "request_lost")},
			[]act{soft, {20100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {25200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {25220 * time.Millisecond, readsMail}, {25330 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "claim b soft", "claim b soft", "catchup b: claim_again", "claim b soft"},
			"a claim of b goes out while a claim has no answer", false,
		},
		{
			"a page shows a new gap after an earlier try of the read has been told to wait",
			`{"slow": {"catchup b": 0.7}, "steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"do": "start"}, {"at": 8, "do": "lose_mail", "role": "b", "count": 1}, {"at": 8.1, "do": "store", "role": "b", "messages": ["plain"]}]}`,
			[]rolemailruns.At{fault("catchup b 2", "answer_unavailable")},
			[]act{{0, beats}, soft, {200 * time.Millisecond, saysHeld}, {2200 * time.Millisecond, readsMail}, {4400 * time.Millisecond, gives}, {8500 * time.Millisecond, readsMail}, {8900 * time.Millisecond, readsMail}},
			[]string{"catchup b: page", "catchup b: unavailable", "that page shows a new gap of b"},
			"later the mail is not read from its start", false,
		},
		{
			"a page says claim_again and then two claims go",
			`{"slow": {"claim b": 1}, "steps": [{"do": "start"}, {"at": 20, "do": "lose_leases"}]}`,
			[]rolemailruns.At{fault("claim b 2", "request_lost"), fault("claim b 3", "request_lost")},
			[]act{soft, {20100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {25200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {25220 * time.Millisecond, readsMail}, {25330 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {25600 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "claim b soft", "claim b soft", "catchup b: claim_again", "claim b soft"},
			"a claim of b goes out while a claim has no answer", true,
		},
		{
			"the host asks again, and the claim goes each second from then on",
			`{"slow": {"claim b": 60}, "steps": [{"do": "start"}, {"at": 6, "do": "host_claim", "role": "b"}]}`, nil,
			[]act{{300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {5400 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {6050 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {7050 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {8050 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "claim b soft", "claim b soft"},
			"a claim of b goes out while a claim has no answer", true,
		},
		{
			"a pause holds back the first claim for a word of the host, and the next one goes at once",
			`{"steps": [{"do": "start"}, {"at": 5, "do": "own_name", "for": 600}, {"at": 80, "do": "host_claim", "role": "b"}]}`, nil,
			[]act{soft, {10 * time.Second, looks}, {10200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {81 * time.Second, looks}, {82 * time.Second, claims(native.RoleClaimModeSoft)}, {82200 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "read b: no_lease", "claim b soft", "host_claim b", "read b: no_lease", "claim b soft", "claim b: refused", "claim b soft"},
			"no spin", false,
		},
		{
			"the next one goes at once, and one more a tenth of a second after its answer",
			`{"steps": [{"do": "start"}, {"at": 5, "do": "own_name", "for": 600}, {"at": 80, "do": "host_claim", "role": "b"}]}`, nil,
			[]act{soft, {10 * time.Second, looks}, {10200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {81 * time.Second, looks}, {82 * time.Second, claims(native.RoleClaimModeSoft)}, {82200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {82400 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b soft", "read b: no_lease", "claim b soft", "host_claim b", "read b: no_lease", "claim b soft", "claim b: refused", "claim b soft", "claim b: refused", "claim b soft"},
			"a claim of b follows a claim_again or no_lease", true,
		},
		{
			"a claim was told to wait, the host hears that the role is lost, and the claim goes after its wait",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "claims_wait", "for": 20}, {"at": 1, "do": "start"}]}`, nil,
			[]act{soft, {2 * time.Second, looks}, {2300 * time.Millisecond, tellsLost}, {25 * time.Second, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b: unavailable", "read b: lease", "host is told: b lost", "claim b soft"},
			"the host was told that the role is lost, and has not asked for it again", true,
		},
		{
			"a claim after a claim_again was told to wait for one second, and it goes after that",
			`{"steps": [{"do": "start"}, {"at": 20, "do": "lose_leases"}, {"at": 20.05, "do": "claims_wait", "for": 1}]}`, nil,
			[]act{soft, {20100 * time.Millisecond, readsMail}, {20300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {21600 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"catchup b: claim_again", "claim b soft", "claim b: unavailable", "claim b soft"},
			"follows a claim_again or no_lease", false,
		},
		{
			"a claim after a claim_again was told to wait for one second, and it goes after that although a no_lease has come meanwhile",
			`{"steps": [{"do": "start"}, {"at": 20, "do": "lose_leases"}, {"at": 20.05, "do": "claims_wait", "for": 1}]}`, nil,
			[]act{soft, {20100 * time.Millisecond, readsMail}, {20300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {20600 * time.Millisecond, looks}, {21600 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"catchup b: claim_again", "claim b soft", "claim b: unavailable", "read b: no_lease", "claim b soft"},
			"follows a claim_again or no_lease", true,
		},
		{
			"a claim waits, the host asks by force, a look names a holder, and the next look names one with a later epoch",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "claims_wait", "for": 400}, {"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 10, "do": "take", "role": "b"}]}`, nil,
			[]act{soft, {5 * time.Second, looks}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"claim b: unavailable", "host_claim b", "read b: lease", "take b", "read b: lease", "host is told: b lost"},
			"no claim by force has gone out for it", false,
		},
		{
			"a claim waits, the host asks by force, and both looks name the holder with the same epoch",
			`{"steps": [{"do": "take", "role": "b"}, {"do": "claims_wait", "for": 400}, {"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}]}`, nil,
			[]act{soft, {5 * time.Second, looks}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"claim b: unavailable", "host_claim b", "read b: lease", "read b: lease", "host is told: b lost"},
			"no claim by force has gone out for it", true,
		},
		{
			"a claim by force that names no epoch waits, and a look names a session that has taken the role since",
			`{"steps": [{"do": "claims_wait", "for": 120}, {"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 10, "do": "take", "role": "b"}]}`, nil,
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeHard)}, {20 * time.Second, looks}, {20300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "read b: no_lease", "claim b hard", "claim b: unavailable", "take b", "read b: lease", "host is told: b lost"},
			"no claim by force has gone out for it", false,
		},
		{
			"after no_lease the claim for a word by force goes softly and has no answer, and a look names a session that has taken the role since",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 10, "do": "take", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "read b: no_lease", "claim b soft", "take b", "read b: lease", "host is told: b lost"},
			"no claim by force has gone out for it", false,
		},
		{
			"after no_lease the claim for a word by force goes softly and has no answer, a look names a session that has taken the role since, and that one lets it go",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 10, "do": "take", "role": "b"}, {"at": 100, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"read b: no_lease", "claim b soft", "take b", "read b: lease", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", false,
		},
		{
			"a claim by force that names no epoch has no answer, and a look names a session that has taken the role since",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 10, "do": "take", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeHard)}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"read b: no_lease", "claim b hard", "take b", "read b: lease", "host is told: b lost"},
			"no claim by force has gone out for it", false,
		},
		{
			"a no_lease from before the word by force lets no soft claim stand for it",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 4.5, "do": "take", "role": "b"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}]}`, nil,
			[]act{{3 * time.Second, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {4600 * time.Millisecond, tellsLost}},
			[]string{"read b: no_lease", "take b", "host_claim b", "claim b soft", "claim b: refused", "host is told: b lost"},
			"no claim by force has gone out for it", true,
		},
		{
			"after no_lease a claim for a word by force goes softly, and the next one by force",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11 * time.Second, looks}, {11200 * time.Millisecond, claims(native.RoleClaimModeHard)}},
			[]string{"read b: no_lease", "claim b soft", "read b: no_lease", "claim b hard", "claim b: held"},
			"goes out by force without an epoch, and none has just been refused without a name", true,
		},
		{
			"a claim by force without an epoch has no answer, the next one goes softly, and its refusal names nobody",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 2, "do": "take_unseen", "role": "b"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 100, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claims(native.RoleClaimModeHard)}, {11 * time.Second, looks}, {11200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11500 * time.Millisecond, tellsLost}},
			[]string{"read b: no_lease", "claim b hard", "read b: no_lease", "claim b soft", "claim b: refused", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", true,
		},
		{
			"the host asks by force, the first look finds nobody, and before a claim can go the next one names a session that has taken the role since",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 6, "do": "take", "role": "b"}, {"at": 100, "do": "let_go", "role": "b"}]}`, nil,
			[]act{{4100 * time.Millisecond, looks}, {7 * time.Second, looks}, {7300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "read b: no_lease", "take b", "read b: lease", "host is told: b lost", "let_go b"},
			"for it", false,
		},
		{
			"a claim for a soft word has no answer, a look names a session that has taken the role since, and that one lets it go",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b"}, {"at": 10, "do": "take", "role": "b"}, {"at": 100, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "claim b soft", "take b", "read b: lease", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", false,
		},
		{
			"a claim by force that names an epoch has no answer, a look names a session that has taken the role since with a later one, and that one lets it go",
			`{"steps": [{"do": "take", "role": "b"}, {"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 10, "do": "take", "role": "b"}, {"at": 100, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claimsWhatItFound}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "read b: lease", "claim b hard", "take b", "read b: lease", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", false,
		},
		{
			"a claim by force that names an epoch has no answer, and a later look names the same holder",
			`{"steps": [{"do": "take", "role": "b"}, {"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b", "by_force": true}, {"at": 100, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4100 * time.Millisecond, looks}, {4300 * time.Millisecond, claimsWhatItFound}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "read b: lease", "claim b hard", "read b: lease", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", true,
		},
		{
			"a claim for a soft word has no answer, and a look names a session that has handed the role back",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 5, "do": "host_claim", "role": "b"}, {"at": 8, "do": "take", "role": "b"}, {"at": 10, "do": "hand_back", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{4300 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {11 * time.Second, looks}, {11300 * time.Millisecond, tellsLost}},
			[]string{"host_claim b", "claim b soft", "hand_back b", "read b: lease", "host is told: b lost"},
			"the host wants role b and nobody else holds it", true,
		},
		{
			"a claim for a soft word is refused by a session that hands the role back, and a look from before that refusal names one that has taken the role since",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 2, "do": "take", "role": "b"}, {"at": 3, "do": "hand_back", "role": "b"}, {"at": 5, "do": "host_claim", "role": "b"}, {"at": 5.252, "do": "take", "role": "b"}, {"at": 100, "do": "let_go", "role": "b"}]}`, nil,
			[]act{{4200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {4210 * time.Millisecond, looks}, {4500 * time.Millisecond, tellsLost}},
			[]string{"claim b soft", "read b", "claim b: refused", "read b: lease", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", true,
		},
		{
			"a claim for a soft word is refused by a session that hands the role back, and a look from after that refusal names one that has taken the role since",
			`{"steps": [{"at": 1, "do": "start"}, {"at": 2, "do": "take", "role": "b"}, {"at": 3, "do": "hand_back", "role": "b"}, {"at": 5, "do": "host_claim", "role": "b"}, {"at": 5.252, "do": "take", "role": "b"}, {"at": 100, "do": "let_go", "role": "b"}]}`, nil,
			[]act{{4200 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {4400 * time.Millisecond, looks}, {4700 * time.Millisecond, tellsLost}},
			[]string{"claim b soft", "claim b: refused", "read b", "read b: lease", "host is told: b lost", "let_go b"},
			"the host wants role b and nobody else holds it", false,
		},
		{
			"no claim has an answer, the host lets the role go and asks again, and hears two minutes after that word that it stands still",
			`{"steps": [{"do": "start"}, {"at": 78, "do": "host_release", "role": "b"}, {"at": 88, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost"), fault("claim b 2", "request_lost")},
			[]act{soft, {88100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {208 * time.Second, tellsSilent}},
			[]string{"claim b soft", "host_release b", "host_claim b", "claim b soft", "host is told: b no answer"},
			"has no answer, and it has waited for", false,
		},
		{
			"no claim has an answer, the host lets the role go and asks again, and hears two minutes after it let go that the role stands still",
			`{"steps": [{"do": "start"}, {"at": 78, "do": "host_release", "role": "b"}, {"at": 88, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost"), fault("claim b 2", "request_lost")},
			[]act{soft, {88100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {207 * time.Second, tellsSilent}},
			[]string{"claim b soft", "host_release b", "host_claim b", "claim b soft", "host is told: b no answer"},
			"has no answer, and it has waited for", true,
		},
		{
			"no claim has an answer, the host asks again without letting the role go, and hears two minutes after the first claim that it stands still",
			`{"steps": [{"do": "start"}, {"at": 78, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost"), fault("claim b 2", "request_lost")},
			[]act{soft, {78100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {121 * time.Second, tellsSilent}},
			[]string{"claim b soft", "host_claim b", "claim b soft", "host is told: b no answer"},
			"has no answer, and it has waited for", false,
		},
		{
			"a release has no answer, the host asks again, and hears two minutes after it let go that the role stands still",
			`{"steps": [{"do": "start"}, {"at": 78, "do": "host_release", "role": "b"}, {"at": 100, "do": "host_claim", "role": "b"}]}`,
			[]rolemailruns.At{fault("release b 1", "request_lost")},
			[]act{soft, {78100 * time.Millisecond, releases}, {198500 * time.Millisecond, tellsSilent}},
			[]string{"claim b: held", "host_release b", "release b epoch", "host_claim b", "host is told: b no answer"},
			"has no answer, and it has waited for", false,
		},
		{
			"new rights cut a release that is then answered, and a look goes beside the next release at once",
			`{"slow": {"release b": 7}, "steps": [{"do": "start"}, {"at": 2, "do": "host_release", "role": "b"}, {"at": 6, "do": "rights", "rights": "other"}, {"at": 12, "do": "host_claim", "role": "b"}, {"at": 20, "do": "host_release", "role": "b"}]}`, nil,
			[]act{{100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {300 * time.Millisecond, saysHeld}, {2100 * time.Millisecond, releases}, {6100 * time.Millisecond, beats}, {12100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {12400 * time.Millisecond, saysHeld}, {20100 * time.Millisecond, releases}, {20200 * time.Millisecond, looks}},
			[]string{"release b epoch", "== rights", "release b: done", "host_release b", "release b epoch", "read b"},
			"a read of b goes out while a release has no answer", true,
		},
		{
			"new rights cut a claim that is then answered, and a look goes beside the next claim at once",
			`{"slow": {"claim b": 7}, "steps": [{"do": "start"}, {"at": 4, "do": "rights", "rights": "other"}]}`, nil,
			[]act{{100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {4100 * time.Millisecond, beats}, {20 * time.Second, claims(native.RoleClaimModeSoft)}, {20100 * time.Millisecond, looks}},
			[]string{"claim b soft", "== rights", "claim b: held", "claim b soft", "read b"},
			"a read of b goes out while a claim has no answer", true,
		},
		{
			"new rights cut a look that is then answered, and a claim goes beside the next look at once",
			`{"slow": {"read b": 7}, "steps": [{"do": "start"}, {"at": 4, "do": "rights", "rights": "other"}]}`, nil,
			[]act{{100 * time.Millisecond, looks}, {4100 * time.Millisecond, beats}, {20 * time.Second, looks}, {20100 * time.Millisecond, claims(native.RoleClaimModeSoft)}},
			[]string{"read b", "== rights", "read b: no_lease", "read b", "claim b soft"},
			"a claim of b goes out while a read has no answer", true,
		},
		{
			"new rights cut a release that never arrives, and a look goes beside its next try five seconds after the first",
			`{"slow": {"release b": 7}, "steps": [{"do": "start"}, {"at": 2, "do": "host_release", "role": "b"}, {"at": 6, "do": "rights", "rights": "other"}]}`,
			[]rolemailruns.At{fault("release b 1", "request_lost")},
			[]act{{100 * time.Millisecond, claims(native.RoleClaimModeSoft)}, {300 * time.Millisecond, saysHeld}, {2100 * time.Millisecond, releases}, {6100 * time.Millisecond, beats}, {6200 * time.Millisecond, releases}, {7200 * time.Millisecond, looks}},
			[]string{"release b epoch", "== rights", "release b epoch", "read b"},
			"a read of b goes out while a release has no answer", false,
		},
		{
			"a look names another session, and its answer brings a receipt that was ready before",
			`{"steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"do": "start"}, {"at": 4, "do": "take", "role": "b"}]}`, nil,
			[]act{soft, {300 * time.Millisecond, saysHeld}, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {5300 * time.Millisecond, looksAndConfirmsInItsAnswer}},
			[]string{"host answers b1: handled", "read b: lease", "receipt b"},
			"after an answer has named another holder", true,
		},
		{
			"a look names another session in the moment in which the library hears that the host is done, and the receipt goes",
			`{"steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"do": "start"}, {"at": 4, "do": "take", "role": "b"}]}`, nil,
			[]act{soft, {300 * time.Millisecond, saysHeld}, {2200 * time.Millisecond, readsMail}, {2400 * time.Millisecond, gives}, {5100 * time.Millisecond, looksAndConfirmsInItsAnswer}},
			[]string{"host answers b1: handled", "read b: lease", "receipt b"},
			"after an answer has named another holder", false,
		},
		{
			"each claim is refused in the own name while a look still names the other process, and the host hears nothing",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}, {"at": 20, "do": "own_name", "for": 700}, {"at": 80, "do": "take_own", "role": "b"}]}`, nil,
			[]act{soft, {200 * time.Millisecond, saysPending}, {30 * time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {200 * time.Second, claims(native.RoleClaimModeSoft)}, {350 * time.Second, looks}, {600 * time.Second, looks}},
			[]string{"host is told: b pending", "== own_name", "claim b: refused", "read b: lease", "claim b: refused", "read b: lease", "read b: lease"},
			"was refused in the session's own name for", false,
		},
		{
			"the host has not heard pending, a look names the other process, and the host hears nothing",
			`{"steps": [{"do": "start"}, {"do": "own_name", "for": 700}, {"at": 80, "do": "take_own", "role": "b"}]}`, nil,
			[]act{{time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {200 * time.Second, claims(native.RoleClaimModeSoft)}, {350 * time.Second, looks}, {400 * time.Second, claims(native.RoleClaimModeSoft)}},
			[]string{"claim b: refused", "read b: lease", "claim b: refused", "read b: lease"},
			"was refused in the session's own name for", true,
		},
		{
			"a look still names the other process, and the host hears two minutes after the first claim without an answer that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}]}`,
			[]rolemailruns.At{fault("claim b 2", "request_lost")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {400 * time.Millisecond, saysPending}, {5 * time.Second, soft.do}, {80 * time.Second, looks}, {126 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b soft", "read b: lease", "host is told: b no answer"},
			"has no answer, and it has waited for", false,
		},
		{
			"a look still names the other process, and the host hears less than two minutes after the first claim without an answer that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}]}`,
			[]rolemailruns.At{fault("claim b 2", "request_lost")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {400 * time.Millisecond, saysPending}, {5 * time.Second, soft.do}, {80 * time.Second, looks}, {124 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b soft", "read b: lease", "host is told: b no answer"},
			"has no answer, and it has waited for", true,
		},
		{
			"a claim is told to wait and the next one has no answer, and the host hears two minutes after the one that had to wait that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}]}`,
			[]rolemailruns.At{fault("claim b 2", "answer_unavailable"), fault("claim b 3", "request_lost")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {400 * time.Millisecond, saysPending}, {5 * time.Second, soft.do}, {30 * time.Second, soft.do}, {80 * time.Second, looks}, {126 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b: unavailable", "claim b soft", "read b: lease", "host is told: b no answer"},
			"has no answer, and it has waited for", true,
		},
		{
			"a claim has an answer that cannot be read, and the host hears two minutes after that claim that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}]}`,
			[]rolemailruns.At{fault("claim b 2", "answer_unreadable")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {400 * time.Millisecond, saysPending}, {5 * time.Second, soft.do}, {80 * time.Second, looks}, {126 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b: an answer that cannot be read", "read b: lease"},
			"has no answer, and it has waited for", false,
		},
		{
			"a claim has an answer that cannot be read, a look names the other process, and the host hears two minutes after the look that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}]}`,
			[]rolemailruns.At{fault("claim b 2", "answer_unreadable")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {400 * time.Millisecond, saysPending}, {5 * time.Second, soft.do}, {80 * time.Second, looks}, {205 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b: an answer that cannot be read", "read b: lease"},
			"has been settled for", false,
		},
		{
			"a claim is cut off, the next one is refused without a name, a look from five seconds after the first finds nobody, and the host hears lost",
			`{"slow": {"claim b": 3, "read b": 2}, "steps": [{"do": "take_unseen", "role": "b"}, {"do": "start"}, {"at": 1, "do": "break"}, {"at": 7, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {3050 * time.Millisecond, beats}, {3100 * time.Millisecond, soft.do}, {5200 * time.Millisecond, looks}, {7500 * time.Millisecond, tellsLost}},
			[]string{"== the connection breaks", "claim b: refused", "read b: no_lease", "host is told: b lost"},
			"since the refusal a read has said that nobody holds it", true,
		},
		{
			"a claim is cut off, the next one is refused without a name, a look from five seconds after the first finds nobody, and one more claim goes",
			`{"slow": {"claim b": 3, "read b": 2}, "steps": [{"do": "take_unseen", "role": "b"}, {"do": "start"}, {"at": 1, "do": "break"}, {"at": 7, "do": "let_go", "role": "b"}]}`,
			[]rolemailruns.At{fault("claim b 1", "request_lost")},
			[]act{{0, beats}, {100 * time.Millisecond, soft.do}, {3050 * time.Millisecond, beats}, {3100 * time.Millisecond, soft.do}, {5200 * time.Millisecond, looks}, {7500 * time.Millisecond, soft.do}, {10800 * time.Millisecond, saysHeld}},
			[]string{"== the connection breaks", "claim b: refused", "read b: no_lease", "claim b soft", "host is told: b held"},
			"the host wants role b and nobody else holds it", false,
		},
		{
			"each answer names the other process, and the host hears that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}]}`, nil,
			[]act{soft, {200 * time.Millisecond, saysPending}, {60 * time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {130 * time.Second, claims(native.RoleClaimModeSoft)}, {180 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b: refused", "read b: lease", "claim b: refused", "host is told: b no answer"},
			"has no answer, and it has waited for", true,
		},
		{
			"a look names the other process while each claim has to wait, and the host hears two minutes after the first of these claims that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}, {"at": 5, "do": "claims_wait", "for": 300}]}`, nil,
			[]act{soft, {200 * time.Millisecond, saysPending}, {10 * time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {131 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b: unavailable", "read b: lease", "host is told: b no answer"},
			"has no answer, and it has waited for", true,
		},
		{
			"a look names the other process while each claim has to wait, and the host hears two minutes after the look that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}, {"at": 5, "do": "claims_wait", "for": 300}]}`, nil,
			[]act{soft, {200 * time.Millisecond, saysPending}, {10 * time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {211 * time.Second, tellsSilent}},
			[]string{"claim b: refused", "host is told: b pending", "claim b: unavailable", "read b: lease", "host is told: b no answer"},
			"has no answer, and it has waited for", false,
		},
		{
			"a look still names the other process, and the host hears less than two minutes later that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}, {"at": 20, "do": "own_name", "for": 700}, {"at": 80, "do": "take_own", "role": "b"}]}`, nil,
			[]act{soft, {200 * time.Millisecond, saysPending}, {30 * time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {150 * time.Second, tellsSilent}},
			[]string{"host is told: b pending", "claim b: refused", "read b: lease", "host is told: b no answer"},
			"has no answer, and it has waited for", true,
		},
		{
			"a look still names the other process, and the host hears two minutes later that the role stands still",
			`{"steps": [{"do": "take_own", "role": "b"}, {"do": "start"}, {"at": 20, "do": "own_name", "for": 700}, {"at": 80, "do": "take_own", "role": "b"}]}`, nil,
			[]act{soft, {200 * time.Millisecond, saysPending}, {30 * time.Second, claims(native.RoleClaimModeSoft)}, {90 * time.Second, looks}, {120 * time.Second, claims(native.RoleClaimModeSoft)}, {211 * time.Second, tellsSilent}},
			[]string{"host is told: b pending", "claim b: refused", "read b: lease", "claim b: refused", "host is told: b no answer"},
			"has no answer, and it has waited for", false,
		},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			run := rolemailruns.Run{Faults: order.faults}
			if err := json.Unmarshal([]byte(order.script), &run.Script); err != nil {
				t.Fatal(err)
			}
			out := rolemailruns.Play(t, runs, run, sampleWaits, func(w *rolemailruns.Outside, env rolemailruns.Env) rolemailruns.Client {
				c := &scripted{w: w, env: env, patience: time.Second}
				for _, a := range order.acts {
					time.AfterFunc(a.at, func() { a.do(c) })
				}
				return c
			})
			at := 0
			for _, needed := range order.needs {
				i := slices.IndexFunc(out.Log[at:], func(line string) bool { return strings.Contains(line, needed) })
				if i < 0 {
					t.Fatalf("no %q comes in its order:\n%s", needed, strings.Join(out.Log, "\n"))
				}
				at += i + 1
			}
			if found := slices.ContainsFunc(out.Broken, func(s string) bool { return strings.Contains(s, order.says) }); found != order.finds {
				t.Errorf("%q is found %t, want %t:\n%s", order.says, found, order.finds, strings.Join(out.Log, "\n"))
			}
		})
	}
}
