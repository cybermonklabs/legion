
export interface Text {
  id: string;
  md: string;
}

const marks = [
  "*",
  "_",
  "`",
  "[",
  "]",
  "(",
  ")",
  "<",
  ">",
  "|",
  "\\",
  "~",
  ":",
  "#",
  "-",
  "+",
  "!",
  "&",
  " ",
  "\t",
  "\n",
  "\n\n",
  "**",
  "~~",
  "1. ",
  "{",
  "}",
  '"',
] as const;

const openings = ["  ", "    ", "> ", "- ", "\t", "1. "] as const;

export function mutate(seed: number, texts: readonly Text[]): Text {
  const next = random(seed);
  for (let skipped = 0; skipped < 5; skipped++) next();
  const from = pick(next, texts);
  let lines = from.md.split("\n");
  const place = (length: number) => Math.floor(next() * length);
  for (let steps = 1 + place(3); steps > 0; steps--) {
    const at = place(lines.length);
    switch (place(8)) {
      case 0:
        if (lines.length > 1) lines.splice(at, 1);
        break;
      case 1:
        lines.splice(at, 0, lines[place(lines.length)]);
        break;
      case 2:
        lines.splice(at, 0, pick(next, bodies));
        break;
      case 3:
        lines[at] = pick(next, openings) + lines[at];
        break;
      case 4:
        lines[at] = lines[at].trimStart();
        break;
      case 5: {
        const other = pick(next, texts).md.split("\n");
        lines = [...lines.slice(0, at + 1), ...other.slice(place(other.length))];
        break;
      }
      default: {
        const line = lines[at];
        const inside = place(line.length + 1);
        lines[at] = line.slice(0, inside) + pick(next, marks) + line.slice(inside);
        lines = lines.join("\n").split("\n");
      }
    }
  }
  return { id: `${from.id}#${seed}`, md: lines.join("\n") };
}
