import json,os,re
p=os.environ['TMPDIR']+'/s18/packages/envoy/internal/dispatch/text/testdata/cases/small-texts.json'
s=open(p).read()
def rep(a,b,n=1):
    global s
    assert s.count(a)==n,(a,s.count(a)); s=s.replace(a,b)
rep('"go": {"why": "takes each line under a table for a row", "code": [], "links": ["[w](dispatch://CORE-1)"]}','"go": {"why": "takes each line under a table for a row, and knows no tables where it looks for links", "code": [], "links": ["[w](dispatch://CORE-1)"]}')
i=s.index('"name": "an indented line in a directive of an unknown type"')
j=s.index('"name": "an indented line in a directive with a label"')
k=s.index('"name": "an indented line under a callout"')
old='opens no block at a directive that it does not know'
s=s[:i]+s[i:j].replace('an indented line in a directive of an unknown type','an indented line in a directive without attributes').replace(old,'opens no block at a directive without attributes')+s[j:k].replace(old,'opens no block at a directive with a label')+s[k:]
rep('"text": "[w]: /a`b\\nCORE-1 and `code` [w]\\n"','"text": "[w]: /a`b\\nCORE-1 and `code` [x][w]\\n"')
rep('"blocks": [["text", "[w]: /a`b\\nCORE-1 and `code` [w]"]],\n    "links": ["[w]"]','"blocks": [["text", "[w]: /a`b\\nCORE-1 and `code` [x][w]"]],\n    "links": ["[x][w]"]')
def row(**k):
    k['name']=k.pop('name')
    out=['  {']
    order=['name','text','refused','blocks','code','links','questions','answers','decision','go']
    body=[f'    {json.dumps(x)}: {json.dumps(k[x],ensure_ascii=False)}' for x in order if x in k]
    return '  {\n'+',\n'.join(body)+'\n  }'
def after(name,*rows):
    global s
    at=s.index(json.dumps(name)); end=s.index('\n  }',at)+4
    s=s[:end]+''.join(',\n'+r for r in rows)+s[end:]
NQ='opens no block at a directive whose value has no double quotes'
after('an indented line in a directive with a label',
 row(name='an indented line in a directive whose value has no quotes',text=':::note{a=b}\n    CORE-1\n',refused=True,blocks=[['text',':::note{a=b}\n    CORE-1']],code=['CORE-1'],go={'why':NQ,'code':[]}),
 row(name='a fence in a directive whose value has no quotes',text=':::note{a=b}\n~~~\nCORE-1\n:::\nCORE-2\n',refused=True,blocks=[['text',':::note{a=b}\n~~~\nCORE-1\n:::\nCORE-2']],code=['CORE-1'],go={'why':NQ+', so the colons do not end the fence','code':['CORE-1','CORE-2']}))
after('an indented line behind a byte order mark',
 row(name='an indented line behind lone carriage returns',text='\r\r    CORE-1\n',blocks=[['code_block','\r\r    CORE-1']],code=['CORE-1'],go={'why':'reads no lone carriage return as the end of a line where it looks for code','code':[]}),
 row(name='characters of more than one byte before a key and a link',text='é😀 `CORE-1` and [é](/u) CORE-2\n',blocks=[['paragraph','é😀 `CORE-1` and [é](/u) CORE-2']],code=['CORE-1'],links=['[é](/u)']))
after('a link in a footnote',
 row(name='a link definition in a callout',text=':::callout{kind="note" title="T"}\n[w]: /u\n[x][w]\n',refused=True,blocks=[['text',':::callout{kind="note" title="T"}\n[w]: /u\n[x][w]']],links=['[x][w]'],go={'why':'knows no directives where it looks for links, so the definition stands in a paragraph','links':[]}))
NA='opens no block at a directive whose value has no double quotes'
after('an ask without an id',
 row(name='an ask whose answer has single quotes',text=":::ask{#q1 answer='CORE-1'}\nx\n:::\n",refused=True,blocks=[['text',":::ask{#q1 answer='CORE-1'}\nx\n:::"]],questions=[['q1','']],answers=['CORE-1'],decision=['1','ask'],go={'why':NA,'questions':[],'answers':[],'decision':['','']}),
 row(name='an ask whose answer has no quotes',text=":::ask{#q1 answer=CORE-1}\nx\n:::\n",refused=True,blocks=[['text',":::ask{#q1 answer=CORE-1}\nx\n:::"]],questions=[['q1','']],answers=['CORE-1'],decision=['1','ask'],go={'why':NA,'questions':[],'answers':[],'decision':['','']}),
 row(name='an ask in a directive without attributes',text=":::word\n:::ask{#q1}\n",refused=True,blocks=[['text',":::word\n:::ask{#q1}"]],questions=[['q1','']],decision=['1','word'],go={'why':'opens no block at a directive without attributes','decision':['2','ask']}),
 row(name='an ask under a leaf directive under a paragraph',text="CORE-1\n::leaf{#x}\n:::ask{#q1}\n",refused=True,blocks=[['text',"CORE-1\n::leaf{#x}\n:::ask{#q1}"]],questions=[['q1','']],decision=['2','ask'],go={'why':'takes a leaf directive for a block of its own where it looks for asks','decision':['3','ask']}))
json.loads(s)
open(p,'w').write(s)
