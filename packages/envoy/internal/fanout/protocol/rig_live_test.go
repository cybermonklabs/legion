//go:build natslive

// The helpers every logic test of the protocol core starts from: a source stream whose stored
// records the test writes, context records as the store's adapter hands them to the core, and
// readers of what a source owes. No helper starts a server or reads a clock.

package protocol_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// streamA is the identity of the source stream the tests store their records in.
const streamA = "src-a"

// t0 is the stored time the tests count their seconds from.
var t0 = time.Date(2026, 12, 12, 4, 0, 0, 0, time.UTC)

// at is t0 and seconds.
func at(seconds int) time.Time {
	return t0.Add(time.Duration(seconds) * time.Second)
}

// ctxID is the n-th context id: 64 lowercase hexadecimal characters, the form native.ContextID
// writes.
func ctxID(n int) string {
	return fmt.Sprintf("%064x", n)
}

// scope is a context scope of projects under the scope "person".
func scope(projects ...string) protocol.Scope {
	return protocol.Scope{Scope: "person", Projects: projects}
}

// The projects the tests' visibility reader answers for: one public, one it cannot read, and every
// other one private.
const (
	publicProject  = "OPEN"
	unreadProject  = "DARK"
	privateProject = "INFRA"
)

// testVisibility is the project visibility reader the tests give the core.
type testVisibility struct{}

func (testVisibility) Visibility(project string) protocol.Visibility {
	switch project {
	case publicProject:
		return protocol.VisibilityPublic
	case unreadProject:
		return protocol.VisibilityUnknown
	}
	return protocol.VisibilityPrivate
}

// settledScopePermits is the scope predicate the contracts will declare beside the token answer, by
// its settled rules, which the tests give the core. The scopes none, results, read-none,
// read-named, read-person (read only) and approve-only permit nothing, project-less mail included;
// person and consented permit project-less mail and a copy of a project of their own; named permits
// project-less mail and a copy of a project it names, so with no project only project-less mail;
// public permits project-less mail and a copy of a project that is public or of its own. An origin
// project whose visibility is unknown or unread permits nothing. A GitHub copy reaches a context
// only through repository authority, which the core decides, asking this predicate for each
// project its set in force names.
func settledScopePermits(scope string, readOnly bool, projects []string, originProject, originSubject string, visibility protocol.Visibility) bool {
	if originProject != "" && visibility != protocol.VisibilityPublic && visibility != protocol.VisibilityPrivate {
		return false
	}
	own := originProject == "" || slices.Contains(projects, originProject)
	switch scope {
	case "person", "consented", "named":
		return own
	case "public":
		return own || visibility == protocol.VisibilityPublic
	}
	return false
}

// config is cfg of partition among partitions, with the settled scope predicate and the tests'
// visibility reader unless cfg names its own.
func config(cfg protocol.Config, partition, partitions uint32) protocol.Config {
	cfg.Partition, cfg.Partitions = partition, partitions
	if cfg.ScopePermits == nil {
		cfg.ScopePermits = settledScopePermits
	}
	if cfg.Visibility == nil {
		cfg.Visibility = testVisibility{}
	}
	return cfg
}

// onePartition is a core of one partition, which every session belongs to, with cfg's cut,
// recovery chain and scope predicate, today's when it names none.
func onePartition(t *testing.T, cfg protocol.Config) *protocol.Partition {
	t.Helper()
	p, err := protocol.New(config(cfg, 0, 1), protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return p
}

// source is a stored message of streamA.
func source(seq uint64, subject string, storedAt time.Time) protocol.Source {
	return protocol.Source{StreamID: streamA, Seq: seq, Subject: subject, StoredAt: storedAt}
}

// contextSource is a context record of session sid's context ctx, stored at seq.
func contextSource(t *testing.T, seq uint64, sid, ctx string, storedAt time.Time, record protocol.ContextRecord) protocol.Source {
	t.Helper()
	subject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("native.ContextSubject(%q, %q): %v", sid, ctx, err)
	}
	src := source(seq, subject, storedAt)
	src.Context = &record
	return src
}

