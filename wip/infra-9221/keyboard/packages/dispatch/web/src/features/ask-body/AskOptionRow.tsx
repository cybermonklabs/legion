import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import { heldChoice } from "../../components/held-press";
import {
  cardHoverBorder,
  pageHairBorder,
  pageInkBorder,
  pageMarkBg,
  pageRowHoverBg,
  selectedCardBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { borderDefault, linkText, pageInkText, pageMutedText } from "../../theme/shell-classes";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5";

const TONES = {
  main: {
    choice: `${borderDefault} cursor-pointer ${cardHoverBorder}`,
    chosen: `${borderDefault} cursor-pointer ${selectedCardBg}`,
    description: textOptionDescription,
    label: textPrimaryOnSurface,
    record: borderDefault,
    recorded: `${borderDefault} ${selectedCardBg}`,
    tick: linkText,
  },
  page: {
    choice: `${pageHairBorder} cursor-pointer ${pageRowHoverBg}`,
    chosen: `${pageInkBorder} cursor-pointer ${pageMarkBg}`,
    description: pageMutedText,
    label: pageInkText,
    record: pageHairBorder,
    recorded: `${pageInkBorder} ${pageMarkBg}`,
    tick: pageInkText,
  },
} as const;

function OptionText({
  option,
  palette,
  renderText,
  source,
}: {
  option: AskOptionWithTrees;
  palette: AskPalette;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <span className="min-w-0">
      <span className={`font-medium ${tones.label}`}>
        {renderText({
          markdown: option.label,
          source,
          surface: "ask-option-text",
          tree: option.label_tree,
          variant: "inline",
        })}
      </span>
      {option.description === undefined ? null : (
        <span className={`mt-0.5 block text-sm ${tones.description}`}>
          {renderText({
            markdown: option.description,
            source,
            surface: "ask-option-text",
            tree: option.description_tree,
            variant: "inline",
          })}
        </span>
      )}
    </span>
  );
}

export function AskChoiceRow({
  approvalAction,
  checked,
  className = "",
  digit,
  digitOnFocus,
  held = false,
  hotkey = false,
  multiple,
  name,
  onChange,
  onReselect,
  option,
  palette = "main",
  renderText,
  source,
}: {
  approvalAction?: "approve" | "request-changes";
  checked: boolean;
  className?: string;
  digit?: string | undefined;
  digitOnFocus?: boolean;
  held?: boolean;
  hotkey?: boolean;
  multiple: boolean;
  name: string;
  onChange: () => void;
  onReselect?: () => void;
  option: AskOptionWithTrees;
  palette?: AskPalette;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <label className={`${ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`}>
      <input
        {...heldChoice(held, onChange)}
        className="mt-0.5 size-4 shrink-0"
        checked={checked}
        data-ask-approval={approvalAction}
        data-ask-option={hotkey ? "" : undefined}
        name={name}
        onClick={!held && checked && !multiple ? onReselect : undefined}
        type={multiple ? "checkbox" : "radio"}
      />
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
      {digit === undefined ? null : (
        <kbd
          aria-hidden="true"
          className={`ml-auto tabular-nums ${digitOnFocus ? "invisible group-focus:visible [.group:has([data-ask-option]:focus)_&]:visible" : ""}`}
        >
          {digit}
        </kbd>
      )}
    </label>
  );
}

export function AskRecordRow({
  className = "",
  option,
  palette = "main",
  renderText,
  selected,
  source,
}: {
  className?: string;
  option: AskOptionWithTrees;
  palette?: AskPalette;
  renderText: AskTextRenderer;
  selected: boolean;
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    <li
      className={`${ROW_SHAPE} ${selected ? tones.recorded : `${tones.record} ${className}`}`}
      data-selected={selected}
    >
      {selected ? (
        <span
          aria-label={ASK_RECORD_WORDS.option_selected}
          className={`font-semibold ${tones.tick}`}
          role="img"
        >
          ✓
        </span>
      ) : (
        <span aria-hidden className="w-3" />
      )}
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </li>
  );
}
