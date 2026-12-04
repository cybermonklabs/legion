import type { Ctx } from "@milkdown/kit/ctx";
import { type EditorState, Plugin } from "@milkdown/kit/prose/state";
import { isInTable } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { EditorMenu, insertControl, type MenuChoice, positionMenuControl } from "./editor-menu";
import { insertHostOf, takeChosenFiles } from "./file-insertion";
import { separateUndoStep } from "./shared-undo";
import { runTableInsert, tableFitsAt } from "./table-commands";

function caretParagraph(state: EditorState) {
  const { $head, empty } = state.selection;
  if (empty && $head.parent.type === state.schema.nodes.paragraph) return $head;
}

interface Place {
  id: string;
  trigger: "slash" | "button";
}

class InsertMenu {
  private readonly button: HTMLButtonElement;
  private readonly input: HTMLInputElement;
  private readonly choices: readonly MenuChoice[];
  private opened: (Place & { menu: EditorMenu }) | undefined;
  private chosenLine: string | null = null;

  constructor(
    private readonly view: EditorView,
    private readonly box: HTMLElement,
    ctx: Ctx
  ) {
    this.button = insertControl(box, "Insert", "M10 4v12M4 10h12");
    this.button.addEventListener("click", () => {
      if (!this.button.hidden) this.open("button");
    });
    this.input = box.ownerDocument.createElement("input");
    this.input.type = "file";
    this.input.accept = "image/png,image/jpeg,image/gif,image/webp";
    this.input.hidden = true;
    this.input.addEventListener("change", this.change);
    box.append(this.input);
    this.choices = [
      { label: "Table", pick: () => this.pickTable(ctx) },
      { label: "Image", pick: () => this.pickImage() },
    ];
    view.dom.addEventListener("focus", this.update);
    view.dom.addEventListener("blur", this.update);
    this.update();
  }

  open(trigger: Place["trigger"]): void {
    const $head = caretParagraph(this.view.state);
    const id = $head && blockIdOf($head.parent);
    if (!id) return;
    const place = { id, trigger };
    if (this.query(place) === undefined) return;
    this.opened = { ...place, menu: new EditorMenu(this.view, this.box, this.button) };
    this.update();
  }

  private query(place: Place): string | undefined {
    const { view } = this;
    if (!view.editable || !insertHostOf(view)) return;
    const $head = caretParagraph(view.state);
    if (!$head || blockIdOf($head.parent) !== place.id) return;
    const { parent, parentOffset } = $head;
    if (place.trigger === "button") {
      if (parent.content.size === 0 && !isInTable(view.state)) return "";
      return;
    }
    if (parentOffset !== parent.content.size) return;
    const text = parent.textContent;
    if (text.length === parentOffset && text.startsWith("/")) return text.slice(1).toLowerCase();
  }

  update = (): void => {
    const { view } = this;
    const $head = view.editable && insertHostOf(view) ? caretParagraph(view.state) : undefined;
    const show = !!(
      $head &&
      $head.parent.content.size === 0 &&
      !isInTable(view.state) &&
      view.hasFocus()
    );
    this.button.hidden = !show;
    if (show && $head) {
      const { left, top, bottom } = view.coordsAtPos($head.pos);
      positionMenuControl(this.button, this.box, left, (top + bottom) / 2, () => left);
    }
    const opened = this.opened;
    if (!opened?.menu.isOpen) return;
    const query = this.query(opened);
    const choices =
      query === undefined
        ? []
        : this.choices.filter(
            (choice) =>
              choice.label.toLowerCase().startsWith(query) &&
              (choice.label !== "Table" || tableFitsAt(view.state))
          );
    if (choices.length === 0) {
      opened.menu.close();
      return;
    }
    const caret = view.coordsAtPos(view.state.selection.head);
    opened.menu.update(choices, caret.left, caret.bottom);
  };

  private pickTable(ctx: Ctx): void {
    const { view } = this;
    if (!this.opened || this.query(this.opened) === undefined) return;
    runTableInsert(view, ctx);
    view.focus();
  }

  private pickImage(): void {
    const { view, opened, input } = this;
    if (!opened || this.query(opened) === undefined) return;
    if (opened.trigger === "slash") {
      const { $head } = view.state.selection;
      separateUndoStep(view);
      view.dispatch(view.state.tr.delete($head.start(), $head.end()));
      separateUndoStep(view);
    }
    const $head = caretParagraph(view.state);
    if ($head?.parent.content.size !== 0 || blockIdOf($head.parent) !== opened.id) return;
    view.focus();
    this.chosenLine = opened.id;
    input.value = "";
    input.click();
  }

  private change = (): void => {
    const { chosenLine, view } = this;
    this.chosenLine = null;
    if (!chosenLine || view.isDestroyed || !view.editable || !insertHostOf(view)) return;
    const $head = caretParagraph(view.state);
    const { files } = this.input;
    if (
      files?.length &&
      $head?.parent.content.size === 0 &&
      blockIdOf($head.parent) === chosenLine
    ) {
      takeChosenFiles(view, Array.from(files));
    }
  };

  destroy(): void {
    this.opened?.menu.close();
    this.chosenLine = null;
    this.view.dom.removeEventListener("focus", this.update);
    this.view.dom.removeEventListener("blur", this.update);
    this.button.remove();
    this.input.remove();
  }
}

export const insertMenuPlugin = $prose((ctx) => {
  let controller: InsertMenu | undefined;
  return new Plugin({
    view(view) {
      const box = view.dom.parentElement;
      if (!box) return {};
      controller = new InsertMenu(view, box, ctx);
      return controller;
    },
    props: {
      handleTextInput(view, from, to, text, insert) {
        if (text !== "/" || from !== to || !controller || !view.editable || !insertHostOf(view)) {
          return false;
        }
        const $head = caretParagraph(view.state);
        if ($head?.pos !== from || $head.parent.content.size !== 0) return false;
        view.dispatch(insert());
        controller.open("slash");
        return true;
      },
    },
  });
});
