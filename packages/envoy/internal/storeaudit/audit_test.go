package storeaudit_test

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Run(func() int { return testwait.Run(m) }) }))
}

func servingExits(starts []startReport) []string {
	var problems []string
	for i, start := range starts {
		if start.ReadinessRead && start.ServedAfter != "" && start.Exited {
			problems = append(problems, fmt.Sprintf("start %d served after %s and exited with code %d before the target stopped it", i+1, start.ServedAfter, start.ExitCode))
		}
	}
	return problems
}

// register is the register the audit holds the processes to.
func register(t *testing.T) storesites.List {
	t.Helper()
	list, err := storesites.Load()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// builds are the two passes of each run: the untagged build the audit judges, then the storeaudit
// build, which records each request's site.
var builds = []build{untagged, storeaudit}

// releaseOnly and lessAbsentOnly are the grants of a test that runs one of a run's two grants
// (grants): a run that takes no reduced-grant run, or a run's second grant in a test of its own.
var (
	releaseOnly    = []string{grantRelease}
	lessAbsentOnly = []string{grantLessAbsent}
)

// eachRun runs one process's run in each build under each of grants as a subtest <grant>/<build>,
// each on an account of its own on a cluster of the test's own, and fails t when a filter left it
// no run: a filter that selects none tests nothing.
func eachRun(t *testing.T, name string, grants []string, run func(t *testing.T, c *cluster, list storesites.List, p storesites.Process, b build, grant string)) {
	t.Helper()
	list := register(t)
	p := processNamed(t, list, name)
	c := startCluster(t, len(grants)*len(builds))
	runs := 0
	for _, grant := range grants {
		t.Run(grant, func(t *testing.T) {
			for _, b := range builds {
				t.Run(string(b), func(t *testing.T) {
					runs++
					run(t, c, list, p, b, grant)
				})
			}
		})
	}
	if runs == 0 {
		t.Error("no subtest of this test made a run: a filter that selects none tests nothing")
	}
}

// withGrant gives r, a run on acc, its grant, and answers it with fill and the line of what the
// grant takes out: the release's grant, or under grantLessAbsent the release's less every subject on
// a store acc lacks now, but the stores p needs under r's settings (lessAbsentGrants). Where that
// takes out no subject, as on a hub that lacks only stores p needs, the run under the release's
// grant is the reduced-grant run too: its grant says so, and the run under grantLessAbsent skips t.
func (c *cluster) withGrant(t *testing.T, list storesites.List, acc *runAccount, r run, grant string, fill []string) (run, []string) {
	t.Helper()
	release, err := storesites.R()
	if err != nil {
		t.Fatal(err)
	}
	dir, reduced, less := lessAbsentGrants(t, list, release, r.process, r.settings, slices.Collect(maps.Keys(c.streamsOf(t, acc))))
	switch {
	case !less && grant == grantLessAbsent:
		t.Skipf("%s on the %s hub lacks only stores it needs, so its run under the release's grant is its run under the grant less the absent stores' subjects", r.process.Name, r.hub)
	case !less:
		r.grant = grantRelease + ", which is also the grant less the absent stores' subjects: the hub lacks only stores the process needs"
	case grant == grantLessAbsent:
		r.grant, r.grants = grantLessAbsent, dir
		fill = append(fill, reduced)
	}
	return r, fill
}

// judgeRun fails t on what fails every run. On both passes it fails a start whose readiness the run
// read and that exited before the target stopped it, and each request a server observation shows
// that the rig cannot classify or tie to a connection. The storeaudit pass records sites, so on it
// judgeRun judges only those: a store request a server showed that no confirmed record of the same
// connection answers for, a record from a path the register lists no site of, and, for a process
// with no serving point, a site reached that the register does not mark reached at start by it,
// since each of such a process's sites counts as reached at start (judgeNoWrites judges the pass's
// writes). On the untagged pass it judges the rest: a connection the account read refuses, a
// readiness read after a serving point that did not pass as production's probe passes it, and a
// store requested that the register names for no site the process reaches under the run's settings.
func judgeRun(t *testing.T, res *result) {
	t.Helper()
	list := register(t)
	run := storesites.Settings(res.Settings)
	for _, problem := range servingExits(res.Starts) {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	for _, problem := range res.ObservationProblems {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	if res.Build == storeaudit {
		for _, request := range res.Unrecorded {
			t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, request)
		}
		for _, path := range res.Unlisted {
			t.Errorf("%s %s on %s sent a request from a path the register lists no site of: %s", res.Process, res.Build, res.Account, path)
		}
		if processNamed(t, list, res.Process).ServingPoint != "" {
			return
		}
		for _, site := range list.Sites {
			if res.reached[site.SiteKey] && !slices.ContainsFunc(reachesOf(site, res.Process, run), func(r storesites.Reach) bool {
				return r.When == storesites.WhenStart || r.Use == storesites.UseRead || r.Use == storesites.UseNone
			}) {
				t.Errorf("%s %s on %s reached %s, which the register does not mark reached at start by %s, a process with no serving point", res.Process, res.Build, res.Account, site.SiteKey, res.Process)
			}
		}
		return
	}
	for _, problem := range res.AccountProblems {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	for _, failure := range res.Readiness {
		t.Errorf("%s %s on the %s hub %s failed a readiness read: %s", res.Process, res.Build, res.Hub, res.Account, failure)
	}
	for request := range res.requested {
		if !slices.ContainsFunc(list.Sites, func(site storesites.Site) bool {
			return site.Store == request.store && len(reachesOf(site, res.Process, run)) > 0
		}) {
			t.Errorf("%s %s on the %s hub %s requested %s, a store the register names for no site %s reaches under the run's settings", res.Process, res.Build, res.Hub, res.Account, request, res.Process)
		}
	}
}

// judgeNoWrites fails t on each write from each of the three sources.
func judgeNoWrites(t *testing.T, res *result) {
	t.Helper()
	for _, source := range slices.Sorted(maps.Keys(res.Writes)) {
		for _, write := range res.Writes[source] {
			t.Errorf("%s %s on the %s hub %s wrote a store, seen by the %s: %s", res.Process, res.Build, res.Hub, res.Account, source, write)
		}
	}
}

// opensOf are p's sites of use open of a store it needs under run that can send a read: a site
// whose every verb writes is reached only by a write, which a run with the variable must not send.
func opensOf(list storesites.List, p string, run storesites.Settings) []storesites.SiteKey {
	needed := neededStores(list, p, run)
	var keys []storesites.SiteKey
	for _, site := range list.Sites {
		if !slices.Contains(needed, site.Store) || !slices.ContainsFunc(site.Verbs, func(v storesites.Verb) bool { return !v.Write() }) {
			continue
		}
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool {
			return r.Process == p && r.Use == storesites.UseOpen && r.Settings.Satisfied(run)
		}) {
			keys = append(keys, site.SiteKey)
		}
	}
	return keys
}

// The repository's shards split a target by top-level test, so each test of the audit is one
// process's, and a process's own-hub runs and its runs of a store missing alone are split over parts
// (ownHubParts, missingAloneParts). rules_go's test main gives shard k of the target's 42 the tests
// whose place in the binary's list, file by file in name order and each file in source order, is k
// modulo 42: this file's 23 tests, then launch_added_test.go's 7, ownhub_test.go's 13,
// stores_missing_test.go's 7 and verdicts_test.go's 1, 51 in all. So the first eight below, each a
// short test, share their shards with the eight tests before verdicts_test.go's, the ninth shares
// its shard with verdicts_test.go's, which starts no hub, and every other test has a shard of its own.
// Each shard's measured time stays under 450 s; a test added, moved or removed moves every later
// test to another shard, and verdicts_test.go comes last in name order so that its test moves none.

// TestNoProcessMaySubscribeOnTheTargetsInboxes holds targetInbox to the release, without a hub: the
// grant it renders for each process the variable switches allows no subscription that a reply
// under targetInbox matches, so no process gets an answer there, and the request subscriber, which
// leaves out each request whose reply has it, leaves out no request of a process.
func TestNoProcessMaySubscribeOnTheTargetsInboxes(t *testing.T) {
	list := register(t)
	for _, name := range switched {
		p := processNamed(t, list, name)
		grant := releaseGrant(t, identityOf(p, p.Settings))
		if len(grant.Subscribe) == 0 {
			t.Errorf("%s's grant allows every subscription", name)
		}
		for _, subject := range grant.Subscribe {
			if server.SubjectsCollide(subject, targetInbox+".>") {
				t.Errorf("%s's grant allows the subscription %s, which a reply under %s matches", name, subject, targetInbox)
			}
		}
	}
}

func TestNoSwitchedProcessWritesOnTheFirstHubInTheReachBackJob(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.ReachBack, grants)
}

func TestEachSwitchedProcessNamesAStoreOnTheEmptyHubInTheReachBackJob(t *testing.T) {
	eachSwitchedProcessNamesAStoreOnTheEmptyHub(t, storesites.ReachBack)
}

func TestTheMakersMakeEveryNeededStoreInTheReachBackJob(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.ReachBack, grants)
}

