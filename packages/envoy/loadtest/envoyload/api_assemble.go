package envoyload

// api_assemble.go assembles comparison.api (COUNTERS.md, "API requests (H10A)" and "The comparison
// record") from one run's evidence, with the builders of api_cuts.go, api_compare.go,
// api_operations.go, api_proof.go and denial_logs.go. Each measured generation of a program that
// installs the bank becomes a lifetime: a cut of each of its /metrics answers, which the attempt's
// store keeps; the zero-start interval its installation evidence allows and the interval of each
// two cuts in the order taken; and each cut's outside samples, the request tap's sample taken
// before the cut's scrape round with the denied API requests the servers logged before it, and one
// later sample of the taps' records read after the terminal fence. The servers' logs are read
// whole and each denial is attributed by its NATS user; the operations and the h-v-api-accounting
// proof of the run's own harness commit are read as their builders read them. Nothing the evidence
// does not give is filled in: a read, a sample, a record, a log or a proof that is missing or does
// not read leaves its part incomplete, and each reason is returned beside the section.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/jsapitap"
)

// APIScrape is one round of /metrics reads, one ProgramMetrics for each program generation running
// then, with the request tap's sample taken before the round's first request, nil where none was.
type APIScrape struct {
	Before  *APIRecorderSample
	Metrics []ProgramMetrics
}

// APIRecorderSample is the request tap's count of the requests recorded under each inbox prefix
// (jsapitap.Recorder.Counts, read once its Flush returned): when the flush began and when the count
// was read, and why the tap may have lost requests by then (TapHealth.Check of its connection), nil
// where it lost none.
type APIRecorderSample struct {
	StartedAt time.Time
	EndedAt   time.Time
	Counts    map[string]int
	Lost      error
}

// APIProofRun is the h-v-api-accounting run the section's proof is read from, as the results
// storage holds it: its end record, the object that record is stored as, and a reader of its
// attempt's folder, where APIProofOf reads the export's archive.
type APIProofRun struct {
	End     *EndRecord
	Record  ObjectRef
	Attempt ObjectReader
}

// APIAssemblyInput is the evidence of one run that comparison.api is assembled from.
type APIAssemblyInput struct {
	// HarnessCommit is the run's harness commit, the head whose proof the section needs.
	HarnessCommit string
	// Programs are the run's programs, which give each generation its mode and edge mode.
	Programs []RunProgram
	// Lifetimes is the map of the generations the run started and of the harness's observers, each
	// generation with Started, the host's reading before its exec (its child's
	// ProcessOutput.StartedAt).
	Lifetimes *ProgramLifetimes
	// ModesNotRun are the modes of the source inventory the run does not start.
	ModesNotRun []APIModeNotRun
	// Scrapes are every round of /metrics reads, in the order taken.
	Scrapes []APIScrape
	// RecorderSubscribedAt is when the request tap's subscription was in place: when
	// StartRequestTap returned.
	RecorderSubscribedAt time.Time
	// Requests is the request tap's record (jsapitap.Recorder.Requests), and Connz the
	// /connz?subs=1&auth=true reads, which name the generation of a request no prefix names and of
	// each measured connection. RequestsLost is why the record may lack requests, nil where it lost
	// none.
	Requests     map[string][]jsapitap.Request
	Connz        []ConnzRead
	RequestsLost error
	// Replies is the reply tap's record (ReplyTap.Replies), and RepliesLost the error Replies gave
	// in its place, nil where it gave the record.
	Replies     []ReplyObservation
	RepliesLost error
	// RecordsReadAt is when both records were read, after Fence, the terminal fence.
	RecordsReadAt time.Time
	Fence         APIFence
	// Servers are the servers' names and LogParts the parts of each one's log. ClockMargin is the
	// most a server's clock may be off the harness's (BindingReads.Clock's MarginS): a denial counts
	// in a sample's D_lo only where its logged time plus the margin precedes the sample.
	Servers     []string
	LogParts    []ServerLogPart
	ClockMargin time.Duration
	// Operations are the evidence of each scripted operation.
	Operations []APIOperationEvidence
	// Proof is the h-v-api-accounting run of HarnessCommit, nil where none was found.
	Proof *APIProofRun
	// Store is the attempt's store, where the answer each cut is read from is written once, as
	// api-cuts/<instance id>-<index>.prom.
	Store ObjectStore
}

