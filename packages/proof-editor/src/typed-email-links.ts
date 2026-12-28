import type { Mark, Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import {
  AddMarkStep,
  AddNodeMarkStep,
  AttrStep,
  DocAttrStep,
  Mapping,
  RemoveMarkStep,
  RemoveNodeMarkStep,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
  StepMap,
} from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { isRemote } from "./editor/schema/block-ids-plugin";
import {
  emailLinksInText,
  OBJECT_REPLACEMENT,
  type TextRun,
  textRunsOf,
} from "./whole-email-links";

const PASTED_READING_META = "pasted-reading";

type TypedEmailLinksMeta =
  | { readonly load: true }
  | { readonly appended: true; readonly undoRedo: boolean }
  | { readonly written: true };

interface Paste {
  readonly root: Transaction;
  readonly slice: Slice;
  readonly ranges: readonly (readonly [number, number])[];
}

interface Group {
  readonly root: Transaction;
  readonly touched: readonly (readonly [number, number])[];
  readonly undoRedo: boolean;
}

interface TypedEmailLinksState {
  readonly paste: Paste | null;
  readonly group: Group | null;
  readonly unwritten: boolean;
}

export const typedEmailLinksKey = new PluginKey<TypedEmailLinksState>("typedEmailLinks");

export const LOAD: TypedEmailLinksMeta = { load: true };

function rootOf(tr: Transaction): Transaction {
  return (tr.getMeta("appendedTransaction") as Transaction | undefined) ?? tr;
}

interface SyncMeta {
  readonly isChangeOrigin?: boolean;
  readonly isUndoRedoOperation?: boolean;
}

function syncOf(tr: Transaction): SyncMeta | undefined {
  return isRemote(tr) ? (tr.getMeta(ySyncPluginKey) as SyncMeta) : undefined;
}

function sliceOf(tr: Transaction): Slice | undefined {
  const slice = tr.getMeta(PASTED_READING_META) as Slice | undefined;
  return slice?.content === undefined ? undefined : slice;
}

function writtenRange(step: Step, before: ProseMirrorNode): [number, number] | null {
  if (step instanceof AttrStep || step instanceof DocAttrStep) return null;
  if (step instanceof AddNodeMarkStep || step instanceof RemoveNodeMarkStep) return null;
  if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) return [step.from, step.to];
  if (step instanceof ReplaceStep) return [step.from, step.from + step.slice.size];
  if (step instanceof ReplaceAroundStep) {
    const node = before.nodeAt(step.from);
    const replacement = step.slice.content.firstChild;
    const markup =
      step.insert === 1 &&
      step.gapFrom === step.from + 1 &&
      step.gapTo === step.to - 1 &&
      step.slice.openStart === 0 &&
      step.slice.openEnd === 0 &&
      step.slice.content.childCount === 1 &&
      node !== null &&
      replacement?.type === node.type;
    if (markup) return null;
    const map = step.getMap();
    return [map.map(step.from, -1), map.map(step.to, 1)];
  }
  let range: [number, number] | null = null;
  step.getMap().forEach((_oldStart, _oldEnd, newStart, newEnd) => {
    range = range === null ? [newStart, newEnd] : [range[0], newEnd];
  });
  return range;
}

function difference(
  before: ProseMirrorNode,
  after: ProseMirrorNode
): [StepMap, [number, number] | null] {
  const start = before.content.findDiffStart(after.content);
  if (start === null) return [StepMap.empty, null];
  const end = before.content.findDiffEnd(after.content) ?? {
    a: before.content.size,
    b: after.content.size,
  };
  let endBefore = end.a;
  let endAfter = end.b;
  const overlap = start - Math.min(endBefore, endAfter);
  if (overlap > 0) {
    endBefore += overlap;
    endAfter += overlap;
  }
  return [new StepMap([start, endBefore - start, endAfter - start]), [start, endAfter]];
}

function insertedRanges(tr: Transaction): [number, number][] {
  const ranges: [number, number][] = [];
  tr.mapping.maps.forEach((map, index) => {
    const rest = tr.mapping.slice(index + 1);
    map.forEach((_oldStart, _oldEnd, newStart, newEnd) => {
      const from = rest.map(newStart, 1);
      const to = rest.map(newEnd, -1);
      if (to > from) ranges.push([from, to]);
    });
  });
  return ranges;
}

