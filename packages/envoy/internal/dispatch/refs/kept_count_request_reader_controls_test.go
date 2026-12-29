package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptChecks struct {
	noMarkCheck, noPendingCheck, noStorageCheck, noDefinitionCheck bool
}

func keptAskCountStatementWith(ctx context.Context, who model.Actor, ids []string, skip keptChecks) (string, []any, error) {
	statement, args, err := keptAskCountStatement(ctx, who, ids)
	if err != nil || skip == (keptChecks{}) {
		return statement, args, err
	}
	checks := keptStoredCountChecks()
	kept := checks[:0]
	for index, check := range checks {
		if index == 3 && skip.noDefinitionCheck || index == 4 && skip.noStorageCheck ||
			index == 5 && skip.noMarkCheck || index >= 6 && skip.noPendingCheck {
			continue
		}
		kept = append(kept, check)
	}
	return keptReadWithBody(statement, args, ids, keptStoredCountBody(kept))
}

func keptControlStatement(ctx context.Context, who model.Actor, ids []string, count string) (string, []any, error) {
	statement, args, err := keptAskCountStatement(ctx, who, ids)
	if err != nil {
		return "", nil, err
	}
	checks := keptStoredCountChecks()
	body := strings.Replace(keptStoredCountBody(checks), keptReaderCount("c"), count, 1)
	return keptReadWithBody(statement, args, ids, body)
}

func keptReadWithBody(statement string, args []any, ids []string, body string) (string, []any, error) {
	body = strings.NewReplacer("$1::text[]", "requested.ids", "$2::text", store.QuoteLiteral(keptAskCountDefinition())).Replace(body)
	requested := `$1::text[]`
	if len(ids) == 1 {
		requested = `array[$1::text]`
	}
	reader := "(select candidate.* from (select " + requested + " as ids) requested cross join lateral (" + body + ") candidate(ask_id, kept_count))"
	call := "public.dispatch_kept_ask_counts_v1(" + requested + ", '" + keptAskCountDefinition() + "', $3::jsonb)"
	if !strings.Contains(statement, call) {
		return "", nil, fmt.Errorf("kept read has no versioned stored-reader call")
	}
	return strings.Replace(statement, call, reader, 1), args, nil
}