// apiConnzSource is the source of a measured connection a /connz read lists (comparison-v1's
// $defs.lifetime.connections[].source).
const apiConnzSource = "connz"

// apiAssembly is one assembly: its input, its generations by instance id, and every reason the
// section is incomplete.
type apiAssembly struct {
	in          APIAssemblyInput
	generations map[string]ProgramLifetime
	reasons     []string
}

func (a *apiAssembly) missing(format string, args ...any) {
	a.reasons = append(a.reasons, fmt.Sprintf(format, args...))
}

// AssembleAPIEvidence is comparison.api of in, and each reason the section is incomplete. A section
// with no proof holds an empty one, which comparison-v1 refuses: it requires the same-head proof.
func AssembleAPIEvidence(ctx context.Context, in APIAssemblyInput) (APIEvidence, []string) {
	a := &apiAssembly{in: in, generations: map[string]ProgramLifetime{}}
	ev := APIEvidence{Lifetimes: []APILifetime{}, ModesNotRun: nonNilSlice(slices.Clone(in.ModesNotRun)), Observers: []APIObserver{},
		Denials: APIDenials{Parts: []APIDenialPart{}, Attributed: []APIAttributedDenial{}}, Operations: []APIOperation{}}
	proof, j9 := a.proof(ctx)
	ev.Proof = proof
	if in.Lifetimes == nil {
		a.missing("no program lifetime map: no measured generation, inbox prefix or NATS user is known")
	} else {
		for _, g := range in.Lifetimes.Generations() {
			a.generations[g.InstanceID] = g
		}
		for _, o := range in.Lifetimes.Observers() {
			for _, prefix := range o.InboxPrefixes {
				ev.Observers = append(ev.Observers, APIObserver{Name: o.Name, NATSUser: o.NATSUser, InboxPrefix: prefix})
			}
		}
		denials := a.denials()
		ev.Denials = denials.section
		records := a.records()
		reads := a.reads()
		stored := a.store(ctx, reads)
		for _, g := range in.Lifetimes.Generations() {
			if slices.Contains(bankPrograms, g.Program) {
				ev.Lifetimes = append(ev.Lifetimes, a.lifetime(g, reads[g.InstanceID], stored[g.InstanceID], denials, records, j9))
			}
		}
		a.distinct(ev.Lifetimes)
	}
	for _, e := range in.Operations {
		o := APIOperationOf(e)
		if v, why := o.derive(&ev.Proof); v == RowIncomplete {
			a.missing("%s", why)
		}
		ev.Operations = append(ev.Operations, o)
	}
	return ev, a.reasons
}

// proof is comparison.api.proof, APIProofOf of the h-v-api-accounting run of the harness commit,
// and whether that run's J9 case passed at the harness commit in go test's output and the export:
// the before-first-request installation proof a zero-start interval needs.
func (a *apiAssembly) proof(ctx context.Context) (APIProof, bool) {
	head := a.in.HarnessCommit
	if !commitPattern.MatchString(head) {
		a.missing("the run's harness commit %q is no full commit, so no proof is held to it", head)
	}
	run := a.in.Proof
	if run == nil || run.End == nil {
		a.missing("no h-v-api-accounting end record of the harness commit %s: comparison.api.proof needs that run's, and no load bound replaces it", head)
		return APIProof{}, false
	}
	if !slices.Contains(run.End.Run.Checks, apiProofCheck) {
		a.missing("the proof's end record %s is a run of %s, not of %s", run.End.RunID, strings.Join(run.End.Run.Checks, ", "), apiProofCheck)
	}
	proof := APIProofOf(ctx, run.End, run.Record, run.Attempt)
	switch {
	case proof.SourceCommit != head:
		a.missing("the h-v-api-accounting run %s proved %q, not the harness commit %s: another head's proof is never this run's evidence", proof.RunID, proof.SourceCommit, head)
	case proof.Verdict == VerdictIncomplete:
		a.missing("the h-v-api-accounting run %s of %s reads incomplete", proof.RunID, head)
	}
	ledger := readAPIAccountingRun(run.End).proof
	j9 := proof.SourceCommit == head && ledger != nil && slices.ContainsFunc(ledger.Native.Cases, func(c apiProofCaseResult) bool {
		return c.Case == "J9" && c.Go == "pass" && c.Verdict == "passed"
	})
	return proof, j9
}

