# header.py <directory with the second wave's migrations>: each drop file says what a row that still stands in its table means
import sys,glob,os
d=sys.argv[1]; left='refs_grammar_owed block_grammar_owed refs_decisions_forms_owed refs_decisions_forms_seed_owed refs_store_forms_owed refs_result_forms_owed refs_one_source_owed refs_one_source_seed_owed'.split()
copied="20270101050002 copied what waited in it into refs_forms_owed.\n"
stands="-- A row that stands here is no waiting work: that copy left the rows in place.\n"
more={
 'refs_grammar_owed': "-- A row that stands here is no waiting work: 20270101050002 copied the rows of before, and from\n-- 20270101050001 on the functions that filled this table wrote the same row into refs_forms_owed.\n",
 'refs_decisions_forms_owed': stands+"-- The triggers that 20270101050003 to 20270101050006 dropped could add rows after the copy. Each asks for a\n-- second read of a text that refs_forms_owed owed at the same write.\n",
 'refs_one_source_seed_owed': stands+"-- The seed of an older server could add rows after the copy. Their texts are in refs_forms_owed too, because\n-- that file also owed each text of a kind whose seed had not ended.\n",
}
for t in left:
    f,=glob.glob(f'{d}/202701020400*_drop_{t}.up.sql'); s=open(f).read(); head,nl,rest=s.partition('\n--\n-- No .down.sql')
    assert nl and 'no waiting work' not in s,(t,s[:200])
    assert t=='refs_grammar_owed' or head.endswith(copied.strip()),head
    open(f,'w').write(head+'\n'+more.get(t,stands)+'--\n-- No .down.sql'+rest)
    print(os.path.basename(f))
