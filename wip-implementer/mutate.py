B='packages/envoy/internal/dispatch/'
def edit(p, pairs):
    s=open(p).read()
    for o,n,*c in pairs:
        c=c[0] if c else 1
        assert s.count(o)==c,(p,s.count(o),o[:140]); s=s.replace(o,n)
    open(p,'w').write(s)
edit(B+'api/issues/rank_order.go',[
('err != nil || taken.RowsAffected() == 0 || pending.order.Unread != nil','err != nil || taken.RowsAffected() < 0 || pending.order.Unread != nil'),
('s.Clock().NewTimer(rankOrderLook)','s.Clock().NewTimer(24 * time.Hour)'),
('s.Clock().WithTimeout(store.WithSystemWork(ctx), rankOrderRead)','context.WithCancel(store.WithSystemWork(ctx))',3),
('store.LockRows(ctx, tx, `select 1 from projects where key = $1 for no key update`, project)','tx.Exec(ctx, `select 1 from projects where key = $1`, project)'),
("and payload->'changed' ? $2\n","and payload->'changed' ? $2 and jsonb_typeof(payload->'rank_order') = 'object'\n"),
("where i.project_key <> $1 and exists (select from told)","where i.project_key <> $1 and exists (select from told)\n\t\t\t  and not exists (select from delivery_rank_order_wakes w where w.writer = 0 and w.project_key = i.project_key)"),
])
edit(B+'api/issues/issuekit/issue_write_decide.go',[
('input.Rank != nil && (w.columns.rankPlaced.Rank != before.Rank || len(w.columns.rankPlaced.Rewritten) > 0)','input.Rank != nil'),
('w.decided.parentChanged || w.columns.linksMoved ||','w.decided.parentChanged || w.columns.linksMoved || read.Waits.Provided ||'),
('deliveryrank.Seed{Issue: blocker, Moves: moves}','deliveryrank.Seed{Issue: blocker, Gate: true, Moves: moves}'),
])
edit(B+'api/issues/issuekit/issue_create.go',[('deliveryrank.Seed{Issue: blocker, Moves: true}','deliveryrank.Seed{Issue: blocker, Gate: true, Moves: true}')])
edit(B+'deliveryrank/affected.go',[('bool_or(a.moves and (','bool_or((select bool_or(moves) from seeds) and (')])
edit(B+'api/core/controller_feed_rows.go',[('order by p.key for no key update of p','order by p.key desc for no key update of p')])
