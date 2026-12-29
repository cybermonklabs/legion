import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  RecordTextError,
  recordFacts,
  sha256Hex,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";

const RECORD = `---
type: question
title: "Does Ada Lovelace merge acme/app#4?"
status: open
owner: unassigned
waiting_on:
  - Ada Lovelace
tracked_by:
  - "https://dispatch.example/issues/ACME-7"
quotes:
  - quote: "Can you review this?"
    source: github:acme/app#4
    tier: 1
  - quote: "Ping on the review."
    source: github:acme/app#4/comment/99
    tier: 1
  - quote: "The renewal is due."
    source: gmail:1a19c9e8eaf9ba67
    tier: 1
---

# The review of acme/app#4

See dispatch://ACME-12/spec and https://dispatch.example/issues/ACME-9, and the
Dispatch key ACME-15 in prose; UTF-8 and SHA-256 are not keys of any project.
Related: [[questions/other]].
`;

test("sha256Hex is the hex SHA-256 of the UTF-8 text", () => {
  expect(sha256Hex("é\n")).toBe(createHash("sha256").update("é\n", "utf8").digest("hex"));
});

test("recordFacts reads the frontmatter, its pointers, its GitHub items and its Dispatch keys", () => {
  const facts = recordFacts(RECORD);
  expect(facts.front).toMatchObject({
    type: "question",
    status: "open",
    waiting_on: ["Ada Lovelace"],
  });
  expect(facts.pointers).toEqual([
    "github:acme/app#4",
    "github:acme/app#4/comment/99",
    "gmail:1a19c9e8eaf9ba67",
  ]);
  expect(facts.github).toEqual(["acme/app#4"]);
  expect(facts.dispatch).toEqual(["ACME-7", "ACME-12", "ACME-9", "ACME-15", "UTF-8", "SHA-256"]);
});

test("a GitHub item and a Dispatch ask named only in the record's text are read too", () => {
  const facts = recordFacts(
    '---\ntype: question\nstatus: open\nquotes:\n  - quote: "x"\n    source: gmail:abc\n    tier: 1\n---\n\nSee https://github.com/acme/web/pull/9 and acme/app#12, and https://dispatch.example/issues/ACME-5/asks/01930000-0000-7000-8000-0000000000a1.\n'
  );
  expect(facts.github).toEqual(["acme/web#9", "acme/app#12"]);
  expect(facts.asks).toEqual(["01930000-0000-7000-8000-0000000000a1"]);
  expect(facts.pointers).toEqual(["gmail:abc"]);
});

test("a repository written in a code span before its number is a GitHub item, and a path with a number is not", () => {
  const facts = recordFacts(
    "---\ntype: question\nstatus: open\n---\n\nReview `acme/inspect_app` #153 soon; see docs/guide #2 for the steps.\n"
  );
  expect(facts.github).toEqual(["acme/inspect_app#153"]);
});

test("a single source claim with no quotes is a pointer too", () => {
  const facts = recordFacts(
    '---\ntype: commitment\nstatus: open\nsource: slack:C1/2\nquote: "x"\ntier: 2\n---\nbody\n'
  );
  expect(facts.pointers).toEqual(["slack:C1/2"]);
});

test("a GitHub URL source names its item", () => {
  const facts = recordFacts(
    "---\ntype: commitment\nstatus: open\nsource: https://github.com/acme/app/pull/12\n---\nbody\n"
  );
  expect(facts.github).toEqual(["acme/app#12"]);
  expect(facts.pointers).toEqual([]);
});

test("a text with no frontmatter is refused", () => {
  expect(() => recordFacts("no frontmatter here\n")).toThrow(RecordTextError);
});

test("CRLF line ends are read", () => {
  expect(
    recordFacts("---\r\ntype: question\r\nstatus: open\r\n---\r\nbody\r\n").front
  ).toMatchObject({
    type: "question",
    status: "open",
  });
});

test("a record ending at its closing frontmatter delimiter can be read", () => {
  expect(recordFacts("---\ntype: question\nstatus: open\n---").front).toMatchObject({
    type: "question",
    status: "open",
  });
});

test.each(["---\n[question, open]\n---\n", "---\nquotes: [\n---\n"])(
  "odd YAML is refused as a record error (vector %#)",
  (text) => {
    expect(() => recordFacts(text)).toThrow(RecordTextError);
  }
);

test.each([
  "quotes: {source: 'github:acme/app#4'}",
  "quotes: [null]",
  "quotes: [{source: 123}]",
  "tracked_by: https://github.com/acme/app/pull/4",
])("malformed citation fields are not read as no citations: %s", (field) => {
  expect(() => recordFacts(`---\ntype: question\n${field}\n---\n`)).toThrow(RecordTextError);
});
