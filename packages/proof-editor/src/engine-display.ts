import type { BlockSchema } from "./block-schema.js";
import type { TextForDisplay } from "./server-display.js";
import { createServerText } from "./server-text.js";

interface Texts {
  readonly texts: readonly TextForDisplay[];
}

export async function displayOps(blockSchema: BlockSchema) {
  const text = await createServerText(blockSchema);
  return {
    "display-trees": ({ texts }: Texts) => ({ trees: text.displayTrees(texts) }),
    "display-outlines": ({ texts }: Texts) => ({ outlines: text.displayOutlines(texts) }),
  };
}
