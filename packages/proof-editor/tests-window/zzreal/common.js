import {Schema, Slice, Fragment} from "@milkdown/kit/prose/model"
import {Transform, Step, StepMap, StepResult, canSplit, canJoin, findWrapping, liftTarget, ReplaceStep, ReplaceAroundStep} from "@milkdown/kit/prose/transform"
import { createHeadlessProof } from "../../src/lib-headless.js";
import { serverBlockSchema } from "../../tests/block-schema-fixture";
const H = await createHeadlessProof({ blockSchema: serverBlockSchema });
export const schema = H.schema ?? H.parseMarkdown("x").type.schema;
export function rng(seed) { let s = seed >>> 0; const f = () => { s = (s + 0x6D2B79F5) >>> 0; let t = s; t = Math.imul(t ^ t >>> 15, t | 1); t ^= t + Math.imul(t ^ t >>> 7, t | 61); return ((t ^ t >>> 14) >>> 0) / 4294967296 }; f.int = n => Math.floor(f() * n); f.pick = a => a[f.int(a.length)]; return f }
// every character of a run is unique, so loss and duplication can be counted
export class Chars { constructor() { this.n = 0x4E00 } next() { let c = this.n++; if (c >= 0xD800 && c < 0xE000) { this.n = 0xE001; c = 0xE000 } return String.fromCharCode(c) } take(k) { let s = ""; for (let i = 0; i < k; i++) s += this.next(); return s } }
let ids = 0
export const newId = () => "b" + (++ids)
export const resetIds = () => { ids = 0 }
export function startDoc(chars, blocks) {
  const t = n => chars.take(n);
  const md = `${t(12)}\n\n## ${t(8)}\n\n${t(12)}\n\n- ${t(6)}\n- ${t(6)}\n- ${t(6)}\n\n| ${t(4)} | ${t(4)} |\n| --- | --- |\n| ${t(5)} | ${t(5)} |\n| ${t(5)} | ${t(5)} |\n\n> ${t(8)}\n>\n> ${t(8)}\n\n:::callout\n${t(8)}\n\n${t(8)}\n:::\n\n:::requirement{#r1}\n${t(10)}\n\n${t(10)}\n:::\n\n:::ask{#a1}\n${t(8)}\n\n- ${t(5)}\n- ${t(5)}\n:::\n\n${t(12)}\n`;
  const d = H.parseMarkdown(md); d.check(); return d;
}
export const textblocks = doc => { const r = []; doc.descendants((n, pos) => { if (n.isTextblock) r.push({n, pos}); return !n.isTextblock }); return r }
export const blocksOf = doc => { const r = []; doc.descendants((n, pos, parent, index) => { if (n.isBlock) r.push({n, pos, parent, index}); return !n.isTextblock }); return r }
export const textOf = doc => { let s = ""; doc.descendants(n => { if (n.isText) s += n.text }); return s }
// A move as one step whose map carries positions inside the moved block to its new place.
class MoveMap {
  constructor(from, to, target) { this.from = from; this.to = to; this.target = target; this.ranges = []; this.inverted = false }
  map(pos, assoc = 1) { return this.mapResult(pos, assoc).pos }
  mapResult(pos, assoc = 1) {
    const {from, to, target} = this, size = to - from
    let r = pos
    if (pos > from && pos < to) r = target >= to ? pos + (target - to) : pos - (from - target)
    else if (target >= to) { if (pos >= to && (pos < target || pos == target && assoc < 0)) r = pos - size }
    else if (pos <= from && (pos > target || pos == target && assoc > 0)) r = pos + size
    return {pos: r, deleted: false, deletedBefore: false, deletedAfter: false, deletedAcross: false, recover: null}
  }
  recover(v) { return v }
  forEach() {}
  invert() { const size = this.to - this.from; return this.target >= this.to ? new MoveMap(this.target - size, this.target, this.from) : new MoveMap(this.target, this.target + size, this.to) }
}
export class MoveStep extends Step {
  constructor(from, to, target) { super(); this.from = from; this.to = to; this.target = target }
  apply(doc) {
    const {from, to, target} = this
    if (target > from && target < to) return StepResult.fail("move into itself")
    const $f = doc.resolve(from), node = $f.nodeAfter
    if (!node || from + node.nodeSize != to) return StepResult.fail("no whole block")
    const $t = doc.resolve(target)
    try {
      let tr = new Transform(doc)
      if (target >= to) { tr.step(new ReplaceStep(target, target, new Slice(Fragment.from(node), 0, 0))); tr.step(new ReplaceStep(from, to, Slice.empty)) }
      else { tr.step(new ReplaceStep(from, to, Slice.empty)); tr.step(new ReplaceStep(target, target, new Slice(Fragment.from(node), 0, 0))) }
      tr.doc.check(); return StepResult.ok(tr.doc)
    } catch (e) { return StepResult.fail(String(e)) }
  }
  getMap() { return new MoveMap(this.from, this.to, this.target) }
  invert() { const m = this.getMap().invert(); return new MoveStep(m.from, m.to, m.target) }
  map(mapping) { const a = mapping.mapResult(this.from, 1), b = mapping.mapResult(this.to, -1); if (a.deletedAcross || b.deletedAcross || b.pos <= a.pos) return null; const t = mapping.map(this.target, 1); if (t > a.pos && t < b.pos) return null; return new MoveStep(a.pos, b.pos, t) }
  toJSON() { return {stepType: "move", from: this.from, to: this.to, target: this.target} }
}
// one random edit on doc, as steps of a Transform. `deleted` collects what the editor deliberately deleted.
export function randomEdit(doc, r, chars, o) { for (;;) { const n = chars.n; try { const e = randomEdit1(doc, r, chars, o); e.tr.doc.check(); return e } catch (x) { chars.n = n } } }
function randomEdit1(doc, r, chars, {moveStep}) {
  const tr = new Transform(doc), deleted = []
  let typed = ""
  const k = process.env.NAMED ? r() * 0.77 : r(), tbs = textblocks(doc), tb = r.pick(tbs)
  let kind = "type"
  if (k < 0.55) { const at = tb.pos + 1 + r.int(tb.n.content.size + 1); typed = chars.take(1 + r.int(3)); tr.insert(at, schema.text(typed)) }
  else if (k < 0.66) { kind = "split"; const at = tb.pos + 1 + r.int(tb.n.content.size + 1); const $at = doc.resolve(at); const inItem = $at.node(-1)?.type.name == "list_item" && $at.index(-1) == 0 && r() < .7
      const types = inItem ? [{type: schema.nodes.list_item, attrs: {blockId: newId()}}, {type: schema.nodes.paragraph, attrs: {blockId: newId()}}] : [{type: tb.n.type, attrs: {...tb.n.attrs, blockId: newId()}}]
      if (canSplit(doc, at, inItem ? 2 : 1, types)) tr.split(at, inItem ? 2 : 1, types) }
  else if (k < 0.77) { kind = "join"; const c = []; doc.descendants((n, pos) => { if (pos > 0 && n.isBlock && canJoin(doc, pos)) { const b = doc.resolve(pos).nodeBefore; if (b && b.type == n.type) c.push(pos) } }); if (c.length) { const at = r.pick(c); try { const t2 = new Transform(doc); t2.join(at); t2.doc.check(); tr.step(t2.steps[0]) } catch {} } }
  else if (k < 0.84) { kind = "move"; const all = blocksOf(doc).filter(b => b.parent.childCount > 1); if (all.length) { const b = r.pick(all), from = b.pos, to = from + b.n.nodeSize; const $p = doc.resolve(from), parent = $p.parent, start = $p.start(); const at = []; let q = start; for (let i = 0; i <= parent.childCount; i++) { if (q <= from - 1 || q > to) at.push(q); if (i < parent.childCount) q += parent.child(i).nodeSize } const sib = at.filter(x => x != from && x != to); if (sib.length) { const target = r.pick(sib)
      if (moveStep) { const s = new MoveStep(from, to, target); tr.step(s) } else if (target > to) { tr.insert(target, b.n); tr.delete(from, to) } else { tr.delete(from, to); tr.insert(target, b.n) } } } }
  else if (k < 0.89) { kind = "wrap"; const top = []; doc.forEach((n, pos) => { if (n.type.name == "paragraph") top.push({n, pos}) }); if (top.length) { const b = r.pick(top), $a = doc.resolve(b.pos + 1), range = $a.blockRange(); if (r() < .5) { const w = findWrapping(range, schema.nodes.bullet_list, {blockId: newId()}); if (w) { w[1] && (w[1].attrs = {blockId: newId()}); tr.wrap(range, w) } } else { const w = findWrapping(range, schema.nodes.callout, {blockId: newId()}); if (w) tr.wrap(range, w) } } }
  else if (k < 0.92) { kind = "type-change"; if (doc.resolve(tb.pos).parent.type.name == "doc") tr.setNodeMarkup(tb.pos, tb.n.type.name == "heading" ? schema.nodes.paragraph : schema.nodes.heading, {blockId: tb.n.attrs.blockId}) }
  else if (k < 0.96) { kind = "mark"; if (tb.n.content.size > 2) { const a = r.int(tb.n.content.size - 1), b = a + 1 + r.int(tb.n.content.size - a); tr.addMark(tb.pos + 1 + a, tb.pos + 1 + Math.min(b, tb.n.content.size), schema.marks.strong.create()) } }
  else if (k < 0.97) { kind = "drop-block"; const all = blocksOf(doc).filter(b => b.parent.childCount > 1 && b.n.nodeSize < 40); if (all.length) { const b = r.pick(all); deleted.push(...textOf(b.n)); tr.delete(b.pos, b.pos + b.n.nodeSize) } }
  else { kind = "delete"; if (tb.n.content.size > 3) { const a = r.int(tb.n.content.size - 2), b = a + 1 + r.int(2); deleted.push(...doc.textBetween(tb.pos + 1 + a, tb.pos + 1 + b)); tr.delete(tb.pos + 1 + a, tb.pos + 1 + b) } }
  return {tr, kind, typed, deleted}
}
export function verdict(final, expected, deleted) {
  const count = new Map(); for (const c of textOf(final)) count.set(c, (count.get(c) ?? 0) + 1)
  let lost = 0, dup = 0
  for (const c of expected) { const n = count.get(c) ?? 0; if (n == 0 && !deleted.has(c)) lost++; if (n > 1) dup++ }
  return {lost, dup}
}
// event queue with a clock
export class Clock { constructor() { this.q = []; this.t = 0; this.i = 0 } at(d, f) { this.q.push([this.t + d, this.i++, f]) } run() { while (this.q.length) { let m = 0; for (let i = 1; i < this.q.length; i++) if (this.q[i][0] < this.q[m][0] || (this.q[i][0] == this.q[m][0] && this.q[i][1] < this.q[m][1])) m = i; const [t, , f] = this.q.splice(m, 1)[0]; this.t = t; f() } } }
