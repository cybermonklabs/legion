//go:build natslive

// Repository authority: change and pass records applied at their sequences, and each GitHub
// source decided by the freshness rule, held for the first pass after it while the writer was down,
// under the set in force of the repository its own event names.

package protocol_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The project names of the table: P and Q the projects a set names, R a project of another scope.
const (
	projectP = "PROJP"
	projectQ = "PROJQ"
	projectR = "PROJR"
)

// authorityEvent is a record of a freshness row: a change record of a key's set, or a pass record.
type authorityEvent struct {
	at     int
	set    []string // a change record of acme/widget's set, when pass is false
	pass   bool
	read   []string
	failed []string
	// repo is the change record's repository, acme/widget when empty.
	repo string
	// lag is how many seconds before at the pass's covered position was stored, 0 for a pass whose
	// reads of Cipher took no time; earlier names a store, "control" or "notifications", whose
	// earlier identity the pass names, none when empty.
	lag     int
	earlier string
}

// shape is the pass record e describes: its covered time lag seconds before it is stored, and an
// earlier identity of the store earlier names.
func (e authorityEvent) shape(rec *listenerwire.CatchupPassRecord) {
	rec.CoveredAt = at(e.at - e.lag)
	switch e.earlier {
	case "control":
		rec.ControlStreamID = "control-earlier"
	case "notifications":
		rec.NotificationsStreamID = "src-earlier"
	}
}

