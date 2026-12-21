import { expect, spyOn, test } from "bun:test";
import {
  createEncoder,
  toUint8Array,
  writeUint8,
  writeVarString,
  writeVarUint,
} from "lib0/encoding";
import * as Y from "yjs";
import { AnswerSeries } from "../src/answer-series";
import type { ItemId } from "../src/item-ranges";
import { updateDeletes } from "../src/update-deletes";

/** A delete set as its reader built it: each client's ranges in the order the update holds them. */
function deletesOf(deletes: Y.Transaction["deleteSet"]): [number, [number, number][]][] {
  return [...deletes.clients].map(([client, ranges]) => [
    client,
    ranges.map(({ clock, len }) => [clock, len]),
  ]);
}

/** Requires the reader to read `update`'s delete set as `Y.decodeUpdate` does, and answers the
 *  structs Yjs read. */
function compare(update: Uint8Array): readonly (Y.Item | Y.GC | Y.Skip)[] {
  const decoded = Y.decodeUpdate(update);
  expect(deletesOf(updateDeletes(update))).toEqual(deletesOf(decoded.ds));
  return decoded.structs;
}

/** Numbers below a bound from an xorshift generator started at `seed`. */
function generator(seed: number): (bound: number) => number {
  let state = seed;
  return (bound) => {
    state ^= state << 13;
    state ^= state >>> 17;
    state ^= state << 5;
    return (state >>> 0) % bound;
  };
}

