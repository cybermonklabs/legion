import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  asciiAlphanumeric,
  asciiAtext,
  asciiPunctuation,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";
import { codes } from "micromark-util-symbol";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { markdownSource } from "./typed-block-drawing";
import { remarkKeepAddressesWhole } from "./whole-addresses";

type MdastNode = {
  type: string;
  url?: string;
  value?: string;
  children?: MdastNode[];
  position?: { start?: { offset?: number }; end?: { offset?: number } };
};

type TextNode = MdastNode & { value: string };

function isLocalPart(code: number): boolean {
  return (
    code === codes.plusSign ||
    code === codes.dash ||
    code === codes.dot ||
    code === codes.underscore ||
    (code >= codes.digit0 && code <= codes.digit9) ||
    (code >= codes.uppercaseA && code <= codes.uppercaseZ) ||
    (code >= codes.lowercaseA && code <= codes.lowercaseZ)
  );
}

function isAtext(code: number): boolean {
  return code === codes.exclamationMark || asciiAtext(code);
}

function isText(node: MdastNode | undefined): node is TextNode {
  return node?.type === "text" && typeof node.value === "string";
}

function endsInRunCharacter(node: MdastNode): boolean {
  if (typeof node.value === "string") {
    return node.value !== "" && isAtext(node.value.charCodeAt(node.value.length - 1));
  }
  const last = node.children?.at(-1);
  return last !== undefined && endsInRunCharacter(last);
}

function bareLinkText(node: MdastNode, source: string): TextNode | undefined {
  if (node.type !== "link" || node.children?.length !== 1) return undefined;
  const text = node.children[0];
  if (!isText(text) || text.value === "") return undefined;
  const url = node.url;
  if (url !== text.value && url !== `http://${text.value}` && url !== `mailto:${text.value}`) {
    return undefined;
  }
  if (node.position === undefined) return text.position === undefined ? text : undefined;
  const offset = node.position.start?.offset;
  if (offset === undefined) return undefined;
  const first = source.charCodeAt(offset);
  if (first === codes.leftSquareBracket || first === codes.lessThan) return undefined;
  return source[offset] === text.value[0] ? text : undefined;
}

function bareAddress(node: MdastNode, source: string): TextNode | undefined {
  const text = bareLinkText(node, source);
  return text !== undefined && node.url === `mailto:${text.value}` ? text : undefined;
}

const URL_PATTERN = /(https?:\/\/|www(?=\.))([-.\w]+)([^ \t\r\n]*)/gi;

function findUrl(protocol: string, domain: string, path: string, match: RegExpExecArray) {
  if (!previous(match)) return false;
  if (/^w/i.test(protocol)) {
    domain = protocol + domain;
    protocol = "";
  }
  if (!isCorrectDomain(domain)) return false;
  const parts = splitUrl(domain + path);
  if (!parts[0]) return false;
  return protocol + parts[0];
}

function isCorrectDomain(domain: string): boolean {
  const parts = domain.split(".");
  const last = parts[parts.length - 1];
  const nextToLast = parts[parts.length - 2];
  return !(
    parts.length < 2 ||
    (last && (/_/.test(last) || !/[a-zA-Z\d]/.test(last))) ||
    (nextToLast && (/_/.test(nextToLast) || !/[a-zA-Z\d]/.test(nextToLast)))
  );
}