// apiDenialEvidence is the denial logs as the section holds them, with each attributed denial's
// logged time, by which a sample's D_lo is counted, and the server generations the logs hold.
type apiDenialEvidence struct {
	section     APIDenials
	at          []time.Time
	generations []ServerGeneration
}

// denials reads every named server's log whole and attributes each denial to the generation or the
// observer its NATS user is. Logs that do not read list no part, since no part then has a server
// generation to name; a denial no generation or observer holds is counted unattributed.
func (a *apiAssembly) denials() apiDenialEvidence {
	in := a.in
	d := apiDenialEvidence{section: APIDenials{Parts: []APIDenialPart{}, Attributed: []APIAttributedDenial{}}}
	if len(in.Servers) == 0 {
		a.missing("no server is named, so no server's log is read for the denials")
		return d
	}
	collected, err := CollectServerDenials(in.Servers, in.LogParts)
	if err != nil {
		a.missing("the servers' logs do not read, so the denials are incomplete: %v", err)
		return d
	}
	if in.ClockMargin < 0 {
		a.missing("the clock margin %s is negative, so no denial's logged time is placed before a sample", in.ClockMargin)
	}
	d.generations = collected.Generations
	for _, p := range in.LogParts {
		d.section.Parts = append(d.section.Parts, APIDenialPart{ServerID: p.Server, ServerGeneration: uint64(serverGenerationAt(collected.Generations, p.Server, p.Offset)),
			Offset: uint64(p.Offset), Length: uint64(p.Length), SHA256: p.SHA256,
			Object: ObjectRef{Object: p.Object, Bytes: uint64(p.Length), SHA256: p.SHA256, ObjectGeneration: p.ObjectGeneration}})
	}
	d.section.Complete = true
	instances := map[ProgramGeneration]string{}
	for _, g := range a.generations {
		instances[g.ProgramGeneration] = g.InstanceID
	}
	observers := map[string]string{}
	for _, o := range in.Lifetimes.Observers() {
		observers[o.NATSUser] = o.Name
	}
	programs := in.Lifetimes.DenialPrograms()
	var held []ServerDenial
	for _, x := range collected.Denials {
		_, generation := programs[x.User]
		switch {
		case x.Kind == DenialSubscribe:
			// A refused subscription is no request, so neither D nor any request count holds it.
		case generation:
			held = append(held, x)
		case observers[x.User] != "":
			a.attribute(&d, x, observers[x.User])
		default:
			d.section.Unattributed++
			a.missing("the denial at server %s generation %d byte %d is NATS user %q's, which no generation or observer holds", x.Server, x.Generation, x.Offset, x.User)
		}
	}
	attributed, err := AttributeDenials(held, programs)
	if err != nil {
		a.missing("%v", err)
	}
	for _, x := range attributed {
		a.attribute(&d, x.ServerDenial, instances[x.Program])
	}
	return d
}

// attribute adds denial x of instance to d, with the kind its subject gives. A refused reply
// subject names no request subject to take a kind from, and a $JS.API subject of no committed form
// gives none, so neither is attributed, and each is named.
func (a *apiAssembly) attribute(d *apiDenialEvidence, x ServerDenial, instance string) {
	if x.Kind == DenialReply {
		a.missing("the denial at server %s generation %d byte %d refused the reply subject %s, so its request's subject, which gives its kind, is unknown", x.Server, x.Generation, x.Offset, x.Subject)
		return
	}
	denial, err := APIAttributedDenialOf(x.Server, uint64(x.Generation), uint64(x.Offset), x.User, x.Name, instance, x.Subject)
	if err != nil {
		a.missing("the denial at server %s generation %d byte %d has no kind: %v", x.Server, x.Generation, x.Offset, err)
		return
	}
	d.section.Attributed = append(d.section.Attributed, denial)
	d.at = append(d.at, x.At)
}

// serverGenerationAt is the generation of server whose start precedes the byte at offset of its log.
func serverGenerationAt(generations []ServerGeneration, server string, offset int64) int {
	at := 0
	for _, g := range generations {
		if g.Server == server && g.Offset <= offset {
			at = g.Generation
		}
	}
	return at
}

// apiRecords is what the taps' records give the later samples: each generation's requests (Q) and
// its joined replies by code (P), the generations a request of which only its /connz subscriber
// names, and whether each record is whole.
type apiRecords struct {
	q                     map[string]int
	p                     map[string]map[string]int64
	bySubscriber          map[string]bool
	requestsOK, repliesOK bool
}

