import re,sys
cur=None; d={}
for l in open(sys.argv[1],errors='replace'):
    l=l.replace('\x16','')
    m=re.match(r'=== (?:RUN|NAME|CONT)\s+(\S+)',l)
    if m: cur=m[1]; continue
    m=re.search(r'statements: (\d+)',l)
    if m: d.setdefault(cur,[]).append(int(m[1]))
pairs={}
for k,v in d.items():
    pairs.setdefault(re.sub(r'_of_(100|10)_documents$','',k),{})[re.search(r'_of_(100|10)_doc',k)[1]]=v
for k in sorted(pairs): print(pairs[k], 'EQUAL' if pairs[k].get('10')==pairs[k].get('100') else 'DIFFERENT', k.replace('TestAClosesStatementsDoNotGrowWithTheIssuesDocuments',''))
