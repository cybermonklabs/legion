// writers.ts - this repository's three Markdown writers at one checkout, which compare-writers.ts
// and shared-inputs.ts each drive at two checkouts:
//   go        pmdoc.Render, through render_blocks_test.go's TestRenderBlocks, which runs with
//             `go test` in the checkout's pmdoc;
//   headless  the Proof editor's headless engine (createHeadlessProof, src/lib-headless.ts), which
//             gen.ts writes the fixtures' rendered_by_milkdown with;
//   live      the Proof editor's live editor (createProofEditor, src/lib.ts), whose getMarkdown is
//             what a person's browser stores.
// Each checkout's Proof editor is imported by absolute path, so it resolves its own dependencies.
import {
  copyFileSync,
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type * as Live from "@legion/proof-editor";
import type * as DocumentJSONModule from "@legion/proof-editor/document-json";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import type * as Headless from "@legion/proof-editor/headless";
import type { Window } from "happy-dom";
import type * as YProsemirror from "y-prosemirror";
import type * as Yjs from "yjs";

export type Rendering = { markdown: string } | { error: string };
export type Writer = "go" | "headless" | "live";
export const writers: Writer[] = ["go", "headless", "live"];

export const pmdocPath = (checkout: string, ...path: string[]) =>
  join(checkout, "packages", "envoy", "internal", "dispatch", "pmdoc", ...path);

/** Writes each document in turn, a throw being that document's rendering. */
async function renderEach(
  documents: DocumentJSON[],
  write: (doc: DocumentJSON) => string | Promise<string>
): Promise<Rendering[]> {
  const renderings: Rendering[] = [];
  for (const doc of documents) {
    try {
      renderings.push({ markdown: await write(doc) });
    } catch (error) {
      renderings.push({ error: String(error) });
    }
  }
  return renderings;
}

// Old checkouts need the companion compiled against their own pmdoc, not this checkout's.
export async function runGoCompanion<T>(
  checkout: string,
  filename: string,
  testName: string,
  environment: string,
  documents: DocumentJSON[] | string[]
): Promise<T[]> {
  const pmdoc = pmdocPath(checkout);
  const test = join(pmdoc, filename);
  const scratch = mkdtempSync(join(tmpdir(), "compare-writers-"));
  let copied = false;
  const cleanUp = () => {
    if (copied) {
      copied = false;
      rmSync(test, { force: true });
      console.error(`removed ${test}`);
    }
    rmSync(scratch, { recursive: true, force: true });
  };
  // A signal ends the process without running `finally`, so an interrupted run cleans up here.
  const interrupted = () => {
    cleanUp();
    process.exit(130);
  };
  process.once("SIGINT", interrupted).once("SIGTERM", interrupted);
  try {
    if (!existsSync(test)) {
      const ownTest = join(import.meta.dir, "..", filename);
      copyFileSync(ownTest, test);
      copied = true;
      console.error(`copied ${ownTest} to ${test} for this run`);
    }
    const input = join(scratch, "documents.json");
    const output = join(scratch, "renderings.json");
    writeFileSync(input, JSON.stringify(documents));
    // -count=1: a cached pass would run no test and write no renderings.
    const run = Bun.spawn(["go", "test", "-count=1", "-run", `^${testName}$`, "."], {
      cwd: pmdoc,
      env: {
        ...process.env,
        GOFLAGS: "-p=2",
        GOMAXPROCS: "2",
        [`${environment}_IN`]: input,
        [`${environment}_OUT`]: output,
      },
      stdout: "pipe",
      stderr: "inherit",
    });
    const [log, status] = await Promise.all([new Response(run.stdout).text(), run.exited]);
    if (status !== 0)
      throw new Error(`go test -run '^${testName}$' in ${pmdoc} exited ${status}:\n${log}`);
    return JSON.parse(readFileSync(output, "utf8")) as T[];
  } finally {
    process.off("SIGINT", interrupted).off("SIGTERM", interrupted);
    cleanUp();
  }
}

export async function renderWithGo(
  checkout: string,
  documents: DocumentJSON[]
): Promise<Rendering[]> {
  const results = await runGoCompanion<{ markdown: string; error?: string }>(
    checkout,
    "render_blocks_test.go",
    "TestRenderBlocks",
    "PMDOC_RENDER_BLOCKS",
    documents
  );
  return results.map((result) =>
    result.error === undefined ? { markdown: result.markdown } : { error: result.error }
  );
}

/**
 * The two Proof editor writers of one checkout, with the headless engine, the live editor and the
 * Yjs binding they are built from. Its modules are imported by a path known only at run time, so
 * the imports cannot be static; the types are this checkout's.
 *
 * Both writers take a fixture's JSON as the headless engine's parse built it, through
 * `documentFromJSON`: `Schema.nodeFromJSON` refuses an attribute that parse writes (an image's
 * null title, src/document-json.ts).
 */
export async function browserWriters(checkout: string, window: Window) {
  const proofEditor = join(checkout, "packages", "proof-editor");
  const { createHeadlessProof }: typeof Headless = await import(
    join(proofEditor, "src", "lib-headless.ts")
  );
  const { documentFromJSON }: typeof DocumentJSONModule = await import(
    join(proofEditor, "src", "document-json.ts")
  );
  const { createProofEditor }: typeof Live = await import(join(proofEditor, "src", "lib.ts"));
  // The checkout's own Yjs and y-prosemirror, the ones its editor binds: a Y.Doc of another copy
  // fails Yjs's constructor checks. Two checkouts load two copies, so Yjs warns that it "was
  // already imported"; each editor only ever meets its own.
  const { Doc }: typeof Yjs = await import(Bun.resolveSync("yjs", proofEditor));
  const { prosemirrorToYXmlFragment }: typeof YProsemirror = await import(
    Bun.resolveSync("y-prosemirror", proofEditor)
  );
  const blockSchema = JSON.parse(
    readFileSync(pmdocPath(checkout, "schema", "blocks.json"), "utf8")
  );
  const engine = await createHeadlessProof({ blockSchema });
  // The serializer keeps its state when it throws, and the next writing would begin with the
  // refused document's output, so the headless writer takes a new engine after a throw.
  let serializer = engine;

  /**
   * Runs `run` on a fresh live editor over `ydoc`, built as tests/marks-editor.ts builds one:
   * Dispatch's margin configuration, over a Y.Doc seeded with the document, as a browser's editor
   * is seeded from the stored one. Only the window is shared.
   */
  async function withEditor<T>(
    ydoc: Yjs.Doc,
    proofMarks: boolean,
    run: (handle: Live.ProofEditorHandle) => T
  ): Promise<T> {
    const root = window.document.createElement("div");
    window.document.body.appendChild(root);
    try {
      const handle = await createProofEditor(root as unknown as HTMLElement, {
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc,
        blockSchema,
        proofMarks,
      });
      try {
        return run(handle);
      } finally {
        await handle.destroy();
      }
    } finally {
      root.remove();
    }
  }

  return {
    blockSchema,
    engine,
    documentFromJSON,
    Doc,
    prosemirrorToYXmlFragment,
    withEditor,
    headless: (documents: DocumentJSON[]) =>
      renderEach(documents, async (doc) => {
        try {
          return serializer.serializeMarkdown(documentFromJSON(serializer.schema, doc));
        } catch (error) {
          serializer = await createHeadlessProof({ blockSchema });
          throw error;
        }
      }),
    live: (documents: DocumentJSON[]) =>
      renderEach(documents, (doc) => {
        const ydoc = new Doc();
        prosemirrorToYXmlFragment(
          documentFromJSON(engine.schema, doc),
          ydoc.getXmlFragment("prosemirror")
        );
        return withEditor(ydoc, true, (handle) => handle.getMarkdown());
      }),
  };
}
