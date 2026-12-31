import { expect, test } from "bun:test";
import { dispatchCreateKey } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import {
  type Occurrence,
  planNotice,
  withReportDocumentByteLimit,
  withReportDocumentItemLimit,
  withReportNoticeItemLimit,
} from "../../../skills/owner-proxy/scripts/lib/report-notice.ts";

const destination = "dispatch://REPORTS-8";
const config = {
  owner: { email: "owner@example.org", github: "owner" },
  ledger: "dispatch://LEDGER",
  report_to: destination,
};
const at = "2026-12-30T09:00:00.000Z";
const items = Array.from({ length: 18 }, (_, index) => `dispatch://ITEM-${index + 1}`);
const batch = items.map(
  (item, index): Occurrence => ({
    id: `observation-${index}`,
    cause: "outage",
    source: "questions",
    notice: "recovered",
    at,
    failure: { type: "missed_event", kind: "questions", at, item, message: "A missed item." },
  })
);

function plannedUnder(byteLimit: number) {
  return withReportNoticeItemLimit(5, () =>
    withReportDocumentByteLimit(byteLimit, () =>
      planNotice(config, destination, dispatchCreateKey("index-fixture"), batch, false, [])
    )
  );
}

const countedLink =
  /^\[Part \d+ \((\d+) items?\)\]\(dispatch:\/\/REPORTS-8\/artifact\/([a-z0-9-]+)@v1\)$/gm;

function itemReferences(content: string): string[] {
  return content.match(/dispatch:\/\/ITEM-\d+\b/g) ?? [];
}

test("the native entry links all bounded parts and records each item count", () => {
  const byteLimit = 800;
  const { fullList } = plannedUnder(byteLimit);
  if (!fullList || typeof fullList === "string" || !fullList.parts)
    throw new Error("Expected a native entry with multiple full-list parts");
  const links = [...fullList.content.matchAll(countedLink)];
  expect(links.length).toBeGreaterThan(1);
  expect(links.map((link) => link[2])).toEqual(fullList.parts.map(({ slug }) => slug));
  expect(fullList.content.trimEnd().split("\n\n").slice(1)).toEqual(links.map((link) => link[0]));
  const observed = fullList.parts.flatMap(({ content }, index) => {
    expect(Buffer.byteLength(content, "utf8")).toBeLessThanOrEqual(byteLimit);
    const references = itemReferences(content);
    expect(Number(links[index]?.[1])).toBe(references.length);
    return references;
  });
  expect(observed).toEqual(items);
});

test("the item cap splits an 18-item source recovery into parts of eight, eight, and two", () => {
  const { body, fullList } = planNotice(
    { ...config, report_notice_items: 5, report_part_items: 8 },
    destination,
    dispatchCreateKey("configured-index"),
    batch,
    false,
    []
  );
  expect(itemReferences(body)).toEqual(items.slice(0, 5));
  if (!fullList || typeof fullList === "string" || !fullList.parts)
    throw new Error("Expected a native entry with multiple full-list parts");
  const links = [...fullList.content.matchAll(countedLink)];
  expect(links.map((link) => Number(link[1]))).toEqual([8, 8, 2]);
  expect(links.map((link) => link[2])).toEqual(fullList.parts.map(({ slug }) => slug));
  const observed = fullList.parts.map(({ content }) => itemReferences(content));
  expect(observed).toEqual([items.slice(0, 8), items.slice(8, 16), items.slice(16)]);
});

