package nativeclient_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const judgedMe = "01a2a80a-e8ad-7241-9081-1218b905fe01"

var judgedNames = map[string]holderName{
	"me": {judgedMe, "process-1"}, "twin": {judgedMe, "process-0"}, "nobody": nobodyHas, "": notNamed,
	"B": {"01a2a80a-e8ad-7241-9081-1218b905fdad", "other"}, "C": {"01a2a80a-e8ad-7241-9081-1218b905bbb0", "other"},
}

func judgedAnswer(verb string, words []string) []byte {
	encoded := func(raw []byte, err error) []byte {
		if err != nil {
			panic(err)
		}
		return raw
	}
	number := func(i int) uint64 {
		n, err := strconv.ParseUint(words[i], 10, 64)
		if err != nil {
			panic(err)
		}
		return n
	}
	holder := func(who string) *native.RoleLeaseHolder {
		return &native.RoleLeaseHolder{
			Session: judgedNames[who].session, ClientInstanceID: judgedNames[who].process, HolderState: native.HolderLive, HandedBack: len(words) > 3,
		}
	}
	wait := uint64(0)
	if words[0] == "wait" {
		wait, words[0] = number(1)*1000, native.RoleEndResultUnavailable
	}
	switch verb {
	case native.RoleCallVerbClaim:
		if words[0] == native.RoleClaimRefusalNotAllowed {
			return encoded(native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: words[0]}))
		}
		a := native.RoleClaimAnswer{Result: words[0], RetryAfterMs: wait}
		switch a.Result {
		case native.RoleClaimResultHeld:
			a.HolderEpoch = number(1)
		case native.RoleClaimResultRefused:
			a.Reason, a.Holder = native.RoleClaimRefusalHeldByOther, holder(words[1])
		}
		return encoded(native.EncodeRoleClaimAnswer(a))
	case native.RoleCallVerbRead:
		a := native.RoleLeaseRead{Result: native.LeaseResult(words[0]), RetryAfterMs: wait}
		if a.Result == native.LeaseResultLease {
			if a.HolderEpoch = number(1); words[2] != "nobody" {
				a.Holder = holder(words[2])
			}
		}
		return encoded(native.EncodeRoleLeaseRead(a))
	case native.RoleCallVerbCatchup:
		return encoded(native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: words[0], RetryAfterMs: wait}))
	}
	return encoded(native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: words[0], RetryAfterMs: wait}))
}

// judges plays one line for each second at which something happens: what the host says or hears, a call
// that goes out, or the answer to one, which is called by its number.
func judges(j *judge, script string) time.Time {
	var calls []*outgoing
	var at time.Time
	for line := range strings.SplitSeq(script, ";") {
		when, what, _ := strings.Cut(strings.TrimSpace(line), " ")
		seconds, err := strconv.ParseFloat(when, 64)
		if err != nil {
			panic(err)
		}
		at = j.begun.Add(time.Duration(seconds * float64(time.Second)))
		words := strings.Fields(what)
		goes := func(c roleCall) { calls = append(calls, j.goes(at, c)) }
		epoch := uint64(0)
		if len(words) > 1 {
			epoch, _ = strconv.ParseUint(words[1], 10, 64)
		}
		switch words[0] {
		case "host":
			j.says(at, strings.Join(words[1:], " "))
		case "hears":
			j.hears(at, words[1], judgedNames[strings.Join(words[2:], "")])
		case "connects":
			j.connects(at)
		case "rights":
			j.changesRights(at)
			j.connects(at)
		case "beats":
			j.beats(at)
		case native.RoleCallVerbClaim, native.RoleCallVerbRead:
			goes(roleCall{verb: words[0]})
		case "force":
			c := roleCall{verb: native.RoleCallVerbClaim, isHard: true}
			if epoch != 0 {
				c.ifEpoch = &epoch
			}
			goes(c)
		case "unsent":
			j.isUnsent(at, roleCall{verb: native.RoleCallVerbClaim, isHard: words[1] == "force"})
		case native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack:
			goes(roleCall{verb: native.RoleCallVerbRelease, epoch: epoch, mode: words[0]})
		case native.RoleCallVerbCatchup, native.RoleCallVerbReceipt:
			goes(roleCall{verb: words[0], epoch: epoch})
		case "mail":
			j.hasMail()
			j.reads(at, epoch)
		case "breaks":
			j.breaks(at)
		case "passes":
		default:
			n, err := strconv.Atoi(strings.TrimSuffix(words[0], ":"))
			if err != nil {
				panic(what)
			}
			j.answered(at, calls[n-1], judgedAnswer(calls[n-1].verb, words[1:]))
		}
	}
	return at
}

