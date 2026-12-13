import { expect, test } from "bun:test";
import { defaultHandlers } from "mdast-util-to-markdown";
import { createHeadlessProof } from "../src/lib-headless.js";

const engine = await createHeadlessProof({ blockId: null });
const stock = await createHeadlessProof({
  blockId: null,
  wrapHandlers: (handlers) => ({ ...handlers, image: defaultHandlers.image }),
});

function documentWithAlt(alt: string, after = " after") {
  return engine.schema.node("doc", null, [
    engine.schema.node("paragraph", null, [
      engine.schema.node("image", { src: "https://example.com/shot.png", alt, title: "caption" }),
      engine.schema.text(after),
    ]),
  ]);
}

test("an image keeps the predecessor's plain alt spelling when the complete writing reads back", () => {
  const markdown = "![x<y>&z_1.png](https://example.com/shot.png)\n";
  const doc = engine.parseMarkdown(markdown);
  expect(engine.serializeMarkdown(doc)).toBe(markdown);
  expect(engine.parseMarkdown(engine.serializeMarkdown(doc)).toJSON()).toEqual(doc.toJSON());
  expect(stock.serializeMarkdown(doc)).not.toBe(markdown);
});

test("a proposed alt keeps its title, destination, neighbouring marks and holders", () => {
  for (const markdown of [
    '**before** ![x<y>&z_1.png](https://example.com/shot.png "caption") *after*\n',
    '> **before** ![x<y>&z_1.png](https://example.com/shot.png "caption") *after*\n',
    '# **before** ![x<y>&z_1.png](https://example.com/shot.png "caption") *after*\n',
    '| picture |\n| - |\n| **before** ![x<y>&z_1.png](https://example.com/shot.png "caption") *after* |\n',
    '[![x<y>&z_1.png](https://example.com/shot.png "caption")](https://example.com/holder)\n',
  ]) {
    const doc = engine.parseMarkdown(markdown);
    const written = engine.serializeMarkdown(doc);
    expect(written).toContain('![x<y>&z_1.png](https://example.com/shot.png "caption")');
    expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
  }
});

test("an alt that changes its reading falls back without changing other images", () => {
  for (const alt of ["a[b", "[a]", "a\\", "*a*", "`a`", "a&amp;b", "a[b](u)", "~b~~"]) {
    const doc = documentWithAlt(alt);
    expect(engine.serializeMarkdown(doc)).toBe(stock.serializeMarkdown(doc));
    expect(engine.parseMarkdown(engine.serializeMarkdown(doc)).toJSON()).toEqual(doc.toJSON());
  }
  const doc = documentWithAlt("*a*");
  const mixed = engine.schema.node("doc", null, [
    engine.schema.node("paragraph", null, [
      ...Array.from({ length: doc.firstChild?.childCount ?? 0 }, (_, i) => doc.firstChild!.child(i)),
      engine.schema.node("image", { src: "u", alt: "x<y>&z_1.png", title: null }),
    ]),
  ]);
  const written = engine.serializeMarkdown(mixed);
  expect(written).toContain("![\\*a\\*]");
  expect(written).toContain("![x<y>&z_1.png](u)");
  expect(engine.parseMarkdown(written).toJSON()).toEqual(mixed.toJSON());
});

test("a later completed HTML tag forces the stock image spelling", () => {
  const doc = documentWithAlt('<span a="', '"> after');
  const written = engine.serializeMarkdown(doc);
  expect(written).toBe(stock.serializeMarkdown(doc));
  expect(written).toContain("![\\<span");
  expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
});
