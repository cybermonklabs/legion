import type { defaultHandlers, Handle, State, Unsafe } from "mdast-util-to-markdown";
import { forgetWrittenHtml } from "./hard-break-before-html.js";
import { asHeld, footnotesOf, readInPlace, sameWords } from "./trial-reading.js";

type Link = Parameters<typeof defaultHandlers.link>[0];
type Words = Parameters<typeof defaultHandlers.paragraph>[0]["children"][number];

const NOT_INSIDE_A_WORD = "(?:(?<![A-Za-z0-9]_{1,9})|(?!_{0,8}[A-Za-z0-9]))";
const CLOSES_LIKE_A_LINK = "[^\\][]*\\][(:]";
const CLOSES_OR_NAMES_A_FOOTNOTE = `(?:${CLOSES_LIKE_A_LINK}|\\^)`;
const CHECKS_LIKE_A_TASK = "[ Xx]\\]\\s+\\S";

const NAMES_A_CHARACTER = "(?:#[0-9Xx]|[A-Za-z][A-Za-z0-9]*;)";
const OPENS_A_HEADING = "#{0,5}(?:\\s|$)";

const OUTSIDE_A_REFERENCE = "(?<!dispatch:\\/\\/\\S{0,500})";

const BACKSLASH_TO_SPARE = /\\[[_!@.:&~#]/;
const ADDRESS = /^(?:https?:\/\/|www\.)[^\s<>`]*[^\s<>`?!.,:*_~'"]$/i;
const MAY_PRECEDE_AN_ADDRESS = /(?:^|[^A-Za-z0-9])$/;
const MAY_FOLLOW_AN_ADDRESS = /^(?:$|[\s<?!.,:*_~'")\]|])/;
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
  const narrowed = (to: Partial<Unsafe>) => [{ ...pattern, _compiled: undefined, ...to }];
  if (atBreak) {
    switch (character) {
      case "[":
        return opensItem ? narrowed({ after: CHECKS_LIKE_A_TASK }) : [];
      case "#":
        return narrowed({ after: OPENS_A_HEADING });
      case "~":
        return narrowed({ after: "~~" });
      default:
        return [pattern];
    }
  }
  if (![pattern.inConstruct].flat().includes("phrasing")) return [pattern];
  switch (character) {
    case "_":
      return narrowed({ after: NOT_INSIDE_A_WORD });
    case "[":
      return narrowed({ after: footnotes ? CLOSES_LIKE_A_LINK : CLOSES_OR_NAMES_A_FOOTNOTE });
    case "!":
      return narrowed({ after: "\\[$" });
    case "&":
      return narrowed({ after: NAMES_A_CHARACTER });
    case "~":
      return narrowed({ before: "\\S" });
    case "@":
      return narrowed({ after: `${OUTSIDE_A_REFERENCE}[-\\w]*\\.[-\\w]` });
    case ".":
      return narrowed({ before: "[Ww]{3}", after: `${OUTSIDE_A_REFERENCE}${pattern.after}` });
    case ":":
      return before === "[ps]"
        ? narrowed({ before: "[Hh][Tt]{2}[Pp][Ss]?", after: `${OUTSIDE_A_REFERENCE}\\/\\/` })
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

function spelled(
  state: State,
  spelling: Spelling,
  opensItem: boolean,
  write: () => string
): string {
  const { unsafe, handlers } = state;
  const { link } = handlers;
  state.unsafe = unsafe.flatMap((pattern) => onlyWhereItReads(pattern, spelling, opensItem));
  if (spelling.addresses) handlers.link = bareAddresses(link as Handle);
  try {
    return write();
  } finally {
    state.unsafe = unsafe;
    handlers.link = link;
  }
}

export function bareWords(handle: Handle): Handle {
  return (node, parent, state, info) => {
    const write = () => handle(node, parent, state, info);
    const usual = write();
    if (!BACKSLASH_TO_SPARE.test(usual) && !holdsAddress(node, state)) return usual;
    const opensItem = parent?.type === "listItem" && parent.children[0] === node;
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
