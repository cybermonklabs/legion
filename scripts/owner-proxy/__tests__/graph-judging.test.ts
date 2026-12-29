import { expect, test } from "bun:test";
import type { GraphEntry } from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import {
  promptOf,
  reversalFault,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/judging.ts";
import { printable } from "../../../skills/owner-proxy/scripts/kinds/graph-items/print.ts";
import { CLOSE, entry, NOW, recordText } from "./fixtures/graph-kind.ts";

const PARTS = { reference: "REFERENCE-MARKER\n\n", packet: "PACKET-MARKER", now: NOW };

function between(round: 1 | 2, mode: "shadow" | "decide"): string {
  const prompt = promptOf({ ...PARTS, round, mode });
  expect(prompt.startsWith("REFERENCE-MARKER\n")).toBe(true);
  expect(prompt.endsWith("\nPACKET-MARKER")).toBe(true);
  return prompt.slice("REFERENCE-MARKER".length, -"PACKET-MARKER".length);
}

test("the prompt puts the reference first and the packet last, with the time between them", () => {
  expect(between(1, "shadow")).toContain(NOW.toISOString());
  expect(between(2, "decide")).toContain(NOW.toISOString());
});

test("the round and the mode each change the lines between the reference and the packet", () => {
  const lines = [between(1, "shadow"), between(2, "shadow"), between(1, "decide")];
  expect(new Set([...lines, between(2, "decide")]).size).toBe(4);
});

const ACT = entry({ id: "e1", state: "final", ...CLOSE } as Partial<GraphEntry>);
const LINE = `Reversed at the owner's word: owner proxy entry ${ACT.id}`;

test.each([
  ["its body holds the line", `\n${LINE}\n`, "", null],
  ["its body holds the line as a list item", `\n- ${LINE}\n`, "", null],
  ["its body has no such line", "\nThe owner wrote again.\n", "", "no line"],
  [
    "its line names another entry",
    "\nReversed at the owner's word: owner proxy entry e2\n",
    "",
    "no line",
  ],
  ["its line names an entry whose id starts with that one", `\n${LINE}0\n`, "", "no line"],
  ["its line has text after it", `\n${LINE} once Ada signs\n`, "", "no line"],
  ["its line has text before it", `\nNot yet. ${LINE}\n`, "", "no line"],
  ["its line is only in the frontmatter", "\nThe owner wrote again.\n", `${LINE}\n`, "no line"],
] as [string, string, string, string | null][])(
  "a reversal stands only when the record says so: %s",
  (_name, body, front, expected) => {
    const fault = reversalFault(ACT, recordText("questions/a.md", body, front));
    if (expected === null) expect(fault).toBeNull();
    else expect(fault).toContain(expected);
  }
);

test("a reversal of an item with no act in the log does not stand", () => {
  expect(reversalFault(undefined, recordText("questions/a.md", `\n${LINE}\n`))).toContain(
    "the log holds no act of this item"
  );
});

test("a printed line loses each control character but tab and line feed", () => {
  const text = "Settled.\u001b[2J\u001b]0;owned\u0007 Done.\u009b31m\tkept\nkept";
  const printed = printable(text);
  const control = (c: string) => {
    const code = c.charCodeAt(0);
    return (code < 0x20 && code !== 0x09 && code !== 0x0a) || (code >= 0x7f && code <= 0x9f);
  };
  expect([...printed].filter(control)).toEqual([]);
  expect([...text].filter(control)).toHaveLength(4);
  expect(printed).toBe("Settled.[2J]0;owned Done.31m\tkept\nkept");
});

test("a printed line loses each bidirectional format character and keeps the text around it", () => {
  const bidi = [
    "\u061c",
    "\u200e",
    "\u200f",
    "\u202a",
    "\u202b",
    "\u202c",
    "\u202d",
    "\u202e",
    "\u2066",
    "\u2067",
    "\u2068",
    "\u2069",
  ];
  const text = `Settled\t${bidi.join("x")} by\nthe owner.`;
  const printed = printable(text);
  expect(bidi.filter((c) => printed.includes(c))).toEqual([]);
  expect(bidi.filter((c) => text.includes(c))).toEqual(bidi);
  expect(printed).toBe("Settled\txxxxxxxxxxx by\nthe owner.");
});
