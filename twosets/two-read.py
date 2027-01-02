import sys,re
name=''
for l in open(sys.argv[1], errors='replace'):
    l=l.replace('\x16','')
    m=re.match(r'=== (?:NAME|RUN|CONT|PAUSE) *(\S*)',l)
    if m: name=m.group(1); continue
    if re.search(r'two_sets_test.go:\d+: (before|once|\d+ messages)',l) or 'FAIL' in l: print(name,'|',l.strip()[:230])
    elif l.lstrip().startswith('--- '): print('   ',l.strip())
