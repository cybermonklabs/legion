const SEED = 4369n;
const BOUND = 20_000;

export const REVIEW_SHAPES_SHA256 =
  "6ee575d9ed1a807274b49e6563244328eac61da1cca5a2ddb19bf24ab3f0ab17";

export interface ReviewShape {
  readonly index: number;
  readonly markdown: string;
}

const TWO_TO_64 = 1n << 64n;
const MASK_64 = TWO_TO_64 - 1n;
const MASK_128 = (TWO_TO_64 << 64n) - 1n;
const PCG_MULTIPLIER = (2549297995355413924n << 64n) | 4865540595714422341n;
const PCG_INCREMENT = (6364136223846793005n << 64n) | 1442695040888963407n;
const CHEAP_MULTIPLIER = 0xda942042e4dd58b5n;

class GoRand {
  private state: bigint;

  constructor(seed1: bigint, seed2: bigint) {
    this.state = (seed1 << 64n) | seed2;
  }

  uint64(): bigint {
    this.state = (this.state * PCG_MULTIPLIER + PCG_INCREMENT) & MASK_128;
    const lo = this.state & MASK_64;
    let hi = this.state >> 64n;
    hi ^= hi >> 32n;
    hi = (hi * CHEAP_MULTIPLIER) & MASK_64;
    hi ^= hi >> 48n;
    return (hi * (lo | 1n)) & MASK_64;
  }

  intN(n: number): number {
    const bound = BigInt(n);
    if ((n & (n - 1)) === 0) return Number(this.uint64() & (bound - 1n));
    let product = this.uint64() * bound;
    if ((product & MASK_64) < bound) {
      const threshold = (TWO_TO_64 - bound) % bound;
      while ((product & MASK_64) < threshold) product = this.uint64() * bound;
    }
    return Number(product >> 64n);
  }
}

const BEFORE = [
  "",
  "",
  " ",
  "x ",
  "q",
  "é",
  "/",
  "a/",
  "q/",
  "-",
  ".",
  "+",
  "_",
  "%",
  "'",
  "&",
  "&amp;",
  "&#45;",
  "&#x2D;",
  "&period;",
  "&lowbar;",
  "&#64;",
  "\\-",
  "\\_",
  "\\.",
  "\\*",
  "www.",
  "_www.",
  "b-_www.",
  "www.a.b",
  "http://",
  "https://",
  "http://a.b/",
  "ftp://",
  "mailto:",
  "x@y.co",
  "x@y.co/",
  "a@b.co+",
  "*e*",
  "**b**",
  "_e_",
  "`c`",
  "~~s~~",
  "<b>",
  "</b>",
  "<br>",
  "[l](http://a.b)",
  "[x@y.co](mailto:x@y.co)",
  "<x@y.co>",
  "<http://a.b>",
  "(",
  ")",
  "[",
  "]",
  "!",
  "#",
  "$",
  "=",
  "?",
  "^",
  "{",
  "}",
  "~",
  ":",
  ";",
  ",",
  '"',
  "*",
  "**",
  "a.b",
  "a-b",
  "www.x.y/",
];

const LOCAL = [
  "a",
  "hosts",
  "agent-hosts",
  "b.c",
  "www.",
  "www.a.b",
  "_www.",
  "-",
  ".",
  "+",
  "_",
  "%",
  "&",
  "'",
  "/",
  "!",
  "#",
  "$",
  "=",
  "?",
  "^",
  "`",
  "{",
  "}",
  "~",
  "*",
  "&#45;",
  "&amp;",
  "&period;",
  "\\.",
  "\\_",
  "\\-",
  "é",
  "9",
  "Z",
  "http://",
  "x@y.co",
];

const DOMAINS = [
  "example.com",
  "e.co",
  "x_y.com",
  "a.b",
  "www.e.co",
  "example.com.",
  "ex-ample.co.uk",
  "a_b.c",
  "b",
  "a.b.c.test",
  "e.co-",
  "e.c_o",
  "e.co_",
];

const AFTER = [
  "",
  "",
  " y",
  ".",
  "..",
  "/x",
  "-",
  "_",
  "%",
  "*",
  "**",
  "`",
  "&",
  ")",
  "]",
  "@d.co",
  "/bob-smith@example.com",
  "/b-c@d.co",
  ".www.q.com",
  "&#64;e.co",
  " and y@z.co",
  ",c@d.co",
  "+c@d.co",
  "-c@d.co",
  "_c@d.co",
  "&#45;c@d.co",
  "&amp;c@d.co",
  "'c@d.co",
  "%c@d.co",
  "?x",
  ":x",
  "~",
  "<br>",
  "/www.q.r",
];

const WRAPPERS = [
  "%s",
  "%s",
  "%s",
  "*%s*",
  "**%s**",
  "_%s_",
  "~~%s~~",
  "[%s](http://l.k)",
  "`x` %s",
  "%s `y`",
];

const CONTAINERS: readonly { readonly name: string; readonly format: string }[] = [
  { name: "a paragraph", format: "%s\n" },
  { name: "a paragraph", format: "%s\n" },
  { name: "a heading", format: "# %s\n" },
  { name: "a list item", format: "- %s\n" },
  { name: "a nested list item", format: "- a\n  - %s\n" },
  { name: "a quote", format: "> %s\n" },
  { name: "a list item in a quote", format: "> - %s\n" },
  { name: "a table cell", format: "| a |\n| --- |\n| %s |\n" },
  { name: "a typed block", format: ':::callout{#c1 kind="note" title="T"}\n%s\n:::\n' },
  { name: "an ordered list item", format: "1. %s\n" },
  { name: "a line after a backslash hard break", format: "x\\\n%s\n" },
  { name: "a footnote definition", format: "ref[^1]\n\n[^1]: %s\n" },
  { name: "a task item", format: "- [ ] %s\n" },
  { name: "a line after a two-space hard break", format: "x  \n%s\n" },
];

function formatted(format: string, text: string): string {
  const at = format.indexOf("%s");
  return format.slice(0, at) + text + format.slice(at + 2);
}

function entries(draw: GoRand, from: readonly string[], most: number): string {
  let text = "";
  for (let count = 1 + draw.intN(most); count > 0; count -= 1) text += from[draw.intN(from.length)];
  return text;
}

function segment(draw: GoRand): string {
  const before = entries(draw, BEFORE, 3);
  const local = entries(draw, LOCAL, 3);
  const domain = DOMAINS[draw.intN(DOMAINS.length)];
  return `${before}${local}@${domain}${AFTER[draw.intN(AFTER.length)]}`;
}

function drawShapes(): ReviewShape[] {
  const draw = new GoRand(SEED, SEED ^ 0x4224n);
  const seen = new Set<string>();
  const shapes: ReviewShape[] = [];
  while (shapes.length < BOUND) {
    let text = "";
    for (let count = 1 + draw.intN(3); count > 0; count -= 1) {
      const drawn = segment(draw);
      text += formatted(WRAPPERS[draw.intN(WRAPPERS.length)], drawn);
    }
    if (text.startsWith("<?") || text.startsWith("<!") || text.startsWith(":")) continue;
    const container = CONTAINERS[draw.intN(CONTAINERS.length)];
    if (container.format.startsWith("|")) {
      if (text.includes("\\|") || text.endsWith("\\")) continue;
      text = text.replaceAll("|", "\\|");
    }
    const markdown = formatted(container.format, text);
    if (seen.has(markdown)) continue;
    seen.add(markdown);
    shapes.push({ index: shapes.length, markdown });
  }
  return shapes;
}

export const REVIEW_SHAPES: readonly ReviewShape[] = drawShapes();
