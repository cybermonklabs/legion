import type { Root } from "mdast";
import { defaultHandlers, type Handle, type State } from "mdast-util-to-markdown";
import { goldmarkClass, micromarkClass, punctuation, space } from "./attention-rules";

export interface WriteNode {
  type: string;
  value?: string;
  url?: string;
  title?: string | null;
  alt?: string | null;
  identifier?: string;
  children?: WriteNode[];
  position?: { start: { offset?: number }; end: { offset?: number } };
}

/** The unplanned units and link identities needed to compare complete writings. */
export interface AttentionWriting {
  originals: Map<WriteNode, WriteNode>;
  links: WeakMap<WriteNode, WriteNode>;
}

const unitTypeNames = ["paragraph", "heading", "tableCell", "root"] as const;

/** The nodes whose phrasing is one unit: the inline run Go's mathAttentionFlanks takes. */
export const unitTypes: ReadonlySet<string> = new Set(unitTypeNames);

export const attentionTypes: ReadonlySet<string> = new Set(["strong", "emphasis", "delete"]);

/** Keep an unplanned copy only for units whose attention the planner visits. */
export function copyWriting(node: WriteNode, links: WeakMap<WriteNode, WriteNode>): WriteNode {
  // Opaque leaves retain the writer's source-boundary metadata, keyed by identity.
  if (node.children === undefined && node.type !== "text") return node;
  const copy = {
    ...node,
    children: node.children?.map((child) => copyWriting(child, links)),
  };
  if (node.type === "link" || node.type === "linkReference") links.set(copy, node);
  return copy;
}

/**
 * Goldmark's attention classes, expressed in micromark's input alphabet. References stay
 * references: their written punctuation, not their decoded character, flanks a delimiter.
 * Values are mapped alike after the read so the comparison still checks every text character.
 */
function goldmarkWriting(value: string): string {
  return value.replace(/\P{ASCII}/gu, (character) => {
    const kind = goldmarkClass(character);
    if (kind === micromarkClass(character)) return character;
    // NBSP supplies whitespace flanking without becoming ASCII block indentation.
    return kind === space ? "\u00A0" : kind === punctuation ? "." : "a";
  });
}

const opaqueAttentionSource: Record<string, true | undefined> = {
  math_inline: true,
  math_block: true,
  inlineCode: true,
  code: true,
  html: true,
  image: true,
  imageReference: true,
  footnoteReference: true,
  definition: true,
  footnoteDefinition: true,
};

/**
 * Change only raw characters beside attention syntax, `*`, `_` or `~`. Formula and code bytes,
 * HTML, image alt text, destinations and reference identifiers keep their original grammar.
 * The parsed ranges are ordered, so this walk and the character pass are both linear.
 */
function goldmarkAttentionWriting(source: string, tree: WriteNode): string {
  const opaque: [number, number][] = [];
  const walk = (current: WriteNode): void => {
    const from = current.position?.start.offset;
    const to = current.position?.end.offset;
    const linked = current.type === "link" || current.type === "linkReference";
    if (from !== undefined && to !== undefined) {
      if (opaqueAttentionSource[current.type] === true || (linked && source[from] !== "[")) {
        opaque.push([from, to]);
        return;
      }
      if (linked) {
        const first = current.children?.[0]?.position?.start.offset;
        const last = current.children?.at(-1)?.position?.end.offset;
        if (first === undefined || last === undefined) {
          opaque.push([from, to]);
          return;
        }
        opaque.push([from, first]);
        for (const child of current.children ?? []) walk(child);
        opaque.push([last, to]);
        return;
      }
    }
    for (const child of current.children ?? []) walk(child);
  };
  walk(tree);
  let range = 0;
  return source.replace(/\P{ASCII}/gu, (character, at: number) => {
    while (range < opaque.length && opaque[range][1] <= at) range++;
    if (range < opaque.length && opaque[range][0] <= at) return character;
    const before = source[at - 1] ?? "";
    const after = source[at + character.length] ?? "";
    return /[*_~]/.test(before + after) ? goldmarkWriting(character) : character;
  });
}

