import sys
E='packages/proof-editor/src/put-back.ts'
W='packages/dispatch/web/src/features/doc/LostWords.tsx'
F={
 'own-ignored':(E,'[place.own, place.after].find','[place.after].find'),
 'after-ignored':(E,'[place.own, place.after].find','[place.own].find'),
 'before-ignored':(E,'standing.get(place.before ?? "")?.from ?? doc','doc'),
 'end-is-start':(E,'?? doc.content.size','?? 0'),
 'shared-undo-step':(E,'dispatchAsOwnUndoStep(view, tr.insert(at, paragraphs))','view.dispatch(tr.insert(at, paragraphs))'),
 'readers-too':(E,'!view.editable || ',''),
 'one-paragraph':(E,'text.split("\\n")','[text]'),
 'not-cut':(W,'all.slice(0, words)','all.slice(0)'),
 'said-each-time':(W,'useEffect(() => setAnnounced(any ? firstLine(latest.current) : ""), [any]);','useEffect(() => setAnnounced(any ? firstLine(entries) : ""), [any, entries]);'),
 'region-comes-late':(W,'      <p aria-live="polite" className="sr-only">\n        {announced}\n      </p>\n','      {any ? <p aria-live="polite" className="sr-only">{announced}</p> : null}\n'),
 'refused-is-done':(W,'if (done !== undefined) answerLostWords','answerLostWords'),
 'place-not-told':(W,'answerLostWords(artifactId, words.key, done)','answerLostWords(artifactId, words.key)'),
 'always-put-back':(W,'      {onPutBack === undefined ? null : (\n        <Button onClick={() => onPutBack(words)}','      {(\n        <Button onClick={() => onPutBack?.(words)}'),
 'failed-copy-stays-closed':(W,'opened || failed','opened'),
 'dismisses-the-first':(W,'onDismiss: ({ key }) => answerLostWords(artifactId, key)','onDismiss: () => answerLostWords(artifactId, entries[0]?.key ?? "")'),
}
if len(sys.argv)==1: print(*F)
else:
  f,a,b=F[sys.argv[1]]; s=open(f).read(); assert s.count(a)==1,(a,s.count(a)); open(f,'w').write(s.replace(a,b))
