import { expect, test } from "bun:test";
import {
  editRecord,
  RecordEditError,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/record-edit.ts";
import {
  CRLF_RECORD,
  FLAT_LIST_RECORD,
  FLOW_RECORD,
  front,
  RECORD,
  SINGLE_QUOTE_RECORD,
  TWO_STATUS_LINES,
} from "./fixtures/graph-cli.ts";

test("editRecord keeps every other key", () => {
  const out = editRecord(RECORD, {
    status: "completed",
    addTrackedBy: ["https://dispatch.example/issues/ACME-7"],
    note: "Closed by the owner's proxy: the pull request merged.",
  });
  const [a, b] = [front(RECORD), front(out)];
  expect({ ...b, status: a.status, tracked_by: a.tracked_by } as Record<string, unknown>).toEqual(
    a
  );
  expect(b.status).toBe("completed");
  expect(b.tracked_by).toEqual([
    ...(a.tracked_by as string[]),
    "https://dispatch.example/issues/ACME-7",
  ]);
  expect(out.endsWith("Closed by the owner's proxy: the pull request merged.\n")).toBe(true);
});

test("a flow tracked_by list becomes a block list with the new URL", () => {
  expect(
    front(editRecord(FLOW_RECORD, { addTrackedBy: ["https://x.example/2"] })).tracked_by
  ).toEqual(["https://x.example/1", "https://x.example/2"]);
});

test("a quote is added under quotes and the single claim stays", () => {
  const b = front(
    editRecord(SINGLE_QUOTE_RECORD, {
      addQuote: { source: "https://github.com/acme/app/pull/4", quote: "merged", tier: 3 },
    })
  );
  expect(b.quote).toBe(front(SINGLE_QUOTE_RECORD).quote);
  expect(b.quotes).toEqual([
    { source: "https://github.com/acme/app/pull/4", quote: "merged", tier: 3 },
  ]);
});

test("a record with no tracked_by key gains one", () => {
  const out = editRecord(SINGLE_QUOTE_RECORD, { addTrackedBy: ["https://x.example/9"] });
  expect(front(out).tracked_by).toEqual(["https://x.example/9"]);
  expect(out.endsWith("Body.\n")).toBe(true);
});

test("a URL already tracked is not added twice, and the text stays as it was", () => {
  expect(editRecord(RECORD, { addTrackedBy: ["https://dispatch.example/issues/ACME-3"] })).toBe(
    RECORD
  );
});

test("removeTrackedBy takes the URL out again", () => {
  const added = editRecord(RECORD, { addTrackedBy: ["https://x.example/3"] });
  expect(front(editRecord(added, { removeTrackedBy: ["https://x.example/3"] }))).toEqual(
    front(RECORD)
  );
});

test("a CRLF record keeps CRLF", () =>
  expect(editRecord(CRLF_RECORD, { status: "closed" }).includes("\r\nstatus: closed\r\n")).toBe(
    true
  ));

test("editRecord refuses a frontmatter it cannot edit by text", () => {
  expect(() => editRecord(TWO_STATUS_LINES, { status: "closed" })).toThrow(RecordEditError);
});

test("editRecord refuses a text with no frontmatter", () => {
  expect(() => editRecord("no frontmatter here\n", { status: "closed" })).toThrow(RecordEditError);
});

test("editRecord refuses a status change on a record that has no status line", () => {
  const text = "---\ntype: question\n---\n\nBody.\n";
  expect(() => editRecord(text, { status: "closed" })).toThrow(RecordEditError);
});

test("the removal of a record's only link leaves an empty list, so the reverse of a write holds", () => {
  const added = editRecord(SINGLE_QUOTE_RECORD, { addTrackedBy: ["https://x.example/9"] });
  expect(front(editRecord(added, { removeTrackedBy: ["https://x.example/9"] })).tracked_by).toEqual(
    []
  );
});

test("a removal of a URL the record does not track leaves the text as it was", () => {
  expect(editRecord(SINGLE_QUOTE_RECORD, { removeTrackedBy: ["https://x.example/9"] })).toBe(
    SINGLE_QUOTE_RECORD
  );
});

test("a block list indented by no space takes its new item at the indent it uses", () => {
  const linked = editRecord(FLAT_LIST_RECORD, { addTrackedBy: ["https://x.example/2"] });
  expect(front(linked).tracked_by).toEqual(["https://x.example/1", "https://x.example/2"]);
  const quoted = editRecord(FLAT_LIST_RECORD, {
    addQuote: { source: "slack:C1/2", quote: "Yes.", tier: 2 },
  });
  expect(front(quoted).quotes).toEqual([
    { quote: "Can you decide?", source: "slack:C1/1", tier: 1 },
    { quote: "Yes.", source: "slack:C1/2", tier: 2 },
  ]);
});

test("the same URL given twice is tracked once", () => {
  const url = "https://x.example/9";
  expect(front(editRecord(SINGLE_QUOTE_RECORD, { addTrackedBy: [url, url] })).tracked_by).toEqual([
    url,
  ]);
});

test("a body that holds --- lines of its own is kept whole", () => {
  const text = "---\ntype: question\nstatus: open\n---\n\nBody.\n\n---\n\nMore body.\n";
  const out = editRecord(text, { status: "closed" });
  expect(out).toBe("---\ntype: question\nstatus: closed\n---\n\nBody.\n\n---\n\nMore body.\n");
});

test("a list with a blank line between its items takes an add and a removal", () => {
  const text =
    '---\ntype: decision\nstatus: open\ntracked_by:\n\n  - "https://x.example/1"\n\n  - "https://x.example/2"\n---\n\nBody.\n';
  expect(front(editRecord(text, { addTrackedBy: ["https://x.example/3"] })).tracked_by).toEqual([
    "https://x.example/1",
    "https://x.example/2",
    "https://x.example/3",
  ]);
  const removed = editRecord(text, { removeTrackedBy: ["https://x.example/1"] });
  expect(front(removed).tracked_by).toEqual(["https://x.example/2"]);
});
