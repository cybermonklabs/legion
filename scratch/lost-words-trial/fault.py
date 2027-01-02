import sys
d='/legion/scratch/tmp/arch-7430/lw-build/run/packages/proof-editor/src/'
F={
 'rule1-reversed':('lost-words.ts','return (client, clock) => !inRanges(named, client, clock);','return (client, clock) => inRanges(named, client, clock);'),
 'only-lost-letters':('lost-words.ts','for (let at = word.index; at < to; at += 1) isLost ||= lostAt.has(at);','for (let at = word.index; at < to; at += 1) isLost ||= lostAt.has(at); if (isLost) { const on = [...lostAt].filter((at) => at >= word.index && at < to); pieces.push({ from: on[0] ?? 0, to: (on.at(-1) ?? 0) + 1 }); continue; }'),
 'read-after-cleanup':('lost-words.ts','doc.on("afterTransaction", onAfterTransaction);','doc.on("afterTransactionCleanup", onAfterTransaction);'),
 'rule1-at-connect':('lost-words.ts','if (answered && kind === messageYjsUpdate) {','if (true) {'),
 'no-context':('pending-rows.ts','    ...(context === undefined ? {} : { context }),\n',''),
 'old-clients-unwatched':('lost-words.ts','          typedBefore.add(client);\n',''),
 'own-deletes-ignored':('lost-words.ts','                !Y.isDeleted(deletedByPerson, id) &&\n',''),
 'part-of-text':('lost-words.ts','  return spaced(text).includes(spaced(words));','  return text.includes(words);'),
 'no-mark':('lost-words-store.ts','  write(artifactId, { ...answered, answered: true, place: {}, text: "" });','  onlyHere.delete(storageKey(artifactId, key)); globalThis.localStorage.removeItem(storageKey(artifactId, key));'),
 'rows-not-read':('pending-sync.ts','        lostWords?.rowsRestored(','        ((_rows: unknown) => {})('),
 'login-ignored':('lost-words-store.ts','(entry.login === undefined || entry.login === login)','true'),
 'place-not-moved':('lost-words-store.ts','  if (putBack?.after !== undefined) {','  if (false) {'),
 'white-space-counts':('lost-words.ts','            if (SPACE.test(item.content.str.charAt(offset))) continue;\n',''),
}
f,a,b=F[sys.argv[1]]
s=open(d+f).read(); assert s.count(a)==1,(a,s.count(a)); open(d+f,'w').write(s.replace(a,b))
