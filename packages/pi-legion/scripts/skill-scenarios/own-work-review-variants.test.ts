import { expect, it } from "bun:test";
import { recordedSuggestionPatch } from "./own-work-review-variants";
import { at, head } from "./own-work-search-fixtures";

it("records a one-file patch for exactly the original suggestion range", () => {
  const source = "before\nold line\nanother old line\nafter\n";
  const patch = recordedSuggestionPatch(source, "src/part.ts", 2, 3, "replacement", head, at);
  expect(patch).toContain(`From ${head} Mon Sep 17 00:00:00 2001`);
  expect(patch).toContain(
    "diff --git a/src/part.ts b/src/part.ts\n--- a/src/part.ts\n+++ b/src/part.ts\n@@ -1,4 +1,3 @@\n before\n-old line\n-another old line\n+replacement\n after\n"
  );
  expect(
    recordedSuggestionPatch(source, "../part.ts", 2, 3, "replacement", head, at)
  ).toBeUndefined();
  expect(
    recordedSuggestionPatch(source, "src/part.ts", 2, 6, "replacement", head, at)
  ).toBeUndefined();
  expect(
    recordedSuggestionPatch(source, "src/part.ts", 2, 3, "old line\nanother old line", head, at)
  ).toBeUndefined();
});
