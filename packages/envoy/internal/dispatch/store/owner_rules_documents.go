package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerJudgesChecks reads every result of a visible issue's checks, those that hidden issues recorded included, so that the
// state of a check is one for all. No result, issue, writer or role that the caller may not see is returned.
const OwnerJudgesChecks ownerrule.Rule = "judge a check by every result recorded for it"
