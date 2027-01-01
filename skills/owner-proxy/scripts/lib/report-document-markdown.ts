import { dispatchCreateKey } from "./commands.ts";
import { normalizeDispatchCommentBody } from "./failure-delivery.ts";
import type { ProxyFailure } from "./failure-report.ts";
import { failureReportHeading } from "./failure-report-plan.ts";
import {
  REPORT_DOCUMENT_VERSION,
  type ReportDocument,
  type ReportDocumentPart,
} from "./report-document.ts";

export interface NoticeSection {
  text: string;
  item?: string;
}

export function documentItemStarts(
  failure: ProxyFailure,
  sections: readonly NoticeSection[] | undefined
): number[] {
  if (!sections) return failure.item ? [0] : [];
  let offset = normalizeDispatchCommentBody(failureReportHeading(failure)).length + 2;
  const starts: number[] = [];
  for (const section of sections) {
    if (section.item) starts.push(offset);
    offset += normalizeDispatchCommentBody(
      `${section.text}\n\n`.replaceAll("\0", "\\u0000")
    ).length;
  }
  return starts;
}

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

function takeFencedText(text: string, start: number, stop: number, byteLimit: number) {
  let end = start;
  let bytes = 0;
  let backticks = 0;
  let fenceLength = 3;
  let lineEnd = start;
  let lineFenceLength = 3;
  while (end < stop) {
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
  if (end < stop && lineEnd > start) {
    end = lineEnd;
    fenceLength = lineFenceLength;
  }
  const fence = "`".repeat(fenceLength);
  return { content: `${fence}text\n${text.slice(start, end)}\n${fence}\n`, end };
}

function boundedIndex(
  count: string,
  links: readonly string[],
  byteLimit: number,
  nextIndex: (content: string, number: number) => ReportDocumentPart,
  partURL: (slug: string) => string
) {
  const heading = `${count}\n\n`;
  const budget = byteLimit - Buffer.byteLength(heading, "utf8");
  const pages: ReportDocumentPart[] = [];
  let text = "";
  let size = 0;
  for (const link of links.toReversed()) {
    const linkBytes = Buffer.byteLength(link, "utf8");
    if (text && size + linkBytes + 2 > budget) {
      const page = nextIndex(`${heading}${text}`, pages.length + 1);
      pages.push(page);
      text = `[More parts](${partURL(page.slug)})\n`;
      size = Buffer.byteLength(text, "utf8");
    }
    const separator = text ? "\n\n" : "\n";
    const added = linkBytes + separator.length;
    if (size + added > budget)
      throw new Error("The report document byte limit cannot fit its index links");
    text = `${link}${separator}${text}`;
    size += added;
  }
  return { content: `${heading}${text}`, pages };
}

export function reportDocumentURL(destination: string, slug: string): string {
  return `${destination}/artifact/${slug}@v${REPORT_DOCUMENT_VERSION}`;
}

export function relocateReportDocument(
  document: ReportDocument,
  previous: string,
  destination: string,
  byteLimit: number
): ReportDocument {
  const onDestination = (part: ReportDocumentPart) => ({
    ...part,
    key: dispatchCreateKey("r13-relocated-full-list", destination, part.key),
  });
  if (!document.parts?.length) return onDestination(document);

  const stem = document.slug.slice(0, -"-md".length);
  const parts = document.parts.filter((part) => part.slug.startsWith(`${stem}-part-`));
  const indexes = [document, ...document.parts.filter((part) => !parts.includes(part))];
  const labels = new Map<string, string>();
  for (const { content } of indexes) {
    for (const [, label, url] of content.matchAll(
      /^\[(Part \d+ \(\d+ items?\))\]\(([^)\n]+)\)$/gm
    )) {
      if (url && label) labels.set(url, label);
    }
  }
  const partURL = (slug: string) => reportDocumentURL(destination, slug);
  const links = parts.map(({ slug }) => {
    const label = labels.get(reportDocumentURL(previous, slug));
    if (!label) throw new Error("The saved full list has an unlinked part");
    return `[${label}](${partURL(slug)})`;
  });
  const count = document.content.split("\n", 1)[0];
  if (!count || !links.length) throw new Error("The saved full list has no index");
  const index = boundedIndex(
    count,
    links,
    byteLimit,
    (content, number) => ({
      key: dispatchCreateKey(
        "r13-relocated-full-list-index",
        destination,
        document.key,
        String(number)
      ),
      name: `${stem}-index-${number}.md`,
      slug: `${stem}-index-${number}-md`,
      content,
    }),
    partURL
  );
  return {
    ...onDestination(document),
    content: index.content,
    parts: [...parts.map(onDestination), ...index.pages],
  };
}

export function planReportDocument(
  destination: string,
  noticeKey: string,
  count: string,
  text: string,
  blockUnits: number,
  byteLimit: number,
  itemStarts: readonly number[],
  itemLimit = itemStarts.length
): ReportDocument {
  const stem = `owner-proxy-report-${noticeKey.slice("owner-proxy:".length)}`;
  const entry = {
    key: dispatchCreateKey("r13-full-list", destination, noticeKey),
    name: `${stem}.md`,
    slug: `${stem}-md`,
  };
  if (itemStarts.length <= itemLimit && Buffer.byteLength(text, "utf8") <= byteLimit) {
    const content = `${count}\n\n${fencedReportText(text, blockUnits)}`;
    if (Buffer.byteLength(content, "utf8") <= byteLimit) return { ...entry, content };
  }

  const partURL = (slug: string) => reportDocumentURL(destination, slug);
  const links: string[] = [];
  const parts: ReportDocumentPart[] = [];
  let start = 0;
  let item = 0;
  while (start < text.length) {
    const number = parts.length + 1;
    const heading = `## Part ${number}\n\n`;
    const available = byteLimit - Buffer.byteLength(heading, "utf8");
    const stop = itemStarts[item + itemLimit] ?? text.length;
    const chunk = takeFencedText(text, start, stop, available);
    let endItem = item;
    while (endItem < itemStarts.length && (itemStarts[endItem] ?? Infinity) < chunk.end) endItem++;
    const itemCount = endItem - item;
    const slug = `${stem}-part-${number}-md`;
    links.push(
      `[Part ${number} (${itemCount} item${itemCount === 1 ? "" : "s"})](${partURL(slug)})`
    );
    parts.push({
      key: dispatchCreateKey("r13-full-list-part", destination, noticeKey, String(number)),
      name: `${stem}-part-${number}.md`,
      slug,
      content: `${heading}${chunk.content}`,
    });
    start = chunk.end;
    item = endItem;
  }
  const index = boundedIndex(
    count,
    links,
    byteLimit,
    (content, number) => ({
      key: dispatchCreateKey("r13-full-list-index", destination, noticeKey, String(number)),
      name: `${stem}-index-${number}.md`,
      slug: `${stem}-index-${number}-md`,
      content,
    }),
    partURL
  );
  return { ...entry, content: index.content, parts: [...parts, ...index.pages] };
}