function splitUrl(url: string): [string, string | undefined] {
  const trailExec = /[!"&'),.:;<>?\]}]+$/.exec(url);
  if (!trailExec) return [url, undefined];
  url = url.slice(0, trailExec.index);
  let trail = trailExec[0];
  let closingParenIndex = trail.indexOf(")");
  const openingParens = url.split("(").length - 1;
  let closingParens = url.split(")").length - 1;
  while (closingParenIndex !== -1 && openingParens > closingParens) {
    url += trail.slice(0, closingParenIndex + 1);
    trail = trail.slice(closingParenIndex + 1);
    closingParenIndex = trail.indexOf(")");
    closingParens++;
  }
  return [url, trail];
}

function previous(match: RegExpExecArray): boolean {
  const code = match.input.charCodeAt(match.index - 1);
  return match.index === 0 || unicodeWhitespace(code) || unicodePunctuation(code);
}

export function webAddressesIn(value: string): [number, number][] {
  const found: [number, number][] = [];
  const pattern = new RegExp(URL_PATTERN.source, URL_PATTERN.flags);
  for (let match = pattern.exec(value); match !== null; match = pattern.exec(value)) {
    const url = findUrl(match[1], match[2], match[3], match);
    if (url === false) {
      pattern.lastIndex = match.index + 1;
    } else {
      found.push([match.index, match.index + url.length]);
    }
  }
  return found;
}

const URL_END = /[ \t\r\n]/;

function webAddressReachesInto(joined: string, from: number, to: number): boolean {
  let word = from;
  while (word > 0 && !URL_END.test(joined.charAt(word - 1))) word -= 1;
  return webAddressesIn(joined.slice(word)).some(
    ([start, end]) => start < to - word && end > from - word
  );
}

function readsOnInto(children: MdastNode[], at: number, label: TextNode, source: string): boolean {
  const email = children[at].url === `mailto:${label.value}`;
  let joined = label.value;
  for (let next = at + 1; next < children.length; next += 1) {
    if (email && joined.length >= label.value.length + 2) break;
    const node = children[next];
    const value = isText(node) ? node.value : bareLinkText(node, source)?.value;
    if (value === undefined) break;
    joined += value;
    if (!email && URL_END.test(value)) break;
  }
  if (email) {
    return /^(?:[-\w]|\.[-\w])/.test(joined.slice(label.value.length));
  }
  const [first] = webAddressesIn(joined);
  return first === undefined || first[0] !== 0 || first[1] !== label.value.length;
}

function writtenExplicitOnly(
  children: MdastNode[],
  at: number,
  label: TextNode,
  source: string
): boolean {
  if (/^_www\./i.test(label.value)) return true;
  for (let before = at - 1; before >= 0; before -= 1) {
    const node = children[before];
    if (!isText(node)) {
      return (
        node.type === "link" &&
        bareLinkText(node, source) === undefined &&
        /^mailto:/i.test(node.url ?? "")
      );
    }
    for (let index = 0; index < node.value.length; index += 1) {
      if (!isAtext(node.value.charCodeAt(index))) return false;
    }
  }
  return false;
}

function wholeEmailLinks(parent: MdastNode, source: string): void {
  const children = parent.children;
  if (children === undefined) return;
  let index = 0;
  while (index < children.length) {
    const child = children[index];
    const address = bareAddress(child, source);
    if (address === undefined) {
      wholeEmailLinks(child, source);
      index += 1;
      continue;
    }
    let first = index;
    let start = 0;
    let length = 0;
    let linked = true;
    let crossed = false;
    let split = false;
    for (let at = index - 1; at >= 0; at -= 1) {
      const node = children[at];
      const label = isText(node) ? undefined : bareLinkText(node, source);
      const through =
        label !== undefined &&
        !readsOnInto(children, at, label, source) &&
        !writtenExplicitOnly(children, at, label, source);
      const value = isText(node) ? node.value : through ? label.value : undefined;
      if (value === undefined) {
        split = endsInRunCharacter(node);
        break;
      }
      let end = value.length;
      while (end > 0 && isAtext(value.charCodeAt(end - 1))) {
        end -= 1;
        linked &&= isLocalPart(value.charCodeAt(end));
      }
      length += value.length - end;
      crossed ||= through && end < value.length;
      if (!through) {
        first = at;
        start = end;
      }
      if (end > 0) break;
    }
    if (length === 0 || split || (linked && crossed)) {
      index += 1;
      continue;
    }
    if (!linked) {
      let head = index;
      let before = "";
      for (let node = children[head - 1]; isText(node); node = children[head - 1]) {
        before = node.value + before;
        head -= 1;
      }
      let tail = index + 1;
      let joined = before + address.value;
      for (let node = children[tail]; isText(node); node = children[tail]) {
        joined += node.value;
        tail += 1;
      }
      if (webAddressReachesInto(joined, before.length, before.length + address.value.length)) {
        index += 1;
        continue;
      }
      const text = head < index ? (children[head] as TextNode) : address;
      text.value = joined;
      delete text.position;
      children.splice(head, tail - head, text);
      index = head + 1;
      continue;
    }
    const runHead = children[first] as TextNode;
    let run = runHead.value.slice(start);
    for (let at = first + 1; at < index; at += 1) run += (children[at] as TextNode).value;
    address.value = run + address.value;
    child.url = `mailto:${address.value}`;
    delete child.position;
    delete address.position;
    if (start === 0) {
      children.splice(first, index - first);
      index = first + 1;
      continue;
    }
    runHead.value = runHead.value.slice(0, start);
    delete runHead.position;
    children.splice(first + 1, index - first - 1);
    index = first + 2;
  }
}

export function remarkWholeEmailLinks() {
  return (tree: MdastNode, file: { toString(): string }) => {
    wholeEmailLinks(tree, markdownSource(file));
  };
}

export const OBJECT_REPLACEMENT = "\ufffc";

export interface TextRun {
  readonly text: string;
  readonly node?: "hardBreak" | "leaf";
  readonly marks: readonly string[];
  readonly link: string | null;
}

export function textRunsOf(textblock: ProseMirrorNode): TextRun[] {
  const code = textblock.type.spec.code === true;
  const runs: TextRun[] = [];
  textblock.forEach((child) => {
    let link: string | null = null;
    const marks: string[] = code ? ["inlineCode"] : [];
    for (const mark of child.marks) {
      if (mark.type.name === "link") link = String(mark.attrs.href);
      else marks.push(mark.type.name);
    }
    if (child.isText) runs.push({ text: child.text ?? "", marks, link });
    else {
      const node = child.type.name === "hardbreak" ? "hardBreak" : "leaf";
      runs.push({ text: OBJECT_REPLACEMENT, node, marks, link });
    }
  });
  return runs;
}

export interface EmailLink {
  readonly from: number;
  readonly to: number;
  readonly href: string;
  readonly whole: boolean;
}

const WRITTEN_MARKS: readonly (readonly [name: string, delimiter: string])[] = [
  ["strong", "**"],
  ["emphasis", "*"],
  ["strike_through", "~~"],
];

type Opened = { readonly link: string } | { readonly delimiter: string };

function sameOpened(a: Opened, b: Opened): boolean {
  return "link" in a
    ? "link" in b && a.link === b.link
    : "delimiter" in b && a.delimiter === b.delimiter;
}

type Delimiters = "as ruled" | "tildes" | "all";

interface AddressEscapes {
  readonly ats: boolean;
  readonly dots: boolean;
  readonly colons: boolean;
}

type MarkOrder = "as written" | "kept open" | "by reach" | "reopened";

interface Spelling {
  readonly delimiters: Delimiters;
  readonly address: AddressEscapes;
  readonly order: MarkOrder;
  readonly flanking: boolean;
  readonly pairBackslash: boolean;
  readonly tildeBackslash: boolean;
  readonly bareEmails: boolean;
  readonly angleURLs: boolean;
  readonly bareURLColons: boolean;
}

const FIRST_WRITING: Spelling = {
  delimiters: "as ruled",
  address: { ats: false, dots: false, colons: false },
  order: "as written",
  flanking: false,
  pairBackslash: false,
  tildeBackslash: false,
  bareEmails: false,
  angleURLs: false,
  bareURLColons: false,
};

function isCode(run: TextRun): boolean {
  return run.node === undefined && run.marks.includes("inlineCode");
}

interface TextContext {
  readonly lineStart: boolean;
  readonly marked: boolean;
  readonly opener: string | null;
  readonly closer: string | null;
  readonly followed: boolean;
  readonly lineEnd: boolean;
  readonly label: boolean;
  readonly beforeLabel: boolean;
  readonly flankFirst: boolean;
  readonly flankLast: boolean;
  readonly spelling: Spelling;
  readonly escapedOpeners: ReadonlySet<number>;
}

interface WrittenText {
  readonly markdown: string;
  readonly openers: readonly [textOffset: number, markdownOffset: number][];
}

function isFlankingNeutral(char: string | undefined): boolean {
  return char === undefined || /^[\p{P}\p{S}\s]$/u.test(char);
}

function delimiterRun(text: string, index: number, char: string): [start: number, end: number] {
  let start = index;
  while (start > 0 && text[start - 1] === char) start -= 1;
  let end = index + 1;
  while (end < text.length && text[end] === char) end += 1;
  return [start, end];
}

function delimiterBeside(text: string, start: number, end: number, char: string): boolean {
  const before = asciiAlphanumeric(text.charCodeAt(start - 1));
  const after = asciiAlphanumeric(text.charCodeAt(end));
  return (char !== "_" || !before || !after) && (before || after);
}

function opensBlock(text: string): boolean {
  return (
    /^#{1,6}(?:[ \t]|$)/.test(text) ||
    text.startsWith(">") ||
    /^[-+*](?:[ \t]|$)/.test(text) ||
    /^\d{1,9}[.)](?:[ \t]|$)/.test(text) ||
    /^(?:([-_*])(?:[ \t]*\1){2,}|=+)[ \t]*$/.test(text)
  );
}

