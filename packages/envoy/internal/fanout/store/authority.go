package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Repository authority. Partition 0's owner reads, for each project of its required list, which
// repositories the project's issues resolve to, from Cipher's GET /v1/project-repositories
// (wire.ProjectRepositoriesResponse), and the project's visibility, from Dispatch's project record,
// and stores what it read in ENVOY_NOTIFICATIONS: a record of each repository key whose sets
// changed, the authority index, and then one pass record naming each project read, each failed and
// each project's visibility (listenerwire's CatchupRepositoryAuthorityRecord, CatchupAuthorityIndex
// and CatchupPassRecord), which every partition's protocol core applies at their sequences and
// catch-up's reader reads by sequence.

// The authority writer's times and bounds, each the default of its AuthorityConfig field where it
// has one.
const (
	// AuthorityPassEvery is how often partition 0's owner runs an authority pass, the first at once
	// on taking the partition.
	AuthorityPassEvery = 30 * time.Second
	// AuthorityReadTimeout bounds one project's read of Cipher: a read that reaches it fails that
	// project alone.
	AuthorityReadTimeout = 5 * time.Second
	// authorityReadsAtOnce is how many project reads one pass runs at once. Each project is read on
	// its own, so a read that hangs holds back no other project's answer past its own bound.
	authorityReadsAtOnce = 8
	// cipherAnswerMaxBytes bounds the body of one of Cipher's answers: a longer one is no answer.
	cipherAnswerMaxBytes = 1 << 20
	// cipherErrorExcerpt bounds how much of a refused answer's body an error quotes.
	cipherErrorExcerpt = 512
	// projectRepositoriesPath is Cipher's route of the repositories of a project's issues, asked as
	// ?project=<KEY>.
	projectRepositoriesPath = "/v1/project-repositories"
)

// AuthorityConfig is what partition 0's authority writer reads and writes with.
type AuthorityConfig struct {
	// Projects is the required project list, each project once and at most
	// listenerwire.CatchupAuthorityProjectsMax, the most one pass record names; required.
	Projects []string
	// CipherURL is Cipher's base URL, and CipherAccount the identity fan-out presents to it, the
	// projected ServiceAccount token an edge-listener entry of Cipher's BROKER_NATS_SERVICES that
	// lists every project of Projects names; both required.
	CipherURL     string
	CipherAccount ciphertoken.Account
	// HTTPClient sends the reads; nil is a client with a transport of its own.
	HTTPClient *http.Client
	// Visibility reads each project's visibility from Dispatch's project record in each pass, as
	// fan-out's own Dispatch account (DispatchVisibility); required.
	Visibility VisibilityReader
	// Partitions is the partition count, every one of whose committed checkpoints passes a pass
	// record before a line names that record's revision applied (fanout_applied_revision); 0
	// confirms no revision.
	Partitions uint32
	// Stored is the last authority partition 0's owner stored for each project, the
	// FanoutAuthorityState of its key authority.0.<project> of envoy_fanout as the owner's
	// activation recovered it: the repositories whose set in force names the project
	// (protocol.AuthorityRepository) and its last successful pass. Its repositories only name keys
	// whose last record the writer proves before its first write (AuthorityWriter); nil stores none.
	Stored map[string]listenerwire.FanoutAuthorityState
	// PassEvery is the pass interval, 0 for AuthorityPassEvery; RewriteEvery is the longest a key's
	// sets in force go without a record, 0 for protocol.AuthorityRewriteInterval; and ReadTimeout
	// bounds each read of Cipher, 0 for AuthorityReadTimeout.
	PassEvery, RewriteEvery, ReadTimeout time.Duration
	// AfterValidation, which only a test sets and production leaves nil, runs where the writer's
	// term holds no tip on a key's subject or the pass subject, once the validation record its first
	// record there needs is stored and before that record is published (writeChained), with the
	// subject and the validation record's sequence. It may block until the test releases it; an
	// error it answers discards the pass.
	AfterValidation func(ctx context.Context, subject string, validation uint64) error
	// Discarded counts each pass the writer discards before its copy is stored in ENVOY_CONTROL,
	// its owner running, as the series envoy_fanout_passes_discarded_total. A run of discards
	// longer than ENVOY_NOTIFICATIONS' age past ENVOY_CONTROL's, followed by a fill and a takeover,
	// leaves a copy beside an empty pass subject, which stops that takeover at damage; the count is
	// there to warn of such a run long before, and feeds nothing: no decision of the writer's reads
	// it, no alert reads it or the error line Pass logs beside it, and the fan-out prototype
	// (cmd/fanoutproto) sets none, so no replica exports it. nil counts nothing.
	Discarded *metrics.Counter
}

