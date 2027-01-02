import "fake-indexeddb/auto";
import { createEncoder, toUint8Array, writeVarString, writeVarUint } from "lib0/encoding";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import { writeSyncStep1, writeSyncStep2, writeUpdate } from "y-protocols/sync";
import * as Y from "yjs";
import { createDocumentConnection } from "./packages/proof-editor/src/transport";

const FAULT = process.argv[2];
const NAME = "document";
const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms));

/** The Dispatch server as ygo and docs/livewrite.go order its frames. */
class Server {
  doc = new Y.Doc();
  peers = new Set<any>();
  log: string[] = [];
  holdAcks = false; dropFramesToPeers = false; held: (() => void)[] = [];
  server: any;
  constructor() {
    const self = this;
    this.server = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch(request, server) { return server.upgrade(request) ? undefined : new Response("no"); }, websocket: {
      open(peer) { self.peers.add(peer); self.send(peer, (e) => writeSyncStep1(e, self.doc)); },
      close(peer) { self.peers.delete(peer); },
      message(peer, data) { self.message(peer, new Uint8Array(data as Buffer)); },
    } });
  }
  get url() { return `ws://127.0.0.1:${this.server.port}/d`; }
  frame(kind: number, write: (e: any) => void) { const e = createEncoder(); writeVarString(e, NAME); writeVarUint(e, kind); write(e); return toUint8Array(e); }
  send(peer: any, write: (e: any) => void, kind = 0) { if (!this.dropFramesToPeers) peer.send(this.frame(kind, write)); }
  message(peer: any, data: Uint8Array) {
    const d = createDecoder(data); readVarString(d); const kind = readVarUint(d);
    if (kind === 2) { this.log.push("auth"); this.send(peer, (e) => { writeVarUint(e, 2); writeVarString(e, "read-write"); }, 2); return; }
    if (kind !== 0) return;
    const sub = readVarUint(d); const payload = readVarUint8Array(d);
    if (sub === 0) { this.log.push("step1"); this.send(peer, (e) => writeSyncStep2(e, this.doc, payload)); return; }
    this.log.push(sub === 1 ? "step2" : "update");
    let integrated: Uint8Array | undefined; const take = (u: Uint8Array) => { integrated = u; };
    this.doc.once("update", take); Y.applyUpdate(this.doc, payload, "peer"); this.doc.off("update", take);
    if (integrated) for (const other of this.peers) if (other !== peer) this.send(other, (e) => writeUpdate(e, integrated!));
    const ack = () => this.send(peer, (e) => writeVarUint(e, 1), 8);
    if (this.holdAcks) this.held.push(ack); else ack();
  }
  /** An agent's edit: read on a copy, `between` what arrives before the publish, then the publish. */
  edit(agent: (doc: Y.Doc) => void, between?: () => void) {
    const fork = new Y.Doc(); Y.applyUpdate(fork, Y.encodeStateAsUpdate(this.doc));
    let own: Uint8Array | undefined; fork.once("update", (u) => { own = u; }); fork.transact(() => agent(fork));
    between?.();
    let recorded: Uint8Array | undefined; this.doc.once("update", (u) => { recorded = u; }); Y.applyUpdate(this.doc, own!, "edit");
    const frames = FAULT === "recorded-only" ? [recorded!] : FAULT === "recorded-first" ? [recorded!, own!] : [own!, recorded!];
    for (const u of frames) for (const peer of this.peers) this.send(peer, (e) => writeUpdate(e, u));
  }
  /** An edit another process ran: this one takes its stored rows (docs/room_catch_up.go). */
  catchUp(rows: Uint8Array[], how: "recorded" | "joined" | "each") {
    let recorded: Uint8Array | undefined; this.doc.once("update", (u) => { recorded = u; }); const batch = Y.mergeUpdates(rows); Y.applyUpdate(this.doc, batch, "rows");
    const frames = how === "recorded" ? [recorded!] : how === "joined" ? [batch, recorded!] : [...rows, recorded!];
    for (const u of frames) for (const peer of this.peers) this.send(peer, (e) => writeUpdate(e, u));
  }
  text() { return this.doc.getXmlFragment("prosemirror").toString().replace(/ blockId="\w+"/g, ""); }
}
const block = (id: string, text: string, kind = "paragraph") => { const e = new Y.XmlElement(kind); e.setAttribute("blockId", id); e.insert(0, [new Y.XmlText(text)]); return e; };
const list = (id: string, items: string[]) => { const e = new Y.XmlElement("bullet_list"); e.setAttribute("blockId", id); e.insert(0, items.map((t, i) => { const li = new Y.XmlElement("list_item"); li.insert(0, [block(`${id}${i}`, t)]); return li; })); return e; };
const root = (doc: Y.Doc) => doc.getXmlFragment("prosemirror");
const textOf = (doc: Y.Doc, index: number) => (root(doc).get(index) as Y.XmlElement).get(0) as Y.XmlText;

