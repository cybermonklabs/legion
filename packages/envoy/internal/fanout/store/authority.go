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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Repository authority. Partition 0's owner reads, for each project of its required list, which
// repositories the project's issues resolve to, from Cipher's GET /v1/project-repositories
// (wire.ProjectRepositoriesResponse), and stores what it read in ENVOY_NOTIFICATIONS: a change
// record of each repository whose set changed, and then one pass record naming each project read
// and each failed (listenerwire's CatchupRepositoryAuthorityRecord and CatchupPassRecord), which
// every partition's protocol core applies at their sequences.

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
	// Projects is the required project list, each project once; required.
	Projects []string
	// CipherURL is Cipher's base URL, and CipherAccount the identity fan-out presents to it, the
	// projected ServiceAccount token an edge-listener entry of Cipher's BROKER_NATS_SERVICES that
	// lists every project of Projects names; both required.
	CipherURL     string
	CipherAccount ciphertoken.Account
	// HTTPClient sends the reads; nil is a client with a transport of its own.
	HTTPClient *http.Client
	// Stored is the last authority partition 0's owner stored for each project, the
	// FanoutAuthorityState of its key authority.0.<project> of envoy_fanout as the owner's
	// activation recovered it: the repositories whose set in force names the project
	// (protocol.AuthorityRepository) and its last successful pass. A project's stored repositories
	// stand until a read of the project in this activation succeeds; nil stores none.
	Stored map[string]listenerwire.FanoutAuthorityState
	// PassEvery is the pass interval, 0 for AuthorityPassEvery; RewriteEvery is the longest a
	// repository's set in force goes without a change record, 0 for protocol.AuthorityRewriteInterval;
	// and ReadTimeout bounds each read of Cipher, 0 for AuthorityReadTimeout.
	PassEvery, RewriteEvery, ReadTimeout time.Duration
}

// AuthorityWriter is partition 0's authority writer. Each pass reads every project of its list,
// each read on its own, at most authorityReadsAtOnce at once, each bounded by its ReadTimeout, and
// a read that fails or reaches its bound fails that project alone, whose last successful answer
// stands. A repository's set is the projects whose answer names it, and its change record names it
// by its owner and name in lower case (protocol.AuthorityRepository) on its key's authority subject
// (native.RepositoryAuthoritySubject), contracts.GithubRepositoryPrefix's tokens in lower case. So
// acme/a.b and acme/a_b, whose events share one subject and its key, each have a set of their own,
// and the protocol core decides each event by the set of the repository the event itself names.
//
// A pass then stores a change record of each repository whose set changed, those that only take
// projects out of a set first, each conditional on the owner's copy fence and carrying no
// Nats-Msg-Id (bus.Client.PublishIfLastSubjectSequence), and lastly one pass record naming each
// project read, each failed, and for a failed one the sequence of its newest successful pass. So no
// partition, applying the records at their sequences, holds a project's repositories of two answers
// together. The first pass of an activation, and each pass after the last rewrite stored half of
// RewriteEvery before, stores a change record of every repository with a set in force too, so a set
// in force is never older than RewriteEvery in the stream (protocol.AuthorityRewriteInterval).
//
// Each record is an ordinary write admitted through the owner's admission of ENVOY_NOTIFICATIONS
// (Config.Notifications), so at the stream's soft limit no record is stored. A write the admission
// or the stream refuses discards the whole pass: it stores nothing further and no pass record, and
// the next pass stores what is still owed; a refusal by the copy fence also stops the owner
// (ErrFenceRefused), as a refused retirement request does. A write whose acknowledgement does not
// come is read back: the writer reads its subject at the stream's leader, and takes the write as
// stored only where the newest message there is that record under the same copy fence, newer than
// any record of the writer's own on the subject, or stores it again.
//
// A project's answer that names a repository no change record can name is refused, as is one whose
// authority state, one project's repositories and its last pass as a partition stores them under
// authority.<partition>.<project> (listenerwire.FanoutAuthorityState), would pass
// listenerwire.FanoutAuthorityStateMaxBytes: the project keeps its last stored authority, the pass
// names the project failed, and a refusal for the bound is counted under the project
// (CapRefusals). listenerwire's codec takes a record's owner and name each as one subject token, so
// a repository whose name holds a dot, such as acme/a.b, is one no record can name. So the
// project's authority goes stale, and the protocol core withholds a GitHub source of it with
// repository_withheld once no pass naming it read was stored in its freshness window.
type AuthorityWriter struct {
	owner  *Owner
	cfg    AuthorityConfig
	client *http.Client
	// projects is cfg.Projects in ascending order.
	projects                             []string
	passEvery, rewriteEvery, readTimeout time.Duration

	mu sync.Mutex
	// standing is each project's authority as the writer knows it.
	standing map[string]*projectAuthority
	// inForce is each repository's set in force as the stream holds it, by what the writer recovered
	// and stored since.
	inForce map[string][]string
	// written is the sequence of the newest record the writer stored on each subject, which a
	// read-back after a lost acknowledgement must find a newer record than.
	written map[string]uint64
	// rewrittenAt is when the last pass that stored every set in force started; zero before one.
	rewrittenAt time.Time

	refusalsMu sync.Mutex
	refusals   map[string]uint64
}