type AttentionToken = [marks: number, kind: string, value: string];

/** Both signatures must compare the same canonical formulas, including erased ones. */
function attentionTokens(
  node: WriteNode,
  cell: boolean,
  canonicalSource?: (source: string, cell: boolean) => string
): AttentionToken[] {
  const tokens: AttentionToken[] = [];
  let canonicalValues: Map<string, string> | undefined;
  const append = (marks: number, kind: string, value: string) => {
    tokens.push([marks, kind, value]);
  };
  const walk = (current: WriteNode, marks: number): void => {
    if (current.type === "strong") marks |= 1;
    if (current.type === "emphasis") marks |= 2;
    if (current.type === "delete") marks |= 4;
    if (current.type === "link" || current.type === "linkReference") marks |= 8;
    if (current.type === "text" || current.type === "dispatchNumericReference") {
      append(marks, "text", current.value ?? "");
    } else if (current.type === "dispatchMathBrace") {
      append(marks, "text", "}");
    } else if (current.type === "math_inline") {
      const source = current.value ?? "";
      let value = source;
      if (canonicalSource !== undefined) {
        const cached = canonicalValues?.get(source);
        if (cached !== undefined) value = cached;
        else {
          value = canonicalSource(source, cell).replaceAll("\0", "\uFFFD");
          canonicalValues ??= new Map();
          canonicalValues.set(source, value);
        }
      }
      if (value !== "") append(marks, current.type, value);
    } else if (current.type === "image" || current.type === "imageReference") {
      append(
        marks,
        current.type,
        JSON.stringify([
          current.url ?? current.identifier,
          current.title ?? null,
          current.alt ?? "",
        ])
      );
    } else if (current.type === "inlineCode" || current.type === "break") {
      append(marks, current.type, current.value ?? "");
    } else if (current.type === "footnoteReference") {
      append(marks, current.type, "");
    }
    for (const child of current.children ?? []) walk(child, marks);
  };
  walk(node, 0);
  return tokens;
}

function attentionSignature(tokens: readonly AttentionToken[], goldmark: boolean): string {
  const result: AttentionToken[] = [];
  for (const [marks, kind, raw] of tokens) {
    const value = goldmark ? goldmarkWriting(raw) : raw;
    const last = result.at(-1);
    if (kind === "text" && last?.[0] === marks && last[1] === kind) last[2] += value;
    else result.push([marks, kind, value]);
  }
  return JSON.stringify(result);
}

/**
 * Read one complete textblock, never once per component. Use the creating grammar even on a
 * reading build, just as the formula writer does. Stand-in definitions resolve only the labels
 * this unit actually uses; definitions' bodies cannot affect its inline attention.
 */
function attentionReadback(
  unit: WriteNode,
  parse: (source: string) => Root,
  canonicalSource: (source: string, cell: boolean) => string
) {
  const cell = unit.type === "tableCell";
  const tokens = attentionTokens(unit, cell, canonicalSource);
  const expected = [attentionSignature(tokens, false), attentionSignature(tokens, true)];
  const definitions = new Set<string>();
  const labels = (current: WriteNode): void => {
    const identifier = current.identifier;
    if (identifier !== undefined && /Reference$/.test(current.type)) {
      const label = identifier
        .replaceAll("\\", "\\\\")
        .replaceAll("]", "\\]")
        .replaceAll("}", "\\}");
      definitions.add(current.type === "footnoteReference" ? `[^${label}]: x` : `[${label}]: /`);
    }
    for (const child of current.children ?? []) labels(child);
  };
  labels(unit);
  const suffix = definitions.size > 0 ? `\n\n${[...definitions].join("\n")}\n` : "";
  let previousSource: string | undefined;
  let previousTree: Root | undefined;
  return (written: string, goldmark: boolean): boolean => {
    // Interior textblocks must not lose FEFF to document-BOM normalization.
    // Parsing and masking must share this prefix so opaque-source offsets stay aligned.
    const source = `\n${cell ? `| h |\n| --- |\n| ${written} |\n` : written}${suffix}`;
    let root: Root;
    if (source === previousSource && previousTree !== undefined) root = previousTree;
    else {
      root = parse(source);
      previousSource = source;
      previousTree = root;
    }
    if (goldmark) {
      const classified = goldmarkAttentionWriting(source, root as WriteNode);
      if (classified !== source) root = parse(classified);
    }
    let read: WriteNode | undefined;
    for (const child of root.children) {
      if (child.type === "definition" || child.type === "footnoteDefinition") continue;
      if (read !== undefined) return false;
      read = child as WriteNode;
    }
    if (cell) read = read?.children?.[1]?.children?.[0];
    return (
      read !== undefined &&
      attentionSignature(attentionTokens(read, cell), goldmark) === expected[goldmark ? 1 : 0]
    );
  };
}