function newServer(blocks?: () => Y.XmlElement[]) {
  const s = new Server();
  s.doc.transact(() => root(s.doc).insert(0, blocks?.() ?? [block("a", "First one."), block("b", "The red fox walks over the old bridge."), block("c", "Last one.")]));
  return s;
}
let realWebSocket = globalThis.WebSocket; let offline = false;
globalThis.WebSocket = class extends realWebSocket { constructor(url: string, p?: any) { super(offline ? "ws://127.0.0.1:1/" : url, p); } } as any;
interface Page { doc: Y.Doc; lost: any[]; destroy(): void; synced: Promise<void> }
function openPage(s: Server): Page {
  const lost: any[] = []; let done: () => void; const synced = new Promise<void>((r) => { done = r; });
  const c = createDocumentConnection({ artifactId: NAME, url: s.url, reconnectDelayMs: () => 5, callbacks: {
    schemaVersion: 1, schemaCreatable: 1, deleteCount: undefined, writer: { document: undefined, login: "robin" },
    onAdmission() {}, onOutsideSchema() {}, onUpdateRefused() {}, onDeletedSinceOpened() {}, onBusy() {}, onStatus() {}, onPending() {}, onSynced() { done(); },
    onLost(words: any[]) { for (const w of words) if (!lost.some((l) => l.key === w.key)) lost.push(w); },
  } as any });
  return { doc: c.doc, destroy: () => c.destroy(), lost, synced };
}
const person = (page: Page, edit: (doc: Y.Doc) => void) => page.doc.transact(() => edit(page.doc), "typing");
const type = (page: Page, at: number, words: string, index = 1) => { for (const [i, letter] of [...words].entries()) person(page, (d) => textOf(d, index).insert(at + i, letter)); };
const settle = () => sleep(60);
const cut = (s: Server) => { offline = true; for (const p of s.peers) p.close(); };
async function back(s: Server) { offline = false; await sleep(1300); void s; }
const only = process.env.ONLY;
const say = (l: any[]) => l.map((w) => `${JSON.stringify(w.text)} after=${w.after} before=${w.before}`).join(" + ") || "nothing";
let failures = 0;
async function run(name: string, expected: string[], go: (s: Server) => Promise<{ page: Page; s: Server }>, blocks?: () => Y.XmlElement[]) {
  if (only !== undefined && !name.includes(only)) return;
  indexedDB = new (await import("fake-indexeddb")).IDBFactory(); offline = false;
  const { page, s } = await go(newServer(blocks));
  const got = page.lost.map((w) => w.text); const same = s.text() === root(page.doc).toString().replace(/ blockId="\w+"/g, "");
  const ok = JSON.stringify(got) === JSON.stringify(expected) && same; if (!ok) failures += 1;
  console.log(`${ok ? "ok  " : "FAIL"} ${name.padEnd(62)} ${say(page.lost)}${same ? "" : "  TEXTS DIFFER " + s.text() + " | " + root(page.doc).toString()}${process.env.LOG ? "  [" + s.log.join(" ") + "]" : ""}`);
  page.destroy(); s.server.stop(true);
}
const del = (i = 1, n = 1) => (d: Y.Doc) => root(d).delete(i, n);
const rewrite = (text: string) => (d: Y.Doc) => { root(d).delete(1, 1); root(d).insert(1, [block("b", text)]); };
const opened = async (s: Server) => { const page = openPage(s); await page.synced; await settle(); return page; };

await run("live: word between last check and publish, deleted", ["wooden"], async (s) => { const page = await opened(s);
  await new Promise<void>((done) => { s.doc.once("update", () => {}); const fork = () => s.edit(del(), () => {}); 
    // the letters reach the server after the edit's read, before its publish
    const letters: Uint8Array[] = []; const h = (u: Uint8Array) => letters.push(u); page.doc.on("update", h); type(page, 8, "wooden "); page.doc.off("update", h);
    void fork; s.edit(del(), () => { for (const u of letters) Y.applyUpdate(s.doc, u, "peer"); }); done(); });
  await settle(); return { page, s }; });