// records reads the taps' records and checks the later samples' time against the terminal fence.
// A reply's code the bank does not list reads as other, as the bank counts it (COUNTERS.md, "Codes
// and raw-refusal causes").
func (a *apiAssembly) records() apiRecords {
	in := a.in
	var r apiRecords
	var obs RequestTapObservation
	if in.Requests == nil {
		a.missing("the request tap gave no record, so no later sample has Q_hi")
	} else if o, err := ObserveRequests(in.Lifetimes, in.Requests, in.Connz); err != nil {
		a.missing("the request tap's record does not read: %v", err)
	} else {
		obs, r.q, r.bySubscriber = o, o.Q(), map[string]bool{}
		for _, req := range o.Requests {
			if req.Attribution == AttributedBySubscriber {
				r.bySubscriber[req.InstanceID] = true
			}
		}
		r.requestsOK = in.RequestsLost == nil
	}
	if in.RequestsLost != nil {
		a.missing("the request tap's record may lack requests: %v", in.RequestsLost)
	}
	switch {
	case in.RepliesLost != nil:
		a.missing("the reply tap's record may lack replies: %v", in.RepliesLost)
	case r.q == nil:
		a.missing("no reply is joined: the reply view joins replies only to the request tap's record, which does not read")
	default:
		view, err := JoinReplies(obs, in.Replies)
		if err != nil {
			a.missing("the reply view does not read: %v", err)
			break
		}
		codes := apiCodes()
		r.p = map[string]map[string]int64{}
		for k, n := range view.P {
			code := k.Code
			if !slices.Contains(codes, code) {
				code = "other"
			}
			if r.p[k.InstanceID] == nil {
				r.p[k.InstanceID] = map[string]int64{}
			}
			r.p[k.InstanceID][code] += int64(n)
		}
		r.repliesOK = true
	}
	if in.RecordsReadAt.IsZero() {
		a.missing("the taps' records have no time they were read, so no later sample is complete")
	}
	for _, step := range []struct {
		name string
		at   *time.Time
	}{{"native completion", in.Fence.NativeCompletionAt}, {"producer stop", in.Fence.ProducerStopAt}, {"log EOF", in.Fence.LogEOFAt},
		{"transport drain", in.Fence.TransportDrainAt}, {"callback fence", in.Fence.CallbackFenceAt}} {
		switch {
		case step.at == nil:
			a.missing("the terminal fence has no %s, so no later sample is complete: no quiet interval is completion", step.name)
		case !in.RecordsReadAt.IsZero() && in.RecordsReadAt.Before(*step.at):
			a.missing("the taps' records were read at %s, before the terminal fence's %s at %s", in.RecordsReadAt.Format(time.RFC3339Nano), step.name, step.at.Format(time.RFC3339Nano))
		}
	}
	return r
}

// apiRead is one /metrics read of a generation, with the request tap's sample before its round.
type apiRead struct {
	metrics ProgramMetrics
	before  *APIRecorderSample
}

// reads are each generation's reads, by instance id, in the order taken. It names each round with
// no usable sample before it, and each read of a bank program that no generation of the map is.
func (a *apiAssembly) reads() map[string][]apiRead {
	out := map[string][]apiRead{}
	for i, s := range a.in.Scrapes {
		switch {
		case s.Before == nil:
			a.missing("scrape round %d has no request tap sample before it, so none of its cuts has Q_lo", i)
		case s.Before.Lost != nil:
			a.missing("the request tap's sample before scrape round %d may lack requests: %v", i, s.Before.Lost)
		case s.Before.StartedAt.IsZero() || s.Before.EndedAt.IsZero():
			a.missing("the request tap's sample before scrape round %d has no time it was taken", i)
		}
		for _, m := range s.Metrics {
			if _, ok := a.generations[m.InstanceID]; ok {
				out[m.InstanceID] = append(out[m.InstanceID], apiRead{metrics: m, before: s.Before})
			} else if slices.Contains(bankPrograms, m.Program) {
				a.missing("a /metrics read of %s %s, which no measured generation of the run is", m.Program, m.InstanceID)
			}
		}
	}
	return out
}

// storedAnswer is the store's answer to one /metrics read's body: its reference, or why it was not
// stored.
type storedAnswer struct {
	ref ObjectRef
	err error
}

// apiStoreConcurrency bounds the inserts store makes at once. Each answer is an object of its own
// and a run's reads have hundreds; one at a time they outlast the finalization's bound.
const apiStoreConcurrency = 8

