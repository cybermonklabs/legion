import { createHighlighterCore } from "shiki/core";
import { createOnigurumaEngine } from "shiki/engine/oniguruma";
import type { CodeToken, HighlightAnswer, HighlightRequest } from "./code-highlighting";

// Explicit imports keep unrelated grammars out of the build. Dependencies embedded in a
// grammar (for example C in C++) load with that grammar, not with the first route.
const grammars = {
  lean4: () => import("shiki/langs/lean4.mjs"),
  c: () => import("shiki/langs/c.mjs"),
  cpp: () => import("shiki/langs/cpp.mjs"),
  rust: () => import("shiki/langs/rust.mjs"),
  go: () => import("shiki/langs/go.mjs"),
  python: () => import("shiki/langs/python.mjs"),
  typescript: () => import("shiki/langs/typescript.mjs"),
  javascript: () => import("shiki/langs/javascript.mjs"),
  json: () => import("shiki/langs/json.mjs"),
  yaml: () => import("shiki/langs/yaml.mjs"),
  toml: () => import("shiki/langs/toml.mjs"),
  bash: () => import("shiki/langs/bash.mjs"),
  diff: () => import("shiki/langs/diff.mjs"),
  sql: () => import("shiki/langs/sql.mjs"),
  markdown: () => import("shiki/langs/markdown.mjs"),
  coq: () => import("shiki/langs/coq.mjs"),
};
export type CodeLanguage = keyof typeof grammars;

const highlighter = createHighlighterCore({
  engine: createOnigurumaEngine(import("shiki/wasm")),
  langs: [],
  themes: [import("shiki/themes/github-light.mjs"), import("shiki/themes/github-dark.mjs")],
});
const loading = new Map<CodeLanguage, Promise<void>>();

self.onmessage = async ({ data }: MessageEvent<HighlightRequest>) => {
  try {
    const highlighterReady = await highlighter;
    const load = grammars[data.language];
    let ready = loading.get(data.language);
    if (ready === undefined) {
      ready = load().then((grammar) => highlighterReady.loadLanguage(grammar));
      loading.set(data.language, ready);
    }
    await ready;
    const lines = highlighterReady.codeToTokensWithThemes(data.text, {
      lang: data.language,
      themes: { light: "github-light", dark: "github-dark" },
    });
    const tokens: CodeToken[] = [];
    for (const line of lines) {
      for (const token of line) {
        if (token.content.length === 0) continue;
        tokens.push({
          from: token.offset,
          to: token.offset + token.content.length,
          light: token.variants.light.color ?? "#24292e",
          dark: token.variants.dark.color ?? "#e1e4e8",
        });
      }
    }
    self.postMessage({ id: data.id, tokens } satisfies HighlightAnswer);
  } catch (error) {
    self.postMessage({ id: data.id, error: String(error) } satisfies HighlightAnswer);
  }
};