func TestTheControlsSeeEachGatedWriteInTheReachBackJob(t *testing.T) {
	theControlsSeeEachGatedWrite(t, storesites.ReachBack, grants)
}

func TestEachSwitchedProcessNamesAStoreOnTheEmptyHubInDispatch(t *testing.T) {
	eachSwitchedProcessNamesAStoreOnTheEmptyHub(t, storesites.Dispatch)
}

func TestEachSwitchedProcessNamesAStoreOnTheEmptyHubInTheWebhookListener(t *testing.T) {
	eachSwitchedProcessNamesAStoreOnTheEmptyHub(t, storesites.WebhookListener)
}

func TestEachSwitchedProcessNamesAStoreOnTheEmptyHubInTheListenerBesideDispatch(t *testing.T) {
	eachSwitchedProcessNamesAStoreOnTheEmptyHub(t, storesites.DispatchListener)
}

func TestTheControlsSeeEachGatedWriteInTheWebhookListener(t *testing.T) {
	theControlsSeeEachGatedWrite(t, storesites.WebhookListener, releaseOnly)
}

func TestTheControlsSeeEachGatedWriteInTheListenerBesideDispatch(t *testing.T) {
	theControlsSeeEachGatedWrite(t, storesites.DispatchListener, releaseOnly)
}