// store writes the answer of each read of reads of a bank program's generation to the store,
// apiStoreConcurrency at a time, by instance and index; a read with no answer, and every read where
// there is no store, has none.
func (a *apiAssembly) store(ctx context.Context, reads map[string][]apiRead) map[string][]storedAnswer {
	type insert struct {
		object string
		body   []byte
		answer *storedAnswer
	}
	out := map[string][]storedAnswer{}
	var inserts []insert
	for instance, rs := range reads {
		if a.in.Store == nil || !slices.Contains(bankPrograms, a.generations[instance].Program) {
			continue
		}
		answers := make([]storedAnswer, len(rs))
		out[instance] = answers
		for i, rd := range rs {
			if rd.metrics.Body != nil {
				inserts = append(inserts, insert{object: fmt.Sprintf("api-cuts/%s-%d.prom", instance, i), body: rd.metrics.Body, answer: &answers[i]})
			}
		}
	}
	work := make(chan insert)
	var wg sync.WaitGroup
	for range min(apiStoreConcurrency, len(inserts)) {
		wg.Go(func() {
			for w := range work {
				w.answer.ref, w.answer.err = a.in.Store.InsertOnce(ctx, w.object, octetStream, w.body)
			}
		})
	}
	for _, w := range inserts {
		work <- w
	}
	close(work)
	wg.Wait()
	return out
}

// lifetime is the lifetime of generation g from its reads, whose answers store kept in stored.
func (a *apiAssembly) lifetime(g ProgramLifetime, reads []apiRead, stored []storedAnswer, d apiDenialEvidence, r apiRecords, j9 bool) APILifetime {
	name := g.Program + " " + g.InstanceID
	if len(reads) == 0 {
		a.missing("%s has no /metrics read: every generation the run starts needs its cuts", name)
	}
	cuts := make([]APICut, len(reads))
	for i, rd := range reads {
		cuts[i] = a.cut(name, g, i, rd.metrics, stored)
	}
	install, why := a.installation(g, r, j9)
	var intervals []APIInterval
	if len(cuts) > 0 {
		if why == "" {
			intervals = append(intervals, APIZeroStartInterval(cuts[0], install))
		} else {
			a.missing("%s's first interval does not open at zero: %s", name, why)
		}
	}
	for i := 1; i < len(cuts); i++ {
		intervals = append(intervals, APICutInterval(cuts[i-1], cuts[i]))
	}
	for _, iv := range intervals {
		// An interval whose endpoint is incomplete is named by that cut's reason.
		if own := slices.DeleteFunc(slices.Clone(iv.IncompleteReasons), func(r string) bool { return r == APIIntervalEndpointIncomplete }); len(own) > 0 {
			a.missing("%s's interval to cut %d is incomplete (%s)", name, iv.CloseCutIndex, strings.Join(own, ", "))
		}
	}
	l := APILifetimeOf(a.identity(name, g, d), install, cuts, intervals)
	after := a.after(r, g.InstanceID)
	for i, c := range cuts {
		l.Samples = append(l.Samples, APISampleOf(c, a.before(name, i, reads[i], g, d), after))
	}
	l.Status = l.derivedStatus()
	a.ownLifetime(name, g, l)
	return l
}

// cut is the cut of g's read m, of index in its lifetime: its answer, which store wrote to the
// store (stored), is read whole. A read with no host reading before its request or after its answer
// has no bracket to hold its cut time in, so its cut is incomplete, never read as inside one.
func (a *apiAssembly) cut(name string, g ProgramLifetime, index int, m ProgramMetrics, stored []storedAnswer) APICut {
	read := APICutRead{Index: index, RequestStartedAt: m.StartedAt, HostBefore: m.StartedAt}
	if !m.CompletedAt.IsZero() {
		read.ResponseCompletedAt, read.HostAfter = new(m.CompletedAt), new(m.CompletedAt)
	}
	if m.Program != g.Program {
		a.missing("%s's /metrics read %d names the program %s", name, index, m.Program)
	}
	switch {
	case m.Body == nil:
		a.missing("%s's /metrics read %d got no answer: %s", name, index, cmp.Or(m.Error, "it holds no body"))
	case a.in.Store == nil:
		a.missing("%s's /metrics read %d: no store keeps the answer its cut is read from", name, index)
	default:
		if err := stored[index].err; err != nil {
			a.missing("%s's /metrics read %d: storing its answer: %v", name, index, err)
		} else {
			read.Body, read.Response = m.Body, &stored[index].ref
		}
	}
	c := ReadAPICut(read)
	if m.StartedAt.IsZero() || m.CompletedAt.IsZero() {
		a.missing("%s's /metrics read %d has no host bracket: no host reading before its request or after its answer", name, index)
		c.IncompleteReasons = apiReasonsOf(append(c.IncompleteReasons, APICutOutsideHostBracket)...).sorted()
		c.Status = APIIncomplete
	}
	if c.Status != APIComplete {
		a.missing("%s's cut %d is incomplete (%s)", name, index, strings.Join(c.IncompleteReasons, ", "))
	}
	return c
}

