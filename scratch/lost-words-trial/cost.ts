import { createEncoder, toUint8Array, writeVarString, writeVarUint } from "lib0/encoding";
import { writeSyncStep2, writeUpdate } from "y-protocols/sync";
import * as Y from "yjs";
import { startLostWords } from "./packages/proof-editor/src/lost-words";
const root = (d: Y.Doc) => d.getXmlFragment("prosemirror");
const block = (id: string, text: string) => { const e = new Y.XmlElement("paragraph"); e.setAttribute("blockId", id); e.insert(0, [new Y.XmlText(text)]); return e; };
const frame = (w: (e: any) => void) => { const e = createEncoder(); writeVarString(e, "d"); writeVarUint(e, 0); w(e); return toUint8Array(e); };
const server = new Y.Doc(); const words = "the red fox walks over the old bridge and back ".repeat(6);
server.transact(() => root(server).insert(0, Array.from({ length: 3800 }, (_, i) => block(`b${i}`, words + i))));
const state = Y.encodeStateAsUpdate(server); console.log("document", (state.length / 1048576).toFixed(2), "MB,", root(server).length, "paragraphs");
const median = (xs: number[]) => xs.sort((a, b) => a - b)[xs.length >> 1].toFixed(3);
for (const watched of [false, true]) {
  const page = new Y.Doc(); Y.applyUpdate(page, state); const origin = {}; let lost = 0; const own: Uint8Array[] = [];
  const w = watched ? startLostWords({ doc: page, remoteOrigin: origin, unconfirmed: () => own, onLost: (l) => { lost += l.length; } }) : undefined;
  page.on("update", (u, o) => { if (o !== origin) own.push(u); });
  const receive = (u: Uint8Array) => { const f = frame((e) => writeUpdate(e, u)); const at = performance.now(); w?.frameReceived(f); Y.applyUpdate(page, u, origin); return performance.now() - at; };
  const f0 = frame((e) => writeSyncStep2(e, server, Y.encodeStateVector(page))); const t0 = performance.now(); w?.frameReceived(f0); const t1 = performance.now(); page.transact(() => {}, origin);
  for (let p = 0; p < 200; p += 1) for (let i = 0; i < 20; i += 1) (((root(page).get(p) as Y.XmlElement).get(0)) as Y.XmlText).insert(4 + i, "x");
  const copy = new Y.Doc(); Y.applyUpdate(copy, state);
  const edits: number[] = []; const editsOf = (d: Y.Doc, run: () => void) => { let u!: Uint8Array; d.once("update", (x) => { u = x; }); d.transact(run); return u; };
  for (let i = 0; i < 300; i += 1) edits.push(receive(editsOf(copy, () => (((root(copy).get(2000 + i) as Y.XmlElement).get(0)) as Y.XmlText).insert(3, "y"))));
  const removals: number[] = []; for (let i = 0; i < 100; i += 1) removals.push(receive(editsOf(copy, () => root(copy).delete(3000, 1))));
  const loss = receive(editsOf(copy, () => root(copy).delete(0, 1))); const many = receive(editsOf(copy, () => root(copy).delete(0, 199))); const all = receive(editsOf(copy, () => root(copy).delete(0, root(copy).length)));
  const context: number[] = []; if (w) page.on("afterTransaction", (t) => { if (t.local) { const at = performance.now(); w.contextOf(t); context.push(performance.now() - at); } });
  const p2 = block("z", words); page.transact(() => root(page).insert(0, [p2])); for (let i = 0; i < 200; i += 1) (p2.get(0) as Y.XmlText).insert(4 + i, "q");
  console.log(watched ? "with the watch   " : "without the watch", "one letter", median(edits), "ms | one paragraph goes", median(removals), "ms | with 20 own letters", loss.toFixed(2), "ms | 199 such paragraphs", many.toFixed(1), "ms | the whole rest", all.toFixed(1), "ms | answer at connect, 0 own", (t1 - t0).toFixed(2), "ms", watched ? `| row's context, per own letter ${median(context)} ms | lost entries ${lost}` : "");
}
