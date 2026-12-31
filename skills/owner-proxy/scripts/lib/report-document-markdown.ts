import { dispatchCreateKey } from "./commands.ts";
import type { ReportDocument, ReportDocumentPart } from "./report-document.ts";

function fencedReportText(text: string, blockUnits: number): string {
  const blocks: string[] = [];
  let start = 0;
  while (start < text.length) {
    let end = Math.min(start + blockUnits - 1, text.length);
    if (end < text.length) {
      const newline = text.lastIndexOf("\n", end - 1);
      if (newline >= start) end = newline + 1;
      else if (/[\uDC00-\uDFFF]/u.test(text[end] ?? "")) end--;
    }
    const part = text.slice(start, end);
    let fenceLength = 3;
    for (const match of part.matchAll(/`+/g))
      fenceLength = Math.max(fenceLength, match[0].length + 1);
    const fence = "`".repeat(fenceLength);
    blocks.push(`${fence}text\n${part}${part.endsWith("\n") ? "" : "\n"}${fence}\n`);
    start = end;
  }
  return blocks.join("\n");
}

function takeFencedText(text: string, start: number, byteLimit: number) {
  let end = start;
  let bytes = 0;
  let backticks = 0;
  let fenceLength = 3;
  let lineEnd = start;
  let lineFenceLength = 3;
  while (end < text.length) {
    const point = text.codePointAt(end);
    if (point === undefined) break;
    const width = point < 0x80 ? 1 : point < 0x800 ? 2 : point < 0x10000 ? 3 : 4;
    backticks = point === 0x60 ? backticks + 1 : 0;
    const nextFenceLength = Math.max(fenceLength, backticks + 1);
    if (bytes + width + 2 * nextFenceLength + "text\n\n\n".length > byteLimit) break;
    bytes += width;
    fenceLength = nextFenceLength;
    end += point >= 0x10000 ? 2 : 1;
    if (point === 0x0a) {
      lineEnd = end;
      lineFenceLength = fenceLength;
    }
  }
  if (end === start) throw new Error("The report document byte limit cannot fit its part content");
  if (end < text.length && lineEnd > start) {
    end = lineEnd;
    fenceLength = lineFenceLength;
  }
  const fence = "`".repeat(fenceLength);
  return { content: `${fence}text\n${text.slice(start, end)}\n${fence}\n`, end };
}

export function planReportDocument(
  destination: string,
  noticeKey: string,
  count: string,
  text: string,
  blockUnits: number,
  byteLimit: number
): ReportDocument {
  const stem = `owner-proxy-report-${noticeKey.slice("owner-proxy:".length)}`;
  const entry = {
    key: dispatchCreateKey("r13-full-list", destination, noticeKey),
    name: `${stem}.md`,
    slug: `${stem}-md`,
  };
  if (Buffer.byteLength(text, "utf8") <= byteLimit) {
    const content = `${count}\n\n${fencedReportText(text, blockUnits)}`;
    if (Buffer.byteLength(content, "utf8") <= byteLimit) return { ...entry, content };
  }

  const partLink = (number: number) =>
    `[Part ${number}](${destination}/artifact/${stem}-part-${number}-md@v1)`;
  const content = `${count}\n\n${partLink(1)}\n`;
  if (Buffer.byteLength(content, "utf8") > byteLimit)
    throw new Error("The report document byte limit cannot fit its entry link");
  const parts: ReportDocumentPart[] = [];
  let start = 0;
  while (start < text.length) {
    const number = parts.length + 1;
    const heading = `## Part ${number}\n\n`;
    const next = `\n${partLink(number + 1)}\n`;
    const available = byteLimit - Buffer.byteLength(heading + next, "utf8");
    const chunk = takeFencedText(text, start, available);
    parts.push({
      key: dispatchCreateKey("r13-full-list-part", destination, noticeKey, String(number)),
      name: `${stem}-part-${number}.md`,
      slug: `${stem}-part-${number}-md`,
      content: `${heading}${chunk.content}${chunk.end < text.length ? next : ""}`,
    });
    start = chunk.end;
  }
  return { ...entry, content, parts };
}
