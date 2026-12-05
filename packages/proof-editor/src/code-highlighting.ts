import "./code-highlighting.css";
import type { CodeLanguage } from "./code-highlighting.worker";

/** Presentation-only token ranges, shared by the editor and read-only Markdown. */
export interface CodeToken {
  from: number;
  to: number;
  light: string;
  dark: string;
}

const languages: Readonly<Record<string, CodeLanguage>> = {
  lean: "lean4",
  lean4: "lean4",
  c: "c",
  cpp: "cpp",
  "c++": "cpp",
  rust: "rust",
  rs: "rust",
  go: "go",
  python: "python",
  py: "python",
  typescript: "typescript",
  ts: "typescript",
  javascript: "javascript",
  js: "javascript",
  json: "json",
  yaml: "yaml",
  yml: "yaml",
  toml: "toml",
  bash: "bash",
  sh: "bash",
  shell: "bash",
  diff: "diff",
  patch: "diff",
  sql: "sql",
  markdown: "markdown",
  md: "markdown",
  coq: "coq",
};

export function codeLanguage(info: unknown): CodeLanguage | undefined {
  if (typeof info !== "string") return undefined;
  const name = info.trim().toLowerCase().split(/\s+/, 1)[0];
  return Object.hasOwn(languages, name) ? languages[name] : undefined;
}

export interface HighlightRequest {
  id: number;
  language: CodeLanguage;
  text: string;
}
export interface HighlightAnswer {
  id: number;
  tokens?: CodeToken[];
  error?: string;
}

let worker: Worker | undefined;
let nextId = 0;
const pending = new Map<
  number,
  { resolve: (tokens: CodeToken[]) => void; reject: (error: Error) => void }
>();

/** The worker, its engine and each grammar load only for a known language actually drawn. */
export function highlightCode(text: string, language: CodeLanguage): Promise<CodeToken[]> {
  if (worker === undefined) {
    worker = new Worker(new URL("./code-highlighting.worker.ts", import.meta.url), {
      type: "module",
    });
    worker.onmessage = ({ data }: MessageEvent<HighlightAnswer>) => {
      const request = pending.get(data.id);
      pending.delete(data.id);
      if (data.tokens !== undefined) request?.resolve(data.tokens);
      else request?.reject(new Error(data.error ?? "Code highlighting failed."));
    };
    worker.onerror = (event) => {
      const error = new Error(event.message || "The code highlighting worker failed.");
      for (const request of pending.values()) request.reject(error);
      pending.clear();
      worker?.terminate();
      worker = undefined;
    };
  }
  const id = nextId++;
  const { promise, resolve, reject } = Promise.withResolvers<CodeToken[]>();
  pending.set(id, { resolve, reject });
  worker.postMessage({ id, language, text } satisfies HighlightRequest);
  return promise;
}

export function codeTokenStyle(token: CodeToken): string {
  return `--code-light:${token.light};--code-dark:${token.dark}`;
}

/** Never use this on editable DOM. ProseMirror receives the same tokens as decorations. */
export function drawCodeHighlights(root: HTMLElement): () => void {
  let cancelled = false;
  for (const code of root.querySelectorAll<HTMLElement>(
    "pre[data-language] > code, code[data-language]"
  )) {
    const language = codeLanguage(code.dataset.language ?? code.parentElement?.dataset.language);
    if (language === undefined || code.querySelector(".proof-code-token") !== null) continue;
    const text = code.textContent ?? "";
    void highlightCode(text, language)
      .then((tokens) => {
        if (cancelled || code.textContent !== text || !root.contains(code)) return;
        const fragment = code.ownerDocument.createDocumentFragment();
        let offset = 0;
        for (const token of tokens) {
          if (token.from > offset) fragment.append(text.slice(offset, token.from));
          const span = code.ownerDocument.createElement("span");
          span.className = "proof-code-token";
          span.style.cssText = codeTokenStyle(token);
          span.textContent = text.slice(token.from, token.to);
          fragment.append(span);
          offset = token.to;
        }
        if (offset < text.length) fragment.append(text.slice(offset));
        code.replaceChildren(fragment);
      })
      .catch((error: unknown) => console.error("Drawing code highlighting", error));
  }
  return () => {
    cancelled = true;
  };
}