// projectAuthority is one project's authority as the writer knows it: its last successful answer,
// or its stored repositories before one, and its newest successful pass.
type projectAuthority struct {
	// repositories are the project's repositories in force (protocol.AuthorityRepository), each once
	// and in ascending order: its last successful answer's in this activation, or its stored ones
	// before one.
	repositories []string
	// lastPass is the sequence of the newest pass record that names the project read, 0 for none.
	lastPass uint64
}

// AuthorityWriter is partition 0's authority writer (AuthorityWriter). An owner of another
// partition, and a configuration that names no project, names a project twice or names no Cipher,
// refuse it.
func (o *Owner) AuthorityWriter(cfg AuthorityConfig) (*AuthorityWriter, error) {
	if o.cfg.Partition != 0 {
		return nil, fmt.Errorf("store: partition %d's owner writes no authority: partition 0's does", o.cfg.Partition)
	}
	projects := slices.Sorted(slices.Values(cfg.Projects))
	switch {
	case len(projects) == 0:
		return nil, errors.New("store: the authority writer's configuration names no project")
	case len(slices.Compact(slices.Clone(projects))) != len(projects):
		return nil, fmt.Errorf("store: the authority writer's configuration names a project twice: %v", projects)
	case cfg.CipherURL == "" || cfg.CipherAccount == nil:
		return nil, errors.New("store: the authority writer's configuration names no Cipher URL or no account to present to it")
	case cfg.PassEvery < 0 || cfg.RewriteEvery < 0 || cfg.ReadTimeout < 0:
		return nil, errors.New("store: an authority writer's interval or read bound is negative")
	}
	a := &AuthorityWriter{
		owner:        o,
		cfg:          cfg,
		client:       cfg.HTTPClient,
		projects:     projects,
		passEvery:    cmp.Or(cfg.PassEvery, AuthorityPassEvery),
		rewriteEvery: cmp.Or(cfg.RewriteEvery, protocol.AuthorityRewriteInterval),
		readTimeout:  cmp.Or(cfg.ReadTimeout, AuthorityReadTimeout),
		standing:     make(map[string]*projectAuthority, len(projects)),
		inForce:      map[string][]string{},
		written:      map[string]uint64{},
		refusals:     map[string]uint64{},
	}
	if a.client == nil {
		a.client = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	}
	for _, project := range slices.Sorted(maps.Keys(cfg.Stored)) {
		for _, repository := range cfg.Stored[project].Keys {
			a.inForce[repository] = union(a.inForce[repository], []string{project})
		}
	}
	for _, project := range projects {
		standing := &projectAuthority{}
		if stored, ok := cfg.Stored[project]; ok {
			standing.repositories = slices.Clone(stored.Keys)
			if stored.PassSeq != nil {
				standing.lastPass = *stored.PassSeq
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

// Run runs a pass at once and each PassEvery after, on the owner's clock, until ctx ends or the
// owner stops, and returns why. Each next pass is armed once the one before is done
// (clock.Ticker). A pass that is discarded is reported and run again at the next tick.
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
				a.owner.log.Warn("partition 0's authority pass was discarded; the next pass stores what it still owes",
					"term", a.owner.term, "error", err)
			}
			passes.Next()
		}
	}
}

