import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

import { EnclosingPanel, type HoldPanel } from "../../components/panel-nesting";

export interface ReadingViewSlots {
  readonly closeMenu: () => void;
  readonly holdPanels: HoldPanel;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);

export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null || slots.mark === null) return null;
  return createPortal(children, slots.mark);
}

export function PaneHead({
  children,
  end,
  title,
}: {
  children: ReactNode;
  end?: ReactNode;
  title?: ReactNode;
}): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null) {
    return (
      <header className="flex flex-col gap-1" data-inbox-pane-head="">
        <div className="flex flex-wrap items-start gap-x-3 gap-y-1">
          <div className="flex min-w-48 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
            {children}
          </div>
          {end}
        </div>
        {title === undefined ? null : <h2 className="text-sm">{title}</h2>}
      </header>
    );
  }
  return slots.menu === null
    ? null
    : createPortal(
        <EnclosingPanel.Provider value={slots.holdPanels}>
          <header className="flex flex-wrap items-center gap-x-3 gap-y-2">
            {children}
            {end}
          </header>
        </EnclosingPanel.Provider>,
        slots.menu
      );
}
