import re
D='packages/envoy/internal/dispatch/delivery/'
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def one(s,a,b):
    assert s.count(a)==1,(s.count(a),a[:90]); return s.replace(a,b)
s=rd('/legion/scratch/tmp/rec/pfirst.go')
it=iter([1,0,0]); s=re.sub(r'^<<<<<<< .*?\n(.*?)^=======\n(.*?)^>>>>>>> .*?\n',lambda m:m.group(1+next(it)),s,flags=re.S|re.M)
wr(D+'p_first_lock_order_test.go',s)
p=D+'pull_request_heads.go'; s=rd(p)
s=one(s,'''	if credit.repo != "" {
		head.Repo = credit.repo
	} else if completes {
		before, err := attributionBefore(ctx, tx, head.Repo, head.Number)
		if err != nil {
			return headPreparation{}, err
		}
		prepared.credited = before.issue
	}
''','''	head.Repo = cmp.Or(credit.repo, head.Repo)
''')
if '"cmp"' not in s: s=one(s,'import (\n','import (\n\t"cmp"\n')
wr(p,s)
p=D+'stored_heads.go'; s=rd(p)
s=one(s,'func shareHeadLinkReadOf(','''var lockItemSources = `
	select public.lock_unfound_item_sources($1::text[], $2::bigint[], $3::text[],
		array(select ` + store.GitHubItemNamed("cited.url") + ` from unnest($4::text[]) cited(url) where ` + store.GitHubItemOfLink("cited.url") + ` is not null))`

func lockUnfoundItemSources(ctx context.Context, tx pgx.Tx, repos []string, numbers []int, storing ...itemSources) error {
	keys, cited := []string{}, []string{}
	for _, sources := range storing {
		keys, cited = append(keys, sources.keys...), append(cited, sources.cited...)
	}
	if _, err := tx.Exec(ctx, lockItemSources, repos, numbers, keys, cited); err != nil {
		return fmt.Errorf("lock the issues and links that %d pull requests name before they are stored: %w", len(numbers), err)
	}
	return nil
}

func shareHeadLinkReadOf(''')
wr(p,s)
p=D+'several_items_lock_test.go'; s=rd(p)
s=s.rstrip('\n')+'''

func lockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	if err := lockNamedPullHeads(ctx, tx, repos, numbers, nil, nil); err != nil {
		return err
	}
	return markPullRequestWriter(ctx, tx, repos, numbers)
}
'''
wr(p,s)
p=D+'xid_window_test.go'; s=rd(p)
s=one(s,'XidWindowOf(7,','XidWindowOf(6,'); s=one(s,'XidWindowOf(16,','XidWindowOf(15,')
a='''"issue.pull_request_attribution_changed events and unparking the owed link read, "+
			"the write of the delivery row's issue, and the COMMIT"'''
assert s.count(a)==2,s.count(a)
s=s.replace(a,'''"issue.pull_request_attribution_changed events and unparking the owed link read, and the COMMIT"''')
wr(p,s)
p=D+'attribution_after_merge_test.go'; s=rd(p); print('unread const in after merge:', 'itemClaimDeliveryUnread' in s)
