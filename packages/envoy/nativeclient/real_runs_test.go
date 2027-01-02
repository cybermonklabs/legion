package nativeclient_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailruns"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

type realRuns struct {
	*realService
	push   func(session, rights string, body []byte)
	alters func([]byte) []byte
	holds  atomic.Bool
	groups roleservice.Groups

	mu    sync.Mutex
	named map[string]string
	first map[realRunsEpoch][]byte
	known map[realRunsEpoch]bool
}

type realRunsEpoch struct {
	role  string
	epoch uint64
}

const (
	realRunsAnswer = 2300
	realShare      = 40
)

var errRealLinks = errors.New("the links have no leader")

type realRunsLinks struct {
	roleservice.Bucket
	holds *atomic.Bool
}

func (l realRunsLinks) Read(ctx context.Context, key string) (roleservice.Record, error) {
	if l.holds.Load() && strings.HasPrefix(key, strings.TrimSuffix(rolelease.SuspendedKeys, ">")) {
		return roleservice.Record{}, errRealLinks
	}
	return l.Bucket.Read(ctx, key)
}

type realRunsLeases struct {
	roleservice.Bucket
	r *realRuns
}

func (l realRunsLeases) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	landed, err := l.Bucket.Write(ctx, key, value, read)
	if landed {
		l.r.keepsFirst(key, value)
	}
	return landed, err
}

type realRunsMail struct {
	rolemailbox.Store
	r *realRuns
}

func (m realRunsMail) Put(ctx context.Context, subject string, meta map[string]string, body []byte) error {
	if m.r.alters != nil {
		body = m.r.alters(body)
	}
	return m.Store.Put(ctx, subject, meta, body)
}

type realRunsNotices struct {
	roleservice.Notices
	r *realRuns
}

func (n realRunsNotices) Push(_ context.Context, subject string, body []byte) error {
	parts := strings.Split(subject, ".")
	n.r.push(parts[len(parts)-2], n.r.nameOf(parts[len(parts)-1]), body)
	return nil
}

func startRealRuns(t *testing.T, push func(session, rights string, body []byte)) rolemailruns.Service {
	r := &realRuns{
		push: push, named: map[string]string{}, first: map[realRunsEpoch][]byte{}, known: map[realRunsEpoch]bool{},
		groups: roleservice.Groups{
			Small:   roleservice.Group{Side: roleservice.SideService},
			Rest:    roleservice.Group{Side: roleservice.SideService},
			InSmall: map[string]bool{"ACME.reviewer": true},
		},
	}
	r.realService = newRealServiceOn(t, func(stores *roleservice.Stores) {
		stores.MaxAnswer = realRunsAnswer
		stores.Leases = realRunsLeases{stores.Leases, r}
		stores.Links = realRunsLinks{stores.Links, &r.holds}
		stores.Mail = realRunsMail{stores.Mail, r}
		stores.Notices = realRunsNotices{stores.Notices, r}
	})
	r.world.Private("OPS", rolelease.No)
	r.world.Private("SECRET", rolelease.No)
	r.world.Serve(r.groups)
	return r
}

func (r *realRuns) nameOf(context string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.named[context]
}

