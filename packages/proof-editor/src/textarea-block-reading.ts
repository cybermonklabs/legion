/**
 * The reading the list keys of Dispatch's textareas plan their edits in and read their results
 * back with, as `mdast-util-from-markdown` options: CommonMark with YAML front matter and GFM's
 * footnotes, strikethrough, bare web addresses and tables. A key writes its edits at offsets in
 * the source, so every node of this reading keeps its place there. The extensions hold nothing of
 * any one parse, so one set serves every text.
 *
 * Each construct is here because a key's plan or its read-back depends on it:
 * - YAML front matter at a text's start is one block, so its lines hold no list item, and a
 *   footnote's definition holds the blocks indented under it, a list among them, as Dispatch's
 *   reading of a stored body and the editor read both
 *   (`packages/dispatch/web/src/features/decision-card/stored-reading.ts`);
 * - a table's rows end the words of the item above them, so a key ends the item where they start;
 * - strikethrough is a mark that the newline key closes before its new line and opens again after
 *   its new marker, as the editor's Enter does;
 * - a bare web address is a unit of an item's words that the keys keep whole, with the caret at
 *   its edge.
 * The bare addresses' transform is left out: it finds more addresses in the text after the parse,
 * and the links it makes, and the text around them, have no place in the source.
 *
 * The editor reads a body with more (`./remark-plugins.ts`). This reading leaves out:
 * - GFM's task boxes. The keys read a task's box as the first words of its item: they keep the
 *   box the person wrote, give a new item an empty box with the caret after it, and read a box
 *   alone on its marker line as words until words follow it, as GFM reads it there. The task
 *   extension would take the box out of the item's words, and `remarkTaskCheckOutsideItem` only
 *   corrects that extension.
 * - Container directives. Dispatch's reading of a stored body reads a directive as its literal
 *   fence lines, and the keys escape a line that would open a directive rather than read one.
 */

import type { Options } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmStrikethroughFromMarkdown } from "mdast-util-gfm-strikethrough";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTable } from "micromark-extension-gfm-table";

export const TEXTAREA_BLOCK_EXTENSIONS: Options = {
  extensions: [
    frontmatter(["yaml"]),
    gfmFootnote(),
    gfmStrikethrough(),
    gfmAutolinkLiteral(),
    gfmTable(),
  ],
  mdastExtensions: [
    frontmatterFromMarkdown(["yaml"]),
    gfmFootnoteFromMarkdown(),
    gfmStrikethroughFromMarkdown(),
    { ...gfmAutolinkLiteralFromMarkdown(), transforms: [] },
    gfmTableFromMarkdown(),
  ],
};