func TestNoSwitchedProcessWritesOnTheFirstHubInTheWebhookListener(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.WebhookListener, releaseOnly)
}

func TestNoSwitchedProcessWritesOnTheFirstHubInTheListenerBesideDispatch(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.DispatchListener, releaseOnly)
}

func TestNoSwitchedProcessWritesOnTheFirstHubInDispatch(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.Dispatch, releaseOnly)
}

func TestTheMakersMakeEveryNeededStoreInTheWebhookListener(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.WebhookListener, releaseOnly)
}

func TestTheMakersMakeEveryNeededStoreInTheListenerBesideDispatch(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.DispatchListener, releaseOnly)
}

func TestTheMakersMakeEveryNeededStoreInDispatch(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.Dispatch, releaseOnly)
}

func TestTheControlsSeeEachGatedWriteInDispatch(t *testing.T) {
	theControlsSeeEachGatedWrite(t, storesites.Dispatch, releaseOnly)
}

// A serving process's run on the first hub or the applied hub under the reduced grant takes as long
// as its run under the release's grant, so it is a test of its own.

func TestNoSwitchedProcessWritesOnTheFirstHubUnderTheReducedGrantInTheWebhookListener(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.WebhookListener, lessAbsentOnly)
}

func TestNoSwitchedProcessWritesOnTheFirstHubUnderTheReducedGrantInTheListenerBesideDispatch(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.DispatchListener, lessAbsentOnly)
}

func TestNoSwitchedProcessWritesOnTheFirstHubUnderTheReducedGrantInDispatch(t *testing.T) {
	noSwitchedProcessWritesOnTheFirstHub(t, storesites.Dispatch, lessAbsentOnly)
}

func TestTheMakersMakeEveryNeededStoreUnderTheReducedGrantInTheWebhookListener(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.WebhookListener, lessAbsentOnly)
}

func TestTheMakersMakeEveryNeededStoreUnderTheReducedGrantInTheListenerBesideDispatch(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.DispatchListener, lessAbsentOnly)
}

func TestTheMakersMakeEveryNeededStoreUnderTheReducedGrantInDispatch(t *testing.T) {
	theMakersMakeEveryNeededStore(t, storesites.Dispatch, lessAbsentOnly)
}

// noSwitchedProcessWritesOnTheFirstHub: on a hub whose stores the owning code made with the
// variable unset, with the settings an owning process writes back changed by the hub's admin, the
// process with the variable writes no store, from any of the three sources, and reaches each open
// site of a store it needs under production's settings, under each of grants.
func noSwitchedProcessWritesOnTheFirstHub(t *testing.T, name string, grants []string) {
	eachRun(t, name, grants, func(t *testing.T, c *cluster, list storesites.List, p storesites.Process, b build, grant string) {
		acc := c.account(t)
		r, fill := c.withGrant(t, list, acc, productionRun(p, firstHub, b, true), grant, c.fillFirst(t, list, acc))
		res := c.execute(t, list, acc, r, fill)
		judgeRun(t, res)
		judgeNoWrites(t, res)
		if b == storeaudit {
			for _, site := range opensOf(list, name, r.settings) {
				if !res.reached[site] {
					t.Errorf("%s on the first hub reached no open site %s; the records on %s:\n%s", name, site, site.Store, recordsOn(res.records, site.Store))
				}
			}
		}
		c.clearAccount(t, acc)
	})
}