test("reads the same deletes as Yjs without constructing content, across seeded inserts, deletes, formatting, embeds, attributes, nested types, subdocuments, collected content, GC and gaps, and where Yjs's apply and Y.decodeUpdate part, at a struct whose info byte is 0x8a, the delete set the apply applies", () => {
  const next = generator(917);
  const docs = Array.from({ length: 3 }, (_, at) => {
    const doc = new Y.Doc();
    doc.clientID = at + 1;
    return doc;
  });
  const frames: Uint8Array[] = [];
  const kinds = new Set<string>();
  let checked = 0;
  const check = (update: Uint8Array) => {
    for (const struct of compare(update)) {
      kinds.add(
        struct instanceof Y.Item ? struct.content.constructor.name : struct.constructor.name
      );
    }
    checked++;
  };
  const values = [
    [undefined, 2],
    null,
    false,
    true,
    -471,
    1.5,
    Math.PI,
    { count: 19n },
    "é😀\u0000",
    new Uint8Array([0, 128, 255]),
    { key: [true, null, { nested: "value" }] },
  ];
  for (const doc of docs) doc.on("update", (update: Uint8Array) => frames.push(update));
  try {
    for (let round = 0; round < 600; round++) {
      const doc = docs[next(docs.length)];
      const text = doc.getText("text");
      const array = doc.getArray("array");
      const map = doc.getMap("map");
      const xml = doc.getXmlFragment("xml");
      const first = frames.length;
      doc.transact(() => {
        switch (round % 10) {
          case 0:
            text.insert(next(text.length + 1), next(2) === 0 ? "é😀" : "abc");
            break;
          case 1:
            if (text.length > 0) text.delete(next(text.length), 1);
            break;
          case 2:
            if (text.length > 0)
              text.format(0, text.length, { bold: next(2) === 0, author: "page" });
            break;
          case 3:
            text.insertEmbed(next(text.length + 1), { image: "image.png", attrs: [1, "two"] });
            break;
          case 4:
            array.insert(next(array.length + 1), [values[next(values.length)]]);
            break;
          case 5:
            if (array.length > 0) array.delete(next(array.length), 1);
            map.set(`key${next(4)}`, values[next(values.length)]);
            map.set("missing", undefined);
            break;
          case 6: {
            const nested = new Y.Array();
            const child = new Y.Map();
            child.set("attribute", values[next(values.length)]);
            nested.insert(0, [child, new Y.Text("nested"), new Y.XmlHook("hook")]);
            map.set("nested", nested);
            break;
          }
          case 7: {
            const element = new Y.XmlElement("paragraph");
            element.setAttribute("blockId", `block-${round}`);
            element.insert(0, [new Y.XmlText("xml"), new Y.XmlElement("br")]);
            xml.insert(xml.length, [element]);
            break;
          }
          case 8:
            if (xml.length > 0) xml.delete(0, 1);
            map.delete("nested");
            break;
          case 9:
            map.set(
              "document",
              new Y.Doc({ guid: `document-${round}`, gc: false, meta: { kind: "child" } })
            );
            break;
        }
      });
      for (const update of frames.slice(first)) check(update);
      if (round % 6 === 0) check(Y.encodeStateAsUpdate(doc));
      if (round % 31 === 0) {
        const other = docs[(docs.indexOf(doc) + 1) % docs.length];
        Y.applyUpdate(other, Y.encodeStateAsUpdate(doc, Y.encodeStateVector(other)));
      }
    }
    // Joining nonadjacent transaction updates leaves Skip structs between their clock ranges.
    for (let at = 0; at + 3 < frames.length; at += 17)
      check(Y.mergeUpdates([frames[at], frames[at + 3]]));
    // ContentJSON is the older array encoding, which current Yjs reads but no longer writes.
    const encoder = createEncoder();
    for (const number of [1, 1, 87, 0]) writeVarUint(encoder, number);
    writeUint8(encoder, 2);
    writeVarUint(encoder, 1);
    writeVarString(encoder, "legacy");
    writeVarUint(encoder, 2);
    writeVarString(encoder, "undefined");
    writeVarString(encoder, '{"key":"value"}');
    for (const number of [1, 87, 1, 0, 2]) writeVarUint(encoder, number);
    check(toUint8Array(encoder));
    expect(checked).toBeGreaterThan(700);
    expect([...kinds].sort()).toEqual([
      "ContentAny",
      "ContentBinary",
      "ContentDeleted",
      "ContentDoc",
      "ContentEmbed",
      "ContentFormat",
      "ContentJSON",
      "ContentString",
      "ContentType",
      "GC",
      "Skip",
    ]);
    // Yjs's apply takes any struct whose low five bits read 10 as a Skip
    // (`readClientsStructRefs`), where Y.decodeUpdate takes only the byte 10 as one. A frame of
    // one Skip of one clock, with info byte 0x8a, then a delete set naming the seed's b.
    const seed = new Y.Doc();
    seed.clientID = 1;
    seed.getText("text").insert(0, "abc");
    const skipped = createEncoder();
    for (const number of [1, 1, 9, 0]) writeVarUint(skipped, number);
    writeUint8(skipped, 0x8a);
    for (const number of [1, 1, 1, 1, 1, 1]) writeVarUint(skipped, number);
    const frame = toUint8Array(skipped);
    const read = deletesOf(updateDeletes(frame));
    expect(read).toEqual([[1, [[1, 1]]]]);
    expect(() => Y.decodeUpdate(frame)).toThrow();
    const asSkip = frame.slice();
    asSkip[4] = 10;
    expect(deletesOf(Y.decodeUpdate(asSkip).ds)).toEqual(read);
    const applied: Y.Transaction["deleteSet"][] = [];
    seed.on("afterTransaction", (transaction: Y.Transaction) => {
      applied.push(transaction.deleteSet);
    });
    try {
      Y.applyUpdate(seed, frame);
      expect(seed.getText("text").toString()).toBe("ac");
      expect(applied.map(deletesOf)).toEqual([read]);
    } finally {
      seed.destroy();
    }
  } finally {
    for (const doc of docs) doc.destroy();
  }
});

/**
 * A document's update, and the frames of other writers on top of it, which between them write
 * strings, formats, embeds, attributes, values of every kind, binaries, nested types, a
 * subdocument, collected content and GC, and delete the document's own items.
 */