// Pass runs one authority pass (AuthorityWriter): it reads every project, stores the change
// records it owes, and then the pass record. A write that is refused, or that it can neither store
// nor read back, discards the pass and is its error. A stopped owner stores nothing and answers its
// stop.
func (a *AuthorityWriter) Pass(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.owner.Err(); err != nil {
		return err
	}
	started := a.owner.clock.Now()
	rewrite := a.rewrittenAt.IsZero() || !started.Before(a.rewrittenAt.Add(a.rewriteEvery/2))
	answers, errs := a.readEach(ctx)
	read := make(map[string]bool, len(a.projects))
	for i, project := range a.projects {
		if errs[i] == nil {
			errs[i] = a.take(project, answers[i])
		}
		if errs[i] != nil {
			a.owner.log.Warn("partition 0's authority pass could not read a project; its last answer stands, and the pass names it failed",
				"project", project, "error", errs[i])
			continue
		}
		read[project] = true
	}
	removals, additions := a.changes(rewrite)
	for _, change := range append(removals, additions...) {
		owner, repo, _ := strings.Cut(change.repository, ".")
		subject, err := native.RepositoryAuthoritySubject(owner, repo)
		if err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: the change record of %s: %w", change.repository, err)
		}
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{Owner: owner, Repo: repo, Projects: change.projects})
		if err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: the change record of %s: %w", change.repository, err)
		}
		if _, err := a.write(ctx, subject, body); err != nil {
			return fmt.Errorf("store: partition 0's authority pass is discarded: %w", err)
		}
		if len(change.projects) == 0 {
			delete(a.inForce, change.repository)
		} else {
			a.inForce[change.repository] = change.projects
		}
	}
	lines := make([]listenerwire.CatchupPassProject, 0, len(a.projects))
	for _, project := range a.projects {
		line := listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded}
		if !read[project] {
			line.Outcome = listenerwire.CatchupPassFailed
			if last := a.standing[project].lastPass; last > 0 {
				line.LastSucceededSeq = &last
			}
		}
		lines = append(lines, line)
	}
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{Projects: lines})
	if err != nil {
		return fmt.Errorf("store: partition 0's authority pass is discarded: its pass record: %w", err)
	}
	seq, err := a.write(ctx, native.AuthorityPassSubject, body)
	if err != nil {
		return fmt.Errorf("store: partition 0's authority pass is discarded: %w", err)
	}
	for project := range read {
		a.standing[project].lastPass = seq
	}
	if rewrite {
		a.rewrittenAt = started
	}
	return nil
}

// take takes answer, project's repositories as Cipher answered them, as the project's last
// successful answer: each repository as its change record names it (protocol.AuthorityRepository).
// An answer that names a repository with no authority key or one no change record can name, or
// whose authority state would pass its bound, is refused, counted under the project for the bound,
// and the project's last answer stands.
func (a *AuthorityWriter) take(project string, answer []string) error {
	repositories := make([]string, 0, len(answer))
	for _, repository := range answer {
		owner, name, ok := strings.Cut(repository, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("Cipher's answer names %q, which is no owner/name", repository)
		}
		if _, err := native.RepositoryAuthoritySubject(owner, name); err != nil {
			return fmt.Errorf("Cipher's answer names %s, which has no authority key: %w", repository, err)
		}
		owner, name = strings.ToLower(owner), strings.ToLower(name)
		if _, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{Owner: owner, Repo: name, Projects: []string{}}); err != nil {
			return fmt.Errorf("Cipher's answer names %s, which no change record can name: %w", repository, err)
		}
		repositories = append(repositories, protocol.AuthorityRepository(owner, name))
	}
	slices.Sort(repositories)
	repositories = slices.Compact(repositories)
	if err := authorityStateFits(project, repositories); err != nil {
		a.refusalsMu.Lock()
		a.refusals[project]++
		a.refusalsMu.Unlock()
		return fmt.Errorf("the project's authority state cannot be stored, so its last stored authority stands: %w", err)
	}
	a.standing[project].repositories = repositories
	return nil
}

// widestPassAt is a stored time of the widest encoding a FanoutAuthorityState's pass_at takes:
// every digit of its nanoseconds written.
var widestPassAt = time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)

// authorityStateFits refuses repositories, a project's repositories sorted and each once, where the
// project's authority state with every one of them and the widest last pass would pass
// listenerwire.FanoutAuthorityStateMaxBytes. A partition's state of the project holds at most those
// repositories: a repository's set names the project only where the project's answer names it.
func authorityStateFits(project string, repositories []string) error {
	widestSeq := uint64(native.JSONSequenceMax)
	_, err := listenerwire.EncodeFanout(listenerwire.FanoutAuthorityState{Project: project, Keys: repositories, PassSeq: &widestSeq, PassAt: widestPassAt})
	return err
}

