import type { Mark } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

import { asElement } from "./record-mark-target";
import { referenceAt } from "./reference-decorations";
import { REFERENCE_TITLE_CLASS } from "./reference-titles";

export type OpenLink = (
  target: string,
  how: { readonly newTab: boolean; readonly source?: HTMLElement }
) => void;

const linkOpenKey = new PluginKey("dispatch-link-open");

const TYPED_BLOCK_HEADER = "data-proof-block-summary";

function inIsland(view: EditorView, anchor: Element): boolean {
  const parent = anchor.parentElement;
  if (parent === null || parent === view.dom) {
    return false;
  }
  for (
    let node = parent.parentElement;
    node !== null && node !== view.dom;
    node = node.parentElement
  ) {
    if (
      node.getAttribute("contenteditable") === "false" &&
      !node.hasAttribute(TYPED_BLOCK_HEADER)
    ) {
      return true;
    }
  }
  return false;
}

function pressReachesEditor(view: EditorView, anchor: Element): boolean {
  for (
    let node: Element | null = anchor;
    node !== null && node !== view.dom;
    node = node.parentElement
  ) {
    const editable = node.getAttribute("contenteditable");
    if (editable !== null) {
      return editable !== "false" || node.hasAttribute(TYPED_BLOCK_HEADER);
    }
  }
  return true;
}

interface EditorLink {
  readonly anchor: HTMLAnchorElement;
  readonly pressReachesEditor: boolean;
  readonly target: string;
}

function linkAt(view: EditorView, target: EventTarget | null): EditorLink | undefined {
  const element = asElement(target);
  const anchor = element?.closest<HTMLAnchorElement>("a") ?? null;
  if (anchor === null || !view.dom.contains(anchor) || inIsland(view, anchor)) {
    return undefined;
  }
  return {
    anchor,
    pressReachesEditor:
      element?.closest(`.${REFERENCE_TITLE_CLASS}`) == null && pressReachesEditor(view, anchor),
    target: anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href") ?? "",
  };
}

interface Press {
  readonly target: string | undefined;
  readonly runOpened: boolean;
  inRow: boolean;
  clickOpens: boolean;
  opened: boolean;
}

const presses = new WeakMap<EditorView, Press>();

function pressInRow(view: EditorView): boolean {
  const press = presses.get(view);
  if (press !== undefined) {
    press.inRow = true;
    press.clickOpens = !press.runOpened;
  }
  return false;
}

function releasedLink(view: EditorView, event: MouseEvent): EditorLink | undefined {
  if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) {
    return undefined;
  }
  const link = linkAt(view, event.target);
  if (link?.pressReachesEditor !== true || link.target !== presses.get(view)?.target) {
    return undefined;
  }
  return link;
}

export function opensLinkOn(view: EditorView, event: MouseEvent): boolean {
  return linkOpenKey.get(view.state) !== undefined && releasedLink(view, event) !== undefined;
}

function caretPos(view: EditorView): number {
  const selection = view.dom.ownerDocument.getSelection();
  const node = selection?.focusNode ?? null;
  if (selection !== null && node !== null && view.hasFocus() && view.dom.contains(node)) {
    try {
      return view.posAtDOM(node, selection.focusOffset);
    } catch {
      // A point inside something the editor draws no document position for: the state's caret.
    }
  }
  return view.state.selection.head;
}

export function linkAtCaret(view: EditorView): string | undefined {
  const { state } = view;
  const $head = state.doc.resolve(caretPos(view));
  const isLink = (mark: Mark) => mark.type.name === "link";
  const href: unknown = (
    $head.nodeAfter?.marks.find(isLink) ?? $head.nodeBefore?.marks.find(isLink)
  )?.attrs.href;
  if (typeof href === "string" && href !== "") {
    return href;
  }
  return referenceAt(state, $head.pos)?.href;
}

export function openLinkAtCaret(view: EditorView, open: OpenLink): boolean {
  if (view.isDestroyed || !view.editable || view.composing) return false;
  const href = linkAtCaret(view);
  if (href === undefined) return false;
  open(href, { newTab: false, source: view.dom });
  return true;
}

function yieldEnterToKeymap(view: EditorView, event: KeyboardEvent): void {
  const window = view.dom.ownerDocument.defaultView;
  if (window === null) return;
  // ProseMirror skips Enter here so the application's window keymap can handle it first.
  window.addEventListener(
    "keydown",
    (seen) => {
      if (seen === event) event.preventDefault();
    },
    { once: true }
  );
}

function preventMiddleButton(view: EditorView, event: MouseEvent): boolean {
  if (event.button !== 1 || linkAt(view, event.target) === undefined) {
    return false;
  }
  event.preventDefault();
  return true;
}

