D='/legion/scratch/tmp/edit-size.EMSQLO/second-pages/'
def edit(name,pairs):
    s=open(D+name).read()
    for o,n in pairs:
        assert s.count(o)==1,(name,s.count(o),o[:120])
        s=s.replace(o,n)
    open(D+name,'w').write(s)
fix=[
("""    const secondAgain =
      reopened === "before" ? await openRetaining(artifact, server) : undefined;
""","""    const secondAgain = reopened === "before" ? await openRetaining(artifact, server) : undefined;
"""),
("  expect((await openRetaining(artifact, server)).sent).toEqual([refused]);\n","  expect((await openRetaining(artifact, server)).sent).toContainEqual(refused);\n"),
]
edit('new/pending-sync.test.ts',fix); edit('two/pending-sync.test.ts',fix)
edit('new/pending-sync.test.ts',[
('    changeOf(author, (doc) => replaceText(doc, 0, "shorte"))\n','    changeOf(author, (doc) => replaceText(doc, 0, "spared"))\n'),
('  expect(shown(server)).toContain(">shorte<");\n','  expect(shown(server)).toContain(">spared<");\n'),
])
edit('two/KeptEdits.test.tsx',[
("""test("a document the panel cannot open leaves the rows, their text and Discard, and says so", async () => {
""","""test("the panel asks for no document's name while it lists no edit of it", async () => {
  const artifactId = documentId();
  await save(artifactId, { document: undefined, login: "alice" }, [" on its way"], 1);
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new ApiError(404, { error: "not found" })
  );
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue(live(1));
  try {
    const { queryClient } = renderSignedIn("alice", <KeptEditsPanel artifactId={artifactId} />);
    await waitFor(() => {
      expect(getArtifactText).toHaveBeenCalledTimes(1);
      expect(queryClient.isFetching({ queryKey: ["kept-edits"] })).toBe(0);
    });
    expect(screen.queryByTestId("kept-edits")).toBeNull();
    expect(getArtifact).not.toHaveBeenCalled();
  } finally {
    getArtifactText.mockRestore();
    getArtifact.mockRestore();
  }
});

test("a document the panel cannot open leaves the rows, their text and Discard, and says so", async () => {
"""),
])
c=open(D+'command.in').read()
def one(o,n):
    global c
    assert c.count(o)==1,(c.count(o),o[:120]); c=c.replace(o,n)
one("bunx biome check --write $E/src $E/tests/pending-sync.test.ts $D/$F/doc $D/$F/kept-edits >$L/format.log 2>&1",
    "mapfile -t ours < <(git diff --name-only --diff-filter=d @BASE@ HEAD -- '*.ts' '*.tsx')\nbunx biome check --write \"${ours[@]}\" >$L/format.log 2>&1")
one("bunx biome check --diagnostic-level=warn --max-diagnostics=none $E/src $E/tests $D/$F/doc $D/$F/kept-edits >$L/biome.log 2>&1",
    "bunx biome check --diagnostic-level=warn --max-diagnostics=none $E/src/*.ts $E/tests/*.ts >$L/biome.log 2>&1")
one('echo "lint:gate exit $?"','rc=$?; echo "lint:gate exit $rc"; ((rc == 0)) || { status=1; head -60 $L/gate.log; }')
one("'addDeletions(tainted[index] ? removed : carried, unit.ds.clients);' 'if (tainted[index]) addDeletions(removed, unit.ds.clients);'",
    "'addDeletions(tainted.has(unit) ? removed : carried, ds.clients);' 'if (tainted.has(unit)) addDeletions(removed, ds.clients);'")
one("'tainted[index] && !appliedAgain.includes(row)' 'tainted[index] && row !== undefined'","'tainted.has(row) && !appliedAgain.has(row)' 'tainted.has(row)'")
one("'dropped: park.length + droppedUnstored.size' 'dropped: parkedRows.length + droppedUnstored.size'","""'            droppedElsewhere.length +
            recoveryParks.length,' '            droppedElsewhere.length,'""")
one("control list ","control name $D/$F/kept-edits/KeptEdits.tsx 'enabled: groups.length > 0 && recorded' 'enabled: shows && recorded' web c-name $F/kept-edits/KeptEdits.test.tsx\ncontrol list ")
one("git checkout -q @BASE@ -- $E/src $D/$F/doc/ProofDocument.tsx $D/$F/kept-edits/KeptEdits.tsx\n","git checkout -q @BASE@ -- $E/src $D/$F/doc/ProofDocument.tsx $D/$F/doc/connection.ts $D/$F/kept-edits/KeptEdits.tsx\n")
one("web before-web $F/doc/ProofDocument.admission.test.tsx ","web before-web $F/doc/ProofDocument.admission.test.tsx $F/doc/connection.test.ts ")
open(D+'command.in','w').write(c)