// The state table "Authority freshness", one row each. Times are stored times in seconds; a
// context of scope P follows the repository's events, and a context of scope Q does too where a row
// names Q. Each row stores its records before the source, then the source, then the records after
// it: a source held for the first pass after it is resumed with the records its owner would read
// after it, and the later records are then stored in order behind it.
func TestAuthorityFreshnessDecidesEachCase(t *testing.T) {
	const githubTopic = "notifications.github.>"
	rows := []struct {
		name   string
		before []authorityEvent
		source int
		// subject is the source's subject, acme/widget's push when empty, and repository the
		// repository its event names, acme/widget when empty.
		subject    string
		repository string
		after      []authorityEvent
		// scopes are the following contexts' scopes, by name.
		scopes map[string][]string
		// wantHeld is whether the source is held for the first pass after it.
		wantHeld bool
		// wantCopied, wantMarked and wantWithheld name the contexts the source is copied to, the
		// contexts it owes a repository_withheld marker, and each context it is withheld from with
		// the reason.
		wantCopied   []string
		wantMarked   []string
		wantWithheld map[string]protocol.WithheldReason
	}{
		{
			name:       "a pass naming P read at t=0; a source at t=59: copied (fresh)",
			before:     []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}}},
			source:     59,
			scopes:     map[string][]string{"cP": {projectP}},
			wantCopied: []string{"cP"},
		},
		{
			// The writer runs on, every 30 s, and no later pass reads P: the plan's "none after".
			name: "a pass naming P read at t=0, none after it reading P; a source at t=61: withheld with repository_withheld (stale)",
			before: []authorityEvent{
				{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}},
				{at: 30, pass: true, failed: []string{projectP}}, {at: 60, pass: true, failed: []string{projectP}},
			},
			source:       61,
			scopes:       map[string][]string{"cP": {projectP}},
			wantMarked:   []string{"cP"},
			wantWithheld: map[string]protocol.WithheldReason{"cP": protocol.WithheldStale},
		},
		{
			name: "passes at t=0 (P read) and t=30 (P failed); a source at t=31: copied, a pass that read P was stored in the 60 s before",
			before: []authorityEvent{
				{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}},
				{at: 30, pass: true, failed: []string{projectP}},
			},
			source:     31,
			scopes:     map[string][]string{"cP": {projectP}},
			wantCopied: []string{"cP"},
		},
		{
			name:       "a pass at t=0 (P read), the writer down, the next pass at t=300 (P read, the set now Q); a source at t=30: decided by the pass at t=0, copied under P",
			before:     []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP, projectQ}}},
			source:     30,
			after:      []authorityEvent{{at: 300, set: []string{projectQ}}, {at: 300, pass: true, read: []string{projectP, projectQ}}},
			scopes:     map[string][]string{"cP": {projectP}, "cQ": {projectQ}},
			wantCopied: []string{"cP"},
			wantWithheld: map[string]protocol.WithheldReason{
				"cQ": protocol.WithheldOutsideProjects,
			},
		},
		{
			name:       "the same; a source at t=90: no pass in the 60 s before, held until the pass at t=300 and decided by it, copied under Q alone",
			before:     []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP, projectQ}}},
			source:     90,
			after:      []authorityEvent{{at: 300, set: []string{projectQ}}, {at: 300, pass: true, read: []string{projectP, projectQ}}},
			scopes:     map[string][]string{"cP": {projectP}, "cQ": {projectQ}},
			wantHeld:   true,
			wantCopied: []string{"cQ"},
			wantWithheld: map[string]protocol.WithheldReason{
				"cP": protocol.WithheldOutsideProjects,
			},
		},
		{
			name:         "a pass at t=0, the next pass at t=300 naming P failed; a source at t=90: withheld with repository_withheld",
			before:       []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}}},
			source:       90,
			after:        []authorityEvent{{at: 300, pass: true, failed: []string{projectP}}},
			scopes:       map[string][]string{"cP": {projectP}},
			wantHeld:     true,
			wantMarked:   []string{"cP"},
			wantWithheld: map[string]protocol.WithheldReason{"cP": protocol.WithheldStale},
		},
		{
			name:         "fresh passes, a set in force naming no project of the scope; a source at t=10: withheld, no marker (outside the scope's projects)",
			before:       []authorityEvent{{at: 0, set: []string{projectR}}, {at: 0, pass: true, read: []string{projectP, projectR}}},
			source:       10,
			scopes:       map[string][]string{"cP": {projectP}},
			wantWithheld: map[string]protocol.WithheldReason{"cP": protocol.WithheldOutsideProjects},
		},
		{
			name:         "a repository no record lists (no set in force): copied to nobody, withheld not_in_project",
			before:       []authorityEvent{{at: 0, pass: true, read: []string{projectP}}},
			source:       10,
			scopes:       map[string][]string{"cP": {projectP}},
			wantWithheld: map[string]protocol.WithheldReason{"cP": protocol.WithheldNotInProject},
		},
		{
			// The subject writes the repository's owner and name in GitHub's own case, which its key
			// lowers, and the event names it in that case too: both compare ignoring case.
			name: "acme/a_b's record sets {P}, an event naming Acme/A_B on its subject Acme.A_B: copied under P",
			before: []authorityEvent{
				{at: 0, repo: "a_b", set: []string{projectP}},
				{at: 0, pass: true, read: []string{projectP, projectR}},
			},
			source:     10,
			subject:    "notifications.github.Acme.A_B.push",
			repository: "Acme/A_B",
			scopes:     map[string][]string{"cP": {projectP}, "cR": {projectR}},
			wantCopied: []string{"cP"},
			wantWithheld: map[string]protocol.WithheldReason{
				"cR": protocol.WithheldOutsideProjects,
			},
		},
		{
			name:       "a pass naming P read at t=0 under an earlier ENVOY_NOTIFICATIONS identity; a source at t=1: held, the pass deciding nothing, until the pass at t=30 decides it, copied",
			before:     []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}, earlier: "notifications"}},
			source:     1,
			after:      []authorityEvent{{at: 30, pass: true, read: []string{projectP}}},
			scopes:     map[string][]string{"cP": {projectP}},
			wantHeld:   true,
			wantCopied: []string{"cP"},
		},
		{
			name:       "a pass naming P read at t=0 under an earlier ENVOY_CONTROL identity; a source at t=1: held, the pass deciding nothing, until the pass at t=30 decides it, copied",
			before:     []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}, earlier: "control"}},
			source:     1,
			after:      []authorityEvent{{at: 30, pass: true, read: []string{projectP}}},
			scopes:     map[string][]string{"cP": {projectP}},
			wantHeld:   true,
			wantCopied: []string{"cP"},
		},
		{
			name:       "a pass naming P read, stored at t=10 and covering t=-10; a source at t=55: held, its covered time 65 s older, until the pass at t=70 covering t=65 decides it, copied",
			before:     []authorityEvent{{at: 0, set: []string{projectP}}, {at: 10, pass: true, read: []string{projectP}, lag: 20}},
			source:     55,
			after:      []authorityEvent{{at: 70, pass: true, read: []string{projectP}, lag: 5}},
			scopes:     map[string][]string{"cP": {projectP}},
			wantHeld:   true,
			wantCopied: []string{"cP"},
		},
		{
			// Freshness by landing time would find the late pass fresh and P's last read at t=0
			// stale, and withhold the source with repository_withheld.
			name: "a pass at t=0 (P read), a late pass stored at t=59 covering t=-1 (P failed); a source at t=61: held for the next deciding pass, at t=90 (P read), copied",
			before: []authorityEvent{
				{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}},
				{at: 59, pass: true, failed: []string{projectP}, lag: 60},
			},
			source:     61,
			after:      []authorityEvent{{at: 90, pass: true, read: []string{projectP}}},
			scopes:     map[string][]string{"cP": {projectP}},
			wantHeld:   true,
			wantCopied: []string{"cP"},
		},
		{
			name:         "a pass at t=0; a source at t=90, held; a pass at t=100 under an earlier ENVOY_NOTIFICATIONS identity (P read), then one at t=130 (P failed): decided by the pass at t=130, withheld with repository_withheld",
			before:       []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}}},
			source:       90,
			after:        []authorityEvent{{at: 100, pass: true, read: []string{projectP}, earlier: "notifications"}, {at: 130, pass: true, failed: []string{projectP}}},
			scopes:       map[string][]string{"cP": {projectP}},
			wantHeld:     true,
			wantMarked:   []string{"cP"},
			wantWithheld: map[string]protocol.WithheldReason{"cP": protocol.WithheldStale},
		},
		{
			name:         "a pass at t=0; a source at t=90, held; a pass stored at t=100 covering t=25 (P read), then one at t=130 (P failed): decided by the pass at t=130, withheld with repository_withheld",
			before:       []authorityEvent{{at: 0, set: []string{projectP}}, {at: 0, pass: true, read: []string{projectP}}},
			source:       90,
			after:        []authorityEvent{{at: 100, pass: true, read: []string{projectP}, lag: 75}, {at: 130, pass: true, failed: []string{projectP}}},
			scopes:       map[string][]string{"cP": {projectP}},
			wantHeld:     true,
			wantMarked:   []string{"cP"},
			wantWithheld: map[string]protocol.WithheldReason{"cP": protocol.WithheldStale},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{})
				names := map[string]string{}
				var contextNames []string
				for name := range row.scopes {
					contextNames = append(contextNames, name)
				}
				slices.Sort(contextNames)
				seq := uint64(0)
				for i, name := range contextNames {
					seq++
					names[ctxID(i+1)] = name
					step(t, p, newContext(t, "ses_"+name, ctxID(i+1), scope(row.scopes[name]...)).registerAt(seq, t0.Add(-time.Hour), nil, githubTopic))
				}
				log := newAuthorityLog(t)
				record := func(e authorityEvent) []protocol.Source {
					seq++
					if e.pass {
						seq++
						return log.passShaped(seq-1, at(e.at), e.read, e.failed, e.shape)
					}
					return []protocol.Source{log.change(seq, at(e.at), "acme", cmpOr(e.repo, "widget"), e.set...)}
				}
				for _, e := range row.before {
					for _, rec := range record(e) {
						step(t, p, rec)
					}
				}
				seq++
				src := githubEvent(t, seq, cmpOr(row.subject, "notifications.github.acme.widget.push"), at(row.source),
					fanouttest.RepositoryPayload(cmpOr(row.repository, "acme/widget")))
				result := step(t, p, src)
				var ahead []protocol.Source
				for _, e := range row.after {
					ahead = append(ahead, record(e)...)
				}
				if held := result.Pending != nil; held != row.wantHeld {
					t.Fatalf("the source is held: %t, want %t", held, row.wantHeld)
				}
				if result.Pending != nil {
					if result.Pending.Kind != protocol.PendingPass || result.Pending.After != src.Seq {
						t.Fatalf("the source is held for %+v, want the authority records after %d", *result.Pending, src.Seq)
					}
					if _, err := p.Step(source(seq+100, "notifications.team.alpha", at(row.source+1))); err == nil {
						t.Fatal("the partition took a later source while one is held")
					}
					resumed, err := p.Resume(protocol.Read{Sources: ahead})
					if err != nil {
						t.Fatalf("Resume: %v", err)
					}
					result = resumed
				}
				if result.Pending != nil {
					t.Fatalf("the source is still held after its deciding pass")
				}
				var copied, marked []string
				for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
					copied = append(copied, names[w.Context])
				}
				for _, w := range writesOf(result.Writes, protocol.WriteMarker) {
					if w.Marker != native.GapKindRepositoryWithheld || w.Source != src.Position() {
						t.Errorf("marker %q for %+v, want repository_withheld for the source", w.Marker, w.Source)
					}
					marked = append(marked, names[w.Context])
				}
				withheld := map[string]protocol.WithheldReason{}
				for _, w := range result.Withheld {
					withheld[names[w.Context]] = w.Reason
				}
				if !slices.Equal(copied, row.wantCopied) {
					t.Errorf("copied to %q, want %q", copied, row.wantCopied)
				}
				if !slices.Equal(marked, row.wantMarked) {
					t.Errorf("repository_withheld markers in %q, want %q", marked, row.wantMarked)
				}
				if len(withheld) != len(row.wantWithheld) {
					t.Errorf("withheld from %v, want %v", withheld, row.wantWithheld)
				}
				for name, reason := range row.wantWithheld {
					if withheld[name] != reason {
						t.Errorf("withheld from %s as %q, want %q", name, withheld[name], reason)
					}
				}
				// The records read ahead are stored after the source, and the partition applies them
				// there in order, with the source's writes already decided before theirs.
				for _, rec := range ahead {
					step(t, p, rec)
				}
			})
		})
	}
}

