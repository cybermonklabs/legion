p='/legion/scratch/tmp/edit-size.EMSQLO/second-pages/new/pending-sync.test.ts'
s=open(p).read()
mark='async function typedThenReplaced('
assert s.count(mark)==1
old=s[s.index('  const longest = shown(server).length;\n'):s.index('  expect(shown(server)).toContain(">as long now<");\n')]
assert s.count(old)==1
s=s.replace(old,'  await sendsNothingLonger(artifact, server);\n')
helper='''async function sendsNothingLonger(artifact: string, server: Y.Doc): Promise<void> {
  const longest = shown(server).length;
  const next = await retainingPage(artifact, server);
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  for (const update of [...provided, ...next.sent]) {
    Y.applyUpdate(server, update);
    expect(shown(server).length).toBeLessThanOrEqual(longest);
  }
}

'''
first='test("a replacement that recovery rows hold beside two refused edits is sent with what it deletes"'
assert s.count(first)==1
s=s.replace(first,helper+first)
new='''test("a replacement with a row of its own is sent with what it deletes, though a recovery row that is set apart holds it too", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const author = browserDoc(9003, server);
  await storedRow(
    artifact,
    9003,
    changeOf(author, (doc) => replaceText(doc, 0, "shorte"))
  );
  const refused = browserDoc(9004, author);
  appendParagraph(refused, "refused");
  const recoveryKey = await storedRecovery(artifact, 9004, Y.encodeStateAsUpdate(refused));
  const page = await openRetaining(artifact, server);
  expect(await refuse(page.sync, [[9004, 0]])).toEqual(outcome(1));
  page.sync.destroy();

  await sendsNothingLonger(artifact, server);
  expect(shown(server)).toContain(">shorte<");
  expect(shown(server)).not.toContain("refused");
  expect(await parkedKeys(artifact)).toEqual([recoveryKey]);
});

'''
s=s.replace(mark,new+mark)
open(p,'w').write(s)