// installation is g's installation evidence, nil without its host reading before exec or the
// request tap's subscription time, and why its first interval cannot open at zero, "" where it
// can. It also needs a fresh prefix on each of g's connections, which a request of g that only its
// /connz subscriber names disproves, and the same-head J9 proof; comparison-v1 takes a zero-start
// interval only with both.
func (a *apiAssembly) installation(g ProgramLifetime, r apiRecords, j9 bool) (*APIInstallation, string) {
	var why []string
	if g.Started.IsZero() {
		why = append(why, "it has no host reading before its exec")
	}
	if a.in.RecorderSubscribedAt.IsZero() {
		why = append(why, "the request tap's subscription has no time")
	}
	if len(why) > 0 {
		return nil, strings.Join(why, "; ")
	}
	install := &APIInstallation{RecorderSubscribedAt: a.in.RecorderSubscribedAt, HostBeforeExec: g.Started,
		FreshPrefixOnEveryConnection: r.q != nil && !r.bySubscriber[g.InstanceID], J9InstallationProof: j9}
	switch {
	case r.q == nil:
		why = append(why, "the request tap's record does not read, so no connection of it is known to use a fresh prefix")
	case r.bySubscriber[g.InstanceID]:
		why = append(why, "a request of it carried a reply subject outside its inbox prefixes")
	}
	if !j9 {
		why = append(why, "no same-head J9 installation proof")
	}
	return install, strings.Join(why, "; ")
}

// identity is what the program map and the run's programs record of g: its first inbox prefix, the
// one the run file gives it, and each of its connections.
func (a *apiAssembly) identity(name string, g ProgramLifetime, d apiDenialEvidence) APILifetimeIdentity {
	id := APILifetimeIdentity{Program: g.Program, InstanceID: g.InstanceID, NATSUser: g.NATSUser, InboxPrefix: g.InboxPrefixes[0], Connections: a.connections(name, g, d)}
	if g.MachineID != "" {
		id.MachineID = new(g.MachineID)
	}
	i := slices.IndexFunc(a.in.Programs, func(p RunProgram) bool {
		return slices.ContainsFunc(p.Generations, func(rg RunGeneration) bool { return rg.InstanceID == g.InstanceID })
	})
	if i < 0 {
		a.missing("%s is in no program of the run, so its mode and edge mode are unknown", name)
		return id
	}
	if p := a.in.Programs[i]; p.Mode != "" {
		id.Mode = new(p.Mode)
	}
	id.Edge = a.in.Programs[i].Edge
	return id
}

// connections are each connection a user of g holds in the checked lifetime map, once each, on
// the server generation whose process the read names.
func (a *apiAssembly) connections(name string, g ProgramLifetime, d apiDenialEvidence) []APIConnection {
	out := []APIConnection{}
	type key struct {
		server string
		cid    uint64
	}
	seen := map[key]bool{}
	for _, read := range a.in.Connz {
		for _, c := range read.Connections {
			k := key{read.ServerID, c.CID}
			owner, held := a.in.Lifetimes.byUser[c.AuthorizedUser]
			if !held || owner.generation < 0 || a.in.Lifetimes.generations[owner.generation].InstanceID != g.InstanceID || seen[k] {
				continue
			}
			seen[k] = true
			i := slices.IndexFunc(d.generations, func(sg ServerGeneration) bool { return sg.ID == read.ServerID })
			if i < 0 {
				a.missing("%s's connection cid %d: no server log names the process %s that /connz names, so its server generation is unknown", name, c.CID, read.ServerID)
				continue
			}
			sg := d.generations[i]
			out = append(out, APIConnection{ServerID: sg.Server, ServerGeneration: uint64(sg.Generation), CID: c.CID, Name: c.Name, NATSUser: c.AuthorizedUser,
				SeenAt: read.Now, Source: apiConnzSource})
		}
	}
	return out
}