// cmpOr is value, or otherwise when value is empty.
func cmpOr(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

// The authority state is each project's own: the repositories whose set in force names it and the
// last pass that read it, as FanoutAuthorityState stores it, and a change record that drops a
// project from a repository's set drops the repository from that project's state alone.
func TestTheAuthorityStateIsEachProjectsKeysAndLastSuccessfulPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		step(t, p, authorityChange(t, 1, at(0), "acme", "widget", projectP, projectQ))
		step(t, p, authorityChange(t, 2, at(0), "acme", "zeta", projectP))
		step(t, p, passRecord(t, 3, at(0), []string{projectP}, []string{projectQ}))
		step(t, p, authorityChange(t, 4, at(30), "acme", "widget", projectQ))
		state := p.State()
		if got := state.Authority[projectP].Keys; !slices.Equal(got, []string{"acme.zeta"}) {
			t.Errorf("P's keys are %q, want acme.zeta alone", got)
		}
		if got := state.Authority[projectQ].Keys; !slices.Equal(got, []string{"acme.widget"}) {
			t.Errorf("Q's keys are %q, want acme.widget", got)
		}
		if pass := state.Authority[projectP]; pass.PassSeq == nil || *pass.PassSeq != 3 || !pass.PassAt.Equal(at(0)) {
			t.Errorf("P's last successful pass is %v at %v, want 3 at t=0", pass.PassSeq, pass.PassAt)
		}
		if pass := state.Authority[projectQ]; pass.PassSeq != nil {
			t.Errorf("Q, whose read failed, has a last successful pass %d", *pass.PassSeq)
		}
		if state.LastPass == nil || state.LastPass.Seq != 3 || !state.LastPass.At.Equal(at(0)) {
			t.Errorf("the partition's newest pass is %+v, want 3 at t=0", state.LastPass)
		}
	})
}

