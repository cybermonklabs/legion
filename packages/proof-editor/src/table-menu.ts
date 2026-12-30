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
  onMenuControlResize,
  positionMenuControl,
  registerMenuShortcut,
  shownLeftEdge,
} from "./editor-menu";
import { insertHostOf } from "./file-insertion";
import { runTableAction, type TableItem, tableItems } from "./table-commands";

const LABELS: Record<TableItem, string> = {
  "add-row-above": "Add row above",
  "add-row-below": "Add row below",
  "add-column-left": "Add column left",
  "add-column-right": "Add column right",
  "delete-row": "Delete row",
  "delete-column": "Delete column",
};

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
  private readonly stopWatchingSize: () => void;
  private opened: OpenTable | undefined;

  constructor(
    private readonly view: EditorView,
    private readonly box: HTMLElement,
    ctx: Ctx
  ) {
    this.button = insertControl(box, "Edit table", "table");
    this.button.addEventListener("click", this.open);
    this.unregisterShortcut = registerMenuShortcut(view, this.open);
    for (const [item, label] of Object.entries(LABELS) as [TableItem, string][]) {
      this.choices.set(item, {
        label,
        pick: () => {
          if (!this.opened || !stillAtTable(this.opened, caretTable(view))) return;
          runTableAction(view, ctx, item);
          view.focus();
        },
      });
    }
    this.update();
    this.stopWatchingSize = onMenuControlResize(view, this.button, () => this.update());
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
    const boxLeft = shownLeftEdge(this.box);
    const shownLeft = Math.max(left, boxLeft);
    positionMenuControl(this.button, this.box, left, (top + bottom) / 2, (width) => {
      const firstCell = caret.row.firstElementChild;
      if (!firstCell) return shownLeft - width;
      const style = firstCell.ownerDocument.defaultView?.getComputedStyle(firstCell);
      const paddingLeft = Number.parseFloat(style?.paddingLeft ?? "") || 0;
      const cellLeft = firstCell.getBoundingClientRect().left + caret.table.scrollLeft;
      const textLeft = cellLeft + firstCell.clientLeft + paddingLeft;
      const caretLeft = this.view.coordsAtPos(this.view.state.selection.head).left;
      const right = left < boxLeft ? boxLeft + width : textLeft;
      return Math.max(shownLeft, Math.min(right, caretLeft)) - width;
    });
    if (!opened?.menu.isOpen) return;
    const choices: MenuChoice[] = [];
    for (const item of tableItems(this.view.state)) {
      const choice = this.choices.get(item);
      if (choice) choices.push(choice);
    }
    if (choices.length) opened.menu.update(choices, shownLeft, bottom);
    else opened.menu.close();
  }

  destroy(): void {
    this.opened?.menu.close();
    this.unregisterShortcut();
    this.stopWatchingSize();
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
