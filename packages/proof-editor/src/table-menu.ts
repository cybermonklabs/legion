import type { Ctx } from "@milkdown/kit/ctx";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin } from "@milkdown/kit/prose/state";
import { TableMap } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import {
  EditorMenu,
  insertControl,
  type MenuChoice,
  positionMenuControl,
  registerTableMenuShortcut,
} from "./editor-menu";
import { insertHostOf } from "./file-insertion";
import { runTableAction, type TableItem, tableItems } from "./table-commands";
import { hearFreezes, tableIsFrozen } from "./table-frame-view";

const LABELS: Record<TableItem, string> = {
  "add-row-above": "Add row above",
  "add-row-below": "Add row below",
  "add-column-left": "Add column left",
  "add-column-right": "Add column right",
  "delete-row": "Delete row",
  "delete-column": "Delete column",
};

/** Why every choice takes no pick while the caret's table is frozen: the frame's filter refuses
 *  each local change to it (`./table-frame-view.ts`). */
const FROZEN_REASON = "This table is sorted or filtered. Clear gives the edits back.";

interface TableAnchor {
  id: string;
  node: ProseMirrorNode;
  row: Element;
  table: HTMLTableElement;
}

function caretTable(view: EditorView): TableAnchor | undefined {
  if (view.isDestroyed || !view.editable || !insertHostOf(view)) return;
  const { $head, empty } = view.state.selection;
  if (!empty) return;
  let row: Element | undefined;
  for (let depth = $head.depth; depth > 0; --depth) {
    const node = $head.node(depth);
    if (node.type.spec.tableRole === "row") {
      const dom = view.nodeDOM($head.before(depth));
      if (dom?.nodeType === 1) row = dom as Element;
    } else if (node.type.spec.tableRole === "table") {
      const table = row?.closest("table");
      const id = blockIdOf(node);
      if (id && table && row) return { id, node, row, table };
      return;
    }
  }
}

interface OpenTable {
  id: string;
  width: number;
  height: number;
  menu: EditorMenu;
}

function stillAtTable(opened: OpenTable, caret: TableAnchor | undefined): boolean {
  if (caret?.id !== opened.id) return false;
  const { width, height } = TableMap.get(caret.node);
  return width === opened.width && height === opened.height;
}

class TableMenu {
  private readonly button: HTMLButtonElement;
  private readonly choices: Map<TableItem, MenuChoice> = new Map();
  private readonly unregisterShortcut: () => void;
  private readonly unhearFreezes: () => void;
  private opened: OpenTable | undefined;
  /** Why the open menu's choices take no pick, as its last update read it. */
  private disabledReason: string | undefined;

  constructor(
    private readonly view: EditorView,
    private readonly box: HTMLElement,
    ctx: Ctx
  ) {
    this.button = insertControl(box, "Edit table", "M3 4h14v12H3zM3 8h14M8 4v12M12 4v12");
    this.button.addEventListener("click", this.open);
    this.unregisterShortcut = registerTableMenuShortcut(view, this.open);
    // A freeze or a thaw dispatches no transaction: the open menu draws it at once.
    this.unhearFreezes = hearFreezes(view, () => {
      if (this.opened?.menu.isOpen) this.update();
    });
    for (const [item, label] of Object.entries(LABELS) as [TableItem, string][]) {
      this.choices.set(item, {
        label,
        disabled: () => this.disabledReason,
        pick: () => {
          const caret = caretTable(view);
          if (!this.opened || !caret || !stillAtTable(this.opened, caret)) return;
          if (tableIsFrozen(view, caret.table)) return;
          runTableAction(view, ctx, item);
          view.focus();
        },
      });
    }
    this.update();
  }

  private open = (): boolean => {
    const caret = caretTable(this.view);
    if (!caret) return false;
    const { width, height } = TableMap.get(caret.node);
    this.opened = {
      id: caret.id,
      width,
      height,
      menu: new EditorMenu(this.view, this.box, this.button),
    };
    this.update();
    return true;
  };

  update(): void {
    const caret = caretTable(this.view);
    this.button.hidden = !caret;
    const opened = this.opened;
    if (opened?.menu.isOpen && !stillAtTable(opened, caret)) opened.menu.close();
    if (!caret) return;
    const { left } = caret.table.getBoundingClientRect();
    const { top, bottom } = caret.row.getBoundingClientRect();
    positionMenuControl(this.button, this.box, left, (top + bottom) / 2, (width) => {
      const firstCell = caret.row.firstElementChild;
      if (!firstCell) return left - width;
      const style = firstCell.ownerDocument.defaultView?.getComputedStyle(firstCell);
      const paddingLeft = Number.parseFloat(style?.paddingLeft ?? "") || 0;
      return firstCell.getBoundingClientRect().left + firstCell.clientLeft + paddingLeft - width;
    });
    if (!opened?.menu.isOpen) return;
    this.disabledReason = tableIsFrozen(this.view, caret.table) ? FROZEN_REASON : undefined;
    const choices: MenuChoice[] = [];
    for (const item of tableItems(this.view.state)) {
      const choice = this.choices.get(item);
      if (choice) choices.push(choice);
    }
    if (choices.length) opened.menu.update(choices, left, bottom);
    else opened.menu.close();
  }

  destroy(): void {
    this.opened?.menu.close();
    this.unregisterShortcut();
    this.unhearFreezes();
    this.button.remove();
  }
}

export const tableMenuPlugin = $prose(
  (ctx) =>
    new Plugin({
      view(view) {
        const box = view.dom.parentElement;
        return box ? new TableMenu(view, box, ctx) : {};
      },
    })
);
