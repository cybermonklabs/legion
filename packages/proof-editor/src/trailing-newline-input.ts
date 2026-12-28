import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";

export const trailingNewlineInputPlugin = $prose(
  () =>
    new Plugin({
      props: {
        handleDOMEvents: {
          beforeinput(view, event) {
            if (event.inputType !== "insertText" || !event.data || view.composing) return false;
            const { selection } = view.state;
            const { $from, $to, from, to } = selection;
            if (selection.empty || !$from.sameParent($to) || !$from.parent.isTextblock)
              return false;
            if ($to.parentOffset !== $to.parent.content.size) return false;
            const wholeLastLine = $from.parent.textBetween(0, $from.parentOffset).endsWith("\n");
            const item = $from.node(-1);
            const wholeTaskParagraph =
              $from.parentOffset === 0 &&
              $from.parent.type.name === "paragraph" &&
              item.type.name === "list_item" &&
              item.attrs.checked != null;
            if (!wholeLastLine && !wholeTaskParagraph) return false;
            const text = event.data;
            const insert = () => view.state.tr.insertText(text, from, to);
            if (
              !view.someProp("handleTextInput", (handle) => handle(view, from, to, text, insert))
            ) {
              // through until the selection change.
              view.dispatch(insert().scrollIntoView());
            }
            event.preventDefault();
            return true;
          },
        },
      },
    })
);
