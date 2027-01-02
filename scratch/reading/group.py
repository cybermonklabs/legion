import re,sys
sys.argv[2:]=[sys.argv[2],'400','4']
src=open(sys.argv[1],errors='replace').read(); step=sys.argv[2]
a=[m.end() for m in re.finditer(r'(?m)^=== '+step+r' \d+$',src)][-1]; n=re.search(r'(?m)^=== [A-Z]+ \d+$',src[a:]); t=src[a:a+n.start()]
rows=[]
for part in re.split(r'\n    generated_test.go:\d+: ',t)[2:]:
    head,_,rest=part.partition('\n'); m=re.match(r'(\d+) × (.*)',head)
    e=re.findall(r'- (.*)\n\s+text:   (.*)\n\s+detail: (.*)',rest); rows.append((int(m[1]),m[2],e))
G=[('A typed id',r'blockId must be a string'),('B line in refusal text',r'another refusal: outside Proof schema: (typed block directives use|line 0, …, continues)'),
('C definitions as paragraphs',None),('D empty paragraph place',r'paragraph: empty true, no byte true'),('E no list',r'no list from one copy'),
('F half a letter',r'a block stands at|a paragraph reads back holding'),('G table header place',r'table_header|table_row'),('H spread',r'reads back with spread'),
('I ask order',r'broken typed blocks'),('J cannot create node',r"editor's code ended"),('K end of quote/item/list further true',r'the end of \w+: further true'),
('L end further false',r'the end of \w+: further false'),('M other words',r'other words'),('N code',r'stands in code'),('O start',r'another start'),('P written place',r'another place in the written text'),
('Q attribute list core null',r'another attribute: /0 (bullet|ordered)_list: '),('R attribute of list_item',r'list_item: '),('S deep nesting',None)]
def group(c,e):
    if 'another block' in c and e:
        d=e[0][2]; ed=d.split('; the editor: ')[1] if '; the editor: ' in d else ''
        if re.search(r'paragraph "\[[^]]*\]: ',ed): return 'C definitions as paragraphs'
        if d.startswith('in "" []'): return 'S deep nesting'
        return 'X block'
    for name,p in G:
        if p and re.search(p,c): return name
    return 'Z '+c[:90]
out={}
for c,k,e in rows:
    o=out.setdefault(group(k,e),[0,[]]); o[0]+=c; o[1]+=[(len(x[1]),x[1],x[2],k) for x in e]
for k,(c,e) in sorted(out.items(),key=lambda x:-x[1][0]):
    e.sort(); print(f'{c:5} {k}'); 
    for x in e[:int(sys.argv[4]) if k[0] in 'XZRSOPML' else 1]: print('       ',x[1][:140],'|',x[2][:300])
