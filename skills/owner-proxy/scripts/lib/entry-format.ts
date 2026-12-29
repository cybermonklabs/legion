export interface MarkdownLine {
  text: string;
  offset: number;
  top: boolean;
}

export function markdownLines(source: string): MarkdownLine[] {
  let offset = 0;
  let fence: string | undefined;
  return source.split("\n").map((text) => {
    const line = { text, offset, top: fence === undefined };
    offset += text.length + 1;
    const marker = /^(\s*)(`{3,}|~{3,})(.*)$/.exec(text);
    if (marker) {
      const marks = marker[2] as string;
      if (!fence) fence = marks;
      else if (marker[3]?.trim() === "" && marks[0] === fence[0] && marks.length >= fence.length)
        fence = undefined;
    }
    return line;
  });
}

export function codeSpan(text: string): string {
  const flat = text.replace(/\s+/g, " ").trim();
  const longest = Math.max(0, ...Array.from(flat.matchAll(/`+/g), (run) => run[0].length));
  if (!flat) return "` `";
  const marks = "`".repeat(longest + 1);
  const pad = flat.startsWith("`") || flat.endsWith("`") ? " " : "";
  return `${marks}${pad}${flat}${pad}${marks}`;
}

export function markedEntry(
  section: string,
  summary: string,
  tag: string,
  entry: unknown,
  note?: string
): string {
  const paragraph = note ? `${note}\n\n` : "";
  return `**${section}** ${codeSpan(summary)} · ${tag}\n\n${paragraph}\`\`\`json\n${JSON.stringify(entry)}\n\`\`\`\n`;
}

export interface MarkedEntries<T> {
  entries: T[];
  bad: { line: number; raw: unknown; why: string }[];
}

export function readMarkedEntries<T>(
  markdown: string,
  section: string,
  parse: (raw: unknown) => T,
  accepts?: (raw: unknown) => boolean
): MarkedEntries<T> {
  const entries: T[] = [];
  const bad: MarkedEntries<T>["bad"] = [];
  const lines = markdownLines(markdown);
  let active = false;
  let mark = 0;
  const missing = () => {
    if (mark)
      bad.push({ line: mark, raw: null, why: `no json block follows the **${section}** line` });
    mark = 0;
  };
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    if (!line?.top) continue;
    const text = line.text.trim();
    if (/^#{1,2}\s/.test(text)) {
      missing();
      active = text === `## ${section}`;
    } else if (active && text.startsWith(`**${section}**`)) {
      missing();
      mark = index + 1;
    } else if (mark && /^(`{3,}|~{3,})/.test(text)) {
      const fence = /^(`{3,}|~{3,})\s*json$/.exec(text)?.[1];
      if (!fence) {
        missing();
        continue;
      }
      const close = lines.findIndex(
        (candidate, next) =>
          next > index &&
          candidate.text.trim().length >= fence.length &&
          candidate.text.trim() === fence[0]?.repeat(candidate.text.trim().length)
      );
      if (close === -1) {
        missing();
        break;
      }
      let raw: unknown = null;
      try {
        raw = JSON.parse(
          lines
            .slice(index + 1, close)
            .map((part) => part.text)
            .join("\n")
        );
        if (accepts === undefined || accepts(raw)) entries.push(parse(raw));
      } catch (error) {
        const message = error instanceof Error ? error.message : String(error);
        bad.push({
          line: index + 1,
          raw,
          why: error instanceof SyntaxError ? `the block is not JSON: ${message}` : message,
        });
      }
      mark = 0;
      index = close;
    }
  }
  missing();
  return { entries, bad };
}

export function datedSection(
  markdown: string,
  day: string
): { start: number; end: number } | undefined {
  const headings = markdownLines(markdown).filter((line) => line.top && line.text.startsWith("# "));
  const index = headings.findIndex((line) => line.text.trimEnd() === `# ${day}`);
  const heading = headings[index];
  return heading
    ? { start: heading.offset, end: headings[index + 1]?.offset ?? markdown.length }
    : undefined;
}

export function sectionOffset(markdown: string, section: string): number | undefined {
  const headings = markdownLines(markdown).filter((line) => line.top && /^#{1,2} /.test(line.text));
  const index = headings.findIndex((line) => line.text.trimEnd() === `## ${section}`);
  return index < 0 ? undefined : (headings[index + 1]?.offset ?? markdown.length);
}

export function datedDays(markdown: string): string[] {
  return markdownLines(markdown).flatMap(({ text, top }) => {
    const day = top && /^# (\d{4}-\d\d-\d\d)\s*$/.exec(text);
    return day ? [day[1] as string] : [];
  });
}

export function insertInDay(
  markdown: string,
  day: string,
  section: string,
  rendered: string
): string {
  const date = datedSection(markdown, day);
  const add = (at: number, text: string) => {
    const prefix = markdown.slice(0, at);
    const before = !prefix || prefix.endsWith("\n\n") ? "" : prefix.endsWith("\n") ? "\n" : "\n\n";
    return `${prefix}${before}${text}${at < markdown.length ? "\n" : ""}${markdown.slice(at)}`;
  };
  if (!date) return add(markdown.length, `# ${day}\n\n## ${section}\n\n${rendered}`);
  const offset = sectionOffset(markdown.slice(date.start, date.end), section);
  return offset === undefined
    ? add(date.end, `## ${section}\n\n${rendered}`)
    : add(date.start + offset, rendered);
}
