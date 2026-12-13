// url-end-inputs.ts - the web-address paragraph ends that no writer and reader pair at main keeps,
// as side-by-side inputs with main's answers as the reference.
//
// The trees are the four web-address trees with no exact spelling, and the three controls of the
// quote's final line feed. The texts are the spellings main's writers wrote for the four trees
// (main 74771594: the Go writer, and the headless and live writers, which wrote the same bytes).
// The candidates are the three texts a writer that omits only the hard breaks after the
// paragraph's last other inline writes for the three trailing-break trees, as measured; `&#10;`
// for the quote's final line feed reads back as a space and is no candidate. All are inputs, never
// expectations: each is dumped at --base, and every caller's answer is compared with that one.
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