await run("live: word after the publish, deleted", ["wooden"], async (s) => { const page = await opened(s); s.edit(del()); type(page, 8, "wooden "); await settle(); return { page, s }; });
await run("live: word after the publish, rewritten without it", ["wooden"], async (s) => { const page = await opened(s); s.edit(rewrite("New text.")); type(page, 8, "wooden "); await settle(); return { page, s }; });
await run("live: 'hel' seen, 'lo' between last check and publish", ["hello"], async (s) => { const page = await opened(s); type(page, 8, "hel"); await settle(); const letters: Uint8Array[] = []; const h = (u: Uint8Array) => letters.push(u); page.doc.on("update", h); type(page, 11, "lo "); page.doc.off("update", h); s.edit(del(), () => { for (const u of letters) Y.applyUpdate(s.doc, u, "peer"); }); await settle(); return { page, s }; });
const elsewhere = (how: "recorded" | "joined" | "each", full: false | "collected" | "not collected" = false) => async (s: Server) => { const page = await opened(s);
  const other = new Y.Doc(); Y.applyUpdate(other, Y.encodeStateAsUpdate(s.doc)); const rows: Uint8Array[] = []; other.on("update", (u) => rows.push(u));
  type(page, 8, "wooden "); await settle(); // stored by this process, not yet read by the other one
  other.transact(() => textOf(other, 2).insert(0, "The very ")); other.transact(() => del()(other)); other.transact(() => textOf(other, 0).delete(0, 2));
  if (full) { const q = new Y.Doc({ gc: full === "collected" }); Y.applyUpdate(q, Y.encodeStateAsUpdate(s.doc)); for (const u of rows.slice()) Y.applyUpdate(q, u); Y.applyUpdate(other, Y.encodeStateAsUpdate(q, Y.encodeStateVector(other)), "a page that moved to the other process"); }
  s.catchUp(rows, how); await settle(); return { page, s }; };
await run("other process: its record alone (today)", [], elsewhere("recorded"));
await run("other process: three rows joined, then the record", ["wooden"], elsewhere("joined"));
await run("other process: each row, then the record", ["wooden"], elsewhere("each"));
await run("other process, + a moved page's state (deleted text dropped): joined", ["wooden"], elsewhere("joined", "collected"));
await run("other process, + a moved page's state (deleted text held): joined", ["wooden"], elsewhere("joined", "not collected"));
await run("other process, + a moved page's state (deleted text held): each row", ["wooden"], elsewhere("each", "not collected"));
await run("live: agent had seen the word", [], async (s) => { const page = await opened(s); type(page, 8, "wooden "); await settle(); s.edit(del()); await settle(); return { page, s }; });
await run("live: agent had seen it, the confirmation not yet back", [], async (s) => { const page = await opened(s); s.holdAcks = true; type(page, 8, "wooden "); await settle(); s.edit(del()); await settle(); for (const a of s.held) a(); await settle(); return { page, s }; });
await run("live: agent had seen 'hel' of 'hello'", ["hello"], async (s) => { const page = await opened(s); type(page, 8, "hel"); await settle(); s.edit(del()); type(page, 11, "lo "); await settle(); return { page, s }; });
await run("live: the person deleted the word first", [], async (s) => { const page = await opened(s); type(page, 8, "wooden "); person(page, (d) => textOf(d, 1).delete(8, 7)); s.edit(del()); await settle(); return { page, s }; });
await run("live: the person takes it back by undo", [], async (s) => { const page = await opened(s); const undo = new Y.UndoManager(root(page.doc), { trackedOrigins: new Set(["typing"]) }); type(page, 8, "wooden "); undo.undo(); s.edit(del()); await settle(); return { page, s }; });
await run("live: white space only", [], async (s) => { const page = await opened(s); s.edit(del()); type(page, 8, "   "); await settle(); return { page, s }; });
await run("live: a rewrite that holds the same word", [], async (s) => { const page = await opened(s); s.edit(rewrite("The red wooden fox.")); type(page, 8, "wooden "); await settle(); return { page, s }; });
await run("live: another paragraph is deleted", [], async (s) => { const page = await opened(s); s.edit(del(2)); type(page, 8, "wooden "); await settle(); return { page, s }; });
await run("live: sentence replaced inside the paragraph, word stays", [], async (s) => { const page = await opened(s); s.edit((d) => { const t = textOf(d, 1); t.delete(0, t.length); t.insert(0, "Seven grey boats."); }); type(page, 8, "wooden "); await settle(); return { page, s }; });
await run("live: two paragraphs in one edit", ["wooden", "very"], async (s) => { const page = await opened(s); s.edit(del(1, 2)); type(page, 8, "wooden "); type(page, 5, "very ", 2); await settle(); return { page, s }; });
await run("live: three items typed in a list that goes", ["one\ntwo\nthree"], async (s) => { const page = await opened(s); s.edit(del(1)); for (const w of ["one", "two", "three"]) person(page, (d) => { const l = root(d).get(1) as Y.XmlElement; const li = new Y.XmlElement("list_item"); li.insert(0, [block(w, w)]); l.insert(l.length, [li]); }); await settle(); return { page, s }; }, () => [block("a", "First one."), list("l", ["x"]), block("c", "Last one.")]);
await run("same page comes back: word typed offline, paragraph gone", ["wooden"], async (s) => { const page = await opened(s); cut(s); await settle(); type(page, 8, "wooden "); s.edit(del()); await back(s); return { page, s }; });
await run("same page comes back: word was confirmed, agent had seen it", [], async (s) => { const page = await opened(s); type(page, 8, "wooden "); await settle(); cut(s); await settle(); s.edit(del()); await back(s); return { page, s }; });
await run("same page comes back: 'hel' confirmed, 'lo' offline", ["hello"], async (s) => { const page = await opened(s); type(page, 8, "hel"); await settle(); cut(s); await settle(); type(page, 11, "lo "); s.edit(del()); await back(s); return { page, s }; });
await run("same page: words reached the server, answer lost, twice", ["wooden"], async (s) => { const page = await opened(s); cut(s); await settle(); type(page, 8, "wooden "); s.edit(del()); s.dropFramesToPeers = false; s.holdAcks = true;
  offline = false; const real = s.send.bind(s); let steps = 0; s.send = (peer, write, kind = 0) => { if (peer.data === undefined && kind === 0 && steps++ > 0) return; real(peer, write, kind); }; await sleep(1300); const reached = s.log.filter((l) => l === "update").length; for (const p of s.peers) p.close(); s.send = real; s.holdAcks = false; await sleep(1500); if (!reached) console.log("     (the words did not reach the server the first time)"); return { page, s }; });