// AuthorityWriter is partition 0's authority writer. Each pass reads every project of its list,
// each read on its own, at most authorityReadsAtOnce at once, each bounded by its ReadTimeout, and
// a read that fails or reaches its bound fails that project alone, whose last successful answer
// stands. A repository's set is the projects whose answer names it. A key's record, on its
// authority subject (native.RepositoryAuthoritySubject), lists each repository of the key with a
// set, by its owner and name in lower case, a dot of the name kept (protocol.AuthorityRepository),
// and a repository of the key it does not list has no set. So acme/a.b and acme/a_b, whose events
// share one subject and its key, each have a set of their own in one record, and the protocol core
// decides each event by the set of the repository the event itself names.
//
// Beside each project's read, a pass reads the project's visibility from Dispatch's project record
// (AuthorityConfig.Visibility), under the same bound, and names it in the project's line of the
// pass record with the revision of the record that set it, the two together as the pass codec
// requires, never below a line the writer wrote before nor public over a lower private answer
// (projectAuthority.line), and beside them the revision every partition applies (confirm). A
// visibility read that fails or reaches its bound fails that project's visibility alone: the line
// names none of the three, and the pass goes on.
//
// A pass then stores a record of each key whose sets changed, those that only take projects out of
// a set first; then the authority index, each key with a set in force and the sequence of its
// newest record, where a key's record was stored since the last index or the pass stores every set
// again; and lastly one pass record naming the index, each project read, each failed, and for a
// failed one the sequence of its newest successful pass. Each is conditional on the owner's copy
// fence and carries no Nats-Msg-Id (bus.Client.PublishIfLastSubjectSequence). So no partition,
// applying the records at their sequences, holds a project's repositories of two answers together.
// The first pass of a term, and each pass after the last rewrite stored half of RewriteEvery before,
// stores a record of every key with a set in force too, so a set in force is never older than
// RewriteEvery in the stream (protocol.AuthorityRewriteInterval).
//
// Each record on a key's subject and on the pass subject names the message stored before it there,
// from the writer's acknowledgement of that message, so a reader that goes back in time walks each
// subject's chain by sequence (chainReader). Before its first record on such a subject in its term,
// the writer reads the subject's last message at the stream's leader, at Q, and stores a validation
// record there expecting Q (validate): a deposed leader can answer a found, older record, and only a
// write proves which is the last. The validation record carries the subject's own condition, not
// the copy fence, which it cannot carry beside it; it holds no set and decides nothing, and the
// term's first record there names it. Its claim holds only as ValidationClaims checks it: one that
// expects a message stands where the stream's reading denies deletes, purges and per-message TTLs,
// and one that expects 0 where one scan of its subject finds no message before it; one found makes
// it a race write, a deposed owner's that expects 0 over the current owner's record among them,
// which no record of the writer's names, and the writer stores another, expecting the subject's last
// message then, and a walk goes on from the subject's last real message before it. A record whose
// claim cannot be checked discards the pass (ErrClaimUnavailable). Before its term's first pass,
// the writer proves this way the last record of each key its standing names and each key the
// stream's newest index lists, and takes each key's sets in force, each project's repositories and
// each key's index entry from those records (prove): never from the state its activation
// recovered, which a former owner's record stored after its last state batch may have replaced, and
// with no wait for its core to apply what the stream holds. Each later entry comes from its own
// acknowledgements. So a term stores one validation record on each key subject it proves or
// writes, and one on the pass subject, and one more for each of its own that a scan finds a race
// write. A writer hold that gives ENVOY_NOTIFICATIONS a new identity begins a new term of the
// chains (Forget).
//
// A record, the index or a validation record the stream refuses, ENVOY_NOTIFICATIONS full among
// the causes, discards the whole pass: it stores nothing further and no pass record, and the next
// pass stores what is still owed; a refusal by the copy fence also stops the owner
// (ErrFenceRefused), as a refused retirement request does. A record or a validation record whose
// wait for its acknowledgement runs out stops the owner (ErrUnanswered). A record whose
// acknowledgement does not come for another cause, the connection's loss among them, is read back:
// the writer reads its subject at the stream's leader, and takes the write as stored only where the
// newest message there is that record under the same copy fence, newer than the writer's own tip on
// the subject, or stores it again.
//
// A project's answer that names a repository no record can name is refused, as is one whose
// authority state, one project's repositories and its last pass as a partition stores them under
// authority.<partition>.<project> (listenerwire.FanoutAuthorityState), would pass
// listenerwire.FanoutAuthorityStateMaxBytes: the project keeps its last stored authority, the pass
// names the project failed, and a refusal for the bound is counted under the project
// (CapRefusals). listenerwire's codec takes a repository's owner and name only in the characters a
// GitHub owner and name hold, so a repository such as acme/a+b is one no record can name. So the
// project's authority goes stale, and the protocol core withholds a GitHub source of it with
// repository_withheld once no pass naming it read was stored in its freshness window.
//
// A project's answer whose added repositories would take the index past
// listenerwire.CatchupAuthorityIndexKeysMax keys, which catch-up's decoder refuses, has those
// additions refused by name (admit, IndexRefusals): the index never passes the bound, and no pass
// is discarded for it.
type AuthorityWriter struct {
	owner  *Owner
	cfg    AuthorityConfig
	client *http.Client
	// projects is cfg.Projects in ascending order.
	projects                             []string
	passEvery, rewriteEvery, readTimeout time.Duration

	mu      sync.Mutex
	passDue time.Time
	// standing is each project's authority as the writer knows it.
	standing map[string]*projectAuthority
	// inForce is each key's sets in force as the stream holds them, by what the writer proved and
	// stored in its term; a key with no set is absent.
	inForce map[string]keySets
	// proved is whether the writer proved its standing in its term (prove).
	proved bool
	// tips is the sequence of the newest message the writer stored on each subject in its term, from
	// its acknowledgement: the record it stores next there names it. A key's subject or the pass
	// subject with none takes a validation record before its first record.
	tips map[string]uint64
	// led is whether the writer took over its lead in its term (takeOverLocked). controlTip is the
	// sequence of the newest message it stored on ControlPassSubject, which its next copy names, and
	// controlTipped whether it holds one in its term, or since it took ENVOY_CONTROL's identity in
	// place; controlIdentity is the identity of ENVOY_CONTROL its copies name, and controlReconnects
	// and controlViolation the storage connection's marks of a writer hold when it last read that
	// identity (readControlIdentity).
	led               bool
	controlTip        uint64
	controlTipped     bool
	controlIdentity   string
	controlReconnects uint64
	controlViolation  error
	// entries is each key with a set in force and the sequence of its newest record, which the next
	// index lists: from the writer's own acknowledgement in its term, or proved by a validation
	// record of the term.
	entries map[string]uint64
	// index is the sequence of the newest index the writer stored in its term, 0 before one, and
	// indexed whether that index lists every entry: false once a key's record is stored after it.
	index   uint64
	indexed bool
	// rewrittenAt is when the last pass that stored every set in force started; zero before one in
	// the term.
	rewrittenAt time.Time
	// namedControl and namedNotifications are the identities of ENVOY_CONTROL and
	// ENVOY_NOTIFICATIONS that the pass under way names (readNames), and notificationsReconnects and
	// notificationsViolation the storage connection's marks of a writer hold when the writer last read
	// ENVOY_NOTIFICATIONS' identity (readNames, readNamesAfterHold).
	namedControl, namedNotifications string
	notificationsReconnects          uint64
	notificationsViolation           error

	refusalsMu sync.Mutex
	refusals   map[string]uint64
	// indexRefusals is how often each project's added repositories were refused for the index's
	// bound (admit).
	indexRefusals map[string]uint64
}

// keySets is a key's sets in force: each repository of the key with a set
// (protocol.AuthorityRepository), and the set's projects in ascending order.
type keySets map[string][]string

func (s keySets) equal(t keySets) bool { return maps.EqualFunc(s, t, slices.Equal[[]string]) }

// intersect is the sets s and t share, by repository, with no empty set.
func (s keySets) intersect(t keySets) keySets {
	out := keySets{}
	for repository, set := range s {
		if kept := intersect(set, t[repository]); len(kept) > 0 {
			out[repository] = kept
		}
	}
	return out
}

// projectAuthority is one project's authority as the writer knows it: its last successful answer,
// or its proved repositories before one, and its newest successful pass; and its line's visibility
// (line).
type projectAuthority struct {
	// repositories are the project's repositories in force (protocol.AuthorityRepository), each once
	// and in ascending order: its last successful answer's in the term, or those the proved sets
	// name it in before one.
	repositories []string
	// lastPass is the sequence of the newest pass record that names the project read, 0 for none.
	lastPass uint64
	// written is the newest visibility and revision the writer wrote in the project's line, or
	// found in the newest trusted pass record whose line names one (readLines): no later line goes
	// below it. Unknown before either.
	written protocol.ProjectVisibility
	// emptied is whether the writer's lines name no visibility, written being public, until
	// Dispatch answers at or above written's revision.
	emptied bool
	// applied is the project's highest revision every partition applies under ENVOY_NOTIFICATIONS'
	// identity (confirm), nil before one; pending is each revision of the project's lines above it
	// that the writer stored, with the sequence of the first pass record that names it, in
	// ascending order.
	applied   *uint64
	pending   []revisionAt
	persisted floor
}