// authorityChange is one change record a pass owes: a repository (protocol.AuthorityRepository) and
// its new set, empty for no set.
type authorityChange struct {
	repository string
	projects   []string
}

// changes are the change records a pass owes, removals first: each repository whose set only loses
// projects among removals, and each repository whose set only gains them among additions; a
// repository whose set both loses and gains projects is written twice, first with the projects the
// two sets share and then with its new set, so a project's repositories never hold more than one
// answer's at once. Where rewrite holds, every repository with an unchanged set in force is among
// the additions too. Repositories are in ascending order within each.
func (a *AuthorityWriter) changes(rewrite bool) (removals, additions []authorityChange) {
	sets := a.sets()
	repositories := slices.Sorted(maps.Keys(sets))
	for repository := range a.inForce {
		if _, ok := sets[repository]; !ok {
			repositories = append(repositories, repository)
		}
	}
	slices.Sort(repositories)
	for _, repository := range repositories {
		before, after := a.inForce[repository], sets[repository]
		if slices.Equal(before, after) {
			if rewrite && len(after) > 0 {
				additions = append(additions, authorityChange{repository, after})
			}
			continue
		}
		kept := intersect(before, after)
		switch {
		case len(kept) < len(before) && len(kept) < len(after):
			removals = append(removals, authorityChange{repository, kept})
			additions = append(additions, authorityChange{repository, after})
		case len(kept) < len(before):
			removals = append(removals, authorityChange{repository, after})
		default:
			additions = append(additions, authorityChange{repository, after})
		}
	}
	return removals, additions
}

