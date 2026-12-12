import { PICTURE_ACCEPT } from "@legion/contracts/dispatch-text-rules";
import { createField } from "@legion/design/dom";
import type { Ctx } from "@milkdown/kit/ctx";
import { type EditorState, Plugin } from "@milkdown/kit/prose/state";
import { isInTable } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import {
  EditorMenu,
  insertControl,
  type MenuChoice,
  positionMenuControl,
  registerMenuShortcut,
} from "./editor-menu";
import { insertHostOf, takeChosenFiles } from "./file-insertion";
import { type InsertBlock, insertBlockFits, insertBlockTransaction } from "./insert-blocks";
import { linkFitsAt, openLinkBox } from "./link-box";
import { dispatchAsOwnUndoStep } from "./shared-undo";
import { caretParagraph, run, runTableInsert, slashQuery, tableFitsAt } from "./table-commands";

const BLOCK_LABELS: Record<InsertBlock, string> = {
  "bullet-list": "Bullet list",
  "numbered-list": "Numbered list",
  "task-list": "Task list",
  "heading-1": "Heading 1",
  "heading-2": "Heading 2",
  "heading-3": "Heading 3",
  quote: "Quote",
  "code-block": "Code block",
  divider: "Divider",
};

interface Place {
  id: string;
  /** The Insert button and its key open the menu on an empty line, a slash its query. */
  trigger: "slash" | "button" | "key";
}

class InsertMenu {
  private readonly button: HTMLButtonElement;
  private readonly input: HTMLInputElement;
  private readonly choices: readonly MenuChoice[];
  private readonly unregisterShortcut: () => void;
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
    this.input = createField(box.ownerDocument, { ariaLabel: "Choose image" }).input;
    this.input.type = "file";
    this.input.accept = PICTURE_ACCEPT;
    this.input.hidden = true;
    this.input.addEventListener("change", this.change);
    box.append(this.input);
    this.choices = [
      { label: "Table", offered: tableFitsAt, pick: () => this.pickTable(ctx) },
      { label: "Image", pick: () => this.pickImage() },
      ...(Object.entries(BLOCK_LABELS) as [InsertBlock, string][]).map(([block, label]) => ({
        label,
        offered: (state: EditorState) => insertBlockFits(ctx, state, block),
        pick: () => this.pickBlock(ctx, block),
      })),
      { label: "Link", offered: linkFitsAt, pick: () => this.pickLink() },
    ];
    this.unregisterShortcut = registerMenuShortcut(view, () => this.open("key"));
    view.dom.addEventListener("focus", this.update);
    view.dom.addEventListener("blur", this.update);
    this.update();
  }

  open(trigger: Place["trigger"]): boolean {
    const $head = caretParagraph(this.view.state);
    const id = $head && blockIdOf($head.parent);
    if (!id) return false;
    const place = { id, trigger };
    if (this.query(place) === undefined) return false;
    const menu = new EditorMenu(this.view, this.box, this.button);
    this.opened = { ...place, menu };
    this.update();
    return menu.isOpen;
  }

  private query(place: Place): string | undefined {
    const { view } = this;
    if (!view.editable || !insertHostOf(view)) return;
    const $head = caretParagraph(view.state);
    if (!$head || blockIdOf($head.parent) !== place.id) return;
    const empty = $head.parent.content.size === 0;
    if (place.trigger !== "slash") {
      if (empty && !isInTable(view.state)) return "";
      return;
    }
    if (!empty) return slashQuery($head)?.toLowerCase();
  }

  /** Whether the Insert button or its key opened the menu, still open on the empty line. */
  isOpenOnEmptyLine(): boolean {
    const { opened } = this;
    return !!opened?.menu.isOpen && opened.trigger !== "slash" && this.query(opened) === "";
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
              choice.label.toLowerCase().startsWith(query) && (choice.offered?.(view.state) ?? true)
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

  /** A pick that opens a chooser starts it on the line without the menu's query. */
  private clearSlashQuery(opened: Place): void {
    if (opened.trigger !== "slash") return;
    const { view } = this;
    const { $head } = view.state.selection;
    dispatchAsOwnUndoStep(view, view.state.tr.delete($head.start(), $head.end()));
  }

  private pickImage(): void {
    const { view, opened, input } = this;
    if (!opened || this.query(opened) === undefined) return;
    this.clearSlashQuery(opened);
    const $head = caretParagraph(view.state);
    if ($head?.parent.content.size !== 0 || blockIdOf($head.parent) !== opened.id) return;
    view.focus();
    this.chosenLine = opened.id;
    input.value = "";
    input.click();
  }

  private pickBlock(ctx: Ctx, block: InsertBlock): void {
    const { view, opened } = this;
    if (!opened || view.isDestroyed || this.query(opened) === undefined) return;
    run(view, insertBlockTransaction(ctx, view.state, block));
    view.focus();
  }

  private pickLink(): void {
    const { view, opened } = this;
    if (!opened || this.query(opened) === undefined) return;
    this.clearSlashQuery(opened);
    const { head } = view.state.selection;
    openLinkBox(view, { from: head, to: head });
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
    this.unregisterShortcut();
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
        if (from !== to || !controller || !view.editable || !insertHostOf(view)) return false;
        const $head = caretParagraph(view.state);
        if ($head?.pos !== from || $head.parent.content.size !== 0) return false;
        if (text === "/") {
          view.dispatch(insert());
        } else if (controller.isOpenOnEmptyLine() && /^\p{L}+$/u.test(text)) {
          // A letter typed into the menu that the Insert button or its key opened starts its
          // query, which the line shows as a slash query.
          view.dispatch(view.state.tr.insertText(`/${text}`, from, to));
        } else {
          return false;
        }
        controller.open("slash");
        return true;
      },
    },
  });
});
