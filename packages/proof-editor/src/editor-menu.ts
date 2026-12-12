import { keydownHandler } from "@milkdown/prose/keymap";
import type { EditorState } from "@milkdown/prose/state";
import type { EditorView } from "@milkdown/prose/view";

const menus = new WeakMap<EditorView, EditorMenu>();
const shortcuts = new WeakMap<EditorView, Set<() => boolean>>();
/** The next reason note's id, unique in the page, so two menus' notes never share one. */
let nextNoteId = 1;
const menuShortcutKeyDown = keydownHandler({
  // The table menu opens in a table, and the insert menu on an empty line.
  "Mod-/": (_state, _dispatch, view) => {
    for (const open of (view && shortcuts.get(view)) ?? []) if (open()) return true;
    return false;
  },
});

export function registerMenuShortcut(view: EditorView, open: () => boolean): () => void {
  const opens = shortcuts.get(view) ?? new Set<() => boolean>();
  shortcuts.set(view, opens);
  opens.add(open);
  return () => {
    opens.delete(open);
  };
}

export function menuKeyDown(view: EditorView, event: KeyboardEvent): boolean {
  if (!view.editable || view.isDestroyed || event.isComposing) return false;
  if (menuShortcutKeyDown(view, event)) return true;
  if (event.ctrlKey || event.metaKey || event.altKey || event.shiftKey) return false;
  return menus.get(view)?.keyDown(event.key) ?? false;
}

export interface MenuChoice {
  label: string;
  offered?(state: EditorState): boolean;
  /** Why the item takes no pick now, or undefined while it takes one. The menu reads it at each
   *  `update`, where it marks the item `aria-disabled` and describes it by the reason, and again
   *  at a pick, which it refuses then and stays open. */
  disabled?(): string | undefined;
  pick(): void;
}

export function insertControl(box: HTMLElement, name: string, iconPath: string): HTMLButtonElement {
  const { ownerDocument: doc } = box;
  const button = doc.createElement("button");
  button.type = "button";
  button.tabIndex = -1;
  button.className = "proof-editor-menu-trigger";
  button.hidden = true;
  button.setAttribute("aria-label", name);
  button.setAttribute("aria-haspopup", "menu");
  button.setAttribute("aria-expanded", "false");
  const svg = doc.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("viewBox", "0 0 20 20");
  const path = doc.createElementNS(svg.namespaceURI, "path");
  path.setAttribute("d", iconPath);
  svg.append(path);
  button.append(svg);
  keepEditorFocus(button);
  box.append(button);
  return button;
}

function keepEditorFocus(button: HTMLButtonElement): void {
  const keep = (event: Event) => event.preventDefault();
  button.addEventListener("pointerdown", keep);
  button.addEventListener("mousedown", keep);
}

/** The room `positionMenuControl` leaves between a control and the line it stands beside. */
export const MENU_CONTROL_GAP = 4;

/** Where what stands beside `box` stops being seen sideways: the nearest clipping ancestor's
 *  inner edges, with the right edge capped at the viewport, or the viewport without one. */
export function sidewaysClip(box: HTMLElement): { left: number; right: number } {
  const editorWindow = box.ownerDocument.defaultView;
  const viewportRight = box.ownerDocument.documentElement.clientWidth;
  for (
    let ancestor = box.parentElement;
    editorWindow && ancestor;
    ancestor = ancestor.parentElement
  ) {
    const { overflowX } = editorWindow.getComputedStyle(ancestor);
    if (overflowX && overflowX !== "visible") {
      const left = ancestor.getBoundingClientRect().left + ancestor.clientLeft;
      return { left, right: Math.min(left + ancestor.clientWidth, viewportRight) };
    }
  }
  return { left: 0, right: viewportRight };
}

export function positionMenuControl(
  button: HTMLButtonElement,
  box: HTMLElement,
  left: number,
  lineMiddle: number,
  fallbackLeft: (width: number) => number
): void {
  const bounds = box.getBoundingClientRect();
  const clipLeft = sidewaysClip(box).left;
  const width = button.offsetWidth;
  const controlLeft =
    left - clipLeft >= width + MENU_CONTROL_GAP
      ? left - width - MENU_CONTROL_GAP
      : fallbackLeft(width);
  button.style.left = `${controlLeft - bounds.left - box.clientLeft + box.scrollLeft}px`;
  button.style.top = `${lineMiddle - bounds.top - box.clientTop + box.scrollTop}px`;
}

