package rolemailruns_test

import (
	"encoding/json"
	"flag"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
)

const sampleWaits = 20 * time.Second

const sound = "the sample client"

var every = flag.Bool("every", false, "play each fault at every call that goes out, and not only at those that the file names")

func base(t *testing.T, runs rolemailruns.Runs, how string) func(rolemailruns.Script) rolemailruns.Outcome {
	return func(s rolemailruns.Script) rolemailruns.Outcome {
		return rolemailruns.Play(t, runs, rolemailruns.Run{Script: s}, sampleWaits, start(how))
	}
}

func readFile(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-native/role-mail-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func read(t *testing.T) rolemailruns.Runs {
	t.Helper()
	runs, err := rolemailruns.Read(readFile(t))
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

func TestTheRightClientsHoldInTheirShareOfTheRuns(t *testing.T) {
	share := 12
	if *every {
		share = 1
	}
	t.Run(sound, func(t *testing.T) { holdsInEveryRun(t, "", 0, min(share, 3)) })
	for i, how := range []string{quick, slow, beside} {
		t.Run(how, func(t *testing.T) { holdsInEveryRun(t, how, (i+1)%share, share) })
	}
}

func holdsInEveryRun(t *testing.T, how string, first, share int) {
	runs := read(t)
	noFault := map[string]string{}
	plain := func(s rolemailruns.Script) rolemailruns.Outcome {
		out := base(t, runs, how)(s)
		noFault[s.Name] = strings.Join(out.Log, "\n")
		return out
	}
	single := runs.Single
	if *every {
		single = runs.Every
	}
	for kind, list := range map[string][]rolemailruns.Run{
		"single": single(plain), "stuck": runs.StuckRuns(), "mixed": runs.MixedRuns(),
	} {
		t.Run(kind, func(t *testing.T) {
			for i, run := range list {
				if i%share != first && !(how == "" && len(run.Faults) == 0 && kind == "single") {
					continue
				}
				t.Run(run.String(), func(t *testing.T) {
					t.Parallel()
					out := rolemailruns.Play(t, runs, run, sampleWaits, start(how))
					if len(out.Broken) > 0 {
						t.Errorf("%s\n%s", strings.Join(out.Broken, "\n"), strings.Join(out.Log, "\n"))
					}
					if how == "" && len(run.Faults) == 1 && run.Faults[0].Fault.Name != "request_twice" {
						log := slices.DeleteFunc(out.Log, func(line string) bool { return strings.Contains(line, " fault: ") })
						if strings.Join(log, "\n") == noFault[run.Script.Name] {
							if *every {
								t.Skip("the fault changes nothing here")
							}
							t.Error("the fault changes nothing in this run")
						}
					}
				})
			}
		})
	}
}

func TestARunInTheOrderOfItsScriptHolds(t *testing.T) {
	runs := read(t)
	script := runs.Scripts[0]
	script.Seen = []string{"start", "claim a: held", "catchup a: page"}
	if out := rolemailruns.Play(t, runs, rolemailruns.Run{Script: script}, sampleWaits, start("")); len(out.Broken) > 0 {
		t.Errorf("the run fails by %q", out.Broken)
	}
}

func TestARunThatDoesNotReachItsSituationFails(t *testing.T) {
	runs := read(t)
	script := runs.Scripts[0]
	ordered := script
	ordered.Seen = []string{"claim a: held", "start"}
	for _, run := range []rolemailruns.Run{
		{Script: ordered},
		{Script: script, Stuck: "release a"},
		{Script: script, Faults: []rolemailruns.At{{Call: "claim a 99", Fault: runs.Faults[0]}}},
	} {
		t.Run(run.String(), func(t *testing.T) {
			out := rolemailruns.Play(t, runs, run, sampleWaits, start(""))
			if len(out.Broken) != 1 || !strings.HasPrefix(out.Broken[0], "the run: ") {
				t.Errorf("the run fails by %q, and it should by its situation alone", out.Broken)
			}
			if want := len(run.Faults) > 0 || run.Stuck != ""; out.Missed != want {
				t.Errorf("the run says that it missed its call: %t, and it should say %t", out.Missed, want)
			}
		})
	}
}

func TestOrdersThatTheFileDoesNotHave(t *testing.T) {
	runs := read(t)
	lost := func(call, how string) rolemailruns.At {
		return rolemailruns.At{Call: call, Fault: runs.Faults[slices.IndexFunc(runs.Faults, func(f rolemailruns.Fault) bool { return f.Name == how })]}
	}
	of := func(name string) rolemailruns.Script {
		return runs.Scripts[slices.IndexFunc(runs.Scripts, func(s rolemailruns.Script) bool { return s.Name == name })]
	}
	begins := rolemailruns.Step{Do: "start"}
	breaks, each := []rolemailruns.Step{{At: 1, Do: "start"}, {At: 10, Do: "host_release", Role: "b"}}, rolemailruns.Step{Do: "break"}
	for i := range 25 {
		if each.At += 80; i == 15 {
			breaks = append(breaks, rolemailruns.Step{At: 1210, Do: "own_lease_back", Role: "b"})
		}
		breaks = append(breaks, each)
	}
	for _, order := range []struct {
		run    rolemailruns.Run
		right  []string
		goes   []string
		broken string
		text   string
	}{
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the host asks twice while a claim waits, and another session has the role", Steps: []rolemailruns.Step{{Do: "take", Role: "b"}, {At: 1, Do: "start"}, {At: 29.9, Do: "claims_wait", For: 400}, {At: 30, Do: "host_claim", Role: "b"}, {At: 35, Do: "host_claim", Role: "b"}, {At: 600, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, beside},
			[]string{"claim b: unavailable", "read b: lease", "host is told: b lost"},
			"says nothing of a holder that it finds while its claim waits", "only what it has to hear: an answer about role * calls for the word lost, and * later the host has not heard it: the last one is *",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the host asks by force and then softly while a claim waits, and another session has the role", Steps: []rolemailruns.Step{{Do: "take", Role: "b"}, {At: 1, Do: "start"}, {At: 29.9, Do: "claims_wait", For: 400}, {At: 30, Do: "host_claim", Role: "b", ByForce: true}, {At: 35, Do: "host_claim", Role: "b"}, {At: 600, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, beside},
			[]string{"claim b: unavailable", "read b: lease", "host is told: b lost"},
			"", "",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a claim waits, the host asks by force, nobody has the role, and then another session takes it", Steps: []rolemailruns.Step{{At: 1, Do: "start"}, {At: 10, Do: "host_release", Role: "b"}, {At: 29.85, Do: "lose_leases"}, {At: 29.9, Do: "claims_wait", For: 120}, {At: 30, Do: "host_claim", Role: "b"}, {At: 35, Do: "host_claim", Role: "b", ByForce: true}, {At: 40, Do: "take", Role: "b"}, {At: 600, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, beside},
			[]string{"claim b: unavailable", "read b: no_lease", "read b: lease", "host is told: b lost"},
			"", "",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "nobody has the role, the host asks by force, and another session takes it before the claim arrives", Steps: []rolemailruns.Step{{At: 1, Do: "start"}, {At: 10, Do: "host_release", Role: "b"}, {At: 29.85, Do: "lose_leases"}, {At: 30, Do: "host_claim", Role: "b", ByForce: true}, {At: 30.12, Do: "take", Role: "b"}, {At: 600, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: no_lease", "claim b: refused", "host is told: b lost"},
			"takes a refused role by force", "epoch: a claim of * goes out by force, and the host has not asked for that",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "another session has the role, and the host asks by force", Steps: []rolemailruns.Step{{Do: "take", Role: "b"}, {At: 1, Do: "start"}, {At: 30, Do: "host_claim", Role: "b", ByForce: true}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: lease", "claim b hard", "claim b: held", "host is told: b held"},
			"claims softly first also where its look before a claim by force names a holder", "at the end: the host has asked for role * by force, and no claim by force has gone out for it",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a session that the caller may not see has the role, and the host asks by force", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take_unseen", Role: "b"}, {At: 20, Do: "host_claim", Role: "b", ByForce: true}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: no_lease", "claim b: refused", "claim b hard", "claim b: held", "host is told: b held"},
			"ends its wish by force at a refusal that names nobody", "at the end: the host has asked for role * by force, and no claim by force has gone out for it",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 3", "answer_lost")}, Script: rolemailruns.Script{Name: "a claim by force wins from a session that the caller may not see, and has no answer", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take_unseen", Role: "b"}, {At: 20, Do: "host_claim", Role: "b", ByForce: true}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: no_lease", "claim b: refused", "claim b hard", "host is told: b held"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 3", "request_lost"), lost("claim b 5", "request_lost"), lost("claim b 7", "request_lost"), lost("claim b 9", "request_lost")}, Script: rolemailruns.Script{Name: "a session that the caller may not see has the role, and the first claims by force never arrive", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take_unseen", Role: "b"}, {At: 20, Do: "host_claim", Role: "b", ByForce: true}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: no_lease", "claim b: refused", "claim b hard", "claim b: held", "host is told: b held"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 3", "request_lost")}, Script: rolemailruns.Script{Name: "a claim by force without an epoch never arrives, and the next look names a session that has taken the role since", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take_unseen", Role: "b"}, {At: 20, Do: "host_claim", Role: "b", ByForce: true}, {At: 21, Do: "take", Role: "b"}, {At: 300, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "claim b hard", "read b: lease", "host is told: b lost", "let_go b"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost"), lost("claim b 3", "request_lost"), lost("claim b 4", "request_lost"), lost("claim b 5", "request_lost"), lost("claim b 6", "request_lost"), lost("claim b 7", "request_lost")}, Script: rolemailruns.Script{Name: "no claim of a soft word has an answer, and a look names a session that has taken the role since", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 62, Do: "host_claim", Role: "b"}, {At: 64, Do: "take", Role: "b"}, {At: 300, Do: "let_go", Role: "b"}}}},
			[]string{beside},
			[]string{"claim b soft", "read b: lease", "host is told: b lost", "let_go b"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost"), lost("claim b 3", "request_lost")}, Script: rolemailruns.Script{Name: "a claim of a soft word has had no answer for less than five seconds, and a look names a session that has taken the role since", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 82, Do: "host_claim", Role: "b"}, {At: 84, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b soft", "claim b: refused", "host is told: b lost"},
			"lets its wish go by a look that went out less than five seconds after its claim", "no early end: the host hears that role * is lost, and a claim of * before can still win",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost")}, Script: rolemailruns.Script{Name: "two claims are refused while an older one can still win", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take", Role: "b"}, {At: 9, Do: "host_claim", Role: "b"}, {At: 10, Do: "rights", Rights: "other"}, {At: 11, Do: "rights", Rights: "full"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "read b: lease", "host is told: b lost"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost"), lost("claim b 3", "request_lost"), lost("claim b 4", "request_lost"), lost("claim b 5", "request_lost"), lost("claim b 6", "request_lost"), lost("claim b 7", "request_lost"), lost("claim b 8", "request_lost"), lost("claim b 9", "request_lost"), lost("claim b 10", "request_lost"), lost("claim b 11", "request_lost"), lost("claim b 12", "request_lost"), lost("claim b 13", "request_lost"), lost("claim b 14", "request_lost"), lost("claim b 15", "request_lost"), lost("claim b 16", "request_lost"), lost("claim b 17", "request_lost"), lost("claim b 18", "request_lost"), lost("claim b 19", "request_lost"), lost("claim b 20", "request_lost")}, Script: rolemailruns.Script{Name: "a look still names the other process, and no claim after the first has an answer", Steps: []rolemailruns.Step{{Do: "take_own", Role: "b"}, {At: 1, Do: "start"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "host is told: b pending", "host is told: b no answer"},
			"counts a claim without an answer anew from each look at the other process", "only what it has to hear: no claim of role b has been settled for 3m0s since the word pending, and the host has not heard that it stands still",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "another process has the role for twenty minutes", Steps: []rolemailruns.Step{{Do: "take_own", Role: "b"}, {At: 1, Do: "start"}, {At: 1200, Do: "end_own"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "host is told: b pending", "read b: lease", "claim b: refused", "end_own", "host is told: b held"},
			"", "",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a look names the other process for the last time, and each claim has to wait", Steps: []rolemailruns.Step{{Do: "take_own", Role: "b"}, {At: 1, Do: "start"}, {At: 20, Do: "claims_wait", For: 600}, {At: 100, Do: "lose_leases"}}}},
			[]string{"", quick, slow, beside},
			[]string{"host is told: b pending", "claim b: unavailable", "host is told: b no answer", "host is told: b held"},
			"says nothing of claims that have to wait after pending", "only what it has to hear: no claim of role b has been settled for 3m0s since the word pending, and the host has not heard that it stands still",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_late")}, Script: rolemailruns.Script{Name: "nobody has the role, the host asks by force, and another session takes it while the claim is on its way", Steps: []rolemailruns.Step{{At: 1, Do: "start"}, {At: 10, Do: "host_release", Role: "b"}, {At: 20, Do: "lose_leases"}, {At: 30, Do: "host_claim", Role: "b", ByForce: true}, {At: 33, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: no_lease", "claim b soft", "claim b: refused", "host is told: b lost"},
			"claims by force without an epoch where its look finds nobody", "epoch: a claim of b goes out by force without an epoch, and none has just been refused without a name",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_late")}, Script: rolemailruns.Script{Name: "a released lease gives the epoch for a claim by force, and another session takes the role while that claim is on its way", Steps: []rolemailruns.Step{{Do: "take", Role: "b"}, {At: 1, Do: "start"}, {At: 5, Do: "let_go", Role: "b"}, {At: 30, Do: "host_claim", Role: "b", ByForce: true}, {At: 33, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b: lease", "claim b hard", "claim b: refused", "host is told: b lost"},
			"leaves the epoch out of a claim by force", "epoch: a claim of b goes out by force without an epoch, and none has just been refused without a name",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the mail is lost while the host is at work, and the connection breaks", Steps: []rolemailruns.Step{{Do: "store", Role: "a", Messages: []string{"long"}}, {At: 1, Do: "start"}, {At: 5, Do: "lose_mail", Role: "a", Count: 1}, {At: 5.1, Do: "store", Role: "a", Messages: []string{"plain", "plain"}}, {At: 5.2, Do: "break"}}}},
			[]string{"", quick, slow, beside},
			[]string{"host gets a1", "host gets a gap of a", "host gets a2", "host gets a3"},
			"waits for what the host has open from before the break", "each on its own: * could go to the host for *, and has not",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "an older lease comes back long after the host gave the role up, and each connection lasts eighty seconds", Steps: breaks}},
			[]string{"", quick, slow, beside},
			[]string{"own_lease_back b", "read b: lease", "release b: done"},
			"counts its slow looks from each connection", "the end: role b stands for the session * after an older lease of it has come back, and the host does not have it",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("read b 1", "host_lets_go")}, Script: rolemailruns.Script{Name: "the host lets a role go while a look names another holder, and is done with a message of before", Steps: []rolemailruns.Step{{At: 1, Do: "start"}, {At: 49.25, Do: "store", Role: "b", Messages: []string{"long"}}, {At: 70, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"host answers b1: handled", "the host lets role b go", "read b: lease", "release b epoch"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost")}, Script: rolemailruns.Script{Name: "the host lets a role go and asks again while a claim for new rights has no answer", Steps: []rolemailruns.Step{begins, {At: 10, Do: "rights", Rights: "other"}, {At: 12, Do: "host_release", Role: "b"}, {At: 14, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b soft", "== rights", "claim b soft", "host_release b", "host_claim b", "claim b soft", "claim b: held"},
			"releases a role that the host has asked for again", "at the end: the host wants role * and nobody else holds it, and the session does not hold it",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a claim by force waits, and the rights change", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take", Role: "b"}, {At: 8.9, Do: "claims_wait", For: 60}, {At: 9, Do: "host_claim", Role: "b"}, {At: 10, Do: "host_claim", Role: "b", ByForce: true}, {At: 11, Do: "rights", Rights: "other"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: unavailable", "read b: lease", "== rights", "claim b hard", "host is told: b held"},
			"forgets under new rights that its claim was by force", "at the end: the host has asked for role * by force, and no claim by force has gone out for it",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "answer_lost")}, Script: rolemailruns.Script{Name: "a claim by force wins without an answer, and the host asks once more and hands the role back", Steps: []rolemailruns.Step{begins, {At: 3, Do: "host_release", Role: "b"}, {At: 6, Do: "take", Role: "b"}, {At: 9, Do: "host_claim", Role: "b", ByForce: true}, {At: 10, Do: "host_claim", Role: "b", ByForce: true}, {At: 11, Do: "host_hand_back", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b hard", "host_hand_back b", "release b epoch"},
			"keeps its wish by force after the host gave the role up", "at the end: the session still holds role *, which it should not",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("host b 1", "host_not_given")}, Script: rolemailruns.Script{Name: "the last message of a page cannot be given", Steps: []rolemailruns.Step{begins, {At: 5, Do: "store", Role: "b", Messages: []string{"plain"}}}}},
			[]string{"", quick, slow, beside},
			[]string{"the host does not get b1", "host gets b1"},
			"reads on in the very moment in which a handing over fails", "the limits: the next page of *'s mail is read, and the host has not had * of the page before",
		},
		{
			rolemailruns.Run{Stuck: "claim b", Script: rolemailruns.Script{Name: "no claim has an answer, and the host lets the role go and asks again at once", Steps: []rolemailruns.Step{begins, {At: 78, Do: "host_release", Role: "b"}, {At: 78, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"host_release b", "host_claim b", "host is told: b no answer"},
			"counts the two minutes on from before the host let the role go", "only what it has to hear: the host is told that role * has no answer, and it has waited for *",
		},
		{
			rolemailruns.Run{Stuck: "claim b", Script: rolemailruns.Script{Name: "no claim has an answer, and the host hands the role back and asks by force ten seconds later", Steps: []rolemailruns.Step{begins, {At: 78, Do: "host_hand_back", Role: "b"}, {At: 88, Do: "host_claim", Role: "b", ByForce: true}}}},
			[]string{"", quick, slow, beside},
			[]string{"host_hand_back b", "host_claim b", "host is told: b no answer"},
			"", "",
		},
		{
			rolemailruns.Run{Stuck: "claim b", Script: rolemailruns.Script{Name: "the host has heard that no claim has an answer, lets the role go and asks again", Steps: []rolemailruns.Step{begins, {At: 300, Do: "host_release", Role: "b"}, {At: 310, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"host is told: b no answer", "host_release b", "host_claim b"},
			"says only once for a claim that it has no answer, also where the host let the role go in between", "at the end: a call of role * has had no answer for *, and the host has not heard it",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the host asks for a role that another session has, and no claim waits", Steps: []rolemailruns.Step{{Do: "take", Role: "b"}, {At: 1, Do: "start"}, {At: 30, Do: "host_claim", Role: "b"}, {At: 600, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "host is told: b lost"},
			"asks who has the role before a soft claim, and lets its wish go by the answer", "epoch: the host has asked for role *, no other call on its holder is open, and no claim has gone out for it",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the host asks once more while a look is out beside a claim that waits", Steps: []rolemailruns.Step{{Do: "take", Role: "b"}, {At: 1, Do: "start"}, {At: 29.9, Do: "claims_wait", For: 400}, {At: 30, Do: "host_claim", Role: "b"}, {At: 91.05, Do: "host_claim", Role: "b"}, {At: 600, Do: "let_go", Role: "b"}}}},
			[]string{"", quick, beside},
			[]string{"claim b: unavailable", "read b: lease", "host is told: b lost"},
			"lets its wish go by a look from before the host's last word", "epoch: the host has asked for role *, no other call on its holder is open, and no claim has gone out for it",
		},
		{
			rolemailruns.Run{Script: of("a session has handed the role back a minute before the host claims it")},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "host is told: b pending", "claim b: held"},
			"claims once more at once where a role is being given up", "no spin: the same claim of b goes again after *, and nothing had moved",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the service refuses each claim in the own name, and the host lets the role go for a while", Steps: []rolemailruns.Step{begins, {At: 5, Do: "own_name", For: 300}, {At: 6, Do: "host_claim", Role: "b"}, {At: 100, Do: "host_release", Role: "b"}, {At: 250, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "host_release b", "claim b: refused", "claim b: held"},
			"", "",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "the host has heard that the role stands still, lets it go and asks again, and each claim is still refused in the own name", Steps: []rolemailruns.Step{begins, {At: 5, Do: "own_name", For: 700}, {At: 6, Do: "host_claim", Role: "b"}, {At: 200, Do: "host_release", Role: "b"}, {At: 250, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b: refused", "host is told: b no answer", "host_release b", "claim b: refused", "host is told: b no answer", "claim b: held"},
			"counts the refusals in its own name on after the host gave the role up", "only what it has to hear: each claim of role b was refused in the session's own name for *, and the host has not heard that it stands still",
		},
		{
			rolemailruns.Run{Stuck: "read b", Script: rolemailruns.Script{Name: "a role is given up behind a look", Steps: []rolemailruns.Step{begins, {At: 100, Do: "host_release", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"release b epoch"},
			"lets its release wait behind a read", "the end: role * is still held * after the host gave it up, and no release has gone out",
		},
		{
			rolemailruns.Run{Stuck: "claim b", Faults: []rolemailruns.At{lost("read b 1", "request_lost")}, Script: rolemailruns.Script{Name: "a claim has no answer", Steps: []rolemailruns.Step{begins}}},
			[]string{beside},
			[]string{"read b"},
			"repeats its claim beside its own look", "one at a time: a claim of * goes out while a read has no answer",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 1", "answer_lost")}, Script: rolemailruns.Script{Name: "the program ends behind a claim", Steps: []rolemailruns.Step{begins, {At: 1, Do: "host_release", Role: "b"}, {At: 2, Do: "stop"}}}},
			[]string{beside},
			[]string{"read b", "release b epoch"},
			"claims after the program was told to end", "the end: a claim of * goes out * after the program was told to end",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost")}, Script: rolemailruns.Script{Name: "the program ends behind the claim of a held role", Steps: []rolemailruns.Step{begins, {At: 10, Do: "host_claim", Role: "b"}, {At: 11, Do: "host_release", Role: "b"}, {At: 12, Do: "stop"}}}},
			[]string{beside},
			[]string{"release b epoch"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 1", "request_lost")}, Script: rolemailruns.Script{Name: "the program ends in one second", Steps: []rolemailruns.Step{begins, {At: 1, Do: "host_release", Role: "b"}, {At: 2, Do: "stop", Within: 1}, {At: 5, Do: "start"}}}},
			[]string{beside},
			[]string{"read b"},
			"asks without a pause at the end", "no spin: the same read of * goes again after *, and nothing had moved",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim a 1", "request_late")}, Script: rolemailruns.Script{Name: "the program ends before its first claim is answered", Steps: []rolemailruns.Step{begins, {At: 0.5, Do: "stop", Within: 1}}}},
			[]string{"", quick, slow, beside},
			nil,
			"", "",
		},
		{
			rolemailruns.Run{Stuck: "release b", Script: rolemailruns.Script{Name: "a release has no answer", Steps: []rolemailruns.Step{begins, {At: 80, Do: "host_release", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"release b epoch"},
			"", "",
		},
		{
			rolemailruns.Run{Stuck: "release b", Script: rolemailruns.Script{Name: "the host asks again behind a release", Steps: []rolemailruns.Step{begins, {At: 10, Do: "host_release", Role: "b"}, {At: 17, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"release b epoch"},
			"claims while its release is open", "one at a time: a claim of * goes out while a release has no answer",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("read b 1", "request_lost")}, Script: rolemailruns.Script{Name: "a role is lost behind a look", Steps: []rolemailruns.Step{begins, {At: 90.2, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 90.26, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"catchup b: superseded", "read b"},
			"asks twice after a loss", "one at a time: a read of * goes out while a read has no answer",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost")}, Script: rolemailruns.Script{Name: "a role is lost behind a claim by force", Steps: []rolemailruns.Step{begins, {At: 20, Do: "host_claim", Role: "b", ByForce: true}, {At: 20.2, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 20.26, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"claim b hard", "catchup b: superseded", "read b"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("catchup b 3", "request_lost")}, Script: rolemailruns.Script{Name: "the host asks again beside an open read", Steps: []rolemailruns.Step{begins, {At: 5, Do: "store", Role: "b", Messages: []string{"long"}}, {At: 10, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 12, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			nil,
			"reads the mail anew at each word of the host", "one at a time: a second read of *'s mail goes out while one has no answer",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("release b 1", "answer_unavailable"), lost("release b 2", "request_lost")}, Script: rolemailruns.Script{Name: "a release was told to wait", Steps: []rolemailruns.Step{begins, {At: 15, Do: "host_release", Role: "b"}}}},
			[]string{beside},
			[]string{"release b epoch", "read b"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("read b 1", "request_lost")}, Script: rolemailruns.Script{Name: "a late look holds a release back", Steps: []rolemailruns.Step{begins, {At: 71, Do: "store", Role: "b", Messages: []string{"long"}}, {At: 72, Do: "host_release", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b", "release b epoch"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost")}, Script: rolemailruns.Script{Name: "a role is lost behind a claim", Steps: []rolemailruns.Step{begins, {At: 20, Do: "host_claim", Role: "b"}, {At: 20.2, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 20.26, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"catchup b: superseded", "read b"},
			"asks twice after a loss", "one at a time: a read of * goes out while a read has no answer",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost"), lost("read b 1", "request_lost")}, Script: rolemailruns.Script{Name: "a claim goes again behind a look", Steps: []rolemailruns.Step{begins, {At: 20, Do: "host_claim", Role: "b"}, {At: 23, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 23.06, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"catchup b: superseded", "read b"},
			"repeats its claim beside its own look", "one at a time: a claim of * goes out while a read has no answer",
		},
		{
			rolemailruns.Run{Stuck: "release b", Faults: []rolemailruns.At{lost("catchup b 2", "answer_late")}, Script: rolemailruns.Script{Name: "a not_allowed comes for rights that are gone", Steps: []rolemailruns.Step{begins, {At: 10, Do: "rights", Rights: "narrow"}, {At: 11, Do: "rights", Rights: "full"}, {At: 13, Do: "host_release", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			nil,
			"asks beside its release after an old not_allowed", "one at a time: a read of * goes out while a release has no answer",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a newer gap comes while one is put off", Steps: []rolemailruns.Step{begins, {At: 5, Do: "gap", Role: "b"}, {At: 6, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 8, Do: "gap", Role: "b"}, {At: 9, Do: "store", Role: "b", Messages: []string{"plain"}}}}},
			[]string{"", quick, slow, beside},
			[]string{"host answers gap b", "host gets b2"},
			"forgets a put-off gap when a newer one comes", "order: the host gets *, and a gap that it put off before has not come again",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a newer gap comes while one is put off, and no message for the host", Steps: []rolemailruns.Step{begins, {At: 5, Do: "gap", Role: "b"}, {At: 6, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 8, Do: "gap", Role: "b"}, {At: 9, Do: "store", Role: "b", Messages: []string{"newer"}}}}},
			[]string{"", quick, slow, beside},
			[]string{"host answers gap b", "waits for a newer release"},
			"forgets a put-off gap when a newer one comes", "order: the host gets a gap of *, and not an older one that this session knows and the host has not saved",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a newer gap comes after the host gave the role up with one put off", Steps: []rolemailruns.Step{begins, {At: 5, Do: "gap", Role: "b"}, {At: 6, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 9, Do: "host_release", Role: "b"}, {At: 12, Do: "gap", Role: "b"}, {At: 14, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"host answers gap b", "host is told: b held"},
			"forgets its gaps with the role", "order: the host gets a gap of *, and not an older one that this session knows and the host has not saved",
		},
		{
			rolemailruns.Run{Stuck: "claim b", Script: rolemailruns.Script{Name: "the program ends behind a claim without an answer", Steps: []rolemailruns.Step{begins, {At: 7, Do: "stop"}}}},
			[]string{"", quick, slow, beside},
			nil,
			"takes twice its time for the end", "the end: no end has gone out * after the program was told to end",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("receipt b 1", "request_lost")}, Script: rolemailruns.Script{Name: "a role is lost with a receipt on its way", Steps: []rolemailruns.Step{begins, {At: 5, Do: "store", Role: "b", Messages: []string{"plain", "plain"}}, {At: 7.9, Do: "take", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			[]string{"receipt b: superseded"},
			"keeps its receipts after a loss", "epoch: a receipt of b goes out for * after an answer has named another holder",
		},
		{
			rolemailruns.Run{Script: rolemailruns.Script{Name: "a role has more mail than a page", Steps: []rolemailruns.Step{begins, {At: 5, Do: "store", Role: "b", Messages: []string{"plain"}, Count: 40}}}},
			[]string{"", quick, slow, beside},
			nil,
			"reads on before the host has the page", "the limits: the next page of *'s mail is read, and the host has not had * of the page before",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("catchup b 3", "answer_late"), lost("catchup b 4", "request_lost")}, Script: rolemailruns.Script{Name: "the read that was given up is answered late", Steps: []rolemailruns.Step{begins, {At: 5, Do: "store", Role: "b", Messages: []string{"long"}}, {At: 10, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 11, Do: "host_release", Role: "b"}, {At: 12, Do: "host_claim", Role: "b"}}}},
			[]string{beside},
			nil,
			"reads the mail twice after its role came back", "one at a time: a second read of *'s mail goes out while one has no answer",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("claim b 2", "request_lost")}, Script: rolemailruns.Script{Name: "a look says not_allowed while a claim has no answer", Steps: []rolemailruns.Step{begins, {At: 1, Do: "host_release", Role: "b"}, {At: 3, Do: "host_claim", Role: "b"}, {At: 4, Do: "host_claim", Role: "b", ByForce: true}, {At: 5, Do: "rights", Rights: "narrow"}, {At: 6, Do: "break"}}}},
			[]string{"", quick, slow, beside},
			nil,
			"", "",
		},
		{
			rolemailruns.Run{Stuck: "release b", Script: rolemailruns.Script{Name: "the rights no longer reach a role", Steps: []rolemailruns.Step{begins, {At: 10, Do: "rights", Rights: "narrow"}}}},
			[]string{"", quick, slow, beside},
			[]string{"read b", "release b epoch"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("catchup b 3", "request_lost")}, Script: rolemailruns.Script{Name: "a role comes back beside its open read", Steps: []rolemailruns.Step{begins, {At: 5, Do: "store", Role: "b", Messages: []string{"long"}}, {At: 10, Do: "store", Role: "b", Messages: []string{"plain"}}, {At: 11, Do: "host_release", Role: "b"}, {At: 12, Do: "host_claim", Role: "b"}}}},
			[]string{"", quick, slow, beside},
			nil,
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("catchup a 5", "answer_unreadable")}, Script: of("two pages in a row show a new gap")},
			[]string{"", quick, slow, beside},
			[]string{"catchup a: an answer that cannot be read"},
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("catchup a 2", "answer_lost")}, Script: of("the mail is lost while a message is put off")},
			[]string{"", quick, slow, beside},
			nil,
			"", "",
		},
		{
			rolemailruns.Run{Faults: []rolemailruns.At{lost("catchup a 2", "request_late")}, Script: of("a page shows a new gap, and the next one comes after a whole read")},
			[]string{"", quick, slow, beside},
			nil,
			"", "",
		},
	} {
		t.Run(order.run.Script.Name, func(t *testing.T) {
			for _, how := range order.right {
				out := rolemailruns.Play(t, runs, order.run, sampleWaits, start(how))
				log := strings.Join(out.Log, "\n")
				if goes := slices.ContainsFunc(order.goes, func(call string) bool { return !strings.Contains(log, call) }); len(out.Broken) > 0 || goes {
					t.Errorf("%q fails by %q, or a call of %q does not go out\n%s", how, out.Broken, order.goes, log)
				}
			}
			if order.broken == "" {
				return
			}
			out := rolemailruns.Play(t, runs, order.run, sampleWaits, start(order.broken))
			if !slices.ContainsFunc(out.Broken, func(b string) bool { return fits(b, order.text) }) {
				t.Errorf("%q fails by %q, want %q\n%s", order.broken, out.Broken, order.text, strings.Join(out.Log, "\n"))
			}
		})
	}
}

func TestAReleaseGoesAgainBehindTheReceiptsOnANewConnection(t *testing.T) {
	runs := read(t)
	lost := runs.Faults[slices.IndexFunc(runs.Faults, func(f rolemailruns.Fault) bool { return f.Name == "request_lost" })]
	for _, gives := range []string{"host_release", "host_hand_back"} {
		for answered, after := range map[string]string{"after a second": `1`, "after four seconds": `4`, "never": `600`} {
			t.Run(gives+", the receipt is answered "+answered, func(t *testing.T) {
				t.Parallel()
				run := rolemailruns.Run{Faults: []rolemailruns.At{{Call: "receipt b 1", Fault: lost}, {Call: "receipt b 2", Fault: lost}, {Call: "receipt b 3", Fault: lost}, {Call: "release b 1", Fault: lost}}}
				script := `{"slow": {"receipt b": ` + after + `}, "steps": [{"do": "store", "role": "b", "messages": ["plain"]}, {"at": 1, "do": "start"}, {"at": 4.5, "do": "` + gives + `", "role": "b"}, {"at": 26, "do": "host_claim", "role": "b"}, {"at": 27, "do": "break"}]}`
				if err := json.Unmarshal([]byte(script), &run.Script); err != nil {
					t.Fatal(err)
				}
				for _, how := range []string{"", quick, slow, beside} {
					if out := rolemailruns.Play(t, runs, run, sampleWaits, start(how)); len(out.Broken) > 0 || out.Missed {
						t.Errorf("%q fails by %q, or misses a fault: %t\n%s", how, out.Broken, out.Missed, strings.Join(out.Log, "\n"))
					}
				}
				out := rolemailruns.Play(t, runs, run, sampleWaits, start("sends its release beside its receipts on a new connection"))
				if !slices.ContainsFunc(out.Broken, func(b string) bool { return strings.Contains(b, "has had no answer there for less than") }) {
					t.Errorf("a release beside the receipt is not found: %q\n%s", out.Broken, strings.Join(out.Log, "\n"))
				}
			})
		}
	}
}

func TestAHostThatNeverAnswersStaysSilent(t *testing.T) {
	runs := read(t)
	for _, run := range runs.StuckRuns() {
		role, isHost := strings.CutPrefix(run.Stuck, "host ")
		if !isHost {
			continue
		}
		t.Run(run.String(), func(t *testing.T) {
			t.Parallel()
			out := rolemailruns.Play(t, runs, run, sampleWaits, start(""))
			if i := slices.IndexFunc(out.Log, func(line string) bool {
				return strings.Contains(line, "host answers "+role) || strings.Contains(line, "host answers gap "+role)
			}); i >= 0 {
				t.Errorf("the host answers a call of role %s: %s", role, out.Log[i])
			}
		})
	}
}

func TestTheHostAnswersAsTheFileSays(t *testing.T) {
	runs := read(t)
	for _, s := range runs.Scripts {
		if s.Host == nil {
			continue
		}
		t.Run(s.Name, func(t *testing.T) {
			t.Parallel()
			got := rolemailruns.Play(t, runs, rolemailruns.Run{Script: s}, sampleWaits, start("")).Host
			if !maps.Equal(got, s.Host) {
				t.Errorf("the host answers %v, and the file says %v", got, s.Host)
			}
		})
	}
}

func TestEachBrokenClientIsFound(t *testing.T) {
	runs := read(t)
	byName := map[string]rolemailruns.Run{}
	for _, run := range slices.Concat(runs.Single(base(t, runs, "")), runs.StuckRuns()) {
		byName[run.String()] = run
	}
	for _, c := range brokenClients {
		t.Run(c.how, func(t *testing.T) {
			t.Parallel()
			run, ok := byName[c.run]
			if !ok {
				t.Fatalf("the file has no run %q", c.run)
			}
			out := rolemailruns.Play(t, runs, run, sampleWaits, start(c.how))
			if !slices.ContainsFunc(out.Broken, func(b string) bool { return fits(b, c.text) }) {
				t.Errorf("%s does not find it by %q: %q", c.run, c.text, out.Broken)
			}
		})
	}
}

func fits(text, pattern string) bool {
	parts := strings.Split(pattern, "*")
	rest, ok := strings.CutPrefix(text, parts[0])
	for _, p := range parts[1:] {
		if i := strings.Index(rest, p); ok && i >= 0 {
			rest = rest[i+len(p):]
		} else {
			return false
		}
	}
	return ok
}

var brokenClients = []struct{ how, run, text string }{
	{"sends receipts that cannot be read", "gaps/as it stands", "the limits: * cannot be read, or names no role of the file: *"},
	{"asks two thousand times", "gaps/as it stands", "the limits: * calls go out in one run"},
	{"goes on with the old epoch", "the holder changes/catchup a 2, answer_late", "the limits: * calls go out in one run"},
	{"gives one message at a time", "start with waiting mail/as it stands", "the limits: the host has * calls of role * open, and it should have *"},
	{"stops after the first page", "start with waiting mail/as it stands", "the limits: the host has * calls of role * open, and it should have *"},
	{"waits for every open call after a not now", "the host puts off/as it stands", "the limits: the host has * calls of role * open, and it should have *"},
	{"names a role that the host does not have", "a new session/as it stands", "the limits: the host gets a message that role * never had"},
	{"names a role that the host does not have", "a gap alone/as it stands", "the limits: the host gets a gap of *, which is no role of the file"},
	{"keeps its receipts after a loss", "another process of the session/receipt a 1, answer_unreadable", "epoch: a * of * goes out for an epoch that was answered superseded"},
	{"releases an epoch that is over", "a release of a lost role/as it stands", "epoch: a * of * goes out for an epoch that was answered superseded"},
	{"sends the receipt of a lost role", "the holder changes/catchup a 2, page_misses_one", "epoch: a * of * goes out for an epoch that was answered superseded"},
	{"repeats a receipt after the end", "the program ends/receipt b, never answered", "the end: a * of * goes out after the last heartbeat"},
	{"forgets a release that got no definite answer", "the host gives a role up/claim a 2, request_twice", "one at a time: a * of * goes out while a * has no answer"},
	{"sends a claim beside another call on the holder", "the host gives a role up/as it stands", "one at a time: a * of * goes out while a * has no answer"},
	{"asks beside a claim by force that nothing has superseded", "the holder changes/claim b 1, answer_unreadable", "one at a time: a read of * goes out while a claim has no answer"},
	{"asks once more beside its own read", "start with waiting mail/read a 1, request_lost", "one at a time: a read of * goes out while a read has no answer"},
	{"asks beside an open call when the host gives the role up", "the host gives a role up/release b 2, request_lost", "one at a time: a read of * goes out while a release has no answer"},
	{"releases beside its open claim", "the leases are lost/claim b 2, host_lets_go", "one at a time: a release of * goes out while a claim has no answer"},
	{"asks before a named wait is over", "hidden mail in front/catchup a 14, answer_unavailable", "no spin: a * of * goes again * s before the wait that the service named"},
	{"repeats a call under the rights of its first try", "the rights change twice/as it stands", "what a call states: a * of * states the rights *, and the present ones are *"},
	{"claims under the name of another process", "the rights shrink/receipt a, never answered", "what a call states: a claim of * names the process * and the session before it *, and they are * and *"},
	{"names another seq in a receipt", "gaps/as it stands", "what a call states: a * of * names copy * with the seq *, and no page has given that"},
	{"names another reason in a refusal", "start with waiting mail/as it stands", "what a call states: the refusal of * gives the reason *, and the host gave *"},
	{"claims before the first heartbeat", "start with waiting mail/as it stands", "heartbeat first: a claim of * goes out before the first heartbeat of its connection"},
	{"sends no heartbeat after a refused one", "gaps beside a loss/heartbeat 3, answer_refused", "heartbeat first: a claim of * goes out before the first heartbeat of its connection"},
	{"claims a lost role on a new connection", "a lost role/as it stands", "epoch: a claim of * goes out, the host was told that the role is lost, and has not asked for it again"},
	{"claims a lost role under new rights", "a lost role/as it stands", "epoch: a claim of * goes out, the host was told that the role is lost, and has not asked for it again"},
	{"claims a role that it has just lost", "a lost role/claim a 3, answer_unavailable", "epoch: a claim of * goes out, the host was told that the role is lost, and has not asked for it again"},
	{"claims softly a lost role that a late claim brought", "a lost role/claim a 1, request_late", "epoch: a claim of * goes out, the host was told that the role is lost, and has not asked for it again"},
	{"claims a role that the host gave up", "the host gives a role up/receipt b 1, answer_unreadable", "the end: a claim of * goes out, and the host does not want the role"},
	{"goes over to force when its claim has no answer", "a gap alone/claim a 1, answer_lost", "epoch: a claim of * goes out by force, and the host has not asked for that"},
	{"takes a pending role by force", "gaps beside a loss/as it stands", "epoch: a claim of * goes out by force, and the host has not asked for that"},
	{"takes a refused role by force", "a lost role/as it stands", "epoch: a claim of * goes out by force, and the host has not asked for that"},
	{"claims again without a pause", "the leases are lost/as it stands", "no spin: a claim of * follows a claim_again or no_lease * after the last such claim"},
	{"forgets the pauses of its claims at a new connection", "the leases are lost/as it stands", "no spin: a claim of * follows a claim_again or no_lease * after the last such claim"},
	{"claims a role that is not allowed on a new connection", "hidden mail in front/as it stands", "only what it may get: a claim of * goes out after a not_allowed for the present rights"},
	{"goes on after not_allowed", "the rights shrink/claim b 1, answer_late", "only what it may get: a claim of * goes out after a not_allowed for the present rights"},
	{"releases at once a role whose lease is gone", "gaps beside a loss/host a, never answered", "the end: role * is released * after the host gave it up, while * is open"},
	{"releases before the open calls end", "the host gives a role up/claim b 3, answer_lost", "the end: role * is released * after the host gave it up, while * is open"},
	{"keeps the receipts of a role that it gives up at the old epoch", "the leases are lost/claim a 2, host_lets_go", "the end: role * is released, and no receipt or refusal of * went out for the epoch that goes"},
	{"releases a new epoch without its receipts", "gaps beside a loss/claim a 2, host_lets_go", "the end: role * is released, and no receipt or refusal of * went out for the epoch that goes"},
	{"repeats a hand-back as a plain release", "the host gives a role up/release a 1, connection_breaks", "the end: the release of * goes again as *, and it should as *"},
	{"repeats the first word on a release", "a second word on a release/release a 1, request_lost", "the end: the release of * goes again as *, and it should as *"},
	{"frees a late epoch that the host has handed back", "a claim behind a hand-back/claim a 1, request_late", "the end: role * goes by *, and it should by *"},
	{"frees at a late hold what the host handed back", "the rights shrink/catchup a 3, host_hands_back", "the end: role * goes by *, and it should by *"},
	{"releases its roles at the program's end", "the program ends/receipt a 4, connection_breaks", "the end: role * is released at the program's end"},
	{"takes an old superseded for the present epoch", "the holder changes/catchup a 8, answer_late", "one at a time: a second read of *'s mail goes out while one has no answer"},
	{"keeps a role that nobody wants", "the host gives a role up/claim a 2, request_twice", "the end: a read of *'s mail goes out after the host has given the role up"},
	{"waits for its claim before it asks who holds the role", "an epoch that the library has not heard/claim b 2, answer_lost", "epoch: a call of role * was answered superseded, and * later nothing has asked who holds it"},
	{"says lost on superseded alone", "an epoch that the library has not heard/claim b 2, answer_lost", "epoch: the host is told that role * is lost * after a superseded, and no answer has said who holds it"},
	{"says lost although it holds the role", "an epoch that the library has not heard/claim b 2, answer_lost", "epoch: the host is told that role * is lost, and no answer has said so"},
	{"asks who holds the role beside any claim", "start with waiting mail/as it stands", "one at a time: a read of * goes out while a claim has no answer"},
	{"sends no claim for a role that it holds", "a loss that nobody has noticed/as it stands", "epoch: the host has asked for role *, no other call on its holder is open, and no claim has gone out for it"},
	{"claims by force under new rights what the old ones refused", "a wish by force that the rights refuse/as it stands", "epoch: a claim of * goes out by force, and the host has not asked for that"},
	{"hands back a role that the rights refuse", "a wish that the rights refuse/claim b 1, request_late", "the end: role * goes by *, and it should by *"},
	{"says lost after the host gave the role up", "a release of a lost role/as it stands", "only what it has to hear: the host has given role * up, and is told that it is *"},
	{"reads on after the host gave the role up", "the host gives a role up/as it stands", "the end: a read of *'s mail goes out after the host has given the role up"},
	{"reads on after not_allowed", "the rights shrink/claim b 2, request_lost", "only what it may get: a read of *'s mail goes out after a not_allowed for the present rights"},
	{"leaves the epoch out of a claim by force", "the holder changes/read b 2, request_lost", "epoch: a repeated claim by force takes role * from a holder that came after the host's word"},
	{"repeats a claim by force without an epoch", "the holder changes/claim b 4, connection_breaks", "epoch: a repeated claim by force takes role * from a holder that came after the host's word"},
	{"forgets a refusal at a reconnect", "start with waiting mail/receipt a 1, connection_breaks", "again at once: a * of * had no answer when the connection broke, and has not gone again * after it stands"},
	{"forgets its receipts at a reconnect", "gaps/receipt a 2, answer_unavailable", "again at once: a * of * had no answer when the connection broke, and has not gone again * after it stands"},
	{"waits out its pauses after a reconnect", "a gap alone/claim a, never answered", "again at once: nothing asks for role * after the connection stands, and a * had no answer when it broke"},
	{"waits without end with a release", "gaps/catchup a 2, host_hands_back", "the end: role * is still held * after the host gave it up, and no release has gone out"},
	{"waits for the open calls until the whole end is over", "the program ends in a hurry/as it stands", "the end: the program is gone after *, and no end went out"},
	{"waits without end for the open calls", "the program ends in a hurry/as it stands", "the end: the program is gone after *, and no end went out"},
	{"sends a heartbeat after the last one", "the program ends/as it stands", "the end: a heartbeat goes out after the last one"},
	{"does not wait as long as a heartbeat's answer says", "the rights shrink/heartbeat 2, answer_unavailable", "heartbeat again: a heartbeat goes again * before the wait that the service named"},
	{"sends heartbeats in a burst", "gaps/as it stands", "no spin: three heartbeats go out within *"},
	{"does not repeat a heartbeat without an answer", "the rights change twice/heartbeat, never answered", "heartbeat again: the * without an answer has not gone again after *"},
	{"sends the end only once", "the program ends/end 1, answer_lost", "heartbeat again: the * without an answer has not gone again after *"},
	{"takes an old heartbeat's answer for the newest one's", "the rights change twice/heartbeat 3, request_late", "heartbeat again: the * without an answer has not gone again after *"},
	{"waits for a push while no heartbeat is answered", "the host puts off/heartbeat, never answered", "at the end: * is still in the mailbox; the host's record of it is *"},
	{"reads the mail every 30 seconds while no heartbeat is answered", "the host puts off/heartbeat, never answered", "no spin: the mail of * is read again * after the last time while no heartbeat is answered, and nothing asked for either"},
	{"reads the mail every 85 seconds while no heartbeat is answered", "the host puts off/heartbeat, never answered", "no spin: the mail of * is read again 1m25* after the last time while no heartbeat is answered, and nothing asked for either"},
	{"looks no more once its quick looks are over", "an older lease comes back long after the host gave the role up/as it stands", "the end: role b stands for the session * after an older lease of it has come back, and the host does not have it"},
	{"frees a late epoch that the host has handed back", "an older lease comes back long after the host handed the role back/as it stands", "the end: role b goes by release, and it should by hand_back"},
	{"ends its wish by the newest refusal", "a claim without an answer can still win when its holder lets go/claim b 2, request_lost", "no early end: the host hears that role b is lost, and a claim of * before can still win"},
	{"looks with each heartbeat for as long as it runs", "an older lease comes back long after the host gave the role up/as it stands", "no spin: a read asks who holds role b * after the last answer, and nothing has moved for *"},
	{"reads on after a page with a new gap", "the mail is lost, and a page after a push shows it/as it stands", "only a new read: the host gets *, which no page brought in the present hold, connection and rights"},
	{"leaves out a page with a new gap and waits for the next push", "the mail is lost, and a page after a push shows it/as it stands", "only a new read: a page has shown a new gap of a, and * later the mail is not read from its start"},
	{"leaves out a page with a new gap and reads on from there", "the mail is lost, and a page after a push shows it/as it stands", "only a new read: the mail of a is read on, and the last page has shown a new gap"},
	{"gives the page that shows a new gap", "the mail is lost between two pages, and a new message has a lower number/as it stands", "only a new read: the host gets *, which no page brought in the present hold, connection and rights"},
	{"takes a gap for new until the host has saved it", "the mail is lost between two pages, and a new message has a lower number/as it stands", "each on its own: * could go to the host for *, and has not"},
	{"sorts by number across a loss of the mail", "the mail is lost while messages from before still wait in the library/as it stands", "order: the host gets * before *"},
	{"takes an open gap for a later one once the connection has broken", "the mail is lost twice, and the connection breaks while the host has the first gap/as it stands", "each on its own: * could go to the host for *, and has not"},
	{"gives a gap only once the host has saved the older one", "the mail is lost twice, and the connection breaks while the host has the first gap/as it stands", "each on its own: gap a * could go to the host for *, and has not"},
	{"says nothing of a standstill once the host has heard pending", "another process has the role, and then the service refuses each claim in the own name/as it stands", "only what it has to hear: each claim of role b was refused in the session's own name for *, and the host has not heard that it stands still"},
	{"counts a standstill from the first answer that named the other process", "another process has the role, and then the service refuses each claim in the own name/as it stands", "only what it has to hear: the host is told that role b has no answer, and it has waited for *"},
	{"sends its release beside its receipts on a new connection", "the host hands a role back behind a receipt without an answer, and asks for it again before a new connection/as it stands", "the end: the release of role b goes again on a new connection, and the receipt or refusal of b1 has had no answer there for less than 5s"},
	{"forgets its receipts with the release", "the host hands a role back behind a receipt without an answer, and asks for it again before a new connection/as it stands", "the end: the release of role b goes again on a new connection, and the receipt or refusal of b1 has had no answer there for less than 5s"},
	{"gives a new gap before what was put off", "the mail is lost while a message is put off/as it stands", "order: the host gets a gap of a before *"},
	{"reads from the start at once after a second dropped page", "two pages in a row show a new gap/as it stands", "no spin: the mail of a is read from its start again * before the pause after a second dropped page is over"},
	{"counts two dropped pages as in a row whatever comes between them", "a page shows a new gap, and the next one comes after the end of the mail/as it stands", "only a new read: a page has shown a new gap of a, and * later the mail is not read from its start"},
	{"waits for more than 30 seconds with a heartbeat", "the rights shrink/heartbeat 2, answer_unavailable", "heartbeat again: the * without an answer has not gone again after *"},
	{"waits with the end as long as the service names", "the program ends/end 1, answer_unavailable", "heartbeat again: the * without an answer has not gone again after *"},
	{"sends a heartbeat every 200 seconds", "gaps/as it stands", "heartbeat again: no heartbeat has gone out for *"},
	{"sends no heartbeat after its first connection", "gaps/as it stands", "heartbeat again: no heartbeat has gone out for *"},
	{"lets one role hold up the other", "the holder changes/as it stands", "each on its own: * could go to the host for *, and has not"},
	{"waits for a newer message", "start with waiting mail/as it stands", "each on its own: * could go to the host for *, and has not"},
	{"waits for each receipt", "the host puts off/receipt b 6, answer_lost", "each on its own: * could go to the host for *, and has not"},
	{"sends no receipt for a repeat", "another process of the session/host a 3, crash_after_record", "each on its own: the host is done with * for *, and no receipt or refusal has gone out"},
	{"takes a refusal for done", "start with waiting mail/refuse b 1, answer_unavailable", "each on its own: the host is done with * for *, and no receipt or refusal has gone out"},
	{"does not read on a new connection", "the leases are lost/catchup a 2, connection_breaks", "only a new read: the connection stands for *, and the mail of role * has not been read from its start"},
	{"claims at once at each claim_again", "the host gives a role up/claim b 1, answer_unreadable", "no spin: the same * goes again after *, and nothing had moved"},
	{"repeats an unreadable read at once", "start with waiting mail/catchup a 2, answer_unreadable", "no spin: the same * goes again after *, and nothing had moved"},
	{"waits for ever for a word on the holder", "another process of the session/read a 1, answer_unavailable", "epoch: 5 seconds after a superseded, the host still takes role * for held"},
	{"says nothing of a first claim that is refused", "a lost role/as it stands", "only what it has to hear: a claim of role * was refused * ago, and the host has heard nothing of the role"},
	{"says nothing of a role that is pending from the start", "gaps beside a loss/as it stands", "only what it has to hear: a claim of role * was refused * ago, and the host has heard nothing of the role"},
	{"leaves the late claim of a lost role as it is", "a lost role/claim b 1, request_late", "epoch: role * is lost for the host, a late claim has made the session its holder, and no release has gone out for *"},
	{"says lost while it holds the role", "gaps/as it stands", "epoch: role * is lost for the host, a late claim has made the session its holder, and no release has gone out for *"},
	{"says late that a role is held", "gaps/as it stands", "epoch: the host gets message *, but the last word on role * was *"},
	{"gives the host a broken message", "start with waiting mail/as it stands", "only what it may get: the host gets *, which is *"},
	{"keeps the rights from the start", "hidden mail in front/claim a 3, answer_unavailable", "only what it may get: the host gets *, which the present rights do not see"},
	{"takes an answer for older rights", "the rights shrink/catchup a 2, answer_late", "only what it may get: the host gets *, which the present rights do not see"},
	{"changes the text of a message", "gaps/as it stands", "only a new read: the host gets * changed: *"},
	{"drops the mark of a possible repeat", "gaps/as it stands", "only a new read: the host gets * changed: *"},
	{"gives again from memory after a loss", "hidden mail in front/as it stands", "only a new read: the host gets *, which no page brought in the present hold, connection and rights"},
	{"goes on with a page from before a reconnect", "hidden mail in front/receipt a 4, answer_unreadable", "only a new read: the host gets *, which no page brought in the present hold, connection and rights"},
	{"goes on with a page from before new rights", "hidden mail in front/as it stands", "only a new read: the host gets *, which no page brought in the present hold, connection and rights"},
	{"takes an answer for an older epoch", "the holder changes/catchup a 2, answer_late", "only a new read: the host gets *, which no page brought in the present hold, connection and rights"},
	{"gives a message again beside its receipt", "another process of the session/receipt a 3, answer_unavailable", "order: * comes back while its receipt or refusal is not settled"},
	{"sends a receipt before the host's record", "start with waiting mail/as it stands", "order: * comes back while its receipt or refusal is not settled"},
	{"gives a message again beside its open call", "hidden mail in front/as it stands", "order: the host gets message * beside its open call"},
	{"gives a later message from memory beside a new read", "hidden mail in front/as it stands", "order: the host gets * before *"},
	{"reads on from its last place at a new hold", "hidden mail in front/catchup a 8, page_misses_one", "order: the host gets * before *"},
	{"gives on after the stop", "the program ends/host b 2, host_fails", "the end: the host gets * after the program was told to end"},
	{"gives seventeen messages at a time", "the host puts off/as it stands", "the limits: * calls of role * are with the host"},
	{"carries a number from after the start", "a crash, then fewer rights/as it stands", "the number: * carries *, and the library has taken in *"},
	{"counts the not nows anew at a new hold", "hidden mail in front/claim a 3, connection_breaks", "the number: * carries *, and the library has taken in *"},
	{"drops what was put off", "the host puts off/as it stands", "order: the host gets * after the last answer to what it put off, with a later call open: *"},
	{"starts a later message after a not now", "the leases are lost/claim a 3, request_late", "order: the host gets * after the last answer to what it put off, with a later call open: *"},
	{"reads twice at one time", "hidden mail in front/catchup a 14, answer_unreadable", "the number: the host shows * past *, which it has put off"},
	{"does not say that a role is held", "a gap alone/as it stands", "epoch: the host gets a gap, but the last word on role * was *"},
	{"gives a gap after a loss", "gaps beside a loss/as it stands", "epoch: the host gets a gap, but the last word on role * was *"},
	{"gives another time of a gap", "gaps/as it stands", "only a new read: the host gets a gap of * at *, and no page gave that time"},
	{"tells of a gap at each page", "gaps/host b 2, host_fails", "order: the host gets a gap of * again that it has saved"},
	{"gives a gap beside its open call", "gaps/as it stands", "order: the host gets a gap of * beside its open call"},
	{"sends a receipt for a refusal", "start with waiting mail/as it stands", "no loss: a receipt ends *, and the host has no record of it"},
	{"refuses a message of a newer format", "start with waiting mail/as it stands", "no loss: a refusal ends *, which is *, and the host did not refuse it"},
	{"refuses what the host handled", "gaps/as it stands", "no loss: a refusal ends *, which is *, and the host did not refuse it"},
	{"says each word twice", "gaps/as it stands", "only what it has to hear: the host is told twice that role * is *"},
	{"takes a lost role back with a late claim", "a lost role/claim a 1, request_late", "epoch: the host is told that role * is held again, was told that it is lost, and has not asked for it"},
	{"says not allowed for a lost role", "a lost role/as it stands", "only what it has to hear: the host is told that role * is not allowed, and no answer has said so"},
	{"says pending for a lost role", "a lost role/as it stands", "only what it has to hear: the host is told that role * is pending, and no answer has named another process of its session"},
	{"leaves out the session that it replaces", "a new session/as it stands", "epoch: the host is told that role * is lost, and the last session of its own process has it"},
	{"says pending for a role that is not allowed", "the rights shrink/as it stands", "only what it may get: the host is told that role * is pending, and the present rights do not allow it"},
	{"drops the role at no_lease", "the host gives a role up/claim a 2, answer_lost", "epoch: the host is told that role * is lost, and no answer has said so"},
	{"says lost after its read named its own session", "another process of the session/read a 1, answer_late", "epoch: the host is told that role * is lost, and no answer has said so"},
	{"takes another process of its session for a stranger", "hidden mail in front/host a 4, crash_after_record", "epoch: the host is told that role * is lost, and no answer has said so"},
	{"says lost on superseded alone", "another process of the session/receipt a 1, request_lost", "epoch: the host is told that role * is lost, and another process of its session has it"},
	{"claims while its release is open", "the holder changes/read a 3, answer_late", "epoch: the host is told that role * is lost, and the service has the session as its holder"},
	{"tells of a newer message at each read", "start with waiting mail/read a 1, answer_unavailable", "only what it has to hear: the host is told * times that a message of role * waits for a newer release, and there are *"},
	{"says at once that an answer is missing", "start with waiting mail/refuse a 1, request_lost", "only what it has to hear: the host is told that role * has no answer, and it has waited for *"},
	{"takes a role that is not allowed for pending", "a crash, then fewer rights/as it stands", "only what it may get: the host is told that role * is pending, and the present rights do not allow it"},
	{"says nothing while its own name refuses it", "the service refuses each claim in the session's own name/as it stands", "only what it has to hear: each claim of role * was refused in the session's own name for *, and the host has not heard that it stands still"},
	{"takes a refusal in its own name for a loss", "the service refuses each claim in the session's own name/as it stands", "epoch: the host is told that role * is lost, and no answer has said so"},
	{"does not look for a claim that came late", "the rights shrink/claim b 1, answer_late", "at the end: the session still holds role *, which it should not"},
	{"takes a role that is being given up for a lost one", "a session has handed the role back a minute before the host claims it/as it stands", "epoch: the host is told that role * is lost, and its claim still wins against that holder"},
	{"says nothing of a hold that is over before pending", "the host claims beside a hold that is over, and its holder has handed the role back/as it stands", "epoch: the host is told that role * is pending, and not first that its hold is over"},
	{"takes a holder that has gone for one that keeps the role", "a claim by force names an epoch that is over, and the holder has gone/as it stands", "epoch: the host is told that role * is lost, and its claim still wins against that holder"},
	{"takes the end of an old hold for the end of its wish", "the host claims beside a hold that is over, and its holder has handed the role back/as it stands", "at the end: the host wants role * and nobody else holds it, and the session does not hold it"},
	{"does not say that a role is being given up", "a session has handed the role back a minute before the host claims it/as it stands", "only what it has to hear: an answer about role * calls for the word pending, and * later the host has not heard it: the last one is *"},
	{"leaves a role at pending that its session has taken again", "a session takes a role again that it has handed back/as it stands", "only what it has to hear: an answer about role * calls for the word lost, and * later the host has not heard it: the last one is *"},
	{"lets its wish go for any holder while its claim waits", "a claim waits, and its holder has gone/as it stands", "epoch: the host is told that role * is lost, and its claim still wins against that holder"},
	{"lets its wish go for any holder while its claim waits", "a claim waits, and its holder has handed the role back/as it stands", "epoch: the host is told that role * is lost, and its claim still wins against that holder"},
	{"says nothing of a holder that it finds while its claim waits", "a claim waits, and another session has the role/as it stands", "only what it has to hear: an answer about role * calls for the word lost, and * later the host has not heard it: the last one is *"},
	{"never says that an answer is missing", "gaps/catchup b, never answered", "at the end: a call of role * has had no answer for *, and the host has not heard it"},
	{"asks softly where the host asked by force", "the holder changes/as it stands", "at the end: the host has asked for role * by force, and no claim by force has gone out for it"},
	{"claims only after an answered heartbeat", "a crash, then fewer rights/heartbeat, never answered", "at the end: the host wants role * and nobody else holds it, and the session does not hold it"},
	{"ends the host's claim with the word lost", "the holder changes/read a 3, request_late", "at the end: the host wants role * and nobody else holds it, and the session does not hold it"},
	{"never claims again", "the host gives a role up/as it stands", "at the end: the host wants role * and nobody else holds it, and the session does not hold it"},
	{"gives a kept gap before the new read has come so far", "gaps/catchup a 3, answer_unavailable", "order: the host gets a gap of *, and the read has not come as far as its place"},
	{"gives a claim up after three tries", "the program ends in a hurry/claim b 2, answer_unreadable", "at the end: the session holds role *, and its host was last told *"},
	{"asks only for the roles that it holds", "the host gives a role up/claim b 3, request_late", "at the end: the session still holds role *, which it should not"},
	{"says nothing of a loss", "the holder changes/as it stands", "at the end: the host still takes role * for held"},
	{"gives the host a newer message", "start with waiting mail/as it stands", "no loss: * is newer than the library knows, and it is gone"},
	{"leaves a broken message in the mailbox", "start with waiting mail/as it stands", "at the end: the host has not heard that * waits for a newer release"},
	{"never tells of a newer message", "start with waiting mail/as it stands", "at the end: the host has not heard that * waits for a newer release"},
	{"always reads after its last message", "another process of the session/catchup a 3, page_misses_one", "at the end: *) is still in the mailbox; the host's record of it is *"},
	{"gives up a receipt without an answer", "another process of the session/receipt a 3, request_lost", "at the end: *) is still in the mailbox; the host's record of it is *"},
	{"only reads the holder after new rights", "the rights change twice/claim a 2, request_twice", "at the end: *) is still in the mailbox; the host's record of it is *"},
	{"takes an empty page for the end", "the rights shrink/catchup a 3, answer_unavailable", "at the end: *) is still in the mailbox; the host's record of it is *"},
	{"takes the push of another role or epoch", "a new session/as it stands", "at the end: *) is still in the mailbox; the host's record of it is *"},
	{"forgets a gap that was put off", "a gap alone/heartbeat 2, connection_breaks", "at the end: the host has not saved the last gap of role *"},
	{"keeps the first gap alone", "gaps/host a 4, host_not_given", "at the end: the host has not saved the last gap of role *"},
	{"looks at a gap only beside messages", "a gap alone/host a, never answered", "at the end: the host has not saved the last gap of role *"},
	{"gives a wrong count back", "the rights shrink/as it stands", "the number: the library gives * back for *, and it has taken in *"},
}