function escapedText(text: string, context: TextContext): WrittenText {
  const { delimiters, address, pairBackslash, tildeBackslash } = context.spelling;
  const opens = context.lineStart && opensBlock(text);
  const escapes: (string | null)[] = [];
  for (let index = 0; index < text.length; index += 1) {
    const char = text[index];
    const next = text[index + 1];
    const first = index === 0;
    const last = index === text.length - 1;
    let backslash = false;
    switch (char) {
      case " ":
      case "\t": {
        const edge =
          (first && ((context.lineStart && !context.marked) || context.opener !== null)) ||
          (last && (context.lineEnd || context.closer !== null));
        escapes.push(edge ? `&#${char.charCodeAt(0)};` : null);
        continue;
      }
      case "\\":
        escapes.push(null);
        continue;
      case "`":
        backslash = true;
        break;
      case "*":
      case "_": {
        const [start, end] = delimiterRun(text, index, char);
        backslash =
          delimiters === "all" ||
          delimiterBeside(text, start, end, char) ||
          (char === "*" &&
            ((start === 0 && context.opener === "*") ||
              (end === text.length && context.closer === "*")));
        break;
      }
      case "~":
        if (delimiters !== "as ruled" && !tildeBackslash) {
          escapes.push("&#126;");
          continue;
        }
        backslash = delimiters !== "as ruled";
        break;
      case "[":
        backslash = context.label || /^\[[^\]]*\][(:]/.test(text.slice(index));
        break;
      case "]":
        backslash = context.label;
        break;
      case "(":
        backslash = text[index - 1] === "]";
        break;
      case "<":
        backslash =
          context.escapedOpeners.has(index) ||
          (next !== undefined && /[A-Za-z0-9/!?]/.test(next) && text.includes(">", index + 1));
        break;
      case "!":
        backslash = last && context.beforeLabel;
        break;
      case "&":
        escapes.push(/^&[A-Za-z0-9#]+;/.test(text.slice(index)) ? "&amp;" : null);
        continue;
      case "\n":
        escapes.push("&#10;");
        continue;
    }
    backslash ||=
      first && opens && asciiPunctuation(char.charCodeAt(0)) && char !== "." && char !== ")";
    backslash ||= opens && (char === "." || char === ")") && /^\d+$/.test(text.slice(0, index));
    escapes.push(backslash ? `\\${char}` : null);
  }
  for (let index = text.indexOf("\\"); index >= 0; index = text.indexOf("\\", index + 1)) {
    const next = text[index + 1];
    if (
      asciiPunctuation(text.charCodeAt(index + 1)) ||
      next === "\n" ||
      (next === undefined && context.followed) ||
      ((next === " " || next === "\t") && escapes[index + 1] !== null)
    ) {
      escapes[index] = "\\\\";
    }
  }
  if (!context.label) {
    for (const syntax of text.matchAll(/@|(?<=www)\.|(?<=https?):/gi)) {
      const escaped =
        syntax[0] === "@" ? address.ats : syntax[0] === "." ? address.dots : address.colons;
      if (escaped) escapes[syntax.index] = `\\${syntax[0]}`;
    }
  }
  const lastAt = text.length - (text.length > 1 && isLowSurrogate(text, text.length - 1) ? 2 : 1);
  for (const [flanked, at] of [
    [context.flankFirst, 0],
    [context.flankLast, lastAt],
  ] as const) {
    if (!flanked || text === "") continue;
    let written = 0;
    for (let before = at - 1; before >= 0 && text[before] === "\\"; before -= 1) {
      written += escapes[before] === null ? 1 : 2;
    }
    const reference = `&#${text.codePointAt(at)};`;
    escapes[at] = pairBackslash && written % 2 === 1 ? `\\${reference}` : reference;
    if (at + 1 < text.length && isLowSurrogate(text, at + 1)) escapes[at + 1] = "";
  }
  let markdown = "";
  const openers: [number, number][] = [];
  escapes.forEach((spelled, index) => {
    if (spelled === null && text[index] === "<") openers.push([index, markdown.length]);
    markdown += spelled ?? text[index];
  });
  return { markdown, openers };
}

function codeSpan(text: string): string {
  const longest = Math.max(0, ...Array.from(text.matchAll(/`+/g), (match) => match[0].length));
  const fence = "`".repeat(longest + 1);
  const pad =
    text.startsWith("`") || text.endsWith("`") || (/^ .* $/s.test(text) && text.trim() !== "")
      ? " "
      : "";
  return `${fence}${pad}${text}${pad}${fence}`;
}

const LEAF_TAG = "<x-leaf/>";
const LEAF_IMAGE = "![]()";

function linkDestination(href: string): string {
  const angle = /[ ()]/.test(href);
  let written = angle ? "<" : "";
  for (let index = 0; index < href.length; index += 1) {
    const char = href[index];
    if (
      (char === "\\" &&
        (index + 1 === href.length || asciiPunctuation(href.charCodeAt(index + 1)))) ||
      (char === "<" && (angle || index === 0)) ||
      (char === ">" && angle)
    ) {
      written += "\\";
    } else if (char === "&" && /^&[A-Za-z0-9#]+;/.test(href.slice(index))) {
      written += "&amp;";
      continue;
    } else if (char.charCodeAt(0) < 0x20 || char === "\x7f") {
      written += `&#${char.charCodeAt(0)};`;
      continue;
    }
    written += char;
  }
  return angle ? `${written}>` : written;
}

function wwwMayFollow(written: string): boolean {
  const last = Array.from(written.slice(-2)).at(-1);
  if (last === undefined) return true;
  const code = last.codePointAt(0) ?? 0;
  return (
    /^[\t\n\v\f\r \u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000\ufeff]$/.test(last) ||
    (code <= 0xffff && /^[\p{P}\p{S}]$/u.test(last))
  );
}

function delimiterOf(opened: Opened | undefined): string | null {
  return opened === undefined || "link" in opened ? null : opened.delimiter[0];
}

function sharedOpened(a: readonly Opened[], b: readonly Opened[]): number {
  let shared = 0;
  while (shared < a.length && shared < b.length && sameOpened(a[shared], b[shared])) shared += 1;
  return shared;
}

function orderedMarks(
  spelling: Spelling,
  active: readonly Opened[],
  nodes: readonly WrittenNode[],
  index: number,
  wwwBare = !spelling.angleURLs
): Opened[] {
  const marks = openedOf(nodes[index], spelling, wwwBare);
  const holds = (list: readonly Opened[], mark: Opened) =>
    list.some((each) => sameOpened(each, mark));
  let kept = 0;
  while (kept < active.length && holds(marks, active[kept])) kept += 1;
  const rest = marks.filter((mark) => !holds(active.slice(0, kept), mark));
  switch (spelling.order) {
    case "as written":
      return [...marks];
    case "kept open": {
      const following = nodes[index + 1] === undefined ? [] : openedOf(nodes[index + 1], spelling);
      return [
        ...active.slice(0, kept),
        ...rest.filter((mark) => holds(following, mark)),
        ...rest.filter((mark) => !holds(following, mark)),
      ];
    }
    case "by reach": {
      const reach = rest.map(() => 1);
      for (
        let texts = 1, reaching = rest.length;
        reaching > 0 && index + texts < nodes.length;
        texts += 1
      ) {
        const later = openedOf(nodes[index + texts], spelling);
        reaching = 0;
        rest.forEach((mark, at) => {
          if (reach[at] === texts && holds(later, mark)) {
            reach[at] += 1;
            reaching += 1;
          }
        });
      }
      const byReach = rest.map((mark, at) => ({ mark, texts: reach[at] }));
      byReach.sort((a, b) => b.texts - a.texts);
      return [...active.slice(0, kept), ...byReach.map(({ mark }) => mark)];
    }
    case "reopened":
      return [
        ...marks.filter((mark) => !holds(active, mark)),
        ...marks.filter((mark) => holds(active, mark)),
      ];
  }
}

interface Writing {
  readonly markdown: string;
  readonly fused: boolean;
}

function writtenRuns(runs: readonly TextRun[], spelling: Spelling): Writing {
  const first = writeRuns(runs, spelling, new Map());
  if (first.openers.length === 0 || (first.fused && spelling.order !== "as written")) return first;
  const opened = new Set<number>();
  const walk = (node: MdastNode): void => {
    const at = node.position?.start?.offset;
    if (at !== undefined && (node.type === "html" || node.type === "link")) opened.add(at);
    for (const child of node.children ?? []) walk(child);
  };
  walk(ruleReader.parse(first.markdown) as MdastNode);
  const escaped = new Map<number, Set<number>>();
  for (const [node, offset, at] of first.openers) {
    if (opened.has(at)) escaped.set(node, (escaped.get(node) ?? new Set()).add(offset));
  }
  return escaped.size === 0 ? first : writeRuns(runs, spelling, escaped);
}

function writeRuns(
  runs: readonly TextRun[],
  spelling: Spelling,
  escapedOpeners: ReadonlyMap<number, ReadonlySet<number>>
): Writing & { readonly openers: readonly [number, number, number][] } {
  const nodes = writtenNodes(runs);
  let out = "";
  let fused = false;
  let active: Opened[] = [];
  let lineStart = true;
  const openers: [number, number, number][] = [];
  const close = (keep: number) => {
    for (let at = active.length - 1; at >= keep; at -= 1) {
      const opened = active[at];
      out += "link" in opened ? `](${linkDestination(opened.link)})` : opened.delimiter;
    }
    active = active.slice(0, keep);
  };
  nodes.forEach((node, index) => {
    if (node.leaf) {
      close(0);
      if (node.hardBreak) {
        out += out.endsWith("\\") ? "  \n" : "\\\n";
        lineStart = true;
      } else {
        out += lineStart ? LEAF_IMAGE : LEAF_TAG;
        lineStart = false;
      }
      return;
    }
    const web = webLinkOf(node);
    let bareHere = !spelling.angleURLs;
    let next = orderedMarks(spelling, active, nodes, index);
    if (
      web === "www" &&
      bareHere &&
      next.length === active.length &&
      sharedOpened(active, next) === active.length &&
      !wwwMayFollow(out)
    ) {
      bareHere = false;
      next = orderedMarks(spelling, active, nodes, index, false);
    }
    const after = nodes[index + 1];
    const following = after === undefined ? [] : orderedMarks(spelling, next, nodes, index + 1);
    const common = sharedOpened(active, next);
    if (
      common < active.length &&
      common < next.length &&
      delimiterOf(active[common]) !== null &&
      delimiterOf(active[common]) === delimiterOf(next[common])
    ) {
      fused = true;
    }
    const closing = active.length > common;
    close(common);
    for (const opened of next.slice(common)) out += "link" in opened ? "[" : opened.delimiter;
    active = next;
    if (node.code) {
      out += codeSpan(node.text);
    } else if (web === "angle" || (spelling.angleURLs && web === "url")) {
      out += `<${node.text}>`;
    } else if (
      (web === "url" && literalAt(node.text).url !== 0 && !spelling.bareURLColons) ||
      (web === "www" && bareHere)
    ) {
      out += node.text;
    } else if (node.text !== "") {
      const shared = sharedOpened(next, following);
      const firstCharacter = String.fromCodePoint(node.text.codePointAt(0) ?? 0);
      const lastCharacter = Array.from(node.text.slice(-2)).at(-1);
      const closed = /(?:^|(.))[*~]+$/su.exec(out);
      const closesAfterPunctuation =
        closed !== null && (closed[1] === undefined || isFlankingNeutral(closed[1]));
      const opensBeforePunctuation =
        after !== undefined &&
        !after.leaf &&
        shared === next.length &&
        following.length > next.length &&
        delimiterOf(following[next.length]) !== null &&
        (following.slice(next.length + 1).some((mark) => delimiterOf(mark) === null) ||
          after.code ||
          isFlankingNeutral(String.fromCodePoint(after.text.codePointAt(0) ?? 0xfffd)));
      const written = escapedText(node.text, {
        lineStart: lineStart && next.length === common,
        marked: next.length > 0,
        opener: next.length > common ? delimiterOf(next.at(-1)) : null,
        closer: next.length > shared ? delimiterOf(next.at(-1)) : null,
        followed: after !== undefined || next.length > 0,
        lineEnd: after === undefined && next.length === 0,
        label: next.some((opened) => "link" in opened),
        beforeLabel:
          after !== undefined &&
          shared === next.length &&
          following.length > next.length &&
          "link" in following[next.length],
        flankFirst:
          spelling.flanking &&
          closing &&
          next.length === common &&
          closesAfterPunctuation &&
          !isFlankingNeutral(firstCharacter),
        flankLast: spelling.flanking && opensBeforePunctuation && !isFlankingNeutral(lastCharacter),
        spelling:
          web === "url" && literalAt(node.text).url !== 0
            ? { ...spelling, address: { ...spelling.address, colons: true } }
            : spelling,
        escapedOpeners: escapedOpeners.get(index) ?? new Set(),
      });
      for (const [offset, at] of written.openers) openers.push([index, offset, out.length + at]);
      out += written.markdown;
    }
    lineStart = false;
  });
  close(0);
  return { markdown: out, fused, openers };
}

const ruleReader = unified()
  .use(remarkParse)
  .use(remarkGfm)
  .use(remarkKeepAddressesWhole)
  .use(remarkWholeEmailLinks)
  .freeze();

interface ReadBack {
  readonly text: string;
  readonly links: [from: number, to: number, href: string][];
}

function readBack(markdown: string): ReadBack | null {
  const root = ruleReader.runSync(ruleReader.parse(markdown), markdown) as MdastNode;
  const paragraph = root.children?.[0];
  if (root.children?.length !== 1 || paragraph?.type !== "paragraph") return null;
  let text = "";
  const links: [number, number, string][] = [];
  const walk = (node: MdastNode): void => {
    switch (node.type) {
      case "text":
      case "inlineCode":
        text += node.value ?? "";
        return;
      case "link": {
        const from = text.length;
        for (const child of node.children ?? []) walk(child);
        links.push([from, text.length, node.url ?? ""]);
        return;
      }
      case "emphasis":
      case "strong":
      case "delete":
        for (const child of node.children ?? []) walk(child);
        return;
      default:
        text += OBJECT_REPLACEMENT;
    }
  };
  for (const child of paragraph.children ?? []) walk(child);
  return { text, links };
}

function readsBackAs(read: ReadBack | null, runs: readonly TextRun[], text: string): boolean {
  if (read === null || read.text !== text) return false;
  const held: (string | null)[] = [];
  for (const run of runs) {
    for (let at = 0; at < run.text.length; at += 1)
      held.push(run.node === undefined ? run.link : null);
  }
  const readLinks: (string | null)[] = new Array(text.length).fill(null);
  for (const [from, to, href] of read.links) readLinks.fill(href, from, to);
  for (let at = 0; at < text.length; at += 1) {
    if (text[at] !== OBJECT_REPLACEMENT && readLinks[at] !== held[at]) return false;
  }
  return true;
}

function isLowSurrogate(text: string, at: number): boolean {
  const code = text.charCodeAt(at);
  return code >= 0xdc00 && code <= 0xdfff;
}

function placedEmailLinks(read: ReadBack, runs: readonly TextRun[], text: string): EmailLink[] {
  const linked: boolean[] = [];
  for (const run of runs) {
    for (let at = 0; at < run.text.length; at += 1) linked.push(run.link !== null);
  }
  const readLinks: [number, number, string][] = [];
  for (const [from, to, href] of read.links) {
    const last = readLinks.at(-1);
    if (last !== undefined && last[1] === from && last[2] === href) last[1] = to;
    else readLinks.push([from, to, href]);
  }
  const links: EmailLink[] = [];
  const treeStretches = text.split(OBJECT_REPLACEMENT);
  const readStretches = read.text.split(OBJECT_REPLACEMENT);
  const stretches = Math.min(treeStretches.length, readStretches.length);
  for (let stretch = 0, treeBase = 0, readBase = 0; stretch < stretches; stretch += 1) {
    const tree = treeStretches[stretch];
    const back = readStretches[stretch];
    let prefix = 0;
    while (prefix < tree.length && prefix < back.length && tree[prefix] === back[prefix]) {
      prefix += 1;
    }
    while (prefix > 0 && (isLowSurrogate(tree, prefix) || isLowSurrogate(back, prefix)))
      prefix -= 1;
    let suffix = 0;
    while (
      suffix < tree.length - prefix &&
      suffix < back.length - prefix &&
      tree[tree.length - 1 - suffix] === back[back.length - 1 - suffix]
    ) {
      suffix += 1;
    }
    while (suffix > 0 && isLowSurrogate(tree, tree.length - suffix)) suffix -= 1;
    const onTree = (offset: number, inPrefix: boolean) =>
      inPrefix ? offset : offset >= back.length - suffix ? offset - back.length + tree.length : -1;
    for (const [readFrom, readTo, href] of readLinks) {
      const start = Math.max(readFrom - readBase, 0);
      const end = Math.min(readTo - readBase, back.length);
      if (!href.startsWith("mailto:") || end <= start) continue;
      const from = onTree(start, start < prefix);
      const to = onTree(end, end <= prefix);
      if (from < 0 || to <= from || linked.slice(treeBase + from, treeBase + to).includes(true)) {
        continue;
      }
      const at = treeBase + from;
      links.push({
        from: at,
        to: treeBase + to,
        href,
        whole: at === 0 || !isAtext(text.charCodeAt(at - 1)),
      });
    }
    treeBase += tree.length + 1;
    readBase += back.length + 1;
  }
  return links;
}

function freeDelimiterRuns(text: string, delimiter: string): number {
  const space = (char: string) => char === " " || char === "\t" || char === "\n";
  let runs = 0;
  for (let start = text.indexOf(delimiter); start >= 0; start = text.indexOf(delimiter, start)) {
    let end = start + 1;
    while (end < text.length && text[end] === delimiter) end += 1;
    const before = start > 0 ? text[start - 1] : "!";
    const after = end < text.length ? text[end] : "!";
    if (
      !asciiAlphanumeric(before.charCodeAt(0)) &&
      !asciiAlphanumeric(after.charCodeAt(0)) &&
      !(space(before) && space(after))
    ) {
      runs += 1;
    }
    start = end;
  }
  return runs;
}

function escapesFrom(held: Delimiters): Delimiters[] {
  if (held === "as ruled") return ["as ruled"];
  return held === "tildes" ? ["as ruled", "tildes", "all"] : ["as ruled", "all"];
}

function delimitersInText(nodes: readonly WrittenNode[]): {
  held: Delimiters;
  lastHeld: Delimiters;
} {
  let stars = 0;
  let codeStars = 0;
  let underscores = 0;
  for (const node of nodes) {
    if (node.leaf) continue;
    const marked = node.delimiters.includes("strong") || node.delimiters.includes("emphasis");
    if (node.code) {
      if (marked) codeStars += 1;
      continue;
    }
    if (node.text.includes("~")) return { held: "tildes", lastHeld: "tildes" };
    stars += freeDelimiterRuns(node.text, "*");
    underscores += freeDelimiterRuns(node.text, "_");
    if (marked) stars += 1;
  }
  const pairing = (count: number): Delimiters =>
    count >= 2 || underscores >= 2 ? "all" : "as ruled";
  return { held: pairing(stars), lastHeld: pairing(stars + codeStars) };
}

interface WrittenNode {
  readonly text: string;
  readonly leaf: boolean;
  readonly hardBreak: boolean;
  readonly code: boolean;
  readonly delimiters: readonly string[];
  readonly link: string | null;
}

function isBareEmailLink(node: WrittenNode): boolean {
  return (
    !node.leaf && !node.code && node.link === `mailto:${node.text}` && isBareAddress(node.text)
  );
}

const literals = new Map<string, { readonly url: number; readonly email: number }>();

function literalAt(value: string): { readonly url: number; readonly email: number } {
  let found = literals.get(value);
  if (found === undefined) {
    const first = (ruleReader.parse(value) as MdastNode).children?.[0]?.children?.[0];
    const end =
      first?.type === "link" && first.position?.start?.offset === 0
        ? (first.position.end?.offset ?? 0)
        : 0;
    const email = first?.url?.startsWith("mailto:") === true;
    found = { url: email ? 0 : end, email: email ? end : 0 };
    if (literals.size >= ANSWERS_KEPT) literals.delete(literals.keys().next().value as string);
    literals.set(value, found);
  }
  return found;
}

function isBareAutolink(value: string): boolean {
  if (value === "" || /[ \t\n<>`]/.test(value) || /^www\./i.test(value)) return false;
  const length = literalAt(value).url;
  if (length !== 0) return length === value.length;
  const urls = webAddressesIn(value);
  return urls.length === 1 && urls[0][0] === 0 && urls[0][1] === value.length;
}

function webLinkOf(node: WrittenNode): "angle" | "url" | "www" | null {
  const { text, link } = node;
  if (node.leaf || node.code || link === null) return null;
  if (
    link === text &&
    text.includes("`") &&
    text.length > "https://".length &&
    /^https?:\/\//i.test(text) &&
    !/[ \t\n\r<>]/.test(text)
  ) {
    return "angle";
  }
  if (link === text && isBareAutolink(text)) return "url";
  if (
    link === `http://${text}` &&
    /^www\../i.test(text) &&
    !/[ \t\n<>`]/.test(text) &&
    literalAt(text).email === 0 &&
    literalAt(text).url === text.length
  ) {
    return "www";
  }
  return null;
}

function openedOf(node: WrittenNode, spelling: Spelling, wwwBare = !spelling.angleURLs): Opened[] {
  if (node.leaf) return [];
  const web = webLinkOf(node);
  const linked =
    node.link !== null &&
    !(spelling.bareEmails && isBareEmailLink(node)) &&
    web !== "angle" &&
    web !== "url" &&
    !(web === "www" && wwwBare);
  const opened: Opened[] = linked && node.link !== null ? [{ link: node.link }] : [];
  for (const [name, delimiter] of WRITTEN_MARKS) {
    if (node.delimiters.includes(name)) opened.push({ delimiter });
  }
  return opened;
}

function writtenNodes(runs: readonly TextRun[]): WrittenNode[] {
  const nodes: WrittenNode[] = [];
  for (const run of runs) {
    const node: WrittenNode = {
      text: run.text,
      leaf: run.node !== undefined,
      hardBreak: run.node === "hardBreak",
      code: isCode(run),
      delimiters: WRITTEN_MARKS.filter(([name]) => run.marks.includes(name)).map(([name]) => name),
      link: run.link,
    };
    const last = nodes.at(-1);
    if (
      last !== undefined &&
      !last.leaf &&
      !node.leaf &&
      last.code === node.code &&
      last.link === node.link &&
      last.delimiters.join() === node.delimiters.join()
    ) {
      nodes[nodes.length - 1] = { ...last, text: last.text + node.text };
    } else {
      nodes.push(node);
    }
  }
  return nodes;
}

function needsFlanking(nodes: readonly WrittenNode[]): boolean {
  const first = (node: WrittenNode) => String.fromCodePoint(node.text.codePointAt(0) ?? 0xfffd);
  const last = (node: WrittenNode) => Array.from(node.text.slice(-2)).at(-1);
  const text = (node: WrittenNode | undefined): node is WrittenNode =>
    node !== undefined && !node.leaf;
  const besidePunctuation = nodes.some(
    (node, index) =>
      text(node) &&
      node.delimiters.length > 0 &&
      ((text(nodes[index - 1]) && isFlankingNeutral(first(node))) ||
        (text(nodes[index + 1]) && isFlankingNeutral(last(node))))
  );
  const beside = (by: WrittenNode | undefined, node: WrittenNode) =>
    text(by) &&
    by.delimiters.length > 0 &&
    node.delimiters.every((name) => by.delimiters.includes(name)) &&
    (!node.code || by.code);
  const letterBeside = nodes.some((node, index) => {
    if (!text(node)) return false;
    const after = nodes[index + 1];
    return (
      (beside(nodes[index - 1], node) && !isFlankingNeutral(first(node))) ||
      (beside(after, node) &&
        !isFlankingNeutral(last(node)) &&
        (isFlankingNeutral(first(after)) || after.link !== null || after.code))
    );
  });
  return besidePunctuation && letterBeside;
}

function isBareAddress(value: string): boolean {
  const match = /^[-.\w+]+@([-\w]+(?:\.[-\w]+)+)$/.exec(value);
  return match !== null && !/[-\d_]$/.test(match[1]);
}

function* otherSpellings(runs: readonly TextRun[], fused: boolean): Generator<Spelling> {
  const nodes = writtenNodes(runs);
  const { held, lastHeld } = delimitersInText(nodes);
  const flanking = needsFlanking(nodes);
  const nests = nodes.some(
    (node) =>
      !node.leaf && node.delimiters.length + (node.link === null ? 0 : 1) + (node.code ? 1 : 0) > 1
  );
  const plain = nodes
    .filter((node) => !node.leaf && !node.code && node.link === null)
    .map((node) => node.text)
    .join("\n");
  const choices = (escapable: boolean) => (escapable ? [false, true] : [false]);
  const bareURL = nodes.some((node) => {
    const web = webLinkOf(node);
    return web === "url" || web === "www";
  });
  for (const bareEmails of choices(nodes.some(isBareEmailLink))) {
    for (const flanked of choices(flanking)) {
      for (const pairBackslash of flanked ? [false, true] : [false]) {
        for (const order of fused && nests
          ? (["as written", "kept open"] as const)
          : (["as written"] as const)) {
          for (const angleURLs of choices(bareURL)) {
            for (const delimiters of escapesFrom(held)) {
              for (const ats of choices(plain.includes("@") || bareEmails)) {
                for (const dots of choices(/www\./i.test(plain))) {
                  for (const colons of choices(/https?:/i.test(plain))) {
                    yield {
                      ...FIRST_WRITING,
                      delimiters,
                      address: { ats, dots, colons },
                      order,
                      flanking: flanked,
                      pairBackslash,
                      bareEmails,
                      angleURLs,
                    };
                  }
                }
              }
            }
          }
        }
      }
    }
  }
  const lastResorts = escapesFrom(lastHeld);
  for (const delimiters of held === "as ruled" ? lastResorts.slice(1) : []) {
    yield { ...FIRST_WRITING, delimiters };
  }
  for (const delimiters of lastResorts.filter((level) => level !== "as ruled")) {
    yield { ...FIRST_WRITING, delimiters, tildeBackslash: true };
  }
  for (const order of ["by reach", "reopened"] as const) {
    for (const delimiters of lastResorts) yield { ...FIRST_WRITING, delimiters, order };
  }
  for (const delimiters of bareURL ? lastResorts : []) {
    yield { ...FIRST_WRITING, delimiters, bareURLColons: true };
  }
}

function readsBackInAnotherSpelling(
  runs: readonly TextRun[],
  text: string,
  first: Writing
): boolean {
  const written = new Set([first.markdown]);
  for (const spelling of otherSpellings(runs, first.fused)) {
    const writing = writtenRuns(runs, spelling);
    if (written.has(writing.markdown) || (writing.fused && spelling.order !== "as written")) {
      continue;
    }
    written.add(writing.markdown);
    if (readsBackAs(readBack(writing.markdown), runs, text)) return true;
  }
  return false;
}

export function emailLinksInText(runs: readonly TextRun[]): EmailLink[] {
  if (!runs.some((run) => run.node === undefined && !isCode(run) && run.text.includes("@")))
    return [];
  const key = JSON.stringify(
    writtenNodes(runs).map((node) => [
      node.text,
      node.leaf,
      node.hardBreak,
      node.code,
      node.delimiters,
      node.link,
    ])
  );
  let links = answered.get(key);
  if (links === undefined) {
    links = readEmailLinks(runs);
    if (answered.size >= ANSWERS_KEPT) answered.delete(answered.keys().next().value as string);
  } else {
    answered.delete(key);
  }
  answered.set(key, links);
  return [...links];
}

const ANSWERS_KEPT = 256;

const answered = new Map<string, readonly EmailLink[]>();

function readEmailLinks(runs: readonly TextRun[]): readonly EmailLink[] {
  const text = runs.map((run) => run.text).join("");
  const first = writtenRuns(runs, FIRST_WRITING);
  const read = readBack(first.markdown);
  if (read === null) return [];
  const links = placedEmailLinks(read, runs, text);
  return links.length === 0 || readsBackInAnotherSpelling(runs, text, first) ? [] : links;
}
