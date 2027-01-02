# tagged.py <dir> <file>: which other test files of the package use the names that the file declares, and with which tag.
import os,re,sys
d,f=sys.argv[1:3]; src={n:open(os.path.join(d,n)).read() for n in os.listdir(d) if n.endswith('_test.go')}
names=re.findall(r'^(?:func|type|var|const) ([A-Za-z_]\w*)',src[f],re.M)
for n in names:
    use=[g for g,s in src.items() if g!=f and re.search(r'\b'+n+r'\b',s)]
    print(n,[g+('' if s else ' UNTAGGED') for g in use for s in ['testhooks' in src[g].split('\n',1)[0]]])
