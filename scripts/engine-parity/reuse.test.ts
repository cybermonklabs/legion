import { expect, test } from "bun:test";
import { computationKey } from "./reuse.ts";

test("identical text and caller context have one stable computation key", () => {
  expect(computationKey("production:comment", "same")).toBe(
    computationKey("production:comment", "same")
  );
  expect(computationKey("production:comment", "same")).not.toBe(
    computationKey("production:comment", "changed")
  );
});

test("the document and item callers never share a text's result", () => {
  const sources = [
    "production:document-latest",
    "production:comment",
    "production:ask",
    "production:priority-description",
  ];
  expect(new Set(sources.map((source) => computationKey(source, "same"))).size).toBe(4);
});

test("only callers with the same policy share their key", () => {
  expect(computationKey("production:document-latest", "same")).toBe(
    computationKey("production:document-approved", "same")
  );
  for (const source of ["production:reply", "production:message"]) {
    expect(computationKey("production:comment", "same")).toBe(computationKey(source, "same"));
  }
});

test("the comparison identity retains the complete SHA-256 digest", () => {
  expect(computationKey("production:comment", "same")).toMatch(/^[0-9a-f]{64}$/);
});
