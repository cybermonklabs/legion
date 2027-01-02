import * as Y from "yjs";
const root = (d: Y.Doc) => d.getXmlFragment("prosemirror");
const para = (t: string) => { const e = new Y.XmlElement("paragraph"); e.insert(0, [new Y.XmlText(t)]); return e; };
const text = (d: Y.Doc, i: number) => (root(d).get(i) as Y.XmlElement).get(0) as Y.XmlText;
const ds = (u: Uint8Array) => { const d = Y.decodeUpdate(u); return JSON.stringify([...d.ds.clients].map(([c, r]) => [names.get(c) ?? c, r.map((x: any) => [x.clock, x.len])])) + " structs " + d.structs.map((x: any) => `${x.constructor.name}:${names.get(x.id.client) ?? x.id.client}:${x.id.clock}+${x.length}`).join(" "); };
const names = new Map<number, string>();
for (const gc of [true, false]) {
  const base = new Y.Doc(); names.set(base.clientID, "base"); root(base).insert(0, [para("one"), para("the red fox"), para("three")]);
  const page = new Y.Doc(); names.set(page.clientID, "page"); Y.applyUpdate(page, Y.encodeStateAsUpdate(base)); text(page, 1).insert(8, "wooden ");
  const other = new Y.Doc(); names.set(other.clientID, "other"); Y.applyUpdate(other, Y.encodeStateAsUpdate(base)); const rows: Uint8Array[] = []; other.on("update", (u) => rows.push(u));
  root(other).delete(1, 1);
  const moved = new Y.Doc({ gc }); Y.applyUpdate(moved, Y.encodeStateAsUpdate(page)); Y.applyUpdate(moved, rows[0]);
  const diff = Y.encodeStateAsUpdate(moved, Y.encodeStateVector(other));
  console.log("gc", gc, "\n the edit's row   ", ds(rows[0]), "\n moved page's diff", ds(diff)); Y.applyUpdate(other, diff); console.log(" row stored of it ", ds(rows[1]), "\n joined           ", ds(Y.mergeUpdates(rows)));
}