// A new owner recovers the partition's newest pass of any kind with its state, so it decides a
// GitHub source as the owner before it did: with failed passes stored in the 60 s before the
// source, it withholds the source at once rather than holding it for the first pass after.
func TestARecoveredPartitionDecidesFreshnessAsItsOwnerDid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := onePartition(t, protocol.Config{})
		step(t, first, registration(t, 1, "ses_a", ctxID(1), scope(projectP), "notifications.github.>"))
		step(t, first, authorityChange(t, 2, at(0), "acme", "widget", projectP))
		step(t, first, passRecord(t, 3, at(0), []string{projectP}, nil))
		step(t, first, passRecord(t, 4, at(30), nil, []string{projectP}))
		step(t, first, passRecord(t, 5, at(60), nil, []string{projectP}))
		recovered, err := protocol.New(config(protocol.Config{}, 0, 1), first.State())
		if err != nil {
			t.Fatal(err)
		}
		result := step(t, recovered, widgetPush(t, 6, at(61)))
		if result.Pending != nil {
			t.Fatalf("the recovered partition holds the source for %+v, want it decided at once", *result.Pending)
		}
		if got := markersIn(result.Writes, map[string]string{ctxID(1): "c1"}); !slices.Equal(got, []string{native.GapKindRepositoryWithheld + "@ses_a/c1"}) {
			t.Fatalf("the recovered partition owes markers %q, want repository_withheld in c1", got)
		}
	})
}

// A core given a freshness window decides by it in place of the spec's 60 s, both whether a pass
// was stored in the window before a source and whether a project's last successful pass was.
func TestAGivenFreshnessWindowDecidesFreshness(t *testing.T) {
	rows := []struct {
		name   string
		window time.Duration
		// failedAt is the stored second of a pass naming P failed after the pass that read it at
		// t=0, none where it is negative.
		failedAt   int
		wantHeld   bool
		wantMarked bool
	}{
		{name: "the spec's window: a pass reading P at t=0, a source at t=3, copied", failedAt: -1},
		{name: "a 2 s window: a pass reading P at t=0, a source at t=3, held for the next pass", window: 2 * time.Second, failedAt: -1, wantHeld: true},
		{name: "a 2 s window: P read at t=0 and failed at t=2, a source at t=3, withheld as stale", window: 2 * time.Second, failedAt: 2, wantMarked: true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := onePartition(t, protocol.Config{FreshnessWindow: row.window})
				step(t, p, registration(t, 1, "ses_a", ctxID(1), scope(projectP), "notifications.github.>"))
				step(t, p, authorityChange(t, 2, at(0), "acme", "widget", projectP))
				step(t, p, passRecord(t, 3, at(0), []string{projectP}, nil))
				seq := uint64(4)
				if row.failedAt >= 0 {
					step(t, p, passRecord(t, seq, at(row.failedAt), nil, []string{projectP}))
					seq++
				}
				result := step(t, p, widgetPush(t, seq, at(3)))
				if held := result.Pending != nil; held != row.wantHeld {
					t.Fatalf("the source is held: %t, want %t", held, row.wantHeld)
				}
				if row.wantHeld {
					return
				}
				names := map[string]string{ctxID(1): "c1"}
				copied, marked := copiedTo(result.Writes, names), markersIn(result.Writes, names)
				if row.wantMarked {
					if len(copied) != 0 || !slices.Equal(marked, []string{native.GapKindRepositoryWithheld + "@ses_a/c1"}) {
						t.Fatalf("copied to %q with markers %q, want no copy and repository_withheld in c1", copied, marked)
					}
					return
				}
				if !slices.Equal(copied, []string{"ses_a/c1"}) || len(marked) != 0 {
					t.Fatalf("copied to %q with markers %q, want a copy in c1 alone", copied, marked)
				}
			})
		})
	}
}

