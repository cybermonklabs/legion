"""body-next.py: join47/body-next.md, the description at join47/next.sha; runs in join47/next-runs.txt (dead vetlinux static web gazelle norace previous shard1080)."""
S='/legion/scratch/tmp/edit-size.EMSQLO/join47/'; t=open(S+'body-final.md').read()
old='46153a4415aadbd447b753dd2e9ee654da720c54'; new=open(S+'last.sha').read().strip(); at=open(S+'head-next.sha').read().strip()[:8]
R=dict(zip('dead vetlinux static web gazelle norace previous shard'.split(),open(S+'next-runs.txt').read().split()))
U='https://github.com/cybermonklabs/legion/actions/runs/'
def one(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:90]); t=t.replace(a,b)
one(old,new,2)
one(U+'53233688561',U+R['shard']); one(U+'53233693925',U+R['previous'])
one('[dead code]('+U+'53233580961), [vet with and without the test hooks]('+U+'53233584003), [formatting, the production build and the API description]('+U+'53233587537), [page tests and types]('+U+'53233590819).',
 '[dead code]('+U+R['dead']+'), [vet with and without the test hooks]('+U+R['vetlinux']+'), [formatting, the production build and the API description]('+U+R['static']+'), [page tests and types]('+U+R['web']+'), [the build files]('+U+R['gazelle']+').')
one('- The whole document tests, the API tests','- **Documents at their full size:** six tests edit documents near the 1 MiB limit or at the limit on stored parts. They run without the race detector in `docs_norace_whole_document_test`, since the detector makes each of them many times slower: [green at this head]('+U+R['norace']+').\n- The other document tests, the API tests')
one('- **Rollback:** this build','- **Compaction beside a very large waiting edit:** where the waiting parts of a document are too many to merge with its older rows, the compaction leaves those rows as they are, and the document stays readable (`TestACompactionBesideALargeWaitingPartLeavesTheDocumentAsItIs`).\n- **Rollback:** this build')
one('The Verification tab shows no "not confirmed" mark','In the larger run of the head before this one, `TestTheLaneRecordsThePreviousBuildThenTheCandidatesStep/migrate_first` failed: it ran last in a slow shard of `dispatch_twobuild_previous_test`, and the test binary had too little time left for its server to start.\n\nThe Verification tab shows no "not confirmed" mark')
n=t.count('green at this head'); assert n==3,n
t=t.replace('green at this head','green at `%s`'%at)
one('- **At this head:** ','- **At `%s`:** '%at)
one('workflow. The tests of `internal/dispatch/docs`','workflow. Those runs were made at `%s`; the head differs from it in one line of one test. The tests of `internal/dispatch/docs`'%at)
open(S+'body-next.md','w').write(t); print(len(t))
