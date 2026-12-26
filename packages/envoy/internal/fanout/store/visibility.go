package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// membershipPath is the start of Dispatch's membership answer of a project,
	// <membershipPath><KEY>/membership, which with no person asked gives the project's visibility.
	membershipPath = "/api/v1/projects/"
	// dispatchAnswerMaxBytes bounds the body of one of Dispatch's membership answers, a handful of
	// short fields and the project's Slack channel ids: a longer one is no answer.
	dispatchAnswerMaxBytes = 64 << 10
	// dispatchErrorExcerpt bounds how much of a refused answer's body an error quotes.
	dispatchErrorExcerpt = 512
)

// VisibilityReader reads a project's visibility from Dispatch's project record, for the project's
// line of each pass record of partition 0's authority writer (AuthorityConfig.Visibility). A read
// that fails answers its error, which the writer takes as a line that names no visibility.
type VisibilityReader interface {
	Visibility(ctx context.Context, project string) (protocol.ProjectVisibility, error)
}

const (
	visibilityNotReadyCode = "VISIBILITY_NOT_READY"
	visibilityNotReadyWait = 2 * time.Second
)

type visibilityNotReady struct {
	wait time.Duration
	err  error
}

func (e *visibilityNotReady) Error() string { return e.err.Error() }

func (e *visibilityNotReady) Unwrap() error { return e.err }

// DispatchVisibility reads each project's visibility from Dispatch's project record
// (VisibilityReader): Dispatch's membership answer, GET /api/v1/projects/{key}/membership
// asked with no person, which Dispatch serves to an account DISPATCH_ACCESS_ACCOUNTS lists,
// presenting fan-out's own Dispatch account as its bearer. Its caller bounds each read through its
// context.
type DispatchVisibility struct {
	baseURL string
	account ciphertoken.Account
	client  *http.Client
}

// NewDispatchVisibility reads Dispatch at baseURL as account, fan-out's projected ServiceAccount
// token, through client; a nil client is one with a transport of its own.
func NewDispatchVisibility(baseURL string, account ciphertoken.Account, client *http.Client) *DispatchVisibility {
	if client == nil {
		client = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	}
	return &DispatchVisibility{baseURL: baseURL, account: account, client: client}
}

// membershipAnswer is what DispatchVisibility reads of Dispatch's membership answer: the project
// it answers for, its visibility, whether its switch to private is closing, during which Dispatch
// keeps the visibility public, and the revision of the project record that set them.
type membershipAnswer struct {
	Project            string `json:"project"`
	Visibility         string `json:"visibility"`
	Closing            bool   `json:"closing"`
	VisibilityRevision uint64 `json:"visibility_revision"`
}

