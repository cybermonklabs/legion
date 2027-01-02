import os
D='/legion/scratch/tmp/edit-size.EMSQLO/second-pages/'
def edit(src,dst,pairs):
    s=open(D+src).read()
    for o,n in pairs:
        assert s.count(o)==1,(src,s.count(o),o[:90])
        s=s.replace(o,n)
    open(D+'new/'+dst,'w').write(s)

edit('pending-rows.ts.proof-editor','pending-rows.ts',[
("  parkedOf(keys: readonly PendingKey[]): Promise<number>;\n","  setApart(): Promise<readonly RestoredEdit[]>;\n"),
("  replace(change: { park: readonly PendingKey[]; add: readonly NewPendingRow[] }): Promise<void>;\n",
"""  replace(change: {
    park: readonly PendingKey[];
    add: readonly NewPendingRow[];
    drop?: readonly PendingKey[];
  }): Promise<void>;
"""),
])
edit('pending-edits.ts.proof-editor','pending-edits.ts',[
("""    async parkedOf(keys) {
      const parked = (await readable()).filter(rowParks);
      return keys.filter((key) => parked.some((row) => sameKey(row, key))).length;
    },
""","""    async setApart() {
      return withMemoryRows(await readable(), memoryDocumentRows(artifactId), writer.login)
        .filter(rowParks)
        .map(restored);
    },
"""),
("    replace({ add, park }) {\n","    replace({ add, drop = [], park }) {\n"),
("""            parkRows(store, park);
            for (const { kind, update } of add) {
""","""            parkRows(store, park);
            for (const key of drop) {
              store.delete(key);
            }
            for (const { kind, update } of add) {
"""),
("  sameBytes,\n  sameKey,\n  visibleTo,\n","  sameBytes,\n  visibleTo,\n"),
])
edit('pending-memory.ts.proof-editor','pending-memory.ts',[
("""    async parkedOf(keys) {
      const parked = readable().filter(rowParks);
      return keys.filter((key) => parked.some((row) => sameKey(row, key))).length;
    },
""","""    async setApart() {
      return readable().filter(rowParks).map(restored);
    },
"""),
("""    replace({ add, park }) {
      parkIn(park);
""","""    replace({ add, drop = [], park }) {
      parkIn(park);
      forgetMemoryRows(artifactId, (row) => drop.some((key) => sameKey(row, key)));
"""),
])
edit('pending-sync.ts.proof-editor','pending-sync.ts',[
# ranges
("""function addDeletions(
  removed: Map<number, ClockRange[]>,
""","""function structRanges(updates: readonly DecodedUpdate[]): Map<number, ClockRange[]> {
  const clients = new Map<number, ClockRange[]>();
  for (const { structs } of updates) {
    for (const struct of structs) {
      if (struct instanceof Y.Skip) {
        continue;
      }
      const { client, clock } = struct.id;
      const ranges = clients.get(client) ?? [];
      clients.set(client, ranges);
      const last = ranges.at(-1);
      if (last !== undefined && last.clock + last.len === clock) {
        last.len += struct.length;
      } else {
        ranges.push({ clock, len: struct.length });
      }
    }
  }
  return clients;
}

function addDeletions(
  removed: Map<number, ClockRange[]>,
"""),
("""  cut: Map<number, number>,
  removed: ReadonlyMap<number, readonly ClockRange[]>,
  gc: boolean
): Y.Doc {
""","""  cut: Map<number, number>,
  removed: ReadonlyMap<number, readonly ClockRange[]>
): Y.Doc {
"""),
("    new Y.Doc({ gc })\n","    new Y.Doc({ gc: false })\n"),
("""  restored: readonly RestoredRow[]
): { recovery: Uint8Array; recoveryParks: RestoredRow[]; tainted: boolean[] } {
""","""  restored: readonly Pick<RestoredRow, "recovery" | "stored" | "sent">[]
): {
  recovery: Uint8Array;
  recoveryParks: RestoredRow[];
  recoveryDrops: RestoredRow[];
  tainted: boolean[];
} {
"""),
("""  const removed = repairDeletions(repairs);
  decoded.forEach((unit, index) => {
    if (tainted[index]) {
      addDeletions(removed, unit.ds.clients);
    }
  });
  const recoveryParks = restored.filter(
    (row) => row.recovery && touchesExcluded(Y.decodeUpdate(row.stored))
  );
  for (const row of recoveryParks) {
    addDeletions(removed, Y.decodeUpdate(row.sent).ds.clients);
  }
  const recovered = cutBack(doc, state, cut, removed, true);
  const recovery = Y.encodeStateAsUpdate(recovered);
  recovered.destroy();
  return { recovery, recoveryParks, tainted };
}
""","""  const removed = repairDeletions(repairs);
  const carried = new Map<number, ClockRange[]>();
  decoded.forEach((unit, index) => {
    addDeletions(tainted[index] ? removed : carried, unit.ds.clients);
  });
  const inRefusedRows = structRanges(decoded.filter((_, index) => tainted[index]));
  const holdsMoreRefused = (update: DecodedUpdate): boolean =>
    [...structRanges([update])].some(([client, ranges]) => {
      const bound = from.get(client);
      return (
        bound !== undefined &&
        rangesLeft(
          ranges,
          [{ clock: 0, len: bound }, ...(inRefusedRows.get(client) ?? [])],
          Number.POSITIVE_INFINITY
        ).length > 0
      );
    });
  const recoveryParks: RestoredRow[] = [];
  const recoveryDrops: RestoredRow[] = [];
  for (const row of restored) {
    const held = row.recovery ? Y.decodeUpdate(row.stored) : undefined;
    if (held === undefined || !touchesExcluded(held)) {
      continue;
    }
    if (holdsMoreRefused(held)) {
      recoveryParks.push(row);
      addDeletions(removed, Y.decodeUpdate(row.sent).ds.clients);
    } else {
      recoveryDrops.push(row);
    }
  }
  for (const [client, ranges] of removed) {
    removed.set(
      client,
      rangesLeft(ranges, carried.get(client) ?? [], Number.POSITIVE_INFINITY)
    );
  }
  const recovered = cutBack(doc, state, cut, removed);
  const recovery = Y.encodeStateAsUpdate(recovered);
  recovered.destroy();
  return { recovery, recoveryDrops, recoveryParks, tainted };
}

function withoutSetApart(
  doc: Y.Doc,
  row: RestoredEdit,
  setApart: readonly RestoredEdit[],
  sendable: readonly RestoredEdit[]
): Uint8Array | undefined {
  const inRow = structRanges([Y.decodeUpdate(row.update)]);
  const seed = new Map<number, number>();
  const units: Uint8Array[] = [];
  const removed = new Map<number, ClockRange[]>();
  for (const { kind, update } of setApart) {
    const decoded = Y.decodeUpdate(update);
    const unsent = [...structRanges([decoded])].flatMap(([client, ranges]) =>
      ranges
        .filter(
          ({ clock, len }) =>
            clock + len > Y.getState(doc.store, client) &&
            (inRow.get(client) ?? []).some(
              (held) => clock < held.clock + held.len && held.clock < clock + len
            )
        )
        .map(({ clock }) => [client, clock] as const)
    );
    if (kind === "recovery" || unsent.length === 0) {
      continue;
    }
    for (const [client, clock] of unsent) {
      seed.set(client, Math.min(clock, seed.get(client) ?? clock));
    }
    units.push(update);
    addDeletions(removed, decoded.ds.clients);
  }
  if (units.length === 0) {
    return row.update;
  }
  const kept = Y.createDeleteSetFromStructStore(doc.store).clients;
  for (const { kind, update } of sendable) {
    if (kind !== "recovery") {
      units.push(update);
      addDeletions(kept, Y.decodeUpdate(update).ds.clients);
    }
  }
  const whole = new Y.Doc({ gc: false });
  Y.applyUpdate(whole, Y.encodeStateAsUpdate(doc));
  Y.applyUpdate(whole, row.update);
  const { recovery, recoveryParks } = planRefusal(whole, seed, [], units, [
    { recovery: true, sent: row.update, stored: row.update },
  ]);
  whole.destroy();
  const deleted = Y.decodeUpdate(recovery).ds.clients;
  const stillDeletes = [...removed].some(([client, ranges]) => {
    const restoredText = rangesLeft(ranges, kept.get(client) ?? [], Number.POSITIVE_INFINITY);
    return (deleted.get(client) ?? []).some(({ clock, len }) =>
      restoredText.some((range) => clock < range.clock + range.len && range.clock < clock + len)
    );
  });
  return recoveryParks.length > 0 || stillDeletes ? undefined : recovery;
}
"""),
("  const clean = cutBack(doc, Y.encodeStateAsUpdate(doc), whole, repairDeletions(repairs), false);\n",
 "  const clean = cutBack(doc, Y.encodeStateAsUpdate(doc), whole, repairDeletions(repairs));\n"),
# admission
("""        candidates.length === 0 ? [] : await edits.adopt(candidates.map((row) => row.key));
      if (readOnly) {
""","""        candidates.length === 0 ? [] : await edits.adopt(candidates.map((row) => row.key));
      const setApart = candidates.some((row) => row.kind === "recovery")
        ? await edits.setApart()
        : [];
      if (readOnly) {
"""),
("""          if (ofAnotherHistory(held, row.update)) {
            parked.push(row);
            continue;
          }
          nextOrdinal += 1;
          const restoredRow: RestoredRow = {
            key: row.key,
            ordinal: nextOrdinal,
            recovery: true,
            stored: row.update,
            sent: row.update,
          };
""","""          const update = ofAnotherHistory(held, row.update)
            ? undefined
            : withoutSetApart(doc, row, setApart, restored);
          if (update === undefined) {
            parked.push(row);
            continue;
          }
          nextOrdinal += 1;
          const restoredRow: RestoredRow = {
            key: row.key,
            ordinal: nextOrdinal,
            recovery: true,
            stored: update,
            sent: update,
          };
"""),
("            Y.applyUpdate(doc, row.update, RECOVERY);\n","            Y.applyUpdate(doc, update, RECOVERY);\n"),
("""          restoredRow.sent = diff ?? row.update;
          if (diff === undefined) {
            send(row.update);
          }
""","""          restoredRow.sent = diff ?? update;
          if (diff === undefined) {
            send(update);
          }
"""),
("          const capture = (update: Uint8Array, origin: unknown) => {\n            if (origin === RECOVERY) {\n              diff = update;\n",
 "          const capture = (emitted: Uint8Array, origin: unknown) => {\n            if (origin === RECOVERY) {\n              diff = emitted;\n"),
# unread
("""    const { recovery, recoveryParks, tainted } = planRefusal(
      doc,
      named,
      repairs,
      [
        ...restoredOrdinary""","""    const { recovery, recoveryDrops, recoveryParks, tainted } = planRefusal(
      doc,
      named,
      repairs,
      [
        ...restoredOrdinary"""),
("    const gone = new Set([...droppedRestored, ...recoveryParks].map((row) => keyText(row.key)));\n",
 "    const gone = new Set(\n      [...droppedRestored, ...recoveryParks, ...recoveryDrops].map((row) => keyText(row.key))\n    );\n"),
("""      recoveryParks.length > 0 ||
      restoredRows.some((row) => !gone.has(keyText(row.key))) ||
""","""      recoveryParks.length > 0 ||
      recoveryDrops.length > 0 ||
      restoredRows.some((row) => !gone.has(keyText(row.key))) ||
"""),
("""    const dropped = droppedRestored.length + droppedRecorded.size;
    return {
      changed: dropped > 0 || droppedHeld.size > 0 || recoveryParks.length > 0,
      dropped,
      kept: keptEdits.length,
      keptInTab: keptEdits.length,
    };
""","""    const dropped = droppedRestored.length + droppedRecorded.size + recoveryParks.length;
    return {
      changed: dropped > 0 || droppedHeld.size > 0 || recoveryDrops.length > 0,
      dropped,
      kept: kept.length,
      keptInTab: kept.length,
    };
"""),
# refused
("""        const rows = await edits.restoreRows().catch((error: unknown) => {
          console.error("Could not read the browser's stored document edits", error);
          return undefined;
        });
        if (destroyed) {
          return NOTHING_DROPPED;
        }
        if (rows === undefined) {
          return await refusedUnread(named);
        }
""","""        const read = await Promise.all([edits.restoreRows(), edits.setApart()]).catch(
          (error: unknown) => {
            console.error("Could not read the browser's stored document edits", error);
            return undefined;
          }
        );
        if (destroyed) {
          return NOTHING_DROPPED;
        }
        if (read === undefined) {
          return await refusedUnread(named);
        }
        const [rows, setApart] = read;
"""),
("""        const { recovery, recoveryParks, tainted } = planRefusal(
          doc,
          named,
""","""        const { recovery, recoveryDrops, recoveryParks, tainted } = planRefusal(
          doc,
          named,
"""),
("""        const parkedRows = stored.filter((_, index) => tainted[index]);
        const droppedUnstored""","""        const droppedUnstored"""),
("""          .filter((_, index) => tainted[stored.length + unstored.length + held.length + index])
          .map((row) => row.key);
        const park = [""","""          .filter((_, index) => tainted[stored.length + unstored.length + held.length + index])
          .map((row) => ({ key: row.key, update: row.sent }));
        const elsewhere = [
          ...droppedElsewhere,
          ...[...droppedUnstored].flatMap((entry) =>
            entry.stored === true && entry.seq !== undefined
              ? [{ key: newFormKey(artifactId, doc.clientID, entry.seq), update: entry.update }]
              : []
          ),
        ];
        const setApartKeys = new Set(setApart.map((row) => keyText(row.key)));
        const takenOut = elsewhere.filter((row) => !setApartKeys.has(keyText(row.key)));
        const heldHere = new Set(restoredRows.map((row) => keyText(row.key)));
        const appliedAgain = stored.filter(
          (row, index) =>
            tainted[index] &&
            row.key[1] !== doc.clientID &&
            !heldHere.has(keyText(row.key)) &&
            takenOut.some(({ update }) => sameBytes(update, row.update))
        );
        const parkedRows = stored.filter((row, index) => tainted[index] && !appliedAgain.includes(row));
        const park = ["""),
("""          await edits.replace({ add: [{ kind: "recovery", update: recovery }], park });
""","""          await edits.replace({
            add: [{ kind: "recovery", update: recovery }],
            drop: recoveryDrops.map((row) => row.key),
            park,
          });
"""),
("""          if (
            recoveryParks.length > 0 ||
            unstored.some(
""","""          if (
            recoveryParks.length > 0 ||
            recoveryDrops.length > 0 ||
            unstored.some(
"""),
("""        const elsewhere = [
          ...droppedElsewhere,
          ...[...droppedUnstored].flatMap((entry) =>
            entry.stored === true && entry.seq !== undefined
              ? [newFormKey(artifactId, doc.clientID, entry.seq)]
              : []
          ),
        ];
        const parkedElsewhere =
          elsewhere.length === 0 ? 0 : await edits.parkedOf(elsewhere).catch(() => 0);
        const gone = new Set([...park, ...droppedElsewhere].map(keyText));
""","""        const gone = new Set(
          [...park, ...[...droppedElsewhere, ...recoveryDrops].map((row) => row.key)].map(keyText)
        );
"""),
("""        return {
          changed: gone.size > 0 || droppedUnstored.size > 0 || droppedHeld.size > 0,
          dropped: parkedRows.length + droppedUnstored.size + droppedElsewhere.length,
          kept: parkedRows.length + unwritten.length + parkedElsewhere,
          keptInTab: unwritten.length + (durable && replaced ? 0 : parkedRows.length),
        };
""","""        return {
          changed: gone.size > 0 || droppedUnstored.size > 0 || droppedHeld.size > 0,
          dropped: park.length + droppedUnstored.size + droppedElsewhere.length,
          kept:
            park.length +
            unwritten.length +
            elsewhere.length -
            takenOut.length +
            appliedAgain.length,
          keptInTab: unwritten.length + (durable && replaced ? 0 : park.length),
        };
"""),
])
