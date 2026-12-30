import { readInboundCard } from "@legion/envoy-client/inbound-card";
import type {
  CardGlyphs,
  MessageRendererTheme,
  MessageRenderOptions,
  PiApi,
  RenderableMessage,
  RenderedRows,
} from "@legion/pi-shared/pi-types";
import { DEFAULT_TAB_WIDTH, sanitizeText } from "@oh-my-pi/pi-utils";

const ENVOY_MESSAGE_COLLAPSED_LINES = 12;

const TAB = " ".repeat(DEFAULT_TAB_WIDTH);

const graphemes = new Intl.Segmenter();

let columns: (text: string) => number = (text) => Bun.stringWidth(text);
const useHostWidth = ({ visibleWidth }: { readonly visibleWidth?: unknown }): void => {
  if (typeof visibleWidth === "function") columns = visibleWidth as (text: string) => number;
};
void import("@oh-my-pi/pi-tui").then(useHostWidth, () => undefined);
void import("@oh-my-pi/pi-tui/text/width").then(useHostWidth, () => undefined);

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

function cardRows(
  label: string,
  body: string,
  width: number,
  theme: MessageRendererTheme,
  glyphs: CardGlyphs
): string[] {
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

function renderEnvoyMessage(
  message: RenderableMessage,
  options: MessageRenderOptions,
  theme: MessageRendererTheme
): RenderedRows | undefined {
  const glyphs = "boxRound" in theme ? theme.boxRound : theme.symbols?.box;
  if (glyphs === undefined) return undefined;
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
  pi.registerMessageRenderer("envoy-message", renderEnvoyMessage);
}