// keyOf is the key repository (protocol.AuthorityRepository) is recorded under, its authority
// subject's tokens after native.AuthorityRecordPrefix.
func keyOf(repository string) (string, error) {
	owner, name, _ := strings.Cut(repository, ".")
	subject, err := native.RepositoryAuthoritySubject(owner, name)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(subject, native.AuthorityRecordPrefix), nil
}

// CheckAuthorityProjects refuses projects as partition 0's authority writer's project list, as the
// writer does at its start: a list that names no project, one that names a project twice, and one
// that names more than listenerwire.CatchupAuthorityProjectsMax, the most one pass record names,
// which the refusal counts.
func CheckAuthorityProjects(projects []string) error {
	sorted := slices.Sorted(slices.Values(projects))
	switch {
	case len(sorted) == 0:
		return errors.New("store: the authority writer's project list names no project")
	case len(slices.Compact(slices.Clone(sorted))) != len(sorted):
		return fmt.Errorf("store: the authority writer's project list names a project twice: %v", sorted)
	case len(sorted) > listenerwire.CatchupAuthorityProjectsMax:
		return fmt.Errorf("store: the authority writer's project list names %d projects, past the %d a pass record names", len(sorted), listenerwire.CatchupAuthorityProjectsMax)
	}
	return nil
}

// AuthorityWriter is partition 0's authority writer (AuthorityWriter). An owner of another
// partition, and a configuration whose project list CheckAuthorityProjects refuses, that names no
// Cipher or names no visibility reader, refuse it.
func (o *Owner) AuthorityWriter(cfg AuthorityConfig) (*AuthorityWriter, error) {
	if o.cfg.Partition != 0 {
		return nil, fmt.Errorf("store: partition %d's owner writes no authority: partition 0's does", o.cfg.Partition)
	}
	if err := CheckAuthorityProjects(cfg.Projects); err != nil {
		return nil, err
	}
	projects := slices.Sorted(slices.Values(cfg.Projects))
	switch {
	case cfg.CipherURL == "" || cfg.CipherAccount == nil:
		return nil, errors.New("store: the authority writer's configuration names no Cipher URL or no account to present to it")
	case cfg.Visibility == nil:
		return nil, errors.New("store: the authority writer's configuration names no reader of each project's visibility")
	case cfg.PassEvery < 0 || cfg.RewriteEvery < 0 || cfg.ReadTimeout < 0:
		return nil, errors.New("store: an authority writer's interval or read bound is negative")
	}
	a := &AuthorityWriter{
		owner:         o,
		cfg:           cfg,
		client:        cfg.HTTPClient,
		projects:      projects,
		passEvery:     cmp.Or(cfg.PassEvery, AuthorityPassEvery),
		rewriteEvery:  cmp.Or(cfg.RewriteEvery, protocol.AuthorityRewriteInterval),
		readTimeout:   cmp.Or(cfg.ReadTimeout, AuthorityReadTimeout),
		standing:      make(map[string]*projectAuthority, len(projects)),
		inForce:       map[string]keySets{},
		tips:          map[string]uint64{},
		entries:       map[string]uint64{},
		refusals:      map[string]uint64{},
		indexRefusals: map[string]uint64{},
	}
	if a.client == nil {
		a.client = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	}
	for _, project := range projects {
		standing := &projectAuthority{}
		if stored, ok := cfg.Stored[project]; ok {
			standing.repositories = slices.Clone(stored.Keys)
			if stored.PassSeq != nil {
				standing.lastPass = *stored.PassSeq
			}
			if stored.FloorRevision != nil {
				standing.written = protocol.ProjectVisibility{Visibility: native.ProjectVisibility(stored.FloorVisibility), Revision: *stored.FloorRevision}
				standing.emptied = stored.EmptiedRevision != nil
				standing.persisted = floor{line: standing.written, emptied: standing.emptied}
			}
		}
		a.standing[project] = standing
	}
	return a, nil
}

// CapRefusals is how often each project's answer was refused because its authority state would
// pass listenerwire.FanoutAuthorityStateMaxBytes, by project.
func (a *AuthorityWriter) CapRefusals() map[string]uint64 {
	a.refusalsMu.Lock()
	defer a.refusalsMu.Unlock()
	return maps.Clone(a.refusals)
}

// IndexRefusals is how often each project's added repositories were refused because the index
// would have listed more than listenerwire.CatchupAuthorityIndexKeysMax keys, by project.
func (a *AuthorityWriter) IndexRefusals() map[string]uint64 {
	a.refusalsMu.Lock()
	defer a.refusalsMu.Unlock()
	return maps.Clone(a.indexRefusals)
}

// Forget begins a new term of the writer's chains, as a writer hold that gave ENVOY_NOTIFICATIONS
// a new identity requires: the restore may have lost or replaced the messages its tips, its index
// entries and its proof name. Its next pass proves its standing again before its first write and
// stores every set again, and its next copy comes after a new validation record in ENVOY_CONTROL,
// since every tip is forgotten. It keeps each project's written line, which no restore of the
// stream rolls back, and forgets each applied revision, which only the pass records of the new
// identity confirm.
func (a *AuthorityWriter) Forget() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forgetLocked()
}

// forgetLocked is Forget under a.mu.
func (a *AuthorityWriter) forgetLocked() {
	a.proved, a.index, a.indexed, a.rewrittenAt = false, 0, false, time.Time{}
	a.tips, a.entries = map[string]uint64{}, map[string]uint64{}
	a.controlTip, a.controlTipped = 0, false
	for _, standing := range a.standing {
		standing.applied, standing.pending = nil, nil
	}
}

// Run runs a pass at once and each PassEvery after, on the owner's clock, until ctx ends or the
// owner stops, and returns why. Each next pass is armed once the one before is done
// (clock.Ticker). A pass that is discarded is reported (Pass) and run again at the next tick.
func (a *AuthorityWriter) Run(ctx context.Context) error {
	passes := clock.NewTicker(a.owner.clock, a.passEvery, true)
	defer passes.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-a.owner.ctx.Done():
			return a.owner.Err()
		case <-passes.C():
			passes.Took()
			if err := a.Pass(ctx); err != nil {
				if stop := a.owner.Err(); stop != nil {
					return stop
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
			}
			passes.Next()
		}
	}
}

// Pass runs one authority pass (AuthorityWriter): in a new term it takes over its lead first
// (TakeOver) and proves its standing; it reads both stores' identities and ENVOY_NOTIFICATIONS'
// newest message, the pass's names, before it reads every project; it stores the key records it
// owes and the index where it owes one, and then the pass, first as its copy in ENVOY_CONTROL and
// then in ENVOY_NOTIFICATIONS (storePass). A write refused before the copy is stored discards the
// pass and is its error, which Discarded counts and an error line reports; a refusal by either
// fence, a refusal of the pass after its copy and a write of the pass whose outcome is unknown
// stop the owner. A restore that a write of the pass reads after a writer hold discards the pass
// or stops the owner (readNamesAfterHold); one read once the copy is stored discards it after its
// copy (ErrRestoredAfterCopy), which Discarded does not count. A stopped owner stores nothing and
// answers its stop.
func (a *AuthorityWriter) Pass(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.passDue = a.owner.clock.Now().Add(a.passEvery)
	err := a.passLocked(ctx)
	if err != nil && a.owner.Err() == nil && ctx.Err() == nil && !errors.Is(err, ErrRestoredAfterCopy) {
		a.cfg.Discarded.Inc()
		a.owner.log.Error("partition 0's authority pass was discarded before its copy; the next pass stores what it still owes, and a run of discards longer than ENVOY_NOTIFICATIONS' age past ENVOY_CONTROL's, followed by a fill and a takeover, stops that takeover at damage",
			"term", a.owner.term, "error", err)
	}
	return err
}

