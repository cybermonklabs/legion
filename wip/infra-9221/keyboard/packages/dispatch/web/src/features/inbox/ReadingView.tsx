import { type ReactNode, type RefCallback, type RefObject, useLayoutEffect } from "react";

import { RENDERED_DOCUMENT_VERSION } from "../../api/artifact-version";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { focusVisibleRing, linkHoverText, linkText } from "../../theme/shell-classes";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { openListMenu } from "../../components/MultiSelect";
import { ROW_SELECTOR } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
import { ROW_SNOOZE_SELECTOR, type SnoozeFocus } from "./SnoozeControl";

export const PANE_SCROLLER_SELECTOR = '[data-testid="inbox-pane-scroller"]';

export const PANE_CONTENT_SELECTOR = "[data-inbox-pane-content]";
export const INBOX_REPLY_FIELD_SELECTOR =
  '[data-inbox-thread-body] textarea[aria-label="Reply"], [data-inbox-agent-composer] textarea';

export type ApprovalKeyAction = "approve" | "request-changes";
export const PANE_APPROVAL_VERSION = "data-inbox-approval-version";
export const PANE_APPROVAL_REVISION = "data-inbox-approval-revision";
const PANE_APPROVAL_VERSION_SELECTOR = `[${PANE_APPROVAL_VERSION}]`;

export function renderedApprovalVersion(view: Element | null): string | undefined {
  const request = view?.querySelector(PANE_APPROVAL_VERSION_SELECTOR);
  const version = request?.getAttribute(PANE_APPROVAL_VERSION);
  if (version == null) return undefined;
  const rendered = request?.querySelector(`[${RENDERED_DOCUMENT_VERSION}]`)?.getAttribute(
    RENDERED_DOCUMENT_VERSION
  );
  return version === rendered ? version : undefined;
}

export function approvalButtonSelector(action: ApprovalKeyAction): string {
  const button = `[data-approval-action="${action}"]:not([aria-disabled="true"], :disabled)`;
  return action === "approve"
    ? `${button}, [data-approval-request-approve]:not([aria-disabled="true"], :disabled)`
    : button;
}

export type ReadingViewTarget =
  | { readonly kind: "answer" }
  | { readonly kind: "copy-ref" }
  | { readonly kind: "option"; readonly index: number }
  | { readonly kind: "priority"; readonly origin?: SnoozeFocus }
  | { readonly kind: "reply" }
  | {
      readonly kind: ApprovalKeyAction;
      readonly revision: string | null;
      readonly version: number;
    }
  | { readonly kind: "scroller" }
  | { readonly kind: "snooze"; readonly origin?: SnoozeFocus };

export const READING_VIEW_SCROLLER: ReadingViewTarget = { kind: "scroller" };

type Landing = { readonly focus: HTMLElement } | { readonly press: HTMLElement };

function landingIn(view: HTMLElement, askId: string, target: ReadingViewTarget): Landing | null {
  const scroller = (): Landing | null => {
    const element = view.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    return element === null ? null : { focus: element };
  };
  switch (target.kind) {
    case "scroller":
      return scroller();
    case "answer": {
      const field = view.querySelector<HTMLElement>(`[data-ask-card="${CSS.escape(askId)}"] [data-ask-answer]`);
      return field === null ? null : { focus: field };
    }
    case "snooze": {
      const element = view.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "reply": {
      const field = view.querySelector<HTMLElement>(INBOX_REPLY_FIELD_SELECTOR);
      return field === null ? null : { focus: field };
    }
    case "priority": {
      const element = view.querySelector<HTMLElement>(PRIORITY_TRIGGER_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "approve":
    case "request-changes": {
      const version = renderedApprovalVersion(view);
      if (version === undefined) return null;
      if (version !== String(target.version)) return scroller();
      const revision = view.querySelector(PANE_APPROVAL_VERSION_SELECTOR)?.getAttribute(
        PANE_APPROVAL_REVISION
      );
      if (revision !== target.revision) return scroller();
      const button = view.querySelector<HTMLElement>(approvalButtonSelector(target.kind));
      return button === null ? null : { press: button };
    }
    case "copy-ref": {
      const element = view.querySelector<HTMLElement>(COPY_REF_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "option": {
      const card = view.querySelector(`[data-ask-card="${CSS.escape(askId)}"]`);
      if (card === null) return null;
      const option = card.querySelectorAll<HTMLElement>("[data-ask-option]")[target.index];
      return option === undefined ? scroller() : { press: option };
    }
  }
}

export function useReadingViewLanding({
  columns,
  open,
  openId,
  reach,
  viewRef,
}: {
  columns: boolean;
  open: (id: string) => void;
  openId: string | undefined;
  reach: (element: HTMLElement, act: (element: HTMLElement) => void) => void;
  viewRef: RefObject<HTMLElement | null>;
}): (id: string, target?: ReadingViewTarget) => void {
  const pending = useLeavingWatch<{ id: string; target: ReadingViewTarget }>();
  useLayoutEffect(() => {
    const want = pending.held();
    const view = viewRef.current;
    if (want === undefined) return;
    if (want.id !== openId) {
      pending.take();
      return;
    }
    if (view === null) return;
    const land = (): boolean => {
      if (pending.held() !== want) return true;
      const active = document.activeElement;
      if (
        active !== null &&
        active !== document.body &&
        closestMatching(active, ROW_SELECTOR) === null
      ) {
        pending.take();
        return true;
      }
      const landing = landingIn(view, want.id, want.target);
      if (landing === null) return false;
      pending.take();
      if ("press" in landing) {
        reach(landing.press, (control) => {
          if ((want.target.kind === "snooze" || want.target.kind === "priority") && want.target.origin !== undefined) {
            openListMenu(control, want.target.origin);
          } else {
            control.click();
          }
        });
      } else {
        reach(landing.focus, (stop) => stop.focus({ preventScroll: true }));
      }
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(view, {
      attributeFilter: [
        "aria-disabled",
        "disabled",
        PANE_APPROVAL_REVISION,
        PANE_APPROVAL_VERSION,
        RENDERED_DOCUMENT_VERSION,
      ],
      childList: true,
      subtree: true,
    });
    return () => observer.disconnect();
  });
  return (id, target = READING_VIEW_SCROLLER) => {
    if (!columns) {
      pending.start(
        { id, target },
        (node) => node instanceof Element && closestMatching(node, ROW_SELECTOR) !== null
      );
    }
    open(id);
  };
}

export function ReadingView({
  children,
  onBack,
  row,
  viewRef,
}: {
  children: ReactNode;
  onBack: () => void;
  row: InboxListRow;
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  return (
    <div
      className="grid min-h-0 min-w-0 flex-1 grid-rows-[auto_minmax(0,1fr)] gap-2"
      data-inbox-reading-row={rowId(row)}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      <div className="flex items-center">
        <button
          aria-label="Back to the Inbox list"
          className={`inline-flex min-h-11 items-center gap-1 rounded text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`}
          data-inbox-back=""
          onClick={onBack}
          type="button"
        >
          <span aria-hidden="true">←</span>
          Inbox
        </button>
      </div>
      <div className="min-h-0 min-w-0">{children}</div>
    </div>
  );
}