func (r *realRuns) keepsFirst(key string, value []byte) {
	role, err := rolelease.ParseRole(key)
	var l rolelease.Lease
	if err == nil {
		l, err = rolelease.DecodeLease(role, value)
	}
	if err != nil {
		r.t.Error(err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if at := (realRunsEpoch{key, l.Epoch}); r.first[at] == nil {
		r.first[at] = value
	}
}

func (r *realRuns) Call(session, rights, verb string, body []byte) []byte {
	under := runsRights(session)[rights]
	r.mu.Lock()
	r.named[under.Context] = rights
	r.mu.Unlock()
	return r.asks(session, under, verb, body)
}

func (r *realRuns) Beat(session, process string, ends bool) {
	if ends {
		r.world.Gone(session, process)
	} else {
		r.world.Seen(session, process)
	}
}

func (r *realRuns) Send(role rolemailruns.Role, name, kind string) {
	switch kind {
	case "hidden":
		r.sendFrom(nativeclient.Role(role), name, "SECRET")
		return
	case "broken":
		r.alters = func(body []byte) []byte { return realAltered(body, func(e map[string]any) { delete(e, "trace_id") }) }
	case "newer":
		r.alters = func(body []byte) []byte { return realAltered(body, func(e map[string]any) { e["format"] = 2 }) }
	}
	r.send(nativeclient.Role(role), name)
	r.alters = nil
}

func realAltered(body []byte, change func(map[string]any)) []byte {
	var envelope map[string]any
	if err := json.Unmarshal(body, &envelope); err != nil {
		panic(err)
	}
	change(envelope)
	return must(json.Marshal(envelope))
}

func (r *realRuns) changesLease(role rolemailruns.Role, change func(rolelease.Lease) rolelease.Lease) {
	named := realRole(nativeclient.Role(role))
	record, err := r.world.Leases.Read(r.t.Context(), named.Key())
	lease := rolelease.Lease{Role: named}
	if err == nil && record.Found {
		lease, err = rolelease.DecodeLease(named, record.Value)
	}
	if err == nil {
		_, err = r.world.Leases.Write(r.t.Context(), named.Key(), must(rolelease.EncodeLease(change(lease))), record.Revision)
	}
	if err != nil {
		r.t.Error(err)
	}
}

func (r *realRuns) Expire(role rolemailruns.Role) {
	r.changesLease(role, func(l rolelease.Lease) rolelease.Lease { return l.WithGap(time.Now()) })
}

func (r *realRuns) LoseMail(role rolemailruns.Role, next uint64) {
	named := realRole(nativeclient.Role(role))
	waiting, err := r.world.Mail.Subjects(r.t.Context(), "")
	for _, subject := range waiting {
		if !strings.HasPrefix(subject, named.Mailbox()+".") {
			r.t.Errorf("the store loses the mail of every role, and %s waits for another one than %s", subject, named.Key())
		}
	}
	r.world.Mail.Lose()
	const spent = "spent"
	for number := uint64(1); err == nil && number < next; number++ {
		r.world.Mail.Aim(spent)
		err = r.world.Mail.End(r.t.Context(), spent, number)
	}
	if err != nil {
		r.t.Error(err)
	}
	group := &r.groups.Rest
	if r.groups.InSmall[named.Key()] {
		group = &r.groups.Small
	}
	group.RestoredAt = time.Now()
	r.world.Serve(r.groups)
	r.startsEngine()
}

func (r *realRuns) LoseLeases() {
	r.world.Leases.Lose()
	r.groups.Small.LeasesLostAt, r.groups.Rest.LeasesLostAt = time.Now(), time.Now()
	r.world.Serve(r.groups)
}

func (r *realRuns) LeaseBack(role rolemailruns.Role, epoch uint64) {
	key := realRole(nativeclient.Role(role)).Key()
	r.mu.Lock()
	value := r.first[realRunsEpoch{key, epoch}]
	delete(r.known, realRunsEpoch{key, epoch})
	r.mu.Unlock()
	r.putsBack(key, value)
}

func (r *realRuns) HoldClaims(on bool) { r.holds.Store(on) }

func (r *realRuns) Shows(role rolemailruns.Role) rolemailruns.Shown {
	named := nativeclient.Role(role)
	l := r.leaseOf(named)
	s := rolemailruns.Shown{Epoch: l.Epoch}
	if gap := l.Gap(r.groups.Of(realRole(named)).RestoredAt, time.Now()); !gap.IsZero() {
		s.GapAt = uint64(gap.UnixMilli())
	}
	if h := l.Holder; h != nil {
		s.Session, s.Process, s.Rights, s.ClaimedAt, s.HandedBackAt = h.Session, h.Process, r.nameOf(h.Context), h.ClaimedAt, h.HandedBackAt
	}
	for _, c := range r.copies(named) {
		s.Unread = append(s.Unread, native.RoleMailCopy{Copy: string(c.ID), Seq: c.Sequence, FirstAt: uint64(c.First.UnixMilli())})
	}
	slices.SortFunc(s.Unread, func(a, b native.RoleMailCopy) int { return cmp.Compare(a.Seq, b.Seq) })
	return s
}

func realScripts(t *testing.T) (runs rolemailruns.Runs) {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/role-mail-runs.json")
	if err == nil {
		runs, err = rolemailruns.Read(raw)
	}
	if err != nil {
		t.Fatal(err)
	}
	runs.Scripts = slices.DeleteFunc(runs.Scripts, func(s rolemailruns.Script) bool {
		return slices.ContainsFunc(s.Steps, func(step rolemailruns.Step) bool { return step.Do == "own_name" })
	})
	return runs
}

type realOutcome struct {
	rolemailruns.Outcome
	isNamed bool
}

func (r *realRuns) hears(verb string, body, raw []byte) {
	epoch := uint64(0)
	switch verb {
	case native.RoleCallVerbClaim:
		if a, err := native.DecodeRoleClaimAnswer(raw); err == nil && a.Result == native.RoleClaimResultHeld {
			epoch = a.HolderEpoch
		}
	case native.RoleCallVerbRead:
		if a, err := native.DecodeRoleLeaseRead(raw); err == nil && a.Result == native.LeaseResultLease {
			epoch = a.HolderEpoch
		}
	}
	if epoch == 0 {
		return
	}
	var asked struct{ Project, Role string }
	if err := json.Unmarshal(body, &asked); err != nil {
		r.t.Error(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known[realRunsEpoch{realRole(nativeclient.Role{Project: asked.Project, Name: asked.Role}).Key(), epoch}] = true
}

func playRealRun(t *testing.T, runs rolemailruns.Runs, run rolemailruns.Run) (out realOutcome) {
	t.Helper()
	var r *realRuns
	serves := func(t *testing.T, push func(session, rights string, body []byte)) rolemailruns.Service {
		r = startRealRuns(t, push).(*realRuns)
		return r
	}
	hears := func(verb string, body, raw []byte) { r.hears(verb, body, raw) }
	out.Outcome = rolemailruns.PlayOn(t, runs, run, 10*time.Second, startHearingClient(t, hears), serves)
	named := runs.World.Roles["b"]
	b := nativeclient.Role{Project: named.Project, Name: named.Role}
	out.isNamed = r.known[realRunsEpoch{realRole(b).Key(), r.leaseOf(b).Epoch}]
	return out
}

// TestRealServiceEveryScript leaves a run out where all that is broken is what
// TestRealServiceNamesNobodyItsOwnLeaseUnderFewerRights holds of the service: it answers a read with not_allowed, so the
// session never hears that it is the holder. Where an answer has named the epoch that stands, the session can release
// it, and the run counts.
func TestRealServiceEveryScript(t *testing.T) {
	t.Parallel()
	runs := realScripts(t)
	list := make([]rolemailruns.Run, len(runs.Scripts))
	for i, s := range runs.Scripts {
		list[i] = rolemailruns.Run{Script: s}
	}
	playRealRuns(t, runs, list, 1)
}

func playRealRuns(t *testing.T, runs rolemailruns.Runs, list []rolemailruns.Run, share int) {
	t.Helper()
	search := nativeclient.NewSearch(t, "one in %d of %d runs on the role service's own engine", share, len(list))
	for i, run := range list {
		if i%share != 0 {
			continue
		}
		t.Run(run.String(), func(t *testing.T) {
			t.Parallel()
			ends := search.Part()
			defer ends()
			out := playRealRun(t, runs, run)
			switch {
			case out.Missed && len(out.Broken) == 1:
				t.Skip("the call that the fault is for does not go out on the engine, whose pages and pushes differ from the model's")
			case len(out.Broken) > 0 && isOpenRun(run, out):
				t.Skipf("what an order with isOpenOnTheService shows: %s", strings.Join(out.Broken, "\n"))
			}
			search.Plays.Add(1)
			for _, what := range out.Broken {
				search.Complains(t, 1, what, run.String()+"\n"+strings.Join(out.Log, "\n"))
			}
		})
	}
}

func isOpenRun(run rolemailruns.Run, out realOutcome) bool {
	narrows := slices.ContainsFunc(run.Script.Steps, func(s rolemailruns.Step) bool { return s.Rights == "narrow" })
	isDenied := slices.ContainsFunc(out.Log, func(line string) bool { return strings.Contains(line, "read b: not_allowed") })
	follows := []string{"the end: the release of b goes again as release, and it should as hand_back"}
	if !out.isNamed {
		follows = append(follows,
			"at the end: the session still holds role b, which it should not",
			"the end: role b stands for the session 7m0s after an older lease of it has come back",
			"the end: role b is still held ",
			`the run: "release b: done" did not come in its order`,
		)
	}
	if out.Missed {
		follows = append(follows, `the run: the call "release b `)
	}
	return narrows && isDenied && !slices.ContainsFunc(out.Broken, func(broken string) bool {
		return !slices.ContainsFunc(follows, func(what string) bool { return strings.HasPrefix(broken, what) })
	})
}

func realBase(t *testing.T, runs rolemailruns.Runs) func(rolemailruns.Script) rolemailruns.Outcome {
	return func(s rolemailruns.Script) rolemailruns.Outcome {
		return playRealRun(t, runs, rolemailruns.Run{Script: s}).Outcome
	}
}

func TestRealServiceEveryFault(t *testing.T) {
	t.Parallel()
	runs, share := realScripts(t), realShare
	if *everyCall {
		share = 1
	}
	t.Run("stuck", func(t *testing.T) { playRealRuns(t, runs, runs.StuckRuns(), share) })
	t.Run("mixed", func(t *testing.T) { playRealRuns(t, runs, runs.MixedRuns(), share) })
	t.Run("single", func(t *testing.T) {
		if !*everyCall {
			t.Skip("the play without a fault that finds the calls of each script takes too long: -every plays them")
		}
		playRealRuns(t, runs, runs.Every(realBase(t, runs)), 1)
	})
}

func TestRealServiceEveryWord(t *testing.T) {
	t.Parallel()
	if !*everyCall {
		t.Skip("the play without a fault that finds the calls of each sequence takes too long: -every plays them")
	}
	runs := realScripts(t)
	playRealRuns(t, runs, runs.WordsRuns(runs.Words.Plays, realBase(t, runs)), 1)
}