// passLocked is Pass under a.mu.
func (a *AuthorityWriter) passLocked(ctx context.Context) error {
	if err := a.owner.Err(); err != nil {
		return err
	}
	if !a.led {
		if err := a.takeOverLocked(ctx); err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: the takeover of its lead: %w", err)
		}
	}
	if !a.proved {
		if err := a.prove(ctx); err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: the proof of its standing: %w", err)
		}
	}
	names, err := a.readNames(ctx)
	if err != nil {
		return fmt.Errorf("store: partition 0's authority pass is discarded: %w", err)
	}
	started := a.owner.clock.Now()
	rewrite := a.rewrittenAt.IsZero() || !started.Before(a.rewrittenAt.Add(a.rewriteEvery/2))
	answers, errs, visibilities := a.readEach(ctx)
	read := make(map[string]bool, len(a.projects))
	taken := make(map[string][]string, len(a.projects))
	for i, project := range a.projects {
		if errs[i] == nil {
			taken[project], errs[i] = a.take(project, answers[i])
		}
		if errs[i] != nil {
			delete(taken, project)
			a.owner.log.Warn("partition 0's authority pass could not read a project; its last answer stands, and the pass names it failed",
				"project", project, "error", errs[i])
			continue
		}
		read[project] = true
	}
	a.admit(taken)
	removals, additions := a.changes(rewrite)
	for _, change := range append(removals, additions...) {
		if err := a.writeKey(ctx, change); err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: %w", err)
		}
	}
	if !a.indexed || rewrite {
		if err := a.writeIndex(ctx); err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: %w", err)
		}
	}
	a.confirm(ctx, names.notifications)
	applied := make([]*uint64, len(a.projects))
	for i, project := range a.projects {
		visibilities[i], applied[i] = a.standing[project].line(visibilities[i])
	}
	lines := make([]listenerwire.CatchupPassProject, 0, len(a.projects))
	for i, project := range a.projects {
		line := listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded}
		if visibility := visibilities[i]; visibility.Visibility != native.ProjectVisibilityUnknown {
			line.Visibility, line.VisibilityRevision = visibility.Visibility, &visibility.Revision
		}
		if !read[project] {
			line.Outcome = listenerwire.CatchupPassFailed
			if last := a.standing[project].lastPass; last > 0 {
				line.LastSucceededSeq = &last
			}
		}
		line.FanoutAppliedRevision = applied[i]
		lines = append(lines, line)
	}
	if err := a.storeFloors(ctx); err != nil {
		return fmt.Errorf("store: partition 0's authority pass is discarded: its visibility floors: %w", err)
	}
	seq, err := a.storePass(ctx, listenerwire.CatchupPassRecord{
		AuthorityIndexSeq: a.index, Projects: lines,
		ControlStreamID: names.control, NotificationsStreamID: names.notifications, CoveredSeq: names.coveredSeq, CoveredAt: names.coveredAt,
	})
	if err != nil {
		return fmt.Errorf("store: partition 0's authority pass is discarded: its pass record: %w", err)
	}
	for project := range read {
		a.standing[project].lastPass = seq
	}
	if a.cfg.Partitions > 0 {
		for _, line := range lines {
			if line.VisibilityRevision != nil {
				a.standing[line.Project].stored(seq, *line.VisibilityRevision)
			}
		}
	}
	if rewrite {
		a.rewrittenAt = started
	}
	return nil
}

// TakeOver takes over the writer's lead in its term (takeOverLocked) where it has not yet, as its
// owner's activation does before the partition's first decision, so no source is decided while
// ENVOY_CONTROL holds a pass ENVOY_NOTIFICATIONS lacks. A stopped owner takes nothing over and
// answers its stop.
func (a *AuthorityWriter) TakeOver(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.owner.Err(); err != nil {
		return err
	}
	if a.led {
		return nil
	}
	return a.takeOverLocked(ctx)
}

// prove takes the writer's standing for its term (AuthorityWriter): it stores a validation record
// on the subject of each key its standing's repositories name, of each key its sets in force name,
// and of each key the newest authority index at the stream's leader lists (validate), and takes as
// each key's sets in force, and as its index entry, the last record of the key's chain at or before
// the message that validation record proved the subject's last, reached past every validation
// record, and from a race write past its subject's last real message before it (chainReader.past).
// A key whose chain reaches no record, or whose last record lists no repository, has no set and
// no entry. Each project's repositories are then those the proved sets name it in, and a project
// whose written line the writer does not know takes the newest it finds (readLines). A
// message the walk needs that the stream does not hold and nothing proves aged out is the proof's
// error, and the writer takes nothing of it.
func (a *AuthorityWriter) prove(ctx context.Context) error {
	keys := map[string]bool{}
	for _, standing := range a.standing {
		for _, repository := range standing.repositories {
			if key, err := keyOf(repository); err == nil {
				keys[key] = true
			}
		}
	}
	for key := range a.inForce {
		keys[key] = true
	}
	newest, found, err := newestOrNone(ctx, a.owner.h.client, a.owner.h.api.Unreadable, bus.Stream, native.AuthorityIndexSubject)
	switch {
	case err != nil:
		return fmt.Errorf("read the newest authority index: %w", err)
	case found:
		index, err := listenerwire.DecodeCatchup[listenerwire.CatchupAuthorityIndex](newest.Data)
		if err != nil {
			return fmt.Errorf("the newest authority index at %d: %w", newest.Sequence, err)
		}
		for _, key := range index.Keys {
			keys[key.Key] = true
		}
	}
	c, err := newChainReader(ctx, a.owner, "")
	if err != nil {
		return err
	}
	inForce, entries := map[string]keySets{}, map[string]uint64{}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		last, err := a.validate(ctx, native.AuthorityRecordPrefix+key)
		if err != nil {
			return err
		}
		if last == nil {
			continue
		}
		c.keep(*last)
		seq, rec, err := c.keyBack(ctx, key, last.Sequence, last.Time, last.Sequence)
		if err != nil {
			return err
		}
		if seq == 0 || len(rec.Repositories) == 0 {
			continue
		}
		sets := keySets{}
		for _, repository := range rec.Repositories {
			sets[protocol.AuthorityRepository(repository.Owner, repository.Repo)] = repository.Projects
		}
		inForce[key], entries[key] = sets, seq
	}
	for _, project := range a.projects {
		var repositories []string
		for _, sets := range inForce {
			for repository, set := range sets {
				if slices.Contains(set, project) {
					repositories = append(repositories, repository)
				}
			}
		}
		slices.Sort(repositories)
		a.standing[project].repositories = repositories
	}
	if err := a.readLines(ctx, c); err != nil {
		return err
	}
	a.inForce, a.entries, a.indexed, a.proved = inForce, entries, false, true
	return nil
}

