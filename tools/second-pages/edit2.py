D='/legion/scratch/tmp/edit-size.EMSQLO/second-pages/'
def edit(src,dst,pairs):
    s=open(D+src).read()
    for o,n in pairs:
        assert s.count(o)==1,(src,s.count(o),o[:110])
        s=s.replace(o,n)
    open(D+'new/'+dst,'w').write(s)

edit('new/pending-sync.ts','pending-sync.ts',[
("""function planRefusal(
  doc: Y.Doc,
""","""function planRefusal<Row extends Pick<RestoredRow, "recovery" | "stored" | "sent">>(
  doc: Y.Doc,
"""),
("""  restored: readonly Pick<RestoredRow, "recovery" | "stored" | "sent">[]
): {
  recovery: Uint8Array;
  recoveryParks: RestoredRow[];
  recoveryDrops: RestoredRow[];
  tainted: boolean[];
} {
""","""  restored: readonly Row[]
): { recovery: Uint8Array; recoveryDrops: Row[]; recoveryParks: Row[]; tainted: boolean[] } {
"""),
("""  const recoveryParks: RestoredRow[] = [];
  const recoveryDrops: RestoredRow[] = [];
""","""  const recoveryParks: Row[] = [];
  const recoveryDrops: Row[] = [];
"""),
("""    removed.set(
      client,
      rangesLeft(ranges, carried.get(client) ?? [], Number.POSITIVE_INFINITY)
    );
""","""    removed.set(client, rangesLeft(ranges, carried.get(client) ?? [], Number.POSITIVE_INFINITY));
"""),
("""        const parkedRows = stored.filter((row, index) => tainted[index] && !appliedAgain.includes(row));
""","""        const parkedRows = stored.filter(
          (row, index) => tainted[index] && !appliedAgain.includes(row)
        );
"""),
])
edit('ProofDocument.tsx.dispatch','ProofDocument.tsx',[
("""                if (state.stored && state.kept === 0) {
                  setRefusedEdits((current) =>
                    current !== undefined && current.kept > 0 && current.keptInTab === 0
                      ? undefined
                      : current
                  );
                }
""","""                if (state.count === 0 && state.kept === 0) {
                  setRefusedEdits((current) =>
                    current !== undefined && current.kept > 0 ? undefined : current
                  );
                }
"""),
])
edit('KeptEdits.tsx.dispatch','KeptEdits.tsx',[
("  const [refused, setRefused] = useState<{ artifactId: string; notice: string | undefined }>();\n",
"""  const [refused, setRefused] = useState<{
    artifactId: string;
    kept: number;
    notice: string | undefined;
  }>();
"""),
("                setRefused({ artifactId, notice: refusalNotice(refusal) });\n",
 "                setRefused({ artifactId, kept: refusal.kept, notice: refusalNotice(refusal) });\n"),
("""            if (state.count === 0) {
              setSending(false);
            }
""","""            if (state.count === 0) {
              setSending(false);
              if (state.kept === 0) {
                setRefused((current) =>
                  current !== undefined && current.kept > 0 ? undefined : current
                );
              }
            }
"""),
])
edit('ProofDocument.admission.test.tsx.dispatch','ProofDocument.admission.test.tsx',[
("""test("the words of a refused edit go once another tab discards the edit, and stay for an edit that only this tab keeps", async () => {
  const { callbacks, connections, refuseUpdate, sync, view } = renderProofDocument();
  const line = () => within(view.container).queryByRole("status");
  const refuse = (keptInTab: number) =>
    act(async () => {
      refuseUpdate(
        Promise.resolve({
          changed: true,
          dropped: 1,
          kept: 1,
          keptInTab,
          reason: "DOC_TOO_LARGE",
        })
      );
    });
  try {
    await sync();
    await refuse(0);
    await waitFor(() => expect(connections).toHaveLength(2));
    act(() => callbacks[1]?.onPending({ count: 0, kept: 1, readOnly: false, stored: true }));
    expect(line()).toHaveTextContent("It is kept in this browser.");
    act(() => callbacks[1]?.onPending({ count: 0, kept: 0, readOnly: false, stored: true }));
    expect(line()).toBeNull();
    await refuse(1);
    await waitFor(() => expect(connections).toHaveLength(3));
    act(() => callbacks[2]?.onPending({ count: 0, kept: 0, readOnly: false, stored: true }));
    expect(line()).toHaveTextContent("It is kept in this tab.");
  } finally {
    view.unmount();
  }
});
""","""test("the words of a refused edit stay while another tab applies it and is refused, and go once it is discarded", async () => {
  const { callbacks, connections, refuseUpdate, sync, view } = renderProofDocument();
  const line = () => within(view.container).queryByRole("status");
  try {
    await sync();
    for (const [index, { kept, keptInTab, words }] of [
      { kept: 1, keptInTab: 0, words: "It is kept in this browser." },
      { kept: 1, keptInTab: 1, words: "It is kept in this tab." },
      { kept: 0, keptInTab: 0, words: "It could not be kept in this browser" },
    ].entries()) {
      await act(async () => {
        refuseUpdate(
          Promise.resolve({
            changed: true,
            dropped: 1,
            kept,
            keptInTab,
            reason: "DOC_TOO_LARGE",
          })
        );
      });
      await waitFor(() => expect(connections).toHaveLength(index + 2));
      const pending = (count: number, stillKept: number) =>
        act(() =>
          callbacks[index + 1]?.onPending({
            count,
            kept: stillKept,
            readOnly: false,
            stored: true,
          })
        );
      pending(0, kept);
      expect(line()).toHaveTextContent(words);
      pending(1, 0);
      expect(line()).toHaveTextContent(words);
      pending(0, kept);
      expect(line()).toHaveTextContent(words);
      pending(0, 0);
      if (kept > 0) {
        expect(line()).toBeNull();
      } else {
        expect(line()).toHaveTextContent(words);
      }
    }
  } finally {
    view.unmount();
  }
});
"""),
])
edit('KeptEdits.test.tsx.dispatch','KeptEdits.test.tsx',[
("""test("an edit that is applied and refused for its size says why until it is discarded", async () => {
  const user = userEvent.setup();
""","""for (const discardedBy of ["this page", "another tab"] as const) {
test(`an edit that is applied and refused for its size says why until ${discardedBy} discards it`, async () => {
  const user = userEvent.setup();
"""),
("""    await user.click(await within(panel).findByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByTestId("kept-edits")).toBeNull());
    expect(screen.queryByText(why)).toBeNull();
    expect(transport.connections[2]?.destroyed).toBe(false);
    act(() => transport.connections[2]?.callbacks.onPending({ ...waiting, count: 0 }));
    await waitFor(() => {
      expect(transport.connections[2]?.destroyed).toBe(true);
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
  } finally {
    getArtifactText.mockRestore();
  }
});
""","""    if (discardedBy === "this page") {
      await user.click(await within(panel).findByRole("button", { name: "Discard" }));
      await waitFor(() => expect(screen.queryByTestId("kept-edits")).toBeNull());
      expect(screen.queryByText(why)).toBeNull();
      expect(transport.connections[2]?.destroyed).toBe(false);
    } else {
      const held = (await listKeptForInbox("alice")).documents.flatMap(({ rows }) => rows);
      await pendingStore.discardPendingEdits(held.map((row) => row.key));
    }
    act(() => transport.connections[2]?.callbacks.onPending({ ...waiting, count: 0 }));
    await waitFor(() => {
      expect(transport.connections[2]?.destroyed).toBe(true);
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
    expect(screen.queryByTestId("kept-edits")).toBeNull();
    expect(screen.queryByText(why)).toBeNull();
  } finally {
    getArtifactText.mockRestore();
  }
});
}
"""),
])
s=open(D+'new/KeptEdits.test.tsx').read().split('\n')
a=next(i for i,l in enumerate(s) if l.startswith('for (const discardedBy of'))
b=next(i for i in range(a,len(s)) if s[i]=='}' and s[i-1]=='});')
for i in range(a+1,b): s[i]=('  '+s[i]) if s[i] else s[i]
open(D+'new/KeptEdits.test.tsx','w').write('\n'.join(s))

