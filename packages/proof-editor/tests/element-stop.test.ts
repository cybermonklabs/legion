import { beforeAll, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { elementCountExtension } from "../src/element-stop.js";
import { createEngineHost, type EngineAnswer, type EngineHost } from "../src/engine-host.js";
import { serverBlockSchema } from "./block-schema-fixture.js";

const corpus = new URL("../../envoy/internal/dispatch/pmdoc/testdata/corpus/", import.meta.url);

const strict = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "strict",
  mintIds: false,
} as const;

let host: EngineHost;

beforeAll(async () => {
  host = createEngineHost(serverBlockSchema);
  await host.ready;
});

/** A strict read of `markdown` with `remaining` elements left of its budget, or with none, as the
 *  first read of a write whose limit is `remaining`. */
function read(markdown: string, remaining?: number, server = 0): EngineAnswer {
  const elements =
    remaining === undefined
      ? {}
      : { elements: { remaining, server, limit: remaining, nodes: 0, padding: 10_000 } };
  return host.call({
    op: "read",
    markdown,
    policy: { ...strict, ...elements },
  });
}

function refusal(answer: EngineAnswer): { message: string; line?: number; kind?: string } {
  if (!("refusal" in answer)) throw new Error(`expected a refusal, got ${JSON.stringify(answer)}`);
  return answer.refusal;
}

/** Strong marks nested past the inline bound: text the read meets after every block's tokens. */
const inlineNesting = `${"**".repeat(101)}x${"**".repeat(101)}`;
const blockNesting = `${"> ".repeat(101)}x\n`;
const typedNesting = `${":::callout{}\n".repeat(33)}x\n${":::\n".repeat(33)}`;
const mebibyte = 1 << 20;
const tableHead = "| a | b |\n| - | - |\n";
const tableRow = "| x | y |\n";

test.each([
  ["list items", () => "- a\n"],
  ["empty list items", () => "-\n"],
  ["quotes", () => "> a\n\n"],
  ["footnote definitions", (unit: number) => `[^${unit}]: a\n\n`],
  ["typed blocks", () => ":::callout{}\na\n:::\n\n"],
  ["table body rows", (unit: number) => (unit === 0 ? "| a | b |\n| - | - |\n" : "| x | y |\n")],
  ["hard breaks of a backslash", () => "a\\\n"],
  ["hard breaks of trailing spaces", () => "a  \n"],
] as const)("a strict read stops at %s past its budget before it reads on", (_shape, unit) => {
  let units = "";
  for (let index = 0; index < 200; index++) units += unit(index);
  const markdown = `${units}\n\n${inlineNesting}`;
  expect(refusal(read(markdown)).kind).toBe("inlineNesting");
  const stopped = refusal(read(markdown, 64));
  expect(stopped.kind).toBe("elements");
  expect(JSON.parse(stopped.message).at).toBeLessThan(units.length);
});

test("the read of a stopped read's first lines keeps their block and typed nesting refusals, and the stop stands over inline nesting", () => {
  const items = "- a\n".repeat(1_000);
  expect(refusal(read(`${blockNesting}\n${items}`, 500))).toEqual({
    message: "line 1: a block opens past the block bound",
    line: 1,
    kind: "nesting",
  });
  expect(refusal(read(`${typedNesting}\n${items}`, 500))).toEqual({
    message:
      "line 33: a typed block opens inside 32 typed blocks; a document nests at most 32 typed blocks",
    line: 33,
  });
  const stopped = refusal(read(`${inlineNesting}\n\n${items}`, 500));
  expect(stopped.kind).toBe("elements");
  const at = inlineNesting.length + "\n\n".length + 499 * "- a\n".length + "- ".length;
  expect(JSON.parse(stopped.message)).toEqual({ at, stopped: true });
});