// take reads answer, project's repositories as Cipher answered them, as the project's new answer:
// each repository as its key's record names it (protocol.AuthorityRepository), each once and in
// ascending order. An answer that names a repository with no authority key, one no record can name
// or one a project's authority state cannot hold, or whose authority state would pass its bound, is
// refused, counted under the project for the bound, and the project's last answer stands.
func (a *AuthorityWriter) take(project string, answer []string) ([]string, error) {
	repositories := make([]string, 0, len(answer))
	for _, repository := range answer {
		owner, name, ok := strings.Cut(repository, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("Cipher's answer names %q, which is no owner/name", repository)
		}
		if _, err := native.RepositoryAuthoritySubject(owner, name); err != nil {
			return nil, fmt.Errorf("Cipher's answer names %s, which has no authority key: %w", repository, err)
		}
		owner, name = strings.ToLower(owner), strings.ToLower(name)
		named := listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: owner, Repo: name, Projects: []string{project}}}}
		if _, err := listenerwire.EncodeCatchup(named); err != nil {
			return nil, fmt.Errorf("Cipher's answer names %s, which no record can name: %w", repository, err)
		}
		held := listenerwire.FanoutAuthorityState{Project: project, Keys: []string{protocol.AuthorityRepository(owner, name)}}
		if _, err := listenerwire.EncodeFanout(held); err != nil {
			return nil, fmt.Errorf("Cipher's answer names %s, which a project's authority state cannot hold: %w", repository, err)
		}
		repositories = append(repositories, protocol.AuthorityRepository(owner, name))
	}
	slices.Sort(repositories)
	repositories = slices.Compact(repositories)
	if err := authorityStateFits(project, repositories); err != nil {
		a.refusalsMu.Lock()
		a.refusals[project]++
		a.refusalsMu.Unlock()
		return nil, fmt.Errorf("the project's authority state cannot be stored, so its last stored authority stands: %w", err)
	}
	return repositories, nil
}

// admit takes each project's new answer of answers as its standing, so the index never lists more
// than listenerwire.CatchupAuthorityIndexKeysMax keys, counting every set in force, a failed
// project's among them, and a key two projects name once. It takes the removals of every answer
// first, which only narrow who sees a repository, and then each answer's added repositories, in
// byte order of the project, judged by the keys the standing then names. A project whose additions
// would take the index past the bound keeps what its old standing and its answer share: its read
// succeeded, so that set is fresh, and only its added repositories are withheld from its contexts.
// The refusal is counted under the project (IndexRefusals) and reported with the count of keys its
// additions would add.
func (a *AuthorityWriter) admit(answers map[string][]string) {
	for project, repositories := range answers {
		a.standing[project].repositories = intersect(a.standing[project].repositories, repositories)
	}
	for _, project := range slices.Sorted(maps.Keys(answers)) {
		keys := a.standingKeys()
		added := 0
		for _, repository := range answers[project] {
			if key, err := keyOf(repository); err == nil && !keys[key] {
				keys[key] = true
				added++
			}
		}
		if len(keys) > listenerwire.CatchupAuthorityIndexKeysMax {
			a.refusalsMu.Lock()
			a.indexRefusals[project]++
			a.refusalsMu.Unlock()
			a.owner.log.Warn("partition 0's authority index would list more keys than its bound: the project's added repositories are refused, and its answer's other repositories stand",
				"project", project, "added_keys", added, "bound", listenerwire.CatchupAuthorityIndexKeysMax)
			continue
		}
		a.standing[project].repositories = answers[project]
	}
}

// standingKeys is each key the projects' standing repositories name: the keys the next index
// lists.
func (a *AuthorityWriter) standingKeys() map[string]bool {
	keys := map[string]bool{}
	for _, standing := range a.standing {
		for _, repository := range standing.repositories {
			if key, err := keyOf(repository); err == nil {
				keys[key] = true
			}
		}
	}
	return keys
}

// widestPassAt is a stored time of the widest encoding a FanoutAuthorityState's pass_at and
// pass_visibility_at take: every digit of its nanoseconds written.
var widestPassAt = time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)

// authorityStateFits refuses repositories, a project's repositories sorted and each once, where the
// project's authority state with every one of them, the widest last pass, the widest visibility in
// force and the widest visibility floor would pass listenerwire.FanoutAuthorityStateMaxBytes. A
// partition's state of the project holds at most those repositories: a repository's set names the
// project only where the project's answer names it.
func authorityStateFits(project string, repositories []string) error {
	widestSeq := uint64(native.JSONSequenceMax)
	_, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{
		Project: project, Keys: repositories, PassSeq: &widestSeq, PassAt: widestPassAt,
		PassVisibility: listenerwire.FanoutProjectVisibilityPrivate, PassVisibilityRevision: &widestSeq, PassVisibilityAt: widestPassAt,
		FloorVisibility: listenerwire.FanoutProjectVisibilityPrivate, FloorRevision: &widestSeq, EmptiedRevision: &widestSeq,
	})
	return err
}

// authorityChange is one key's record a pass owes: the key and its new sets, empty for no set.
type authorityChange struct {
	key  string
	sets keySets
}

