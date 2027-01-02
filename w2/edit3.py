import re
W='/legion/scratch/tmp/w2refs/packages/'; R=W+'envoy/'
def sub(p,*pairs,base=R):
    t=open(base+p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a[:90]); t=t.replace(a,b)
    open(base+p,'w').write(t)
sub('cmd/dispatch-seed/refusal_test.go',('''// The seed writes the events after the issues, the documents and the comments. Without this refusal it filled those tables first.
func TestRunRefusesASchemaWithoutTheEventDeliveryStateBeforeWritingARow(''','''// The seed indexes the references after it wrote the issues, the documents and the comments. Without this refusal it fills those tables first.
func TestRunRefusesASchemaWithoutTheRuleOfOwedTextsBeforeWritingARow('''))
p='cmd/dispatch/twobuild_excerpts_test.go'; t=open(R+p).read()
t=re.sub(r'\t(previous|result|store|decisions|legacy)RefsFormsLease\s+= "[^"]+"\n','',t)
a=re.search(r'var formsLeases = .*\n\n',t)[0]; t=t.replace(a,'')
t=t.replace('append([]string{docs.ReferenceExcerptLease, docs.BlockIndexLease}, formsLeases...)','[]string{docs.ReferenceExcerptLease, docs.BlockIndexLease, docs.RefsFormsLease}').replace('append([]string{docs.BlockIndexLease}, formsLeases...)','[]string{docs.BlockIndexLease, docs.RefsFormsLease}')
print(re.findall(r'\w*RefsFormsLease|formsLeases',t)); open(R+p,'w').write(t)
nine=['refs_grammar_owed','block_grammar_owed','refs_decisions_forms_owed','refs_decisions_forms_seed_owed','refs_store_forms_owed','refs_result_forms_owed','refs_one_source_owed','refs_one_source_seed_owed']
p='dispatch/e2e/reset.ts'; t=open(W+p).read()
for n in nine:
    a='  "'+n+'",\n'; assert t.count(a)==1,n; t=t.replace(a,'')
i=t.index('  refs_one_source_seed_cursor: {\n'); j=t.index('  },\n',i)+5; t=t[:i]+t[j:]; open(W+p,'w').write(t)
OLD="""'refs_grammar_owed', 'block_grammar_owed', 'refs_decisions_forms_owed', 'refs_decisions_forms_seed_owed', 'refs_store_forms_owed', 'refs_result_forms_owed', 'refs_one_source_owed', 'refs_one_source_seed_owed', 'refs_one_source_seed_cursor'"""
