D='/legion/scratch/tmp/edit-size.EMSQLO/second-pages/two/'
def edit(name,pairs):
    s=open(D+name).read()
    for o,n in pairs:
        assert s.count(o)==1,(name,s.count(o),o[:120])
        s=s.replace(o,n)
    open(D+name,'w').write(s)
edit('pending-sync.ts',[
("interface KeptRepair {\n","type RowContent = Pick<RestoredEdit, \"key\" | \"kind\" | \"update\">;\n\ninterface KeptRepair {\n"),
("""        const restoredOrdinary = restoredRows
          .filter((row) => !row.recovery)
          .map((row) => ({ key: row.key, update: row.sent }));
        const [rows, setApart] = read ?? [restoredOrdinary, []];
        const stored = rows.filter((row) => !("kind" in row) || row.kind !== "recovery");
""","""        const restoredOrdinary: readonly RowContent[] = restoredRows
          .filter((row) => !row.recovery)
          .map((row) => ({ key: row.key, update: row.sent }));
        const [rows, setApart]: readonly (readonly RowContent[])[] = read ?? [restoredOrdinary, []];
        const stored = rows.filter((row) => row.kind !== "recovery");
"""),
])
s=open(D+'pending-sync.ts').read()
s=s.replace("        const [rows, setApart]: readonly (readonly RowContent[])[] = read ?? [restoredOrdinary, []];\n",
"        const rows: readonly RowContent[] = read?.[0] ?? restoredOrdinary;\n")
o="        const setApartKeys = new Set(setApart.map((row) => keyText(row.key)));\n"
assert s.count(o)==1
s=s.replace(o,"        const setApartKeys = new Set(read?.[1].map((row) => keyText(row.key)));\n")
open(D+'pending-sync.ts','w').write(s)
k=open(D+'KeptEdits.test.tsx').read()
a=k.index('test("Apply hands the focus to Discard, and on when the rows are read again')
b=k.index('test("Discard removes that entry',a)
part=k[a:b]; assert part.count("    getArtifact.mockRestore();\n")==1
k=k[:a]+part.replace("    getArtifact.mockRestore();\n","")+k[b:]
open(D+'KeptEdits.test.tsx','w').write(k)
edit('connection.test.ts',[
("""    "2 edits saved in this browser can't be sent: this document is read-only."
  );
""","""    "2 edits saved in this browser can't be sent: this document is read-only."
  );
  expect(pendingNotice("connected", { ...retained, readOnly: true, stored: false })).toBe(
    "2 edits kept only in this tab can't be sent: this document is read-only."
  );
"""),
("""    [{ ...base, count: 2, readOnly: true, stored: false }, readOnly],
""","""    [
      { ...base, count: 2, readOnly: true, stored: false },
      readOnly.replace("saved in this browser", "kept only in this tab"),
    ],
"""),
])