/** The box holds at most one menu. The editable, not the menu, keeps the keyboard focus. */
export class EditorMenu {
  private readonly dom: HTMLDivElement;
  private readonly view: EditorView;
  private readonly trigger: HTMLButtonElement;
  private choices: readonly MenuChoice[] = [];
  private buttons: HTMLButtonElement[] = [];
  /** The hidden note of each reason an item is disabled for, which its `aria-describedby` names. */
  private readonly notes = new Map<string, HTMLElement>();
  private active = 0;

  constructor(view: EditorView, box: HTMLElement, trigger: HTMLButtonElement) {
    menus.get(view)?.close();
    this.view = view;
    this.trigger = trigger;
    this.dom = box.ownerDocument.createElement("div");
    this.dom.className = "proof-editor-menu";
    this.dom.setAttribute("role", "menu");
    this.dom.setAttribute("aria-label", trigger.getAttribute("aria-label") ?? "");
    box.append(this.dom);
    trigger.setAttribute("aria-expanded", "true");
    menus.set(view, this);
  }

  get isOpen(): boolean {
    return menus.get(this.view) === this;
  }

  update(choices: readonly MenuChoice[], left: number, bottom: number): void {
    if (!this.isOpen) return;
    if (
      choices.length !== this.choices.length ||
      choices.some((item, i) => item !== this.choices[i])
    ) {
      const prior = this.choices[this.active];
      this.choices = choices;
      this.buttons = choices.map((item, i) => {
        const button = this.dom.ownerDocument.createElement("button");
        button.type = "button";
        button.tabIndex = -1;
        button.setAttribute("role", "menuitem");
        button.textContent = item.label;
        keepEditorFocus(button);
        button.addEventListener("click", () => {
          if (this.buttons[i] === button) this.pick(i);
        });
        return button;
      });
      this.dom.replaceChildren(...this.buttons, ...this.notes.values());
      this.activate(Math.max(choices.indexOf(prior), 0));
    }
    this.markDisabled();
    const box = this.dom.parentElement;
    if (!box) return;
    const bounds = box.getBoundingClientRect();
    const x = left - bounds.left - box.clientLeft + box.scrollLeft;
    this.dom.style.left = `${Math.max(0, Math.min(x, box.clientWidth - this.dom.offsetWidth))}px`;
    this.dom.style.top = `${bottom - bounds.top - box.clientTop + box.scrollTop + 4}px`;
  }

  private activate(index: number): void {
    this.buttons[this.active]?.removeAttribute("data-active");
    this.active = index;
    this.buttons[index]?.setAttribute("data-active", "");
  }

  /** Marks each item whose choice takes no pick now `aria-disabled`, with its reason on `title`
   *  and described by its note, and takes all three off the others. Unused notes go. */
  private markDisabled(): void {
    this.buttons.forEach((button, index) => {
      const reason = this.choices[index]?.disabled?.();
      if (reason === undefined) {
        button.removeAttribute("aria-disabled");
        button.removeAttribute("aria-describedby");
        button.removeAttribute("title");
      } else {
        button.setAttribute("aria-disabled", "true");
        button.setAttribute("aria-describedby", this.note(reason).id);
        button.setAttribute("title", reason);
      }
    });
    for (const [reason, note] of this.notes) {
      if (this.buttons.some((button) => button.getAttribute("aria-describedby") === note.id)) {
        continue;
      }
      note.remove();
      this.notes.delete(reason);
    }
  }

  /** The hidden note that holds `reason`, which the accessible description of an item reads. */
  private note(reason: string): HTMLElement {
    let note = this.notes.get(reason);
    if (note === undefined) {
      note = this.dom.ownerDocument.createElement("span");
      note.id = `proof-editor-menu-reason-${nextNoteId++}`;
      note.hidden = true;
      note.textContent = reason;
      this.dom.append(note);
      this.notes.set(reason, note);
    }
    return note;
  }

  private pick(index: number): void {
    const item = this.choices[index];
    // A disabled item runs nothing, and the menu stays open.
    if (!item || !this.isOpen || item.disabled?.() !== undefined) return;
    this.close();
    item.pick();
  }

  keyDown(key: string): boolean {
    switch (key) {
      case "ArrowUp":
      case "ArrowDown": {
        const delta = key === "ArrowDown" ? 1 : -1;
        this.activate((this.active + delta + this.choices.length) % this.choices.length);
        return true;
      }
      case "Enter":
        this.pick(this.active);
        return true;
      case "Escape":
        this.close();
        this.view.focus();
        return true;
      default:
        return false;
    }
  }

  close(): void {
    if (!this.isOpen) return;
    menus.delete(this.view);
    this.trigger.setAttribute("aria-expanded", "false");
    this.dom.remove();
  }
}
