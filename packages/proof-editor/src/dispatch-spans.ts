/*
 * Moved from `src/dispatch-marks.ts`, a copy of the `sjawhar/proof-sdk` fork's file at commit
 * 24a5fc94915cda5704897c497af6312c140db40d, with the edits `docs/copied-files.md` lists (96).
 *
 * Under the fork's MIT License (its `LICENSE` file, as this package's `LICENSE`):
 *
 * MIT License
 *
 * Copyright (c) 2026 Every
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

export type DispatchMarkNode = {
  type?: string;
  dispatch?: string;
  attrs?: Record<string, string | null | undefined>;
  children?: unknown[];
};

export type MdastNode = {
  type: string;
  value?: string;
  children?: MdastNode[];
  [key: string]: unknown;
};

export function isDispatchHtml(value: string): boolean {
  return value.includes("<span") && value.includes("data-dispatch");
}

export function parseAttributes(input: string): Record<string, string> | null {
  const attrs: Record<string, string> = {};
  let i = 0;

  while (i < input.length) {
    while (i < input.length && /\s/.test(input[i])) i++;
    if (i >= input.length) break;

    let name = "";
    while (i < input.length && /[^\s=]/.test(input[i])) {
      name += input[i];
      i++;
    }
    if (!name) return null;

    while (i < input.length && /\s/.test(input[i])) i++;

    let value = "";
    if (input[i] === "=") {
      i++;
      while (i < input.length && /\s/.test(input[i])) i++;
      const quote = input[i];
      if (quote === '"' || quote === "'") {
        i++;
        while (i < input.length && input[i] !== quote) {
          value += input[i];
          i++;
        }
        if (input[i] !== quote) return null;
        i++;
      } else {
        while (i < input.length && /[^\s]/.test(input[i])) {
          value += input[i];
          i++;
        }
      }
    }

    attrs[name] = value;
  }

  return attrs;
}

export function parseDispatchHtml(value: string): MdastNode[] | null {
  const root: MdastNode[] = [];
  const stack: (MdastNode & DispatchMarkNode)[] = [];

  const pushNode = (node: MdastNode) => {
    const parent = stack[stack.length - 1];
    if (parent) {
      parent.children = parent.children ?? [];
      parent.children.push(node);
    } else {
      root.push(node);
    }
  };

  let i = 0;
  while (i < value.length) {
    const nextLt = value.indexOf("<", i);
    if (nextLt === -1) {
      const text = value.slice(i);
      if (text) pushNode({ type: "text", value: text });
      break;
    }

    if (nextLt > i) {
      const text = value.slice(i, nextLt);
      if (text) pushNode({ type: "text", value: text });
      i = nextLt;
    }

    if (value.startsWith("</span", i)) {
      const end = value.indexOf(">", i);
      if (end === -1) return null;
      if (stack.length === 0) return null;
      stack.pop();
      i = end + 1;
      continue;
    }

    if (value.startsWith("<span", i)) {
      const end = value.indexOf(">", i);
      if (end === -1) return null;
      const attrSource = value.slice(i + 5, end).trim();
      const attrs = parseAttributes(attrSource);
      if (!attrs) return null;
      const dispatch = attrs["data-dispatch"];
      if (!dispatch) return null;

      const node: MdastNode & DispatchMarkNode = {
        type: "dispatchMark",
        dispatch,
        attrs: { id: attrs["data-id"], by: attrs["data-by"] },
        children: [],
      };

      pushNode(node);
      stack.push(node);
      i = end + 1;
      continue;
    }

    return null;
  }

  if (stack.length > 0) return null;
  return root;
}

export type DispatchSpanToken =
  | { type: "open"; dispatch: string; attrs: Record<string, string | null | undefined> }
  | { type: "close" };

export function parseDispatchSpanToken(value: string): DispatchSpanToken | null {
  const trimmed = value.trim();
  if (/^<\/span\s*>$/i.test(trimmed)) {
    return { type: "close" };
  }

  const openMatch = trimmed.match(/^<span\b([^>]*)>$/i);
  if (!openMatch) return null;

  const attrs = parseAttributes(openMatch[1].trim());
  if (!attrs) return null;
  const dispatch = attrs["data-dispatch"];
  if (!dispatch) return null;

  return {
    type: "open",
    dispatch,
    attrs: { id: attrs["data-id"], by: attrs["data-by"] },
  };
}