// (m14) acme/site_io belongs to public project A and is listed; acme/site.io is listed in no
// project, and both publish their events on notifications.github.acme.site_io, whose key they
// share. Each event is decided by the repository its own payload names, read by its exact keys,
// never by the subject's key, and compared with a project's repositories ignoring case
// (githubevent.Named): a context whose scope permits A, by listing it or as a public scope,
// receives site_io's event and the one that names it as Acme/Site_io, and no other.
// site.io's event, one that names no repository and one that names acme/widget, a repository of A
// under another key, are withheld not_in_project; one whose payload holds repo only under
// "__proto__", which the plugin's envelope read takes as the payload's own, is withheld
// prototype_key, and one that names repo under two keys ambiguous_key. None owes a marker, in A's
// contexts or in B's, which is outside every event's projects. Each is so decided at once, held
// for the first pass after it, and backfilled. And acme/a.b, of A, and acme/a_b, of B, whose names
// give one subject's tokens and so one key, each reach only their own project's contexts, by a push
// and by a CI-kind copy and its marker as the listener stores them.
func TestAGitHubSourceIsDecidedByTheRepositoryItsEventNames(t *testing.T) {
	const subject, topic = "notifications.github.acme.site_io.pr", "notifications.github.acme.site_io.>"
	events := []struct{ name, payload string }{
		{"site_io", fanouttest.RepositoryPayload("acme/site_io")},
		{"Acme/Site_io", fanouttest.RepositoryPayload("Acme/Site_io")},
		{"site.io", fanouttest.RepositoryPayload("acme/site.io")},
		{"no repository", `{"kind":"pr"}`},
		{"__proto__", `{"kind":"pr","__proto__":{"repo":"acme/site_io"}}`},
		{"repo and Repo", `{"kind":"pr","repo":"acme/site_io","Repo":"acme/site.io"}`},
		{"acme/widget", fanouttest.RepositoryPayload("acme/widget")},
	}
	// cA's scope lists A; cPub's is public, which permits A for its public visibility; cB's lists B
	// alone, a project no event's repository is in.
	scopes := map[string]protocol.Scope{
		"cA":   scope(publicProject),
		"cB":   scope(privateProject),
		"cPub": {Scope: native.ProjectScopePublic},
	}
	names := slices.Sorted(maps.Keys(scopes))
	withheldFromEach := func(reason protocol.WithheldReason) map[string]string {
		return map[string]string{"cA": string(reason), "cB": string(reason), "cPub": string(reason)}
	}
	want := map[string]map[string]string{
		"site_io":       {"cA": "copied", "cB": string(protocol.WithheldOutsideProjects), "cPub": "copied"},
		"Acme/Site_io":  {"cA": "copied", "cB": string(protocol.WithheldOutsideProjects), "cPub": "copied"},
		"site.io":       withheldFromEach(protocol.WithheldNotInProject),
		"no repository": withheldFromEach(protocol.WithheldNotInProject),
		"__proto__":     withheldFromEach(protocol.WithheldPrototypeKey),
		"repo and Repo": withheldFromEach(protocol.WithheldAmbiguousKey),
		"acme/widget":   withheldFromEach(protocol.WithheldNotInProject),
	}
	// authority is the case's records stored in log from seq on at storedAt: site_io's set {A} and
	// acme/widget's {A}, then the index and a pass that read A and B, four messages in all.
	authority := func(log *authorityLog, seq uint64, storedAt time.Time) []protocol.Source {
		return append([]protocol.Source{
			log.change(seq, storedAt, "acme", "site_io", publicProject),
			log.change(seq+1, storedAt, "acme", "widget", publicProject),
		}, log.pass(seq+2, storedAt, []string{publicProject, privateProject}, nil)...)
	}
	// register registers each context, following the subject, at sequences 1 to 3, and names each
	// by its id.
	register := func(t *testing.T, p *protocol.Partition) map[string]string {
		contexts := map[string]string{}
		for i, name := range names {
			contexts[ctxID(i+1)] = name
			step(t, p, newContext(t, "ses_"+name, ctxID(i+1), scopes[name]).registerAt(uint64(i+1), t0.Add(-time.Hour), nil, topic))
		}
		return contexts
	}
	// note adds to got what result made of each event in each context, "copied" or the reason it
	// is withheld, followed by " and a marker" where it owes a repository_withheld marker; events
	// names each event by its sequence, and contexts each context by its id.
	note := func(got map[string]map[string]string, result protocol.Result, events map[uint64]string, contexts map[string]string) {
		add := func(seq uint64, ctx, what string) {
			if got[events[seq]] == nil {
				got[events[seq]] = map[string]string{}
			}
			got[events[seq]][contexts[ctx]] += what
		}
		for _, w := range result.Withheld {
			add(w.Source.Seq, w.Context, string(w.Reason))
		}
		for _, w := range result.Writes {
			switch {
			case w.Kind == protocol.WriteCopy:
				add(w.Source.Seq, w.Context, "copied")
			case w.Kind == protocol.WriteMarker && w.Marker == native.GapKindRepositoryWithheld:
				add(w.Source.Seq, w.Context, " and a marker")
			}
		}
	}
	requireWanted := func(t *testing.T, got map[string]map[string]string) {
		t.Helper()
		for _, e := range events {
			if !maps.Equal(got[e.name], want[e.name]) {
				t.Errorf("the %s event made %v, want %v", e.name, got[e.name], want[e.name])
			}
		}
	}

	t.Run("decided at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			contexts := register(t, p)
			for _, rec := range authority(newAuthorityLog(t), 4, at(0)) {
				step(t, p, rec)
			}
			got := map[string]map[string]string{}
			for i, e := range events {
				seq := uint64(8 + i)
				result := step(t, p, githubEvent(t, seq, subject, at(10+i), e.payload))
				if result.Pending != nil {
					t.Fatalf("the %s event is held for %+v, want it decided at once", e.name, *result.Pending)
				}
				note(got, result, map[uint64]string{seq: e.name}, contexts)
			}
			requireWanted(t, got)
		})
	})

	// No pass was stored in the 60 s before each event, so an event whose repository's set decides
	// it waits for the first pass after it; the others need no set and are decided at once.
	t.Run("held for the first pass after it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			contexts := register(t, p)
			log := newAuthorityLog(t)
			for _, rec := range authority(log, 4, at(0)) {
				step(t, p, rec)
			}
			got := map[string]map[string]string{}
			for i, e := range events {
				seq, storedAt := uint64(8+3*i), 100*(i+1)
				result := step(t, p, githubEvent(t, seq, subject, at(storedAt), e.payload))
				pass := log.pass(seq+1, at(storedAt+10), []string{publicProject, privateProject}, nil)
				if held, wantHeld := result.Pending != nil, e.name == "site_io" || e.name == "Acme/Site_io" || e.name == "site.io"; held != wantHeld {
					t.Fatalf("the %s event is held: %t, want %t", e.name, held, wantHeld)
				}
				if result.Pending != nil {
					resumed, err := p.Resume(protocol.Read{Sources: pass})
					if err != nil {
						t.Fatalf("Resume the %s event: %v", e.name, err)
					}
					result = resumed
				}
				note(got, result, map[uint64]string{seq: e.name}, contexts)
				for _, rec := range pass {
					step(t, p, rec)
				}
			}
			requireWanted(t, got)
		})
	})

	// Each context registers after the events with a transfer whose backfill holds them all, and
	// the authority at each event's own position decides it, read back from the first pass after
	// them.
	t.Run("backfilled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			log := newAuthorityLog(t)
			records := authority(log, 1, at(0))
			for _, rec := range records {
				step(t, p, rec)
			}
			var stored []protocol.Source
			bySeq := map[uint64]string{}
			for i, e := range events {
				src := githubEvent(t, uint64(5+i), subject, at(10+i), e.payload)
				step(t, p, src)
				stored, bySeq[src.Seq] = append(stored, src), e.name
			}
			for _, rec := range log.pass(uint64(5+len(events)), at(30), []string{publicProject, privateProject}, nil) {
				step(t, p, rec)
			}
			firstStoredAt := t0.Add(-48 * time.Hour)
			got := map[string]map[string]string{}
			for i, name := range names {
				transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", i+1), Start: records[len(records)-1].Seq}
				reg := step(t, p, newContext(t, "ses_"+name, ctxID(i+1), scopes[name]).registerAt(uint64(20+i), at(400), &transfer, topic))
				if reg.Pending == nil || reg.Pending.Kind != protocol.PendingBackfill {
					t.Fatalf("%s's activating registration holds %+v, want a backfill read", name, reg.Pending)
				}
				result, err := p.Resume(protocol.Read{Sources: stored, FirstSeq: 1, FirstStoredAt: firstStoredAt})
				if err == nil && result.Pending != nil {
					result, err = p.Resume(protocol.Read{Sources: log.sources, FirstSeq: 1, FirstStoredAt: firstStoredAt})
				}
				if err != nil || result.Pending != nil {
					t.Fatalf("%s's backfill: %+v, %v; want it decided", name, result.Pending, err)
				}
				note(got, result, bySeq, map[string]string{ctxID(i + 1): name})
			}
			requireWanted(t, got)
		})
	})

	t.Run("acme/a.b and acme/a_b on one subject", func(t *testing.T) {
		// A follow takes the CI kind only where it names it, so each context follows both.
		const pushSubject, ciTopic = "notifications.github.acme.a_b.pr", "notifications.github.acme.a_b.ci.>"
		dotSubject, dotCopy, dotMarker := fanouttest.GitHubCICopy(t, "acme", "a.b", contracts.GithubWorkflowJob)
		underSubject, underCopy, underMarker := fanouttest.GitHubCICopy(t, "acme", "a_b", contracts.GithubWorkflowJob)
		if dotSubject != underSubject {
			t.Fatalf("acme/a.b's CI copy is on %s and acme/a_b's on %s, want one subject", dotSubject, underSubject)
		}
		inA := map[string]string{"cA": "copied", "cB": string(protocol.WithheldOutsideProjects)}
		inB := map[string]string{"cA": string(protocol.WithheldOutsideProjects), "cB": "copied"}
		rows := []struct {
			name, subject string
			data          []byte
			want          map[string]string
		}{
			{"acme/a.b's push", pushSubject, fanouttest.GitHubEvent(t, pushSubject, fanouttest.RepositoryPayload("acme/a.b")), inA},
			{"acme/a_b's push", pushSubject, fanouttest.GitHubEvent(t, pushSubject, fanouttest.RepositoryPayload("acme/a_b")), inB},
			{"acme/a.b's CI copy", dotSubject, dotCopy, inA},
			{"acme/a.b's CI marker", dotSubject, dotMarker, inA},
			{"acme/a_b's CI copy", underSubject, underCopy, inB},
			{"acme/a_b's CI marker", underSubject, underMarker, inB},
		}
		shared := map[string]protocol.Scope{"cA": scope(publicProject), "cB": scope(privateProject)}
		sharedNames := slices.Sorted(maps.Keys(shared))
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			contexts := map[string]string{}
			for i, name := range sharedNames {
				contexts[ctxID(i+1)] = name
				step(t, p, newContext(t, "ses_"+name, ctxID(i+1), shared[name]).registerAt(uint64(i+1), t0.Add(-time.Hour), nil, pushSubject, ciTopic))
			}
			log := newAuthorityLog(t)
			step(t, p, log.changeShared(3, at(0), "acme", map[string]string{"a.b": publicProject, "a_b": privateProject}))
			for _, rec := range log.pass(4, at(0), []string{publicProject, privateProject}, nil) {
				step(t, p, rec)
			}
			for i, row := range rows {
				src := source(uint64(6+i), row.subject, at(10+i))
				src.Data = row.data
				result := step(t, p, src)
				if result.Pending != nil {
					t.Fatalf("%s on %s is held for %+v, want it decided at once", row.name, row.subject, *result.Pending)
				}
				got := map[string]string{}
				for _, w := range result.Withheld {
					got[contexts[w.Context]] += string(w.Reason)
				}
				for _, w := range result.Writes {
					if w.Kind == protocol.WriteCopy {
						got[contexts[w.Context]] += "copied"
					}
				}
				if !maps.Equal(got, row.want) {
					t.Errorf("%s on %s made %v, want %v", row.name, row.subject, got, row.want)
				}
			}
		})
	})
}