// before is the outside sample before the cut of index of read rd: the request tap's count of g's
// prefixes, and g's denied API requests the servers logged, with the clock margin, before the
// sample ended.
func (a *apiAssembly) before(name string, index int, rd apiRead, g ProgramLifetime, d apiDenialEvidence) APISampleBefore {
	s := rd.before
	if s == nil {
		return APISampleBefore{Sources: []APISampleSource{}}
	}
	b := APISampleBefore{TakenAt: s.EndedAt}
	recorded := s.Lost == nil && !s.StartedAt.IsZero() && !s.EndedAt.IsZero()
	for _, prefix := range g.InboxPrefixes {
		n, ok := s.Counts[prefix]
		if !ok {
			recorded = false
			a.missing("the request tap's sample before %s's cut %d counts no prefix %s", name, index, prefix)
		}
		b.QLo += int64(n)
	}
	if requested := rd.metrics.StartedAt; !s.EndedAt.IsZero() && !requested.IsZero() && s.EndedAt.After(requested) {
		a.missing("the request tap's sample before %s's cut %d ended at %s, after the cut was requested at %s", name, index,
			s.EndedAt.Format(time.RFC3339Nano), requested.Format(time.RFC3339Nano))
	}
	denied := d.section.Complete && a.in.ClockMargin >= 0
	if denied {
		for i, x := range d.section.Attributed {
			if x.InstanceID == g.InstanceID && x.Kind == APIDeniedAPI && d.at[i].Add(a.in.ClockMargin).Before(s.EndedAt) {
				b.DLo++
			}
		}
	}
	b.Sources = []APISampleSource{{Source: APISourceRecorder, Time: s.EndedAt, Complete: recorded}, {Source: APISourceDenialLogs, Time: s.EndedAt, Complete: denied}}
	b.Complete = recorded && denied
	return b
}

// after is the later sample of the generation of instance: its requests and its joined replies of
// each code in the taps' records, read after the terminal fence.
func (a *apiAssembly) after(r apiRecords, instance string) APISampleAfter {
	at := a.in.RecordsReadAt
	return APISampleAfter{TakenAt: at, QHi: int64(r.q[instance]), PHi: maps.Clone(r.p[instance]), Fence: a.in.Fence,
		Sources:  []APISampleSource{{Source: APISourceRecorder, Time: at, Complete: r.requestsOK}, {Source: APISourceReplyView, Time: at, Complete: r.repliesOK}},
		Complete: r.requestsOK && r.repliesOK && !at.IsZero()}
}

// ownLifetime names each complete cut of l that serves other parts or another start than its
// lifetime, and a lifetime other than the one the harness read g serve.
func (a *apiAssembly) ownLifetime(name string, g ProgramLifetime, l APILifetime) {
	if l.LifetimeID == nil {
		return
	}
	for _, c := range l.Cuts {
		if c.complete() && (!maps.Equal(c.Parts, l.LifetimeID) || *c.LifetimeStart != *l.LifetimeStart) {
			a.missing("%s's cut %d serves another lifetime: the parts %v started at %v, not its lifetime's %v started at %v", name, c.Index, c.Parts, *c.LifetimeStart,
				l.LifetimeID, *l.LifetimeStart)
		}
	}
	if s := g.Lifetime; s != nil {
		for i, p := range apiParts {
			if l.LifetimeID[p] != int64(s.Parts[i]) {
				a.missing("%s serves the lifetime %v, and the harness read it serve %s", name, l.LifetimeID, s.ID())
				break
			}
		}
	}
}

// distinct names each two lifetimes that serve the same parts: a restart never carries a
// lifetime's identity.
func (a *apiAssembly) distinct(lifetimes []APILifetime) {
	for i := range lifetimes {
		for j := i + 1; j < len(lifetimes); j++ {
			if lifetimes[i].LifetimeID != nil && maps.Equal(lifetimes[i].LifetimeID, lifetimes[j].LifetimeID) {
				a.missing("%s and %s serve one lifetime %v: a restart never carries a lifetime's identity", lifetimes[i].name(), lifetimes[j].name(), lifetimes[i].LifetimeID)
			}
		}
	}
}