test("a strict read refuses a tree past its budget before the schema's refusals", () => {
  const unknown = ":::nothing{}\nx\n:::\n";
  const headings = "# a\n".repeat(100);
  expect(refusal(read(`${unknown}\n${headings}`, 64))).toEqual({
    message: JSON.stringify({ at: 76 }),
    kind: "elements",
  });
  expect(refusal(read(`${headings}\n${unknown}`, 64))).toEqual({
    message: JSON.stringify({ at: 64 }),
    kind: "elements",
  });
  expect(refusal(read(unknown, 64)).message).toStartWith('unknown typed block "nothing"');
  expect(refusal(read(`${unknown}\n${headings}`)).message).toStartWith(
    'unknown typed block "nothing"'
  );
});

test("a strict read at a budget of exactly its weight reads as at a larger one", () => {
  const files = readdirSync(corpus).filter((file) => file.endsWith(".md"));
  expect(files.length).toBeGreaterThan(200);
  const texts = [
    ...files.sort().map((file) => readFileSync(new URL(file, corpus), "utf8")),
    "a\n# b\n",
    "a\n- b\n",
    "a\n1. b\n",
    "a\n> b\n",
    "a\nb\n===\n",
    "a\n| b |\n| - |\n| c |\n",
    "> a\nb\n",
    "- a\nb\n- c\n",
    "- a\n  - b\n- c\n",
    "-\n-\n\n1)\n2)\n",
    ":::callout{}\n- a\n:::\n",
    "[^1]: a\n\n> [^2]: b\n",
    "a  \nb\\\nc\n",
    // Hard breaks and body rows weigh little beside the text and cells around them, so a count
    // that met each of them twice, as a hook run inside a check micromark throws away would,
    // passes the weight of these.
    "a  \nb  \nc  \nd\n",
    "a\\\nb\\\nc\\\nd\n",
    "| a |\n| - |\n| b |\n| b |\n| b |\n| b |\n",
    "| a |\n| - |\n| b |\n|\nc |\n",
  ];
  let weighed = 0;
  for (const markdown of texts) {
    const measured = read(markdown, Number.MAX_SAFE_INTEGER);
    if (!("elements" in measured) || measured.elements === undefined) continue;
    weighed += 1;
    expect({ markdown, answer: read(markdown, measured.elements) }).toEqual({
      markdown,
      answer: measured,
    });
  }
  expect(weighed).toBeGreaterThan(200);
});

test("the server's bytes ahead of the caller's markdown count nothing while the parse reads", () => {
  const server = "- a\n".repeat(100);
  expect(read(`${server}\n# b\n`, 4, server.length)).toHaveProperty("doc");
  expect(refusal(read(`${server}\n# b\n`, 4)).kind).toBe("elements");
});

// The parse drops the one U+FEFF a text starts with before it counts its places, so the server's
// bytes ahead of the caller's markdown hold that mark, and behind it the read counts what the
// caller wrote as it counts the same text without the mark: its guard from the same place, its
// weight from the same nodes. A host that held the parse's places to the server's bytes as they
// come would start one character late and leave the caller's heading to the server.
test("a read behind one or two byte order marks weighs the caller's markdown past the server's bytes as without them", () => {
  const server = `\n\n${"- a\n".repeat(100)}`;
  const weighed = (mark: string) => {
    const prefix = `${mark}${server}`;
    const answer = read(`${prefix}# b\n`, Number.MAX_SAFE_INTEGER, Buffer.byteLength(prefix));
    if (!("elements" in answer))
      throw new Error(`expected a weighed read: ${JSON.stringify(answer)}`);
    return { elements: answer.elements, guardNodes: answer.guardNodes };
  };
  expect(weighed("\ufeff")).toEqual(weighed(""));
  expect(weighed("\ufeff\ufeff")).toEqual(weighed(""));
});