// A CI-kind copy (notifications.github.<owner>.<repo>.ci.>), as the listener stores it
// (fanouttest.GitHubCICopy), carries GitHub's own body, which names its repository in GitHub's
// repository object and no normalized repo, or the marker that stands for a body too large for the
// hub, which names it as owner/name beside body_omitted, so fan-out reads either by the CI kind's
// rule of githubevent.Repository: acme/site_io's workflow_job copy and its marker, on the copy's
// subject, whose repository tokens are acme.site_io, each reach cA, which follows the CI kind of
// the subject's key and whose scope lists A, the project acme/site_io's set holds, and are withheld
// outside_projects from cB, which lists B alone. Control: the same stored copy on a pull request's
// subject of the same key names no repository by the normalized repo rule every other GitHub event
// takes, and is withheld not_in_project from both.
func TestACIKindCopyIsDecidedByTheRepositoryItsGitHubPayloadNames(t *testing.T) {
	const prSubject, ciTopic = "notifications.github.acme.site_io.pr", "notifications.github.acme.site_io.ci.>"
	ciSubject, copied, marker := fanouttest.GitHubCICopy(t, "acme", "site_io", contracts.GithubWorkflowJob)
	scopes := map[string]protocol.Scope{"cA": scope(publicProject), "cB": scope(privateProject)}
	names := slices.Sorted(maps.Keys(scopes))
	rows := []struct {
		name, subject string
		data          []byte
		want          map[string]string
	}{
		{"the copy", ciSubject, copied, map[string]string{"cA": "copied", "cB": string(protocol.WithheldOutsideProjects)}},
		{"the marker", ciSubject, marker, map[string]string{"cA": "copied", "cB": string(protocol.WithheldOutsideProjects)}},
		{"the copy on a pull request's subject", prSubject, copied, map[string]string{"cA": string(protocol.WithheldNotInProject), "cB": string(protocol.WithheldNotInProject)}},
	}
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{})
		contexts := map[string]string{}
		for i, name := range names {
			contexts[ctxID(i+1)] = name
			step(t, p, newContext(t, "ses_"+name, ctxID(i+1), scopes[name]).registerAt(uint64(i+1), t0.Add(-time.Hour), nil, ciTopic, prSubject))
		}
		log := newAuthorityLog(t)
		step(t, p, log.change(3, at(0), "acme", "site_io", publicProject))
		for _, rec := range log.pass(4, at(0), []string{publicProject, privateProject}, nil) {
			step(t, p, rec)
		}
		for i, row := range rows {
			src := source(uint64(6+i), row.subject, at(10+i))
			src.Data = row.data
			result := step(t, p, src)
			if result.Pending != nil {
				t.Fatalf("%s on %s is held for %+v, want it decided at once", row.name, row.subject, *result.Pending)
			}
			got := map[string]string{}
			for _, w := range result.Withheld {
				got[contexts[w.Context]] += string(w.Reason)
			}
			for _, w := range result.Writes {
				if w.Kind == protocol.WriteCopy {
					got[contexts[w.Context]] += "copied"
				}
			}
			if !maps.Equal(got, row.want) {
				t.Errorf("%s on %s made %v, want %v", row.name, row.subject, got, row.want)
			}
		}
	})
}

