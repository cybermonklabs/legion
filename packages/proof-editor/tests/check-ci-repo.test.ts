import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { DocumentJSON } from "../src/document-json";
import { blockIdOf } from "../src/editor/schema/block-ids";
import { createBlockIdsPlugin } from "../src/editor/schema/block-ids-plugin";
import type { BlockSchema } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { createTypedBlockCommands } from "../src/typed-block-commands";
import { withMarksEditor } from "./marks-editor";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";

const manifest = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
) as BlockSchema;

const ciRepo = manifest.types.find((type) => type.name === "check")?.attributes.ci_repo;
if (ciRepo === undefined) throw new Error("the manifest's check declares no ci_repo");

/** The manifest as an editor of the release that creates `ci_repo` reads it. */
const writer = {
  ...manifest,
  version: Math.max(manifest.version, ciRepo.creatable_since ?? 1),
} as BlockSchema;

/** The API's words for the rule (docs' `ciRepoRuleRepository`). */
const rule = "ci_repo names one GitHub repository as owner/repo";

/** Values the API refuses in `ci_repo`, each with the value its refusal names, trimmed as Go's
 *  `strings.TrimSpace` trims it. */
const refused: [string, string][] = [
  ["acme", "acme"],
  ["acme/widgets/extra", "acme/widgets/extra"],
  ["acme/..", "acme/.."],
  ["acme/a#b", "acme/a#b"],
  [" acme ", "acme"],
  ["-acme/widgets", "-acme/widgets"],
  ["acme/.git", "acme/.git"],
  [`acme/${"a".repeat(97)}.git`, `acme/${"a".repeat(97)}.git`],
  // U+FEFF is no space to Go, which `String.prototype.trim` would cut.
  ["\uFEFFacme/widgets", "\uFEFFacme/widgets"],
];

/** Values the API takes in `ci_repo`, kept as they are written. */
const taken = [
  "",
  " ",
  "acme/widgets",
  "Acme/Legion.git",
  " acme/widgets ",
  `acme/${"a".repeat(96)}.git`,
  // The rule of an issue's repository refuses this one, since it cuts `.git` before it reads.
  "acme/.git.git",
  // U+0085 is a space to Go, which `String.prototype.trim` would keep.
  "\u0085acme/widgets",
];

const seed = ":::check{#c1}\nRead the head.\n:::\n\nA paragraph.\n";

async function commandsOver() {
  const proof = await createHeadlessProof({ blockSchema: writer });
  return () => {
    const doc = proof.parseMarkdown(seed);
    let state = EditorState.create({
      schema: proof.schema,
      doc,
      selection: TextSelection.atEnd(doc),
      plugins: [createBlockIdsPlugin()],
    });
    const commands = createTypedBlockCommands({
      blockSchema: writer,
      getState: () => state,
      dispatch: (tr) => {
        state = state.apply(tr);
      },
    });
    return { commands, state: () => state, paragraph: blockIdOf(doc.child(1)) ?? "" };
  };
}

/** The `ci_repo` of each check block of `doc`, in document order. */
function ciRepos(doc: ProseMirrorNode): unknown[] {
  const found: unknown[] = [];
  doc.descendants((node) => {
    if (node.type.name === "check") found.push(node.attrs.ci_repo);
  });
  return found;
}

test("a command refuses a check's ci_repo the API refuses, naming the block, its ci_repo and the rule", async () => {
  const fresh = await commandsOver();
  for (const [value, named] of refused) {
    const { commands, state, paragraph } = fresh();
    const before = state().doc;
    const refusal = `(ci_repo ${JSON.stringify(named)}): ${rule}`;
    expect(() => commands.insertTypedBlock("check", { ci_repo: value })).toThrow(
      `check ${refusal}`
    );
    expect(() => commands.setBlockAttributes("c1", { ci_repo: value })).toThrow(
      `check c1 ${refusal}`
    );
    expect(() => commands.retypeBlock(paragraph, "check", { ci_repo: value })).toThrow(
      `check ${paragraph} ${refusal}`
    );
    expect(state().doc).toBe(before);
  }
});

test("a command writes a check's ci_repo the API takes as it is written", async () => {
  const fresh = await commandsOver();
  for (const value of taken) {
    const insert = fresh();
    expect(insert.commands.insertTypedBlock("check", { ci_repo: value })).toBe(true);
    expect(ciRepos(insert.state().doc)).toEqual([null, value]);

    const set = fresh();
    expect(set.commands.setBlockAttributes("c1", { ci_repo: value })).toBe(true);
    expect(ciRepos(set.state().doc)).toEqual([value]);

    const retype = fresh();
    expect(retype.commands.retypeBlock(retype.paragraph, "check", { ci_repo: value })).toBe(true);
    expect(ciRepos(retype.state().doc)).toEqual([null, value]);
  }
});

test("an HTML paste does not set a check's ci_repo the API refuses, and sets one it takes", async () => {
  await withMarksEditor(
    "Before",
    ({ view }) => {
      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          '<section data-proof-block-type="check" data-proof-block-attr-ci_repo="acme"><p>Refused scope.</p></section>'
        )
      );
      expect(view.state.doc.textContent).toContain("Refused scope.");
      expect(ciRepos(view.state.doc)).toEqual([]);

      withHTMLElementGlobal(() =>
        pasteHtml(
          view,
          '<section data-proof-block-type="check" data-proof-block-attr-ci_repo="Acme/Legion.git"><p>Kept scope.</p></section>'
        )
      );
      expect(ciRepos(view.state.doc)).toEqual(["Acme/Legion.git"]);
    },
    { blockSchema: writer }
  );
});

test("a markdown paste of a check's ci_repo the API refuses is refused, and one it takes is pasted", async () => {
  await withMarksEditor(
    "Before",
    ({ view }) => {
      const before = view.state.doc;
      expect(() =>
        withHTMLElementGlobal(() =>
          pastePlainText(view, ':::check{#pasted ci_repo="acme"}\nRefused scope.\n:::')
        )
      ).toThrow(`check pasted (ci_repo "acme"): ${rule}`);
      expect(view.state.doc).toBe(before);

      withHTMLElementGlobal(() =>
        pastePlainText(view, ':::check{ci_repo=" acme/widgets "}\nKept scope.\n:::')
      );
      expect(ciRepos(view.state.doc)).toEqual([" acme/widgets "]);
    },
    { blockSchema: writer }
  );
});

test("a stored check whose ci_repo the API refuses still loads with it", async () => {
  const stored = ':::check{#c1 ci_repo="acme"}\nStored scope.\n:::\n';
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: writer });
  const tree = parseMarkdown(stored).toJSON() as DocumentJSON;

  await withMarksEditor(
    stored,
    ({ handle, view }) => {
      expect(ciRepos(view.state.doc)).toEqual(["acme"]);
      handle.setMarkdown(stored);
      expect(ciRepos(view.state.doc)).toEqual(["acme"]);
      handle.setDocumentJSON(tree);
      expect(ciRepos(view.state.doc)).toEqual(["acme"]);
    },
    { blockSchema: writer }
  );

  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(stored);
      expect(ciRepos(view.state.doc)).toEqual(["acme"]);
      handle.setDocumentJSON(tree);
      expect(ciRepos(view.state.doc)).toEqual(["acme"]);
    },
    { blockSchema: writer, access: "read" }
  );
});
