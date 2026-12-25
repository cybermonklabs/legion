//go:build e2e

package storetest

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func init() {
	templateSteps = append(templateSteps, "select 1")
	templateForm = strings.Join(slices.Concat([]string{testdb.WithoutJIT("<template>")}, templateSteps, searchIndexStatements(), retiredIndexSteps()), "\n")
}
