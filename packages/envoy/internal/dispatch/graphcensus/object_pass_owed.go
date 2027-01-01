package graphcensus

import (
	"context"
	"fmt"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func EventsOweObjectPass(ctx context.Context, q store.Queryer, after, through int64) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, eventsOweObjectPass, after, through).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether an event after %d leaves a row with no node or a node with no row: %w", after, err)
	}
	return owed, nil
}

var eventsOweObjectPass = `
	with named as (
		select coalesce(array_agg(e.issue_key) filter (where e.type = 'issue.created'), '{}') as issues,
		       coalesce(array_agg(e.payload->'artifact'->>'id') filter (where e.type = 'artifact.created'), '{}') as documents,
		       coalesce(array_agg(e.payload->>'id') filter (where e.type = 'ask.opened'), '{}') as asks,
		       coalesce(array_agg(e.payload->>'id') filter (where e.type in ('message.created', 'message.answered')), '{}') as messages,
		       coalesce(array_agg(e.payload->'artifact'->>'ref_key') filter (where e.type = 'artifact.removed'), '{}') as removed,
		       coalesce(array_agg(e.payload->'artifact'->>'ref_key') filter (where e.type = 'artifact.created'), '{}') as created
		from events e
		where e.id > $1 and e.id <= $2
		  and e.type in ('issue.created', 'artifact.created', 'ask.opened', 'message.created', 'message.answered', 'artifact.removed')
	)
	select exists (select 1 from named c join issues i on i.key = any(c.issues) where ` + unmarked(graphstore.KindIssue, "i.key") + `)
	    or exists (select 1 from named c join artifacts a on a.issue_key = any(c.issues)
		where octet_length(a.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + ` and ` + unmarkedDocument("a", "") + `)
	    or exists (select 1 from named c join artifacts a on a.id::text = any(c.documents)
		where octet_length(a.ref_key) <= ` + strconv.Itoa(graphstore.MaxAddressBytes) + ` and ` + unmarkedDocument("a", "") + `)
	    or exists (select 1 from named c join asks k on k.id::text = any(c.asks) where ` + unmarked(graphstore.KindAsk, "k.id::text") + `)
	    or exists (select 1 from named c join messages m on m.id::text = any(c.messages) where ` + unmarked(graphstore.KindMessage, "m.id::text") + `)
	    or exists (select 1 from named c join graph_nodes n on n.kind = '` + graphstore.KindArtifact + `' and n.id = any(c.removed)
		where ` + orphanedDocumentNode("n") + `)
	    or exists (select 1 from (
			select named_address.ref from named c cross join lateral unnest(c.removed || c.created) as named_address (ref)
			union
			select a.ref_key from named c join artifacts a on a.id::text = any(c.documents)
		) addressed
		cross join lateral (` + refs.StaleLensesOnSQL(`1`, `addressed.ref`) + `
			limit 1
		) stale_lens)`