// eachSwitchedProcessNamesAStoreOnTheEmptyHub: on a hub that holds no store, the process with the
// variable writes no store, and in the untagged pass it stops or waits and a line of its output
// names a store it needs with the message of that store's maker's repair (missingMessages), under
// each grant.
func eachSwitchedProcessNamesAStoreOnTheEmptyHub(t *testing.T, name string) {
	eachRun(t, name, grants, func(t *testing.T, c *cluster, list storesites.List, p storesites.Process, b build, grant string) {
		acc := c.account(t)
		r, fill := c.withGrant(t, list, acc, productionRun(p, emptyHub, b, true), grant, nil)
		r.serving = r.window(t)
		res := c.execute(t, list, acc, r, fill)
		judgeRun(t, res)
		judgeNoWrites(t, res)
		c.clearAccount(t, acc)
		if b != untagged {
			return
		}
		for i, start := range res.Starts {
			if start.ServedAfter != "" {
				t.Errorf("%s %s on the empty hub served its point at start %d, %s after it: it neither stopped nor waited", name, b, i+1, start.ServedAfter)
			}
		}
		messages := missingMessages(t, list, name, r.settings)
		if !slices.ContainsFunc(res.Waited, func(line string) bool { return namesMissing(line, messages) }) {
			t.Errorf("%s %s on the empty hub named no store it needs with the message of its maker's repair %q; its lines that name a store:\n%s",
				name, b, messages, strings.Join(res.Waited, "\n"))
		}
	})
}

// theMakersMakeEveryNeededStore: on an account `envoy-infra buckets create`, the table's Apply and
// the session listener filled with the variable unset, the process with the variable writes no
// store, and in the untagged pass it opens each store it needs and waits for none, under each of
// grants: no line of its output names a store it needs as missing or waited for, but, in the first
// start, a store one of its events deleted and made again (the ci-state-recreated event's).
func theMakersMakeEveryNeededStore(t *testing.T, name string, grants []string) {
	eachRun(t, name, grants, func(t *testing.T, c *cluster, list storesites.List, p storesites.Process, b build, grant string) {
		acc := c.account(t)
		r, fill := c.withGrant(t, list, acc, productionRun(p, appliedHub, b, true), grant, c.fillApplied(t, list, acc))
		res := c.execute(t, list, acc, r, fill)
		judgeRun(t, res)
		judgeNoWrites(t, res)
		c.clearAccount(t, acc)
		if b != untagged {
			return
		}
		for i, start := range res.Starts {
			if p.ServingPoint != "" && start.ServedAfter == "" {
				t.Errorf("%s %s on the applied hub reached no serving point at start %d: it waits for a store", name, b, i+1)
			}
		}
		needed := neededStores(list, name, r.settings)
		for _, store := range needed {
			if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
				t.Errorf("%s %s on the applied hub never requested %s, a store it needs", name, b, store)
			}
		}
		for i, lines := range res.waitedEach {
			stores := needed
			if i == 0 {
				stores = slices.DeleteFunc(slices.Clone(needed), func(store string) bool { return slices.Contains(res.remade, store) })
			}
			for _, line := range waitedLines(lines, stores) {
				t.Errorf("%s %s on the applied hub named a store it needs as missing or waited for at start %d: %s", name, b, i+1, line)
			}
		}
	})
}

// missingMessages are the messages p with the variable gives each store it needs under run that is
// missing, by store, in the words of the spec's Design, "The messages", chosen by the store's maker
// in the register: for a copied bucket, the command that makes it, which main's messages name; for
// a store of a row or of the session listener's start, the message that names that maker's repair,
// and the variable's removal too where p makes the store with the variable unset, followed by the
// server's answer. A store an operator step makes keeps the message of its own code, which names no
// repair, so it has none.
func missingMessages(t *testing.T, list storesites.List, p string, run storesites.Settings) map[string]missingMessage {
	t.Helper()
	unset := run.With(storesites.Settings{operatorMade: ""})
	messages := map[string]missingMessage{}
	for _, store := range neededStores(list, p, run) {
		maker, _ := makerOf(list, store)
		switch maker.Kind {
		case storesites.MakerBucketsCreate:
			messages[store] = missingMessage{text: bucketsCreate}
		case storesites.MakerRow:
			messages[store] = missingMessage{text: store + notMadeByTheVariable + topologyJobRepair, answered: true}
		case storesites.MakerSessionListener:
			text := store + notMadeByTheVariable + sessionListenerRepair
			if createsStore(list, p, unset, store) {
				text += variableRemoval
			}
			messages[store] = missingMessage{text: text, answered: true}
		}
	}
	return messages
}