function seededFrames(): { readonly seed: Uint8Array; readonly frames: readonly Uint8Array[] } {
  const page = new Y.Doc();
  page.clientID = 1;
  page.transact(() => {
    const text = page.getText("text");
    text.insert(0, "seed é😀 text");
    text.format(0, 4, { bold: true });
    text.insertEmbed(4, { image: "a.png" });
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", "B");
    paragraph.insert(0, [new Y.XmlText("para")]);
    page.getXmlFragment("xml").insert(0, [paragraph]);
    page.getMap("map").set("key", { nested: [1, "two", null] });
    page.getArray("array").insert(0, [1.5, "x", new Uint8Array([1, 2])]);
  });
  const seed = Y.encodeStateAsUpdate(page);
  page.destroy();
  const edits: readonly ((doc: Y.Doc) => void)[] = [
    (doc) => {
      const text = doc.getText("text");
      text.insert(2, "typed");
      text.delete(8, 3);
      text.format(0, 6, { italic: true, author: "writer" });
    },
    (doc) => {
      const xml = doc.getXmlFragment("xml");
      const heading = new Y.XmlElement("heading");
      heading.setAttribute("blockId", "H");
      heading.setAttribute("level", "2");
      heading.insert(0, [new Y.XmlText("head"), new Y.XmlElement("hardbreak")]);
      xml.insert(1, [heading]);
      xml.delete(0, 1);
    },
    (doc) => {
      doc.getMap("map").set("values", [undefined, null, true, -47, 2.5, { count: 7n }]);
      const array = doc.getArray("array");
      array.insert(1, [new Uint8Array([0, 255]), { key: "é😀" }]);
      array.delete(0, 1);
      doc.getMap("map").set("child", new Y.Doc({ guid: "child" }));
      doc.getText("text").insertEmbed(0, { video: "b.mp4" });
    },
    (doc) => {
      // Deleted in a later transaction, the element's item reaches the frame collected
      // (ContentDeleted) and its children as GC.
      const xml = doc.getXmlFragment("xml");
      const quote = new Y.XmlElement("blockquote");
      quote.insert(0, [new Y.XmlText("quoted")]);
      xml.insert(0, [quote]);
      xml.delete(0, 1);
      doc.getText("text").delete(0, 2);
    },
  ];
  const frames = edits.map((edit, at) => {
    const writer = new Y.Doc();
    writer.clientID = 2 + at;
    Y.applyUpdate(writer, seed);
    const known = Y.encodeStateVector(writer);
    edit(writer);
    const frame = Y.encodeStateAsUpdate(writer, known);
    writer.destroy();
    return frame;
  });
  return { frames, seed };
}

/** A document's state vector and delete set, each in the order Yjs encodes it. */
function stateOf(doc: Y.Doc) {
  return {
    deletes: deletesOf(Y.createDeleteSetFromStructStore(doc.store)),
    vector: [...Y.decodeStateVector(Y.encodeStateVector(doc))],
  };
}

/** What `Y.applyUpdate` does with `bytes` on a document that holds `seed`: whether it threw, and
 *  the document's state before and after. */
function appliedToSeed(seed: Uint8Array, bytes: Uint8Array) {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, seed);
  const before = stateOf(doc);
  let threw = false;
  try {
    Y.applyUpdate(doc, bytes);
  } catch {
    threw = true;
  }
  const after = stateOf(doc);
  doc.destroy();
  return { after, before, threw };
}

/** How each kind of corrupted bytes read, by kind and outcome (`corrupted`). */
type CorruptionCounts = Record<string, Record<string, number>>;

/**
 * Reads truncated, bit-flipped and random bytes from `seededFrames` with Yjs and the reader, and
 * applies those Y.decodeUpdate refuses to a document that holds the seed, with the row's
 * assertions; answers how many of each kind read which way.
 */
function corrupted(): CorruptionCounts {
  const next = generator(4_051);
  const { frames, seed } = seededFrames();
  const inputs: [string, Uint8Array][] = [];
  for (const frame of frames) {
    for (let length = 0; length < frame.length; length++) {
      inputs.push(["truncated", frame.subarray(0, length)]);
    }
    for (let at = 0; at < frame.length; at++) {
      const flipped = frame.slice();
      flipped[at] ^= 1 << next(8);
      inputs.push(["bit-flipped", flipped]);
    }
  }
  for (let count = 0; count < 400; count++) {
    inputs.push(["random", Uint8Array.from({ length: 1 + next(64) }, () => next(256))]);
  }
  const counts: CorruptionCounts = {};
  for (const [kind, bytes] of inputs) {
    let decoded: Y.Transaction["deleteSet"] | undefined;
    try {
      decoded = Y.decodeUpdate(bytes).ds;
    } catch {
      decoded = undefined;
    }
    let read: Y.Transaction["deleteSet"] | undefined;
    try {
      read = updateDeletes(bytes);
    } catch {
      read = undefined;
    }
    let outcome: string;
    if (decoded !== undefined) {
      expect(read === undefined ? undefined : deletesOf(read)).toEqual(deletesOf(decoded));
      outcome = "read as Yjs reads them";
    } else {
      const applied = appliedToSeed(seed, bytes);
      const changed = !Bun.deepEquals(applied.before, applied.after);
      if (read !== undefined) {
        expect({ after: applied.after, threw: applied.threw }).toEqual({
          after: applied.before,
          threw: true,
        });
        outcome = "read alone, and the apply refuses them unchanged";
      } else if (!applied.threw) {
        outcome = "left to Yjs, which applies them";
      } else if (changed) {
        outcome = "left to Yjs, whose apply integrates structs, then throws";
      } else {
        outcome = "left to Yjs, whose apply refuses them unchanged";
      }
    }
    const byOutcome = counts[kind] ?? {};
    byOutcome[outcome] = (byOutcome[outcome] ?? 0) + 1;
    counts[kind] = byOutcome;
  }
  return counts;
}

