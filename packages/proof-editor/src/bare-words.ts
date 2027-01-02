import type { defaultHandlers, Handle, State, Unsafe } from "mdast-util-to-markdown";
import { forgetWrittenHtml } from "./hard-break-before-html.js";
import { plainly } from "./markdown-writer.js";
import { asHeld, footnotesOf, readInPlace, sameWords } from "./trial-reading.js";

type Link = Parameters<typeof defaultHandlers.link>[0];
type Words = Parameters<typeof defaultHandlers.paragraph>[0]["children"][number];

const NOT_INSIDE_A_WORD = "(?:(?<![A-Za-z0-9]_{1,9})|(?!_{0,8}[A-Za-z0-9]))";
const behindABlank = (sign: string) => `(?<=(?:^\\|?|[ \\t\\r\\n])${sign}{1,9})`;
const notBetweenBlanks = (sign: string) =>
  `(?!${behindABlank(sign)}(?=${sign}{0,8}(?:[ \\t\\r\\n]|\\|?$)))`;
const besideALetter = (sign: string) =>
  `(?:(?<=[A-Za-z0-9]${sign}{1,9}|${sign}{10})|(?=${sign}{0,8}[A-Za-z0-9]))`;
const CLOSES_LIKE_A_LINK = "[^\\][]*\\][(:]";
const CLOSES_OR_NAMES_A_FOOTNOTE = `(?:${CLOSES_LIKE_A_LINK}|\\^)`;
const CHECKS_LIKE_A_TASK = "[ Xx]\\]\\s+\\S";

const NAMES_A_CHARACTER = "(?:#[0-9Xx]|[A-Za-z][A-Za-z0-9]*;)";
const OPENS_A_HEADING = "#{0,5}(?:\\s|$)";

const OUTSIDE_A_REFERENCE = "(?<!dispatch:\\/\\/\\S{0,500})";

