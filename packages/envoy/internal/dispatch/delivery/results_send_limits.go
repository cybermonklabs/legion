package delivery

import (
	"context"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The GitHub sends of the reads of the facts a results answer rests on (GET
// /api/v1/issues/{key}/results, GET /api/v2/issues/{key}/checks) come from shares of
// github_send_allowances that every Dispatch process counts against (SendAllowance), for all the
// results reads outside CI (INFRA-8661, the limit of rule b9ca86bc). GitHub counts an
// installation's requests against that installation's own hour, so each installation has its own
// two shares, and one installation's reads never spend another's:
//
//   - ResultsComparisonShare, ResultsComparisonSendsPerHour sends an hour for each installation:
//     the comparisons of two fixed commits a results read finds missing;
//   - ResultsFactShare, ResultsFactSendsPerHour sends an hour for each installation: every other
//     fact.
//
// The installation of a send is the one whose token signs it, or whose read or token mint the
// App's JWT signs (githubapp.PermitInstallation). A send that names no installation, the App's
// lookup of a repository's installation, which its JWT signs, comes from one share of every
// installation, ResultsLookupShare, of ResultsLookupSendsPerHour sends an hour.
//
// The sizes come from production's results sends in the 48 hours to 31 Dec 06:00Z. The busiest
// installation's busiest normal hour sent 5,193, all kinds together; in the 30 Dec 22Z overrun two
// installations sent 11,412 and 13,138. ResultsFactSendsPerHour is above 5,193 with margin. Logs
// do not tell comparisons from other facts, so ResultsComparisonSendsPerHour is an estimate from
// the tests' per-commit fan-out: a missing commit costs 3 to 7 or more sends, and a comparison is
// one of them, so comparisons are taken as at most a third of the sends, 1,731 of 5,193, with the
// same margin. A commit whose pull requests are stored already can send its comparison alone. The
// two shares together, 9,600, stay below 11,412. The busiest normal hour's lookups were 186, and
// the overrun hour's 209.
//
// A send counts against exactly one share, and every send counts: every REST attempt, retry,
// redirect and token request, and each page past the first.
const (
	// ResultsComparisonShare names each installation's share of the comparisons of two fixed
	// commits.
	ResultsComparisonShare = "results-comparisons"
	// ResultsComparisonSendsPerHour is the hour's sends of an installation's
	// ResultsComparisonShare.
	ResultsComparisonSendsPerHour = 2400
	// ResultsFactShare names each installation's share of every other fact.
	ResultsFactShare = "results-facts"
	// ResultsFactSendsPerHour is the hour's sends of an installation's ResultsFactShare.
	ResultsFactSendsPerHour = 7200
	// ResultsLookupShare names the one share of the sends that name no installation.
	ResultsLookupShare = "results-installation-lookups"
	// ResultsLookupSendsPerHour is the hour's sends of ResultsLookupShare.
	ResultsLookupSendsPerHour = 400
)

// ResultsAllowance is the share named share of installation on pool: the row
// "<share>:<installation>" of github_send_allowances for ResultsComparisonShare and
// ResultsFactShare, and the one row ResultsLookupShare, whatever installation is, for the sends
// that name none. Any other name is a share of no sends, whose Permit fails.
func ResultsAllowance(pool *store.Pool, share string, installation int64) *SendAllowance {
	switch share {
	case ResultsLookupShare:
		return &SendAllowance{Pool: pool, Name: ResultsLookupShare, PerHour: ResultsLookupSendsPerHour}
	case ResultsComparisonShare:
		return &SendAllowance{Pool: pool, Name: installationShare(share, installation), PerHour: ResultsComparisonSendsPerHour}
	case ResultsFactShare:
		return &SendAllowance{Pool: pool, Name: installationShare(share, installation), PerHour: ResultsFactSendsPerHour}
	default:
		return &SendAllowance{Pool: pool, Name: share}
	}
}

func installationShare(share string, installation int64) string {
	return share + ":" + strconv.FormatInt(installation, 10)
}

// ResultsShares takes the permit of one results send (ResultsPermit): one send of the share named
// share of installation (ResultsAllowance), or why not (ErrSendAllowanceSpent once its hour's
// sends are spent).
type ResultsShares interface {
	Permit(ctx context.Context, share string, installation int64) error
}

// PoolResultsShares are the results shares of github_send_allowances on Pool.
type PoolResultsShares struct {
	Pool *store.Pool
}

// Permit takes one send of the share named share of installation.
func (s PoolResultsShares) Permit(ctx context.Context, share string, installation int64) error {
	return ResultsAllowance(s.Pool, share, installation).Permit(ctx)
}
