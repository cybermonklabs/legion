/**
 * Links an email address whole, or not at all, on markdown import.
 *
 * remark-gfm makes a link of a bare email address in two places, and either can start it inside
 * the address the writer wrote, so that the link names another address. Its tokenizer
 * (micromark-extension-gfm-autolink-literal) starts an address after any character that is
 * neither a local-part character nor `/`, and a character reference's `;` is one of those:
 * `x agent&#45;hosts@example.com` links `hosts@example.com`. Its transform
 * (mdast-util-gfm-autolink-literal's `findEmail`), which reads the decoded text the tokenizer
 * left, refuses an address right after a `/`, then searches again one character later and takes
 * the first start after a `-`, `.`, `+` or `_`, each of which it counts as punctuation:
 * `projects/p/serviceAccounts/agent-hosts@example.com` links `hosts@example.com`.
 *
 * The rule here is Dispatch's own, and Go's reader of the same document applies it too
 * (`wholeEmailLinks` in `packages/envoy/internal/dispatch/pmdoc/autolink_transform.go`), so the
 * two still agree. It reads an email link that a reader made from a bare address, and the run of
 * characters that RFC 5322 allows in a local part, its `atext` (``A-Za-z0-9!#$%&'*+-/=?^_`{|}~``)
 * and `.`, in the decoded text just before the link: the run ends at the link's own local part, so
 * with it, it ends at the `@`. A character reference counts as its character, and so does an
 * escape. The walk back stops at the first character outside that set (whitespace, a line break,
 * a letter outside ASCII such as `é`, any other character). A link a reader made from bare text
 * (`bareLinkText`: a web address, a `www.` one or an email) is no markup, so the walk goes on
 * through its text as through text, except where that link, written bare, would read on into the
 * character after it (`readsOnInto`): an email link where that character continues its domain, a
 * web link where the URL search would run on past it. There it ends the run as the writer's markup
 * does, and so does any other node: the run continues into the node only when the node's text
 * ends in a character of the set (`endsInRunCharacter`), and then markup or that link splits the
 * address, as in `*agent*-hosts@example.com`, `www\.a'b@c.test` or
 * `x@y.co&#45;%hosts@example.com`; the run is not one run, and the link stays as remark-gfm made
 * it. Before any other node, as `` `SA:` `` or `<br>`, and at the start of the block, the run
 * starts there. Then, when every character of the run before the link's own text is one GFM links
 * in a local part (`[-.+_A-Za-z0-9]`), the link takes the run: `x agent&#45;hosts@example.com`
 * links `agent-hosts@example.com`; but a run of GFM's characters that reaches into a link a reader
 * made leaves both links as they are, since one link never takes another's text
 * (`a@b.co+c@d.co`). When one is not, the link goes, and its text joins the text around it, so
 * the address reads as written, while a link a reader made that the run reaches into stays: the
 * `/` of `projects/p/serviceAccounts/agent-hosts@example.com` and of
 * `alice@example.com/bob-smith@example.com`, the `%` of `a.b+c_d%e-f@example.com` and the `&` of
 * `agent&amp;hosts@example.com` are local-part characters GFM does not link. Except: where that
 * run holds such a character and a web address that GFM links in the joined text (one starting
 * www., http:// or https://) reaches into the address, the email link stays as remark-gfm made
 * it, and no web-address link is made (`webAddressReachesInto`):
 * `q/&#45;www.a.bhosts@example.com` keeps its link to `www.a.bhosts@example.com`, since both
 * readers link the web address in `q/-www.a.bhosts@example.com`, however its dots are spelled. A
 * second exception, because the renderer cannot write that earlier link bare there: where the
 * earlier link the reader made stands next to an email link the writer wrote (`[…](mailto:…)` or
 * `<…@…>`), or its text starts `_www.`, the email link stays as remark-gfm made it
 * (`writtenExplicitOnly`): the earlier link ends the run as the writer's markup does. With no run
 * before the link nothing changes: `xé-agent@example.com` keeps `-agent@example.com`, since `é`
 * ends the walk. A link the writer wrote, `[…](mailto:…)`, `[…][label]` or `<…>`, is never
 * changed.
 *
 * Import only, as `./nested-links.ts` is: a unified transformer runs on parse and never on
 * `stringify`, so registering it on the editor's shared remark processor cannot change what the
 * editor writes.
 *
 * The browser editor reads a person's transaction by the same rule (`./typed-email-links.ts`),
 * where no markdown is read: `emailLinksInText` answers the email links the rule makes in a
 * textblock's text runs, reading the block as Go's `EmailLinksInText`
 * (`packages/envoy/internal/dispatch/pmdoc/autolink_transform.go`) reads the room's rendering. It
 * writes the runs as markdown in the spellings Go's writer tries, each link a link the writer wrote
 * and each mark the markdown writes as its syntax, reads that through remark-gfm and this
 * transformer, and places the email links of the writing Go's writer keeps on the runs, so the
 * engine holds one rule.
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { Root } from "@milkdown/kit/transformer";
import { $remark } from "@milkdown/kit/utils";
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
import { type Transformer, unified } from "unified";
import { markdownSource } from "./typed-block-drawing";
import { remarkKeepAddressesWhole } from "./whole-addresses";

type MdastNode = {
  type: string;
  url?: string;
  value?: string;
  children?: MdastNode[];
  position?: { start?: { offset?: number }; end?: { offset?: number } };
};

/** A text node, whose `value` is always there. */
type TextNode = MdastNode & { value: string };

