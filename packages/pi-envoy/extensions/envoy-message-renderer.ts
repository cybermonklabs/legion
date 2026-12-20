import { readInboundCard } from "@legion/envoy-client/inbound-card";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type {
  CardGlyphs,
  MessageRendererTheme,
  MessageRenderOptions,
  PiApi,
  RenderableMessage,
  RenderedRows,
} from "@legion/pi-shared/pi-types";
import { DEFAULT_TAB_WIDTH, sanitizeText } from "@oh-my-pi/pi-utils";

/**
 * Lines of the inbound body shown before the "…" fold when collapsed. Kept
 * small since these cards accumulate in a live transcript.
 */
const ENVOY_MESSAGE_COLLAPSED_LINES = 12;

const TAB = " ".repeat(DEFAULT_TAB_WIDTH);

const graphemes = new Intl.Segmenter();

/**
 * The columns `text` fills on a terminal row: the host's own `visibleWidth` once it loads, so a card
 * follows the host's width settings and its rows are never cut by the host's own measure, and
 * `Bun.stringWidth` until then or on a host that serves neither. Our fork serves it from
 * `@oh-my-pi/pi-tui`, upstream Oh My Pi from `@oh-my-pi/pi-tui/text/width`. A host refuses to load
 * an extension that statically imports a name it lacks, so both imports are dynamic; upstream also
 * refuses one whose `import()` names an `@oh-my-pi/pi-tui/` subpath it does not serve, which
 * scripts/host-imports.ts holds to its record, and the fork rejects `text/width` when it runs.
 */
let columns: (text: string) => number = (text) => Bun.stringWidth(text);
const useHostWidth = ({ visibleWidth }: { readonly visibleWidth?: unknown }): void => {
  if (typeof visibleWidth === "function") columns = visibleWidth as (text: string) => number;
};
void import("@oh-my-pi/pi-tui").then(useHostWidth, () => undefined);
void import("@oh-my-pi/pi-tui/text/width").then(useHostWidth, () => undefined);

/**
 * A card longer than the fold, as a collapsed card shows it: its first lines, then the line that
 * holds the words its sender wrote when that line is past them (`readInboundCard`), with a "…"
 * for each run of lines left out. A Dispatch message's card writes its `body` after a header
 * longer than the fold, and so does an agent's message whose sender holds a role, under its
 * `reply_role`: folded at the fold alone, either showed none of the words it brings until
 * Ctrl+O (dispatch://INFRA-5271).
 */
function collapsed(text: string): string {
  const lines = text.split("\n");
  if (lines.length <= ENVOY_MESSAGE_COLLAPSED_LINES) return text;
  const head = lines.slice(0, ENVOY_MESSAGE_COLLAPSED_LINES);
  const words = readInboundCard(text)?.words?.line;
  if (words === undefined || words < ENVOY_MESSAGE_COLLAPSED_LINES) return `${head.join("\n")}\n…`;
  const skipped = words > ENVOY_MESSAGE_COLLAPSED_LINES ? ["…"] : [];
  const after = words < lines.length - 1 ? ["…"] : [];
  return [...head, ...skipped, ...lines.slice(words, words + 1), ...after].join("\n");
}

/**
 * `line`, which holds no line break, as rows at most `width` columns wide: broken at spaces, which
 * a break drops, and inside a word only where the word is wider than a row.
 */
function wrapLine(line: string, width: number): string[] {
  if (columns(line) <= width) return [line];
  const rows: string[] = [];
  let row = "";
  let used = 0;
  const flush = (): void => {
    rows.push(row.trimEnd());
    row = "";
    used = 0;
  };
  for (const token of line.match(/ +|[^ ]+/g) ?? []) {
    const size = columns(token);
    if (used + size <= width) {
      row += token;
      used += size;
    } else if (token.startsWith(" ")) {
      if (used > 0) flush();
    } else {
      // An indent the word does not fit after is dropped rather than left as a blank row.
      if (row.trim() === "") {
        row = "";
        used = 0;
      }
      if (size <= width) {
        if (used > 0) flush();
        row = token;
        used = size;
      } else {
        for (const { segment } of graphemes.segment(token)) {
          const segmentWidth = columns(segment);
          if (used > 0 && used + segmentWidth > width) flush();
          row += segment;
          used += segmentWidth;
        }
      }
    }
  }
  if (used > 0 || rows.length === 0) flush();
  return rows;
}