interface Word {
  readonly from: number;
  readonly to: number;
  readonly ended: boolean;
}

function wordsOf(runs: readonly TextRun[], followed: boolean): Word[] {
  const words: Word[] = [];
  let start = 0;
  let offset = 0;
  for (const run of runs) {
    for (let at = 0; at < run.text.length; at += 1) {
      if (run.node === "hardBreak" || /\s/u.test(run.text[at])) {
        words.push({ from: start, to: offset + at, ended: true });
        start = offset + at + 1;
      }
    }
    offset += run.text.length;
  }
  words.push({ from: start, to: offset, ended: followed });
  return words;
}

interface LinkRun {
  readonly from: number;
  readonly to: number;
  readonly href: string;
}

function linksOf(runs: readonly TextRun[]): LinkRun[] {
  const links: LinkRun[] = [];
  let offset = 0;
  for (const run of runs) {
    const end = offset + run.text.length;
    const last = links.at(-1);
    if (run.link !== null && run.node === undefined) {
      if (last !== undefined && last.to === offset && last.href === run.link) {
        links[links.length - 1] = { ...last, to: end };
      } else {
        links.push({ from: offset, to: end, href: run.link });
      }
    }
    offset = end;
  }
  return links;
}

function sliceCharacters(slice: Slice): { char: string; link: Mark | undefined }[] {
  const out: { char: string; link: Mark | undefined }[] = [];
  slice.content.descendants((node) => {
    if (!node.isInline) return true;
    const link = node.marks.find((mark) => mark.type.name === "link");
    const text = node.isText ? (node.text ?? "") : OBJECT_REPLACEMENT;
    for (let at = 0; at < text.length; at += 1) out.push({ char: text.charAt(at), link });
    return false;
  });
  return out;
}

function givePastedLinks(
  tr: Transaction,
  ranges: readonly (readonly [number, number])[],
  slice: Slice
): void {
  const read = sliceCharacters(slice);
  let index = 0;
  const off: [number, number, Mark][] = [];
  const sorted = [...ranges].sort((a, b) => a[0] - b[0]);
  for (const [from, to] of sorted) {
    tr.doc.nodesBetween(from, to, (node, pos) => {
      if (!node.isInline) return true;
      const start = Math.max(from, pos);
      const end = Math.min(to, pos + node.nodeSize);
      for (let at = start; at < end && index < read.length; at += 1) {
        const expected = read[index];
        const char = node.isText ? (node.text ?? "")[at - pos] : OBJECT_REPLACEMENT;
        if (char !== expected.char) {
          index = read.length;
          return false;
        }
        index += 1;
        for (const mark of node.marks) {
          if (mark.type.name !== "link" || (expected.link !== undefined && mark.eq(expected.link)))
            continue;
          const last = off.at(-1);
          if (last !== undefined && last[1] === at && last[2].eq(mark)) last[1] = at + 1;
          else off.push([at, at + 1, mark]);
        }
      }
      return false;
    });
  }
  for (const [from, to, mark] of off) tr.removeMark(from, to, mark);
}

interface BatchReading {
  readonly touched: readonly (readonly [number, number])[];
  readonly mapping: Mapping;
  readonly undoRedo: boolean;
}

function readBatch(transactions: readonly Transaction[], unwritten: boolean): BatchReading {
  const maps: StepMap[] = [];
  const written: { at: number; range: [number, number] }[] = [];
  let undoRedo = false;
  for (const tr of transactions) {
    const root = rootOf(tr);
    const own = (tr.getMeta(typedEmailLinksKey) as TypedEmailLinksMeta | undefined) !== undefined;
    const rootMeta = root.getMeta(typedEmailLinksKey) as TypedEmailLinksMeta | undefined;
    const load = rootMeta !== undefined && "load" in rootMeta;
    const sync = syncOf(root);
    const undo = sync !== undefined && (sync.isUndoRedoOperation === true || unwritten);
    const person = !own && !load && (sync === undefined || undo);
    if (tr === root && undo) {
      const [map, range] = difference(tr.before, tr.doc);
      maps.push(map);
      if (range !== null) {
        written.push({ at: maps.length, range });
        undoRedo = true;
      }
      continue;
    }
    tr.steps.forEach((step, index) => {
      maps.push(step.getMap());
      const range = person ? writtenRange(step, tr.docs[index]) : null;
      if (range !== null) written.push({ at: maps.length, range });
    });
  }
  const mapping = new Mapping(maps);
  const touched = written.map(({ at, range }): [number, number] => {
    const rest = mapping.slice(at);
    return [rest.map(range[0], -1), rest.map(range[1], 1)];
  });
  return { touched, mapping, undoRedo };
}

