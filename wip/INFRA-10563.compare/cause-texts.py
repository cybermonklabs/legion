import re,sys,json,os
plan,out=sys.argv[1:3]
names={1:"escape-before-a-space-and-a-mark",2:"definition-that-nothing-uses",3:"carriage-return",4:"html-over-two-lines",5:"definition-beside-an-item",6:"spaced-item-that-opens-with-a-block",7:"empty-typed-block-in-an-item",8:"footnote-with-its-body-below",9:"space-at-the-edge-of-a-mark",10:"list-on-the-line-of-a-footnote",11:"list-before-a-block-in-a-quote",12:"backslash-beside-a-mark",13:"colons-in-code-in-a-typed-block",14:"footnote-name-with-a-space",15:"carriage-return-reference",16:"byte-order-mark",17:"checkbox-before-a-comment-and-a-heading",18:"spaces-alone-in-code-in-a-footnote",19:"pipes-above-a-table-in-an-item",21:"checkbox-below-its-bullet",22:"dash-after-a-definition",23:"nested-empty-bullets",24:"heading-with-a-comment-over-two-lines",25:"backticks-in-a-code-span-over-two-lines",26:"line-break-in-inline-code",27:"definition-that-a-link-uses"}
had=set(); lines=open(plan).read().split('\n'); seen={}
for l in lines[38:88]:
    m=re.match(r'(?:(\d+)\. |\*\*Cause (\d+):)',l)
    if not m: continue
    n=int(m.group(1) or m.group(2))
    if n not in names: continue
    texts=[]
    for c in re.finditer(r'(?<!`)(`+)(?!`)(.+?)(?<!`)\1(?!`)',l):
        t=c.group(2).strip()
        if t.startswith('"') and t.endswith('"') and len(t)>2:
            try: t=json.loads(t); texts+=[t] if t not in had else []; had.add(t)
            except ValueError as e: print('NOT JSON',n,t,e)
    seen[n]=texts
extra={"nested-item-before-an-emoji":[">- [^g]:\n>✅     "],"footnote-that-looks-like-a-directive":[">- [^f]:lout{}\n> -      code\n>\n>"]}
os.makedirs(out,exist_ok=True); count=0
for name,texts in [(names[n],seen.get(n,[])) for n in sorted(names)]+list(extra.items()):
    if not texts: print('NO TEXT',name)
    for i,t in enumerate(texts):
        f=name+(f"-{i+1}" if len(texts)>1 else "")+".md"; open(os.path.join(out,f),'w',newline='').write(t); count+=1
def cell(ty,text,span=1): return {"type":ty,"attrs":{"colspan":span,"rowspan":1,"colwidth":None,"alignment":None},"content":[{"type":"paragraph","content":[{"type":"text","text":text}]}]}
docs={"cell-over-two-columns":[{"type":"table","content":[{"type":"table_header_row","content":[cell("table_header",t) for t in ("h1","h2","h3")]},{"type":"table_row","content":[cell("table_cell","c1",2),cell("table_cell","c3")]}]}],
"bold-on-a-space":[{"type":"paragraph","content":[{"type":"text","text":"a"},{"type":"text","text":" ","marks":[{"type":"strong","attrs":{"marker":"*"}}]},{"type":"text","text":"b"}]}]}
for n,c in docs.items(): open(os.path.join(out,n+".json"),'w').write(json.dumps({"type":"doc","content":c},indent=2)+"\n"); count+=1
print(count,'files')
