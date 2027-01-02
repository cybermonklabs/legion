import subprocess,re,sys
S='packages/proof-editor/src/'
E,F,Q=S+'empty-list-paragraph.ts',S+'footnote-writer.ts',S+'quoted-list-spacing.ts'
M=[
('a task keeps its empty paragraphs',E,'if (item.attrs.checked != null || !opensWithEmptyParagraph(item)) return item;','if (!opensWithEmptyParagraph(item)) return item;'),
('one empty paragraph stays above a block',E,'=== "paragraph" ? first : first - 1;','=== "paragraph" ? first : first;'),
('no empty paragraph goes above words',E,': openingOnItsFirstBlock(node);',': node;'),
('a footnote is not looked into',E,'if (block?.type === "blockquote" || block?.type === "footnoteDefinition") {','if (block?.type === "blockquote") {'),
('a quote is not looked into',E,'if (block?.type === "blockquote" || block?.type === "footnoteDefinition") {','if (block?.type === "footnoteDefinition") {'),
('a task counts as a bare marker',E,'return typeof first?.checked !== "boolean" || next === undefined || next.type === "list";','return true;'),
('an empty task counts as no bare marker',E,'return typeof first?.checked !== "boolean" || next === undefined || next.type === "list";','return typeof first?.checked !== "boolean";'),
('a quote gets the blank line too',E,'if (right.type !== "blockquote" && opensWithABareMarker(right)) return 1;','if (opensWithABareMarker(right)) return 1;'),
('the blank line below no words too',E,'left.type !== "paragraph" || !left.children?.length) return;','left.type !== "paragraph") return;'),
('the footnote step asks for a footnote too',F,'(node.type !== "list" || nonInterruptingSublistJoin(above, node, parent, state) !== 1)','nonInterruptingSublistJoin(above, node, parent, state) !== 1'),
('the footnote step leaves quotes out',F,'(node.type === "footnoteDefinition" || node.type === "blockquote")','node.type === "footnoteDefinition"'),
('the sign alone in a spaced item too',Q,'parent.spread || !opensWithABareMarker(quote)','!opensWithABareMarker(quote)'),
('the sign alone above each quote',Q,'parent.spread || !opensWithABareMarker(quote)','parent.spread'),
('the sign alone below no words too',Q,'const isBelowWords = above?.type === "paragraph" && !!above.children?.length;','const isBelowWords = above?.type === "paragraph";'),
('the sign alone below any block',Q,'const isBelowWords = above?.type === "paragraph" && !!above.children?.length;','const isBelowWords = true;'),
]
def run():
    o=subprocess.run(['bun','test','--timeout','60000','tests/written-lists.test.ts','tests/empty-list-paragraph.test.ts'],cwd='packages/proof-editor',capture_output=True,text=True).stderr
    return re.findall(r'^ *(\d+) fail',o,re.M),re.findall(r'^\(fail\) (.*)',o,re.M)
print('unbroken',run()[0],flush=True)
for name,f,a,b in M:
    s=open(f).read()
    if s.count(a)!=1: print('NOT FOUND',name,s.count(a)); continue
    open(f,'w').write(s.replace(a,b)); n,t=run(); open(f,'w').write(s)
    print('caught' if n and n[0]!='0' else 'MISSED',n,name,'|',(t or [''])[0][:110],flush=True)
