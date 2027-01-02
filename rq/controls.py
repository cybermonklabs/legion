import sys; sys.path.insert(0,'/legion/scratch/tmp/rq')
from mk import *
parent=sys.argv[1]
import re
def one_queue(s):
    # the functions owe the old queue alone
    out=re.sub(r"  insert into refs_forms_owed .*?enqueued_at = excluded\.enqueued_at;\n","",s,flags=re.S); assert out!=s and 'insert into refs_forms_owed' not in out; return out
def no_copy(s):
    i=s.index('insert into refs_forms_owed'); return s[:i]
def no_rule(s):
    return sub('"rule <= " + strconv.Itoa(RefsFormsRule)','strconv.Itoa(RefsFormsRule) + " = 1"')(s)
def sweep_scopes(s):
    return sub("where o.kind <> 'scope' and ","where ")(s)
red=commit(parent,{
  M+'20270101050001_refs_scopes_owe_both_queues.up.sql':one_queue,
  M+'20270101050002_refs_forms_owed_takes_waiting_texts.up.sql':no_copy,
  'packages/envoy/internal/dispatch/refs/rebuild.go':lambda s:sweep_scopes(no_rule(s)),
},'control: one queue, no copy, no rule, sweep takes scopes')
drop=commit(parent,{M+'20270101059999_control_drop.up.sql':'drop table refs_one_source_owed;\n'},'control: the table the release before names is gone')
print('red',red); print('drop',drop)
