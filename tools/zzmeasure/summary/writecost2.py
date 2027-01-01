# writecost2.py <out.json>: write-ahead log of comment writes under five sets of indexes, each on its own copy of the seeded database
import json,subprocess,sys,random,uuid
A='postgres://postgres@127.0.0.1:55784/%s?sslmode=disable'
def run(sql,db='zz_w'):
    r=subprocess.run(['psql',A%db,'-qAtX','-v','ON_ERROR_STOP=1'],input=sql,capture_output=True,text=True)
    if r.returncode: sys.exit(r.stderr[-1500:])
    return r.stdout
refs_c='create index zz_w_refs on refs (to_kind, to_id collate "C") include (from_kind, from_id, kind, created_at)'
cbr_c='create index zz_w_cbr on comment_block_refs (to_kind, to_id collate "C", (comment_id::text)) include (comment_id, block_id, kind, created_at)'
cb=['create unique index zz_w_cb on comment_blocks (comment_id, block_id) include (position)','alter table comment_blocks drop constraint comment_blocks_pkey']
old_range='drop index refs_to_block_range, comment_block_refs_to_block_range'; old_to='drop index refs_to, comment_block_refs_to'
STATES={'today':[], 'comment_blocks alone':cb, 'links, both old and new':[refs_c,cbr_c,old_range], 'links, new alone':[refs_c,cbr_c,old_range,old_to], 'all, new alone':cb+[refs_c,cbr_c,old_range,old_to]}
H='set session_replication_role = replica; set statement_timeout = 0;'
info=run("select pg_size_pretty(pg_database_size('zz_base')); show wal_level; select count(*) from comment_blocks; select count(*) from comment_block_refs; select count(*) from refs",'zz_base').split('\n'); print(info,flush=True)
targets=[t for t in run("select to_id from refs where to_kind = 'issue' group by to_id order by md5(to_id) limit 3000",'zz_base').split('\n') if t]
print('targets',len(targets),flush=True)
def create(rng,n,blocks,mentions):
    out=[]
    for _ in range(n):
        cid=str(uuid.UUID(int=rng.getrandbits(128),version=4)); ts='{'+','.join(rng.sample(targets,mentions))+'}'
        out.append("""begin;insert into refs (from_kind, from_id, to_kind, to_id, created_at) select 'comment', '%s', 'issue', t, now() from unnest('%s'::text[]) t;
insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
 select '%s'::uuid, 'b'||lpad(n::text,7,'0'), 'comment/%s#b'||lpad(n::text,7,'0'), n, 'paragraph', md5(n::text)||md5(n::text), repeat('An excerpt. ',10), now(), 1, now() from generate_series(1,%d) n;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at)
 select '%s'::uuid, 'b'||lpad((1+n%%%d)::text,7,'0'), 'comment/%s#b'||lpad((1+n%%%d)::text,7,'0'), 'issue', t, 'mentions', now() from unnest('%s'::text[]) with ordinality u(t,n);commit;"""%(cid,ts,cid,cid,blocks,cid,blocks,cid,blocks,ts))
    return out
CASES={'new comment, 1 block, 1 mention':lambda r:create(r,400,1,1),'new comment, 10 blocks, 50 mentions':lambda r:create(r,60,10,50),
 'edit that moves 10 blocks':lambda r:["update comment_blocks set position = position + 1 where comment_id = '%s';"%w.split("'comment', '")[1].split("'")[0] for w in create(r,60,10,50)]}
res={}
for state,ddl in STATES.items():
    run('drop database if exists zz_w','postgres'); run('create database zz_w template zz_base strategy file_copy','postgres')
    run(H+';'.join(ddl+['']))
    run('vacuum (analyze) refs'); run('vacuum (analyze) comment_block_refs'); run('vacuum (analyze) comment_blocks'); run('checkpoint')
    for case,make in CASES.items():
        rng=random.Random('work '+('new comment, 10 blocks, 50 mentions' if case.startswith('edit') else case)); work=make(rng)
        warm=make(random.Random('warm '+case))[:20] if case.startswith('new') else []
        run(H+''.join(warm))
        got=run(H+'select pg_current_wal_insert_lsn() as a \\gset\nselect n_tup_hot_upd, n_tup_upd from pg_stat_user_tables where relname=\'comment_blocks\';\n'+''.join(work)+"\nselect pg_current_wal_insert_lsn() - :'a'::pg_lsn;")
        hot=run("select pg_stat_force_next_flush(); select n_tup_hot_upd||' of '||n_tup_upd from pg_stat_user_tables where relname='comment_blocks'").split('\n')[1]
        res[state,case]=int(got.strip().split('\n')[-1])/len(work); print(state,'|',case,'|',round(res[state,case]),'| hot',hot,flush=True)
    sizes=run("select relname||' '||pg_size_pretty(pg_relation_size(oid)) from pg_class where relname in ('refs_to','comment_block_refs_to','refs_to_block_range','comment_block_refs_to_block_range','comment_blocks_pkey','zz_w_refs','zz_w_cbr','zz_w_cb') order by 1"); print('  ',sizes.replace('\n','; '),flush=True)
run('drop database zz_w','postgres'); json.dump([[list(k),v] for k,v in res.items()],open(sys.argv[1],'w'))
for case in CASES:
    print('\n'+case)
    for s in STATES: print('  %-26s %8d bytes for each  %+4d %%'%(s,res[s,case],round(100*(res[s,case]/res['today',case]-1))))
