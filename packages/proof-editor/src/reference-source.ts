import remarkInlineLinks from "remark-inline-links";

interface SourceNode {
  type: string;
  children?: SourceNode[];
  position?: object;
  data?: object;
}

interface ReferenceSource {
  siblings: SourceNode[];
  index: number;
  source: SourceNode;
}

export function remarkInlineLinksWithSource() {
  const inline = remarkInlineLinks();
  const withSource = (tree: Parameters<typeof inline>[0], file?: { value?: unknown }): void => {
    // remark-inline-links reads only definitions and link and image references, and each opens
    // with a `[` of the Markdown, so a tree read from Markdown with none holds nothing it reads.
    if (typeof file?.value === "string" && !file.value.includes("[")) return;
    let references: ReferenceSource[] | undefined;
    const remember = (parent: SourceNode) => {
      if (parent.children === undefined) return;
      let index = 0;
      for (const source of parent.children) {
        // Definitions disappear; every other sibling keeps its replacement order.
        if (source.type === "definition") continue;
        if (source.type === "linkReference" || source.type === "imageReference") {
          references ??= [];
          references.push({ siblings: parent.children, index, source });
        }
        remember(source);
        index += 1;
      }
    };
    remember(tree);
    inline(tree);
    if (references === undefined) return;
    for (const { siblings, index, source } of references) {
      const replacement = siblings[index];
      const type = source.type === "imageReference" ? "image" : "link";
      if (replacement?.type !== type) continue;
      if (source.position !== undefined) replacement.position = source.position;
      if (source.data !== undefined) replacement.data = source.data;
    }
  };
  return withSource;
}