// A validation record decides nothing, on the newest position of a key's subject or of the pass
// subject: stepped, it leaves each project's set and the partition's newest pass as they were, so
// a GitHub source after it is copied under the set of the record it names and fresh by the pass
// before it. A backfill whose walk back along the key's chain from the index's record reaches a
// validation record at or before a source passes over it to the record it names, and decides the
// source under that record's set.
func TestAValidationRecordDecidesNothingAndReadersReachTheRecordItNames(t *testing.T) {
	const sid, githubTopic = "ses_a", "notifications.github.>"
	key, err := native.RepositoryAuthoritySubject("acme", "widget")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("stepped at the newest position", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			step(t, p, registration(t, 1, sid, ctxID(1), scope(projectP), githubTopic))
			log := newAuthorityLog(t)
			for _, rec := range append([]protocol.Source{log.change(2, at(0), "acme", "widget", projectP)}, log.pass(3, at(0), []string{projectP}, nil)...) {
				step(t, p, rec)
			}
			before := p.State()
			step(t, p, validationRecord(5, 2, key, at(10)))
			step(t, p, validationRecord(6, 4, native.AuthorityPassSubject, at(10)))
			after := p.State()
			if !slices.Equal(after.Authority[projectP].Keys, before.Authority[projectP].Keys) || after.LastPass.Seq != before.LastPass.Seq {
				t.Fatalf("the validation records changed the state: P's keys %q and newest pass %d, want %q and %d", after.Authority[projectP].Keys, after.LastPass.Seq, before.Authority[projectP].Keys, before.LastPass.Seq)
			}
			result := step(t, p, widgetPush(t, 7, at(20)))
			if got := copiedTo(result.Writes, map[string]string{ctxID(1): "c1"}); !slices.Equal(got, []string{sid + "/c1"}) {
				t.Fatalf("the source after the validation records is copied to %q, want c1 under P's set", got)
			}
		})
	})
	t.Run("walked past by a backfill", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := onePartition(t, protocol.Config{})
			log := newAuthorityLog(t)
			log.change(1, at(0), "acme", "widget", projectP)
			log.pass(2, at(0), []string{projectP}, nil)
			validation := validationRecord(4, 1, key, at(10))
			push := widgetPush(t, 5, at(20))
			log.tips[key] = 4
			log.change(6, at(30), "acme", "widget", projectQ)
			log.pass(7, at(30), []string{projectP, projectQ}, nil)
			read := slices.SortedFunc(slices.Values(append(slices.Clone(log.sources), validation)), func(a, b protocol.Source) int { return int(a.Seq) - int(b.Seq) })
			for _, src := range slices.SortedFunc(slices.Values(append(slices.Clone(read), push)), func(a, b protocol.Source) int { return int(a.Seq) - int(b.Seq) }) {
				step(t, p, src)
			}
			transfer := listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: 3}
			step(t, p, newContext(t, sid, ctxID(1), scope(projectP)).registerAt(10, at(400), &transfer, githubTopic))
			firstStoredAt := t0.Add(-48 * time.Hour)
			if _, err := p.Resume(protocol.Read{Sources: []protocol.Source{push}, FirstSeq: 1, FirstStoredAt: firstStoredAt}); err != nil {
				t.Fatalf("Resume the backfill: %v", err)
			}
			result, err := p.Resume(protocol.Read{Sources: read, FirstSeq: 1, FirstStoredAt: firstStoredAt})
			if err != nil || result.Pending != nil {
				t.Fatalf("Resume the authority read: %+v, %v", result.Pending, err)
			}
			if got := copiedTo(result.Writes, map[string]string{ctxID(1): "c1"}); !slices.Equal(got, []string{sid + "/c1"}) {
				t.Fatalf("the backfilled source is copied to %q and withheld %+v, want c1 under P's set, which the validation record names", got, result.Withheld)
			}
		})
	})
}
