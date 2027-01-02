import remarkParse from "remark-parse";
import { unified } from "unified";
import { applyParseRemarkPlugins } from "./remark-plugins.js";

export const engineReader = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "refuse",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});