// changes are the key records a pass owes, removals first: each key whose sets only lose projects
// among removals, and each key whose sets only gain them among additions; a key whose sets both lose
// and gain projects is written twice, first with the projects each repository's old and new sets
// share and then with its new sets, so a project's repositories never hold more than one answer's
// at once. Where rewrite holds, every key with sets in force that did not change is among the
// additions too. Keys are in ascending order within each.
func (a *AuthorityWriter) changes(rewrite bool) (removals, additions []authorityChange) {
	wanted := a.sets()
	keys := slices.Collect(maps.Keys(wanted))
	for key := range a.inForce {
		if _, ok := wanted[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		before, after := a.inForce[key], wanted[key]
		if before.equal(after) {
			if rewrite && len(after) > 0 {
				additions = append(additions, authorityChange{key, after})
			}
			continue
		}
		kept := before.intersect(after)
		switch lost, gained := !kept.equal(before), !kept.equal(after); {
		case lost && gained:
			removals = append(removals, authorityChange{key, kept})
			additions = append(additions, authorityChange{key, after})
		case lost:
			removals = append(removals, authorityChange{key, after})
		default:
			additions = append(additions, authorityChange{key, after})
		}
	}
	return removals, additions
}

// sets is each key's sets as the projects' standing authority gives them, with no empty set: each
// repository's projects whose repositories in force name it, in ascending order.
func (a *AuthorityWriter) sets() map[string]keySets {
	out := map[string]keySets{}
	for _, project := range a.projects {
		for _, repository := range a.standing[project].repositories {
			key, err := keyOf(repository)
			if err != nil {
				continue
			}
			if out[key] == nil {
				out[key] = keySets{}
			}
			out[key][repository] = append(out[key][repository], project)
		}
	}
	return out
}

// intersect is the projects both a and b hold, each in ascending order; never nil.
func intersect(a, b []string) []string {
	out := []string{}
	for _, project := range a {
		if _, found := slices.BinarySearch(b, project); found {
			out = append(out, project)
		}
	}
	return out
}

// keyRecordOf is a key's record of sets, naming predecessor: each repository in ascending order.
func keyRecordOf(predecessor uint64, sets keySets) listenerwire.CatchupRepositoryAuthorityRecord {
	rec := listenerwire.CatchupRepositoryAuthorityRecord{PredecessorSeq: predecessor, Repositories: []listenerwire.CatchupAuthorityRepository{}}
	for _, repository := range slices.Sorted(maps.Keys(sets)) {
		owner, name, _ := strings.Cut(repository, ".")
		rec.Repositories = append(rec.Repositories, listenerwire.CatchupAuthorityRepository{Owner: owner, Repo: name, Projects: sets[repository]})
	}
	return rec
}

// writeKey stores change's record on its key's subject (writeChained), and takes its sets as the
// key's in force and the record as the key's index entry, none for no set.
func (a *AuthorityWriter) writeKey(ctx context.Context, change authorityChange) error {
	seq, err := a.writeChained(ctx, native.AuthorityRecordPrefix+change.key, func(predecessor uint64) ([]byte, error) {
		return listenerwire.EncodeCatchup(keyRecordOf(predecessor, change.sets))
	})
	if err != nil {
		return fmt.Errorf("the record of %s: %w", change.key, err)
	}
	if len(change.sets) == 0 {
		delete(a.inForce, change.key)
		delete(a.entries, change.key)
	} else {
		a.inForce[change.key], a.entries[change.key] = change.sets, seq
	}
	a.indexed = false
	return nil
}

// writeIndex stores the authority index of the writer's entries, each key in ascending order (write),
// which the pass record after it names.
func (a *AuthorityWriter) writeIndex(ctx context.Context) error {
	index := listenerwire.CatchupAuthorityIndex{Keys: make([]listenerwire.CatchupAuthorityIndexKey, 0, len(a.entries))}
	for _, key := range slices.Sorted(maps.Keys(a.entries)) {
		index.Keys = append(index.Keys, listenerwire.CatchupAuthorityIndexKey{Key: key, Seq: a.entries[key]})
	}
	body, err := listenerwire.EncodeCatchup(index)
	if err != nil {
		return fmt.Errorf("the authority index: %w", err)
	}
	seq, err := a.write(ctx, native.AuthorityIndexSubject, body)
	if err != nil {
		return err
	}
	a.index, a.indexed = seq, true
	return nil
}

// writeChained stores on subject, a key's subject or the pass subject, the record encode makes
// naming the subject's tip as its predecessor (write), storing a validation record first where the
// writer's term holds no tip there (validate), after which the test hook AfterValidation runs.
func (a *AuthorityWriter) writeChained(ctx context.Context, subject string, encode func(predecessor uint64) ([]byte, error)) (uint64, error) {
	if _, ok := a.tips[subject]; !ok {
		if _, err := a.validate(ctx, subject); err != nil {
			return 0, err
		}
		if hook := a.cfg.AfterValidation; hook != nil {
			if err := hook(ctx, subject, a.tips[subject]); err != nil {
				return 0, err
			}
		}
	}
	body, err := encode(a.tips[subject])
	if err != nil {
		return 0, err
	}
	return a.write(ctx, subject, body)
}

// validate stores a validation record on subject (Owner.storeValidation), expecting the last
// message the stream's leader answers there, at Q, 0 for none, and answers that message, nil for
// none: once the validation record is stored and its claim holds (proves), Q is proved the
// subject's last, and the validation record is the subject's tip. The tip is read by the guard's
// reader rule (readLast), so a subject the leader lists and cannot read stores no validation record
// and answers ErrKeyUnavailable. A record whose claim does not hold is a race write: the writer
// reads the subject's last message again and stores another. A store the expectation refuses, or
// one answered as a duplicate, proves nothing by itself: the writer reads again, and where the
// subject's last message is a validation record expecting the refused store's Q whose claim holds,
// a wrong last sequence (JetStream 10071 or 10164) answered a store the stream made, or another
// writer proved the same Q, and that record is the tip. Otherwise the read of the tip was stale,
// and the writer stores again, maxAttempts times in all, then answers ErrUndecided, which discards
// the pass.
func (a *AuthorityWriter) validate(ctx context.Context, subject string) (*bus.SubjectMessage, error) {
	return a.validateFrom(ctx, subject, nil)
}

// validateFrom is validate whose first store expects first, the subject's last message as a read
// by the guard's reader rule just made answered it, nil for none, in place of a read of its own; a
// stale first is refused by the store's expectation, and the next attempt reads again.
func (a *AuthorityWriter) validateFrom(ctx context.Context, subject string, first *tipRead) (*bus.SubjectMessage, error) {
	var refused bool
	var refusedLast *bus.SubjectMessage
	var refusedExpected uint64
	for range maxAttempts {
		var msg bus.SubjectMessage
		var found bool
		var err error
		if first != nil {
			msg, found, first = first.msg, first.found, nil
		} else if msg, found, err = readLast(ctx, a.owner.h, a.owner.log, bus.Stream, subject, subject); err != nil {
			return nil, fmt.Errorf("read the last message on %s for its validation record: %w", subject, err)
		}
		if found && refused && validates(msg, refusedExpected) {
			proved, err := a.proves(ctx, subject, msg.Sequence, refusedExpected)
			if err != nil {
				return nil, err
			}
			if proved {
				a.tips[subject] = msg.Sequence
				return refusedLast, nil
			}
		}
		var last *bus.SubjectMessage
		var expected uint64
		if found {
			last, expected = &msg, msg.Sequence
		}
		seq, err := a.owner.storeValidation(ctx, bus.Stream, subject, expected)
		if refused = errors.Is(err, errValidationRefused); refused {
			refusedLast, refusedExpected = last, expected
			continue
		}
		if err != nil {
			return nil, err
		}
		proved, err := a.proves(ctx, subject, seq, expected)
		if err != nil {
			return nil, err
		}
		if proved {
			a.tips[subject] = seq
			return last, nil
		}
	}
	return nil, fmt.Errorf("%w: the validation record on %s proved no tip in %d attempts", ErrUndecided, subject, maxAttempts)
}

// proves reports whether the validation record at seq on subject, which expects expected, proves
// its claim (ValidationClaims): one that expects a message where the stream denies deletes,
// purges and per-message TTLs, and one that expects 0 where its subject holds no message before it.
func (a *AuthorityWriter) proves(ctx context.Context, subject string, seq, expected uint64) (bool, error) {
	next, err := a.owner.cfg.ValidationClaims.next(ctx, a.owner.h.client, a.owner.h.api.Unreadable, "", subject, seq, expected)
	return next == expected, err
}

// validates reports whether msg is a validation record (Owner.storeValidation) expecting expected.
func validates(msg bus.SubjectMessage, expected uint64) bool {
	header := nats.Header(msg.Header)
	return header.Get(listenerwire.CatchupAuthorityValidationHeader) == native.FormatSequence(expected) &&
		header.Get(jetstream.ExpectedLastSubjSeqHeader) == strconv.FormatUint(expected, 10)
}

// errValidationRefused is a validation record's store whose answer proves no tip: a refusal of its
// expectation, or a duplicate answer.
var errValidationRefused = errors.New("store: the validation record's store proves no tip")

// storeValidation stores a validation record on subject in stream, ENVOY_NOTIFICATIONS or
// ENVOY_CONTROL: an empty body whose one listenerwire.CatchupAuthorityValidationHeader value is
// expected (native.FormatSequence), conditional on the subject's own last sequence being expected
// and on no fence, and carrying no Nats-Msg-Id. It answers the sequence the stream stored it at. A
// refused expectation and a duplicate answer, which names no store of this publish, are
// errValidationRefused. A publish with no answer within its wait stops the owner (ErrUnanswered),
// as a control record's does (fencedControl). A stopped owner stores nothing and answers its stop.
func (o *Owner) storeValidation(ctx context.Context, stream, subject string, expected uint64) (uint64, error) {
	if err := o.Err(); err != nil {
		return 0, err
	}
	if err := o.h.mayServe(ctx); err != nil {
		return 0, err
	}
	header := nats.Header{
		jetstream.ExpectedStreamHeader:                {stream},
		jetstream.ExpectedLastSubjSeqHeader:           {strconv.FormatUint(expected, 10)},
		listenerwire.CatchupAuthorityValidationHeader: {native.FormatSequence(expected)},
	}
	write, cancel := context.WithTimeout(ctx, takeoverRequestWait)
	defer cancel()
	ack, err := o.h.js.PublishMsg(write, &nats.Msg{Subject: subject, Header: header})
	var refused *jetstream.APIError
	switch {
	case errors.As(err, &refused) && (refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant):
		return 0, fmt.Errorf("%w: %s's last sequence is no longer %d: %w", errValidationRefused, subject, expected, err)
	case timedOut(err):
		return 0, o.stop(ErrUnanswered, fmt.Errorf("store the validation record on %s: %w", subject, err))
	case err != nil:
		return 0, fmt.Errorf("store the validation record on %s: %w", subject, bus.Reconnecting(err))
	case ack.Stream != stream:
		return 0, fmt.Errorf("the validation record on %s was stored in %s, not %s", subject, ack.Stream, stream)
	case ack.Duplicate:
		return 0, fmt.Errorf("%w: answered as a duplicate at %d", errValidationRefused, ack.Sequence)
	}
	return ack.Sequence, nil
}

// write stores body on subject in ENVOY_NOTIFICATIONS, a control record of the owner's under its
// copy fence (fencedWrite, as a write of a pass), once it has read what a writer hold may have
// changed (readNamesAfterHold), and answers the sequence it is stored at, which becomes the
// subject's tip. A write the stream refuses is its error, and a refusal by the copy fence stops the
// owner, but for one fencedWrite answers ErrWriteUnavailable, which is its error too, and so is a
// send nats.go refused while it reconnects, which stored nothing. A write of a pass, its key
// records, its index and the pass record itself, whose answer does not come stops the owner
// (ErrUnanswered), and so does one answered as a wrong last sequence while the copy fence
// holds the owner's version: it may have stored, and the replica that takes the partition over
// proves each chain from its tips before it writes, so no pass write is read back or sent again.
func (a *AuthorityWriter) write(ctx context.Context, subject string, body []byte) (uint64, error) {
	if err := a.readNamesAfterHold(ctx); err != nil {
		return 0, err
	}
	fence, sent, seq, err := a.owner.fencedWrite(ctx, a.owner.copyFenceLocked, subject, body, true)
	if !sent {
		return 0, err
	}
	var refusal *jetstream.APIError
	switch {
	case err == nil:
		a.tips[subject] = seq
		return seq, nil
	case errors.Is(err, ErrWriteUnavailable):
		return 0, fmt.Errorf("the record on %s under the copy fence at %d: %w", subject, fence.Seq, err)
	case errors.As(err, &refusal):
		return 0, fmt.Errorf("the record on %s under the copy fence at %d was refused: %w", subject, fence.Seq, err)
	case storedNothing(err):
		return 0, fmt.Errorf("the record on %s under the copy fence at %d was not stored: %w", subject, fence.Seq, err)
	}
	return 0, a.owner.stop(ErrUnanswered, fmt.Errorf("the record on %s under the copy fence at %d: %w", subject, fence.Seq, err))
}

// fencedControl makes one attempt at a retirement request, a control record of the owner's in
// ENVOY_NOTIFICATIONS that is no write of a pass, conditional on the owner's copy fence as the
// owner key records it (fencedWrite).
func (o *Owner) fencedControl(ctx context.Context, subject string, body []byte) (Fence, bool, uint64, error) {
	return o.fencedWrite(ctx, o.copyFenceLocked, subject, body, false)
}

// copyFenceLocked is the owner's copy fence, which its caller holds o.fences to read.
func (o *Owner) copyFenceLocked() Fence {
	f := copyFenceOf(o.cfg.Partition)
	f.Seq = o.record.CopyFenceSeq
	return f
}

// controlFenceLocked is partition 0's owner's control fence, which its caller holds o.fences to read.
func (o *Owner) controlFenceLocked() Fence {
	f := controlFenceOf(o.cfg.Partition)
	if o.record.ControlFenceSeq != nil {
		f.Seq = *o.record.ControlFenceSeq
	}
	return f
}

// fencedWrite makes one attempt at a write of the owner's on subject, conditional on the fence
// fenceLocked reads as the owner key records it, the copy fence for a control record in
// ENVOY_NOTIFICATIONS or partition 0's control fence for a pass copy in ENVOY_CONTROL, and carrying
// no Nats-Msg-Id (bus.Client.PublishIfLastSubjectSequence). It reads the fence and writes holding
// the owner's fence lock shared, so the owner's own refresh (RefreshFences) never moves the fence
// in between, and answers the fence the attempt named, whether it sent the write, the sequence the
// write is stored at, and the publication's error. A stopped owner sends nothing and answers its
// stop, and so does one whose replica's clock skew holds its writes (ClockSkew.Held), which answers
// the hold.
//
// A refusal by the fence, a wrong last sequence (JetStream 10071 or 10164), does not prove that
// another writer moved the fence, so the owner reads the fence's subject at its stream's leader
// (bus.ReadSubjectMessage) before it acts. Another version there, or none, stops the owner
// (ErrFenceRefused): a later term's version or a restore replaced the owner's, so no write the
// fence guards may follow. The owner's own version leaves the write's outcome unknown, the answer
// of an earlier attempt that the stream stored being lost: a write of a pass (ofPass), its key
// records, its index, its copy and the pass record, stops the owner (ErrUnanswered), since the next
// owner proves each chain and no write of a pass is sent again; any other write is sent again,
// maxAttempts sends in all, and past them, or where the read cannot decide, the attempt answers
// ErrWriteUnavailable with the owner running.
func (o *Owner) fencedWrite(ctx context.Context, fenceLocked func() Fence, subject string, body []byte, ofPass bool) (Fence, bool, uint64, error) {
	o.fences.RLock()
	defer o.fences.RUnlock()
	if stop := o.stopped.Load(); stop != nil {
		return Fence{}, false, 0, stop
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return Fence{}, false, 0, err
	}
	fence := fenceLocked()
	for attempt := 1; ; attempt++ {
		if err := o.h.mayServe(ctx); err != nil {
			return Fence{}, false, 0, err
		}
		seq, err := o.h.client.PublishIfLastSubjectSequence(ctx, fence.Stream, bus.SubjectWrite{Subject: subject, Data: body}, fence.Subject, fence.Seq)
		if !errors.Is(err, bus.ErrWrongLastSequence) {
			return fence, true, seq, err
		}
		read, readErr := readGuarded(ctx, o.h.api, fence.Stream, fence.Subject)
		switch {
		case errors.Is(readErr, bus.ErrUnreadableSubject):
			return fence, true, 0, fmt.Errorf("store: %w: %w", ErrWriteUnavailable, keyUnavailable(o.log, fence.Stream, fence.Subject, readErr))
		case readErr != nil:
			return fence, true, 0, fmt.Errorf("store: %w: the stream answered %w, and the fence's read failed: %w", ErrWriteUnavailable, err, readErr)
		case !o.holdsCopyFenceLocked(read, fence):
			return fence, true, 0, o.stop(ErrFenceRefused, err)
		case ofPass:
			return fence, true, 0, o.stop(ErrUnanswered, fmt.Errorf("the write of a pass on %s was answered %v while %s held the owner's version at %d, so it may be stored", subject, err, fence.Subject, fence.Seq))
		case attempt == maxAttempts:
			return fence, true, 0, fmt.Errorf("store: %w: the stream answered %d sends as a wrong last sequence while %s held the owner's version at %d: %w", ErrWriteUnavailable, maxAttempts, fence.Subject, fence.Seq, err)
		}
	}
}

// holdsCopyFenceLocked reports whether read, f's subject read at its stream's leader, is the
// owner's own version of f at f.Seq.
func (o *Owner) holdsCopyFenceLocked(read bus.SubjectMessageRead, f Fence) bool {
	if !read.Read.Listed || read.Read.Marker || read.Read.Seq != f.Seq {
		return false
	}
	version, err := versionOf(f, read.Message)
	return err == nil && version.fence.Term == o.term && version.fence.Holder == o.cfg.Holder
}

// sleep waits retryEvery on the owner's clock, or until ctx ends or the owner stops, and answers
// the owner's stop, or ctx's error, where either ends it first.
func (o *Owner) sleep(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(o.ctx, cancel)()
	err := o.clock.Sleep(ctx, retryEvery)
	if stop := o.Err(); stop != nil {
		return stop
	}
	return err
}

// readEach reads every project's answer, and beside it the project's visibility, each on its own
// and at most authorityReadsAtOnce projects at once, and returns once every read has ended: each
// project's repositories and error, and its visibility (readVisibility), in a.projects' order.
func (a *AuthorityWriter) readEach(ctx context.Context) ([][]string, []error, []protocol.ProjectVisibility) {
	answers := make([][]string, len(a.projects))
	errs := make([]error, len(a.projects))
	visibilities := make([]protocol.ProjectVisibility, len(a.projects))
	slots := make(chan struct{}, authorityReadsAtOnce)
	var reads sync.WaitGroup
	for i, project := range a.projects {
		reads.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			var visibility sync.WaitGroup
			visibility.Go(func() { visibilities[i] = a.readVisibility(ctx, project) })
			answers[i], errs[i] = a.read(ctx, project)
			visibility.Wait()
		})
	}
	reads.Wait()
	return answers, errs, visibilities
}