T=[
("import {\n  discardPendingEdits,\n  listKeptForInbox,\n","import {\n  applyKeptRows,\n  discardPendingEdits,\n  listKeptForInbox,\n"),
("""  expect(await page.sync.refused()).toEqual(outcome(0, true));

  expect(await rowsOf(artifact)).toContainEqual(recoveryKey);
""","""  expect(await page.sync.refused()).toEqual(outcome(1));

  expect(await rowsOf(artifact)).toContainEqual(recoveryKey);
"""),
("""function replaceText(doc: Y.Doc, index: number): void {
  doc.transact(() => {
    const text = blockText(doc, index);
    text.delete(0, text.length);
    text.insert(0, "replacement");
  });
}
""","""function replaceText(doc: Y.Doc, index: number, replacement = "replacement"): void {
  doc.transact(() => {
    const text = blockText(doc, index);
    text.delete(0, text.length);
    text.insert(0, replacement);
  });
}

async function openRetaining(artifact: string, server: Y.Doc) {
  const page = await retainingPage(artifact, server);
  await admit(page.sync, false);
  return page;
}

async function parkedKeys(artifact: string): Promise<PendingKey[]> {
  const { rows } = await listKeptRows(artifact, undefined);
  return sortedKeys(rows.filter((row) => row.parked).map((row) => row.key)) as PendingKey[];
}
"""),
]
s=open(D+'pending-sync.test.ts.proof-editor').read()
for o,n in T:
    assert s.count(o)==1,(s.count(o),o[:80]); s=s.replace(o,n)
