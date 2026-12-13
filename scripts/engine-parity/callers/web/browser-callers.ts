// browser-callers.ts - the Dispatch page's own Markdown callers at one revision. slash-callers.sh
// copies it into that revision's packages/dispatch/web/src as a test file and runs it under the
// page tests' DOM preloads, so each import is that revision's own module. For each text of
// ENGINE_PARITY_INPUT it writes one line to ENGINE_PARITY_OUTPUT with each caller's final answer,
// a tree or a refusal:
//   browser:parse          the loaded engine's parse with the page's defaults (MarkdownPreview);
//   browser:parse_line     the same with soft breaks as lines (an agent's thread);
//   browser:stored         storedReading: the reading of a stored text that arrived with no tree;
//   browser:set_markdown   setMarkdown in the page's read-only editor (VersionView);
//   browser:set_markdown_edit  setMarkdown in the page's editor that takes edits
//                          (PriorityDescription).
// The editors come from the page's own createDoc and createEditor, as VersionView builds them.
import { test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { storedReading } from "./features/decision-card/stored-reading";
import { createDoc, createEditor } from "./features/doc/editor";
import { compiledBlockSchema } from "./features/doc/schema";
import * as markdownEngine from "./features/refs/markdown-engine";

type Answer = { tree: unknown } | { refusal: { message: string } };

const refusal = (error: unknown): Answer => ({
  refusal: { message: error instanceof Error ? error.message : String(error) },
});

test("engine parity browser callers", async () => {
  const input = process.env.ENGINE_PARITY_INPUT;
  const output = process.env.ENGINE_PARITY_OUTPUT;
  if (!input || !output)
    throw new Error("ENGINE_PARITY_INPUT and ENGINE_PARITY_OUTPUT name the files");
  await markdownEngine.warmMarkdownRenderer();
  // The loaded engine moved from markdown-engine.ts into engine-state.ts on the one-engine line.
  const state = (await import("./features/refs/engine-state").catch(() => markdownEngine)) as {
    loadedEngine():
      | {
          parse(markdown: string, softBreaks?: "space" | "line"): { toJSON(): unknown } | undefined;
        }
      | undefined;
  };
  const engine = state.loadedEngine();
  if (engine === undefined) throw new Error("the page's engine did not load");
  const editors = Object.fromEntries(
    await Promise.all(
      (["read", "edit"] as const).map(async (access) => {
        const root = document.body.appendChild(document.createElement("div"));
        const handle = await createEditor(root, {
          access,
          awareness: null,
          blockSchema: compiledBlockSchema,
          heatMapMode: "hidden",
          user: { color: "#0369a1", name: "parity" },
          ydoc: await createDoc(),
        } as Parameters<typeof createEditor>[1]);
        return [access, handle] as const;
      })
    )
  );
  const parsed = (markdown: string, softBreaks: "space" | "line"): Answer => {
    try {
      const doc = engine.parse(markdown, softBreaks);
      return doc === undefined
        ? { refusal: { message: "the page's parse answered nothing" } }
        : { tree: doc.toJSON() };
    } catch (error) {
      return refusal(error);
    }
  };
  const set = (access: "read" | "edit", markdown: string): Answer => {
    const handle = editors[access];
    if (handle === undefined) throw new Error(`no ${access} editor`);
    try {
      handle.setMarkdown(markdown);
      return { tree: handle.view.state.doc.toJSON() };
    } catch (error) {
      return refusal(error);
    }
  };
  const lines: string[] = [];
  for (const line of readFileSync(input, "utf8").split("\n")) {
    if (line === "") continue;
    const record = JSON.parse(line) as { id: string; source: string; md?: string };
    if (record.md === undefined) continue;
    const markdown = record.md;
    let stored: Answer;
    try {
      stored = { tree: storedReading(markdown) };
    } catch (error) {
      stored = refusal(error);
    }
    lines.push(
      JSON.stringify({
        id: record.id,
        source: record.source,
        reads: {
          "browser:parse": parsed(markdown, "space"),
          "browser:parse_line": parsed(markdown, "line"),
          "browser:stored": stored,
          "browser:set_markdown": set("read", markdown),
          "browser:set_markdown_edit": set("edit", markdown),
        },
      })
    );
  }
  for (const handle of Object.values(editors)) handle?.destroy();
  writeFileSync(output, lines.length === 0 ? "" : `${lines.join("\n")}\n`);
}, 600_000);
