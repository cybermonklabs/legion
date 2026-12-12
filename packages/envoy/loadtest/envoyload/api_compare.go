package envoyload

// api_compare.go is H10A's comparison of each cut with its outside samples (COUNTERS.md, "Outside
// samples", "Exclusions" and "The ten reader copies"): the recorder's and the denial logs' sample
// taken before a cut was requested bounds A - F from below, and a later complete sample, after the
// terminal fence, bounds R and each R_k from above; no window's Q + D is compared with S, and no
// quiet interval is completion. It holds comparison.api's Go shape, the declared API fields with
// their sources, the denials with their kinds, the rule of the class request-outside-cumulative,
// the readers of traffic.api-cumulative, traffic.api-attribution and traffic.next-excluded, and the
// ten reader copies, each driven by its committed file under controls/.

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The sources of an outside sample (comparison-v1's $defs.sample_sources).
const (
	APISourceRecorder   = "recorder"
	APISourceReplyView  = "reply_view"
	APISourceDenialLogs = "denial_logs"
)

// APISampleSource is one source of an outside sample: which, when it was read, and whether it was
// read whole.
type APISampleSource struct {
	Source   string    `json:"source"`
	Time     time.Time `json:"time"`
	Complete bool      `json:"complete"`
}

// APISampleBefore is the sample taken before a cut was requested: the recorder's requests of the
// lifetime (Q_lo) and its attributed API denials (D_lo).
type APISampleBefore struct {
	TakenAt  time.Time         `json:"taken_at"`
	QLo      int64             `json:"Q_lo"`
	DLo      int64             `json:"D_lo"`
	Sources  []APISampleSource `json:"sources"`
	Complete bool              `json:"complete"`
}

// APIFence is the terminal fence a later sample is taken after: the native and scripted
// completion, the common producer stop, every server log's EOF and flush, and the recorder's and
// reply view's transport drain and callback fence.
type APIFence struct {
	NativeCompletionAt *time.Time `json:"native_completion_at"`
	ProducerStopAt     *time.Time `json:"producer_stop_at"`
	LogEOFAt           *time.Time `json:"log_eof_at"`
	TransportDrainAt   *time.Time `json:"transport_drain_at"`
	CallbackFenceAt    *time.Time `json:"callback_fence_at"`
}

// times are the fence's steps, nil where one has not ended.
func (f APIFence) times() []*time.Time {
	return []*time.Time{f.NativeCompletionAt, f.ProducerStopAt, f.LogEOFAt, f.TransportDrainAt, f.CallbackFenceAt}
}

// APISampleAfter is the later complete sample: the recorder's requests of the lifetime (Q_hi) and
// the reply view's joined replies of each code (P_hi,k).
type APISampleAfter struct {
	TakenAt  time.Time         `json:"taken_at"`
	QHi      int64             `json:"Q_hi"`
	PHi      map[string]int64  `json:"P_hi"`
	Fence    APIFence          `json:"fence"`
	Sources  []APISampleSource `json:"sources"`
	Complete bool              `json:"complete"`
}

// APIRelations are a cut's slacks: (A - F) - (Q_lo + D_lo), Q_hi - R and P_hi,k - R_k, each
// negative where its relation is false.
type APIRelations struct {
	AttemptSlack *int64           `json:"attempt_slack"`
	AnswerSlack  *int64           `json:"answer_slack"`
	CodeSlack    map[string]int64 `json:"code_slack"`
}

// APISample is the outside samples of one cut (comparison-v1's $defs.sample).
type APISample struct {
	CutIndex  int             `json:"cut_index"`
	Before    APISampleBefore `json:"before"`
	After     APISampleAfter  `json:"after"`
	Relations APIRelations    `json:"relations"`
	Verdict   RowVerdict      `json:"verdict"`
}

// MarshalJSON writes the sample's lists and maps as arrays and objects, never null.
func (s APISample) MarshalJSON() ([]byte, error) {
	type plain APISample
	p := plain(s)
	p.Before.Sources, p.After.Sources = nonNilSlice(p.Before.Sources), nonNilSlice(p.After.Sources)
	p.After.PHi, p.Relations.CodeSlack = nonNilMap(p.After.PHi), nonNilMap(p.Relations.CodeSlack)
	return json.Marshal(p)
}

// APISampleOf is the outside samples of cut with their slacks, from the lifetime's totals, never
// its family table, and the cut's own answers of each code, and their verdict.
func APISampleOf(cut APICut, before APISampleBefore, after APISampleAfter) APISample {
	s := APISample{CutIndex: cut.Index, Before: before, After: after, Relations: APIRelations{CodeSlack: map[string]int64{}}}
	s.After.PHi = maps.Clone(after.PHi)
	if cut.Totals != nil {
		t := *cut.Totals
		s.Relations.AttemptSlack = new(t.A - t.F - before.QLo - before.DLo)
		s.Relations.AnswerSlack = new(after.QHi - t.R)
		for _, code := range slices.Sorted(maps.Keys(apiUnion(after.PHi, cut.codes))) {
			s.Relations.CodeSlack[code] = after.PHi[code] - cut.codes[code]
		}
	}
	s.Verdict, _ = s.derive(cut, true)
	return s
}

// apiUnion is the keys of both maps, each with no value.
func apiUnion(a, b map[string]int64) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// derive is the sample's verdict from its values and its cut alone: incomplete where the cut is,
// where the before sample was taken after the cut's request, where a source is missing or not read
// whole, or where the after sample was taken before its terminal fence ended or with no fence;
// once complete, a fail where a relation is false, its own codes' answers not adding up to R
// included, else a pass.
func (s APISample) derive(cut APICut, found bool) (RowVerdict, string) {
	what := fmt.Sprintf("the samples of cut %d", s.CutIndex)
	if !found {
		return RowIncomplete, what + ": the lifetime holds no such cut"
	}
	if reasons := cut.Reasons(); len(reasons) > 0 {
		return RowIncomplete, fmt.Sprintf("%s: the cut is incomplete (%s)", what, strings.Join(reasons, ", "))
	}
	sources := func(list []APISampleSource, need ...string) string {
		for _, src := range list {
			if !src.Complete {
				return src.Source + " was not read whole"
			}
		}
		for _, n := range need {
			if !slices.ContainsFunc(list, func(src APISampleSource) bool { return src.Source == n }) {
				return "no " + n + " sample"
			}
		}
		return ""
	}
	switch {
	case !s.Before.Complete:
		return RowIncomplete, what + ": the sample before the cut is not complete"
	case s.Before.TakenAt.After(cut.RequestStartedAt):
		return RowIncomplete, fmt.Sprintf("%s: the sample before it was taken at %s, after the cut was requested at %s", what, s.Before.TakenAt.Format(time.RFC3339Nano), cut.RequestStartedAt.Format(time.RFC3339Nano))
	case sources(s.Before.Sources, APISourceRecorder) != "":
		return RowIncomplete, what + ": before the cut, " + sources(s.Before.Sources, APISourceRecorder)
	case !s.After.Complete:
		return RowIncomplete, what + ": the later sample is not complete"
	case sources(s.After.Sources, APISourceRecorder, APISourceReplyView) != "":
		return RowIncomplete, what + ": after the cut, " + sources(s.After.Sources, APISourceRecorder, APISourceReplyView)
	case cut.ResponseCompletedAt != nil && s.After.TakenAt.Before(*cut.ResponseCompletedAt):
		return RowIncomplete, what + ": the later sample was taken before the cut's answer completed"
	}
	for _, at := range s.After.Fence.times() {
		if at == nil {
			return RowIncomplete, what + ": the later sample has no complete terminal fence, and no quiet interval is completion"
		}
		if s.After.TakenAt.Before(*at) {
			return RowIncomplete, what + ": the later sample was taken before its terminal fence ended"
		}
	}
	t := *cut.Totals
	var issues issueList
	if slack := t.A - t.F - s.Before.QLo - s.Before.DLo; slack < 0 {
		issues.addf("Q_lo %d + D_lo %d exceeds A - F = %d", s.Before.QLo, s.Before.DLo, t.A-t.F)
	}
	if s.After.QHi < t.R {
		issues.addf("R %d exceeds Q_hi %d: the cut counts answers the recorder never saw", t.R, s.After.QHi)
	}
	codes := cut.codes
	if codes == nil {
		codes = map[string]int64{}
		for code, slack := range s.Relations.CodeSlack {
			codes[code] = s.After.PHi[code] - slack
		}
	}
	var sum int64
	for _, code := range slices.Sorted(maps.Keys(apiUnion(codes, s.After.PHi))) {
		sum += codes[code]
		if codes[code] < 0 {
			issues.addf("code %s's answers read %d", code, codes[code])
		}
		if s.After.PHi[code] < codes[code] {
			issues.addf("R_%s %d exceeds P_hi,%s %d: the cut counts answers of code %s the reply view never saw", code, codes[code], code, s.After.PHi[code], code)
		}
	}
	if sum != t.R {
		issues.addf("the answers by code add up to %d, not R %d", sum, t.R)
	}
	if len(issues) > 0 {
		return RowFail, what + ": " + joinIssues(issues)
	}
	return RowPass, fmt.Sprintf("%s: Q_lo + D_lo <= A - F, R <= Q_hi and every R_k <= P_hi,k", what)
}

// judge is the sample judged again: derive's verdict, and a fail where the record wrote pass on
// evidence its values make incomplete.
func (s APISample) judge(cut APICut, found bool) (RowVerdict, string) {
	v, why := s.derive(cut, found)
	if v == RowIncomplete && s.Verdict == RowPass {
		return RowFail, why + ", and the record reports it a pass"
	}
	return v, why
}

// sampleParts are each sample of l judged again.
func (l APILifetime) sampleParts() []apiJudged {
	if len(l.Samples) == 0 {
		return []apiJudged{{RowIncomplete, l.name() + " holds no outside sample"}}
	}
	var out []apiJudged
	for _, s := range l.Samples {
		c, ok := l.cut(s.CutIndex)
		v, why := s.judge(c, ok)
		out = append(out, apiJudged{v, l.name() + "'s " + why})
	}
	return out
}

// APIDenialPart is one part of a server's log the denials were read from.
type APIDenialPart struct {
	ServerID         string    `json:"server_id"`
	ServerGeneration uint64    `json:"server_generation"`
	Offset           uint64    `json:"offset"`
	Length           uint64    `json:"length"`
	SHA256           string    `json:"sha256"`
	Object           ObjectRef `json:"object"`
}

// The kinds of a denied request: an API request, which D counts; a stream publish; and a NEXT.
const (
	APIDeniedAPI     = "api"
	APIDeniedPublish = "publish"
	APIDeniedNext    = "next"
)

// APIAttributedDenial is one server denial with the program generation its NATS user maps to, and
// the kind its subject gives.
type APIAttributedDenial struct {
	ServerID         string `json:"server_id"`
	ServerGeneration uint64 `json:"server_generation"`
	Offset           uint64 `json:"offset"`
	NATSUser         string `json:"nats_user"`
	ConnectionName   string `json:"connection_name"`
	InstanceID       string `json:"instance_id"`
	Kind             string `json:"kind"`
	Subject          string `json:"subject"`
}

// APIAttributedDenialOf is the denial of subject at a server's log offset, attributed to instance:
// its kind is its subject's class (ClassifyRequestSubject), so a denied stream publish or NEXT is
// kept apart from the API requests D counts.
func APIAttributedDenialOf(serverID string, generation, offset uint64, user, connection, instance, subject string) (APIAttributedDenial, error) {
	class, err := ClassifyRequestSubject(subject)
	if err != nil {
		return APIAttributedDenial{}, err
	}
	kind := map[RequestClass]string{RequestAPI: APIDeniedAPI, RequestNext: APIDeniedNext, RequestStreamPublish: APIDeniedPublish}[class]
	return APIAttributedDenial{ServerID: serverID, ServerGeneration: generation, Offset: offset, NATSUser: user, ConnectionName: connection,
		InstanceID: instance, Kind: kind, Subject: subject}, nil
}

// APIDeniedRequests is D of instance among denials: its denied API requests alone.
func APIDeniedRequests(denials []APIAttributedDenial, instance string) int64 {
	var d int64
	for _, x := range denials {
		if x.InstanceID == instance && x.Kind == APIDeniedAPI {
			d++
		}
	}
	return d
}

// APIDenials are the denial logs' evidence: the log parts read, each attributed denial, the count
// no generation's user holds, and whether every part was read to its end.
type APIDenials struct {
	Parts        []APIDenialPart       `json:"parts"`
	Attributed   []APIAttributedDenial `json:"attributed"`
	Unattributed uint64                `json:"unattributed"`
	Complete     bool                  `json:"complete"`
}

// MarshalJSON writes the denials' lists as arrays, never null.
func (d APIDenials) MarshalJSON() ([]byte, error) {
	type plain APIDenials
	p := plain(d)
	p.Parts, p.Attributed = nonNilSlice(p.Parts), nonNilSlice(p.Attributed)
	return json.Marshal(p)
}

// APIModeNotRun is a program mode the run does not start, with why: never a measured zero.
type APIModeNotRun struct {
	Program string  `json:"program"`
	Mode    *string `json:"mode"`
	Reason  string  `json:"reason"`
}

// APIObserver is one of the harness's observer identities, apart from every measured lifetime.
type APIObserver struct {
	Name        string `json:"name"`
	NATSUser    string `json:"nats_user"`
	InboxPrefix string `json:"inbox_prefix"`
}

// APIEvidence is comparison.api (comparison-v1's $defs.api): each measured lifetime, the modes not
// run, the observers, the denial logs, the operation outcomes and the same-head native proof.
type APIEvidence struct {
	Lifetimes   []APILifetime   `json:"lifetimes"`
	ModesNotRun []APIModeNotRun `json:"modes_not_run"`
	Observers   []APIObserver   `json:"observers"`
	Denials     APIDenials      `json:"denials"`
	Operations  []APIOperation  `json:"operations"`
	Proof       APIProof        `json:"proof"`
}

// MarshalJSON writes the evidence's lists as arrays, never null.
func (e APIEvidence) MarshalJSON() ([]byte, error) {
	type plain APIEvidence
	p := plain(e)
	p.Lifetimes, p.ModesNotRun, p.Observers, p.Operations = nonNilSlice(p.Lifetimes), nonNilSlice(p.ModesNotRun), nonNilSlice(p.Observers), nonNilSlice(p.Operations)
	return json.Marshal(p)
}

// ParseAPIEvidence reads comparison.api, nil where it is null or absent.
func ParseAPIEvidence(raw json.RawMessage) (*APIEvidence, error) {
	if !presentJSON(raw) {
		return nil, nil
	}
	var ev APIEvidence
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, err
	}
	return &ev, nil
}