/**
 * A real leading prose FEFF must not become a document BOM.
 * GFM cell positions are approximate, and cells cannot begin a document.
 */
export function protectLeadingMathText(state: State): void {
  const text = state.handlers.text as Handle & { peek?: Handle };
  state.handlers.text = Object.assign(
    (...args: Parameters<Handle>) => {
      const written = text(...args);
      const { now } = args[3];
      return now.line === 1 &&
        now.column === 1 &&
        !state.stack.includes("tableCell") &&
        !state.stack.includes("label") &&
        written.startsWith("\uFEFF")
        ? `&#65279;${written.slice(1)}`
        : written;
    },
    { peek: text.peek ?? text }
  );
}

/**
 * `unit` with each strong, emphasis or strikethrough node inside a link label written outside the
 * label, the link split at the node's edges into links of the same destination and title, and
 * adjacent nodes of one attention type joined again; undefined where no label holds one. Each
 * piece of a link is written as that link (`links`). Go's marksLinksInside.
 */
function linksInside(unit: WriteNode, links: WeakMap<WriteNode, WriteNode>): WriteNode | undefined {
  let moved = false;
  const piece = (link: WriteNode, children: WriteNode[]): WriteNode => {
    // The brackets now flank the attention run. Its inner edge's space or tab belongs to the
    // label, where Go writes it literally rather than as delimiter-adjacent whitespace.
    const copy = {
      ...link,
      children: children.map((child) =>
        child.type === "dispatchNumericReference" && (child.value === " " || child.value === "\t")
          ? { type: "text", value: child.value }
          : child
      ),
    };
    links.set(copy, links.get(link) ?? link);
    return copy;
  };
  const split = (link: WriteNode): WriteNode[] => {
    const pieces: WriteNode[] = [];
    let run: WriteNode[] = [];
    for (const child of link.children ?? []) {
      if (!attentionTypes.has(child.type)) {
        run.push(child);
        continue;
      }
      moved = true;
      if (run.length > 0) pieces.push(piece(link, run));
      run = [];
      pieces.push({ ...child, children: split(piece(link, child.children ?? [])) });
    }
    if (run.length > 0 || pieces.length === 0) pieces.push(piece(link, run));
    return pieces;
  };
  const lift = (children: readonly WriteNode[]): WriteNode[] => {
    const lifted: WriteNode[] = [];
    for (const child of children) {
      const pieces =
        child.type === "link" || child.type === "linkReference"
          ? split(child)
          : [
              child.children === undefined || unitTypes.has(child.type)
                ? child
                : { ...child, children: lift(child.children) },
            ];
      for (const next of pieces) {
        const last = lifted.at(-1);
        if (last !== undefined && attentionTypes.has(next.type) && last.type === next.type) {
          lifted[lifted.length - 1] = {
            ...last,
            children: lift([...(last.children ?? []), ...(next.children ?? [])]),
          };
        } else lifted.push(next);
      }
    }
    return lifted;
  };
  const children = lift(unit.children ?? []);
  return moved ? { ...unit, children } : undefined;
}

