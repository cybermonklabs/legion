package delivery

import "github.com/sjawhar/envoy/internal/dispatch/store"

// The GitHub sends of the reads of the facts a results answer rests on (GET
// /api/v1/issues/{key}/results, GET /api/v2/issues/{key}/checks, the fill of their stored facts and
// the repair of the facts left unread) come from two disjoint shares of github_send_allowances
// that every Dispatch process counts against (SendAllowance). Together they hold 300 sends in any
// sliding hour, for all the results reads outside CI (INFRA-8661 rule b9ca86bc):
//
//   - ResultsComparisonShare, ResultsComparisonSendsPerHour (60) sends an hour: the comparisons of
//     two fixed commits a results read finds missing;
//   - ResultsFactShare, ResultsFactSendsPerHour (240) sends an hour: every other fact.
//
// A send counts against exactly one share, and every send counts: every REST attempt, retry,
// redirect and token request, every GraphQL request, each halving of a GraphQL request, and each
// page past the first.
const (
	// ResultsComparisonShare names the share of the comparisons of two fixed commits.
	ResultsComparisonShare = "results-comparisons"
	// ResultsComparisonSendsPerHour is the hour's sends of ResultsComparisonShare.
	ResultsComparisonSendsPerHour = 60
	// ResultsFactShare names the share of every other fact.
	ResultsFactShare = "results-facts"
	// ResultsFactSendsPerHour is the hour's sends of ResultsFactShare.
	ResultsFactSendsPerHour = 240
)

// ResultsComparisonAllowance is the share of the comparisons of two fixed commits on pool.
func ResultsComparisonAllowance(pool *store.Pool) *SendAllowance {
	return &SendAllowance{Pool: pool, Name: ResultsComparisonShare, PerHour: ResultsComparisonSendsPerHour}
}

// ResultsFactAllowance is the share of every other results fact on pool.
func ResultsFactAllowance(pool *store.Pool) *SendAllowance {
	return &SendAllowance{Pool: pool, Name: ResultsFactShare, PerHour: ResultsFactSendsPerHour}
}
