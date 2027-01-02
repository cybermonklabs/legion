D='/legion/scratch/tmp/edit-size.EMSQLO/second-pages/two/'
def edit(name,pairs):
    s=open(D+name).read()
    for o,n in pairs:
        assert s.count(o)==1,(name,s.count(o),o[:120])
        s=s.replace(o,n)
    open(D+name,'w').write(s)
s=open(D+'pending-sync.ts').read()
def one(o,n):
    global s
    assert s.count(o)==1,(s.count(o),o[:120]); s=s.replace(o,n)
one("""function planRefusal<Row extends Pick<RestoredRow, "recovery" | "stored" | "sent">>(
  doc: Y.Doc,
  seed: ReadonlyMap<number, number>,
  repairs: readonly KeptRepair[],
  units: readonly Uint8Array[],
  restored: readonly Row[]
): { recovery: Uint8Array; recoveryDrops: Row[]; recoveryParks: Row[]; tainted: boolean[] } {
""","""function planRefusal<
  Unit extends { update: Uint8Array },
  Row extends Pick<RestoredRow, "recovery" | "stored" | "sent">,
>(
  doc: Y.Doc,
  seed: ReadonlyMap<number, number>,
  repairs: readonly KeptRepair[],
  units: readonly Unit[],
  restored: readonly Row[]
): { recovery: Uint8Array; recoveryDrops: Row[]; recoveryParks: Row[]; tainted: ReadonlySet<Unit> } {
""")
one("""  const decoded = units.map((update) => Y.decodeUpdate(update));
  const structLists = [Y.decodeUpdate(state).structs, ...decoded.map((unit) => unit.structs)];
  const tainted = units.map(() => false);
""","""  const decoded = units.map((unit) => ({ unit, ...Y.decodeUpdate(unit.update) }));
  const structLists = [Y.decodeUpdate(state).structs, ...decoded.map(({ structs }) => structs)];
  const tainted = new Set<Unit>();
""")
one("""    decoded.forEach((unit, index) => {
      if (tainted[index] || !touchesExcluded(unit)) {
        return;
      }
      tainted[index] = true;
      changed = true;
      for (const struct of unit.structs) {
        if (!(struct instanceof Y.Skip)) {
          exclude(struct.id.client, struct.id.clock);
        }
      }
    });
""","""    for (const update of decoded) {
      if (tainted.has(update.unit) || !touchesExcluded(update)) {
        continue;
      }
      tainted.add(update.unit);
      changed = true;
      for (const struct of update.structs) {
        if (!(struct instanceof Y.Skip)) {
          exclude(struct.id.client, struct.id.clock);
        }
      }
    }
""")
one("""  decoded.forEach((unit, index) => {
    addDeletions(tainted[index] ? removed : carried, unit.ds.clients);
  });
  const inRefusedRows = structRanges(decoded.filter((_, index) => tainted[index]));
""","""  for (const { ds, unit } of decoded) {
    addDeletions(tainted.has(unit) ? removed : carried, ds.clients);
  }
  const inRefusedRows = structRanges(decoded.filter(({ unit }) => tainted.has(unit)));
""")
one("  const units: Uint8Array[] = [];\n","  const units: RestoredEdit[] = [];\n")
one("""  for (const { kind, update } of setApart) {
    const decoded = Y.decodeUpdate(update);
""","""  for (const apart of setApart) {
    const decoded = Y.decodeUpdate(apart.update);
""")
one("""    if (kind === "recovery" || unsent.length === 0) {
      continue;
    }
""","""    if (apart.kind === "recovery" || unsent.length === 0) {
      continue;
    }
""")
one("    units.push(update);\n    addDeletions(removed, decoded.ds.clients);\n","    units.push(apart);\n    addDeletions(removed, decoded.ds.clients);\n")
one("""  for (const { kind, update } of sendable) {
    if (kind !== "recovery") {
      units.push(update);
      addDeletions(kept, Y.decodeUpdate(update).ds.clients);
    }
  }
""","""  for (const other of sendable) {
    if (other.kind !== "recovery") {
      units.push(other);
      addDeletions(kept, Y.decodeUpdate(other.update).ds.clients);
    }
  }
""")
a=s.index("  const forgetRefused = async (")
b=s.index("  return {\n    socketOpened() {\n")
s=s[:a]+s[b:]
a=s.index("        if (read === undefined) {\n          return await refusedUnread(named);\n")
b=s.index("      } catch (error) {\n        console.error(\"Could not keep the browser's refused document edits apart\", error);\n        return NOTHING_DROPPED;\n")
s=s[:a]+"""        const ownKey = (seq: number): PendingKey => newFormKey(artifactId, doc.clientID, seq);
        const restoredOrdinary = restoredRows
          .filter((row) => !row.recovery)
          .map((row) => ({ key: row.key, update: row.sent }));
        const [rows, setApart] = read ?? [restoredOrdinary, []];
        const stored = rows.filter((row) => !("kind" in row) || row.kind !== "recovery");
        const storedKeys = new Set(stored.map((row) => keyText(row.key)));
        const unstored = recorded.filter(
          (entry) =>
            entry.stored !== true ||
            entry.seq === undefined ||
            !storedKeys.has(keyText(ownKey(entry.seq)))
        );
        const takenElsewhere = restoredOrdinary.filter((row) => !storedKeys.has(keyText(row.key)));
        const { recovery, recoveryDrops, recoveryParks, tainted } = planRefusal(
          doc,
          named,
          repairs,
          [...stored, ...unstored, ...derived, ...takenElsewhere],
          restoredRows
        );
        const droppedUnstored = unstored.filter((entry) => tainted.has(entry));
        const rowsOnceWritten = droppedUnstored.flatMap((entry) =>
          entry.stored === true && entry.seq !== undefined
            ? [{ key: ownKey(entry.seq), update: entry.update }]
            : []
        );
        const unwritten = droppedUnstored.flatMap((entry) =>
          entry.stored === false && entry.seq !== undefined
            ? [{ key: ownKey(entry.seq), unwritten: true, update: entry.update }]
            : []
        );
        const droppedElsewhere = takenElsewhere.filter((row) => tainted.has(row));
        const elsewhere = [...droppedElsewhere, ...(read === undefined ? [] : rowsOnceWritten)];
        const setApartKeys = new Set(setApart.map((row) => keyText(row.key)));
        const takenOut = elsewhere.filter((row) => !setApartKeys.has(keyText(row.key)));
        const heldHere = new Set(restoredRows.map((row) => keyText(row.key)));
        const appliedAgain = new Set(
          stored.filter(
            (row) =>
              tainted.has(row) &&
              row.key[1] !== doc.clientID &&
              !heldHere.has(keyText(row.key)) &&
              takenOut.some(({ update }) => sameBytes(update, row.update))
          )
        );
        const droppedStored = stored.filter((row) => tainted.has(row) && !appliedAgain.has(row));
        const apart = [
          ...droppedStored,
          ...(read === undefined ? rowsOnceWritten : []),
          ...recoveryParks.map((row) => ({
            key: row.key,
            kind: "recovery" as const,
            update: row.stored,
          })),
        ];
        let replaced = read !== undefined;
        if (replaced) {
          try {
            await edits.replace({
              add: [{ kind: "recovery", update: recovery }],
              drop: recoveryDrops.map((row) => row.key),
              park: apart.map((row) => row.key),
            });
          } catch (error) {
            replaced = false;
            console.error("Could not keep the browser's refused document edits apart", error);
          }
        }
        if (unwritten.length > 0) {
          await keepInMemory(artifactId, unwritten, deleteCount, writer);
        }
        const gone = new Set(
          [...apart, ...elsewhere, ...recoveryDrops].map((row) => keyText(row.key))
        );
        const isGone = (entry: RecordedUpdate): boolean =>
          tainted.has(entry) || (entry.seq !== undefined && gone.has(keyText(ownKey(entry.seq))));
        if (!replaced) {
          if (apart.length > 0) {
            await keepInMemory(artifactId, apart, deleteCount, writer);
          }
          const sendableOnlyHere =
            read === undefined
              ? restoredRows.some((row) => !gone.has(keyText(row.key))) ||
                recorded.some((entry) => !isGone(entry))
              : unstored.some((entry) => entry.stored === false && !isGone(entry));
          if (recoveryParks.length > 0 || recoveryDrops.length > 0 || sendableOnlyHere) {
            keepRecoveryInMemory(artifactId, recovery, deleteCount, writer);
          }
        }
        const changed =
          gone.size > 0 ||
          droppedUnstored.length > 0 ||
          derived.some((entry) => tainted.has(entry));
        for (const entry of recorded) {
          if (isGone(entry)) {
            persistedSeqByOrdinal.delete(entry.ordinal);
          }
        }
        recorded = recorded.filter((entry) => !isGone(entry));
        derived = derived.filter((entry) => !tainted.has(entry));
        restoredRows = restoredRows.filter((row) => !gone.has(keyText(row.key)));
        sent = [];
        lastRefused = undefined;
        seed = undefined;
        await report();
        return {
          changed,
          dropped:
            droppedStored.length +
            droppedUnstored.length +
            droppedElsewhere.length +
            recoveryParks.length,
          kept:
            apart.length +
            unwritten.length +
            elsewhere.length -
            takenOut.length +
            appliedAgain.size,
          keptInTab: unwritten.length + (durable && replaced ? 0 : apart.length),
        };
"""+s[b:]
open(D+'pending-sync.ts','w').write(s)

