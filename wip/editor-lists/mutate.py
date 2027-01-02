"""mutate.py <packages/proof-editor of a copy>: breaks each part of the spacing of quoted lists, one at a time, and runs the tests on it"""
import subprocess,sys,re
E=sys.argv[1]; L=f'{E}/src/quoted-list-spacing.ts'
M=[
 ('a typed block is not seen','inTypedBlock: outermost >= 0 &&','inTypedBlock: false &&'),
 ('a footnote is not seen','inFootnote: footnote >= 0,','inFootnote: false,'),
 ('a quote in a footnote is not seen','quotedInFootnote: footnote >= 0 &&','quotedInFootnote: false &&'),
 ('words never run in','if (CONTAINERS.has(left.type) && runsIntoTheBlockAbove(right, left)) return 1;',''),
 ('every block runs in','if (OPENS_BELOW_WORDS.has(block.type)) return false;',''),
 ('a tag counts as words','!OPENS_AN_HTML_BLOCK.test(first.value)','false'),
 ('an underlined heading is not seen','if (block.type === "heading" && !isUnderlined(block)) return false;','if (block.type === "heading") return false;'),
 ('every heading runs in','if (block.type === "heading" && !isUnderlined(block)) return false;',''),
 ('a table below a table','(block.type === "table" && lastLeafOf(above)?.type === "table")','false'),
 ('a list, a quote or a footnote is another block','CONTAINERS.has(right.type) ? "container" : "block"','"block"'),
 ('every block is a container','CONTAINERS.has(right.type) ? "container" : "block"','"container"'),
 ('the outer list stands for the inner one','return innermostListEnding(last, stack) ?? {','return {'),
 ('a list that ends a footnote is not seen','return innermostListEnding(block.children?.at(-1), [...stack, block.type]);','return undefined;'),
 ('a list that ends a footnote shows its spread','return innermostListEnding(block.children?.at(-1), [...stack, block.type]);','return innermostListEnding(block.children?.at(-1), stack);'),
 ('the spread is always written','!!marking.marked.spread && !showsItsSpread(marking)','!!marking.marked.spread'),
 ('the spread is never written','!!marking.marked.spread && !showsItsSpread(marking)','false'),
 ('a list in a footnote shows its spread','    !inFootnote &&\n',''),
 ('a list shows its spread below an inner list','.some((item) => item.children?.at(-1)?.type !== "list")','.length > 0'),
 ('a blank stays below a tight list','marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined','undefined'),
 ('a blank goes below any tight list','marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined','marking && !marking.marked.spread ? 0 : undefined'),
 ('a blank goes below a spread list too','marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined','marking?.blanks === 1 ? 0 : undefined'),
 ('a quote that ends the item, in a panel','belowAQuote ? fewest + 1 : fewest','fewest'),
 ('a footnote that ends the item','place.quotedInFootnote || last?.type === "footnoteDefinition" ? item : ending.list','place.quotedInFootnote ? item : ending.list'),
 ('the item in a quoted footnote','place.quotedInFootnote || last?.type === "footnoteDefinition" ? item : ending.list','last?.type === "footnoteDefinition" ? item : ending.list'),
 ('a panel in a footnote','(below === "container" || place.inTypedBlock)) {','below === "container") {'),
 ('a container in a footnote','(below === "container" || place.inTypedBlock)) {','place.inTypedBlock) {'),
 ('the end of a footnote as its middle','below !== "end" && place.inFootnote','place.inFootnote'),
 ('one blank before a container','below === "container" ||\n','false ||\n'),
 ('one blank in a panel','(below === "block" && place.inTypedBlock)','false'),
 ('an inner list between two items','innermostListEnding(last, stack) && (quoted || inTypedBlock)','false'),
 ('an inner list between two items of a plain footnote','innermostListEnding(last, stack) && (quoted || inTypedBlock)','innermostListEnding(last, stack)'),
 ('an inner list between two items of a panel in a footnote','(quoted || inTypedBlock)','quoted'),
 ('a footnote between two items','if (quoted && last?.type === "footnoteDefinition") {','if (false) {'),
 ('items of a footnote','return inFootnote ? { marked: item, blanks: 1, stack } : undefined;','return undefined;'),
 ('words below a quote or a footnote','CONTAINERS.has(left.type) && runsInto','left.type === "list" && runsInto'),
 ('the end of a list in an item','parent?.type !== "listItem" &&',''),
 ('the end of a list in a footnote','parent?.type !== "footnoteDefinition" &&',''),
 ('a list that does not end its container','parent?.children.at(-1) === block','true'),
 ('a list at the end, outside quotes','if (!endsItsContainer || !placeOf(state.stack).quoted) return written;','if (!endsItsContainer) return written;'),
 ('nothing at the end','return written + "\\n".repeat(marking.blanks);','return written;'),
 ('the footnote keeps the plain handler','if (footnoteDefinition !== undefined) {','if (false) {'),
 ('two blocks of an item do not show its spread','if (at > 0 && blanksBetween(blocks[at - 1], block, stack) !== 0) return true;','if (stack.at(-1) !== "listItem" && at > 0 && blanksBetween(blocks[at - 1], block, stack) !== 0) return true;'),
 ('any two blocks have a blank line between them','at > 0 && blanksBetween(blocks[at - 1], block, stack) !== 0','at > 0'),
 ('blocks of a panel or a footnote do not show the spread','return holdsABlankLine(block.children, [...stack, block.type]);','return false;'),
 ('the blocks of a panel stand in no panel','holdsABlankLine(block.children, [...stack, block.type])','holdsABlankLine(block.children, stack)'),
 ('a panel does not show the spread','if (block.type !== "footnoteDefinition" && block.type !== "containerDirective") return false;\n    if','if (block.type !== "footnoteDefinition") return false;\n    if'),
 ('an empty panel does not show the spread','if (holdNothing(block.children)) return block.type === "containerDirective";','if (holdNothing(block.children)) return false;'),
 ('an empty footnote shows the spread','if (holdNothing(block.children)) return block.type === "containerDirective";','if (holdNothing(block.children)) return true;'),
 ('one empty paragraph is a block','return !rest.length && (!only || (only.type === "paragraph" && !only.children?.length));','return !rest.length && !only;'),
 ('below an empty footnote as below any','(last?.type === "footnoteDefinition" && holdNothing(last.children));','false;'),
 ('between items below an empty footnote as below any','blanks: holdNothing(last.children) ? 1 : 2','blanks: 2'),
]
only=sys.argv[2:] 
missed=0
for name,a,b in M:
    if only and not any(o in name for o in only): continue
    s=open(L).read()
    if s.count(a)!=1: print('NO MATCH',name,s.count(a),flush=True); missed+=1; continue
    open(L,'w').write(s.replace(a,b))
    try:
        r=subprocess.run(['bun','test','tests/written-lists.test.ts','--timeout','60000'],cwd=E,capture_output=True,text=True,timeout=280)
        o=r.stdout+r.stderr; fails=re.findall(r'^\(fail\) (.*?) \[',o,re.M); n=re.search(r'^\s*(\d+) fail',o,re.M)
        missed+=not r.returncode
        print('CAUGHT' if r.returncode else 'MISSED',name,'|',n and n.group(1),'|',fails[0][:110] if fails else (o[-200:] if r.returncode else ''),flush=True)
    finally: open(L,'w').write(s)
print(missed,'not caught')