// readVisibility reads project's visibility from Dispatch's project record
// (AuthorityConfig.Visibility), bounded by the writer's ReadTimeout. A read that fails or reaches its
// bound fails that project's visibility alone: it is reported, and answers the zero
// ProjectVisibility, so the project's line of the pass names no visibility and no revision. A read
// Dispatch answered 503 VISIBILITY_NOT_READY is made once more after its Retry-After, where that is
// at most 2 s and ends before both the read's bound and the pass's due time; a second such answer
// fails it as any failed read.
func (a *AuthorityWriter) readVisibility(ctx context.Context, project string) protocol.ProjectVisibility {
	end := a.owner.clock.Now().Add(a.readTimeout)
	ctx, cancel := a.owner.clock.WithTimeout(ctx, a.readTimeout)
	defer cancel()
	visibility, err := a.cfg.Visibility.Visibility(ctx, project)
	var notReady *visibilityNotReady
	if errors.As(err, &notReady) && notReady.wait <= visibilityNotReadyWait {
		if again := a.owner.clock.Now().Add(notReady.wait); again.Before(end) && again.Before(a.passDue) {
			if err = a.owner.clock.Sleep(ctx, notReady.wait); err == nil {
				visibility, err = a.cfg.Visibility.Visibility(ctx, project)
			}
		}
	}
	if err != nil {
		a.owner.log.Warn("partition 0's authority pass could not read a project's visibility; the pass names none for it",
			"project", project, "error", err)
		return protocol.ProjectVisibility{}
	}
	return visibility
}

