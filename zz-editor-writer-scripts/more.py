import json
T={
"c1":"a `b\n:::callout{}\nc` d","c2":"> a `b\n> ::c` d","c3":"> a `b\n> :c{}` d","c4":"a `b\n::c` d","c5":"a `b\n:::\nc` d",
"c6":"a | `b\n--|--\nc` d","c7":"a `b | c\n--|--\nc` d","c8":"**a | `b\n--|--\nc`** d","c9":"a `b\n<meta x>\nc` d","c10":"a `b\n<script/>\nc` d",
"c11":"a `b\n<div>\nc` d","c12":"a `b\n[^x]: c` d","c13":"a `b\n***c` d","c14":"a `b\n==` d","c15":"a `b\n1) c` d","c16":"a `b\n- c` d","c17":"a ````b\n~~~c```` d",
"c18":"a `b\n   --c` d","c19":"a <b>\\\n`c\n--d` e","c20":"- a\n  - b `c\n    --d` e","c21":"a `b\n--c` d `e\n#f` g","c22":"a [b `c\n--d`](u) e","c23":"a `b\n-----|` d",
"c24":"a `b\\\n--c` d","c25":"| a `b--c` |\n| - |","c26":"a\\\n`b\n--c` d","c27":"x `a | b\n--- | --- | c` d","c28":"a `b\n</x>\nc` d","c29":"a `b\n-\nc` d",
"c30":":::callout{}\na `b\n--c` d\n:::","c31":"> - a `b\n>   --c` d","c32":"a `\n--c` d","c33":"a `b\n` d","c34":"a ` b\n--c ` d",
}
for k,v in T.items(): print(json.dumps({"id":k,"md":v}))
