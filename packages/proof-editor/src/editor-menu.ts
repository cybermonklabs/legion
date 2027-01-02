import {
  createButton,
  createMenuItem,
  createMenuList,
  highlightMenuItem,
  type IconName,
} from "@legion/design/dom";
import { keydownHandler } from "@milkdown/prose/keymap";
import type { EditorState } from "@milkdown/prose/state";
import type { EditorView } from "@milkdown/prose/view";
import { resizeObserverOf } from "./scroller-names";

const menus = new WeakMap<EditorView, EditorMenu>();
const shortcuts = new WeakMap<EditorView, Set<() => boolean>>();
const menuShortcutKeyDown = keydownHandler({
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
  refusal?(): string | undefined;
  pick(): void;
}

export function insertControl(box: HTMLElement, name: string, icon: IconName): HTMLButtonElement {
  const button = createButton(box.ownerDocument, { icon, look: "secondary", name });
  button.tabIndex = -1;
  button.classList.add("proof-editor-menu-trigger");
  button.hidden = true;
  button.setAttribute("aria-haspopup", "menu");
  button.setAttribute("aria-expanded", "false");
  keepEditorFocus(button);
  box.append(button);
  return button;
}

function keepEditorFocus(control: HTMLElement): void {
  const keep = (event: Event) => event.preventDefault();
  control.addEventListener("pointerdown", keep);
  control.addEventListener("mousedown", keep);
}

export function onMenuControlResize(
  view: EditorView,
  button: HTMLButtonElement,
  place: () => void
): () => void {
  const Sizes = resizeObserverOf(view);
  if (Sizes === undefined) return () => undefined;
  const sizes = new Sizes(place);
  sizes.observe(button);
  return () => sizes.disconnect();
}

export function positionMenuControl(
  button: HTMLButtonElement,
  box: HTMLElement,
  left: number,
  lineMiddle: number,
  fallbackLeft: (width: number) => number
): void {
  const bounds = box.getBoundingClientRect();
  const editorWindow = box.ownerDocument.defaultView;
  let clipLeft = 0;
  for (
    let ancestor = box.parentElement;
    editorWindow && ancestor;
    ancestor = ancestor.parentElement
  ) {
    const { overflowX } = editorWindow.getComputedStyle(ancestor);
    if (overflowX && overflowX !== "visible") {
      clipLeft = ancestor.getBoundingClientRect().left + ancestor.clientLeft;
      break;
    }
  }
  const width = button.offsetWidth;
  const target = Number.parseFloat(editorWindow?.getComputedStyle(button, "::before").width ?? "");
  const reach = Number.isFinite(target) ? Math.max(0, (target - width) / 2) : 0;
  const gap = 4 + reach;
  const controlLeft =
    left - clipLeft >= width + gap ? left - width - gap : fallbackLeft(width + reach);
  button.style.left = `${controlLeft - bounds.left - box.clientLeft + box.scrollLeft}px`;
  button.style.top = `${lineMiddle - bounds.top - box.clientTop + box.scrollTop}px`;
}

export class EditorMenu {
  private readonly dom: HTMLDivElement;
  private readonly view: EditorView;
  private readonly trigger: HTMLButtonElement;
  private choices: readonly MenuChoice[] = [];
  private buttons: HTMLButtonElement[] = [];
  private active = 0;

  constructor(view: EditorView, box: HTMLElement, trigger: HTMLButtonElement) {
    menus.get(view)?.close();
    this.view = view;
    this.trigger = trigger;
    this.dom = createMenuList(box.ownerDocument, {
      name: trigger.getAttribute("aria-label") ?? "",
    });
    this.dom.classList.add("proof-editor-menu");
    keepEditorFocus(this.dom);
    box.append(this.dom);
    trigger.setAttribute("aria-expanded", "true");
    box.ownerDocument.addEventListener("focusin", this.closeOnFocusElsewhere);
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
        const button = createMenuItem(this.dom.ownerDocument, { label: item.label });
        button.addEventListener("click", () => {
          if (this.buttons[i] === button) this.pick(i);
        });
        return button;
      });
      this.dom.replaceChildren(...this.buttons);
      this.activate(Math.max(choices.indexOf(prior), 0));
    }
    for (const [index, choice] of choices.entries()) {
      const refusal = choice.refusal?.();
      const button = this.buttons[index];
      if (refusal === undefined) {
        button.removeAttribute("aria-disabled");
        button.removeAttribute("aria-description");
      } else {
        button.setAttribute("aria-disabled", "true");
        button.setAttribute("aria-description", refusal);
      }
    }
    const box = this.dom.parentElement;
    if (!box) return;
    const bounds = box.getBoundingClientRect();
    const x = left - bounds.left - box.clientLeft + box.scrollLeft;
    this.dom.style.left = `${Math.max(0, Math.min(x, box.clientWidth - this.dom.offsetWidth))}px`;
    this.dom.style.top = `${bottom - bounds.top - box.clientTop + box.scrollTop + 4}px`;
  }

  private readonly closeOnFocusElsewhere = ({ target }: FocusEvent): void => {
    if (!this.dom.parentElement?.contains(target as Node)) this.close();
  };

  private activate(index: number): void {
    const prior = this.buttons[this.active];
    if (prior) highlightMenuItem(prior, false);
    this.active = index;
    const next = this.buttons[index];
    if (next) highlightMenuItem(next, true);
  }

  private pick(index: number): void {
    const item = this.choices[index];
    if (!item || !this.isOpen || item.refusal?.() !== undefined) return;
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
    this.dom.ownerDocument.removeEventListener("focusin", this.closeOnFocusElsewhere);
    this.dom.remove();
  }
}