func (a *AuthorityWriter) read(ctx context.Context, project string) ([]string, error) {
	bearer, err := a.cfg.CipherAccount.Read()
	if err != nil {
		return nil, fmt.Errorf("read fan-out's own account: %w", err)
	}
	ctx, cancel := a.owner.clock.WithTimeout(ctx, a.readTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.CipherURL+projectRepositoriesPath+"?project="+url.QueryEscape(project), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	for {
		response, err := a.client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("ask Cipher: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, cipherAnswerMaxBytes+1))
		response.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read Cipher's answer: %w", err)
		}
		if response.StatusCode != http.StatusOK {
			excerpt := bytes.TrimSpace(body)
			if len(excerpt) > cipherErrorExcerpt {
				excerpt = excerpt[:cipherErrorExcerpt]
			}
			refused := fmt.Errorf("Cipher answered %d: %s", response.StatusCode, excerpt)
			if response.StatusCode == http.StatusServiceUnavailable {
				if wait, _ := serverwait.Read(response.Header, a.owner.clock.Now()); wait > 0 {
					if err := a.owner.clock.Sleep(ctx, wait); err != nil {
						return nil, fmt.Errorf("%w; waiting to ask Cipher again: %w", refused, err)
					}
					continue
				}
			}
			return nil, refused
		}
		if len(body) > cipherAnswerMaxBytes {
			return nil, fmt.Errorf("Cipher's answer is longer than %d bytes", cipherAnswerMaxBytes)
		}
		var answer wire.ProjectRepositoriesResponse
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, fmt.Errorf("decode Cipher's answer: %w", err)
		}
		if answer.Project != project || answer.Repositories == nil {
			return nil, fmt.Errorf("Cipher answered for project %q with repositories %v, not a list for %s", answer.Project, answer.Repositories, project)
		}
		return answer.Repositories, nil
	}
}
