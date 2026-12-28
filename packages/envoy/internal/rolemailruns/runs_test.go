package rolemailruns_test

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
)

const sampleWaits = 20 * time.Second

func read(t *testing.T) rolemailruns.Runs {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-native/role-mail-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := rolemailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

func TestTheSampleClientHoldsInEveryRun(t *testing.T) {
	runs := read(t)
	for kind, list := range map[string][]rolemailruns.Run{
		"single": runs.Single(), "stuck": runs.StuckRuns(), "mixed": runs.MixedRuns(),
	} {
		t.Run(kind, func(t *testing.T) {
			for _, run := range list {
				t.Run(run.String(), func(t *testing.T) {
					t.Parallel()
					out := rolemailruns.Play(t, runs, run, sampleWaits, start(""))
					if len(out.Broken) > 0 {
						t.Errorf("%s\n%s", strings.Join(out.Broken, "\n"), strings.Join(out.Log, "\n"))
					}
				})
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
	for _, run := range slices.Concat(runs.Single(), runs.StuckRuns()) {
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
			if !slices.ContainsFunc(out.Broken, func(b string) bool { return strings.HasPrefix(b, c.statement+": ") }) {
				t.Errorf("%s does not find it by %q: %q", c.run, c.statement, out.Broken)
			}
		})
	}
}

var brokenClients = []struct{ how, run, statement string }{
	{"goes on after not_allowed", "the rights shrink/claim b 1, answer_late", "only what it may get"},
	{"goes on with a page from before new rights", "hidden mail in front/as it stands", "only a new read"},
	{"keeps the rights from the start", "hidden mail in front/claim a 3, answer_unavailable", "only what it may get"},
	{"takes an answer for older rights", "the rights shrink/catchup a 2, answer_late", "only what it may get"},
	{"only reads the holder after new rights", "the rights change twice/claim a 2, request_twice", "at the end"},
	{"does not look for a claim that came late", "the rights shrink/claim b 1, answer_late", "only what it may get"},
	{"takes a role that is not allowed for pending", "a crash, then fewer rights/as it stands", "only what it may get"},
	{"sends a receipt before the host's record", "start with waiting mail/as it stands", "no loss"},
	{"gives up a receipt without an answer", "another process of the session/receipt a 3, request_lost", "at the end"},
	{"claims at once at each claim_again", "the host gives a role up/claim b 1, answer_unreadable", "no spin"},
	{"sends the receipt of a lost role", "the holder changes/catchup a 2, page_misses_one", "epoch"},
	{"says lost on superseded alone", "another process of the session/receipt a 1, request_lost", "epoch"},
	{"gives a message again beside its open call", "hidden mail in front/as it stands", "order"},
	{"forgets its receipts at a reconnect", "gaps/receipt a 2, answer_unavailable", "at the end"},
	{"counts the not nows anew at a new hold", "hidden mail in front/claim a 3, connection_breaks", "the number"},
	{"sends a heartbeat after the last one", "the program ends/as it stands", "the end"},
	{"releases its roles at the program's end", "the program ends/receipt a 4, connection_breaks", "the end"},
	{"forgets a release that got no definite answer", "the host gives a role up/claim a 2, request_twice", "one at a time"},
	{"releases before the open calls end", "the host gives a role up/claim b 3, answer_lost", "the end"},
	{"releases a new epoch without its receipts", "the leases are lost/claim a 3, host_lets_go", "the end"},
	{"keeps the receipts of a role that it gives up at the old epoch", "the leases are lost/claim a 2, host_lets_go", "the end"},
	{"frees at a late hold what the host handed back", "the rights shrink/catchup a 3, host_hands_back", "the end"},
	{"forgets a gap that was put off", "a gap alone/heartbeat 2, connection_breaks", "at the end"},
	{"keeps the first gap alone", "gaps/host a 4, host_not_given", "at the end"},
	{"claims before the first heartbeat", "start with waiting mail/as it stands", "heartbeat first"},
	{"takes another process of its session for a stranger", "hidden mail in front/host a 4, crash_after_record", "epoch"},
	{"drops the role at no_lease", "the host gives a role up/claim a 2, answer_lost", "epoch"},
	{"repeats a claim by force without an epoch", "the holder changes/claim b 4, connection_breaks", "epoch"},
	{"claims while its release is open", "the host puts off/read a 1, answer_unavailable", "one at a time"},
	{"takes an answer for an older epoch", "the holder changes/catchup a 2, answer_late", "only a new read"},
	{"goes on with the old epoch", "the holder changes/catchup a 2, answer_late", "one at a time"},
	{"leaves out the session that it replaces", "a new session/as it stands", "epoch"},
	{"asks only for the roles that it holds", "the host gives a role up/claim b 3, request_late", "at the end"},
	{"claims again without a pause", "the leases are lost/as it stands", "no spin"},
	{"keeps a role that nobody wants", "the host gives a role up/claim a 2, request_twice", "at the end"},
	{"claims a role that the host gave up", "the host gives a role up/receipt b 1, answer_unreadable", "at the end"},
	{"sends a claim beside another call on the holder", "the host puts off/read a 1, answer_unavailable", "one at a time"},
	{"takes the push of another role or epoch", "a new session/as it stands", "at the end"},
	{"reads twice at one time", "hidden mail in front/claim a 3, connection_breaks", "one at a time"},
	{"asks before a named wait is over", "hidden mail in front/catchup a 14, answer_unavailable", "no spin"},
	{"goes on with a page from before a reconnect", "hidden mail in front/receipt a 4, answer_unreadable", "only a new read"},
	{"claims only after an answered heartbeat", "a crash, then fewer rights/heartbeat, never answered", "at the end"},
	{"says at once that an answer is missing", "start with waiting mail/refuse a 1, request_lost", "only what it has to hear"},
	{"gives a later message from memory beside a new read", "hidden mail in front/as it stands", "order"},
	{"stops after the first page", "start with waiting mail/as it stands", "the limits"},
	{"always reads after its last message", "another process of the session/catchup a 3, page_misses_one", "at the end"},
	{"takes an empty page for the end", "the rights shrink/catchup a 3, answer_unavailable", "at the end"},
	{"repeats an unreadable read at once", "start with waiting mail/catchup a 2, answer_unreadable", "no spin"},
	{"gives a message again beside its receipt", "another process of the session/receipt a 3, answer_unavailable", "order"},
	{"sends no receipt for a repeat", "another process of the session/host a 3, crash_after_record", "at the end"},
	{"tells of a gap at each page", "gaps/host b 2, host_fails", "order"},
	{"refuses a message of a newer format", "start with waiting mail/as it stands", "no loss"},
	{"leaves a broken message in the mailbox", "start with waiting mail/as it stands", "at the end"},
	{"starts a later message after a not now", "the leases are lost/claim a 3, request_late", "order"},
	{"sends a receipt for a refusal", "start with waiting mail/as it stands", "no loss"},
	{"gives one message at a time", "start with waiting mail/as it stands", "the limits"},
	{"waits for every open call after a not now", "the host puts off/as it stands", "the limits"},
	{"carries a number from after the start", "a crash, then fewer rights/as it stands", "the number"},
	{"gives seventeen messages at a time", "start with waiting mail/as it stands", "the limits"},
	{"waits for ever for a word on the holder", "another process of the session/read a 1, answer_unavailable", "epoch"},
	{"gives again from memory after a loss", "hidden mail in front/as it stands", "only a new read"},
	{"waits for the open calls until the whole end is over", "the program ends in a hurry/as it stands", "the end"},
	{"keeps its receipts after a loss", "another process of the session/receipt a 1, answer_unreadable", "epoch"},
	{"tells of a newer message at each read", "start with waiting mail/read a 1, answer_unavailable", "only what it has to hear"},
	{"reads on from its last place at a new hold", "hidden mail in front/catchup a 8, page_misses_one", "order"},
}