/** Whether `code` is a character an address's local part may hold, as remark-gfm counts them. */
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

/**
 * Whether `code` is a character RFC 5322 allows in a local part: its `atext`, or `.`. micromark's
 * `asciiAtext` holds every one of them, `.` included, but `!`.
 */
function isAtext(code: number): boolean {
  return code === codes.exclamationMark || asciiAtext(code);
}

function isText(node: MdastNode | undefined): node is TextNode {
  return node?.type === "text" && typeof node.value === "string";
}

/**
 * Whether the text `node` shows ends in a character of an email's run (`isAtext`): a text's, an
 * inline code's or an inline HTML's own value ends in its last character, and a node holding
 * inline children (a link of any kind, emphasis, strong, strikethrough) in its last child's. An
 * image, a break and a footnote reference hold no text.
 */
function endsInRunCharacter(node: MdastNode): boolean {
  if (typeof node.value === "string") {
    return node.value !== "" && isAtext(node.value.charCodeAt(node.value.length - 1));
  }
  const last = node.children?.at(-1);
  return last !== undefined && endsInRunCharacter(last);
}

/**
 * The text of `node` when `node` is a link remark-gfm made from bare text, an email or a web
 * address, else undefined. Such a link holds one text, and its url is that text, or that text
 * after the scheme the reader adds: a `www.` link's `http://`, an email's `mailto:`. The
 * transform's link and its text carry no position: `findUrl` and `findEmail`
 * (`mdast-util-gfm-autolink-literal/lib/index.js:197`) build both, and
 * `mdast-util-find-and-replace/lib/index.js:164-193` splices them in as they are. The tokenizer's
 * link starts in the source at its address's first character, which is never a `[` or a `<`. A
 * link the writer wrote starts at its `[` or its `<`, even when its text starts with a `[` too,
 * or, when remark-inline-links made it from a reference, carries no position while its text, the
 * label's, does.
 */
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

/** The text of `node` when `node` is an email link remark-gfm made from a bare address. */
function bareAddress(node: MdastNode, source: string): TextNode | undefined {
  const text = bareLinkText(node, source);
  return text !== undefined && node.url === `mailto:${text.value}` ? text : undefined;
}

/*
 * A copy of the URL search of mdast-util-gfm-autolink-literal 2.0.1, the version bun.lock pins,
 * from its `lib/index.js`: the URL pattern `transformGfmAutolinkLiterals` searches and its private
 * `findUrl`, `isCorrectDomain`, `splitUrl` and `previous`, which the package does not export.
 * `tests/whole-email-links-url-search.test.ts` holds the copy to that package's own transform, as
 * remark-gfm runs it.
 */

const URL_PATTERN = /(https?:\/\/|www(?=\.))([-.\w]+)([^ \t\r\n]*)/gi;

/** `findUrl`: the text of the link the transform makes of `match`, or false where it makes none. */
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

/** `previous`, for a URL: the match starts the text, or follows whitespace or punctuation. */
function previous(match: RegExpExecArray): boolean {
  const code = match.input.charCodeAt(match.index - 1);
  return match.index === 0 || unicodeWhitespace(code) || unicodePunctuation(code);
}

/**
 * Each web address the transform links in `value`, as the offsets of its link's text, searched
 * as `mdast-util-find-and-replace` searches the pattern: a match `findUrl` refuses is searched
 * again one character after where it began, and the search goes on after a match it takes.
 */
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

/**
 * A character no web address holds: the URL pattern's path runs up to the first of them, and its
 * protocol and domain hold none.
 */
