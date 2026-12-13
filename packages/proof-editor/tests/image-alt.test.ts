/**
 * An image's alt text takes the spelling the server before the one engine wrote: only `]`, a
 * carriage return, a table cell's `|` and `~` escaped, where the complete writing reads back as
 * today's escaped writing reads. Elsewhere it keeps the escaped spelling.
 */
import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { defaultHandlers } from "mdast-util-to-markdown";
import { createHeadlessProof } from "../src/lib-headless.js";

const engine = await createHeadlessProof({ blockId: null });
// The writer with upstream's image handler in place of the alt check, the failing control.
const escaping = await createHeadlessProof({
  blockId: null,
  wrapHandlers: (handlers) => ({ ...handlers, image: defaultHandlers.image }),
});

function image(
  alt: string,
  src = "https://example.com/shot.png",
  title: string | null = "caption"
): ProseMirrorNode {
  return engine.schema.node("image", { src, alt, title });
}

function paragraph(...content: ProseMirrorNode[]): ProseMirrorNode {
  return engine.schema.node("doc", null, [engine.schema.node("paragraph", null, content)]);
}

test("an image keeps the predecessor's plain alt spelling where the writing reads back", () => {
  const markdown = "![x<y>&z_1.png](https://example.com/shot.png)\n";
  const doc = engine.parseMarkdown(markdown);
  expect(engine.serializeMarkdown(doc)).toBe(markdown);
  expect(escaping.serializeMarkdown(doc)).toBe(
    "![x\\<y>\\&z\\_1.png](https://example.com/shot.png)\n"
  );
});

test("a plain alt keeps its title, destination, neighbouring marks and holders", () => {
  const plain = '![x<y>&z_1.png](https://example.com/shot.png "caption")';
  for (const markdown of [
    `**before** ${plain} *after*\n`,
    `> **before** ${plain} *after*\n`,
    `# **before** ${plain} *after*\n`,
    `| picture |\n| - |\n| **before** ${plain} *after* |\n`,
    `[${plain}](https://example.com/holder)\n`,
  ]) {
    const doc = engine.parseMarkdown(markdown);
    const written = engine.serializeMarkdown(doc);
    expect(written).toContain(plain);
    expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
  }
});

test("an alt whose plain spelling reads otherwise keeps the escaped spelling", () => {
  for (const alt of ["a[b", "[a]", "*a*", "`a`", "a&amp;b", "a[b](u)", "~b~~", "a\n- b"]) {
    const doc = paragraph(image(alt), engine.schema.text(" after"));
    const written = engine.serializeMarkdown(doc);
    expect(written).toBe(escaping.serializeMarkdown(doc));
    expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
  }
});

test("an escaped alt leaves the image before it in its paragraph plain", () => {
  const doc = paragraph(
    image("x<y>&z_1.png"),
    engine.schema.text(" and "),
    image("*a*"),
    engine.schema.text(" after")
  );
  const written = engine.serializeMarkdown(doc);
  expect(written).toBe(
    '![x<y>&z_1.png](https://example.com/shot.png "caption") and ' +
      '![\\*a\\*](https://example.com/shot.png "caption") after\n'
  );
  expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
});

test("an alt whose tag the text after the image completes keeps its escape", () => {
  const doc = paragraph(image('<span a="', "u", null), engine.schema.text('"> after'));
  const written = engine.serializeMarkdown(doc);
  expect(written).toBe('![\\<span a="](u)"> after\n');
  expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
  // Read alone, the plain image holds the same alt: only the completed writing refuses it.
  const alone = engine.parseSyntax('![<span a="](u)\n');
  expect(JSON.stringify(alone)).toContain('"alt":"<span a=\\""');
});

test("an alt whose tag closes later leaves an independently plain image after it plain", () => {
  const doc = paragraph(
    image('<span a="', "v", null),
    engine.schema.text('"> and '),
    image("x<y>&z_1.png", "u", null)
  );
  const written = engine.serializeMarkdown(doc);
  expect(written).toBe('![\\<span a="](v)"> and ![x<y>&z_1.png](u)\n');
  expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
});

test("adjacent images and a tag closed across a mark retain the independent plain image", () => {
  const plain = () => image("x<y>&z_1.png", "u", null);
  const tag = () => image('<span a="', "v", null);
  const strong = engine.schema.mark("strong");
  for (const content of [
    [plain(), tag(), engine.schema.text('"> after')],
    [
      plain(),
      tag(),
      engine.schema.text('">', [strong]),
      engine.schema.text(" after"),
    ],
    [tag(), engine.schema.text('">', [strong]), plain()],
  ]) {
    const doc = paragraph(...content);
    const written = engine.serializeMarkdown(doc);
    expect(written).toContain("![x<y>&z_1.png](u)");
    expect(written).toContain('![\\<span a="](v)');
    expect(engine.parseMarkdown(written).toJSON()).toEqual(doc.toJSON());
  }
});
