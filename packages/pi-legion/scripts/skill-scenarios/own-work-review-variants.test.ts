import { expect, it } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { recordedSuggestionPatch, reviewerVariant } from "./own-work-review-variants";
import { at, example, FixtureSources, head, later, reviewerCase } from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import { repository } from "./own-work-search-model";
import { encodeCase } from "./own-work-search-record";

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

/** Example 12 whose first finding suggests a new line 2 of `src/one.ts`; where `rewritten`, that
 * comment was rewritten after its review was submitted. */
class SuggestedFix extends FixtureSources {
  constructor(
    dir: string,
    private readonly rewritten: boolean
  ) {
    super(dir, [example(12)]);
  }

  override async command(argv: string[]) {
    const [first, second] = example(12).comments;
    if (!first || !second) throw new Error("Expected two findings");
    const suggestion = { ...first, side: "RIGHT", body: "```suggestion\nline two, fixed\n```" };
    if (argv.includes(`id=${suggestion.node_id}`)) {
      const nodes = [
        { editedAt: suggestion.created_at, diff: suggestion.body },
        { editedAt: later, diff: "Rewritten later" },
      ];
      return JSON.stringify([{ data: { node: { userContentEdits: { nodes } } } }]);
    }
    const read = argv.at(-1)?.replace(`repos/${repository}/`, "");
    if (read === "pulls/12/comments?per_page=100") {
      const now = this.rewritten
        ? { ...suggestion, body: "Rewritten later", updated_at: later }
        : suggestion;
      return JSON.stringify([[now, second]]);
    }
    if (read === `contents/src/one.ts?ref=${head}`) {
      const content = Buffer.from("line one\nline two\nline three\n").toString("base64");
      return JSON.stringify({ type: "file", encoding: "base64", content });
    }
    return super.command(argv);
  }
}

it("a suggestion variant matches each finding with its comment as it read when the review was submitted", async () => {
  const dirs = await Promise.all(
    ["case", "first", "second"].map((name) =>
      mkdtemp(path.join(tmpdir(), `own-work-suggestion-${name}.`))
    )
  );
  try {
    const original = await reviewerCase(new SuggestedFix(dirs[0] ?? "", false));
    if (!original) throw new Error("Expected a rebuilt case");
    const unavailable: string[] = [];
    const [first, second] = await Promise.all(
      [false, true].map((rewritten, i) =>
        reviewerVariant(
          new SearchIndex(new SuggestedFix(dirs[i + 1] ?? "", rewritten)),
          original,
          { "own-work-2": 1 },
          (message) => unavailable.push(message)
        )
      )
    );
    expect(unavailable).toEqual([]);
    if (!first || !second) throw new Error("Expected both variants");
    expect(second.kase.patch).toContain("-line two\n+line two, fixed\n");
    expect(encodeCase(second.kase).bytes).toBe(encodeCase(first.kase).bytes);
    expect(second.change).toBe(first.change);
  } finally {
    await Promise.all(dirs.map((dir) => rm(dir, { recursive: true })));
  }
});
