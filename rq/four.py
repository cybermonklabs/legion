import sys,glob,re,collections
d=sys.argv[1]; four=('TestTwoBuildsAnswerEachReaderAlikeWhoeverMaySeeTheBlocks','TestTwoBuildsAnswerBlocksThatJoinTheirDocumentLateAlike','TestTwoBuildsAnswerOneHistoryFromStoresOfTheirOwnAlike','TestTwoBuildsAnswerBlocksThatABackfillGivesTheirNodesAlike')
for f in sorted(glob.glob(d+'/**/test.log',recursive=True)):
    target=re.search(r'(dispatch_twobuild_\w+_test)',f)[1]; L=open(f,errors='replace').read().split('\n')
    for i,l in enumerate(L):
        m=re.search(r'--- (PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)',l)
        if m and m[2].split('/')[0] in four: print(m[1],target,m[2],m[3])
        if m and m[1]!='PASS':
            why=[x.strip() for x in L[max(0,i-3):i+4] if '_test.go:' in x or 'skip' in x.lower()]
            print(m[1],target,m[2],'|',(why or ['?'])[-1][:190])
