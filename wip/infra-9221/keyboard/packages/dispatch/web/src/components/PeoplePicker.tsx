import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useId, useLayoutEffect, useRef, useState } from "react";

import { usersQuery } from "../api/queries";
import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  focusBorder,
  menuItemActiveBg,
  pageFailedText,
  pageHairBorder,
  pageMarkBg,
  pagePaperBg,
  pageRowHoverBg,
  selectedCardBg,
} from "../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  linkText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { AnchoredPanel } from "./AnchoredPanel";
import { CONTROL } from "./control-names";
import { choiceStep } from "./MultiSelect";
import { armHeldControl, pressIsArmedOwn } from "./focus-place";
import { useTooltips } from "./tooltips";

const ON_PAGE = {
  failure: pageFailedText,
  field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  frame: `${pageHairBorder} ${pagePaperBg}`,
  loading: pageQuietText,
  person: `${pageInkText} ${pageRowHoverBg} focus-visible:bg-page-mark`,
  qualifier: pageMutedText,
  tick: pageInkText,
} as const;

export function PeoplePicker({
  anchorRef,
  assignee,
  label,
  onClose,
  onPick,
  waitingOn,
}: {
  anchorRef: RefObject<HTMLElement | null>;
  assignee: string | null;
  label: string;
  onClose: () => void;
  onPick: (login: string) => void;
  waitingOn: string;
}): ReactNode {
  const tooltips = useTooltips();
  const people = useQuery(usersQuery());
  const [filter, setFilter] = useState("");
  const [highlighted, setHighlighted] = useState<string>();
  const listId = useId();
  const optionId = (login: string) => `${listId}-${encodeURIComponent(login)}`;
  const logins = (people.data ?? []).map((user) => user.login);
  const ordered = [
    ...(assignee === null ? [] : [assignee]),
    ...logins.filter((login) => login !== assignee),
  ];
  const needle = filter.trim().toLowerCase();
  const shown = needle === "" ? ordered : ordered.filter((login) => login.includes(needle));
  const current = shown.includes(highlighted ?? "") ? highlighted : shown[0];
  useLayoutEffect(() => {
    if (current === undefined) return;
    document.getElementById(`${listId}-${encodeURIComponent(current)}`)?.scrollIntoView({
      block: "nearest",
    });
  }, [current, listId]);
  const opener = useRef(
    document.activeElement instanceof HTMLElement ? document.activeElement : null
  );
  const pick = (login: string, from: Element) => {
    const back = opener.current;
    const panel = from.closest<HTMLElement>('[role="dialog"]');
    back?.focus();
    if (back !== null && panel !== null && document.activeElement === back) {
      armHeldControl(back, panel);
      if (!pressIsArmedOwn(back)) armHeldControl(back);
    }
    onClose();
    if (login !== waitingOn) onPick(login);
  };
  return (
    <AnchoredPanel
      anchorRef={anchorRef}
      className={`z-50 w-64 rounded-lg border p-1 shadow-lg outline-none ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.frame}`}
      label={label}
      onDismiss={onClose}
      returnFocusRef={opener}
      role="dialog"
    >
      <input
        aria-activedescendant={current === undefined ? undefined : optionId(current)}
        aria-controls={listId}
        aria-expanded="true"
        aria-label={label}
        data-control={CONTROL.peoplePicker}
        className={`mb-1 block min-h-9 w-full rounded-md border px-2.5 text-sm outline-none ${tooltips ? inputClasses(true) : ON_PAGE.field}`}
        onChange={(event) => {
          setFilter(event.target.value);
          setHighlighted(undefined);
        }}
        onKeyDown={(event) => {
          if (inputMethodKey(event) || event.altKey || event.ctrlKey || event.metaKey) return;
          const index = current === undefined ? -1 : shown.indexOf(current);
          const next =
            event.key === "ArrowDown" && shown.length > 0
              ? (index + 1) % shown.length
              : event.key === "ArrowUp" && shown.length > 0
                ? (Math.max(0, index) - 1 + shown.length) % shown.length
                : choiceStep(event.key, index, shown.length);
          if (next !== undefined) {
            event.preventDefault();
            setHighlighted(shown[next]);
          } else if (event.key === "Enter" && current !== undefined) {
            event.preventDefault();
            if (!event.repeat) pick(current, event.currentTarget);
          } else if (event.key === "Tab") {
            event.preventDefault();
            opener.current?.focus();
            onClose();
          }
        }}
        placeholder={`${label}…`}
        role="combobox"
        value={filter}
      />
      {people.isPending ? (
        <p className={`px-2.5 py-2 text-sm ${tooltips ? textMutedOnSurface : ON_PAGE.loading}`}>
          Loading…
        </p>
      ) : people.isError ? (
        <p
          className={`px-2.5 py-2 text-sm ${tooltips ? dangerText : ON_PAGE.failure}`}
          role="alert"
        >
          Could not load the people list.
        </p>
      ) : (
        <ul aria-label={`${label} options`} className="max-h-64 overflow-auto" id={listId} role="listbox">
          {shown.map((login) => (
            <li key={login} role="presentation">
              <button
                aria-selected={login === waitingOn}
                className={`flex min-h-11 w-full items-center justify-between gap-3 rounded-md px-2.5 text-left text-sm outline-none sm:min-h-9 ${tooltips ? `${textSecondaryOnSurface} ${menuItemActiveBg}` : ON_PAGE.person} ${login === current ? (tooltips ? selectedCardBg : pageMarkBg) : ""}`}
                data-ask-hand-on-person={login}
                id={optionId(login)}
                onClick={(event) => pick(login, event.currentTarget)}
                role="option"
                tabIndex={-1}
                type="button"
              >
                <span
                  className={tooltips ? "min-w-0 truncate" : "min-w-0 [overflow-wrap:anywhere]"}
                >
                  {login}
                  {login === assignee ? (
                    <span className={tooltips ? textMutedOnSurface : ON_PAGE.qualifier}>
                      {" "}
                      · assignee
                    </span>
                  ) : null}
                </span>
                {login === waitingOn ? (
                  <span
                    aria-label="Asked of now"
                    className={`font-semibold ${tooltips ? linkText : ON_PAGE.tick}`}
                    role="img"
                  >
                    ✓
                  </span>
                ) : null}
              </button>
            </li>
          ))}
        </ul>
      )}
    </AnchoredPanel>
  );
}