const URL_END = /[ \t\r\n]/;

/**
 * Whether `joined`, the text a link that went would leave, holds a web address the transform
 * links that reaches into `joined.slice(from, to)`, the link's own text, so that the link stays
 * (the rule's exception): a fresh read of that text would link the web address, which no
 * spelling of it stops, since both readers search the decoded text. The search starts after the
 * last `URL_END` before the link's text: a web address before that character ends before it, and
 * one after it starts as at the start of a text, since `previous` takes whitespace.
 */
function webAddressReachesInto(joined: string, from: number, to: number): boolean {
  let word = from;
  while (word > 0 && !URL_END.test(joined.charAt(word - 1))) word -= 1;
  return webAddressesIn(joined.slice(word)).some(
    ([start, end]) => start < to - word && end > from - word
  );
}

/**
 * Whether `children[at]`, a link remark-gfm made from bare text whose text is `label`, would read
 * on into the text after it were it written bare, so that it ends an email's run as the writer's
 * markup does: an email link where the character after it continues the email pattern's domain,
 * a `-`, `_`, letter or digit, or a `.` before one; a web link where the transform's URL search
 * (`webAddressesIn`), over its text and the text after it, links no address that starts and ends
 * where the link does. The text after it is the text nodes and the text of the links remark-gfm
 * made, up to any other node, and no further than the answer reads: for an email, two
 * characters past its text; for a web link, through the first node whose text holds a
 * `URL_END`, which no URL holds, so a URL found from the link's start ends before it.
 */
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

/**
 * Whether `children[at]`, a link remark-gfm made from bare text whose text is `label`, is one the
 * renderer cannot write bare, so that it ends an email's run as the writer's markup does, decided
 * from the tree: it stands next to an email link the writer wrote, the node before it, past text
 * made only of a run's characters (`isAtext`), being a link `bareLinkText` does not take whose url
 * is a `mailto:` URL; or its text starts `_` and goes on `www.`, in any case. Beside the writer's
 * email link the renderer writes both explicit or both bare, and either reads back otherwise; and
 * it escapes the `_`, after which both readers read the text from `www.` as a web address.
 */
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

