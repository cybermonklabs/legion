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
  MENU_CONTROL_GAP,
  type MenuChoice,
  positionMenuControl,
  registerTableMenuShortcut,
  sidewaysClip,
} from "./editor-menu";
import { insertHostOf } from "./file-insertion";
import { runTableAction, type TableItem, tableItems } from "./table-commands";
import { TABLE_FRAME_MARKS } from "./table-frame-dom";
import {
  type EditorTableFrame,
  editorTableFrames,
  hearFreezes,
  tableIsFrozen,
} from "./table-frame-view";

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

/** Whether `view` draws the table menu's control: an editable editor with a host for files. */
function drawsTableMenu(view: EditorView): boolean {
  return !view.isDestroyed && view.editable && insertHostOf(view) !== undefined;
}

function caretTable(view: EditorView): TableAnchor | undefined {
  if (!drawsTableMenu(view)) return;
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

/** The control's width as its sheet sets it, read the same way whether it shows or not, since a
 *  hidden control has no box: its `width`, or its `min-width` where that is larger, with its
 *  padding and border where its content sizes its box. */
function controlWidth(control: HTMLElement): number {
  const style = control.ownerDocument.defaultView?.getComputedStyle(control);
  if (style === undefined) return 0;
  const px = (value: string) => Number.parseFloat(value) || 0;
  const edges =
    style.boxSizing === "border-box"
      ? 0
      : px(style.paddingLeft) +
        px(style.paddingRight) +
        px(style.borderLeftWidth) +
        px(style.borderRightWidth);
  return Math.max(px(style.width), px(style.minWidth)) + edges;
}

/** How far `ControlGutters` moved `frame`'s edges: its left edge right, and its right edge right
 *  into the free room past it. */
interface Margins {
  left: number;
  right: number;
}

/** The margins `ControlGutters` set on `frame`: none where it set none. */
function marginsOf(frame: HTMLElement): Margins {
  return {
    left: Number.parseFloat(frame.style.marginLeft) || 0,
    right: -(Number.parseFloat(frame.style.marginRight) || 0),
  };
}

/** Sets `frame`'s margins to `margins`, none for 0, and answers whether they changed. */
function setMargins(frame: HTMLElement, margins: Margins): boolean {
  const left = margins.left === 0 ? "" : `${margins.left}px`;
  const right = margins.right === 0 ? "" : `${-margins.right}px`;
  if (frame.style.marginLeft === left && frame.style.marginRight === right) return false;
  frame.style.marginLeft = left;
  frame.style.marginRight = right;
  return true;
}

/**
 * The room the table menu's control stands in at the left of each table the editor frames, where
 * the page leaves less than the control and its gap (`positionMenuControl`): a phone's 24 px
 * beside its 44 px control. Without it the control stands over the first cell's words, and a tap
 * on them presses the control. The room is a left margin on the frame, so the frame, its table
 * and its scroll box start right of the control, and the columns keep their widths. Where the
 * page leaves free room at the frame's right, up to the clipping edge or the window's, a negative
 * right margin takes as much of it as the left margin took, so the box keeps the width it had: a
 * phone's frame spans 48..390 rather than 24..366.
 *
 * The room holds while the editor draws the control (`drawsTableMenu`), wherever the caret is and
 * while a table is frozen, so a tap or a sort moves no table; it goes with the control. A view
 * update gives it at once where a table mounted or went, or the control came or went, since the
 * last reading; a resize of the editable or of the window reads every table again at the next
 * animation frame. Each reading reads every table before it writes any margin, and takes the
 * frame's own margins off the edges it reads, so the room a table needs never depends on the
 * room it has: a reading that a write of its own leads to writes nothing.
 */
class ControlGutters {
  /** The tables the last reading gave room to: none while the editor draws no control. */
  private given: readonly EditorTableFrame[] = [];
  /** The animation frame of the reading a resize asked for, until it runs. */
  private due: number | undefined;
  private readonly editorWindow: Document["defaultView"];
  private readonly resizes: ResizeObserver | undefined;

  constructor(
    private readonly view: EditorView,
    private readonly box: HTMLElement,
    private readonly control: HTMLButtonElement,
    /** Draws the control again once a margin moved, since it stands beside its table. */
    private readonly moved: () => void
  ) {
    this.editorWindow = view.dom.ownerDocument.defaultView;
    this.resizes = this.editorWindow
      ? new this.editorWindow.ResizeObserver(this.schedule)
      : undefined;
    this.resizes?.observe(view.dom);
    this.editorWindow?.addEventListener("resize", this.schedule);
  }

  /** Gives the room again where the tables or the control changed since the last reading. */
  update(): void {
    const tables = drawsTableMenu(this.view) ? editorTableFrames(this.view) : [];
    const same =
      tables.length === this.given.length &&
      tables.every((table, index) => table === this.given[index]);
    if (!same) this.give(tables);
  }

  destroy(): void {
    if (this.due !== undefined) this.editorWindow?.cancelAnimationFrame(this.due);
    this.resizes?.disconnect();
    this.editorWindow?.removeEventListener("resize", this.schedule);
    this.give([]);
  }

  private readonly schedule = (): void => {
    if (this.due !== undefined || this.view.isDestroyed || this.editorWindow === null) return;
    this.due = this.editorWindow.requestAnimationFrame(() => {
      this.due = undefined;
      const tables = drawsTableMenu(this.view) ? editorTableFrames(this.view) : [];
      if (this.give(tables)) this.moved();
    });
  };

  /** Gives each of `tables` the room it needs now and takes the margin off every other table
   *  the last reading gave room to; answers whether a margin moved. */
  private give(tables: readonly EditorTableFrame[]): boolean {
    // An editable the page does not lay out, hidden while it builds, has no room to read: the
    // resize that shows it reads it again.
    const laidOut = tables.length > 0 && this.view.dom.getClientRects().length > 0;
    const clip = laidOut ? sidewaysClip(this.box) : { left: 0, right: 0 };
    // Where the room must reach: the clipping edge, then the control and its gap.
    const roomEnd = laidOut ? clip.left + controlWidth(this.control) + MENU_CONTROL_GAP : 0;
    const needs = tables.map(({ frame, scrollBox }): Margins => {
      const given = marginsOf(frame);
      if (!laidOut) return given;
      const box = scrollBox.getBoundingClientRect();
      const left = Math.max(0, Math.ceil(roomEnd - (box.left - given.left)));
      const free = Math.floor(clip.right - (box.right - given.right));
      return { left, right: Math.max(0, Math.min(left, free)) };
    });
    let moved = false;
    for (const table of this.given) {
      if (!tables.includes(table)) moved = setMargins(table.frame, { left: 0, right: 0 }) || moved;
    }
    tables.forEach(({ frame }, index) => {
      moved = setMargins(frame, needs[index] ?? { left: 0, right: 0 }) || moved;
    });
    this.given = tables;
    return moved;
  }
}

class TableMenu {
  private readonly button: HTMLButtonElement;
  private readonly choices: Map<TableItem, MenuChoice> = new Map();
  private readonly unregisterShortcut: () => void;
  private readonly unhearFreezes: () => void;
  private readonly gutters: ControlGutters;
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
    this.gutters = new ControlGutters(view, box, this.button, () => this.update());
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
    this.gutters.update();
    const caret = caretTable(this.view);
    this.button.hidden = !caret;
    const opened = this.opened;
    if (opened?.menu.isOpen && !stillAtTable(opened, caret)) opened.menu.close();
    if (!caret) return;
    const frozen = tableIsFrozen(this.view, caret.table);
    // A frozen frame hides the caret's body row, but keeps its header row shown.
    const row = frozen ? caret.table.rows[0] : caret.row;
    const tableLeft = caret.table.getBoundingClientRect().left;
    const scrollBox = caret.table.closest(`[${TABLE_FRAME_MARKS.scroll}]`);
    const left = Math.max(tableLeft, scrollBox?.getBoundingClientRect().left ?? tableLeft);
    const { top, bottom } = row.getBoundingClientRect();
    positionMenuControl(this.button, this.box, left, (top + bottom) / 2, (width) => {
      const firstCell = row.firstElementChild;
      if (!firstCell) return Math.max(0, left - width);
      const style = firstCell.ownerDocument.defaultView?.getComputedStyle(firstCell);
      const paddingLeft = Number.parseFloat(style?.paddingLeft ?? "") || 0;
      // Keep the first cell's inset at the visible edge, not its scrolled-off position.
      const cellLeft = firstCell.getBoundingClientRect().left + left - tableLeft;
      return Math.max(0, cellLeft + firstCell.clientLeft + paddingLeft - width);
    });
    if (!opened?.menu.isOpen) return;
    this.disabledReason = frozen ? FROZEN_REASON : undefined;
    const choices: MenuChoice[] = [];
    for (const item of tableItems(this.view.state)) {
      const choice = this.choices.get(item);
      if (choice) choices.push(choice);
    }
    if (choices.length) opened.menu.update(choices, left, bottom);
    else opened.menu.close();
  }

  destroy(): void {
    this.gutters.destroy();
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
