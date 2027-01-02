import sys,re
d=sys.argv[1]
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
p=d+'/accepted.go'; s=open(p).read(); m=list(H.finditer(s)); assert len(m)==1
s=s[:m[0].start()]+m[0].group(2)+'}, {\n'+m[0].group(1)+s[m[0].end():]
open(p,'w').write(s)
p=d+'/migrate.go'; s=open(p).read(); m=list(H.finditer(s)); assert len(m)==1
ours,theirs=m[0].groups(); arch=theirs.split('\n')[0]+'\n'; assert arch.strip().startswith('// arch:')
call='\t\t_, err = tx.Exec(ctx, migration.SQL)\n'; assert ours.count(call)==1
s=s[:m[0].start()]+ours.replace(call,arch+call)+s[m[0].end():]
open(p,'w').write(s)
p=d+'/rollback_test.go'; s=open(p).read(); m=list(H.finditer(s)); assert len(m)==2
c=m[0].group(2)
a='''// that holds the migrations before the record's own, whose names the check reads (previousNames). For
// a compiled-in record the migrations are those this commit embeds; for the probe's record the
// migration is probeSQL. The record'''
assert c.count(a)==1
c=c.replace(a,'''// that holds each of the record's words and the migrations before the record's own, whose names the
// check reads (previousNames). For a compiled-in record the migrations are those this commit embeds;
// for the probe's record the migration is probeSQL. The record''')
t=m[1].group(2); g='\t\tgitRepository(t, before, map[string]string{path: list[i].SQL})\n'; assert t.count(g)==1
t=t.replace(g,'''\t\tif len(record.words) > 0 {
\t\t\tbefore[daemon+"/store/words.go"] = "package store\\n\\n// " + strings.Join(record.words, "\\n// ") + "\\n"
\t\t}
'''+g)
s=s[:m[0].start()]+c+s[m[0].end():m[1].start()]+t+s[m[1].end():]
open(p,'w').write(s)
