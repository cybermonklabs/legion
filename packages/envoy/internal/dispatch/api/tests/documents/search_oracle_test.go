//go:build testhooks

package documents_test

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

var (
	mainAt4975RelatedMeaningQuery = apitest.MainAt4975RelatedMeaningOpener +
		strings.ReplaceAll(apitest.MainAt4975SearchMeaningArms, "$18", "$14") + apitest.MainAt4975RelatedMeaningTail
	mainAt4975RelatedMeaningExcludingQuery       = mainAt4975RelatedMeaningExcluding(apitest.MainAt4975SearchMeaningArms)
	mainAt4975RelatedMeaningScopedExcludingQuery = mainAt4975RelatedMeaningExcluding(apitest.MainAt4975SearchMeaningArmsScoped)
)

func mainAt4975RelatedMeaningExcluding(arms string) string {
	tail := strings.ReplaceAll(apitest.MainAt4975RelatedMeaningTail, "$14", "$15")
	tail = strings.Replace(tail, ") arms where ", `) arms where not (coalesce(case when owner_artifact_id is null then 'issue:' || issue_key
                     else 'document:' || owner_artifact_id end, '') = any($14::text[])
      or (kind = 'document' and 'document:' || id = any($14::text[]))
      or (kind = 'ask' and 'ask:' || id = any($14::text[]))) and `, 1)
	return apitest.MainAt4975RelatedMeaningOpener + strings.ReplaceAll(arms, "$18", "$15") + tail
}
