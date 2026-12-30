import { type Command, TextSelection } from "@milkdown/kit/prose/state";
import { $useKeymap } from "@milkdown/kit/utils";

const insertBreakBeforeTheLast: Command = (state, dispatch) => {
  const { selection, tr } = state;
  if (!(selection instanceof TextSelection) || selection.$cursor == null) return false;
  const { parent, parentOffset } = selection.$cursor;
  const last = parent.lastChild;
  if (last?.type.name !== "hardbreak" || parentOffset === parent.content.size) return false;
  dispatch?.(
    tr.setMeta("hardbreak", true).replaceSelectionWith(last.type.create()).scrollIntoView()
  );
  return true;
};

/**
 * Shift+Enter in a block that ends with a line break, the caret before that break. Milkdown's own
 * command takes the caret to stand right behind the break there, and replaces whatever character
 * is before it with a new paragraph.
 */
export const breakBeforeTheLastKeymap = $useKeymap("breakBeforeTheLast", {
  InsertBreakBeforeTheLast: {
    shortcuts: "Shift-Enter",
    priority: 60,
    command: () => insertBreakBeforeTheLast,
  },
});