func TestTheJudgeTellsARightLibraryFromAWrongOne(t *testing.T) {
	t.Parallel()
	const (
		holds  = "0 connects; 0 claim; 0.1 1: held 1001; 0.1 hears held; "
		loses  = holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 B; 10.2 hears lost B; "
		starts = "0 connects; "
	)
	for name, run := range map[string]struct {
		script string
		isLone bool
		want   string
	}{
		"a restore brings the old lease back, and the claim gets its epoch: it's released and claimed again": {
			script: loses + "85 host claim; 85 claim; 85.1 4: held 1001; 85.1 release 1001; 85.2 5: done; 85.2 claim; 85.3 6: held 1003; 85.3 hears held; 100 passes",
		},
		"a restore brings the old lease back, two looks show it, and one release serves for both": {
			script: loses + "90 beats; 90 read; 95.2 read; 95.3 4: lease 1001 me; 95.3 release 1001; 95.35 5: lease 1001 me; 95.4 6: done; 160 passes",
		},
		"a restore brings the old lease back, a look shows it, and no release goes": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 160 passes",
			want:   "the service still has an epoch for this session that is over, and the library does not release it",
		},
		"a restore brings the old lease back, and the claim gets its epoch: the host only hears of the loss": {
			script: loses + "85 host claim; 85 claim; 85.1 4: held 1001; 85.1 hears lost B; 180 passes",
			want:   "the host hears that the role is lost, and no answer since its word says so",
		},
		"a claim by force that waits ends with the look that names another holder": {
			script: holds + "5 catchup 1001; 5.1 2: superseded; 5.1 read; 5.2 3: lease 1002 B; 5.2 hears lost B; 10 host claim by force; 10 read; 10.1 4: lease 1002 B; 10.1 force 1002; 10.2 5: wait 120; 90 beats; 90 read; 90.1 6: lease 1003 C; 90.1 hears lost C; 400 passes",
		},
		"a claim by force that waits goes again and is refused": {
			script: holds + "5 catchup 1001; 5.1 2: superseded; 5.1 read; 5.2 3: lease 1002 B; 5.2 hears lost B; 10 host claim by force; 10 read; 10.1 4: lease 1002 B; 10.1 force 1002; 10.2 5: wait 120; 90 beats; 90 read; 90.1 6: lease 1003 C; 130.3 force 1002; 130.4 7: refused C; 130.4 hears lost C; 400 passes",
		},
		"after superseded the library claims without a look": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 claim; 10.2 3: held 1003; 20 passes",
			want:   "the library claims by itself after a loss that the host has not heard of",
		},
		"after superseded the look finds nobody, and the library claims without a word": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 nobody; 10.2 claim; 10.3 4: held 1003; 20 passes",
			want:   "the library claims by itself after a loss that the host has not heard of",
		},
		"after superseded the look finds nobody, and the host hears nothing": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 nobody; 20 passes",
			want:   "the host has not heard what the library knows of the holder, and five seconds are over",
		},
		"after superseded the look finds nobody, and the host hears nothing, since its own claim is out": {
			script: holds + "7 host claim; 7 claim; 7 catchup 1001; 7.1 3: superseded; 7.1 2: wait 20; 7.1 read; 7.2 4: lease 1002 nobody; 20 passes",
			want:   "the host has not heard what the library knows of the holder, and five seconds are over",
		},
		"a look shows the session's hold, the host hears held and then lost, and the claim for the older wish goes": {
			script: starts + "0 claim; 5.5 claim; 6 read; 6.1 3: lease 1001 me; 6.1 hears held; 6.1 catchup 1001; 6.2 4: superseded; 11 read; 11.1 5: lease 1002 nobody; 11.1 hears lost; 16.2 claim; 20 passes",
			want:   "the host has heard that the role is lost, and the library claims it by itself",
		},
		"after superseded the look finds nobody, and the host hears of the loss": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 nobody; 10.2 hears lost; 60 passes",
		},
		"a claim goes beside a release that has no answer": {
			script: holds + "10 host release; 10 release 1001; 11 host claim; 11 claim; 30 passes",
			want:   "a claim goes while a release has no answer",
		},
		"a claim follows a release that is answered": {
			script: holds + "10 host release; 10 release 1001; 11 host claim; 12 2: done; 12 claim; 12.1 3: held 1002; 12.1 hears held; 30 passes",
		},
		"a claim goes again beside a look that is a second old": {
			script: holds + "82 host claim; 82 claim; 87.2 read; 88.2 claim; 90 passes",
		},
		"a look goes beside the repeat of a claim, whose five seconds are over": {
			script: holds + "82 host claim; 82 claim; 88.2 claim; 90 beats; 90 read; 98.3 claim; 98.4 5: held 1001; 98.4 hears held; 110 passes",
		},
		"the looks end with the answer to one from after the twelve minutes": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 700 beats; 700 read; 700.1 2: lease 1001 B; 790 beats; 790 read; 790.1 3: lease 1001 B; 880 beats; 900 passes",
		},
		"the twelve minutes are over, and no look from after them has been answered": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 700 beats; 700 read; 700.1 2: lease 1001 B; 790 beats; 800 passes",
			want:   "a heartbeat passes without a look, although a claim of the last twelve minutes can still arrive",
		},
		"a renewal is out, the host claims by force, and only the look goes again": {
			script: holds + "10 breaks; 10.1 connects; 10.1 claim; 11 host claim by force; 15.2 read; 20.8 read; 31.9 read; 32 5: lease 1001 me; 32 hears held; 40 passes",
		},
		"a claim goes beside a look that is a second old": {
			script: holds + "10 read; 11 host claim; 11 claim; 30 passes",
			want:   "a claim goes beside another call on who has the role, before its five seconds are over",
		},
		"the library claims after the host has released the role": {
			script: holds + "10 host release; 10 release 1001; 10.1 2: done; 10.2 claim; 10.3 3: held 1002; 10.3 release 1002; 10.4 4: done; 30 passes",
			want:   "a claim goes for a role that the host does not want",
		},
		"the library claims after the host has handed the role back": {
			script: holds + "10 host hand back; 10 hand_back 1001; 10.1 2: done; 20 claim; 30 passes",
			want:   "a claim goes for a role that the host does not want",
		},
		"a claim beside a lost lease counts, so the next one waits five seconds": {
			script: holds + "10.5 host claim; 10.5 claim; 11 catchup 1001; 11.1 3: claim_again; 15.5 claim; 15.6 4: held 1002; 15.6 hears held; 20 catchup 1002; 20.1 5: claim_again; 25.6 claim; 25.7 6: held 1003; 30 passes",
		},
		"the claim after a lost lease waits for the place of a look": {
			script: holds + "90 beats; 90 read; 91 catchup 1001; 91.1 3: claim_again; 95 claim; 95.1 4: held 1002; 100 passes",
		},
		"a claim waits for thirty minutes, and the heartbeats bring no look": {
			script: starts + "0 claim; 5.5 claim; 5.6 2: wait 1800; 90 beats; 130 hears still; 180 beats; 300 passes",
			want:   "a heartbeat passes without a look, although a claim of the last twelve minutes can still arrive",
		},
		"a claim waits for thirty minutes, and each heartbeat brings a look": {
			script: starts + "0 claim; 5.5 claim; 5.6 2: wait 1800; 90 beats; 90 read; 90.1 3: no_lease; 130 hears still; 180 beats; 180 read; 180.1 4: no_lease; 250 passes",
		},
		"a look goes within the time that the service has named for it": {
			script: holds + "90 beats; 90 read; 90.1 2: wait 120; 95.2 read; 100 passes",
			want:   "a read goes before the time that the service has named for it",
		},
		"a release goes within the time that the service has named for it": {
			script: holds + "10 host release; 10 release 1001; 10.1 2: wait 120; 16 release 1001; 100 passes",
			want:   "a release goes before the time that the service has named for it",
		},
		"the host hears pending after it has released the role": {
			script: starts + "0 claim; 10 host release; 10.1 1: refused twin; 10.1 hears pending me; 20 passes",
			want:   "the host hears of a role that it does not want",
		},
		"the host hears held after it has released the role": {
			script: starts + "0 claim; 10 host release; 10.1 1: held 1001; 10.1 hears held; 20 passes",
			want:   "the host hears of a role that it does not want",
		},
		"the host hears lost after it has released the role": {
			script: holds + "10 host release; 10 release 1001; 10.1 2: superseded; 10.1 hears lost; 20 passes",
			want:   "the host hears of a role that it does not want",
		},
		"a look shows that the claim by force has won, and the loss after that ends the matter": {
			script: loses + "88 host claim by force; 88 read; 88.1 4: lease 1002 B; 88.1 force 1002; 90 beats; 93.1 read; 93.2 6: lease 1003 me; 93.2 hears held; 93.2 claim; 94 catchup 1003; 94.1 8: superseded; 98.3 read; 98.4 9: lease 1004 C; 98.4 hears lost C; 300 passes",
		},
		"new rights renew the hold while the look before a claim by force is out": {
			script: holds + "30 rights; 30 claim; 30.1 2: held 1001; 88 host claim by force; 88 read; 90 beats; 93.1 claim; 93.2 4: held 1001; 98.2 read; 98.3 5: lease 1002 B; 98.3 force 1002; 98.4 6: held 1003; 98.4 hears held; 120 passes",
		},
		"a look goes again at once after the first done": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 21 host claim by force; 21 read; 21.1 4: lease 1001 me; 21.1 release 1001; 21.2 5: done; 21.2 read; 21.3 6: lease 1001 nobody; 21.3 force 1001; 21.4 7: held 1002; 21.4 hears held; 60 passes",
		},
		"each claim is held, each lease is lost at once, and the claims go on every second": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 11.2 catchup 1002; 11.3 4: claim_again; 11.3 claim; 11.4 5: held 1003; 20 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"each lease is lost at once, and the third claim waits only as long as the second": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 10.2 catchup 1002; 10.3 4: claim_again; 15.4 claim; 15.5 5: held 1003; 15.5 catchup 1003; 15.6 6: claim_again; 20.7 claim; 30 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"a hold that a look has shown brings a claim, and its refusal brings none": {
			script: starts + "0 claim; 5.5 claim; 10.6 read; 10.7 3: lease 1001 me; 10.7 hears held; 10.7 claim; 10.8 4: refused me; 80 passes",
		},
		"a hold that a look has shown brings a claim, and its refusal brings the next one": {
			script: starts + "0 claim; 5.5 claim; 10.6 read; 10.7 3: lease 1001 me; 10.7 hears held; 10.7 claim; 10.8 4: refused me; 10.8 claim; 20 passes",
			want:   "a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it",
		},
		"a claim is held under an ended epoch, its release waits two minutes, and the claim goes with its answer": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 120; 131 release 1001; 131.1 5: done; 131.1 claim; 131.2 6: held 1003; 140 passes",
		},
		"a claim is held under an ended epoch, its release waits two minutes, and a new pause begins with its answer": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 120; 131 release 1001; 131.1 5: done; 137 claim; 140 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"a claim is held under an ended epoch, its release waits two minutes, and the claim goes after its pause": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 120; 15.8 claim; 15.9 5: held 1003; 40 passes",
		},
		"a claim by force can't be sent, and a look goes after five seconds": {
			script: starts + "0 host claim by force; 0 read; 6 read; 17 read; 38 read; 38.1 4: no_lease; 38.1 unsent force; 44 read; 44.1 5: no_lease; 44.1 force; 44.2 6: held 1001; 44.2 hears held; 60 passes",
		},
		"a claim by force can't be sent, and a look goes after two seconds": {
			script: starts + "0 host claim by force; 0 read; 6 read; 17 read; 38 read; 38.1 4: no_lease; 38.1 unsent force; 44 read; 44.1 5: no_lease; 44.1 unsent force; 46 read; 47 passes",
			want:   "a look goes again without a pause, and the library has learned nothing since the last one went out",
		},
		"an earlier try is refused in B's name, and the last one goes on": {
			script: starts + "0 claim; 5.7 claim; 5.8 1: refused B; 16.5 claim; 16.6 3: refused B; 16.6 hears lost B; 60 passes",
		},
		"an earlier try is refused in B's name, and the last one never goes again": {
			script: starts + "0 claim; 5.7 claim; 5.8 1: refused B; 60 passes",
			want:   "a claim has no answer, and it does not go again for longer than its pause",
		},
		"a claim has no answer, its repeat is held, the lease is lost, and the next claim waits five seconds": {
			script: starts + "0 claim; 5.6 claim; 5.7 2: held 1001; 5.7 hears held; 5.7 catchup 1001; 5.8 3: claim_again; 11.7 claim; 11.8 4: held 1002; 20 passes",
		},
		"a claim has no answer, its repeat is held, the lease is lost, and the next claim waits ten seconds": {
			script: starts + "0 claim; 5.6 claim; 5.7 2: held 1001; 5.7 hears held; 5.7 catchup 1001; 5.8 3: claim_again; 17 claim; 20 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"a role is pending, the release of an old epoch is answered, and the claim waits out the pause after that": {
			script: starts + "0 claim; 0.1 1: held 1001; 0.1 hears held; 10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 twin; 10.2 hears pending me; 15.5 claim; 15.6 4: refused me; 15.7 claim; 15.8 5: refused me; 21.2 claim; 21.3 6: refused me; 31.8 claim; 31.9 7: refused me; 52.5 claim; 52.6 8: refused me; 94 claim; 94.1 9: refused twin; 120 beats; 120 read; 120.1 10: lease 1001 me; 120.1 release 1001; 120.2 11: superseded; 185 claim; 185.1 12: refused twin; 200 passes",
		},
		"the release of an old epoch is done, and a claim from after it has named another process": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 91 host claim; 95.2 claim; 95.3 6: refused twin; 95.4 5: done; 95.5 hears pending me; 98 passes",
		},
		"a heartbeat under new rights passes while a claim is out, and one more goes after its hold": {
			script: holds + "10 rights; 10 claim; 10.1 2: held 1001; 80 host release; 80 release 1001; 80.1 3: done; 85 host claim; 85 claim; 90 beats; 91 4: held 1002; 91 hears held; 101 claim; 101.1 5: held 1002; 120 passes",
		},
		"a heartbeat under the old rights passes while a claim is out, and one more goes after its hold": {
			script: holds + "80 host release; 80 release 1001; 80.1 2: done; 85 host claim; 85 claim; 90 beats; 91 3: held 1002; 91 hears held; 101 claim; 110 passes",
			want:   "a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it",
		},
		"a release has no answer, a look finds no lease, a later one shows the old lease, and the host's claim goes": {
			script: holds + "1 host release; 1 release 1001; 7 release 1001; 18.7 release 1001; 18.8 4: wait 120; 90 beats; 90 read; 90.1 5: no_lease; 120 breaks; 120.1 connects; 120.1 read; 120.2 6: lease 1001 me; 137 host claim; 137 claim; 137.1 7: held 1002; 137.1 hears held; 145 passes",
		},
		"a claim by force has no answer, an older look names B, and the look after the claim has to wait": {
			script: starts + "1 host claim by force; 1 read; 6.2 read; 6.3 1: no_lease; 6.3 force; 8 2: lease 1003 B; 11.4 read; 11.5 4: wait 120; 100 passes",
		},
		"the release of an ended epoch waits half an hour, and a look goes at each heartbeat in place of a claim": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 400 beats; 400 read; 400.1 5: lease 1001 me; 800 beats; 800 read; 800.1 6: lease 1001 me; 830 passes",
		},
		"the release of an ended epoch waits half an hour, and a heartbeat brings neither a look nor a claim": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 400 beats; 400 read; 400.1 5: lease 1001 me; 740 beats; 740 read; 740.1 6: lease 1001 me; 1100 beats; 1130 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"a look names an older epoch, a later claim is held, and no other claim goes": {
			script: starts + "0 claim; 0.1 1: held 1002; 0.1 hears held; 10 read; 15.1 host claim; 15.1 claim; 15.2 2: lease 1001 me; 15.3 3: held 1002; 60 passes",
		},
		"a look names an older epoch, an earlier claim is held, and no other claim goes": {
			script: starts + "0 claim; 0.1 1: held 1002; 0.1 hears held; 5 host claim; 5 claim; 10.05 read; 10.1 3: lease 1001 me; 10.2 2: held 1002; 70 passes",
			want:   "a later look names a lower epoch than the session's own, and no claim asks whether the hold still stands",
		},
		"the release of an ended epoch waits half an hour, a look says nobody, and the claim goes": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 90 beats; 90 read; 90.1 5: lease 1001 nobody; 90.1 claim; 90.2 6: held 1002; 120 passes",
		},
		"the release of an ended epoch waits half an hour, a look says that there is no lease, and the claim goes": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 90 beats; 90 read; 90.1 5: no_lease; 90.1 claim; 90.2 6: held 1002; 120 passes",
		},
		"the release of an ended epoch waits half an hour, a look says nobody, and no claim goes": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 90 beats; 90 read; 90.1 5: lease 1001 nobody; 100 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"the release of an ended epoch waits half an hour, a look still names it, and no claim goes": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 90 beats; 90 read; 90.1 5: lease 1001 me; 100 passes",
		},
		"the release of an ended epoch waits half an hour, a look from before that says nobody, and no claim goes": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 15.6 claim; 21 beats; 21 read; 26.1 4: held 1001; 26.1 release 1001; 26.2 6: wait 1800; 26.3 5: lease 1001 nobody; 60 passes",
		},
		"the service names a lower epoch as the session's own, its release waits, and the host's claim goes": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 90.2 5: wait 1800; 91 host claim; 91 claim; 91.1 6: refused B; 91.1 hears lost B; 100 passes",
		},
		"the service names a lower epoch as the session's own, its release waits, and the host's claim goes after a look": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 90.2 5: wait 1800; 91 host claim; 180 beats; 180 read; 180.1 6: lease 1002 B; 180.1 claim; 180.2 7: refused B; 180.2 hears lost B; 190 passes",
		},
		"the release of an ended epoch waits half an hour, B has had the role since, and the host's claim goes": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 90 beats; 90 read; 90.1 5: lease 1002 B; 90.1 hears lost B; 100 host claim; 100 claim; 100.1 6: refused B; 100.1 hears lost B; 170 passes",
		},
		"the release of an ended epoch waits half an hour, B has had the role since, and the host's claim waits too": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 10.3 4: wait 1800; 90 beats; 90 read; 90.1 5: lease 1002 B; 90.1 hears lost B; 100 host claim; 260 hears still; 262 passes",
			want:   "the host waits for the role, and nothing has gone for it for longer than any pause",
		},
		"the host hears lost B, not allowed, and lost B again when the rights are back": {
			script: loses + "20 rights; 20 read; 20.1 4: not_allowed; 20.1 hears not_allowed; 30 rights; 30 hears lost B; 40 passes",
			want:   "the host hears once more that the role is lost, and nothing is new in it",
		},
		"the host hears lost B, not allowed, and the library claims when the rights are back": {
			script: loses + "20 rights; 20 read; 20.1 4: not_allowed; 20.1 hears not_allowed; 30 rights; 30 claim; 40 passes",
			want:   "the host has heard that the role is lost, and the library claims it by itself",
		},
		"the leases are lost, the rights are gone for a time, and a claim goes once they are back": {
			script: holds + "10 catchup 1001; 10.08 2: claim_again; 10.1 rights; 10.1 claim; 10.2 3: not_allowed; 10.2 hears not_allowed; 60 rights; 60 claim; 60.1 4: held 1002; 60.1 hears held; 70 passes",
		},
		"the leases are lost, the rights are gone for a time, and no claim goes once they are back": {
			script: holds + "10 catchup 1001; 10.08 2: claim_again; 10.1 rights; 10.1 claim; 10.2 3: not_allowed; 10.2 hears not_allowed; 60 rights; 80 passes",
			want:   "new rights have come after a not_allowed, and no claim goes under them",
		},
		"the service has named the lease of B since it showed the restored epoch, and its release does not go again": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 95.7 release 1001; 100 read; 100.1 7: lease 1003 B; 170 passes",
		},
		"an older look names the lease of B after the restored epoch, and the release does not go again": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 15.1 hears lost; 15.2 read; 15.3 4: lease 1001 me; 15.3 release 1001; 16 3: lease 1002 B; 60 passes",
		},
		"the service has shown a lower epoch as the session's own, and its release does not go again": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 170 passes",
		},
		"a claim is held under an ended epoch, and its release has no answer and does not go again": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1001; 10.2 release 1001; 60 passes",
			want:   "a release has no answer, and it does not go again for longer than its pause",
		},
		"a claim goes for new rights long after a refusal in the session's own name, and the next one waits five seconds": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 80 rights; 80 claim; 80.1 3: refused me; 80.1 host release; 80.1 release 1001; 80.2 4: done; 80.2 host claim; 80.2 claim; 80.3 5: refused me; 85.9 claim; 86 6: held 1002; 86 hears held; 95 passes",
		},
		"a claim goes for new rights long after a refusal in the session's own name, and the next one goes at once": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 80 rights; 80 claim; 80.1 3: refused me; 80.1 host release; 80.1 release 1001; 80.2 4: done; 80.2 host claim; 80.2 claim; 80.3 5: refused me; 80.3 claim; 95 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"a claim goes for new rights long after a refusal in the session's own name, and the next one waits half a minute": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 80 rights; 80 claim; 80.1 3: refused me; 80.1 host release; 80.1 release 1001; 80.2 4: done; 80.2 host claim; 80.2 claim; 80.3 5: refused me; 110 claim; 115 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"the leases are lost, the claim has to wait and is held, they are lost again, and the next claim waits five seconds": {
			script: holds + "1.4 catchup 1001; 1.5 2: claim_again; 1.5 claim; 1.6 3: wait 20; 23.2 claim; 23.3 4: held 1003; 23.3 catchup 1003; 23.4 5: claim_again; 28.8 claim; 28.9 6: held 1004; 40 passes",
		},
		"the leases are lost, the claim has to wait and is held, they are lost again, and the next claim goes at once": {
			script: holds + "1.4 catchup 1001; 1.5 2: claim_again; 1.5 claim; 1.6 3: wait 20; 23.2 claim; 23.3 4: held 1003; 23.3 catchup 1003; 23.4 5: claim_again; 23.5 claim; 40 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"the claim for a hold in doubt has no answer, the hold is lost, and only looks go for the host's claim by force": {
			script: starts + "0 claim; 0.1 1: held 1005; 0.1 hears held; 20 host claim by force; 20 read; 25.1 2: lease 1001 me; 25.1 claim; 25.2 catchup 1005; 25.3 4: superseded; 25.3 read; 30.3 hears lost; 31.5 read; 43.8 read; 66 read; 80 passes",
		},
		"the look of a heartbeat has to wait a second, and it goes after that": {
			script: holds + "1 host claim by force; 1 read; 6.2 read; 17.4 read; 41 read; 69 read; 69.1 6: lease 1001 me; 69.1 hears held; 90 beats; 90 read; 90.1 7: wait 1; 91.3 read; 91.4 8: lease 1001 me; 100 passes",
		},
		"an older claim is held, a look shows it to the host's newer word, and no other claim goes": {
			script: starts + "0 claim; 5.6 host claim; 5.6 claim; 5.7 2: refused me; 5.8 1: held 1002; 5.8 hears held; 90 beats; 90 read; 90.1 3: lease 1002 me; 180 passes",
		},
		"a claim goes two minutes after an old refusal, the lease is lost, and the next claim goes at once": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 50 rights; 50 claim; 50.1 3: held 1001; 130 rights; 130 claim; 130.1 4: held 1001; 135 catchup 1001; 135.1 5: claim_again; 135.1 claim; 135.2 6: held 1002; 145 passes",
		},
		"a claim goes two minutes after an old refusal, the lease is lost, and the next claim waits for a pause": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 50 rights; 50 claim; 50.1 3: held 1001; 130 rights; 130 claim; 130.1 4: held 1001; 135 catchup 1001; 135.1 5: claim_again; 140.7 claim; 150 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"a claim goes within a minute of an old refusal, the lease is lost, and the next claim goes at once": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 21 rights; 21 claim; 21.1 3: held 1001; 75 rights; 75 claim; 75.1 4: held 1001; 82 catchup 1001; 82.1 5: claim_again; 82.1 claim; 82.2 6: held 1002; 92 passes",
		},
		"a claim goes within a minute of an old refusal, the lease is lost, and the next claim waits for a pause": {
			script: holds + "20 rights; 20 claim; 20.1 2: refused me; 21 rights; 21 claim; 21.1 3: held 1001; 75 rights; 75 claim; 75.1 4: held 1001; 82 catchup 1001; 82.1 5: claim_again; 87.7 claim; 87.8 6: held 1002; 97 passes",
		},
		"a claim for a pending role has to wait a second, and it goes after that": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.7 claim; 5.8 2: wait 1; 7 claim; 7.1 3: refused twin; 15 passes",
		},
		"a look names an older epoch, the claim after it is refused in the session's own name, and no other goes": {
			script: starts + "0 claim; 0.1 1: held 1002; 0.1 hears held; 10 beats; 10 read; 10.1 2: lease 1001 me; 10.1 claim; 10.2 3: refused me; 80 passes",
		},
		"a heartbeat asks for a claim that has to wait, and it goes after that": {
			script: holds + "30 rights; 30 claim; 30.1 2: held 1001; 90 beats; 90 claim; 90.1 3: wait 120; 180 beats; 212 claim; 212.1 4: held 1001; 230 passes",
		},
		"no heartbeat asks for a claim, and one goes": {
			script: holds + "30 rights; 30 claim; 30.1 2: held 1001; 90 beats; 90 claim; 90.1 3: held 1001; 112 claim; 120 passes",
			want:   "a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it",
		},
		"a role is pending, the host claims by force, and only looks go until one is answered": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 3 host claim by force; 3 read; 8.5 read; 19.5 read; 40 read; 40.1 5: lease 1001 twin; 40.1 force 1001; 40.2 6: held 1002; 40.2 hears held; 50 passes",
		},
		"a role is pending, the host claims by force, and no second look goes": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 3 host claim by force; 3 read; 20 passes",
			want:   "a claim by force waits for a look, and none goes for longer than its pause",
		},
		"the host hears lost B, not allowed, and nothing more when the rights are back": {
			script: loses + "20 rights; 20 read; 20.1 4: not_allowed; 20.1 hears not_allowed; 30 rights; 30 read; 30.1 5: lease 1002 nobody; 200 passes",
		},
		"the host claims by force, hears not allowed, and then lost by an answer from before its word": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 10 rights; 12 host claim by force; 12 read; 12.1 2: not_allowed; 12.1 hears not_allowed; 14 rights; 14 hears lost B; 40 passes",
			want:   "the host hears that the role is lost, and no answer since its word says so",
		},
		"the host claims by force, hears not allowed, and a claim goes once the rights are back": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 10 rights; 12 host claim by force; 12 read; 12.1 2: not_allowed; 12.1 hears not_allowed; 14 rights; 14 claim; 14.1 3: refused B; 14.1 hears lost B; 40 passes",
		},
		"an earlier try is refused in B's name, and the host hears lost B": {
			script: holds + "10 host claim; 10 claim; 15.2 claim; 15.3 3: held 1001; 15.3 hears held; 15.6 2: refused B; 15.6 hears lost B; 40 passes",
			want:   "the host hears that the role is lost to a holder whom no answer names that counts",
		},
		"an earlier try is refused in B's name, and a look says who has the role": {
			script: holds + "10 host claim; 10 claim; 15.2 claim; 15.3 3: held 1001; 15.3 hears held; 15.6 2: refused B; 15.6 read; 15.7 4: lease 1002 B; 15.7 hears lost B; 40 passes",
		},
		"the first answer after a claim comes within the minute, a named wait goes on, and the pauses begin anew": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: wait 120; 11 read; 11.1 4: lease 1001 me; 11.1 release 1001; 11.2 5: superseded; 131 claim; 131.1 6: held 1002; 131.1 catchup 1002; 131.2 7: claim_again; 137 claim; 140 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"the first answer after a claim comes within the minute, a named wait goes on, and so do the pauses": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: wait 120; 11 read; 11.1 4: lease 1001 me; 11.1 release 1001; 11.2 5: superseded; 131 claim; 131.1 6: held 1002; 131.1 catchup 1002; 131.2 7: claim_again; 142 claim; 142.1 8: held 1003; 150 passes",
		},
		"the release of a restored lease is answered while a claim waits, and the pause begins anew": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 10.2 catchup 1002; 10.3 4: claim_again; 15.5 claim; 15.6 5: held 1003; 15.6 catchup 1003; 15.7 6: claim_again; 26 claim; 26.1 7: held 1004; 26.1 catchup 1004; 26.2 8: claim_again; 44 read; 44.1 9: lease 1001 me; 44.1 release 1001; 44.2 10: claim_again; 66 claim; 70 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"the release of a restored lease is answered while a claim waits, and the pause goes on": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 10.2 catchup 1002; 10.3 4: claim_again; 15.5 claim; 15.6 5: held 1003; 15.6 catchup 1003; 15.7 6: claim_again; 26 claim; 26.1 7: held 1004; 26.1 catchup 1004; 26.2 8: claim_again; 44 read; 44.1 9: lease 1001 me; 44.1 release 1001; 44.2 10: claim_again; 49.5 claim; 49.6 11: held 1005; 60 passes",
		},
		"a claim is refused in the session's own name, the next one is held, and the lease is lost: the claim after that goes at once": {
			script: starts + "0 claim; 0.1 1: refused me; 0.1 claim; 0.2 2: held 1001; 0.2 hears held; 5 catchup 1001; 5.1 3: claim_again; 5.1 claim; 10 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"a claim is refused in the session's own name, the next one is held, and the lease is lost: the claim after that waits": {
			script: starts + "0 claim; 0.1 1: refused me; 0.1 claim; 0.2 2: held 1001; 0.2 hears held; 5 catchup 1001; 5.1 3: claim_again; 10.6 claim; 10.7 4: held 1002; 15 passes",
		},
		"beside a hold a claim is refused in the session's own name, and the next one follows at once": {
			script: holds + "30 rights; 30 claim; 30.1 2: refused me; 30.1 claim; 35 passes",
			want:   "a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it",
		},
		"beside a hold a claim is refused in the session's own name, and the next one goes with the heartbeat": {
			script: holds + "30 rights; 30 claim; 30.1 2: refused me; 90 beats; 90 claim; 90.1 3: held 1001; 120 passes",
		},
		"beside a hold the host's claim is refused in the session's own name, and it goes again after the pause": {
			script: holds + "30 host claim; 30 claim; 30.1 2: refused me; 30.1 claim; 30.2 3: refused me; 35.8 claim; 35.9 4: held 1001; 35.9 hears held; 50 passes",
		},
		"after a quiet minute the pauses begin anew": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 10.2 catchup 1002; 10.3 4: claim_again; 15.5 claim; 15.6 5: held 1003; 100 catchup 1003; 100.1 6: claim_again; 100.1 claim; 100.2 7: held 1004; 100.2 catchup 1004; 100.3 8: claim_again; 106 claim; 106.1 9: held 1005; 110 passes",
		},
		"after a quiet minute the pauses go on as before": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 10.2 catchup 1002; 10.3 4: claim_again; 15.5 claim; 15.6 5: held 1003; 100 catchup 1003; 100.1 6: claim_again; 125 passes",
			want:   "the leases are lost, and the claim after that is late",
		},
		"a pause of a minute is no quiet minute": {
			script: starts + "0 claim; 0.1 1: refused me; 0.1 claim; 0.2 2: refused me; 5.3 claim; 5.4 3: refused me; 15.5 claim; 15.6 4: refused me; 35.7 claim; 35.8 5: refused me; 76 claim; 76.1 6: refused me; 137 claim; 137.1 7: refused me; 142.5 claim; 150 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"a claim by force is refused in the session's own name, and it goes again at once each time": {
			script: loses + "20 host claim by force; 20 read; 20.1 4: lease 1002 B; 20.1 force 1002; 20.2 5: refused me; 20.2 force 1002; 20.3 6: refused me; 20.3 force 1002; 30 passes",
			want:   "a claim follows a lost lease again without a pause",
		},
		"a claim by force is refused in the session's own name, and it goes again after 5 seconds": {
			script: loses + "20 host claim by force; 20 read; 20.1 4: lease 1002 B; 20.1 force 1002; 20.2 5: refused me; 20.2 force 1002; 20.3 6: refused me; 25.6 force 1002; 25.7 7: held 1003; 25.7 hears held; 30 passes",
		},
		"a release has no answer, and its second try waits longer than 5 seconds": {
			script: holds + "10 host release; 10 release 1001; 30 passes",
			want:   "a release has no answer, and it does not go again for longer than its pause",
		},
		"a release has no answer, and its third try waits longer than 10 seconds": {
			script: holds + "10 host release; 10 release 1001; 15.5 release 1001; 40 passes",
			want:   "a release has no answer, and it does not go again for longer than its pause",
		},
		"a release has no answer, and its tries go after 5, 10 and 20 seconds": {
			script: holds + "10 host release; 10 release 1001; 15.5 release 1001; 26.6 release 1001; 49 release 1001; 49.1 5: done; 60 passes",
		},
		"a claim has no answer, and its third try waits longer than 10 seconds": {
			script: starts + "0 claim; 5.5 claim; 30 passes",
			want:   "a claim has no answer, and it does not go again for longer than its pause",
		},
		"a claim has no answer, and its third try waits only 5 seconds": {
			script: starts + "0 claim; 5.5 claim; 11 claim; 12 passes",
			want:   "a claim goes again before its pause is over, and the one before has no answer",
		},
		"a role is pending, and the claims go after 5, 10, 20 and 40 seconds": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.7 claim; 5.8 2: refused twin; 17 claim; 17.1 3: refused twin; 40 claim; 40.1 4: refused twin; 86 claim; 86.1 5: refused twin; 100 passes",
		},
		"a role is pending, a look says so again, and the claims go on with their pauses": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.7 claim; 5.8 2: refused twin; 17 claim; 17.1 3: refused twin; 30 beats; 30 read; 30.1 4: lease 1001 twin; 40 claim; 40.1 5: refused twin; 50 passes",
		},
		"a role is pending, and the look of a heartbeat brings a claim at once": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.7 claim; 5.8 2: refused twin; 17 claim; 17.1 3: refused twin; 24 beats; 24 read; 24.1 4: lease 1001 twin; 24.1 claim; 30 passes",
			want:   "a claim for a pending role goes again without a pause",
		},
		"a claim by force without an epoch has no answer, and only looks go again": {
			script: loses + "20 host claim by force; 20 read; 20.1 4: no_lease; 20.1 force; 25.6 read; 31.5 read; 43 read; 43.1 8: lease 1003 me; 43.1 hears held; 50 passes",
		},
		"a role is pending, a claim is held under an epoch that is over, and it doesn't count for the next wait": {
			script: starts + "0 claim; 0.1 1: held 1001; 0.1 hears held; 10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 twin; 10.2 hears pending me; 15.5 claim; 15.6 4: held 1001; 15.6 release 1001; 15.7 5: superseded; 21 claim; 21.1 6: refused twin; 31.5 claim; 31.6 7: refused twin; 40 passes",
		},
		"a role is pending, a claim is held under an epoch that is over, and it counts for the next wait": {
			script: starts + "0 claim; 0.1 1: held 1001; 0.1 hears held; 10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 twin; 10.2 hears pending me; 15.5 claim; 15.6 4: held 1001; 15.6 release 1001; 15.7 5: superseded; 21 claim; 21.1 6: refused twin; 42 claim; 42.1 7: refused twin; 50 passes",
		},
		"a role is pending, a claim is held under an epoch that is over, and the wait after the next one is 5 seconds": {
			script: starts + "0 claim; 0.1 1: held 1001; 0.1 hears held; 10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 twin; 10.2 hears pending me; 15.5 claim; 15.6 4: held 1001; 15.6 release 1001; 15.7 5: superseded; 21 claim; 21.1 6: refused twin; 26.5 claim; 30 passes",
			want:   "a claim for a pending role goes again without a pause",
		},
		"a role is pending, and the third claim waits only 5 seconds": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.7 claim; 5.8 2: refused twin; 11.5 claim; 12 passes",
			want:   "a claim for a pending role goes again without a pause",
		},
		"a role is pending, and the third claim waits longer than 10 seconds": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.7 claim; 5.8 2: refused twin; 40 passes",
			want:   "a role is pending, and no claim goes for longer than its pause",
		},
		"the look before a claim by force has no answer, and it goes again too late": {
			script: loses + "20 host claim by force; 20 read; 25.6 read; 50 passes",
			want:   "a claim by force waits for a look, and none goes for longer than its pause",
		},
		"the look before a claim by force names an ended epoch again and again, and its pause doesn't grow": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 20 host claim by force; 20 read; 20.1 4: lease 1001 me; 20.1 release 1001; 20.2 5: done; 20.2 read; 20.3 6: lease 1001 me; 20.3 release 1001; 20.4 7: done; 26 read; 26.1 8: lease 1001 me; 26.1 release 1001; 26.2 9: done; 32 read; 33 passes",
			want:   "a look goes again without a pause, and the library has learned nothing since the last one went out",
		},
		"the look before a claim by force names an ended epoch again and again, and its pause grows": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 20 host claim by force; 20 read; 20.1 4: lease 1001 me; 20.1 release 1001; 20.2 5: done; 20.2 read; 20.3 6: lease 1001 me; 20.3 release 1001; 20.4 7: done; 26 read; 26.1 8: lease 1001 me; 26.1 release 1001; 26.2 9: done; 37 read; 37.1 10: no_lease; 37.1 force; 37.2 11: held 1002; 37.2 hears held; 40 passes",
		},
		"a release is told to wait and never goes again, and the host claims": {
			script: holds + "10 host release; 10 release 1001; 10.1 2: wait 60; 11 host claim; 131.5 hears still; 200 passes",
			want:   "the host waits for the role, and nothing has gone for it for longer than any pause",
		},
		"the host hears held in the moment in which the look names another holder": {
			script: holds + "10 host claim; 10 catchup 1001; 10.1 2: superseded; 10.1 read; 10.2 3: lease 1002 B; 10.2 hears held; 17 passes",
			want:   "the host hears that the role is held, and no answer names an epoch of this session that is not over",
		},
		"the host hears of the same loss at the next heartbeat": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1002 B; 90.1 hears lost B; 100 passes",
			want:   "the host hears once more that the role is lost, and nothing is new in it",
		},
		"the host hears held twice": {
			script: holds + "20 hears held; 30 passes",
			want:   "the host hears the same word twice, and has asked for nothing in between",
		},
		"no claim goes at the heartbeat after new rights": {
			script: holds + "30 rights; 30 claim; 30.1 2: held 1001; 90 beats; 90 read; 90.1 3: lease 1001 me; 120 passes",
			want:   "a heartbeat passes after new rights, and no claim says where to push",
		},
		"a claim goes at the heartbeat after new rights": {
			script: holds + "30 rights; 30 claim; 30.1 2: held 1001; 90 beats; 90 claim; 90.1 3: held 1001; 120 passes",
		},
		"the release goes again after the host has handed the role back": {
			script: holds + "10 host release; 10 release 1001; 11 host hand back; 15.5 release 1001; 30 passes",
			want:   "a release goes by another word than the host's last",
		},
		"the repeat of the release carries the host's last word": {
			script: holds + "10 host release; 10 release 1001; 11 host hand back; 15.5 hand_back 1001; 15.6 3: done; 30 passes",
		},
		"a receipt goes under an epoch before the present one": {
			script: holds + "10 catchup 1001; 10.1 2: claim_again; 10.1 claim; 10.2 3: held 1002; 10.3 receipt 1001; 20 passes",
			want:   "a receipt goes under an epoch that is over",
		},
		"no look follows a claim that the host no longer wants": {
			script: starts + "0 claim; 10 host release; 90 beats; 120 passes",
			want:   "a heartbeat passes without a look, although a claim of the last twelve minutes can still arrive",
		},
		"nobody has the role, the look gives its epoch, and the claim by force names none": {
			script: holds + "10 host release; 10 release 1001; 10.1 2: done; 20 host claim by force; 20 read; 20.1 3: lease 1001 nobody; 20.1 force; 30 passes",
			want:   "a claim by force names no epoch, although the look before it has given one",
		},
		"nobody has the role, and the claim by force names the epoch of the look, later and again": {
			script: holds + "10 host release; 10 release 1001; 10.1 2: done; 20 host claim by force; 20 read; 25.6 read; 25.7 3: lease 1001 nobody; 27 force 1001; 32.6 force 1001; 32.7 6: held 1002; 32.7 hears held; 40 passes",
		},
		"there was no lease when the look went out, an epoch is known since, and the claim by force names none": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 10 host claim by force; 10 read; 11 host claim by force; 15.1 read; 15.4 2: lease 1001 nobody; 15.5 3: no_lease; 15.5 force; 30 passes",
			want:   "a claim by force names no epoch, and no look since the host's word has found nobody",
		},
		"there was no lease when the look went out, an epoch is known since, and one more look goes": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 10 host claim by force; 10 read; 11 host claim by force; 15.1 read; 15.4 2: lease 1001 nobody; 15.5 3: no_lease; 20.8 read; 20.9 4: lease 1001 nobody; 20.9 force 1001; 21 5: held 1002; 21 hears held; 30 passes",
		},
		"a claim is refused, an earlier try of it is not the last, and the host's word is dropped": {
			script: starts + "0 claim; 5.5 claim; 6 1: refused B; 6 hears lost B; 60 passes",
			want:   "the host hears that the role is lost, and no answer says that somebody else took it",
		},
		"the host has heard lost without a name, its newer claim is refused, and it hears the name": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 12 host claim; 15.1 hears lost; 15.1 claim; 15.2 4: refused B; 15.2 hears lost B; 40 passes",
		},
		"the host has heard lost without a name, its newer claim is refused, and it hears nothing": {
			script: holds + "10 catchup 1001; 10.1 2: superseded; 10.1 read; 12 host claim; 15.1 hears lost; 15.1 claim; 15.2 4: refused B; 40 passes",
			want:   "the host has not heard what the library knows of the holder, and five seconds are over",
		},
		"a role is pending, and the repeat of a claim without an answer doesn't count": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.3 claim; 10.6 claim; 10.7 3: refused twin; 22 claim; 30 passes",
		},
		"a role is pending, a claim has no answer, and the one after its repeat goes at once": {
			script: starts + "0 claim; 0.1 1: refused twin; 0.1 hears pending me; 5.3 claim; 10.6 claim; 10.7 3: refused twin; 10.8 claim; 30 passes",
			want:   "a claim for a pending role goes again without a pause",
		},
		"looks without an answer, a claim by force, and the look after it waits five seconds": {
			script: loses + "20 host claim by force; 20 read; 25.6 read; 36.2 read; 36.3 6: no_lease; 36.3 force; 41.9 read; 42 8: lease 1003 me; 42 hears held; 50 passes",
		},
		"looks without an answer, a claim by force, and the look after it goes beside it": {
			script: loses + "20 host claim by force; 20 read; 25.6 read; 36.2 read; 36.3 6: no_lease; 36.3 force; 37.3 read; 50 passes",
			want:   "a read goes beside another call on who has the role, before its five seconds are over",
		},
		"a claim is out for the host's older word, and only the look for the newer one goes again": {
			script: starts + "0 claim; 1 host claim by force; 5 read; 10.6 read; 21.7 read; 43 read; 43.1 5: lease 1001 me; 43.1 hears held; 60 passes",
		},
		"a claim is out for the host's present word, and only looks go again": {
			script: starts + "0 claim; 5.5 claim; 30 beats; 30 read; 40 passes",
			want:   "a claim has no answer, and it does not go again for longer than its pause",
		},
		"the first claim under new rights has no answer, and it goes again after the host's newer word": {
			script: holds + "20 rights; 20 claim; 21 host claim by force; 21 hears held; 25 read; 25.1 3: lease 1001 me; 25.6 claim; 25.7 4: held 1001; 40 passes",
		},
		"the first claim under new rights is held, and one more goes after the host's newer word": {
			script: holds + "20 rights; 20 claim; 20.1 2: held 1001; 21 host claim by force; 21 read; 21.1 3: lease 1001 me; 21.1 hears held; 26 claim; 40 passes",
			want:   "a claim goes beside a hold, and no word of the host, no rule and no repeat asks for it",
		},
		"a release of a lower epoch has no answer, and the claim goes after five seconds": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 91 host claim; 95.2 claim; 95.3 6: held 1003; 95.3 hears held; 100 passes",
		},
		"a release of a lower epoch has no answer, it goes again, and the claim waits for its answer": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 91 host claim; 95.7 release 1001; 98 6: done; 98 claim; 98.1 7: held 1003; 98.1 hears held; 105 passes",
		},
		"a release of a lower epoch has no answer, and the claim goes a second later": {
			script: loses + "90 beats; 90 read; 90.1 4: lease 1001 me; 90.1 release 1001; 91 host claim; 91 claim; 100 passes",
			want:   "a claim goes beside another call on who has the role, before its five seconds are over",
		},
		"the host hears held, and the mail runs": {
			script: holds + "0.1 mail 1001; 30 passes",
		},
		"the host releases the role and claims it again, and the mail runs again with held": {
			script: holds + "0.1 mail 1001; 10 host release; 10 mail 0; 10 release 1001; 10.1 host claim; 10.2 2: wait 60; 10.2 claim; 10.3 3: held 1001; 10.3 hears held; 10.3 mail 1001; 30 passes",
		},
		"the host releases the role and claims it again, it hears held, and the mail stays off": {
			script: holds + "0.1 mail 1001; 10 host release; 10 mail 0; 10 release 1001; 10.1 host claim; 10.2 2: wait 60; 10.2 claim; 10.3 3: held 1001; 10.3 hears held; 30 passes",
			want:   "the host has the role by what it has heard, and its mail does not run",
		},
		"the host releases the role, and the mail goes on": {
			script: holds + "0.1 mail 1001; 10 host release; 10 release 1001; 10.1 2: done; 30 passes",
			want:   "the mail runs, and the host does not have the role by what it has heard",
		},
		"the epoch is over, and the mail goes on until the host hears of it": {
			script: holds + "0.1 mail 1001; 10 receipt 1001; 10.1 2: superseded; 10.1 read; 12 3: lease 1002 B; 12 hears lost B; 12 mail 0; 30 passes",
			want:   "the mail runs, and the host does not have the role by what it has heard",
		},
		"the epoch is over, and the mail stops before the host hears of it": {
			script: holds + "0.1 mail 1001; 10 receipt 1001; 10.1 2: superseded; 10.1 mail 0; 10.1 read; 12 3: lease 1002 B; 12 hears lost B; 30 passes",
		},
		"a claim gets a new epoch, and the mail goes on under the old one": {
			script: holds + "0.1 mail 1001; 10 host claim; 10 claim; 10.1 2: held 1002; 10.1 hears held; 30 passes",
			want:   "the mail runs under another epoch than the one that the session holds",
		},
		"the rights are refused, and a new connection brings the mail back": {
			script: holds + "0.1 mail 1001; 10 rights; 10 mail 1001; 10 claim; 10.1 2: not_allowed; 10.1 hears not_allowed; 10.1 mail 0; 10.1 release 1001; 10.2 3: wait 60; 20 breaks; 20.1 connects; 20.1 mail 1001; 30 passes",
			want:   "the mail runs under rights that the service has refused",
		},
		"the rights are refused, and the mail stays off on a new connection": {
			script: holds + "0.1 mail 1001; 10 rights; 10 mail 1001; 10 claim; 10.1 2: not_allowed; 10.1 hears not_allowed; 10.1 mail 0; 10.1 release 1001; 10.2 3: wait 60; 20 breaks; 20.1 connects; 30 passes",
		},
		"new rights still reach the role, and the mail runs on the new connection at once": {
			script: holds + "0.1 mail 1001; 10 rights; 10 mail 1001; 10 claim; 10.1 2: held 1001; 30 passes",
		},
		"new rights still reach the role, and no mail runs on the new connection": {
			script: holds + "0.1 mail 1001; 10 mail 0; 10 rights; 10 claim; 10.1 2: held 1001; 30 passes",
			want:   "the host has the role by what it has heard, and its mail does not run",
		},
		"there is no lease, and the claim by force goes a second later": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 20 host claim by force; 20 read; 20.1 2: no_lease; 21.1 force; 30 passes",
			want:   "a claim by force without an epoch does not follow at once on the look that found nobody",
		},
		"there is no lease, and the claim by force goes at once and without an epoch": {
			script: starts + "0 claim; 0.1 1: refused B; 0.1 hears lost B; 20 host claim by force; 20 read; 20.1 2: no_lease; 20.1 force; 20.2 3: held 1002; 20.2 hears held; 30 passes",
		},
		"the host claims by force, and the claim goes without a look": {
			script: holds + "10 host claim by force; 10 force; 20 passes",
			want:   "a claim by force names no epoch, and no look since the host's word has found nobody",
		},
		"the role is handed back, and the claim by force names no epoch": {
			script: holds + "10 host hand back; 10 hand_back 1001; 10.1 2: done; 20 host claim by force; 20 read; 20.1 3: lease 1001 me back; 20.1 force; 30 passes",
			want:   "a claim by force names no epoch, although the look before it has given one",
		},
		"the role is handed back, and the claim by force names its epoch": {
			script: holds + "10 host hand back; 10 hand_back 1001; 10.1 2: done; 20 host claim by force; 20 read; 20.1 3: lease 1001 me back; 20.1 force 1001; 20.2 4: held 1002; 20.2 hears held; 30 passes",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := newJudge(judgedNames["me"], time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true)
			found := j.found(judges(j, run.script))
			if run.want == "" && len(found) > 0 || run.want != "" && (len(found) == 0 || found[0] != run.want) {
				t.Errorf("the judge says %q, want %q:\n%s", found, run.want, strings.Join(j.trace, "\n"))
			}
		})
	}
}