// Visibility answers project's visibility where Dispatch gave a whole answer about it: a 200 whose
// body is at most dispatchAnswerMaxBytes and decodes as a membership answer for that project that
// names a visibility. public is public unless its switch to private is closing; a closing project,
// private and any other word are private, since a reader that does not know a visibility takes it
// as private. A 503 VISIBILITY_NOT_READY with a Retry-After, which a starting Dispatch answers
// while it has not raised every project's visibility revision, states no visibility: it is an error
// that carries that wait, after which partition 0's authority pass reads the project again within
// its own time (AuthorityWriter). Every other outcome is its error.
func (d *DispatchVisibility) Visibility(ctx context.Context, project string) (protocol.ProjectVisibility, error) {
	bearer, err := d.account.Read()
	if err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("read fan-out's own Dispatch account: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+membershipPath+url.PathEscape(project)+"/membership", nil)
	if err != nil {
		return protocol.ProjectVisibility{}, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	response, err := d.client.Do(request)
	if err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("ask Dispatch: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, dispatchAnswerMaxBytes+1))
	if err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("read Dispatch's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		excerpt := bytes.TrimSpace(body)
		if len(excerpt) > dispatchErrorExcerpt {
			excerpt = excerpt[:dispatchErrorExcerpt]
		}
		refused := fmt.Errorf("Dispatch answered %d: %s", response.StatusCode, excerpt)
		var refusal struct {
			Code string `json:"code"`
		}
		if response.StatusCode == http.StatusServiceUnavailable && json.Unmarshal(body, &refusal) == nil && refusal.Code == visibilityNotReadyCode {
			if wait, _ := serverwait.Read(response.Header, time.Now()); wait > 0 {
				return protocol.ProjectVisibility{}, &visibilityNotReady{wait: wait, err: refused}
			}
		}
		return protocol.ProjectVisibility{}, refused
	}
	if len(body) > dispatchAnswerMaxBytes {
		return protocol.ProjectVisibility{}, fmt.Errorf("Dispatch's answer is longer than %d bytes", dispatchAnswerMaxBytes)
	}
	var answer membershipAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("decode Dispatch's answer: %w", err)
	}
	if answer.Project != project || answer.Visibility == "" {
		return protocol.ProjectVisibility{}, fmt.Errorf("Dispatch answered for project %q with visibility %q, not a visibility of %s", answer.Project, answer.Visibility, project)
	}
	read := protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate, Revision: answer.VisibilityRevision}
	if answer.Visibility == string(native.ProjectVisibilityPublic) {
		read.Visibility = native.ProjectVisibilityPublic
	}
	if answer.Closing {
		read.Visibility = native.ProjectVisibilityPrivate
	}
	return read, nil
}

// revisionAt is a revision of a project's line and the sequence of the first pass record that
// names it.
type revisionAt struct {
	revision, seq uint64
}

// line is the visibility the project's line of a pass names, answer being the project's visibility
// as Dispatch's membership answer gave it in the pass, unknown where its read failed, and the
// revision every partition applies beside it (fanout_applied_revision), nil for none: a line names
// the three together or none of them, as catch-up's decoder requires, and a failed read names none.
// An answer at or above the written line's revision, or one with no line written before, is
// written as it is and becomes the written line. A lower answer writes the written line again, but
// where the written line is public and the answer private, a closing project's among them: then
// the line names none, in that pass and in each later one, until Dispatch answers at or above the
// written line's revision, since catch-up takes a visibility only with its revision and no public
// line may stand that a revision of Dispatch's record made private.
func (p *projectAuthority) line(answer protocol.ProjectVisibility) (protocol.ProjectVisibility, *uint64) {
	switch {
	case answer.Visibility == native.ProjectVisibilityUnknown:
		return protocol.ProjectVisibility{}, nil
	case p.written.Visibility == native.ProjectVisibilityUnknown || answer.Revision >= p.written.Revision:
		p.written, p.emptied = answer, false
	case p.emptied:
		return protocol.ProjectVisibility{}, nil
	case p.written.Visibility == native.ProjectVisibilityPublic && answer.Visibility == native.ProjectVisibilityPrivate:
		p.emptied = true
		return protocol.ProjectVisibility{}, nil
	}
	if p.applied == nil {
		return p.written, nil
	}
	applied := *p.applied
	return p.written, &applied
}

// stored owes revision, which the pass record at seq names in the project's line, its confirmation
// (confirm), where it is above every revision the project's lines named before: a line's revision
// never falls, so the first record that names a revision is the one every partition must pass.
func (p *projectAuthority) stored(seq, revision uint64) {
	if p.applied != nil && revision <= *p.applied || len(p.pending) > 0 && revision <= p.pending[len(p.pending)-1].revision {
		return
	}
	p.pending = append(p.pending, revisionAt{revision: revision, seq: seq})
}

// confirm takes as each project's applied revision the highest its lines name among the writer's
// pass records at or below every partition's committed checkpoint under notifications, the identity
// of ENVOY_NOTIFICATIONS the pass names (lowestCheckpoint): a partition decides each source by the
// newest pass record before it, so once every partition's checkpoint is at or above a record, every
// partition applies its revisions. A read of the checkpoints that fails is reported and confirms
// nothing in this pass, and no applied revision falls.
func (a *AuthorityWriter) confirm(ctx context.Context, notifications string) {
	if a.cfg.Partitions == 0 {
		return
	}
	lowest, err := a.lowestCheckpoint(ctx, notifications)
	if err != nil {
		a.owner.log.Warn("partition 0's authority pass could not read every partition's checkpoint; it confirms no revision in this pass",
			"error", err)
		return
	}
	for _, standing := range a.standing {
		confirmed := 0
		for _, owed := range standing.pending {
			if owed.seq > lowest {
				break
			}
			revision := owed.revision
			standing.applied = &revision
			confirmed++
		}
		standing.pending = standing.pending[confirmed:]
	}
}

// lowestCheckpoint is the lowest source sequence among the committed checkpoints of each of the
// writer's partitions, each read at envoy_fanout's leader; 0 where a partition holds none under
// notifications.
func (a *AuthorityWriter) lowestCheckpoint(ctx context.Context, notifications string) (uint64, error) {
	lowest := uint64(math.MaxUint64)
	for partition := range a.cfg.Partitions {
		msg, err := a.owner.h.client.LastBySubject(ctx, stateStream, stateSubject(listenerwire.CheckpointKey(partition)))
		switch {
		case errors.Is(err, bus.ErrNoMessage):
			return 0, nil
		case err != nil:
			return 0, fmt.Errorf("read partition %d's checkpoint: %w", partition, err)
		}
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
		if err != nil {
			return 0, fmt.Errorf("partition %d's checkpoint at %d: %w", partition, msg.Sequence, err)
		}
		if checkpoint.SourceStreamID != notifications {
			return 0, nil
		}
		lowest = min(lowest, checkpoint.SourceSeq)
	}
	return lowest, nil
}

// readLines takes, for each project whose written line the writer does not know, the line of the
// newest trusted pass record that names its visibility, as its written line: the records the pass
// chain reaches back from ENVOY_NOTIFICATIONS' newest pass record, past validation records whose
// claims c checks and past race writes, as the takeover reads the chain (newestPassFrom). The
// newest record alone names no visibility of a project whose read failed in its pass. Where the
// record names c's identity of ENVOY_NOTIFICATIONS, the project's applied revision is the one the
// line names, so no later line names a lower one. A chain that ends, at its start or at a message
// proved aged out, leaves the projects it did not reach with no written line.
func (a *AuthorityWriter) readLines(ctx context.Context, c *chainReader) error {
	wanted := map[string]bool{}
	for project, standing := range a.standing {
		if standing.written.Visibility == native.ProjectVisibilityUnknown {
			wanted[project] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	last, found, err := newestOrNone(ctx, a.owner.h.client, a.owner.h.api.Unreadable, bus.Stream, native.AuthorityPassSubject)
	switch {
	case err != nil:
		return fmt.Errorf("read the last message on %s: %w", native.AuthorityPassSubject, err)
	case !found:
		return nil
	}
	newest, err := newestPassFrom(ctx, c, last)
	if err != nil || newest == nil {
		return err
	}
	take := func(rec listenerwire.CatchupPassRecord) bool {
		for _, line := range rec.Projects {
			if !wanted[line.Project] || line.VisibilityRevision == nil {
				continue
			}
			standing := a.standing[line.Project]
			standing.written = protocol.ProjectVisibility{Visibility: line.Visibility, Revision: *line.VisibilityRevision}
			if line.FanoutAppliedRevision != nil && rec.NotificationsStreamID == c.identity {
				applied := *line.FanoutAppliedRevision
				standing.applied = &applied
			}
			delete(wanted, line.Project)
		}
		return len(wanted) == 0
	}
	if take(newest.rec) {
		return nil
	}
	// passesBack hands stop only a pass record it has decoded.
	return c.passesBack(ctx, c.read[newest.seq], func(src protocol.Source) bool {
		link, err := passLink(src)
		return err == nil && take(link.Record)
	})
}

type floor struct {
	line    protocol.ProjectVisibility
	emptied bool
}

func (f floor) onto(state *listenerwire.FanoutAuthorityState) {
	revision := f.line.Revision
	state.FloorVisibility, state.FloorRevision, state.EmptiedRevision = listenerwire.FanoutProjectVisibility(f.line.Visibility), &revision, nil
	if f.emptied {
		emptied := revision
		state.EmptiedRevision = &emptied
	}
}

func (f floor) carriedBy(value []byte) ([]byte, error) {
	state, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](value)
	if err != nil {
		return nil, err
	}
	f.onto(&state)
	return listenerwire.EncodeFanout(state)
}

func (a *AuthorityWriter) storeFloors(ctx context.Context) error {
	floors := map[string]floor{}
	for project, standing := range a.standing {
		f := floor{line: standing.written, emptied: standing.emptied}
		if f.line.Visibility != native.ProjectVisibilityUnknown && f != standing.persisted {
			floors[project] = f
		}
	}
	if len(floors) == 0 {
		return nil
	}
	if err := a.owner.storeFloors(ctx, floors); err != nil {
		return err
	}
	for project, f := range floors {
		a.standing[project].persisted = f
	}
	return nil
}

// AuthorityKey is the key of envoy_fanout, authority.<partition>.<project>, that holds project's
// authority state as partition applied it (listenerwire.FanoutAuthorityState).
func AuthorityKey(partition uint32, project string) string {
	return "authority." + listenerwire.PartitionToken(partition) + "." + project
}

func (o *Owner) storeFloors(ctx context.Context, floors map[string]floor) error {
	o.writes.Lock()
	defer o.writes.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return err
	}
	entries := make([]batchEntry, 0, len(floors))
	for _, project := range slices.Sorted(maps.Keys(floors)) {
		key := AuthorityKey(o.cfg.Partition, project)
		state := listenerwire.FanoutAuthorityState{Project: project, Keys: []string{}}
		msg, found, err := newestOrNone(ctx, o.h.client, o.h.api.Unreadable, stateStream, stateSubject(key))
		switch {
		case err != nil:
			return fmt.Errorf("read %s: %w", key, err)
		case !found:
		case nats.Header(msg.Header).Get(kvOperationHeader) == "":
			if state, err = listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](msg.Data); err != nil {
				return fmt.Errorf("%s at %d: %w", key, msg.Sequence, err)
			}
		}
		floors[project].onto(&state)
		value, err := listenerwire.EncodeFanout(state)
		if err != nil {
			return err
		}
		entries = append(entries, batchEntry{key: key, value: value})
	}
	if err := o.commitOwnedLocked(ctx, "store partition 0's visibility floors", entries); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.floors == nil {
		o.floors = map[string]floor{}
	}
	for project, f := range floors {
		o.floors[AuthorityKey(o.cfg.Partition, project)] = f
	}
	return nil
}
