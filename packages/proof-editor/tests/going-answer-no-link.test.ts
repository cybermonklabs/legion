/**
 * The ground truth for Dispatch's answer filter (`packages/envoy/going/filter.go`), which clears
 * a model's text so no link the server did not give the model reaches a reader.
 *
 * The Go suite asserts the exact text of each probe and one list of marks no answer may decode to
 * (`noAutolink` in `filter_test.go`). A list names the forms it already knows, and a form it does
 * not name is what slipped two rounds of review; both of those were found by parsing the filter's
 * output with the markdown engine Dispatch renders with, not by reading the Go. So the filter's
 * output for every probe of that suite is committed as a golden
 * (`packages/envoy/going/testdata/filtered-answers.json`, written by
 * `packages/envoy/going/filter_golden_test.go`), and this file parses each answer with the
 * actual headless body parser, both before and after math creation is enabled, and fails on a
 * link mark, an image or an HTML node in the tree.
 *
 * The tree, not HTML: the app never renders markdown to HTML. `createHeadlessProof` hands the
 * parsed mdast tree to Milkdown's `ParserState`, and no rehype package is installed here, so a
 * test that compiled HTML would assert on a pipeline no reader runs.
 *
 * The parsers are the engine's own, so each registers the list the engine registers,
 * `MARKDOWN_REMARK_PLUGINS` of `src/remark-plugins.ts`, and `tests/parse-order.test.ts` holds
 * that the engine's parser registers that list under every policy, a body's `rawHtml: 'text'`
 * among them.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createHeadlessProof } from "../src/lib-headless";

/** The golden the Go suite writes: every probe it holds, and what the filter emitted for it. */
interface FilteredAnswer {
  /** The name the Go suite knows the probe by, which a failure here names back. */
  probe: string;
  answer: string;
  /** The whole text of every frame the filter emitted for it: what a reader is given. */
  filtered: string;
}

interface FilteredAnswers {
  generator: string;
  answers: FilteredAnswer[];
}

/**
 * The node types a reader follows or a page fetches: a link, an image, and raw HTML, which
 * carries either. Everything else is text to a reader.
 */
const LINKING: Record<string, true> = { link: true, image: true, html: true };

const blockSchema = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
const readers = await Promise.all(
  [blockSchema.version, blockSchema.version + 1].map((version) =>
    createHeadlessProof({ readOnly: true, blockSchema: { ...blockSchema, version } })
  )
);

/** The renderer this file is the ground truth of, named from the `remark-gfm` the install
 *  resolved and not from the range `package.json` pins (`^4.0.1`), which names no one version:
 *  a failure here names the renderer that actually read the probe. */
const rendererManifest = JSON.parse(
  readFileSync(join(import.meta.dir, "../node_modules/remark-gfm/package.json"), "utf8")
) as { version: string };
const renderer = `remark-gfm ${rendererManifest.version}`;

const fixturePath = join(import.meta.dir, "../../envoy/going/testdata/filtered-answers.json");
const fixture = JSON.parse(readFileSync(fixturePath, "utf8")) as FilteredAnswers;

/** The real body policy draws raw HTML as text and joins soft breaks as spaces. */
function linkingNodes(markdown: string): string[] {
  const found: string[] = [];
  for (const reader of readers) {
    const tree = reader.parseMarkdown(markdown, "space", "text");
    tree.descendants((node) => {
      if (LINKING[node.type.name])
        found.push(`${node.type.name}:${node.attrs.src ?? node.attrs.value ?? ""}`);
      for (const mark of node.marks) {
        if (mark.type.name === "link") found.push(`link:${mark.attrs.href}`);
      }
    });
  }
  return found;
}

test("the real body parsers detect an unfiltered link and image", () => {
  expect(
    linkingNodes("[known](https://example.com/a) ![picture](https://example.com/i.png)")
  ).toEqual([
    "link:https://example.com/a",
    "image:https://example.com/i.png",
    "link:https://example.com/a",
    "image:https://example.com/i.png",
  ]);
});

test("the golden holds the Go suite's probes", () => {
  expect(fixture.answers.length).toBeGreaterThan(0);
  expect(fixture.generator).toContain("filter_golden_test.go");
});

for (const { probe, answer, filtered } of fixture.answers) {
  test(`a reader is given no link: ${probe}`, () => {
    const found = linkingNodes(filtered);
    if (found.length > 0) {
      throw new Error(
        `${renderer} reads ${found.join(", ")} out of the probe ${JSON.stringify(probe)}:\n` +
          `  the model wrote    ${JSON.stringify(answer)}\n` +
          `  the filter emitted ${JSON.stringify(filtered)}\n` +
          "Regenerate the golden with `go test ./going " +
          "-run TestTheFilteredAnswersAreWhatTheFilterEmits -update` in packages/envoy after a " +
          "filter change."
      );
    }
  });
}
