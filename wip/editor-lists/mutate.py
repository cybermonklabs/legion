"""mutate.py <packages/proof-editor of a copy>: breaks each part of the spacing of quoted lists, one at a time, and runs the tests on it"""
import subprocess,sys,re
E=sys.argv[1]; L=f'{E}/src/quoted-list-spacing.ts'
M=[
 ('a typed block is not seen', 'inTypedBlock: outermost >= 0 &&', 'inTypedBlock: false &&'),
 ('a footnote is not seen', 'inFootnote: footnote >= 0,', 'inFootnote: false,'),
 ('a quote in a footnote is not seen', 'quotedInFootnote: footnote >= 0 &&', 'quotedInFootnote: false &&'),
 ('every block runs in', 'if (OPENS_BELOW_WORDS.has(block.type)) return false;', ''),
 ('a tag counts as words', '!OPENS_AN_HTML_BLOCK.test(first.value)', 'false'),
 ('an underlined heading is not seen', 'if (block.type === "heading" && !isUnderlined(block)) return false;', 'if (block.type === "heading") return false;'),
 ('every heading runs in', 'if (block.type === "heading" && !isUnderlined(block)) return false;', ''),
 ('a table below a table', '(block.type === "table" && lastLeafOf(above)?.type === "table")', 'false'),
 ('the outer list stands for the inner one', 'return innermostListEnding(last, stack) ?? {', 'return {'),
 ('a list that ends a footnote is not seen', 'return innermostListEnding(block.children?.at(-1), [...stack, block.type]);', 'return undefined;'),
 ('a list that ends a footnote shows its spread', 'return innermostListEnding(block.children?.at(-1), [...stack, block.type]);', 'return innermostListEnding(block.children?.at(-1), stack);'),
 ('the spread is always written', '!!marking.marked.spread && !showsItsSpread(marking)', '!!marking.marked.spread'),
 ('the spread is never written', '!!marking.marked.spread && !showsItsSpread(marking)', 'false'),
 ('a blank stays below a tight list', 'marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined', 'undefined'),
 ('a blank goes below any tight list', 'marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined', 'marking && !marking.marked.spread ? 0 : undefined'),
 ('a blank goes below a spread list too', 'marking?.blanks === 1 && !marking.marked.spread ? 0 : undefined', 'marking?.blanks === 1 ? 0 : undefined'),
 ('a quote that ends the item, in a panel', 'belowAQuote ? fewest + 1 : fewest', 'fewest'),
 ('a footnote that ends the item', 'place.quotedInFootnote || endsInAFootnote ? item : ending.list', 'place.quotedInFootnote ? item : ending.list'),
 ('the item in a quoted footnote', 'place.quotedInFootnote || endsInAFootnote ? item : ending.list', 'endsInAFootnote ? item : ending.list'),
 ('a panel in a footnote', '(below === "container" || place.inTypedBlock)) {', 'below === "container") {'),
 ('a container in a footnote', '(below === "container" || place.inTypedBlock)) {', 'place.inTypedBlock) {'),
 ('the end of a footnote as its middle', 'below !== "end" && place.inFootnote', 'place.inFootnote'),
 ('one blank before a container', 'below === "container" || (below === "block"', '(below === "block"'),
 ('one blank in a panel', '(below === "block" && place.inTypedBlock)', 'false'),
 ('an inner list between two items', 'innermostListEnding(last, stack) && (quoted || inTypedBlock)', 'false'),
 ('an inner list between two items of a plain footnote', 'innermostListEnding(last, stack) && (quoted || inTypedBlock)', 'innermostListEnding(last, stack)'),
 ('an inner list between two items of a panel in a footnote', '(quoted || inTypedBlock)', 'quoted'),
 ('a footnote between two items', 'if (quoted && last?.type === "footnoteDefinition") {', 'if (false) {'),
 ('items of a footnote', 'return inFootnote ? { marked: item, blanks: 1, stack } : undefined;', 'return undefined;'),
 ('the end of a list in an item', 'parent?.type !== "listItem" &&', ''),
 ('the end of a list in a footnote', 'parent?.type !== "footnoteDefinition" &&', ''),
 ('a list that does not end its container', 'parent?.children.at(-1) === block', 'true'),
 ('a list at the end, outside quotes', 'if (!endsItsContainer || !placeOf(state.stack).quoted) return written;', 'if (!endsItsContainer) return written;'),
 ('nothing at the end', 'return written + "\\n".repeat(marking.blanks);', 'return written;'),
 ('the footnote keeps the plain handler', 'if (footnoteDefinition !== undefined) {', 'if (false) {'),
 ('a panel does not show the spread', 'if (block.type !== "footnoteDefinition" && block.type !== "containerDirective") return false;\n    if', 'if (block.type !== "footnoteDefinition") return false;\n    if'),
 ('an empty panel does not show the spread', 'if (holdNothing(block.children)) return block.type === "containerDirective";', 'if (holdNothing(block.children)) return false;'),
 ('an empty footnote shows the spread', 'if (holdNothing(block.children)) return block.type === "containerDirective";', 'if (holdNothing(block.children)) return true;'),
 ('below an empty footnote as below any', '(below === "block" && place.inTypedBlock) || endsInNothing;', '(below === "block" && place.inTypedBlock);'),
 ('no blank is a mark', 'marking.blanks > 0 && !!marking', '!!marking'),
 ('between items below an empty footnote as below any', 'blanks: holdNothing(last.children) ? 1 : 2', 'blanks: 2'),
 ('words never run in', 'if (CONTAINERS.has(above.type) && runsIntoTheBlockAbove(block, above)) return 1;', ''),
 ('words below a quote or a footnote', 'if (CONTAINERS.has(above.type) && runsInto', 'if (above.type === "list" && runsInto'),
 ('a list, a quote or a footnote is another block', 'CONTAINERS.has(block.type) ? "container" : "block"', '"block"'),
 ('every block is a container', 'CONTAINERS.has(block.type) ? "container" : "block"', '"container"'),
 ('one blank below a footnote of an item is enough', 'if (marking || parent.type !== "listItem" || above.type !== "footnoteDefinition") return marking;', 'return marking;'),
 ('two blanks between a footnote and a container', 'if (below === "container" || !placeOf', 'if (!placeOf'),
 ('two blanks below a footnote outside quotes', '!placeOf(stack).quoted || holdNothing(above.children)', 'holdNothing(above.children)'),
 ('two blanks below an empty footnote', '!placeOf(stack).quoted || holdNothing(above.children)', '!placeOf(stack).quoted'),
 ('a blank between an empty footnote and a container', 'if (endsInNothing && below === "container") return { marked: item, blanks: 0, stack: within };', ''),
 ('an empty footnote outside quotes and footnotes', 'if (!place.quoted && !place.inFootnote) return undefined;', ''),
 ('a list always shows its spread', 'return !markingBelowItem(item, stack);\n  });', 'return true;\n  });'),
 ('a list never shows its spread', 'return !markingBelowItem(item, stack);\n  });', 'return false;\n  });'),
 ('one blank below a quote in a panel shows the spread', 'if (inTypedBlock && item.children?.at(-1)?.type === "blockquote") return false;', ''),
 ('one blank below a quote never shows the spread', 'if (inTypedBlock && item.children', 'if (item.children'),
 ('two blocks of an item never show its spread', 'if (at > 0 && !markingBetween(blocks[at - 1], block, parent, stack)) return true;', ''),
 ('two blocks of an item always show its spread', 'if (at > 0 && !markingBetween(blocks[at - 1], block, parent, stack)) return true;', 'if (at > 0) return true;'),
 ('blocks of a panel or a footnote do not show the spread', 'return holdsABlankLine(block, [...stack, block.type]);', 'return false;'),
 ('the blocks of a panel or a footnote stand in neither', 'holdsABlankLine(block, [...stack, block.type])', 'holdsABlankLine(block, stack)'),
 ('one empty paragraph is a block', 'return block.type === "paragraph" && !block.children?.length;', 'return false;'),
 ('an empty footnote in a footnote is a block', 'if (block.type === "footnoteDefinition") return holdNothing(block.children);', ''),
 ('two empty paragraphs are nothing', 'return blocks.length < 2 && blocks.every', 'return blocks.every'),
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