function lastTextblockStart(node: ProseMirrorNode, contentStart: number): number {
  let end = contentStart + node.content.size;
  for (let index = node.childCount - 1; index >= 0; index -= 1) {
    const child = node.child(index);
    end -= child.nodeSize;
    if (child.isTextblock) return end + 1;
    const inside = child.isLeaf ? -1 : lastTextblockStart(child, end + 1);
    if (inside >= 0) return inside;
  }
  return -1;
}

function touchedTextblocks(
  doc: ProseMirrorNode,
  ranges: readonly (readonly [number, number])[]
): { node: ProseMirrorNode; start: number; followed: boolean }[] {
  const found = new Map<number, ProseMirrorNode>();
  for (const [from, to] of ranges) {
    doc.nodesBetween(Math.max(0, from - 1), Math.min(doc.content.size, to + 1), (node, pos) => {
      if (!node.isTextblock) return true;
      const start = pos + 1;
      if (start <= to && start + node.content.size >= from) found.set(start, node);
      return false;
    });
  }
  const lastTextblock = lastTextblockStart(doc, 0);
  return [...found.entries()]
    .sort(([a], [b]) => a - b)
    .map(([start, node]) => ({ node, start, followed: start < lastTextblock }));
}

function heldBefore(
  before: ProseMirrorNode,
  mapping: Mapping,
  ranges: readonly (readonly [number, number])[]
): { rule: Set<number>; linked: Set<number> } {
  const rule = new Set<number>();
  const linked = new Set<number>();
  const back = mapping.invert();
  for (const [from, to] of ranges) {
    const oldFrom = Math.max(0, back.map(from, -1) - 1);
    const oldTo = Math.min(before.content.size, back.map(to, 1) + 1);
    before.nodesBetween(oldFrom, oldTo, (node, pos) => {
      if (!node.isTextblock) return true;
      const runs = textRunsOf(node);
      const text = runs.map((run) => run.text).join("");
      for (const link of linksOf(runs)) {
        const whole = link.href === `mailto:${text.slice(link.from, link.to)}`;
        for (let offset = link.from; offset < link.to; offset += 1) {
          const result = mapping.mapResult(pos + 1 + offset, 1);
          if (result.deletedAfter) continue;
          linked.add(result.pos);
          if (whole) rule.add(result.pos);
        }
      }
      return false;
    });
  }
  return { rule, linked };
}

type LinkChange = readonly [from: number, to: number, href: string | null];