// Where the list allows two forms, the judge that counts an older look and the one that leaves it out say two things.
func TestTheJudgeKnowsWhoHasTheRoleWhereTwoAnswersCross(t *testing.T) {
	t.Parallel()
	const known = "0 connects; 1 read; 1.1 1: lease 1002 B; "
	for name, run := range map[string]struct{ script, counts, leavesOut string }{
		"a look says B, and the older one says that the epoch is released":                 {"0 connects; 1 read; 2 read; 2.1 2: lease 1002 B; 2.2 1: lease 1002 nobody", "nobody", "B"},
		"the epoch is known as released, and a look asked after that says B":               {"0 connects; 1 read; 1.1 1: lease 1002 nobody; 2 read; 2.1 2: lease 1002 B", "B", "B"},
		"the epoch is known as released, and a look asked before that says B":              {"0 connects; 1 read; 2 read; 2.1 1: lease 1002 nobody; 2.2 2: lease 1002 B", "B", "nobody"},
		"the release is heard again, and a look asked between the two says B":              {"0 connects; 1 read; 1.1 1: lease 1002 nobody; 2 read; 3 read; 3.1 3: lease 1002 nobody; 3.2 2: lease 1002 B", "B", "nobody"},
		"the twin refuses, and a look asked before it came gives an older B":               {known + "7 claim; 12.5 read; 12.6 2: refused twin; 12.7 3: lease 1001 B", "twin", "twin"},
		"a restored epoch is released, and B has come since the release went out":          {"0 connects; 1 claim; 1.1 1: held 1002; 10 claim; 10.1 2: held 1001; 10.1 release 1001; 15.2 read; 15.3 4: lease 1003 B; 15.4 3: done", "B", "B"},
		"a restored epoch is released, and B was known before that":                        {"0 connects; 1 claim; 1.1 1: held 1001; 10 read; 10.1 2: lease 1002 B; 20 read; 20.1 3: lease 1001 me; 20.1 release 1001; 20.2 4: done", "nobody", "nobody"},
		"a refusal names C, and a look asked before it came says released":                 {known + "7 claim; 12.5 read; 12.6 2: refused C; 12.7 3: lease 1002 nobody", "C", "C"},
		"a refusal names C, and a look asked before it came gives an older B":              {known + "7 claim; 12.5 read; 12.6 2: refused C; 12.7 3: lease 1001 B", "C", "C"},
		"a refusal names C, and a look asked after it had come gives an old B":             {known + "7 claim; 7.1 2: refused C; 12.5 read; 12.6 3: lease 1001 B", "B", "B"},
		"there is no lease, and a look asked before that says B":                           {known + "2 read; 3 read; 3.1 3: no_lease; 3.2 2: lease 1002 B", "nobody", "nobody"},
		"a refusal names B again, and a look asked before it says released":                {known + "2 read; 7.1 claim; 7.2 3: refused B; 7.3 2: lease 1002 nobody", "B", "B"},
		"a refusal names B again, and a look asked before it came gives an old C":          {known + "7 claim; 12.5 read; 12.6 2: refused B; 12.7 3: lease 1001 C", "B", "B"},
		"a refusal names B again, and a look asked before it came says an old release":     {known + "7 claim; 12.5 read; 12.6 2: refused B; 12.7 3: lease 1001 nobody", "B", "B"},
		"a refusal from before B counts for nothing, and a look gives an older lease of C": {"0 connects; 1 claim; 6.5 read; 6.6 2: lease 1002 B; 7 read; 7.1 1: refused C; 7.2 3: lease 1001 C", "C", "C"},
		"a look gives an older lease of C, and one before it says released":                {known + "2 read; 3 read; 3.1 3: lease 1001 C; 3.2 2: lease 1002 nobody", "C", "C"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			j := newJudge(judgedNames["me"], time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true)
			judges(j, run.script)
			if j.who != judgedNames[run.counts] || j.leaves.who != judgedNames[run.leavesOut] {
				t.Errorf("with the older look %+v has the role and without it %+v, want %s and %s:\n%s", j.who, j.leaves.who, run.counts, run.leavesOut, strings.Join(j.trace, "\n"))
			}
		})
	}
}