/**
 * Applies the rule to the children of `parent`, at any depth, in order, so a text that a removed
 * link joined is the text before the next link. The run is read across every text node before
 * the link, back to another node, as Go reads the text and string nodes there: the texts beside
 * an address `remarkKeepAddressesWhole` unlinked are left unmerged (`unlinkInRun`), so the run
 * can start in an earlier text than the one right before the link. A node this changes loses its
 * position, as the nodes the transform splits off do: its offsets would no longer be the
 * source's. A parent whose links all stand keeps every node and the array it came in with.
 */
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
    // The run, back from the link: `length` characters, of which `linked` says whether GFM links
    // each in a local part, starting at `start` in `children[first]`, the earliest text it lies
    // in. `crossed` is whether it reaches into a link remark-gfm made that it reads through, and
    // `split` whether markup, or a link remark-gfm made that would read on into it or that the
    // renderer writes explicit only, splits the address.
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
      // No run, one that markup or a link that does not read through splits, or one of GFM's
      // characters that reaches into a link remark-gfm made, which this does not join to the
      // email's: the link stands.
      index += 1;
      continue;
    }
    if (!linked) {
      // The link goes, unless a web address would then reach into its text: its text and the
      // texts beside it, back to another node before it and on to another node after it, join
      // into one text.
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
    // The link takes the run, which lies in the texts from `first` to the link, all of them text
    // since a link it read through would have crossed: the first keeps what stands before the
    // run, and the rest go into the link.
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

/** remark transformer - both of the engine's parse seams register it; `stringify` never runs it. */
export function remarkWholeEmailLinks() {
  return (tree: MdastNode, file: { toString(): string }) => {
    wholeEmailLinks(tree, markdownSource(file));
  };
}

export const libraryRemarkWholeEmailLinksPlugin = $remark(
  "remarkWholeEmailLinks",
  () => remarkWholeEmailLinks as () => Transformer<Root, Root>
);

/**
 * Stands for an inline node that is no text in a textblock's inline text (a line break, an image,
 * inline HTML): U+FFFC, a character no address holds, one position wide as the node is in the
 * document, as Go's `inlineText` writes it.
 */
export const OBJECT_REPLACEMENT = "\ufffc";

/** One run of a textblock's inline content: a text node, or an inline node that is no text. */
export interface TextRun {
  /** The run's text; `OBJECT_REPLACEMENT` for an inline node that is no text. */
  readonly text: string;
  /** For an inline node that is no text: whether it is a line break, or another node. */
  readonly node?: "hardBreak" | "leaf";
  /** The names of the run's marks but its link. */
  readonly marks: readonly string[];
  /** The target of the run's link, or null where no link covers it. */
  readonly link: string | null;
}

/**
 * The runs of `textblock`'s inline content, in order. A code block's text reads as code, which
 * holds no address, as a code span's does.
 */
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

/**
 * An email link R1's rule makes in a textblock's text where the textblock holds no link
 * (`emailLinksInText`): its text runs from `from` to `to`, offsets into the runs' text, and `href`
 * is its `mailto:` URL. `whole` says whether no character of an email's run (RFC 5322's `atext`,
 * or `.`) stands right before it in the textblock's text, so the run of local-part characters that
 * ends at its `@` starts where the link does, as Go's `EmailLink.Whole` says.
 */
export interface EmailLink {
  readonly from: number;
  readonly to: number;
  readonly href: string;
  readonly whole: boolean;
}

/** The marks the markdown writer writes as syntax around text, outermost first, with their
 *  delimiters; a link is written around them, and a code span inside them. */
const WRITTEN_MARKS: readonly (readonly [name: string, delimiter: string])[] = [
  ["strong", "**"],
  ["emphasis", "*"],
  ["strike_through", "~~"],
];

/** What the writer opened around the text it writes: a link with its target, or a mark. */
type Opened = { readonly link: string } | { readonly delimiter: string };

function sameOpened(a: Opened, b: Opened): boolean {
  return "link" in a
    ? "link" in b && a.link === b.link
    : "delimiter" in b && a.delimiter === b.delimiter;
}

/**
 * Which of `*`, `_` and `~` the writer escapes beyond its rules (Go's `delimiterEscapes`): none,
 * as its first writing does; every `~` too; or every one of them.
 */
type Delimiters = "as ruled" | "tildes" | "all";

/**
 * The address syntax a spelling escapes in text outside a link, as Go's `runSpelling` does: each
 * `@` (`ats`), each dot after `www` (`dots`, Go's `wwwDots`) and each colon after `http` or
 * `https` (`colons`, Go's `schemeColons`), in any case.
 */
interface AddressEscapes {
  readonly ats: boolean;
  readonly dots: boolean;
  readonly colons: boolean;
}

/** The order the writer opens a text's marks in (Go's `markOrder`, `orderMarks`). */
type MarkOrder = "as written" | "kept open" | "by reach" | "reopened";

/**
 * A spelling of Go's writer (`runSpelling`) this writer writes: its delimiter escapes, its address
 * escapes, the order it opens marks in, whether a letter or digit beside a delimiter run that
 * punctuation stands inside is written as its numeric reference (`flanking`), whether a literal
 * backslash right before such a reference is written `\\` (`pairBackslash`), whether an escaped
 * `~` is written `\~` rather than as its reference, `&#126;` (`tildeBackslash`), whether each
 * email link it can write as its address is written so (`bareEmails`), whether each web link it
 * writes bare is written `<href>` instead (`angleURLs`), and whether a bare web link is written as
 * text with its scheme's colon escaped (`bareURLColons`).
 */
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

/** Go's first writing of a run: the escape rules alone. */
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

/** Where a stretch of text the writer escapes stands, beyond its own characters (Go's
 *  `escapeContext`). */
interface TextContext {
  /** It starts a line of the paragraph: the block's start, or right after a line break. */
  readonly lineStart: boolean;
  /** It is written inside a mark's syntax, a link's or a delimiter's (`marked`). */
  readonly marked: boolean;
  /** The delimiter character of the innermost mark opened right before it, and of the innermost
   *  mark closed right after it, or null where that mark is no delimiter or none is (`opener`,
   *  `closer`). */
  readonly opener: string | null;
  readonly closer: string | null;
  /** Something follows it in its block: another node, or a mark's closing syntax (`followed`). */
  readonly followed: boolean;
  /** It ends a line: the block's end, or right before a line break. */
  readonly lineEnd: boolean;
  /** It is a link's label, whose brackets are escaped. */
  readonly label: boolean;
  /** A link's `[` is written right after it. */
  readonly beforeLabel: boolean;
  /** Its first and its last character are written as numeric references, for the delimiter run
   *  beside each to close or open (`flankFirst`, `flankLast`). */
  readonly flankFirst: boolean;
  readonly flankLast: boolean;
  readonly spelling: Spelling;
  /** The offsets of the text's `<`s that a later node's markdown closes into an autolink or raw
   *  HTML, which a second writing escapes (Go's `escapedOpeners`). */
  readonly escapedOpeners: ReadonlySet<number>;
}

/** Text written for the writer: its markdown, and each `<` written as it is, as its offset in the
 *  text and in the markdown (Go's `angleOpener`). */
interface WrittenText {
  readonly markdown: string;
  readonly openers: readonly [textOffset: number, markdownOffset: number][];
}

/** Whether `char` is whitespace or punctuation to the flanking rules, as goldmark classifies it
 *  (Go's `flankingNeutral`): a Unicode punctuation or symbol character, or whitespace. */
function isFlankingNeutral(char: string | undefined): boolean {
  return char === undefined || /^[\p{P}\p{S}\s]$/u.test(char);
}

/** Whether the run of `char` holding `index` touches an ASCII letter or digit, as an emphasis
 *  delimiter may (Go's `emphasisDelimiter`); an `_` between two of them is no delimiter. */
function delimiterBeside(text: string, index: number, char: string): boolean {
  let start = index;
  while (start > 0 && text[start - 1] === char) start -= 1;
  let end = index + 1;
  while (end < text.length && text[end] === char) end += 1;
  const before = asciiAlphanumeric(text.charCodeAt(start - 1));
  const after = asciiAlphanumeric(text.charCodeAt(end));
  return (char !== "_" || !before || !after) && (before || after);
}

/** Whether the line `text` starts would open a block other than a paragraph at its first
 *  character: a heading, a quote, a list item, a thematic break or a setext underline. */
function opensBlock(text: string): boolean {
  return (
    /^#{1,6}(?:[ \t]|$)/.test(text) ||
    text.startsWith(">") ||
    /^[-+*](?:[ \t]|$)/.test(text) ||
    /^\d{1,9}[.)](?:[ \t]|$)/.test(text) ||
    /^(?:([-_*])(?:[ \t]*\1){2,}|=+)[ \t]*$/.test(text)
  );
}