// A stopped read names its place in the text's own bytes, past the mark the parse dropped: behind
// one mark three bytes past where the same text without it stops, and behind two at an item's
// words, the second mark being text the read counts. A host that named the parse's place as it
// comes would answer one character short, at the space before those words.
test("a stopped read behind one or two byte order marks names its place in the text's own bytes", () => {
  const markdown = `${inlineNesting}\n\n${"- a\n".repeat(1_000)}`;
  const stoppedAt = (text: string): number => {
    const detail = JSON.parse(refusal(read(text, 500)).message) as { at: number; stopped?: true };
    expect(detail.stopped).toBe(true);
    return detail.at;
  };
  expect(stoppedAt(`\ufeff${markdown}`)).toBe(stoppedAt(markdown) + 3);
  const twice = `\ufeff\ufeff${markdown}`;
  const at = stoppedAt(twice);
  expect(
    Buffer.from(twice)
      .subarray(at - 2, at + 2)
      .toString()
  ).toBe("- a\n");
});

test.each(["", "\ufeff", "\ufeff\ufeff"])(
  "a table guard behind %j names the stopped row in the text's own bytes",
  (marks) => {
    const markdown = `${marks}\n\n${tableHead}${tableRow.repeat(200)}`;
    const detail = JSON.parse(refusal(read(markdown, 16)).message) as {
      at: number;
      stopped?: boolean;
    };
    expect(detail.stopped).toBe(true);
    const bytes = Buffer.from(markdown);
    expect(bytes.subarray(detail.at - 1, detail.at + tableRow.length).toString()).toBe(
      `\n${tableRow}`
    );
  }
);

/** A strict read under one write's limit with `padding` cells left for its tables' short rows. */
function readPadding(markdown: string, padding: number, limit = 65_536): EngineAnswer {
  return host.call({
    op: "read",
    markdown,
    policy: { ...strict, elements: { remaining: 65_536, server: 0, limit, nodes: 0, padding } },
  });
}

const paddingBomb = `${"| header ".repeat(500)}|\n${"| --- ".repeat(500)}|\n${"| body |\n".repeat(500)}`;

test("a table whose padding the write refuses leaves the guard to the rest of the parse", () => {
  expect(refusal(readPadding(paddingBomb, 249_499))).toEqual({
    message: JSON.stringify({ tables: 1, cells: 249_500, written: 1_000, implied: 250_500 }),
    kind: "tablePadding",
  });
  expect(JSON.parse(refusal(readPadding(paddingBomb, 249_500)).message).stopped).toBe(true);
  const items = "- x\n".repeat(70_000);
  const stopped = refusal(readPadding(`${items}\n${paddingBomb}`, 10_000));
  expect(stopped.kind).toBe("elements");
  const detail = JSON.parse(stopped.message) as { at: number; stopped?: boolean };
  expect(detail.stopped).toBe(true);
  expect(detail.at).toBeLessThan(items.length);
});

test.each(["| x |", "x", "|", "||", "x | y", "| x || z |", "| x\\|y |", "| x | y |  "])(
  "a table guard pads each row by the cells its tree holds: %j",
  (row) => {
    const markdown = `${"| a ".repeat(40)}|\n${"| - ".repeat(40)}|\n${`${row}\n`.repeat(400)}`;
    const whole = read(markdown);
    if (!("doc" in whole)) throw new Error(JSON.stringify(whole));
    const rows = (whole.doc as { content: { content: { content?: unknown[] }[] }[] }).content[0]
      ?.content;
    expect(rows?.length).toBe(401);
    const padding = (rows ?? []).reduce((sum, each) => sum + 40 - (each.content?.length ?? 0), 0);
    const refused = refusal(readPadding(markdown, padding - 1, 6_000));
    expect(refused.kind).toBe("tablePadding");
    expect(JSON.parse(refused.message).cells).toBe(padding);
    expect(JSON.parse(refusal(readPadding(markdown, padding, 6_000)).message).stopped).toBe(true);
  }
);