test("large sets of part links remain readable through bounded index pages", () => {
  const byteLimit = 420;
  const { fullList } = withReportDocumentItemLimit(1, () => plannedUnder(byteLimit));
  if (!fullList || typeof fullList === "string" || !fullList.parts)
    throw new Error("Expected a native entry with multiple full-list parts");
  const documents = new Map(fullList.parts.map(({ slug, content }) => [slug, content]));
  let index = fullList.content;
  const seen = new Set<string>();
  const observed: string[] = [];
  for (;;) {
    expect(Buffer.byteLength(index, "utf8")).toBeLessThanOrEqual(byteLimit);
    for (const [, count, slug] of index.matchAll(countedLink)) {
      const part = documents.get(slug);
      if (!part || seen.has(slug)) throw new Error(`Missing or repeated part ${slug}`);
      seen.add(slug);
      const references = itemReferences(part);
      expect(Number(count)).toBe(references.length);
      expect(Buffer.byteLength(part, "utf8")).toBeLessThanOrEqual(byteLimit);
      observed.push(...references);
    }
    const next = index.match(
      /^\[More parts\]\(dispatch:\/\/REPORTS-8\/artifact\/([a-z0-9-]+)@v1\)$/m
    );
    if (!next) break;
    const slug = next[1];
    const page = documents.get(slug);
    if (!page || seen.has(slug)) throw new Error(`Missing or repeated index page ${slug}`);
    seen.add(slug);
    index = page;
  }
  expect(documents.size).toBeGreaterThan(items.length);
  expect(seen.size).toBe(documents.size);
  expect(observed).toEqual(items);
});

test("the notice and its parts count a repeated item once while retaining each failure", () => {
  const [first, second] = batch;
  const repeated = {
    ...first,
    id: "same-item-late",
    cause: "deadline",
    failure: { ...first.failure, type: "verdict_late", message: "Its verdict is overdue." },
  };
  const { body, fullList } = withReportNoticeItemLimit(1, () =>
    withReportDocumentItemLimit(1, () =>
      planNotice(
        config,
        destination,
        dispatchCreateKey("duplicate-item"),
        [first, repeated, second],
        true,
        []
      )
    )
  );
  expect(body).toContain("2 causes, 2 items.");
  if (!fullList || typeof fullList === "string" || !fullList.parts)
    throw new Error("Expected the report's two item parts");
  expect([...fullList.content.matchAll(countedLink)].map((link) => Number(link[1]))).toEqual([
    1, 1,
  ]);
  expect(fullList.parts.map(({ content }) => itemReferences(content))).toEqual([
    [items[0]],
    [items[1]],
  ]);
  expect(fullList.parts[0]?.content).toContain("A missed item.");
  expect(fullList.parts[0]?.content).toContain("Its verdict is overdue.");
});

test("a source-only cause does not use a slot in the item preview", () => {
  const [first, second] = batch;
  const unreadable = {
    ...first,
    id: "source-read",
    cause: "read",
    failure: { ...first.failure, type: "source_unreadable", item: undefined },
  };
  const { body } = withReportNoticeItemLimit(1, () =>
    planNotice(
      config,
      destination,
      dispatchCreateKey("source-only"),
      [unreadable, first, second],
      true,
      []
    )
  );
  expect(body).toContain("source_unreadable");
  expect(itemReferences(body)).toEqual([items[0]]);
});

test("the first part of a large single-item report records its item and timestamp together", () => {
  const first = batch[0];
  const large = { ...first, failure: { ...first.failure, message: "x".repeat(32_000) } };
  const { fullList } = withReportDocumentByteLimit(512, () =>
    planNotice(config, destination, dispatchCreateKey("large-single-item"), [large], false, [])
  );
  if (!fullList || typeof fullList === "string" || !fullList.parts)
    throw new Error("Expected a multipart report");
  expect(fullList.parts[0]?.content).toContain(`${at} (questions ${items[0]})`);
});

test("an impossible notice unit limit reports that it cannot fit the required link", () => {
  const file = "file:/fixture/reports.jsonl";
  expect(() =>
    planNotice(
      { ...config, report_to: file, report_notice_units: 1 },
      file,
      dispatchCreateKey("tiny-notice"),
      batch,
      false,
      []
    )
  ).toThrow(/report_notice_units.*count and full-list link/);
});