// Where Y.decodeUpdate throws, the reader may still read a delete set. It reads a struct whose low
// five bits read 10 as a Skip, as Yjs's apply does, and then reads the delete set that apply
// applies (the first row). It skips strings and JSON texts without parsing them, and there Yjs's
// apply, which reads every struct before it integrates one, refuses the bytes before it changes the
// document: the transaction that refusal ends inserted and deleted nothing, so its plan returns
// before it asks frameDeleted. Bytes whose delete set does not read can apply, as Yjs integrates
// their structs first: the reader leaves them to Y.decodeUpdate, which throws, so frameDeleted
// throws where the plan asks it, and the page carries nothing for them.
test("on truncated, bit-flipped and random bytes of seeded frames the reader reads Y.decodeUpdate's delete set wherever Yjs reads one; where it reads one alone, the apply throws and leaves the document's state vector and delete set as they were; and it leaves to Y.decodeUpdate every input whose apply integrates structs before it throws", () => {
  const counts = corrupted();
  const total = (outcome: string) =>
    Object.values(counts).reduce((sum, byOutcome) => sum + (byOutcome[outcome] ?? 0), 0);
  expect(total("read as Yjs reads them")).toBeGreaterThan(0);
  expect(total("read alone, and the apply refuses them unchanged")).toBeGreaterThan(0);
  expect(total("left to Yjs, whose apply integrates structs, then throws")).toBeGreaterThan(0);
});

test("bytes whose structs Yjs integrates before their delete set fails to read are left to Y.decodeUpdate, which throws; the apply's transaction still runs its observers and afterTransaction, and there the series answers frameDeleted with a predicate that throws at its first ask", () => {
  const origin = "the connection";
  const page = new Y.Doc();
  page.clientID = 1;
  page.getText("text").insert(0, "abc");
  const writer = new Y.Doc();
  writer.clientID = 2;
  Y.applyUpdate(writer, Y.encodeStateAsUpdate(page));
  const known = Y.encodeStateVector(writer);
  writer.getText("text").insert(3, "XYZ");
  writer.getText("text").delete(1, 1);
  const frame = Y.encodeStateAsUpdate(writer, known);
  // The frame ends with its one delete range, of the page's b: cut its last byte, the length of
  // that range, and the structs still read whole while the delete set does not.
  const cut = frame.subarray(0, frame.length - 1);
  expect(() => Y.decodeUpdate(cut)).toThrow();
  const decode = Y.decodeUpdate;
  const fallback = spyOn(Y, "decodeUpdate").mockImplementation(decode);
  try {
    expect(() => updateDeletes(cut)).toThrow();
    expect(fallback).toHaveBeenCalledWith(cut);
  } finally {
    fallback.mockRestore();
  }
  const series = new AnswerSeries(page, origin);
  let observed = 0;
  page.getText("text").observe(() => observed++);
  const asked: (((id: ItemId) => boolean) | undefined)[] = [];
  page.on("afterTransaction", (transaction: Y.Transaction) => {
    if (transaction.origin === origin) asked.push(series.frameDeleted(transaction, false));
  });
  try {
    series.arriving(true, cut);
    expect(() => Y.applyUpdate(page, cut, origin)).toThrow();
    expect({ observed, text: page.getText("text").toString() }).toEqual({
      observed: 1,
      text: "abcXYZ",
    });
    expect(asked).toHaveLength(1);
    const [deleted] = asked;
    expect(deleted).toBeDefined();
    expect(() => deleted?.({ client: 1, clock: 1 })).toThrow();
  } finally {
    series.destroy();
    page.destroy();
    writer.destroy();
  }
});

test("leaves an unknown content kind to Yjs rather than guessing where its deletes begin", () => {
  const update = new Uint8Array([1, 1, 9, 0, 11, 1, 1, 116, 0]);
  const decode = Y.decodeUpdate;
  const fallback = spyOn(Y, "decodeUpdate").mockImplementation(decode);
  try {
    expect(() => updateDeletes(update)).toThrow();
    expect(fallback).toHaveBeenCalledWith(update);
  } finally {
    fallback.mockRestore();
  }
});