// The words of the spec's Design, "The messages": a missing store's message is its name, then
// notMadeByTheVariable, then its maker's repair, a copied bucket's naming bucketsCreate.
const (
	notMadeByTheVariable  = " is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: "
	topologyJobRepair     = "the topology Job makes it from its table, and a change to the Job's pod template runs the Job again"
	sessionListenerRepair = "restart the hub's session listener (envoy-nats-listener), whose start makes it"
	variableRemoval       = ", or remove ENVOY_STREAMS_OPERATOR_MADE from this process"
	bucketsCreate         = "envoy-infra buckets create"
)

// missingMessage is the message a process gives a missing store, and whether the server's answer
// follows it as " (<answer>)".
type missingMessage struct {
	text     string
	answered bool
}

func (m missingMessage) String() string {
	if m.answered {
		return m.text + " (<the server's answer>)"
	}
	return m.text
}

// waitedFor is whether out holds a line that names store as missing or waited for: with its
// maker's message where messages holds one (namesMissing), and otherwise with a word of waitWords.
func waitedFor(out, store string, messages map[string]missingMessage) bool {
	lines := namingLines(out, namesOf(store))
	if message, ok := messages[store]; ok {
		return slices.ContainsFunc(lines, func(line string) bool { return namesMissing(line, map[string]missingMessage{store: message}) })
	}
	return len(waitedLines(lines, []string{store})) > 0
}

// namesMissing is whether line names one of the stores of messages and holds that store's message
// whole, not as the head of the longer message that names the variable's removal too, and, where
// the message has one, the server's answer after it.
func namesMissing(line string, messages map[string]missingMessage) bool {
	for store, message := range messages {
		if len(namingLines(line, namesOf(store))) == 0 {
			continue
		}
		if !message.answered {
			if strings.Contains(line, message.text) && !strings.Contains(line, message.text+", or remove") {
				return true
			}
			continue
		}
		_, after, found := strings.Cut(line, message.text+" (")
		answer, _, closed := strings.Cut(after, ")")
		if found && closed && answer != "" {
			return true
		}
	}
	return false
}

// waitWords are the words with which a process's output names a store as missing or waited for.
var waitWords = regexp.MustCompile(`(?i)\b(missing|waits?|waiting|waited|does not exist)\b`)

// waitedLines are the lines of named, lines that name a store, that name one of stores as missing or
// waited for.
func waitedLines(named, stores []string) []string {
	var names []string
	for _, store := range stores {
		names = append(names, namesOf(store)...)
	}
	var lines []string
	for _, line := range named {
		if waitWords.MatchString(line) && len(namingLines(line, names)) > 0 {
			lines = append(lines, line)
		}
	}
	return lines
}

// writesOf is whether a site the register lists, reached by p under run, can create or update a
// store.
func writesOf(list storesites.List, p string, run storesites.Settings) bool {
	for _, site := range list.Sites {
		if !slices.Contains(site.Verbs, storesites.VerbCreate) && !slices.Contains(site.Verbs, storesites.VerbUpdate) {
			continue
		}
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == p && r.Settings.Satisfied(run) }) {
			return true
		}
	}
	return false
}

// theControlsSeeEachGatedWrite: the process alone with the variable unset, on an account holding
// each store it needs at which the register names no create site of it, sends at least one
// create or update, which the three sources see, under each of grants; a process whose register
// names no create or update site is skipped by name. A control run under the release's grant alone
// says so in its grant.
func theControlsSeeEachGatedWrite(t *testing.T, name string, grants []string) {
	list := register(t)
	if production := productionRun(processNamed(t, list, name), controlHub, untagged, false); !writesOf(list, name, production.settings) {
		t.Skipf("%s: the register names no create or update site of it under its production settings, so it has no control to see", name)
	}
	eachRun(t, name, grants, func(t *testing.T, c *cluster, list storesites.List, p storesites.Process, b build, grant string) {
		r := productionRun(p, controlHub, b, false)
		r.serving = r.window(t)
		acc := c.account(t)
		fill := c.fillControl(t, list, acc, name, r.settings)
		if slices.Equal(grants, releaseOnly) {
			r.grant = grantRelease + ", alone: a control with the variable unset takes no reduced-grant run"
		} else {
			r, fill = c.withGrant(t, list, acc, r, grant, fill)
		}
		res := c.execute(t, list, acc, r, fill)
		judgeRun(t, res)
		if res.writes() == 0 {
			t.Errorf("%s %s with the variable unset sent no create or update the three sources saw", name, b)
		}
		c.clearAccount(t, acc)
	})
}