// apiSeriesField is one declared API series: its type and labels, the class the comparison holds it
// to and its H9 source outside the program.
type apiSeriesField struct {
	series, typ string
	labels      []string
	class       ComparisonClass
	source      string
}

// values is the declared values of the field's label.
func (f apiSeriesField) values(label string) []string { return declaredLabels[f.series][label].values }

// The declared API fields (COUNTERS.md, "The nine API series" and "Origins, callers and
// families"), listed before any reading: the nine series, the origins, the operation kinds and
// outcomes and the raw refusal causes; the callers and families are apiCallers and apiFamilies.
var (
	apiSeriesFields = []apiSeriesField{
		{bus.JetStreamAPIAttemptsMetric, "counter", []string{"family", "origin", "caller"}, ClassRequestOutsideCumulative, srcAPIRequests},
		{bus.JetStreamAPIAnswersMetric, "counter", []string{"family", "origin", "caller", "code"}, ClassRequestOutsideCumulative, srcAPIRequests},
		{bus.JetStreamAPIRawRefusalsMetric, "counter", []string{"family", "caller", "cause"}, ClassRequestOutsideCumulative, srcAPIRequests},
		{bus.JetStreamOperationOutcomesMetric, "counter", []string{"caller", "kind", "outcome", "code"}, ClassNativeOperationEvent, srcAPIOperations},
		{bus.JetStreamAPIBalanceMetric, "gauge", []string{"family"}, ClassEndpointInterval, srcAPIInterval},
		{bus.JetStreamAPICutTimestampMetric, "gauge", []string{}, ClassReaderValidatedMetadata, srcAPIMetadata},
		{bus.JetStreamAPICutValidMetric, "gauge", []string{}, ClassReaderValidatedMetadata, srcAPIMetadata},
		{metrics.LifetimeIDMetric, "gauge", []string{"part"}, ClassDerivedBankIdentity, srcAPIIdentity},
		{metrics.LifetimeStartMetric, "gauge", []string{}, ClassReaderValidatedMetadata, srcAPIMetadata},
	}
	apiOrigins           = []string{"sdk", "raw"}
	apiOperationKinds    = []string{"api", "publish"}
	apiOperationOutcomes = []string{"success", "coded_error", "returned_error"}
	apiRawRefusalCauses  = []string{"draining", "max_payload", "reconnect_buffer"}
)