/**
 * Writes each textblock in the first candidate that reads back whole under both readers' classes,
 * the candidates and their order Go's inlineWithEscapes tries: the planned writing, the unplanned
 * base, the base with each attention run inside a link label written outside it (`linksInside`),
 * and empty links around each strong, emphasis and strikethrough delimiter, which both readers
 * discard, suppressed throughout link labels, where nested links would become text. Where none
 * reads back, the planned writing stands where it reads back under one reader and the base under
 * neither, and the base otherwise, as Go decides. The caller supplies its grammar and
 * canonicalizer, keeping this module independent of math.
 */
export function guardAttentionWriting(
  state: State,
  writing: AttentionWriting,
  parse: (source: string) => Root,
  canonicalSource: (source: string, cell: boolean) => string
): void {
  const { originals, links } = writing;
  let separating = false;
  let labels = 0;
  for (const type of ["link", "linkReference"] as const) {
    const link = state.handlers[type] as (Handle & { peek?: Handle }) | undefined;
    if (link === undefined) continue;
    state.handlers[type] = Object.assign(
      (...args: Parameters<Handle>) => {
        const original = links.get(args[0]);
        const children = original?.children;
        if (original !== undefined) original.children = (args[0] as WriteNode).children;
        labels++;
        try {
          return original === undefined
            ? link(...args)
            : link(original as Parameters<Handle>[0], args[1], args[2], args[3]);
        } finally {
          if (original !== undefined) original.children = children;
          labels--;
        }
      },
      { peek: link.peek ?? defaultHandlers.link.peek }
    );
  }
  for (const type of ["strong", "emphasis", "delete"] as const) {
    const handle = state.handlers[type] as Handle & { peek?: Handle };
    const peek = handle.peek ?? handle;
    state.handlers[type] = Object.assign(
      (...args: Parameters<Handle>) => {
        if (!separating || labels > 0) return handle(...args);
        const [node, parent, current, info] = args;
        const separator = { type: "link", url: "", children: [] };
        const enclosed = {
          ...node,
          children: [separator, ...((node as WriteNode).children ?? []), separator],
        };
        return `[]()${handle(enclosed as Parameters<Handle>[0], parent, current, {
          ...info,
          before: ")",
          after: "[",
        })}[]()`;
      },
      {
        peek: (...args: Parameters<Handle>) => (separating && labels === 0 ? "[" : peek(...args)),
      }
    );
  }
  function chooseWriting(
    current: WriteNode,
    original: WriteNode,
    write: (node: WriteNode) => string
  ): string {
    const reads = attentionReadback(original, parse, canonicalSource);
    const planned = write(current);
    const plannedOwn = reads(planned, false);
    const plannedGoldmark = reads(planned, true);
    if (plannedOwn && plannedGoldmark) return planned;
    const base = write(original);
    const baseOwn = reads(base, false);
    const baseGoldmark = reads(base, true);
    if (baseOwn && baseGoldmark) return base;
    const split = linksInside(original, links);
    if (split !== undefined) {
      const written = write(split);
      if (reads(written, false) && reads(written, true)) return written;
    }
    let separated: string;
    separating = true;
    try {
      separated = write(original);
    } finally {
      separating = false;
    }
    if (reads(separated, false) && reads(separated, true)) return separated;
    return (plannedOwn || plannedGoldmark) && !baseOwn && !baseGoldmark ? planned : base;
  }
  // GFM writes cells through containerPhrasing, bypassing its registered cell handler.
  const phrasing = state.containerPhrasing;
  state.containerPhrasing = (current, info) => {
    const original = current.type === "tableCell" ? originals.get(current) : undefined;
    if (original === undefined || separating) return phrasing.call(state, current, info);
    return chooseWriting(current, original, (node) =>
      phrasing.call(state, node as Parameters<State["containerPhrasing"]>[0], info)
    );
  };
  for (const type of unitTypeNames) {
    if (type === "tableCell") continue;
    const handle = state.handlers[type];
    if (handle === undefined) continue;
    state.handlers[type] = (...args: Parameters<Handle>) => {
      const original = originals.get(args[0]);
      if (original === undefined || separating) return handle(...args);
      return chooseWriting(args[0], original, (node) =>
        handle(node as Parameters<Handle>[0], args[1], args[2], args[3])
      );
    };
  }
}