const BACKSLASH_TO_SPARE = /\\(?:[[_!@.:&~#<|]|\*(?![A-Za-z0-9])|\\$)/;
const ADDRESS = /^(?:https?:\/\/|www\.)[^\s<>`]*[^\s<>`?!.,:;*_~'"]$/i;
const MAY_PRECEDE_AN_ADDRESS = /(?:^|[^A-Za-z0-9])$/;
const MAY_FOLLOW_AN_ADDRESS = /^(?:$|[\s<?!.,:;*_~'")\]|])/;
const MARKS = new Set<string>(["strong", "emphasis", "delete"]);

interface Inside {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly Inside[];
}

function addressOf(node: Link, state: State): string | undefined {
  const [text] = node.children;
  if (node.children.length !== 1 || text.type !== "text" || node.title) return undefined;
  const { value } = text;
  if (!ADDRESS.test(value) || (value.includes("|") && state.stack.includes("tableCell"))) {
    return undefined;
  }
  return node.url === (/^www\./i.test(value) ? `http://${value}` : value) ? value : undefined;
}

function withTheAddressInside(node: Link, state: State): Words | undefined {
  const marks: Words[] = [];
  let { children } = node;
  for (let [only] = children; children.length === 1 && MARKS.has(only.type); [only] = children) {
    marks.push(only);
    children = (only as Link).children;
  }
  const link: Words = { ...node, children };
  if (addressOf(link, state) === undefined) return undefined;
  return marks.reduceRight((inside, mark) => ({ ...mark, children: [inside] }) as Words, link);
}

function holdsAddress(node: Words, state: State): boolean {
  if (node.type === "link") return withTheAddressInside(node, state) !== undefined;
  return "children" in node && node.children.some((child) => holdsAddress(child as Words, state));
}

function bareAddresses(own: Handle & { peek?: Handle }): Handle {
  const write: Handle = (node, parent, state, info) => {
    const stands =
      MAY_PRECEDE_AN_ADDRESS.test(info.before) && MAY_FOLLOW_AN_ADDRESS.test(info.after);
    const turned = stands ? withTheAddressInside(node, state) : undefined;
    if (turned === undefined) return own(node, parent, state, info);
    return turned.type === "link"
      ? (addressOf(turned, state) as string)
      : state.handle(turned, parent, state, info);
  };
  const peek: Handle = (node, parent, state, info) => {
    const turned = withTheAddressInside(node, state);
    if (turned === undefined) return (own.peek ?? own)(node, parent, state, info);
    if (turned.type === "link") return (addressOf(turned, state) as string).charAt(0);
    return turned.type === "delete" ? "~" : "*";
  };
  return Object.assign(write, { peek });
}

type Sign = "*" | "_" | "~";

interface Seat {
  readonly opensItem: boolean;
  readonly holdsLines: boolean;
  readonly pairs: Readonly<Record<Sign, boolean>>;
}

const BLANK = /^\s?$/;
const PUNCTUATION = /^[\p{P}\p{S}]$/u;
const LETTER_OR_DIGIT = /^[A-Za-z0-9]$/;
const RUNS = { "*": /(?<!\*)\*+/g, _: /(?<!_)_+/g, "~": /(?<!~)~{1,2}(?!~)/g };

interface MarkedWords {
  readonly mark: string;
  readonly words: string;
}

function wordsOf(node: Inside): { readonly apart: string[]; readonly marked: MarkedWords[] } {
  const apart: string[] = [];
  const marked: MarkedWords[] = [];
  const wordsIn = ({ children = [] }: Inside): string => children.map(written).join("");
  const written = (child: Inside): string => {
    if (child.type === "text") return child.value ?? "";
    if (child.type === "break") return "\n";
    const words = wordsIn(child);
    if (MARKS.has(child.type)) marked.push({ mark: child.type, words });
    if (child.type !== "link") return `\`${words}\``;
    apart.push(words);
    return "``";
  };
  apart.push(wordsIn(node));
  return { apart, marked };
}

interface Run {
  readonly signs: string;
  readonly before: string;
  readonly after: string;
}

function bareRuns(words: string, sign: Sign): Run[] {
  const runs = Array.from(words.matchAll(RUNS[sign]), ({ index, 0: signs }) => {
    const before = Array.from(words.slice(Math.max(index - 2, 0), index)).at(-1) ?? "";
    const [after = ""] = words.slice(index + signs.length, index + signs.length + 2);
    return { signs, before, after };
  });
  return sign === "~"
    ? runs
    : runs.filter(({ before, after }) => ![before, after].some((at) => LETTER_OR_DIGIT.test(at)));
}

function couldPair(words: string, sign: Sign): boolean {
  const opened = new Set<string>();
  return bareRuns(words, sign).some(({ signs, before, after }) => {
    const length = sign === "~" ? signs : sign;
    const endsAWord = !BLANK.test(before);
    const startsAWord = !BLANK.test(after);
    const closes =
      endsAWord && (!startsAWord || !PUNCTUATION.test(before) || PUNCTUATION.test(after));
    const pairs = closes && opened.has(length);
    if (startsAWord && (!endsAWord || !PUNCTUATION.test(after) || PUNCTUATION.test(before))) {
      opened.add(length);
    }
    return pairs;
  });
}

function seatOf(...[node, parent]: Parameters<Handle>): Seat {
  const { apart, marked } = wordsOf(node);
  const pairs = (sign: Sign) =>
    apart.some((words) => couldPair(words, sign)) ||
    marked.some(
      ({ mark, words }) => (sign !== "~" || mark === "delete") && bareRuns(words, sign).length > 0
    );
  return {
    opensItem: parent?.type === "listItem" && parent.children[0] === node,
    holdsLines: apart.some((words) => words.includes("\n")),
    pairs: { "*": pairs("*"), _: pairs("_"), "~": pairs("~") },
  };
}

function onlyWhereItReads(pattern: Unsafe, { footnotes }: Spelling, seat: Seat): Unsafe[] {
  const { character, atBreak, before } = pattern;
  const { opensItem, holdsLines, pairs } = seat;
  const narrow = (to: Partial<Unsafe>) => [{ ...pattern, _compiled: undefined, ...to }];
  if (atBreak) {
    switch (character) {
      case "[":
        return opensItem ? narrow({ after: CHECKS_LIKE_A_TASK }) : [];
      case "#":
        return narrow({ after: OPENS_A_HEADING });
      case "~":
        return narrow({ after: "~~" });
      case "|":
        return holdsLines ? [pattern] : [];
      default:
        return [pattern];
    }
  }
  if (![pattern.inConstruct].flat().includes("phrasing")) return [pattern];
  switch (character) {
    case "*":
      return narrow({ after: (pairs["*"] ? notBetweenBlanks : besideALetter)("\\*") });
    case "_":
      return narrow({
        after: `${(pairs._ ? notBetweenBlanks : besideALetter)("_")}${NOT_INSIDE_A_WORD}`,
      });
    case "[":
      return narrow({ after: footnotes ? CLOSES_LIKE_A_LINK : CLOSES_OR_NAMES_A_FOOTNOTE });
    case "!":
      return narrow({ after: "\\[$" });
    case "&":
      return narrow({ after: NAMES_A_CHARACTER });
    case "~":
      return pairs["~"] ? narrow({ after: `(?!${behindABlank("~")})` }) : [];
    case "<":
      return narrow({ after: `(?=${pattern.after}[^>]*>)` });
    case "@":
      return narrow({ after: `${OUTSIDE_A_REFERENCE}[-\\w]*\\.[-\\w]` });
    case ".":
      return narrow({ before: "[Ww]{3}", after: `${OUTSIDE_A_REFERENCE}${pattern.after}` });
    case "\\":
      return narrow({ after: "[\\r\\n](?=[^])" });
    case ":":
      return before === "[ps]"
        ? narrow({ before: "[Hh][Tt]{2}[Pp][Ss]?", after: `${OUTSIDE_A_REFERENCE}\\/\\/` })
        : [];
    default:
      return [pattern];
  }
}

interface Spelling {
  readonly addresses: boolean;
  readonly footnotes: boolean;
}

const SPELLINGS: readonly Spelling[] = [
  { addresses: true, footnotes: true },
  { addresses: true, footnotes: false },
  { addresses: false, footnotes: true },
  { addresses: false, footnotes: false },
];

const narrowedByPattern = new WeakMap<Unsafe, Map<string, Unsafe[]>>();

function narrowed(pattern: Unsafe, spelling: Spelling, seat: Seat): Unsafe[] {
  const known = narrowedByPattern.get(pattern) ?? new Map<string, Unsafe[]>();
  const key = JSON.stringify([spelling.footnotes, seat]);
  const patterns = known.get(key) ?? onlyWhereItReads(pattern, spelling, seat);
  narrowedByPattern.set(pattern, known.set(key, patterns));
  return patterns;
}

function spelled(state: State, spelling: Spelling, seat: Seat, write: () => string): string {
  const { unsafe, handlers } = state;
  const { link } = handlers;
  state.unsafe = unsafe.flatMap((pattern) => narrowed(pattern, spelling, seat));
  if (spelling.addresses) handlers.link = bareAddresses(link as Handle);
  try {
    return write();
  } finally {
    state.unsafe = unsafe;
    handlers.link = link;
  }
}

export function barestWords(everyEscape: Handle): Handle {
  return (...args) => {
    const [, , state] = args;
    return spelled(state, SPELLINGS[0], seatOf(...args), () =>
      plainly(state, () => everyEscape(...args))
    );
  };
}

export function bareWords(handle: Handle): Handle {
  return (node, parent, state, info) => {
    const write = () => handle(node, parent, state, info);
    const usual = write();
    if (!BACKSLASH_TO_SPARE.test(usual) && !holdsAddress(node, state)) return usual;
    const seat = seatOf(node, parent, state, info);
    const tried = new Set([usual]);
    for (const spelling of SPELLINGS) {
      forgetWrittenHtml(state);
      const bare = spelled(state, spelling, seat, write);
      if (tried.has(bare)) continue;
      tried.add(bare);
      const [read] = readInPlace(bare, node, parent, footnotesOf(state));
      if (sameWords(read, asHeld(node, parent))) return bare;
    }
    return usual;
  };
}