// The exclusion cases (COUNTERS.md, "Exclusions"): requests kept apart from the API counts by
// their subject, and messages the reply view keeps out of P.
var (
	apiRequestExclusions = []struct {
		name, subject string
		class         RequestClass
	}{
		{"a stream publish", "notifications.team.contract", RequestStreamPublish},
		{"an accepted NEXT", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-session", RequestNext},
		{"a denied NEXT", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.denied", RequestNext},
	}
	apiReplyExclusions = []ReplyExclusion{ExcludedObserverMarker, ExcludedNextDelivery, ExcludedPublishAck, ExcludedNoResponders}
)

// attributionParts judge the denial logs: read whole, every denial attributed to a measured
// lifetime or an observer, none unattributed.
func attributionParts(ev *APIEvidence) []apiJudged {
	d := ev.Denials
	if !d.Complete {
		return []apiJudged{{RowIncomplete, "the denial logs were not read whole"}}
	}
	var out []apiJudged
	if d.Unattributed > 0 {
		out = append(out, apiJudged{RowFail, fmt.Sprintf("%d denials are attributed to no program generation", d.Unattributed)})
	}
	instances := map[string]bool{}
	for _, l := range ev.Lifetimes {
		instances[l.InstanceID] = true
	}
	users := map[string]bool{}
	for _, o := range ev.Observers {
		users[o.NATSUser] = true
	}
	for _, x := range d.Attributed {
		switch {
		case !instances[x.InstanceID] && !users[x.NATSUser]:
			out = append(out, apiJudged{RowFail, fmt.Sprintf("the denial at %s offset %d is attributed to %s, no measured lifetime", x.ServerID, x.Offset, x.InstanceID)})
		case !slices.Contains([]string{APIDeniedAPI, APIDeniedPublish, APIDeniedNext}, x.Kind):
			out = append(out, apiJudged{RowFail, fmt.Sprintf("the denial at %s offset %d has no kind of request", x.ServerID, x.Offset)})
		}
	}
	if len(out) == 0 {
		out = append(out, apiJudged{RowPass, fmt.Sprintf("each of the %d denials is attributed to its generation", len(d.Attributed))})
	}
	return out
}

// nextExcludedParts judge that D counts the denied API requests alone: each denial's kind is its
// subject's class, and no sample's D_lo exceeds its lifetime's denied API requests, so a denied
// stream publish or NEXT adds to no API count.
func nextExcludedParts(ev *APIEvidence) []apiJudged {
	if !ev.Denials.Complete {
		return []apiJudged{{RowIncomplete, "the denial logs were not read whole"}}
	}
	var out []apiJudged
	for _, x := range ev.Denials.Attributed {
		class, err := ClassifyRequestSubject(x.Subject)
		want := map[RequestClass]string{RequestAPI: APIDeniedAPI, RequestNext: APIDeniedNext, RequestStreamPublish: APIDeniedPublish}[class]
		if err != nil || x.Kind != want {
			out = append(out, apiJudged{RowFail, fmt.Sprintf("the denial of %s reads as %s, its subject's class is %s", x.Subject, x.Kind, want)})
		}
	}
	for _, l := range ev.Lifetimes {
		d := APIDeniedRequests(ev.Denials.Attributed, l.InstanceID)
		for _, s := range l.Samples {
			if s.Before.DLo > d {
				out = append(out, apiJudged{RowFail, fmt.Sprintf("%s's cut %d counts D_lo %d, beyond its %d denied API requests: a denied stream publish or NEXT is no API request", l.name(), s.CutIndex, s.Before.DLo, d)})
			}
		}
	}
	if len(out) == 0 {
		out = append(out, apiJudged{RowPass, "D counts the denied API requests alone; denied stream publishes and NEXT are kept apart"})
	}
	return out
}

// apiEvidenceReader is a reader of a clause from the whole of comparison.api.
func apiEvidenceReader(file string, parts func(*APIEvidence) []apiJudged) CountersClauseReader {
	return func(rec *ComparisonRecord) ClauseVerdict {
		ev, bad := apiSection(rec, file)
		if bad != nil {
			return *bad
		}
		v, detail := apiWorst("no evidence", parts(ev))
		status, _ := rowStatus(v)
		return ClauseVerdict{Status: status, Detail: detail}
	}
}

// apiReaderCopyFiles are the ten reader copies' committed files (COUNTERS.md, "The ten reader
// copies").
//
//go:embed controls/traffic-reader-*.json
var apiReaderCopyFiles embed.FS

// apiReaderCopy is one reader copy as committed: its id, check, expected clause and the
// transformation of the saved fields it makes.
type apiReaderCopy struct {
	Comment        string `json:"$comment"`
	Schema         int    `json:"schema"`
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Check          string `json:"check"`
	ExpectedClause string `json:"expected_clause"`
	Source         struct {
		Record  string `json:"record"`
		Section string `json:"section"`
	} `json:"source"`
	Transformation struct {
		Op          string `json:"op"`
		Description string `json:"description"`
	} `json:"transformation"`
}

// apiCopyOps are the transformations a reader copy makes of the closing cut of the first interval
// of a lifetime whose two endpoints are complete and that the op can change, each leaving every
// stored status and verdict as the reader wrote it. ok is false where the interval cannot take the
// op, so the next is tried.
var apiCopyOps = map[string]func(l *APILifetime, open, closing *APICut) bool{
	// mix_cuts gives the closing cut the opening cut's attempts with its own answers, refusals and
	// balances: an incoherent tuple of two captured cuts.
	"mix_cuts": func(_ *APILifetime, open, closing *APICut) bool {
		changed := false
		for name, f := range closing.Families {
			if a := open.Families[name].A; a != f.A {
				closing.Totals.A -= f.A - a
				f.A, changed = a, true
				closing.Families[name] = f
			}
		}
		return changed
	},
	// remove_part removes part 3.
	"remove_part": func(_ *APILifetime, _, closing *APICut) bool {
		delete(closing.Parts, "3")
		return true
	},
	// duplicate_part lists part 2 as served twice, with its equal value.
	"duplicate_part": func(_ *APILifetime, _, closing *APICut) bool {
		closing.DuplicateParts = append(closing.DuplicateParts, "2")
		return true
	},
	// part_out_of_range sets part 0 to 2^32, no uint32.
	"part_out_of_range": func(_ *APILifetime, _, closing *APICut) bool {
		closing.Parts["0"] = 1 << 32
		return true
	},
	// remove_cut removes the closing cut and its outside samples.
	"remove_cut": func(l *APILifetime, _, closing *APICut) bool {
		index := closing.Index
		l.Cuts = slices.DeleteFunc(l.Cuts, func(c APICut) bool { return c.Index == index })
		l.Samples = slices.DeleteFunc(l.Samples, func(s APISample) bool { return s.CutIndex == index })
		return true
	},
	// decrease_counter lowers by one the attempts and the balance of a family whose attempts did not
	// grow and whose balance is at least 1: a counter that decreases within one lifetime, the cut
	// itself coherent.
	"decrease_counter": func(l *APILifetime, open, closing *APICut) bool {
		// The cut's samples must keep their relations: A - F stays at or above Q_lo + D_lo.
		i := slices.IndexFunc(l.Samples, func(s APISample) bool { return s.CutIndex == closing.Index })
		if i < 0 || closing.Totals.A-closing.Totals.F-l.Samples[i].Before.QLo-l.Samples[i].Before.DLo < 1 {
			return false
		}
		for _, name := range apiFamilies {
			f := closing.Families[name]
			if f.B >= 1 && f.A <= open.Families[name].A {
				f.A, f.B = f.A-1, f.B-1
				closing.Families[name] = f
				closing.Totals.A, closing.Totals.B = closing.Totals.A-1, closing.Totals.B-1
				return true
			}
		}
		return false
	},
	// raise_balance stores a balance one above A - R - F.
	"raise_balance": func(_ *APILifetime, _, closing *APICut) bool {
		f := closing.Families[apiFamilies[0]]
		f.B++
		closing.Families[apiFamilies[0]] = f
		closing.Totals.B++
		return true
	},
	// clamp_balance gives a family with attempts one answer more than A - F allows and clamps its
	// balance to 0, reported complete.
	"clamp_balance": func(_ *APILifetime, _, closing *APICut) bool {
		for _, name := range apiFamilies {
			f := closing.Families[name]
			if f.A < 1 {
				continue
			}
			r := f.A - f.F + 1
			closing.Totals.R, closing.Totals.B = closing.Totals.R+r-f.R, closing.Totals.B-f.B
			f.R, f.B = r, 0
			closing.Families[name] = f
			return true
		}
		return false
	},
	// change_identity gives the closing cut the parts of another lifetime: its part 0 with its
	// lowest bit flipped.
	"change_identity": func(_ *APILifetime, _, closing *APICut) bool {
		closing.Parts["0"] ^= 1
		return true
	},
	// cut_time_past_host serves the closing cut's time one second after the host's reading after
	// its answer.
	"cut_time_past_host": func(_ *APILifetime, _, closing *APICut) bool {
		closing.CutTimestamp = new(apiSeconds(*closing.HostAfter) + 1)
		return true
	},
}

// apiReaderCopyKind is the copy kind of c: it changes the saved fields of comparison.api as c's
// transformation says, leaves each stored status and verdict as the reader wrote it, and expects
// exactly c's clause to fail.
func apiReaderCopyKind(c apiReaderCopy) CopyTransformFunc {
	return func(rec *EndRecord) (*EndRecord, error) {
		comparison, err := ParseComparison(rec.Comparison)
		if err != nil {
			return nil, fmt.Errorf("copy %s: %w", c.ID, err)
		}
		ev, err := ParseAPIEvidence(comparison.API)
		if err != nil || ev == nil {
			return nil, fmt.Errorf("copy %s: the record holds no API evidence to change (%v)", c.ID, err)
		}
		op := apiCopyOps[c.Transformation.Op]
		changed := false
	lifetimes:
		for li := range ev.Lifetimes {
			l := &ev.Lifetimes[li]
			for _, iv := range l.Intervals {
				if iv.Open.Kind != APIOpenCut || iv.Open.CutIndex == nil || iv.derive(*l).Status != APIComplete {
					continue
				}
				oi := slices.IndexFunc(l.Cuts, func(x APICut) bool { return x.Index == *iv.Open.CutIndex })
				ci := slices.IndexFunc(l.Cuts, func(x APICut) bool { return x.Index == iv.CloseCutIndex })
				open, closing := l.Cuts[oi], l.Cuts[ci]
				closing.Parts, closing.Families, closing.DuplicateParts = maps.Clone(closing.Parts), maps.Clone(closing.Families), slices.Clone(closing.DuplicateParts)
				closing.Totals = new(*closing.Totals)
				if !op(l, &open, &closing) {
					continue
				}
				if ci = slices.IndexFunc(l.Cuts, func(x APICut) bool { return x.Index == iv.CloseCutIndex }); ci >= 0 {
					l.Cuts[ci] = closing
				}
				changed = true
				break lifetimes
			}
		}
		if !changed {
			return nil, fmt.Errorf("copy %s: no interval of two complete cuts takes %s, so the copy would change nothing", c.ID, c.Transformation.Op)
		}
		if comparison.API, err = json.Marshal(ev); err != nil {
			return nil, err
		}
		if rec.Comparison, err = comparison.Extension(); err != nil {
			return nil, err
		}
		rec.Run.ExpectFail, rec.Run.MustPass = []string{c.ExpectedClause}, false
		return rec, nil
	}
}

// readAPIReaderCopies reads the committed reader copies, refusing one that names an unknown op,
// another check, or a clause of no check.
func readAPIReaderCopies() ([]apiReaderCopy, error) {
	entries, err := apiReaderCopyFiles.ReadDir("controls")
	if err != nil {
		return nil, err
	}
	var out []apiReaderCopy
	var errs []error
	for _, e := range entries {
		data, err := apiReaderCopyFiles.ReadFile(path.Join("controls", e.Name()))
		if err != nil {
			return nil, err
		}
		var c apiReaderCopy
		if err := json.Unmarshal(data, &c); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		m, _ := CheckClauseManifest("h-v-traffic")
		_, clause := m.Clause(c.ExpectedClause)
		switch {
		case c.ID != strings.TrimSuffix(e.Name(), ".json") || c.Check != "h-v-traffic" || c.Kind != "reader_copy":
			errs = append(errs, fmt.Errorf("%s names the copy %s of %s (%s)", e.Name(), c.ID, c.Check, c.Kind))
		case apiCopyOps[c.Transformation.Op] == nil:
			errs = append(errs, fmt.Errorf("%s: no transformation %q", e.Name(), c.Transformation.Op))
		case !clause:
			errs = append(errs, fmt.Errorf("%s expects %s, no clause of h-v-traffic", e.Name(), c.ExpectedClause))
		default:
			out = append(out, c)
		}
	}
	return out, errors.Join(errs...)
}

func init() {
	RegisterEvidenceClassRule(ClassRequestOutsideCumulative, lifetimeRule("api_compare.go", APILifetime.sampleParts))
	RegisterCountersClauseReader("traffic.api-cumulative", apiClauseReader("api_compare.go", APILifetime.sampleParts))
	RegisterCountersClauseReader("traffic.api-attribution", apiEvidenceReader("api_compare.go", attributionParts))
	RegisterCountersClauseReader("traffic.next-excluded", apiEvidenceReader("api_compare.go", nextExcludedParts))
	copies, err := readAPIReaderCopies()
	if err != nil {
		panic(fmt.Sprintf("the reader copies under controls/: %v", err))
	}
	for _, c := range copies {
		RegisterCopyKind(c.ID, apiReaderCopyKind(c))
	}
}
