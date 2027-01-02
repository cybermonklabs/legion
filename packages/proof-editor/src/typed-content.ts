import type { BlockContentRule, BlockSchema } from "./block-schema.js";

const SPOKEN: Readonly<Record<string, string>> = { hr: "horizontal rule" };

export function blockNoun(type: string): string {
  const noun = SPOKEN[type] ?? type.replaceAll("_", " ");
  return `${/^[aeiou]/.test(noun) ? "an" : "a"} ${noun}`;
}

function askBreak(types: readonly string[]): string | undefined {
  for (const [index, type] of types.entries()) {
    const before = types[index - 1];
    if (index === 0 && type !== "paragraph") return `${blockNoun(type)} before its question`;
    if (type === "paragraph" && before === "bullet_list") return "a paragraph after its options";
    if (type === "bullet_list" && before === "bullet_list") return "a second bullet list";
    if (type !== "paragraph" && type !== "bullet_list") return blockNoun(type);
  }
  return undefined;
}

export interface ContentBreak {
  readonly rule: BlockContentRule;
  readonly broke: string;
}

export function contentBreak(
  schema: Pick<BlockSchema, "types">,
  name: string,
  children: readonly string[]
): ContentBreak | undefined {
  const rule = schema.types.find((type) => type.name === name)?.content;
  if (rule === undefined) return undefined;
  const placedUnder = (type: string) => schema.types.find(({ name }) => name === type)?.parents;
  const placedAtTheEnd = [...children]
    .reverse()
    .findIndex((type) => !placedUnder(type)?.includes(name));
  const content = placedAtTheEnd === -1 ? [] : children.slice(0, children.length - placedAtTheEnd);
  if (rule === "paragraph+ bullet_list?") {
    const broke = askBreak(content);
    return broke === undefined ? undefined : { rule, broke };
  }
  const wrong = content.find((type) =>
    rule === "paragraph+" ? type !== "paragraph" : placedUnder(type) !== undefined
  );
  return wrong === undefined ? undefined : { rule, broke: blockNoun(wrong) };
}
