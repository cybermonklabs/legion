import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";

interface DocumentText {
  link: string;
  text: string;
}

interface ApprovedSpec {
  ref: string;
  artifact: string;
  version: number;
  markdown: string;
  blocks?: unknown;
}

const blockLink =
  /dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+)?\/(?:artifact\/[a-zA-Z0-9._-]+@v[1-9]\d*|spec(?:@v[1-9]\d*)?)#b-[a-zA-Z0-9_-]+(?=$|[\s)<>"'`\]}]|[.,!?;:](?=$|\s))/g;
const sentences = new Intl.Segmenter("en", { granularity: "sentence" });

export function issueSpecReview(issue: DocumentText, documents: readonly ApprovedSpec[]) {
  const aliases = new Map<string, string>();
  const approved_provisions: { link: string; quote: string }[] = [];
  for (const { ref, artifact, version, markdown, blocks } of documents) {
    const scope = ref.split("/")[2];
    const root = `dispatch://${scope}/artifact/${artifact}`;
    const bytes = Buffer.from(markdown);
    if (!Array.isArray(blocks))
      throw new UnreadableJudgeFact(
        `Dispatch returned no readable approved blocks for ${ref}@v${version}`
      );
    for (const block of blocks) {
      const { id, from, to } = asObject(block) ?? {};
      if (id === undefined || id === null || id === "") continue;
      if (
        typeof id !== "string" ||
        !/^[a-zA-Z0-9_-]+$/.test(id) ||
        typeof from !== "number" ||
        !Number.isInteger(from) ||
        typeof to !== "number" ||
        !Number.isInteger(to) ||
        from < 0 ||
        to <= from ||
        to > bytes.length
      )
        throw new UnreadableJudgeFact(
          `Dispatch returned an unreadable approved block for ${ref}@v${version}`
        );
      const anchor = `#${id.startsWith("b-") ? id : `b-${id}`}`;
      const suffix = `@v${version}${anchor}`;
      const link = root + suffix;
      if (aliases.has(link)) throw new UnreadableJudgeFact(`Duplicate approved block at ${link}`);
      aliases.set(link, link);
      aliases.set(ref + suffix, link);
      if (ref === `dispatch://${scope}/spec`) aliases.set(ref + anchor, link);
      approved_provisions.push({ link, quote: bytes.subarray(from, to).toString().trim() });
    }
  }
  const statements = [...sentences.segment(issue.text)]
    .map(({ segment }) => segment.trim())
    .filter(Boolean)
    .map((quote) => ({
      quote,
      approved_links: [
        ...new Set(
          [...quote.matchAll(blockLink)].flatMap(([ref]) => {
            const link = aliases.get(ref);
            return link ? [link] : [];
          })
        ),
      ],
    }));
  return { issue_spec: issue.link, approved_provisions, statements };
}