function keepTextblock(
  node: ProseMirrorNode,
  start: number,
  followed: boolean,
  touched: readonly (readonly [number, number])[],
  pasted: readonly (readonly [number, number])[],
  held: { rule: Set<number>; linked: Set<number> }
): LinkChange[] {
  if (node.type.spec.code === true) return [];
  const runs = textRunsOf(node);
  const text = runs.map((run) => run.text).join("");
  const pastedAt = (pos: number) => pasted.some(([from, to]) => pos >= from && pos < to);
  const outsidePaste = wordsOf(runs, followed).filter((word) => {
    if (pasted.length === 0 || word.to === word.from) return true;
    for (let offset = word.from; offset < word.to; offset += 1)
      if (!pastedAt(start + offset)) return true;
    return false;
  });
  const words = outsidePaste.filter((word) =>
    touched.some(([from, to]) => start + word.from <= to && start + word.to >= from)
  );
  const ended = outsidePaste.filter((word) => word.ended);
  const holds = (link: LinkRun, set: Set<number>) => {
    for (let offset = link.from; offset < link.to; offset += 1)
      if (set.has(start + offset)) return true;
    return false;
  };
  const kept = (offset: number) =>
    pastedAt(start + offset) && !words.some((word) => offset >= word.from && offset < word.to);
  const linkedRuns = (
    links: readonly (string | null)[],
    dropped: (offset: number) => boolean
  ): TextRun[] => {
    const out: TextRun[] = [];
    let runStart = 0;
    for (const run of runs) {
      if (run.node !== undefined) out.push(run);
      else {
        const linkAt = (offset: number) => (dropped(offset) ? null : links[offset]);
        for (let at = 0; at < run.text.length; ) {
          const link = linkAt(runStart + at);
          let next = at + 1;
          while (next < run.text.length && linkAt(runStart + next) === link) next += 1;
          out.push({ ...run, text: run.text.slice(at, next), link });
          at = next;
        }
      }
      runStart += run.text.length;
    }
    return out;
  };
  const original: (string | null)[] = [];
  for (const run of runs) {
    for (let at = 0; at < run.text.length; at += 1)
      original.push(run.node === undefined ? run.link : null);
  }
  let current = original;
  for (let round = 0; round < 4; round += 1) {
    const ruleShaped = linksOf(linkedRuns(current, () => false)).filter(
      (link) =>
        words.some((word) => link.from < word.to && link.to > word.from) &&
        (holds(link, held.rule) ||
          (!holds(link, held.linked) && link.href === `mailto:${text.slice(link.from, link.to)}`))
    );
    if (
      round === 0 &&
      ruleShaped.length === 0 &&
      !ended.some((word) => text.slice(word.from, word.to).includes("@"))
    ) {
      return [];
    }
    const off = (offset: number) =>
      !kept(offset) && ruleShaped.some((link) => offset >= link.from && offset < link.to);
    const rule = emailLinksInText(linkedRuns(current, off));
    const wanted = current.map((link, offset) => (off(offset) ? null : link));
    const place = (from: number, to: number, href: string) => {
      for (let offset = from; offset < to; offset += 1) if (!kept(offset)) wanted[offset] = href;
    };
    for (const link of ruleShaped) {
      const old: number[] = [];
      const all: number[] = [];
      for (let offset = link.from; offset < link.to; offset += 1) {
        all.push(offset);
        if (held.rule.has(start + offset)) old.push(offset);
      }
      const anchors = old.length > 0 ? old : all;
      const onto = rule.find((candidate) =>
        anchors.some((offset) => offset >= candidate.from && offset < candidate.to)
      );
      if (onto !== undefined) place(onto.from, onto.to, onto.href);
    }
    for (const word of ended) {
      for (const linked of rule.filter(
        (candidate) => candidate.from >= word.from && candidate.to <= word.to
      )) {
        place(linked.from, linked.to, linked.href);
      }
    }
    const fromStanding: { from: number; to: number; href: string }[] = [];
    for (let reading = 0; reading < 4; reading += 1) {
      const before = wanted.slice();
      const standing = emailLinksInText(linkedRuns(wanted, () => false));
      for (const word of ended) {
        for (const linked of standing.filter(
          (candidate) => candidate.from >= word.from && candidate.to <= word.to
        )) {
          if (wanted.slice(linked.from, linked.to).some((link) => link !== linked.href)) {
            fromStanding.push(linked);
          }
          place(linked.from, linked.to, linked.href);
        }
      }
      if (wanted.every((link, offset) => link === before[offset])) break;
    }
    const same = (
      link: { from: number; to: number; href: string },
      candidate: { from: number; to: number; href: string }
    ) => candidate.from === link.from && candidate.to === link.to && candidate.href === link.href;
    for (const link of fromStanding.length > 1 ? fromStanding : []) {
      if (rule.some((candidate) => same(link, candidate))) continue;
      const alone = wanted.map((href, offset) =>
        offset >= link.from && offset < link.to ? null : href
      );
      if (
        !emailLinksInText(linkedRuns(alone, () => false)).some((candidate) => same(link, candidate))
      ) {
        for (let offset = link.from; offset < link.to; offset += 1) {
          if (!kept(offset)) wanted[offset] = null;
        }
      }
    }
    if (wanted.every((link, offset) => link === current[offset])) break;
    current = wanted;
  }
  const changes: LinkChange[] = [];
  for (let offset = 0; offset < current.length; ) {
    if (current[offset] === original[offset]) {
      offset += 1;
      continue;
    }
    let to = offset + 1;
    while (to < current.length && current[to] !== original[to] && current[to] === current[offset])
      to += 1;
    changes.push([start + offset, start + to, current[offset]]);
    offset = to;
  }
  return changes;
}