test.each([
  ["inline nesting before a list", () => `${inlineNesting}\n\n${"- a\n".repeat(70_000)}`, 65_538],
  ["inline nesting after a list", () => `${"- a\n".repeat(70_000)}\n\n${inlineNesting}`, 65_536],
  ["block nesting after a list", () => `${"- a\n".repeat(70_000)}\n${blockNesting}`, 65_536],
  ["typed nesting after a list", () => `${"- a\n".repeat(70_000)}\n${typedNesting}`, 65_536],
  ["524288 plain lines", () => "a\n".repeat(1 << 19), 131_073],
  ["70000 plain lines", () => "a\n".repeat(70_000), 61_074],
  [
    "a 1 MiB two-column table",
    () => `${tableHead}${tableRow.repeat(Math.floor(mebibyte / 10) + 1)}`.slice(0, mebibyte),
    13_109,
  ],
  ["a table a blank line closes", () => `${tableHead}${tableRow.repeat(70_000)}\nend\n`, 30_537],
  ["a table a heading closes", () => `${tableHead}${tableRow.repeat(70_000)}# end\n`, 30_536],
] as const)("a strict read keeps the parser guard's line for %s", (_shape, markdown, line) => {
  const source = markdown();
  const stopped = refusal(read(source, 65_536));
  expect(stopped.kind).toBe("elements");
  const detail = JSON.parse(stopped.message) as { at: number; stopped?: boolean };
  expect(detail.stopped).toBe(true);
  expect(source.slice(0, detail.at).split("\n").length).toBe(line);
});

test("a strict guard counts label markers before successful label resolution", () => {
  const stopped = refusal(read("[a](b)", 1));
  expect(stopped.kind).toBe("elements");
  expect(JSON.parse(stopped.message).stopped).toBe(true);
});

test("a strict guard counts each mark made by attention resolution", () => {
  const stopped = refusal(read("*a* ".repeat(300), 650));
  expect(stopped.kind).toBe("elements");
  expect(JSON.parse(stopped.message).stopped).toBe(true);
});

test("a strict guard holds the nodes a write's reads counted against twice its limit", () => {
  const items = "- a\n".repeat(100);
  const call = (remaining: number, nodes: number): EngineAnswer =>
    host.call({
      op: "read",
      markdown: items,
      policy: {
        ...strict,
        elements: { remaining, server: 0, limit: 65_536, nodes, padding: 10_000 },
      },
    });
  const first = call(65_536, 0);
  const counted = "guardNodes" in first && first.guardNodes !== undefined ? first.guardNodes : 0;
  expect(counted).toBeGreaterThan(0);
  expect(call(65_536, 2 * 65_536 - counted)).toHaveProperty("doc");
  expect(JSON.parse(refusal(call(65_536, 2 * 65_536 - counted + 1)).message).stopped).toBe(true);
  // Ten elements left of the write's limit leave the guard to the write's nodes: the read weighs
  // the whole tree and names where its weight passes what is left.
  expect(JSON.parse(refusal(call(10, 0)).message).stopped).toBeUndefined();
});

test("an inline stop refuses inline nesting only in the text read before it", () => {
  const delimiters = ")_".repeat(70_000);
  expect(refusal(read(`${inlineNesting}\n\n${delimiters}`, 65_536)).kind).toBe("inlineNesting");
  for (const markdown of [`${delimiters}${inlineNesting}`, `${delimiters}\n${inlineNesting}`]) {
    const stopped = refusal(read(markdown, 65_536));
    expect(stopped.kind).toBe("elements");
    expect(JSON.parse(stopped.message).stopped).toBe(true);
  }
  // Unmatched openers make a nesting read necessary without building a mark before the stop.
  const possible = refusal(read(`${"*a ".repeat(101)}${delimiters}${inlineNesting}`, 1_000));
  expect(possible.kind).toBe("elements");
  expect(JSON.parse(possible.message).stopped).toBe(true);
});

