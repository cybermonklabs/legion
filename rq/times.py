import re,sys
for n in sys.argv[1:]:
    t=re.sub(r'\x1b\[[0-9;]*[A-Za-z]','',open(n,errors='replace').read()).replace('\r','\n')
    print(n,re.findall(r'--- (PASS|FAIL): TestANewBlockOfASpecThatShrank\S* \(([\d.]+)s\)',t), re.findall(r'documents_test_shard_2\S*\s+((?:PASSED|FAILED)[^\n]*)',t)[-1:])
