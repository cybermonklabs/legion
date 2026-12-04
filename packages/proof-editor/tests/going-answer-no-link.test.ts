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
 * `packages/envoy/going/filter_golden_test.go`), and this file parses each answer with the plugin
 * list `src/lib-headless.ts` parses a body with and fails on a `link`, an `image` or an `html`
 * node in the tree.
 *
 * The tree, not HTML: the app never renders markdown to HTML. `createHeadlessProof` hands the
 * parsed mdast tree to Milkdown's `ParserState`, and no rehype package is installed here, so a
 * test that compiled HTML would assert on a pipeline no reader runs.
 *
 * That list is `src/lib-headless.ts`'s exported `APP_PARSE_PLUGINS`, which its `buildParser`
 * builds every parser from, and this file parses with that export itself, so no copy of the list
 * stands here to drift from the app's.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { unified } from "unified";
import { remarkSoftBreakAsSpace } from "../src/dispatch-soft-breaks.js";
import { APP_PARSE_PLUGINS } from "../src/lib-headless.js";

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

interface TreeNode {
  type: string;
  url?: string;
  value?: string;
  children?: TreeNode[];
}

/**
 * The node types a reader follows or a page fetches: a link, an image, and raw HTML, which
 * carries either. Everything else is text to a reader.
 */
const LINKING: Record<string, true> = { link: true, image: true, html: true };

/**
 * The app's parse chain up to the soft-break policy (`APP_PARSE_PLUGINS`), then the document
 * default, `'space'`: a single newline inside a paragraph is a space. The live view's `'line'`
 * policy differs only in what it makes of that newline, which links nothing.
 *
 * Three plugins of that list read HTML rather than links: `remarkStrictHtmlFlow` ends a block of
 * HTML where the browser editor's own grammar ends it, `remarkRawHtmlAsText` is the body policy's
 * step (`rawHtml: 'text'`, which drops HTML comments and leaves other raw HTML as text, and which
 * `buildParser` leaves out of a document's parse), and `remarkHtmlBlockParagraphs` turns a block
 * of HTML into a paragraph holding the same text, which the schema has a node for. All three are
 * in the parse here, because a tag is one of the three things a reader can follow (`LINKING`) and
 * this file is the ground truth of what the app's parse makes of a body. The two `buildParser`
 * installs after the policy (`remarkTypedBlocks` with `remarkUnfitTypedBlocks`, or
 * `remarkReadOnlyDirectives`) shape typed blocks against a block schema and a ProseMirror schema;
 * they make no link, and they need an engine, so the parse here ends at the policy.
 */
const answerParser = unified().use(APP_PARSE_PLUGINS).use(remarkSoftBreakAsSpace);

/** The renderer this file is the ground truth of, named from the `remark-gfm` the install
 *  resolved and not from the range `package.json` pins (`^4.0.1`), which names no one version:
 *  a failure here names the renderer that actually read the probe. */
const rendererManifest = JSON.parse(
  readFileSync(join(import.meta.dir, "../node_modules/remark-gfm/package.json"), "utf8")
) as { version: string };
const renderer = `remark-gfm ${rendererManifest.version}`;

const fixturePath = join(import.meta.dir, "../../envoy/going/testdata/filtered-answers.json");
const fixture = JSON.parse(readFileSync(fixturePath, "utf8")) as FilteredAnswers;

/** Every link, image and raw tag the parse of `markdown` holds, each named with its target. The
 *  markdown is the run's file, as the app's parser hands it over: `remarkKeepAddressesWhole`
 *  reads each link's opener from it. */
function linkingNodes(markdown: string): string[] {
  const tree = answerParser.runSync(answerParser.parse(markdown), markdown) as TreeNode;
  const found: string[] = [];
  const walk = (node: TreeNode): void => {
    if (LINKING[node.type]) found.push(`${node.type}:${node.url ?? node.value ?? ""}`);
    for (const child of node.children ?? []) walk(child);
  };
  walk(tree);
  return found;
}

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