a=s.index('test("a refused replacement that a tab holds only through its recovery row, since another tab set it apart, leaves the document\'s text"')
b=s.index('test("a page with no IndexedDB keeps its rows in memory through a refusal')
NEW='''async function firstOfTwoRefusedInTwoTabs(artifact: string, server: Y.Doc) {
  const first = await openRetaining(artifact, server);
  const second = await openRetaining(artifact, server);
  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  const firstAgain = await openRetaining(artifact, server);
  expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1));
  second.sync.destroy();
  return firstAgain;
}

for (const reopened of ["before", "after"] as const) {
  test(`a second refused replacement, which the recovery rows of two tabs hold, leaves the document's text and is kept once: a tab opened ${reopened} the other tab set it apart`, async () => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    appendParagraph(server, "second");
    const keys: PendingKey[] = [];
    for (const [index, client] of [9001, 9002].entries()) {
      const change = changeOf(browserDoc(client, server), (doc) => replaceText(doc, index));
      keys.push(await storedRow(artifact, client, change));
    }
    const firstAgain = await firstOfTwoRefusedInTwoTabs(artifact, server);
    const secondAgain =
      reopened === "before" ? await openRetaining(artifact, server) : undefined;

    expect(await refuse(firstAgain.sync, [[9002, 0]])).toEqual(outcome(1));
    firstAgain.sync.destroy();
    if (secondAgain !== undefined) {
      expect(await refuse(secondAgain.sync, [[9002, 0]])).toEqual(outcome(1));
      secondAgain.sync.destroy();
    }

    await sendsNoDeletion(artifact, server);
    expect(await parkedKeys(artifact)).toEqual(keys);
  });
}

test("a replacement that recovery rows hold beside two refused edits is sent with what it deletes", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  appendParagraph(server, "second");
  appendParagraph(server, "a long text");
  const keys: PendingKey[] = [];
  for (const [index, client, text] of [
    [0, 9001, "refused one"],
    [1, 9002, "refused two"],
    [2, 9003, "as long now"],
  ] as const) {
    const change = changeOf(browserDoc(client, server), (doc) => replaceText(doc, index, text));
    keys.push(await storedRow(artifact, client, change));
  }
  const firstAgain = await firstOfTwoRefusedInTwoTabs(artifact, server);
  firstAgain.sync.destroy();
  const third = await openRetaining(artifact, server);
  expect(await refuse(third.sync, [[9002, 0]])).toEqual(outcome(1));
  third.sync.destroy();

  const longest = shown(server).length;
  const next = await retainingPage(artifact, server);
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  for (const update of [...provided, ...next.sent]) {
    Y.applyUpdate(server, update);
    expect(shown(server).length).toBeLessThanOrEqual(longest);
  }
  expect(shown(server)).toContain(">as long now<");
  expect(shown(server)).not.toContain("refused");
  expect(await parkedKeys(artifact)).toEqual(keys.slice(0, 2));
});

async function typedThenReplaced(artifact: string, server: Y.Doc) {
  const author = browserDoc(9003, server);
  const typed = changeOf(author, (doc) => typeInto(doc, " typed"));
  const replacedAt = Y.getState(author.store, 9003);
  await storedRow(artifact, 9003, typed);
  const replacement = changeOf(author, (doc) => replaceText(doc, 0));
  const key = await storedRow(artifact, 9003, replacement);
  return { author, key, replacedAt };
}

async function savesWhatWasTyped(artifact: string, server: Y.Doc): Promise<void> {
  const next = await retainingPage(artifact, server);
  const provided = sentByProvider(next.doc);
  await admit(next.sync, false);
  for (const update of [...provided, ...next.sent]) {
    Y.applyUpdate(server, update);
  }
  expect(paragraphText(server).toString()).toBe("shared typed");
}

test("text typed before a refused replacement took it out is sent, though the recovery row of an earlier refusal held the replacement", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { key, replacedAt } = await typedThenReplaced(artifact, server);
  const refusedKey = await storedRow(
    artifact,
    9001,
    changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"))
  );
  const first = await openRetaining(artifact, server);
  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  const second = await openRetaining(artifact, server);
  expect(await refuse(second.sync, [[9003, replacedAt]])).toEqual(outcome(1));
  second.sync.destroy();

  await savesWhatWasTyped(artifact, server);
  expect(await parkedKeys(artifact)).toEqual([refusedKey, key]);
});

test("a recovery row that no longer holds the text a set apart edit took out is set apart, and that text is sent", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { author, key } = await typedThenReplaced(artifact, server);
  const recoveryKey = await storedRecovery(artifact, 9004, Y.encodeStateAsUpdate(author));
  await (await storeFor(artifact, 9003)).park([key]);

  await savesWhatWasTyped(artifact, server);
  expect(await parkedKeys(artifact)).toEqual([key, recoveryKey]);
});

test("a refused edit that is applied again before another tab handles its refusal is still sent, and counts as one edit kept", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refused = changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"));
  const key = await storedRow(artifact, 9001, refused);
  const first = await openRetaining(artifact, server);
  const second = await openRetaining(artifact, server);
  expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));
  first.sync.destroy();
  await applyKeptRows([key], { deleteCount: undefined, login: undefined });

  expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1));
  second.sync.destroy();

  expect(await parkedKeys(artifact)).toEqual([]);
  expect((await openRetaining(artifact, server)).sent).toEqual([refused]);
});

test("a refused edit that another tab set apart is not reported lost where the browser cannot read which edits are set apart", async () => {
  const logged = quietConsoleError();
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    await storedRow(
      artifact,
      9001,
      changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"))
    );
    const first = await openRetaining(artifact, server);
    const second = await retainingPage(artifact, server, (store) => ({
      ...store,
      setApart: () => Promise.reject(new Error("the store could not be read")),
    }));
    await admit(second.sync, false);
    expect(await refuse(first.sync, [[9001, 0]])).toEqual(outcome(1));

    expect(await refuse(second.sync, [[9001, 0]])).toEqual(outcome(1, true, 1, 1));
  } finally {
    logged.mockRestore();
  }
});

'''
s=s[:a]+NEW+s[b:]
# overlapping recoveries kept in tab, aborted replace, repaired row
def one(o,n):
    global s
    assert s.count(o)==1,(s.count(o),o); s=s.replace(o,n)
