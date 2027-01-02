import sys,pathlib
I,O=map(pathlib.Path,sys.argv[1:3])
s=I.read_text()
a='test("a restored row whose deletion the page already holds through an unanswered edit is sent as its own bytes'
assert s.count(a)==1
new='''for (const { where, type, dropped } of [
  {
    where: "beside",
    type: (page: Y.Doc) => typeInto(page, " typed"),
    dropped: 0,
  },
  {
    where: "into",
    type: (page: Y.Doc) => blockText(page, 1).insert("refused".length, " typed"),
    dropped: 1,
  },
]) {
  test(`what a person typed ${where} another person's refused text is ${dropped === 0 ? "sent at the next admission" : "set apart with it"}`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    const { doc, sync: started } = await retainingPage(artifact, server);
    await admit(started, false);
    Y.applyUpdate(
      doc,
      changeOf(browserDoc(6001, server), (other) => appendParagraph(other, "refused")),
      SERVER
    );
    const typed = changeOf(doc, type);
    await eventually("the row stored", async () => expect(await rowsOf(artifact)).toHaveLength(1));

    expect(await refuse(started, [[6001, 0]])).toEqual(outcome(dropped));

    const reloaded = await scripted(artifact, Y.encodeStateAsUpdate(server));
    await admit(reloaded.sync, false);
    expect(shown(reloaded.doc)).not.toContain("refused");
    expect(reloaded.sent).toEqual(dropped === 0 ? [typed] : []);
    expect(reloaded.states.at(-1)?.kept).toBe(dropped);
  });
}

'''
O.write_text(s.replace(a,new+a))