test("an inline stop still refuses deeply nested marks, images and single-star runs", () => {
  const huge = `${"**".repeat(262_140)}x${"**".repeat(262_140)}`;
  expect(refusal(read(huge, 65_536)).kind).toBe("inlineNesting");
  const images = `${"![".repeat(101)}a${"](u)".repeat(101)}${")_".repeat(70_000)}`;
  expect(refusal(read(images, 65_536)).kind).toBe("inlineNesting");
  const singleStars = `${"*a ".repeat(101)}x${" a*".repeat(101)}\n\n${")_".repeat(70_000)}`;
  expect(refusal(read(singleStars, 65_536)).kind).toBe("inlineNesting");
  // A closer counts toward nesting only while a run of its own kind is open, so each kind's nesting
  // before a stop in its own paragraph is still refused. The filler's runs only close, so they open
  // no run of any kind and only the nesting's own runs can make the nesting read.
  const closers = "a* ".repeat(70_000);
  expect(JSON.parse(refusal(read(closers, 65_536)).message).stopped).toBe(true);
  for (const nesting of [
    inlineNesting,
    `${"__".repeat(101)}x${"__".repeat(101)}`,
    `${"~~a ".repeat(101)}x${" a~~".repeat(101)}`,
    `${"~a ".repeat(101)}x${" a~".repeat(101)}`,
  ]) {
    expect(refusal(read(nesting)).kind).toBe("inlineNesting");
    expect(refusal(read(`${nesting} ${closers}`, 65_536)).kind).toBe("inlineNesting");
  }
});

test.each([
  ["six-star runs", "******a ".repeat(34), " a******".repeat(34)],
  ["six-underscore runs", "______a ".repeat(34), " a______".repeat(34)],
  ["three-star and underscore runs", "***a _a ".repeat(34), " a_ a***".repeat(34)],
] as const)("an inline stop counts every mark long %s can make", (_name, opening, closing) => {
  const nesting = `${opening}x${closing}`;
  expect(refusal(read(nesting)).kind).toBe("inlineNesting");
  const filler = "a* ".repeat(70_000);
  expect(JSON.parse(refusal(read(filler, 65_536)).message).stopped).toBe(true);
  expect(refusal(read(`${nesting} ${filler}`, 65_536)).kind).toBe("inlineNesting");
});

test("an inline stop reads its text again only where runs of one kind can open and close past the bound", () => {
  // The tilde before the label is open when each closing tilde inside it comes, so a closer could
  // close it; but the label opens 40,000 runs of two tildes and nothing closes one, so nothing
  // nests deeper than a few marks in the text read before the stop. The final read of a textblock
  // calls the guard with neither a resolved label nor a streaming cut, so it counts the reads of
  // the stopped text to its end.
  const hooks = elementCountExtension.elementGuard.null;
  const guard = hooks[0];
  if (guard === undefined) throw new Error("the element guard has no hook");
  let finalReads = 0;
  hooks[0] = (events, context, labelResolved, streaming) => {
    if (labelResolved !== true && streaming !== true) finalReads++;
    return guard(events, context, labelResolved, streaming);
  };
  try {
    const units = 40_000;
    const markdown = `~a [${"~~a ".repeat(units)}${"a~ ".repeat(units)}](u)`;
    const stopped = refusal(read(markdown, 65_536));
    expect(stopped.kind).toBe("elements");
    expect(JSON.parse(stopped.message).stopped).toBe(true);
    expect(finalReads).toBe(0);
  } finally {
    hooks[0] = guard;
  }
});

test("an inline stop stops tokenizing an over-limit paragraph before reading its tail", () => {
  const hooks = elementCountExtension.elementGuard.null;
  const guard = hooks[0];
  if (guard === undefined) throw new Error("the element guard has no hook");
  let reached = 0;
  hooks[0] = (events, context, labelResolved, streaming) => {
    reached = Math.max(reached, context.now().offset);
    return guard(events, context, labelResolved, streaming);
  };
  try {
    const stopped = refusal(read(")_".repeat(524_288), 1_000));
    expect(stopped.kind).toBe("elements");
    expect(JSON.parse(stopped.message)).toEqual({ at: 2_000, stopped: true });
  } finally {
    hooks[0] = guard;
  }
  // A streaming guard sees a batch past the stop, not the end of the 1 MiB paragraph.
  expect(reached).toBeLessThan(2_000 + 16_384);
});
