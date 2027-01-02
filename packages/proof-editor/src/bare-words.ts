import type { defaultHandlers, Handle, State, Unsafe } from "mdast-util-to-markdown";
import { forgetWrittenHtml } from "./hard-break-before-html.js";
import { plainly } from "./markdown-writer.js";
import { asHeld, footnotesOf, readInPlace, sameWords } from "./trial-reading.js";

type Link = Parameters<typeof defaultHandlers.link>[0];
type Words = Parameters<typeof defaultHandlers.paragraph>[0]["children"][number];

const NOT_INSIDE_A_WORD = "(?:(?<![A-Za-z0-9]_{1,9})|(?!_{0,8}[A-Za-z0-9]))";
const notBetweenBlanks = (sign: string) =>
  `(?:(?<=[^ \\t\\r\\n${sign}]${sign}{0,8}|${sign}{9})|(?!${sign}{1,9}[ \\t\\r\\n]))`;
const CLOSES_LIKE_A_LINK = "[^\\][]*\\][(:]";
const CLOSES_OR_NAMES_A_FOOTNOTE = `(?:${CLOSES_LIKE_A_LINK}|\\^)`;
const CHECKS_LIKE_A_TASK = "[ Xx]\\]\\s+\\S";

const NAMES_A_CHARACTER = "(?:#[0-9Xx]|[A-Za-z][A-Za-z0-9]*;)";
const OPENS_A_HEADING = "#{0,5}(?:\\s|$)";

const OUTSIDE_A_REFERENCE = "(?<!dispatch:\\/\\/\\S{0,500})";

const BACKSLASH_TO_SPARE = /\\(?:[[_!@.:&~#]|\*(?:\s|$))/;
const ADDRESS = /^(?:https?:\/\/|www\.)[^\s<>`]*[^\s<>`?!.,:;*_~'"]$/i;
const MAY_PRECEDE_AN_ADDRESS = /(?:^|[^A-Za-z0-9])$/;
const MAY_FOLLOW_AN_ADDRESS = /^(?:$|[\s<?!.,:;*_~'")\]|])/;
const MARKS = new Set<string>(["strong", "emphasis", "delete"]);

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

function onlyWhereItReads(pattern: Unsafe, { footnotes }: Spelling, opensItem: boolean): Unsafe[] {
  const { character, atBreak, before } = pattern;
  const narrow = (to: Partial<Unsafe>) => [{ ...pattern, _compiled: undefined, ...to }];
  if (atBreak) {
    switch (character) {
      case "[":
        return opensItem ? narrow({ after: CHECKS_LIKE_A_TASK }) : [];
      case "#":
        return narrow({ after: OPENS_A_HEADING });
      case "~":
        return narrow({ after: "~~" });
      default:
        return [pattern];
    }
  }
  if (![pattern.inConstruct].flat().includes("phrasing")) return [pattern];
  switch (character) {
    case "*":
      return narrow({ before: notBetweenBlanks("\\*") });
    case "_":
      return narrow({ before: notBetweenBlanks("_"), after: NOT_INSIDE_A_WORD });
    case "[":
      return narrow({ after: footnotes ? CLOSES_LIKE_A_LINK : CLOSES_OR_NAMES_A_FOOTNOTE });
    case "!":
      return narrow({ after: "\\[$" });
    case "&":
      return narrow({ after: NAMES_A_CHARACTER });
    case "~":
      return narrow({ before: "\\S" });
    case "@":
      return narrow({ after: `${OUTSIDE_A_REFERENCE}[-\\w]*\\.[-\\w]` });
    case ".":
      return narrow({ before: "[Ww]{3}", after: `${OUTSIDE_A_REFERENCE}${pattern.after}` });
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

function narrowed(pattern: Unsafe, spelling: Spelling, opensItem: boolean): Unsafe[] {
  const known = narrowedByPattern.get(pattern) ?? new Map<string, Unsafe[]>();
  const key = `${spelling.footnotes} ${opensItem}`;
  const patterns = known.get(key) ?? onlyWhereItReads(pattern, spelling, opensItem);
  narrowedByPattern.set(pattern, known.set(key, patterns));
  return patterns;
}

function spelled(
  state: State,
  spelling: Spelling,
  opensItem: boolean,
  write: () => string
): string {
  const { unsafe, handlers } = state;
  const { link } = handlers;
  state.unsafe = unsafe.flatMap((pattern) => narrowed(pattern, spelling, opensItem));
  if (spelling.addresses) handlers.link = bareAddresses(link as Handle);
  try {
    return write();
  } finally {
    state.unsafe = unsafe;
    handlers.link = link;
  }
}

function opensAnItem(...[node, parent]: Parameters<Handle>): boolean {
  return parent?.type === "listItem" && parent.children[0] === node;
}

export function barestWords(everyEscape: Handle): Handle {
  return (...args) => {
    const [, , state] = args;
    return spelled(state, SPELLINGS[0], opensAnItem(...args), () =>
      plainly(state, () => everyEscape(...args))
    );
  };
}

export function bareWords(handle: Handle): Handle {
  return (node, parent, state, info) => {
    const write = () => handle(node, parent, state, info);
    const usual = write();
    if (!BACKSLASH_TO_SPARE.test(usual) && !holdsAddress(node, state)) return usual;
    const opensItem = opensAnItem(node, parent, state, info);
    const tried = new Set([usual]);
    for (const spelling of SPELLINGS) {
      forgetWrittenHtml(state);
      const bare = spelled(state, spelling, opensItem, write);
      if (tried.has(bare)) continue;
      tried.add(bare);
      const [read] = readInPlace(bare, node, parent, footnotesOf(state));
      if (sameWords(read, asHeld(node, parent))) return bare;
    }
    return usual;
  };
}
