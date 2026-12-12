// url-end-inputs.ts - the web-address paragraph ends of plan v88, as side-by-side inputs with
// main's answers as the reference (dispatch://LINUX-3461/comment/fdec7df5-2c17-47da-ba26-f59ab5c5fb2b
// and dispatch://LINUX-3461/comment/eeb17a54-aba8-4b27-800d-3efc5c08e87e).
//
// The trees are the four of dispatch://LINUX-3461/artifact/url4-json@v1, rebuilt here so that the
// run needs no copy of the artifact, and the three controls of the quote's final line feed. The
// texts are the spellings main's writers wrote for the four trees in that artifact
// (main74771594: the Go writer, and the headless and live writers, which wrote the same bytes).
// The candidates are the three texts a writer that omits only the hard breaks after the
// paragraph's last other inline writes for the three trailing-break trees, from the measured bytes
// of dispatch://LINUX-3461/comment/8c57e2ad-fe24-405e-9e0b-e6fb39e0c177 and
// dispatch://LINUX-3461/comment/0a14fd21-03cd-4a93-95fb-fdbf0b164146; the quote's `&#10;` was
// ruled out (eeb17a54) and is no candidate. All are inputs, never expectations: each is dumped at
// --base, and every caller's answer is compared with that one.
import type { JSONNode } from "./engine.ts";

const link: JSONNode = {
  type: "text",
  text: "https://x.y/a",
  marks: [{ type: "link", attrs: { href: "https://x.y/a", title: null } }],
};
const text = (value: string): JSONNode => ({ type: "text", text: value });
const hardbreak: JSONNode = { type: "hardbreak", attrs: { isInline: false } };
const breaks: JSONNode = { type: "paragraph", content: [link, hardbreak, hardbreak] };
const doc = (...content: JSONNode[]): JSONNode => ({ type: "doc", content });
const quote = (...content: JSONNode[]): JSONNode =>
  doc({ type: "blockquote", content: [{ type: "paragraph", content }] });

/** Each tree, named as url4.json names it or as the control it is. */
export const URL_END_TREES: { name: string; tree: JSONNode }[] = [
  { name: "top: autolink, two hard breaks", tree: doc(breaks) },
  {
    name: "quote: autolink, two hard breaks",
    tree: doc({ type: "blockquote", content: [breaks] }),
  },
  {
    name: "list: autolink, two hard breaks",
    tree: doc({
      type: "bullet_list",
      attrs: { spread: false },
      content: [{ type: "list_item", attrs: { spread: false, checked: null }, content: [breaks] }],
    }),
  },
  {
    name: "a quote whose paragraph ends in a line feed after an autolink",
    tree: quote(link, text("\n")),
  },
  { name: "control: a quote paragraph of the link alone", tree: quote(link) },
  {
    name: "control: a quote paragraph of the link, a line feed and z",
    tree: quote(link, text("\nz")),
  },
  { name: "control: a quote paragraph of a, a line feed and b", tree: quote(text("a\nb")) },
];

/** Each distinct spelling main's writers wrote for the four trees of url4.json. */
export const URL_END_WRITTEN: { name: string; md: string }[] = [
  { name: "top: autolink, two hard breaks: go", md: "https://x.y/a\\\n\\\n\n" },
  { name: "top: autolink, two hard breaks: browser", md: "<https://x.y/a>\\\n" },
  { name: "quote: autolink, two hard breaks: go", md: "> https://x.y/a\\\n> \\\n> \n" },
  { name: "quote: autolink, two hard breaks: browser", md: "> <https://x.y/a>\\\n>\n" },
  { name: "list: autolink, two hard breaks: go", md: "- https://x.y/a\\\n  \\\n  \n" },
  { name: "list: autolink, two hard breaks: browser", md: "* <https://x.y/a>\\\n" },
  {
    name: "a quote whose paragraph ends in a line feed after an autolink: go",
    md: "> https://x.y/a\n\n",
  },
  {
    name: "a quote whose paragraph ends in a line feed after an autolink: browser",
    md: "> <https://x.y/a>\n>\n",
  },
];

/** The omit-break candidate spellings of the three trailing-break trees, still undecided. */
export const URL_END_CANDIDATES: { name: string; md: string }[] = [
  { name: "top: autolink, two hard breaks: breaks omitted", md: "<https://x.y/a>\n" },
  { name: "quote: autolink, two hard breaks: breaks omitted", md: "> <https://x.y/a>\n" },
  { name: "list: autolink, two hard breaks: breaks omitted", md: "* <https://x.y/a>\n" },
];
