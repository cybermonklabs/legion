package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type keptChecks struct {
	noMarkCheck, noPendingCheck, noStorageCheck, noDefinitionCheck bool
}

func keptAskCountStatementWith(ctx context.Context, who model.Actor, ids []string, skip keptChecks) (string, []any, error) {
	if who.Viewer == nil {
		who.Viewer = model.ServerViewer
	}
	statement, args, err := keptAskCountStatement(ctx, who, ids)
	if err != nil {
		return "", nil, err
	}
	for _, check := range []struct {
		skipped bool
		text    string
	}{
		{skip.noMarkCheck, keptMarkCheck},
		{skip.noPendingCheck, keptPendingCheck},
		{skip.noStorageCheck, keptStorageCheck},
		{skip.noDefinitionCheck, keptDefinitionCheck()},
	} {
		if !check.skipped {
			continue
		}
		joined := "\n\t\t\tand " + check.text
		if found := strings.Count(statement, joined); found != 1 {
			return "", nil, fmt.Errorf("the kept ask count's statement holds the check %q %d times, want once", check.text, found)
		}
		statement = strings.Replace(statement, joined, "", 1)
	}
	return statement, args, nil
}
