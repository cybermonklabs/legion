import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText } from "./paste";

// A person's address is `dispatch://person/<login>`, and a login is an email address, so its local
// part may hold a dot or a hyphen. remark-gfm's transform starts an email after either, which
// read `dispatch://person/john.doe@example.com` as the text `dispatch://person/john.` and a link to
// `mailto:doe@example.com`. src/whole-addresses.ts puts such a link back as text, so the address
// is one text with no link, as the server, which reads through the same engine, reads it too.
const PARAGRAPH =
  "Ask dispatch://person/john.doe@example.com and dispatch://person/person-2@example.com now.";

function texts(doc: ProseMirrorNode): { marks: string[]; text: string }[] {
  const found: { marks: string[]; text: string }[] = [];
  doc.descendants((node) => {
    if (node.isText) {
      found.push({ marks: node.marks.map((mark) => mark.type.name), text: node.text ?? "" });
    }
    return true;
  });
  return found;
}

test("the headless engine reads a person's address whose login holds a dot or a hyphen as one text with no link", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  expect(texts(parseMarkdown(`${PARAGRAPH}\n`))).toEqual([{ marks: [], text: PARAGRAPH }]);
});

test("a paste into the live editor keeps a person's address whose login holds a dot or a hyphen whole, with no link", async () => {
  await withMarksEditor("", async ({ view }) => {
    pastePlainText(view, `${PARAGRAPH}\n`);
    expect(texts(view.state.doc)).toEqual([{ marks: [], text: PARAGRAPH }]);
  });
});

test("the headless engine links an email typed straight after a link address's parenthesis", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  expect(texts(parseMarkdown("Mail \\[w](dispatch://ACME-1)me@example.com now.\n"))).toEqual([
    { marks: [], text: "Mail [w](dispatch://ACME-1)" },
    { marks: ["link"], text: "me@example.com" },
    { marks: [], text: " now." },
  ]);
});

// The `](` is shown text, the escaped bracket making no link, and the address the step keeps whole
// ends at the `)` the address rule cuts it at, so the email after it stays a mailto autolink.
test("the headless engine links an email typed straight after a person's address and its parenthesis", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("\\[a\\](dispatch://person/x)bob@example.com\n");
  expect(texts(doc)).toEqual([
    { marks: [], text: "[a](dispatch://person/x)" },
    { marks: ["link"], text: "bob@example.com" },
  ]);
  const hrefs: unknown[] = [];
  doc.descendants((node) => {
    for (const mark of node.marks) if (mark.type.name === "link") hrefs.push(mark.attrs.href);
    return true;
  });
  expect(hrefs).toEqual(["mailto:bob@example.com"]);
});

// An empty document's file holds no markdown (a VFile made of "" carries no value), and its tree
// holds nothing for the step to read, so the step lets it through: the engine reads the empty
// document, which holds no text, rather than throwing.
test("the headless engine reads an empty document", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  expect(texts(parseMarkdown(""))).toEqual([]);
});