/** `text` written so the reader reads it back as that text, in `context`, as Go's writer
 *  escapes paragraph text (`needsInlineEscape`, `writeInlineText`): an escape only where the
 *  character would otherwise open or close syntax, or be trimmed, and where the spelling escapes
 *  more. A `*` delimiter run is escaped where it touches an ASCII letter or digit, or the same
 *  delimiter the writer opens right before it or closes right after it; a `~` only where the
 *  spelling escapes tildes, as its numeric reference unless the spelling writes it `\~`; a
 *  backslash only before punctuation, a line end, a whitespace the writer escapes, or syntax after
 *  the text's end; and the address syntax only where the spelling escapes it. A first or last
 *  character the context flanks is written as its numeric reference, after a literal backslash
 *  written `\\` where the spelling pairs it. */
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
        // Decided once the escape of the character after it is (below).
        escapes.push(null);
        continue;
      case "`":
        backslash = true;
        break;
      case "*":
      case "_": {
        let start = index;
        while (start > 0 && text[start - 1] === char) start -= 1;
        let end = index + 1;
        while (end < text.length && text[end] === char) end += 1;
        backslash =
          delimiters === "all" ||
          delimiterBeside(text, index, char) ||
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

/** A code span holding `text`: a fence of backticks longer than any run inside it, padded with a
 *  space where the text's edges would join the fence or be stripped. */
function codeSpan(text: string): string {
  const longest = Math.max(0, ...Array.from(text.matchAll(/`+/g), (match) => match[0].length));
  const fence = "`".repeat(longest + 1);
  const pad =
    text.startsWith("`") || text.endsWith("`") || (/^ .* $/s.test(text) && text.trim() !== "")
      ? " "
      : "";
  return `${fence}${pad}${text}${pad}${fence}`;
}

/**
 * An inline node that is no text, written so the reader reads one node with no text for it and
 * ends an email's run there, as any node with no text does: an inline tag, which ends a web
 * address's path as the node ends it in the document, or at a line's start, where a tag alone
 * could open an HTML block, an image with no alt text and no target.
 */
const LEAF_TAG = "<x-leaf/>";
const LEAF_IMAGE = "![]()";

/** Go's `escapeLinkDestination`: `href` written as a link's destination that the readers, which
 *  decode a destination's escapes and character references, read back as `href`. */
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

/** Go's `wwwMayFollow`: what is written ends where the readers read a www address from bare text,
 *  at the start, or after whitespace, punctuation or a symbol (`transformBoundary`). */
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

/**
 * `marks`, what the writer opens around `nodes[index]`, in the order `order` opens them after
 * `active`, the marks written open before it (Go's `orderMarks`): as written; kept open (Go's
 * `keepingOpen`): the longest run of `active` from the outermost whose every mark it carries, then
 * its other marks the next text carries, then the rest; by reach (`byReach`): that run of
 * `active`, then the mark the texts after it carry furthest outermost; reopened (`reopening`): the
 * marks `active` does not hold, then those it holds.
 */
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

/** A writing of runs: its markdown, and whether it fused two delimiter runs, closing a mark and
 *  opening another with the same delimiter right after it (Go's `fused`). */
interface Writing {
  readonly markdown: string;
  readonly fused: boolean;
}

/**
 * The writing of a paragraph holding `runs` in `spelling`, node by node as Go's writer writes them
 * (`writeInlineNodes`, of the runs joined as `writtenNodes` joins them): each link a link the
 * writer wrote and each mark of `WRITTEN_MARKS` as its syntax, opened in the spelling's order, the
 * marks the node before holds and this one does not closed, and the code mark as a code span.
 * A web link whose text the readers link again is written bare, or `<href>` (`webLinkOf`). Every
 * mark closes before an inline node that is no text: a line break is a backslash and a line
 * ending, two spaces where what is written ends in a backslash; any other is a leaf that holds no
 * text (`LEAF_TAG`, or `LEAF_IMAGE` at a line's start). Where the markdown opens an autolink or raw
 * HTML at a `<` written as it is, the runs are written again with that `<` escaped.
 */
function writtenRuns(runs: readonly TextRun[], spelling: Spelling): Writing {
  const first = writeRuns(runs, spelling, new Map());
  if (first.openers.length === 0 || (first.fused && spelling.order !== "as written")) return first;
  // Go's `writeInlineRun`: where the markdown opens an autolink or raw HTML at a `<` written as it
  // is, which a later node's markdown closes, the run is written again with each such `<` escaped.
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

/** `writtenRuns`' one writing, each `<` of `escapedOpeners` (by node and offset in its text)
 *  escaped, with each `<` it wrote as it is, by node, offset and place in the markdown. */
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
    // A `www.` link is written bare only where a www address may follow what is written before it
    // (Go's `wwwMayFollow`); a mark closed or opened before it ends in punctuation, so only where
    // none is can it be written as a link instead.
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
      // An autolink's text is literal to both readers, so it takes no escape.
      out += `<${node.text}>`;
    } else if (
      (web === "url" && literalAt(node.text).url !== 0 && !spelling.bareURLColons) ||
      (web === "www" && bareHere)
    ) {
      // The tokenizer reads a bare web address's bytes as they are written.
      out += node.text;
    } else if (node.text !== "") {
      const shared = sharedOpened(next, following);
      const firstCharacter = String.fromCodePoint(node.text.codePointAt(0) ?? 0);
      const lastCharacter = Array.from(node.text.slice(-2)).at(-1);
      // Go's `closesAfterPunctuation`: what is written ends in a delimiter run with whitespace or
      // punctuation before it, or nothing, a run that closes only before one of them.
      const closed = /(?:^|(.))[*~]+$/su.exec(out);
      const closesAfterPunctuation =
        closed !== null && (closed[1] === undefined || isFlankingNeutral(closed[1]));
      // Go's `opensBeforePunctuation`: the text after this one opens a delimiter run with nothing
      // closed before it and whitespace, punctuation or code after it.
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

/** The reader the rule is read through: remark-gfm's two readers of bare addresses, a
 *  `dispatch://` address kept whole, then the rule, as the engine's parse runs them. */
const ruleReader = unified()
  .use(remarkParse)
  .use(remarkGfm)
  .use(remarkKeepAddressesWhole)
  .use(remarkWholeEmailLinks)
  .freeze();

/** A paragraph's read-back: the text it holds, an inline node that is no text as one
 *  `OBJECT_REPLACEMENT`, and each link read in it, of any target, as its offsets and target. */
interface ReadBack {
  readonly text: string;
  readonly links: [from: number, to: number, href: string][];
}

/** The read-back of `markdown`, or null where it reads back as anything but one paragraph. An
 *  inline node that holds no text, a leaf the writer wrote or one the markdown makes (an inline
 *  tag a URL's path left unescaped), reads as one `OBJECT_REPLACEMENT`, as Go's read-back holds a
 *  node of its own there. */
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

/**
 * Whether `read` reads back as `runs`, whose text is `text`: that text, each character of it
 * under the link the runs hold there and no other, as Go's writer judges a writing of a run
 * (`inlineSignature`). Marks are left aside: Go's writer has more spellings of a run's marks than
 * this writer writes (mark orders, flanking references), and keeps a writing whose text and links
 * read back in one of them.
 */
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

/**
 * The email links `read`, the read-back of the runs' first writing, holds on text the runs hold
 * with no link, placed on `text`, the runs' text, as Go places its read-back on the textblock
 * (`emailLinksRead`, `alignRun`): stretch by stretch between the inline nodes that are no text,
 * the two stretches agree on their first `prefix` characters and their last `suffix` ones, and
 * the middle between is the runs' own, which no offset of the read-back maps to. A link with an
 * end in that middle, or in a stretch past the last the two both hold, is left out. Links read
 * side by side with one target are one link, as Go reads a run of nodes under the same link.
 */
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

/**
 * Go's `freeDelimiterRuns`: the runs of `delimiter` in `text` that no ASCII letter or digit
 * touches and that have no whitespace on both sides, which could still open or close emphasis.
 */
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

/** Go's `escapesFrom`: the first writing's delimiter escapes, then from `held` on to every one. */
function escapesFrom(held: Delimiters): Delimiters[] {
  if (held === "as ruled") return ["as ruled"];
  return held === "tildes" ? ["as ruled", "tildes", "all"] : ["as ruled", "all"];
}

/**
 * Go's `delimitersInText`: the first delimiter escape the runs' text could need, `tildes` where a
 * text outside code holds a `~`, `all` where two free `*` or `_` runs could pair (a text under
 * bold or italic counting as one free `*` run), and `as ruled` otherwise; `held` counts the text
 * alone, `lastHeld` a bold or italic code span as such text too.
 */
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

/** A node as Go's writer writes it (`asWritten`): adjacent text runs under the same written marks
 *  and link joined, and each inline node that is no text alone. */
interface WrittenNode {
  readonly text: string;
  readonly leaf: boolean;
  readonly hardBreak: boolean;
  readonly code: boolean;
  readonly delimiters: readonly string[];
  readonly link: string | null;
}

/** Whether `node` is an email link Go's writer can write as its address (`isBareEmailLink`): a
 *  text under a link to `mailto:` and its own text, an address the transform links standing
 *  alone. */
function isBareEmailLink(node: WrittenNode): boolean {
  return (
    !node.leaf && !node.code && node.link === `mailto:${node.text}` && isBareAddress(node.text)
  );
}

/** What the tokenizer reads at the start of `value` alone, by its parse: the length of a web
 *  address it reads there (Go's `literalLength`), and of an email address (`literalEmail`). */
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

/** Go's `isBareAutolink`: a link whose text is its href can be written as that bare text for the
 *  readers to link again: the tokenizer reads it whole, or, where it reads none, the transform. */
function isBareAutolink(value: string): boolean {
  if (value === "" || /[ \t\n<>`]/.test(value) || /^www\./i.test(value)) return false;
  const length = literalAt(value).url;
  if (length !== 0) return length === value.length;
  const urls = webAddressesIn(value);
  return urls.length === 1 && urls[0][0] === 0 && urls[0][1] === value.length;
}

/**
 * How Go's writer writes a web link `node` holds (`writtenMarks`): `angle`, a link whose text is
 * its href and holds a backtick, as `<href>` (`isAngleURLLink`); `url`, a link whose text is its
 * href, as that bare text (`isBareURLLink`); `www`, a link to `http://` and its `www.` text, as that
 * text where a www address may follow (`isBareWWWLink`); or null, as a link the writer wrote.
 */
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

/** What the writer opens around `node`, outermost first: its link, then its delimiter marks in
 *  `WRITTEN_MARKS`' order; nothing around an inline node that is no text. No link is opened
 *  around an email link a spelling writes as its address (`bareEmails`), nor around a web link
 *  written bare, a `www.` one only where `wwwBare` (Go's `spelledMarks`). */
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

/**
 * Whether Go's writer tries the runs in its flanking spellings (`runNeeds.flanking`): a delimiter
 * run has whitespace or punctuation just inside it and text just outside it
 * (`delimiterBesidePunctuation`), and a text's first character after a text under a delimiter
 * mark that carries every delimiter and code mark it does, or its last such character before one
 * that opens a run before whitespace, punctuation, a link or code, is a letter or digit the
 * spelling can write as a reference (`letterBesideDelimiter`).
 */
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
  // Go's `closesOrOpensDelimiterBeside`: `beside` is under a delimiter mark and under every
  // delimiter and code mark `node` is.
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

/** Whether `value` is an address mdast-util-gfm-autolink-literal's transform links standing alone
 *  (its email pattern and `findEmail`): the pattern matches all of it, and its domain ends in no
 *  `-`, digit or `_`. */
function isBareAddress(value: string): boolean {
  const match = /^[-.\w+]+@([-\w]+(?:\.[-\w]+)+)$/.exec(value);
  return match !== null && !/[-\d_]$/.test(match[1]);
}

/**
 * Each spelling of Go's writer but its first writing that this writer writes (`runSpellings`,
 * then `lastResorts`), where the first writing fused two delimiter runs where `fused`: each of
 * its delimiter escapes (`escapesFrom`), with each `@`, each dot after `www` and each colon after
 * `http` or `https` in text outside a link escaped or not where that text holds them, with marks
 * kept open where the first writing fused two delimiter runs under nested marks, each again
 * flanked where the runs need it, then all of these again with each email link it can write as
 * its address written as text (`bareEmails`), whose `@` may then be escaped too; last, each
 * flanked spelling with a backslash before a reference paired, the delimiter escapes a bold or
 * italic code span calls for, each escape of tildes with an escaped tilde written `\~`, and the
 * marks opened by reach and reopened. Go's bare web links are not written here. Each is judged on
 * the runs as Go's writer writes them (`writtenNodes`), adjacent runs under the same written marks
 * one.
 */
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

/**
 * Whether a spelling of Go's writer other than its first writing, `first`, which fused two
 * delimiter runs where `fused`, reads back as `runs` (`otherSpellings`). Go's writer keeps a
 * writing that reads back, which holds no link the runs do not hold, but never one that orders
 * marks otherwise and still fuses two delimiter runs.
 */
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

/**
 * The email links R1's rule, its two exceptions included, makes in the text of a textblock whose
 * inline content is `runs`, outside the textblock's own links, reading the block as Go reads the
 * room's rendering (`EmailLinksInText`). Go's writer writes the runs first by its escape rules
 * alone, each link a link the writer wrote and each mark the markdown writes as its syntax, so a
 * mark's boundary inside an address keeps the base's reading (`*agent*-hosts@example.com`), while
 * a mark no rendering writes, a comment's anchor, splits no address; a code span reads as no
 * address, and an inline node that is no text as a character no address holds. Where that
 * writing does not read back as the runs, it writes them again in its other spellings and keeps
 * the first that reads back (`inlineWithEscapes`), which holds no link the runs do not, and keeps
 * its first writing where none does. So the email links are those the first writing reads back
 * with, read through remark-gfm and `remarkWholeEmailLinks` and placed on the runs' text
 * (`placedEmailLinks`), and none where another spelling reads back
 * (`readsBackInAnotherSpelling`): `a@b.co_` is written `a\@b.co\_`, which links nothing, while in
 * `a@b.co_ or www.example.com` no spelling reads back, since the web address is linked in each, and
 * the first writing, `a@b.co\_ or www.example.com`, links `a@b.co`. Text that holds no `@`, and
 * text whose first writing reads back as no paragraph, makes no link.
 *
 * The answers lately given are kept by the runs as the writer writes them (`writtenNodes`), so
 * runs split by a mark it does not write share an answer: the property's rounds over a person's
 * transaction ask of the same textblock again, and each answer reads it in several spellings.
 */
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

/** How many answers each of this module's two caches keeps: `emailLinksInText`'s (`answered`),
 *  the least lately asked dropped first, and the tokenizer's readings of a text's start
 *  (`literals`), the first read dropped first. */
const ANSWERS_KEPT = 256;

/** `emailLinksInText`'s answers, by its runs' key, the least lately asked first. */
const answered = new Map<string, readonly EmailLink[]>();

/** `emailLinksInText` of `runs`, whose text holds an `@` outside code, read afresh. */
function readEmailLinks(runs: readonly TextRun[]): readonly EmailLink[] {
  const text = runs.map((run) => run.text).join("");
  const first = writtenRuns(runs, FIRST_WRITING);
  const read = readBack(first.markdown);
  if (read === null) return [];
  const links = placedEmailLinks(read, runs, text);
  return links.length === 0 || readsBackInAnotherSpelling(runs, text, first) ? [] : links;
}