edit('connection.ts',[
("""  return pending?.readOnly && pending.count > 0
    ? `${savedEdits(pending.count)} saved in this browser can't be sent: this document is read-only.`
    : undefined;
""","""  return pending?.readOnly && pending.count > 0
    ? `${savedEdits(pending.count)} ${pending.stored ? "saved in this browser" : "kept only in this tab"} can't be sent: this document is read-only.`
    : undefined;
"""),
])
edit('KeptEdits.tsx',[
("    notice: string | undefined;\n  }>();\n","    notice: string;\n  }>();\n"),
("""              if (refusal.dropped > 0) {
                setRefused({ artifactId, kept: refusal.kept, notice: refusalNotice(refusal) });
              }
""","""              const notice = refusalNotice(refusal);
              if (notice !== undefined) {
                setRefused({ artifactId, kept: refusal.kept, notice });
              }
"""),
])
k=open(D+'KeptEdits.tsx').read()
name="""  const dispatchName = useQuery({
    enabled: shows && recorded === undefined && documentAnswer?.kind === "live",
    queryFn: () => nameFromDispatch(artifactId),
    queryKey: ["kept-edits", "name", artifactId],
  });
"""
assert k.count(name)==1; k=k.replace(name,'')
after="""    return keptGroups(rows, said, waitingReadOnly);
  }, [rows, answerKind, answerDeleteCount, waitingReadOnly]);
"""
assert k.count(after)==1
k=k.replace(after,after+name.replace("enabled: shows && recorded","enabled: groups.length > 0 && recorded"))
open(D+'KeptEdits.tsx','w').write(k)
edit('KeptEdits.test.tsx',[
("""  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new ApiError(404, { error: "not found" })
  );
  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, view } = renderSignedIn(
    "alice",
    <main>
      <KeptEditsPanel artifactId={artifactId} />
    </main>,
    transport.runtime,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
""","""  const stopFixup = emulateChromiumFocusFixup();
  const { queryClient, view } = renderSignedIn(
    "alice",
    <main>
      <KeptEditsPanel artifactId={artifactId} />
    </main>,
    transport.runtime,
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
"""),
])
edit('pending-sync.test.ts',[
('    changeOf(author, (doc) => replaceText(doc, 0, "shorte"))\n','    changeOf(author, (doc) => replaceText(doc, 0, "spared"))\n'),
('  expect(shown(server)).toContain(">shorte<");\n','  expect(shown(server)).toContain(">spared<");\n'),
])