const offlineThenLoaded = async (s: Server, before: (page: Page) => Promise<void> | void, agent: (d: Y.Doc) => void) => { const first = await opened(s); await before(first); cut(s); await settle(); type(first, 8 + (before.length ? 0 : 0) + (textOf(first.doc, 1).toString().startsWith("The red hel") ? 3 : 0), textOf(first.doc, 1).toString().startsWith("The red hel") ? "lo " : "wooden "); await settle(); first.destroy(); await settle(); s.edit(agent); offline = false; const page = openPage(s); await page.synced; await settle(); return { page, s }; };
await run("loaded again, then connected: paragraph gone", ["wooden"], (s) => offlineThenLoaded(s, () => {}, del()));
await run("loaded again, then connected: paragraph rewritten", ["wooden"], (s) => offlineThenLoaded(s, () => {}, rewrite("New text.")));
await run("loaded again: 'hel' seen, 'lo' offline", ["hello"], (s) => offlineThenLoaded(s, async (p) => { type(p, 8, "hel"); await settle(); }, del()));
await run("loaded again, words back in; then an edit that never saw them", ["wooden"], async (s) => { const before = Y.encodeStateAsUpdate(s.doc); const r = await offlineThenLoaded(s, () => {}, (d) => textOf(d, 2).insert(0, "The very ")); await settle(); const other = new Y.Doc(); Y.applyUpdate(other, before); const rows: Uint8Array[] = []; other.on("update", (u) => rows.push(u)); other.transact(() => del()(other)); s.catchUp(rows, "joined"); await settle(); return r; });
await run("loaded again: nothing was deleted", [], (s) => offlineThenLoaded(s, () => {}, del(2)));
await run("loaded again: offline pages of new paragraphs, neighbour gone", [], async (s) => { const first = await opened(s); cut(s); await settle(); person(first, (d) => root(d).insert(2, Array.from({ length: 40 }, (_, i) => block(`n${i}`, `New paragraph ${i}.`)))); await settle(); first.destroy(); await settle(); s.edit(del()); offline = false; const page = openPage(s); await page.synced; await settle(); return { page, s }; });
await run("loaded again: the person had deleted the word offline", [], async (s) => { const first = await opened(s); cut(s); await settle(); type(first, 8, "wooden "); person(first, (d) => textOf(d, 1).delete(8, 7)); await settle(); first.destroy(); await settle(); s.edit(del()); offline = false; const page = openPage(s); await page.synced; await settle(); return { page, s }; });
console.log(failures === 0 ? "all as expected" : `${failures} not as expected`);
process.exit(0);
