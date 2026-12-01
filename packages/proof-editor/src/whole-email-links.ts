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
 * writes the runs as markdown, each link a link the writer wrote and each mark the markdown writes
 * as its syntax, reads that through remark-gfm and this transformer, and places the email links
 * read back on the runs, so the engine holds one rule.
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { Root } from "@milkdown/kit/transformer";
import { $remark } from "@milkdown/kit/utils";
import { asciiAtext, unicodePunctuation, unicodeWhitespace } from "micromark-util-character";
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
  position?: { start?: { offset?: number } };
};

/** A text node, whose `value` is always there. */
type TextNode = MdastNode & { value: string };

/** Whether `code` is a character an address's local part may hold, as remark-gfm counts them. */
function isLocalPart(code: number): boolean {
  return (
    code === 43 || // +
    code === 45 || // -
    code === 46 || // .
    code === 95 || // _
    (code >= 48 && code <= 57) ||
    (code >= 65 && code <= 90) ||
    (code >= 97 && code <= 122)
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
  if (first === 91 /* [ */ || first === 60 /* < */) return undefined;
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
 * How the writer spells the runs: as its rules escape text; with every `*`, `_` and `~` escaped
 * too, as Go's writer tries next where a run does not read back (`delimitersAll`); or with that and
 * no mark of `WRITTEN_MARKS` written, where the marks' delimiters cannot open or close beside the
 * text they hold, so the text and its links are read alone.
 */
type Spelling = "as ruled" | "delimiters" | "unmarked";

/** What the writer opens around `run`, outermost first. */
function openedAround(run: TextRun, spelling: Spelling): Opened[] {
  const opened: Opened[] = run.link === null ? [] : [{ link: run.link }];
  if (spelling === "unmarked") return opened;
  for (const [name, delimiter] of WRITTEN_MARKS) {
    if (run.marks.includes(name)) opened.push({ delimiter });
  }
  return opened;
}

function isCode(run: TextRun): boolean {
  return run.node === undefined && run.marks.includes("inlineCode");
}

/** Where a stretch of text the writer escapes stands, beyond its own characters. */
interface TextContext {
  /** It starts a line of the paragraph: the block's start, or right after a line break. */
  readonly lineStart: boolean;
  /** A delimiter is written right before it, or right after it. */
  readonly afterDelimiter: boolean;
  readonly beforeDelimiter: boolean;
  /** It ends a line: the block's end, or right before a line break. */
  readonly lineEnd: boolean;
  /** It is a link's label, whose brackets are escaped. */
  readonly label: boolean;
  /** A link's `[` is written right after it. */
  readonly beforeLabel: boolean;
  /** Every `*`, `_` and `~` is escaped, the writer's second spelling. */
  readonly delimiters: boolean;
}

function isAsciiAlphanumeric(char: string | undefined): boolean {
  return char !== undefined && /^[A-Za-z0-9]$/.test(char);
}

/** Whether the run of `char` holding `index` touches an ASCII letter or digit, as an emphasis
 *  delimiter may (Go's `emphasisDelimiter`); an `_` between two of them is no delimiter. */
function delimiterBeside(text: string, index: number, char: string): boolean {
  let start = index;
  while (start > 0 && text[start - 1] === char) start -= 1;
  let end = index + 1;
  while (end < text.length && text[end] === char) end += 1;
  const before = isAsciiAlphanumeric(text[start - 1]);
  const after = isAsciiAlphanumeric(text[end]);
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

/** Whether `text`'s character at `index` would be one of the domain an address or a web address
 *  starting there holds: a letter, digit, `-`, `_` or `.`. */
function isDomainCharacter(text: string, index: number): boolean {
  return /^[A-Za-z0-9._-]$/.test(text.charAt(index));
}

/** `text` written so the reader reads it back as that text, in `context`, as Go's writer
 *  escapes paragraph text (`needsInlineEscape`): an escape only where the character would
 *  otherwise open or close syntax, or be trimmed. An escape the writer writes inside the domain
 *  after an `@`, a `www.` or an `http://` would end that domain for remark-gfm's tokenizer and
 *  make an address no reader of the text makes, as `a@b.c\_` would link `a@b.c`; there the `@`,
 *  the dot or the colon is escaped too, as Go's writer escapes it (`ats`, `wwwDots`,
 *  `schemeColons`), and the address is read from the decoded text alone. */
function escapedText(text: string, context: TextContext): string {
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
          (first && (context.lineStart || context.afterDelimiter)) ||
          (last && (context.lineEnd || context.beforeDelimiter));
        escapes.push(edge ? `&#${char.charCodeAt(0)};` : null);
        continue;
      }
      case "\\":
      case "`":
        backslash = true;
        break;
      case "*":
      case "_":
      case "~":
        backslash =
          context.delimiters ||
          (first && context.afterDelimiter) ||
          (last && context.beforeDelimiter) ||
          (char === "~"
            ? text[index - 1] === "~" || next === "~"
            : delimiterBeside(text, index, char));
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
        backslash = next !== undefined && /[A-Za-z0-9/!?]/.test(next);
        break;
      case "!":
        backslash = next === "[" || (last && context.beforeLabel);
        break;
      case "&":
        escapes.push(/^&[A-Za-z0-9#]+;/.test(text.slice(index)) ? "&amp;" : null);
        continue;
      case "\n":
        escapes.push("&#10;");
        continue;
    }
    backslash ||= first && opens && /^[!-/:-@[-`{-~]$/.test(char) && char !== "." && char !== ")";
    backslash ||= opens && (char === "." || char === ")") && /^\d+$/.test(text.slice(0, index));
    escapes.push(backslash ? `\\${char}` : null);
  }
  for (const opener of text.matchAll(/@|(?<=www)\.|(?<=https?):(?=\/\/)/gi)) {
    let at = opener.index + (opener[0] === ":" ? 3 : 1);
    while (isDomainCharacter(text, at) && escapes[at] === null) at += 1;
    if (isDomainCharacter(text, at)) escapes[opener.index] = `\\${opener[0]}`;
  }
  return escapes.map((spelled, index) => spelled ?? text[index]).join("");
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

/** The markdown a paragraph holding `runs` is written as, each link a link the writer wrote and
 *  each mark of `WRITTEN_MARKS` and the code mark as its syntax, in `spelling`. */
function writtenRuns(runs: readonly TextRun[], spelling: Spelling): string {
  let out = "";
  let stack: Opened[] = [];
  let lineStart = true;
  let afterDelimiter = false;
  const close = (keep: number) => {
    for (let at = stack.length - 1; at >= keep; at -= 1) {
      const opened = stack[at];
      out += "link" in opened ? `](<${opened.link.replace(/[\\<>]/g, "\\$&")}>)` : opened.delimiter;
    }
    if (stack.length > keep) afterDelimiter = false;
    stack = stack.slice(0, keep);
  };
  for (let index = 0; index < runs.length; ) {
    const want = openedAround(runs[index], spelling);
    let keep = 0;
    while (keep < stack.length && keep < want.length && sameOpened(stack[keep], want[keep]))
      keep += 1;
    close(keep);
    for (const opened of want.slice(keep)) {
      out += "link" in opened ? "[" : opened.delimiter;
      afterDelimiter = true;
      lineStart = false;
    }
    stack = want;
    const run = runs[index];
    if (run.node !== undefined) {
      // A line break is two spaces and a line ending, which end a web address before the break,
      // where the next run stays inside the same delimiters and a line is open; anywhere else the
      // reader would trim it or take it as the paragraph's end, and it is written as a leaf.
      const next = runs[index + 1];
      const breaks: boolean =
        run.node === "hardBreak" &&
        !lineStart &&
        !afterDelimiter &&
        next !== undefined &&
        openedAround(next, spelling).length === want.length &&
        openedAround(next, spelling).every((opened, at) => sameOpened(opened, want[at]));
      out += breaks ? "  \n" : lineStart ? LEAF_IMAGE : LEAF_TAG;
      lineStart = breaks;
      afterDelimiter = false;
      index += 1;
      continue;
    }
    // The stretch of runs written between the same delimiters, all code or all text.
    const code = isCode(run);
    let end = index + 1;
    let text = run.text;
    while (
      end < runs.length &&
      runs[end].node === undefined &&
      isCode(runs[end]) === code &&
      openedAround(runs[end], spelling).length === want.length &&
      openedAround(runs[end], spelling).every((opened, at) => sameOpened(opened, want[at]))
    ) {
      text += runs[end].text;
      end += 1;
    }
    const following = runs[end];
    const followingOpened = following === undefined ? [] : openedAround(following, spelling);
    const closes = want.some(
      (opened, at) => followingOpened[at] === undefined || !sameOpened(opened, followingOpened[at])
    );
    if (code) {
      out += codeSpan(text);
    } else if (text !== "") {
      out += escapedText(text, {
        lineStart,
        afterDelimiter,
        beforeDelimiter:
          closes || (following !== undefined && followingOpened.length > want.length),
        lineEnd: following === undefined || following.node === "hardBreak",
        label: want.length > 0 && "link" in want[0],
        beforeLabel:
          following !== undefined &&
          following.link !== null &&
          want.every((opened) => !("link" in opened)),
        delimiters: spelling !== "as ruled",
      });
    }
    lineStart = false;
    afterDelimiter = false;
    index = end;
  }
  close(0);
  return out;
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
 *  `OBJECT_REPLACEMENT`, and each email link read in it as its offsets and target. */
interface ReadBack {
  readonly text: string;
  readonly links: [from: number, to: number, href: string][];
}

/** The read-back of `markdown`, or null where it reads back as anything but one paragraph of
 *  text, code, line breaks, leaves (`LEAF_TAG`, `LEAF_IMAGE`), marks and links. */
function readBack(markdown: string): ReadBack | null {
  const root = ruleReader.runSync(ruleReader.parse(markdown), markdown) as MdastNode;
  const paragraph = root.children?.[0];
  if (root.children?.length !== 1 || paragraph?.type !== "paragraph") return null;
  let text = "";
  const links: [number, number, string][] = [];
  const walk = (node: MdastNode): boolean => {
    switch (node.type) {
      case "text":
      case "inlineCode":
        text += node.value ?? "";
        return true;
      case "break":
        text += OBJECT_REPLACEMENT;
        return true;
      case "image":
        text += OBJECT_REPLACEMENT;
        return node.url === "";
      case "html":
        text += OBJECT_REPLACEMENT;
        return node.value === LEAF_TAG;
      case "link": {
        const from = text.length;
        if (!(node.children ?? []).every(walk)) return false;
        if (node.url?.startsWith("mailto:")) links.push([from, text.length, node.url]);
        return true;
      }
      case "emphasis":
      case "strong":
      case "delete":
        return (node.children ?? []).every(walk);
      default:
        return false;
    }
  };
  return (paragraph.children ?? []).every(walk) ? { text, links } : null;
}

/**
 * Where each character of `read`, a read-back's text, stands in `text`, the runs' text, or -1
 * where it stands in none: the longest common subsequence of the two, which holds every character
 * of `text` when the read-back only adds to it, as a literal autolink does, whose text is its
 * source as written, escapes and references included; null where it does not hold every one, or
 * where the two are too long to align (a textblock of thousands of characters).
 */
function placedOn(read: string, text: string): Int32Array | null {
  if (read.length * text.length > 4_000_000) return null;
  const columns = text.length + 1;
  const table = new Uint16Array((read.length + 1) * columns);
  for (let r = read.length - 1; r >= 0; r -= 1) {
    for (let t = text.length - 1; t >= 0; t -= 1) {
      table[r * columns + t] =
        read[r] === text[t]
          ? table[(r + 1) * columns + t + 1] + 1
          : Math.max(table[(r + 1) * columns + t], table[r * columns + t + 1]);
    }
  }
  if (table[0] !== text.length) return null;
  const placed = new Int32Array(read.length).fill(-1);
  for (let r = 0, t = 0; r < read.length && t < text.length; ) {
    if (read[r] === text[t] && table[r * columns + t] === table[(r + 1) * columns + t + 1] + 1) {
      placed[r] = t;
      r += 1;
      t += 1;
    } else if (table[(r + 1) * columns + t] >= table[r * columns + t + 1]) {
      r += 1;
    } else {
      t += 1;
    }
  }
  return placed;
}

/**
 * The email links R1's rule, its two exceptions included, makes in the text of a textblock whose
 * inline content is `runs`, outside the textblock's own links, reading the block as Go reads the
 * room's rendering (`EmailLinksInText`): each link of the runs is written as a link the writer
 * wrote, each mark the markdown writes as its syntax, so a mark's boundary inside an address
 * keeps the base's reading (`*agent*-hosts@example.com`), while a mark no rendering writes, a
 * comment's anchor, splits no address; a code span reads as no address, and an inline node that
 * is no text as a character no address holds. The runs are written as one paragraph, read through
 * remark-gfm and `remarkWholeEmailLinks`, and the email links read back placed on the runs'
 * text, offsets into it. The writer's spellings are tried in order (`Spelling`) for one that
 * reads back as the runs' text; where none does, the first whose read-back holds every character
 * of it in order is placed on it (`placedOn`), as Go places its read-back (`alignRun`), and a link
 * whose ends stand on no character of the runs is left out. Text that holds no `@`, and text no
 * spelling reads back, makes no link.
 */
export function emailLinksInText(runs: readonly TextRun[]): EmailLink[] {
  if (!runs.some((run) => run.node === undefined && !isCode(run) && run.text.includes("@")))
    return [];
  const text = runs.map((run) => run.text).join("");
  const reads: ReadBack[] = [];
  let read: ReadBack | undefined;
  for (const spelling of ["as ruled", "delimiters", "unmarked"] as const) {
    const candidate = readBack(writtenRuns(runs, spelling));
    if (candidate === null) continue;
    if (candidate.text === text) {
      read = candidate;
      break;
    }
    reads.push(candidate);
  }
  let placed: Int32Array | null = null;
  for (const candidate of read === undefined ? reads : []) {
    placed = placedOn(candidate.text, text);
    if (placed !== null) {
      read = candidate;
      break;
    }
  }
  if (read === undefined) return [];
  const linked: boolean[] = [];
  for (const run of runs) {
    for (let at = 0; at < run.text.length; at += 1) linked.push(run.link !== null);
  }
  const links: EmailLink[] = [];
  for (const [readFrom, readTo, href] of read.links) {
    const from = placed === null ? readFrom : placed[readFrom];
    const to = placed === null ? readTo : placed[readTo - 1] + 1;
    if (from < 0 || to <= from || linked.slice(from, to).includes(true)) continue;
    links.push({ from, to, href, whole: from === 0 || !isAtext(text.charCodeAt(from - 1)) });
  }
  return links;
}