// registration is a registration record of sid's context ctx at seq, its own cut, with scope and
// topics.
func registration(t *testing.T, seq uint64, sid, ctx string, sc protocol.Scope, topics ...string) protocol.Source {
	t.Helper()
	return contextSource(t, seq, sid, ctx, at(int(seq)), protocol.ContextRecord{
		Kind: protocol.RecordRegistration, Scope: sc, Topics: topics,
	})
}

// step decides src and fails the test on an error.
func step(t *testing.T, p *protocol.Partition, src protocol.Source) protocol.Result {
	t.Helper()
	result, err := p.Step(src)
	if err != nil {
		t.Fatalf("Step(%d %s): %v", src.Seq, src.Subject, err)
	}
	return result
}

// mailbox is the session mailbox of sid's context ctx.
func mailbox(t *testing.T, sid, ctx string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("native.SessionMailboxSubject(%q, %q): %v", sid, ctx, err)
	}
	return subject
}

// writesOf are the writes of kind among writes.
func writesOf(writes []protocol.Write, kind protocol.WriteKind) []protocol.Write {
	var out []protocol.Write
	for _, w := range writes {
		if w.Kind == kind {
			out = append(out, w)
		}
	}
	return out
}

// copiedTo names each context a copy goes to, as session/context-number, in the order owed;
// ctxNames maps each context id the test used back to its short name.
func copiedTo(writes []protocol.Write, names map[string]string) []string {
	var out []string
	for _, w := range writesOf(writes, protocol.WriteCopy) {
		out = append(out, w.Session+"/"+nameOf(w.Context, names))
	}
	return out
}

func nameOf(ctx string, names map[string]string) string {
	if name, ok := names[ctx]; ok {
		return name
	}
	return ctx
}

// markersIn names each marker as kind@session/context.
func markersIn(writes []protocol.Write, names map[string]string) []string {
	var out []string
	for _, w := range writesOf(writes, protocol.WriteMarker) {
		out = append(out, w.Marker+"@"+w.Session+"/"+nameOf(w.Context, names))
	}
	return out
}

// authorityChange is partition 0's change record of repository owner/repo, whose set is projects.
func authorityChange(t *testing.T, seq uint64, storedAt time.Time, owner, repo string, projects ...string) protocol.Source {
	t.Helper()
	subject, err := native.RepositoryAuthoritySubject(owner, repo)
	if err != nil {
		t.Fatalf("native.RepositoryAuthoritySubject: %v", err)
	}
	key := strings.TrimPrefix(subject, native.AuthorityRecordPrefix)
	owner, repo, _ = strings.Cut(key, ".")
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{
		Owner: owner, Repo: repo, Projects: slices.Sorted(slices.Values(projects)),
	})
	if err != nil {
		t.Fatalf("EncodeCatchup(an authority change): %v", err)
	}
	src := source(seq, subject, storedAt)
	src.Data = data
	return src
}

// passRecord is partition 0's pass record naming read projects as succeeded and failed ones as
// failed.
func passRecord(t *testing.T, seq uint64, storedAt time.Time, read, failed []string) protocol.Source {
	t.Helper()
	var lines []listenerwire.CatchupPassProject
	for _, project := range read {
		lines = append(lines, listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded})
	}
	for _, project := range failed {
		lines = append(lines, listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassFailed})
	}
	slices.SortFunc(lines, func(a, b listenerwire.CatchupPassProject) int { return strings.Compare(a.Project, b.Project) })
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{Projects: lines})
	if err != nil {
		t.Fatalf("EncodeCatchup(a pass record): %v", err)
	}
	src := source(seq, native.AuthorityPassSubject, storedAt)
	src.Data = data
	return src
}

// agentInput is the daemon's family subject of token's project for sid.
func agentInput(t *testing.T, token, sid string) string {
	t.Helper()
	subject, err := native.AgentInputSubject(token, sid, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("native.AgentInputSubject: %v", err)
	}
	return subject
}

// testWrittenChain is a recovery chain the test writes, in the shape the recovery record's pending
// agreement gives it, since no restore writes recovery records yet.
type testWrittenChain []protocol.RecoveryLink

func (c testWrittenChain) LinkTo(identity string) (protocol.RecoveryLink, bool) {
	for _, link := range c {
		if link.To == identity {
			return link, true
		}
	}
	return protocol.RecoveryLink{}, false
}