export const typedEmailLinksPlugin = $prose(
  () =>
    new Plugin<TypedEmailLinksState>({
      key: typedEmailLinksKey,
      state: {
        init: () => ({ paste: null, group: null, unwritten: false }),
        apply(tr, value) {
          const meta = tr.getMeta(typedEmailLinksKey) as TypedEmailLinksMeta | undefined;
          let unwritten = value.unwritten;
          if (meta !== undefined && "written" in meta) unwritten = false;
          else if (meta !== undefined && "appended" in meta && meta.undoRedo) unwritten = true;
          const root = rootOf(tr);
          const slice = sliceOf(tr);
          let paste = value.paste;
          if (slice !== undefined) {
            paste = { root: tr, slice, ranges: insertedRanges(tr) };
          } else if (paste !== null && root === paste.root) {
            paste = {
              ...paste,
              ranges: paste.ranges.map(
                ([from, to]) => [tr.mapping.map(from, 1), tr.mapping.map(to, -1)] as const
              ),
            };
          } else {
            paste = null;
          }
          let group = value.group;
          if (group !== null && root === group.root) {
            if (tr.docChanged) {
              const mapped = group.touched.map(
                ([from, to]) => [tr.mapping.map(from, -1), tr.mapping.map(to, 1)] as const
              );
              group = {
                ...group,
                touched: [...mapped, ...readBatch([tr], value.unwritten).touched],
              };
            }
          } else if (!tr.docChanged) {
            group = null;
          } else {
            const reading = readBatch([tr], value.unwritten);
            group =
              reading.touched.length === 0
                ? null
                : { root, touched: reading.touched, undoRedo: reading.undoRedo };
          }
          return paste === value.paste && group === value.group && unwritten === value.unwritten
            ? value
            : { paste, group, unwritten };
        },
      },
      appendTransaction(transactions, oldState, newState) {
        if (!transactions.some((tr) => tr.docChanged)) return null;
        const reading = readBatch(
          transactions,
          typedEmailLinksKey.getState(oldState)?.unwritten ?? false
        );
        if (reading.touched.length === 0) return null;
        const state = typedEmailLinksKey.getState(newState);
        const paste =
          state?.paste != null && transactions.some((tr) => rootOf(tr) === state.paste?.root)
            ? state.paste
            : null;
        const group =
          state?.group != null && transactions.some((tr) => rootOf(tr) === state.group?.root)
            ? state.group
            : null;
        const touched = group?.touched ?? reading.touched;
        const tr = newState.tr;
        if (paste !== null && transactions.includes(paste.root))
          givePastedLinks(tr, paste.ranges, paste.slice);
        const held = heldBefore(oldState.doc, reading.mapping, touched);
        const changes: LinkChange[] = [];
        for (const { node, start, followed } of touchedTextblocks(tr.doc, touched)) {
          changes.push(...keepTextblock(node, start, followed, touched, paste?.ranges ?? [], held));
        }
        const linkType = newState.schema.marks.link;
        for (const [from, to] of changes) tr.removeMark(from, to, linkType);
        for (const [from, to, href] of changes) {
          if (href !== null) tr.addMark(from, to, linkType.create({ href }));
        }
        if (!tr.docChanged) return null;
        const undoRedo = group?.undoRedo ?? reading.undoRedo;
        const meta: TypedEmailLinksMeta = { appended: true, undoRedo };
        return tr.setMeta(typedEmailLinksKey, meta);
      },
      view: () => {
        let scheduled = false;
        return {
          update(view) {
            if (scheduled || typedEmailLinksKey.getState(view.state)?.unwritten !== true) return;
            scheduled = true;
            queueMicrotask(() => {
              scheduled = false;
              if (view.isDestroyed) return;
              const written: TypedEmailLinksMeta = { written: true };
              view.dispatch(
                view.state.tr.setMeta("addToHistory", false).setMeta(typedEmailLinksKey, written)
              );
            });
          },
        };
      },
    })
);