// sets is each repository's set as the projects' standing authority gives it, with no empty set:
// the projects whose repositories in force name it, in ascending order.
func (a *AuthorityWriter) sets() map[string][]string {
	sets := map[string][]string{}
	for _, project := range a.projects {
		for _, repository := range a.standing[project].repositories {
			sets[repository] = append(sets[repository], project)
		}
	}
	return sets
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

// union is the projects a or b holds, each in ascending order.
func union(a, b []string) []string {
	out := append(slices.Clone(a), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// write stores body on subject in ENVOY_NOTIFICATIONS, a control record of the owner's under its
// copy fence (fencedControl), and answers the sequence it is stored at. A write the admission or
// the stream refuses is its error, and a refusal by the copy fence stops the owner. A write whose
// answer does not come is read back (readBack): found, it is stored; not found, it is stored again,
// maxAttempts times in all.
func (a *AuthorityWriter) write(ctx context.Context, subject string, body []byte) (uint64, error) {
	var lost error
	for range maxAttempts {
		fence, admitted, seq, err := a.owner.fencedControl(ctx, subject, body)
		if admitted == nil {
			return 0, err
		}
		var refusal *jetstream.APIError
		switch {
		case err == nil:
			a.written[subject] = seq
			return seq, nil
		case errors.As(err, &refusal):
			return 0, fmt.Errorf("the record on %s under the copy fence at %d was refused: %w", subject, fence.Seq, err)
		}
		landed, seq, readErr := a.readBack(ctx, subject, body, fence)
		if readErr != nil {
			return 0, fmt.Errorf("the record on %s had no answer (%w), and reading its subject back failed: %w", subject, err, readErr)
		}
		if landed {
			admitted.Stored()
			a.written[subject] = seq
			return seq, nil
		}
		admitted.NotStored()
		lost = err
	}
	return 0, fmt.Errorf("the record on %s had no answer and was not stored, %d times: %w", subject, maxAttempts, lost)
}

// controlAttempt makes one attempt at a control record of the owner's on subject in
// ENVOY_NOTIFICATIONS, an authority change or pass record or a retirement request: an ordinary
// write admitted through the owner's admission of the stream by its stored size, conditional on
// fence, the owner's copy fence, and carrying no Nats-Msg-Id (bus.Client.PublishIfLastSubjectSequence),
// whose answer goes back to the admission (answer). A record the admission refuses is not
// published: controlAttempt answers no admitted write, and the refusal. Otherwise it answers the
// admitted write, which the caller marks stored or not once a read-back decides a publication whose
// answer did not come, the sequence the record is stored at, and the publication's error.
func (o *Owner) controlAttempt(ctx context.Context, fence Fence, subject string, body []byte) (*softlimit.Write, uint64, error) {
	size := softlimit.StoredSize(subject, nats.Header{
		jetstream.ExpectedStreamHeader:          {fence.Stream},
		jetstream.ExpectedLastSubjSeqHeader:     {strconv.FormatUint(fence.Seq, 10)},
		jetstream.ExpectedLastSubjSeqSubjHeader: {fence.Subject},
	}, body)
	admitted, err := o.cfg.Notifications.Admit(softlimit.Ordinary, "", size)
	if err != nil {
		return nil, 0, fmt.Errorf("admit the record on %s: %w", subject, err)
	}
	seq, err := o.h.client.PublishIfLastSubjectSequence(ctx, fence.Stream, bus.SubjectWrite{Subject: subject, Data: body}, fence.Subject, fence.Seq)
	answer(admitted, err)
	return admitted, seq, err
}

// fencedControl makes one attempt at a control record on subject (controlAttempt) under the
// owner's copy fence as the owner key records it, read and written under the owner's lock, so the
// owner's own refresh (RefreshFences) never moves the fence in between; it answers the fence the
// attempt named. A stopped owner writes nothing and answers its stop, and so does one whose
// replica's clock skew holds its writes (ClockSkew.Held), which answers the hold. A refusal by the
// fence stops the owner (ErrFenceRefused): a later term's version or a restore replaced the
// owner's, so no control record and no copy of the owner's may follow.
func (o *Owner) fencedControl(ctx context.Context, subject string, body []byte) (Fence, *softlimit.Write, uint64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped != nil {
		return Fence{}, nil, 0, o.stopped
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return Fence{}, nil, 0, err
	}
	fence := copyFenceOf(o.cfg.Partition)
	fence.Seq = o.record.CopyFenceSeq
	admitted, seq, err := o.controlAttempt(ctx, fence, subject, body)
	if errors.Is(err, bus.ErrWrongLastSequence) {
		err = o.stopLocked(ErrFenceRefused, err)
	}
	return fence, admitted, seq, err
}

// readBack reads the newest message on subject at ENVOY_NOTIFICATIONS' leader, after a write of
// body under fence whose answer did not come, and reports whether it is that write: body under the
// same copy fence, stored after the fence's version and after the writer's own newest record on
// the subject; and its sequence.
func (a *AuthorityWriter) readBack(ctx context.Context, subject string, body []byte, fence Fence) (bool, uint64, error) {
	msg, err := a.owner.h.client.LastBySubject(ctx, fence.Stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	header := nats.Header(msg.Header)
	ours := msg.Sequence > fence.Seq && msg.Sequence > a.written[subject] && bytes.Equal(msg.Data, body) &&
		header.Get(jetstream.ExpectedLastSubjSeqHeader) == strconv.FormatUint(fence.Seq, 10) &&
		header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) == fence.Subject
	return ours, msg.Sequence, nil
}

// readEach reads every project's answer, each on its own and at most authorityReadsAtOnce at once,
// and returns once every read has ended: each project's repositories and error, in a.projects'
// order.
func (a *AuthorityWriter) readEach(ctx context.Context) ([][]string, []error) {
	answers := make([][]string, len(a.projects))
	errs := make([]error, len(a.projects))
	slots := make(chan struct{}, authorityReadsAtOnce)
	var reads sync.WaitGroup
	for i, project := range a.projects {
		reads.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			answers[i], errs[i] = a.read(ctx, project)
		})
	}
	reads.Wait()
	return answers, errs
}

// read asks Cipher for project's repositories, bounded by the writer's ReadTimeout, and answers
// them where Cipher gave a whole answer about project: a 200 whose body is at most
// cipherAnswerMaxBytes and decodes as wire.ProjectRepositoriesResponse with that project and a
// list. Every other outcome is its error.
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
	response, err := a.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("ask Cipher: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, cipherAnswerMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read Cipher's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		excerpt := bytes.TrimSpace(body)
		if len(excerpt) > cipherErrorExcerpt {
			excerpt = excerpt[:cipherErrorExcerpt]
		}
		return nil, fmt.Errorf("Cipher answered %d: %s", response.StatusCode, excerpt)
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
