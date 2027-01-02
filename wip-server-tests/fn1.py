"""fn1.py <path part> <function> [edit head]: a declaration, as it stands or after the edit."""
import json,re,sys
d=json.load(open('/tmp/srv-10462/t.json'))
if len(sys.argv)>3: d.update(json.load(open(f'/tmp/srv-10462/edit.{sys.argv[3]}.json')))
for p,t in d.items():
    if sys.argv[1] in p:
        for m in re.finditer(r'(?ms)^(?:func (?:\([^)]*\) )?|var |const |type )'+sys.argv[2]+r'\b.*?(?=^(?:func|var|const|type|//)\b|^//|\Z)',t): print('##',p[-60:]); print(m[0])