/**
 * The card's rows at `width`: a rounded border, one column and one row of padding, the label, a
 * blank row, then the body. Each row is exactly `width` columns, but for a character two columns
 * wide on a one-column card.
 */
function cardRows(
  label: string,
  body: string,
  width: number,
  theme: MessageRendererTheme,
  glyphs: CardGlyphs
): string[] {
  // A border and its side padding take four columns and the text needs one, so a card under five
  // columns has neither.
  const bordered = width >= 5;
  const inner = bordered ? width - 2 : width;
  const pad = bordered ? 1 : 0;
  const textWidth = inner - 2 * pad;
  const lines = [
    ...wrapLine(label, textWidth).map((row) => theme.fg("customMessageLabel", theme.bold(row))),
    "",
    ...body
      .split("\n")
      .flatMap((line) => wrapLine(line, textWidth))
      .map((row) => (row === "" ? "" : theme.fg("customMessageText", row))),
  ];
  const blank = " ".repeat(inner);
  const interior = [
    blank,
    ...lines.map(
      (line) => `${" ".repeat(pad)}${line}${" ".repeat(Math.max(0, inner - pad - columns(line)))}`
    ),
    blank,
  ];
  if (!bordered) return interior;
  const rule = glyphs.horizontal.repeat(inner);
  const side = theme.fg("borderMuted", glyphs.vertical);
  return [
    theme.fg("borderMuted", `${glyphs.topLeft}${rule}${glyphs.topRight}`),
    ...interior.map((row) => `${side}${row}${side}`),
    theme.fg("borderMuted", `${glyphs.bottomLeft}${rule}${glyphs.bottomRight}`),
  ];
}

/**
 * Renders an inbound `envoy-message` as a plain-text card instead of OMP's
 * default Markdown body. `renderInbound` (`@legion/envoy-client/delivery`)
 * nests a structured `message` value under a `message:` TOON key at 4-space
 * indent, which CommonMark reads as an indented code block — Markdown then
 * mangles or mis-styles every delivery. The card shows the content verbatim,
 * less terminal escapes and control characters.
 *
 * It returns rows (`RenderedRows`), which both hosts take: upstream Oh My Pi's `@oh-my-pi/pi-tui`
 * has no components to build a card from.
 */
function renderEnvoyMessage(
  message: RenderableMessage,
  options: MessageRenderOptions,
  theme: MessageRendererTheme
): RenderedRows | undefined {
  // Each host's theme has one of the two; a theme with neither gets the host's own card, which the
  // host draws when a renderer returns nothing (a throw inside `render` would draw no card at all).
  const glyphs = "boxRound" in theme ? theme.boxRound : theme.symbols?.box;
  if (glyphs === undefined) return undefined;
  // A delivery that carries pictures is its text block, then one image block per picture.
  const text =
    typeof message.content === "string"
      ? message.content
      : message.content
          .map((block) => (block.type === "text" ? block.text : `[picture: ${block.mimeType}]`))
          .join("\n");
  const body = sanitizeText(options.expanded ? text : collapsed(text)).replaceAll("\t", TAB);
  let drawn: { readonly width: number; readonly rows: readonly string[] } | undefined;
  return {
    render: (width) => {
      if (drawn?.width !== width) {
        drawn = { width, rows: cardRows(message.customType, body, width, theme, glyphs) };
      }
      return drawn.rows;
    },
  };
}

export function registerEnvoyMessageRenderer(pi: Pick<PiApi, "registerMessageRenderer">): void {
  pi.registerMessageRenderer(ENVOY_MESSAGE, renderEnvoyMessage);
}
