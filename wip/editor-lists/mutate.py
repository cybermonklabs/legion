import subprocess,sys,re
E='/legion/scratch/tmp/el/tree/packages/proof-editor'
W=f'{E}/src/whole-characters.ts'; L=f'{E}/src/quoted-list-spacing.ts'
M=[
 (W,'reader never looks at halves','if (isHalf(previous) || isHalf(code)) {','if (false) {'),
 (W,'reader ignores the character before','kindOf(this, previous, 2)','(isHalf(previous) ? LETTER : classifyCharacter(previous))'),
 (W,'reader ignores the character after','const after = kindOf(this, code, 0);','const after = isHalf(code) ? LETTER : classifyCharacter(code);'),
 (W,'every pair is a symbol','return units.length === 2 && /^[\\p{P}\\p{S}]$/u.test(units);','return units.length === 2 && /^[\\ud800-\\udbff]/.test(units);'),
 (W,'underscores as asterisks','.startsWith("_")','.startsWith("!")'),
 (W,'neighbouring delimiters do not flank','context.parser.constructs.attentionMarkers.null ?? []','[]'),
 (W,'struck words read as before','95: wholeAttention, 126: wholeStrikethrough','95: wholeAttention'),
 (W,'writer: outside symbol coded','if (isSymbolOfTwoUnits(outside)) return false;',''),
 (W,'writer: inside symbol as a letter','if (!isSymbolOfTwoUnits(inside)) return decided;','return decided;'),
 (W,'writer: struck words as before','  delete: markHandler(defaultHandlers.strong, "~~"),\n',''),
 (L,'typed block not seen','inTypedBlock: outermost >= 0 &&','inTypedBlock: false &&'),
 (L,'footnote not seen','inFootnote: footnote >= 0,','inFootnote: false,'),
 (L,'quote in a footnote not seen','quotedInFootnote: footnote >= 0 &&','quotedInFootnote: false &&'),
 (L,'words never run in','if (runsIntoTheListAbove(right, left)) return 1;',''),
 (L,'a tag counts as words','!OPENS_AN_HTML_BLOCK.test(first.value)','false'),
 (L,'underlined heading not seen','if (block.type === "heading" && !isUnderlined(block)) return false;','if (block.type === "heading") return false;'),
 (L,'table below a table','(block.type === "table" && lastLeafOf(list)?.type === "table")','false'),
 (L,'spread never shown by its own lines','!showsItsSpread(marked, place.quoted && !place.inFootnote)','true'),
 (L,'spread left to the default','if (marked.spread && !showsItsSpread(marked, place.quoted && !place.inFootnote)) return blanks;',''),
 (L,'blank kept below a tight list','!marked.spread && blanks === 1 ? 0 : undefined','undefined'),
 (L,'quote ending the item, in a panel','last === "blockquote" ? 2 : 1','1'),
 (L,'footnote ending the item','last === "footnoteDefinition" ? item : inner;\n  if','inner;\n  if'),
]
for f,name,a,b in M:
    s=open(f).read()
    if s.count(a)!=1: print('NO MATCH',name,s.count(a)); continue
    open(f,'w').write(s.replace(a,b))
    try:
        r=subprocess.run(['bun','test','tests/written-lists.test.ts','--timeout','60000'],cwd=E,capture_output=True,text=True,timeout=280)
        o=r.stdout+r.stderr; fails=re.findall(r'^\(fail\) (.*?) \[',o,re.M)
        n=re.search(r'^\s*(\d+) fail',o,re.M)
        print('CAUGHT ' if r.returncode else 'MISSED ',name,'|',n and n.group(1),'|',fails[0][:110] if fails else o[-200:] if not n else '',flush=True)
    finally: open(f,'w').write(s)
