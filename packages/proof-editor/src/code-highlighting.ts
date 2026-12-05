import "./code-highlighting.css";
import type { CodeLanguage } from "./code-highlighting.worker";

/** Presentation-only token ranges, shared by the editor and read-only Markdown. */
export interface CodeToken {
  from: number;
  to: number;
  light: string;
  dark: string;
  lightBackground?: string;
  darkBackground?: string;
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
  return `--code-light:${token.light};--code-dark:${token.dark}${token.lightBackground === undefined ? "" : `;--code-light-background:${token.lightBackground}`}${token.darkBackground === undefined ? "" : `;--code-dark-background:${token.darkBackground}`}`;
}

const codeSources = new WeakMap<Node, HTMLElement>();

/** The authored code, before presentation spans, for the reader's DOM reconciliation. */
export function drawnCodeSource(node: Node): HTMLElement | undefined {
  return codeSources.get(node);
}

/** Wrap text leaves, not their authored parents: search marks stay around their words. */
function colorCode(code: HTMLElement, tokens: readonly CodeToken[]): void {
  const walker = code.ownerDocument.createTreeWalker(code, NodeFilter.SHOW_TEXT);
  let node = walker.nextNode() as Text | null;
  let offset = 0;
  let tokenIndex = 0;
  while (node !== null) {
    const next = walker.nextNode() as Text | null;
    const text = node.data;
    const end = offset + text.length;
    while (tokenIndex < tokens.length && tokens[tokenIndex].to <= offset) tokenIndex += 1;
    if (tokenIndex < tokens.length && tokens[tokenIndex].from < end) {
      const fragment = code.ownerDocument.createDocumentFragment();
      let at = 0;
      while (tokenIndex < tokens.length) {
        const token = tokens[tokenIndex];
        if (token.from >= end) break;
        const from = Math.max(at, token.from - offset);
        const to = Math.min(text.length, token.to - offset);
        if (from > at) fragment.append(text.slice(at, from));
        const span = code.ownerDocument.createElement("span");
        span.className = "proof-code-token";
        span.style.cssText = codeTokenStyle(token);
        span.textContent = text.slice(from, to);
        fragment.append(span);
        at = to;
        if (token.to > end) break;
        tokenIndex += 1;
      }
      if (at < text.length) fragment.append(text.slice(at));
      node.replaceWith(fragment);
    }
    offset = end;
    node = next;
  }
}

/** Never use this on editable DOM. ProseMirror receives the same tokens as decorations. */
export function drawCodeHighlights(root: HTMLElement): () => void {
  let cancelled = false;
  for (const code of root.querySelectorAll<HTMLElement>(
    "pre[data-language] > code, code[data-language]"
  )) {
    const source = code.parentElement?.tagName === "PRE" ? code.parentElement : code;
    const language = codeLanguage(code.dataset.language ?? source.dataset.language);
    if (language === undefined || codeSources.has(source)) continue;
    const text = code.textContent ?? "";
    void highlightCode(text, language)
      .then((tokens) => {
        if (cancelled || code.textContent !== text || !root.contains(source) || tokens.length === 0)
          return;
        const colored = source.cloneNode(true) as HTMLElement;
        // Proof's block serializer draws pre with one code child; previews draw code alone.
        colorCode(source === code ? colored : (colored.firstElementChild as HTMLElement), tokens);
        codeSources.set(colored, source);
        source.replaceWith(colored);
      })
      .catch((error: unknown) => console.error("Drawing code highlighting", error));
  }
  return () => {
    cancelled = true;
  };
}
