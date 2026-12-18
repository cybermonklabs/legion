import type { BlockElementVersions, BlockSchema } from "@legion/contracts";

// This module imports nothing at run time, so a page that loads it with its first chunk does not
// load the editor's Markdown stack with it.

/** Whether an editor of schema version `version` may create `element`. */
export function creatable(version: number, element: BlockElementVersions | undefined): boolean {
  return (element?.creatable_since ?? 1) <= version;
}

/** Whether an editor of `schema` may create both math nodes: whether the build creates math. */
export function mathCreatable(schema: BlockSchema | undefined): boolean {
  return (
    schema !== undefined &&
    ["math_inline", "math_block"].every((name) => {
      const node = schema.nodes?.find((node) => node.name === name);
      return node !== undefined && creatable(schema.version, node);
    })
  );
}