function takeLinkPress(view: EditorView, event: MouseEvent): boolean {
  const newTab =
    event.button === 0 && (event.ctrlKey || event.metaKey) && !event.shiftKey && !event.altKey;
  if (!newTab) {
    return preventMiddleButton(view, event);
  }
  if (linkAt(view, event.target) === undefined) {
    return false;
  }
  event.preventDefault();
  return true;
}

function noPointerMade(event: MouseEvent): boolean {
  const pointerType: unknown = (event as Partial<PointerEvent>).pointerType;
  return typeof pointerType === "string" ? pointerType === "" : event.detail === 0;
}

function preventUnheardClick(view: EditorView, anchor: Element): void {
  anchor.addEventListener(
    "click",
    (event) => {
      if (view.isDestroyed || !view.dom.contains(anchor)) {
        event.preventDefault();
      }
    },
    { once: true }
  );
}

export function dispatchLinkOpenPlugin(openLink: OpenLink, caretShortcutInHost: boolean) {
  const open = (link: EditorLink, newTab: boolean) => {
    if (link.target !== "") {
      openLink(link.target, { newTab, source: link.anchor });
    }
  };
  return $prose(
    () =>
      new Plugin({
        key: linkOpenKey,
        props: {
          handleClick(view, _pos, event) {
            const link = releasedLink(view, event);
            const press = presses.get(view);
            if (link === undefined || press === undefined) {
              return false;
            }
            press.opened = true;
            // The release's click comes later. A tap's comes on a phone once the host has moved
            // the page and the editor has left it, onto the anchor out of the page, where no
            // listener of the editor hears it and the browser would follow the anchor's `href`,
            // a new load of the application (the tester's probe D10b/D10c, 2026-11-23): the
            // anchor's own listener prevents it there (`preventUnheardClick`).
            preventUnheardClick(view, link.anchor);
            open(link, false);
            return true;
          },
          handleDoubleClick: pressInRow,
          handleTripleClick: pressInRow,
          handleDOMEvents: {
            click(view, event) {
              // `click` is the primary button's (a middle click opens on `auxclick`).
              const link = event.button === 0 ? linkAt(view, event.target) : undefined;
              if (link === undefined) {
                return false;
              }
              event.preventDefault();
              // A pointer's click on a link whose press reaches ProseMirror has the view's last
              // press for its own (`Press`), when that press landed on this link. A click no
              // pointer made, or one on a link whose press never reaches ProseMirror, has none.
              const pointer = !noPointerMade(event);
              const last = pointer && link.pressReachesEditor ? presses.get(view) : undefined;
              const press = last?.target === link.target ? last : undefined;
              // The click's own path: one no pointer made, one with Ctrl or Cmd, one on a link
              // whose press never reaches ProseMirror, and a pointer's click its press says opens
              // here; never one with Shift or Alt. Any other pointer click on a link whose press
              // reaches ProseMirror is `handleClick`'s. The new tab follows the click's own Ctrl
              // or Cmd.
              const opens =
                !event.shiftKey &&
                !event.altKey &&
                (!pointer ||
                  event.ctrlKey ||
                  event.metaKey ||
                  !link.pressReachesEditor ||
                  press?.clickOpens === true);
              if (opens) {
                const newTab = event.ctrlKey || event.metaKey;
                open(link, newTab);
                if (press?.inRow && !newTab) {
                  press.opened = true;
                }
              }
              return true;
            },
            auxclick(view, event) {
              const link = event.button === 1 ? linkAt(view, event.target) : undefined;
              if (link === undefined) {
                return false;
              }
              event.preventDefault();
              open(link, true);
              return true;
            },
            mousedown(view, event) {
              // The press this one replaces, whose row it carries on (`Press.runOpened`).
              const previous = presses.get(view);
              const taken = takeLinkPress(view, event);
              presses.set(view, {
                clickOpens: taken,
                inRow: false,
                opened: false,
                runOpened:
                  previous !== undefined &&
                  (previous.opened || (previous.inRow && previous.runOpened)),
                target: linkAt(view, event.target)?.target,
              });
              return taken;
            },
            mouseup: preventMiddleButton,
            keydown(view, event) {
              const altEnter =
                event.key === "Enter" &&
                event.altKey &&
                !event.ctrlKey &&
                !event.metaKey &&
                !event.shiftKey;
              if (!view.editable || !altEnter || event.isComposing || view.composing) {
                return false;
              }
              if (linkAtCaret(view) === undefined) return false;
              if (caretShortcutInHost) {
                yieldEnterToKeymap(view, event);
              } else {
                event.preventDefault();
                if (!event.repeat) openLinkAtCaret(view, openLink);
              }
              return true;
            },
          },
        },
      })
  );
}