one("    expect(await refuse(page.sync, [[9681, 0]])).toEqual(outcome(0, true));\n","    expect(await refuse(page.sync, [[9681, 0]])).toEqual(outcome(2, true, 2, 2));\n")
one("    expect(await refuse(page.sync, [[9691, 0]])).toEqual(outcome(0, true));\n","    expect(await refuse(page.sync, [[9691, 0]])).toEqual(outcome(1, true, 1, 1));\n")
one('      expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(kind === "ordinary" ? 1 : 0, true));\n','      expect(await refuse(sync, [[7001, 0]])).toEqual(outcome(1));\n')
open(D+'new/pending-sync.test.ts','w').write(s)

edit('ARCHITECTURE.md.proof-editor','ARCHITECTURE.md.proof-editor',[
("  The refusal outcome keeps its reason, and only the acknowledgement of a later user edit clears the page's size notice; recovery, restored rows and derived updates cannot clear it.\n",
"""  The refusal outcome keeps its reason.
  The page's size notice goes once a later user edit is acknowledged, or once the browser holds no unsent edit of the document and had kept the refused one; recovery, restored rows and derived updates cannot clear it.
  A recovery row is never sent with what another row has set apart: a refusal and each admission take it out, and a recovery row that holds refused content of no other row is set apart whole.
"""),
])
edit('ARCHITECTURE.md.dispatch','ARCHITECTURE.md.dispatch',[
("it remains through recovery until a later user edit is saved.\n","it remains through recovery until a later user edit is saved, or until the kept edit is discarded or saved.\n"),
])