func TestTheJudgeSeesACallThatGoesRound(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		call, answer string
		every        float64
		isRound      bool
	}{
		"a look goes every three seconds":                               {"read", "no_lease", 3, true},
		"a claim goes every three seconds":                              {"claim", "held 1001", 3, true},
		"a release goes every three seconds":                            {"release 1001", "superseded", 3, true},
		"a read of the mail goes every three seconds":                   {"catchup 1001", "superseded", 3, true},
		"a claim is told each time to wait a second, and goes after it": {"claim", "wait 1", 1.2, false},
		"each page of the mail brings the read of the next":             {"catchup 1001", "page", 0.2, false},
		"a look goes every ten seconds":                                 {"read", "no_lease", 10, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := "0 connects; 0 claim; 0.1 1: held 1001; 0.1 hears held"
			for i := range 40 {
				at := 10 + float64(i)*run.every
				script += fmt.Sprintf("; %.2f %s; %.2f %d: %s", at, run.call, at+0.1, i+2, run.answer)
			}
			j := newJudge(judgedNames["me"], time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), true)
			verb, _, _ := strings.Cut(run.call, " ")
			found := j.found(judges(j, script))
			if isFound := slices.Contains(found, "a "+verb+" goes round without a pause"); isFound != run.isRound {
				t.Errorf("the judge says %q, and whether the %s goes round is %t", found, verb, run.isRound)
			}
		})
	}
}
