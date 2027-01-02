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
} from "./editor-menu";
import { insertMenusOf } from "./file-insertion";
import { runTableAction, type TableItem, tableItems } from "./table-commands";
import { frozenTable } from "./table-rows";

const LABELS: Record<TableItem, string> = {
  "add-row-above": "Add row above",
  "add-row-below": "Add row below",
  "add-column-left": "Add column left",
  "add-column-right": "Add column right",
  "delete-row": "Delete row",
  "delete-column": "Delete column",
};

const FROZEN =
  "To edit this table, clear the sort, search and filters. On a page you chose, press Edit table cells.";

interface TableAnchor {
  id: string;
  node: ProseMirrorNode;
  row: Element;
  table: HTMLTableElement;
}

function caretTable(view: EditorView): TableAnchor | undefined {
  if (view.isDestroyed || !view.editable || !insertMenusOf(view)) return;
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
  return undefined;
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
    view.dom.addEventListener("proof-table-view-change", this.refresh);
    this.unregisterShortcut = registerMenuShortcut(view, this.open);
    for (const [item, label] of Object.entries(LABELS) as [TableItem, string][]) {
      this.choices.set(item, {
        label,
        refusal: () => {
          const caret = caretTable(view);
          return caret !== undefined && frozenTable(caret.table) ? FROZEN : undefined;
        },
        pick: () => {
          const caret = caretTable(view);
          if (
            caret === undefined ||
            frozenTable(caret.table) ||
            !this.opened ||
            !stillAtTable(this.opened, caret)
          )
            return;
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

  private readonly refresh = () => this.update();

  update(): void {
    const caret = caretTable(this.view);
    this.button.hidden = !caret;
    const opened = this.opened;
    if (opened?.menu.isOpen && !stillAtTable(opened, caret)) opened.menu.close();
    if (!caret) return;
    const frozen = frozenTable(caret.table);
    const row = frozen ? caret.table.rows[0] : caret.row;
    if (row === undefined) return;
    const scrollBox =
      caret.table.closest<HTMLElement>("[data-markdown-table-scroll]") ?? caret.table;
    const { left } = scrollBox.getBoundingClientRect();
    const { top, bottom } = row.getBoundingClientRect();
    positionMenuControl(this.button, this.box, left, (top + bottom) / 2, (width) => {
      const firstCell = row.firstElementChild;
      if (!firstCell) return left - width;
      const style = firstCell.ownerDocument.defaultView?.getComputedStyle(firstCell);
      const paddingLeft = Number.parseFloat(style?.paddingLeft ?? "") || 0;
      const cellLeft = firstCell.getBoundingClientRect().left + scrollBox.scrollLeft;
      const textLeft = cellLeft + firstCell.clientLeft + paddingLeft;
      const caretLeft = frozen
        ? textLeft
        : this.view.coordsAtPos(this.view.state.selection.head).left;
      return Math.max(left, Math.min(textLeft, caretLeft)) - width;
    });
    if (!opened?.menu.isOpen) return;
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
    this.view.dom.removeEventListener("proof-table-view-change", this.refresh);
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
