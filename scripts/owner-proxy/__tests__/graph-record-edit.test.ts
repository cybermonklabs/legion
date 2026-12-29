import { expect, test } from "bun:test";
import { editRecord, RecordEditError } from "../graph/record-edit.ts";
import {
  CRLF_RECORD,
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
