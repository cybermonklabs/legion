// Package github is webhook intake's processor's GitHub REST client and the Cipher grants it calls
// GitHub under. The processor holds no App key and no token: each call goes through Cipher's
// airlock proxy under a grant of one of two profile entries, the read entry
// ENVOY_INTAKE_GITHUB_READ_PROFILE names, for the check runs, check suites, commit statuses, pull
// requests and GitHub Actions workflow runs and jobs it reads, and the configured App's entry of
// the hook list, for its webhook's deliveries; the proxy puts the credential in place of the
// grant's placeholder.
//
// A Keeper is the grant one loop waits on: it asks for the grant through the public cipherclient
// package, starts the loop's calls only once the grant is served, and until then, and after a
// refusal or an unusable served grant, logs the first at ERROR once, counts each in
// envoy_intake_grant_refusals_total{entry} and asks again with a backoff of at most 5 minutes; a
// refusal naming a lifetime bound below the
// one asked for is counted and asked again at once within it. It asks again before the grant's
// end, which it takes from Cipher's answer, as the grant's successor (`replaces`) at the grant's
// lifetime, swaps the transport with no call failing for the swap and revokes no grant it replaced,
// and stops using a grant at once, also while its next request waits for an answer, where its
// stated end passes, Cipher refuses its renewal, Cipher ended it (a call the proxy refuses for it,
// or a successor Cipher answers as naming no live grant) or a read of the live grants no longer
// lists it before its stated end (Live). ReadGrants keeps the read entry's grants: one for each at
// most 100 tracked repositories of one account, from the covered-repositories list its caller
// gives, never a whole account, asked again when the list changes; a repository is covered only
// while a live grant names it, and each event that leaves one uncovered is counted in
// envoy_intake_github_grant_refusals_total{reason}.
// Each answer to a grant request is one `intake grant` line of the kind answer, and each read of
// the live grants one of the kind live.
//
// A Recorder is the transport each GitHub call goes through: it reads the App's backoff
// (sweep.AppBackoffKey) before a call made with the App's JSON Web Token, logs each call as one
// `intake github call` line with the field names of the merge-group canceller's request line,
// counts it in envoy_intake_github_calls_total{call,answer} and, by installation, in the
// processor's own counts, and writes the `github_rate_reading` line of each installation it reads
// (githubrate.Write). A Client follows each list's Link pages to the last and obeys GitHub's
// X-RateLimit-*, Retry-After and secondary limits.
//
// No package of the processor imports internal/cipher or internal/dispatch: cipherclient is its
// route to Cipher.
package github

import "github.com/sjawhar/envoy/internal/metrics"

// APIBase is GitHub's REST API, which each call names as its host: Cipher's proxy carries it to
// GitHub with the grant's credential.
const APIBase = "https://api.github.com"

// The processor's callers of GitHub (the `call` of each line and count).
const (
	CallReconcile = "reconcile"
	CallRead      = "read"
	CallSweep     = "sweep"
	CallAdmin     = "admin"
)

// Calls is every caller of GitHub the processor has, so a test that walks them covers a caller
// added later.
func Calls() []string { return []string{CallReconcile, CallRead, CallSweep, CallAdmin} }

// The credentials a call goes under (the `auth` of each line): the App's JSON Web Token, which
// names no installation, or an installation's token.
const (
	AuthAppJWT            = "app_jwt"
	AuthInstallationToken = "installation_token"
)

// The lines this package writes.
const (
	// CallLine is the line of each GitHub call: requestLine's field names (app_id, installation,
	// auth, call, method, template, answer, rate_resource, rate_limit, rate_remaining, rate_used,
	// rate_reset), each "unknown" where the answer carried none.
	CallLine = "intake github call"
	// GrantLine is the line of each answer to a grant request (kind answer) and of each read of
	// the live grants (kind live).
	GrantLine = "intake grant"
)

// The kinds of GrantLine.
const (
	KindAnswer = "answer"
	KindLive   = "live"
)

// Unknown is what a line writes for a field the answer did not carry, and the target of a live
// grant this process did not ask for.
const Unknown = "unknown"

// The processor's metrics of its GitHub calls and its grants (the spec's "Names a reader needs").
const (
	// CallsMetric counts each GitHub call by its caller and its answer's status.
	CallsMetric = "envoy_intake_github_calls_total"
	// GrantRefusalsMetric counts by profile entry each grant Cipher refused or has not served.
	GrantRefusalsMetric = "envoy_intake_grant_refusals_total"
	// ReadGrantRefusalsMetric counts by reason each event that leaves a repository uncovered.
	ReadGrantRefusalsMetric = "envoy_intake_github_grant_refusals_total"
)

// The reasons ReadGrantRefusalsMetric counts.
const (
	// ReasonRefused is Cipher's refusal of a read grant's request.
	ReasonRefused = "refused"
	// ReasonEnded is a grant that ended with no new grant served.
	ReasonEnded = "ended"
	// ReasonRevoked is a call that failed on a grant Cipher ended before its stated end.
	ReasonRevoked = "revoked"
	// ReasonEndedEarly is a grant a read of the live grants no longer lists before its stated end,
	// one moved to another enrollment among them.
	ReasonEndedEarly = "ended_early"
	// ReasonNoInstallation is a covered repository of an account the hook list's installations
	// do not name, which gets no request.
	ReasonNoInstallation = "no_installation"
)

// Metrics are the processor's counters of its GitHub calls and its grants, each registered once,
// on the processor's registry, by NewMetrics.
type Metrics struct {
	calls, grantRefusals, readGrantRefusals *metrics.Counter
}

// NewMetrics registers the three counters on registry.
func NewMetrics(registry *metrics.Registry) *Metrics {
	return &Metrics{
		calls:             registry.NewCounter(CallsMetric, "GitHub calls of the intake processor, by caller and answer status."),
		grantRefusals:     registry.NewCounter(GrantRefusalsMetric, "Cipher grants of the intake processor that Cipher refused or has not served, by profile entry."),
		readGrantRefusals: registry.NewCounter(ReadGrantRefusalsMetric, "Events that left a repository of the intake processor's read grants uncovered, by reason."),
	}
}

// uncovered counts one event that left a repository uncovered, by reason.
func (m *Metrics) uncovered(reason string) {
	if m != nil {
		m.readGrantRefusals.Inc([2]string{"reason", reason})
	}
}
