import { quoted } from "./quoted.js";

const SPACE = /[ \t\r\n]*/y;
const ESCAPES = '"\\/bfnrt';
const LITERALS: Readonly<Record<string, string>> = { f: "false", n: "null", t: "true" };

function quotedCharacter(character: string): string {
  if (character === "'") return "'\\''";
  return character === '"' ? "'\"'" : `'${quoted(character).slice(1, -1)}'`;
}

class JsonFault extends Error {}

class JsonText {
  readonly #text: string;
  #at = 0;

  constructor(text: string) {
    this.#text = text;
  }

  check(): void {
    this.#value();
    this.#space();
    if (this.#at < this.#text.length) this.#refuse("after top-level value");
  }

  #refuse(where: string): never {
    const [byte] = new TextEncoder().encode(this.#text.slice(this.#at, this.#at + 2));
    if (byte === undefined) throw new JsonFault("unexpected end of JSON input");
    const character = quotedCharacter(String.fromCharCode(byte));
    throw new JsonFault(`invalid character ${character} ${where}`);
  }

  #space(): string | undefined {
    SPACE.lastIndex = this.#at;
    this.#at += SPACE.exec(this.#text)?.[0].length ?? 0;
    return this.#text[this.#at];
  }

  #take(allowed: string, where: string): string {
    const next = this.#text[this.#at];
    if (next === undefined || !allowed.includes(next)) this.#refuse(where);
    this.#at++;
    return next;
  }

  #value(): void {
    const first = this.#space();
    if (first === '"') this.#string();
    else if (first === "[") this.#list("]", "after array element", () => this.#value());
    else if (first === "{") {
      this.#list("}", "after object key:value pair", () => {
        if (this.#space() !== '"') this.#refuse("looking for beginning of object key string");
        this.#string();
        this.#space();
        this.#take(":", "after object key");
        this.#value();
      });
    } else if (first !== undefined && Object.hasOwn(LITERALS, first)) this.#literal(first);
    else if (first !== undefined && "-0123456789".includes(first)) this.#number();
    else this.#refuse("looking for beginning of value");
  }

  #list(end: string, where: string, item: () => void): void {
    this.#at++;
    if (this.#space() === end) {
      this.#at++;
      return;
    }
    do {
      item();
      this.#space();
    } while (this.#take(`,${end}`, where) === ",");
  }

  #string(): void {
    this.#at++;
    for (;;) {
      const next = this.#text[this.#at];
      if (next === undefined || next < " ") this.#refuse("in string literal");
      this.#at++;
      if (next === '"') return;
      if (next !== "\\") continue;
      if (this.#take(`${ESCAPES}u`, "in string escape code") !== "u") continue;
      for (let digits = 0; digits < 4; digits++) {
        this.#take("0123456789abcdefABCDEF", "in \\u hexadecimal character escape");
      }
    }
  }

  #literal(first: string): void {
    const word = LITERALS[first];
    for (const letter of word) this.#take(letter, `in literal ${word} (expecting '${letter}')`);
  }

  #digits(where: string): void {
    this.#take("0123456789", where);
    while (/[0-9]/.test(this.#text[this.#at] ?? "")) this.#at++;
  }

  #number(): void {
    if (this.#text[this.#at] === "-") this.#at++;
    if (this.#text[this.#at] === "0") this.#at++;
    else this.#digits("in numeric literal");
    if (this.#text[this.#at] === ".") {
      this.#at++;
      this.#digits("after decimal point in numeric literal");
    }
    if (!/[eE]/.test(this.#text[this.#at] ?? "")) return;
    this.#at++;
    if (/[+-]/.test(this.#text[this.#at] ?? "")) this.#at++;
    this.#digits("in exponent of numeric literal");
  }
}

function kindOf(value: unknown): string {
  if (Array.isArray(value)) return "array";
  return typeof value === "boolean" ? "bool" : typeof value;
}

export function stringArrayProblem(text: string): string | undefined {
  try {
    new JsonText(text).check();
  } catch (error) {
    if (error instanceof JsonFault) return error.message;
    throw error;
  }
  const value: unknown = JSON.parse(text);
  if (Array.isArray(value) && value.every((item) => item === null || typeof item === "string")) {
    return undefined;
  }
  const [wrong, wanted] = Array.isArray(value)
    ? [value.find((item) => item !== null && typeof item !== "string"), "string"]
    : [value, "[]string"];
  return `json: cannot unmarshal ${kindOf(wrong)} into Go value of type ${wanted}`;
}

const TIMESTAMP = "2006-01-02T15:04:05Z07:00";

const TIMESTAMP_PARTS: readonly (readonly [string, RegExp, string?, number?, number?])[] = [
  ["2006", /^[0-9]{4}/],
  ["-", /^-/],
  ["01", /^[0-9]{2}/, "month", 1, 12],
  ["-", /^-/],
  ["02", /^[0-9]{2}/],
  ["T", /^T/],
  ["15", /^[0-9]{1,2}/, "hour", 0, 23],
  [":", /^:/],
  ["04", /^[0-9]{2}/, "minute", 0, 59],
  [":", /^:/],
  ["05", /^[0-9]{2}(?:[.,][0-9]+)?/, "second", 0, 59],
  ["Z07:00", /^(?:Z|[+-][0-9]{2}:[0-9]{2})/],
];

function quotedTime(text: string): string {
  const bytes = [...new TextEncoder().encode(text)];
  const written = bytes.map((byte) => {
    const character = String.fromCharCode(byte);
    if (byte < 0x20 || byte >= 0x80) return `\\x${byte.toString(16).padStart(2, "0")}`;
    return character === '"' || character === "\\" ? `\\${character}` : character;
  });
  return `"${written.join("")}"`;
}

export function timestampProblem(text: string): string | undefined {
  const parsing = `parsing time ${quotedTime(text)}`;
  let rest = text;
  const read: string[] = [];
  for (const [element, form, name, least = 0, most = 0] of TIMESTAMP_PARTS) {
    const found = form.exec(rest)?.[0];
    if (found === undefined) {
      return `${parsing} as "${TIMESTAMP}": cannot parse ${quotedTime(rest)} as "${element}"`;
    }
    const value = Number.parseInt(found, 10);
    if (name !== undefined && (value < least || value > most)) {
      return `${parsing}: ${name} out of range`;
    }
    read.push(found);
    rest = rest.slice(found.length);
  }
  const [hours, minutes] = (read.at(-1) ?? "").slice(1).split(":").map(Number);
  if (hours > 24) return `${parsing}: time zone offset hour out of range`;
  if (minutes > 60) return `${parsing}: time zone offset minute out of range`;
  if (rest !== "") return `${parsing}: extra text: ${quotedTime(rest)}`;
  const [year, , month, , day] = read.map(Number);
  const inMonth = new Date(Date.UTC(2000 + (year % 400), month, 0)).getUTCDate();
  return day < 1 || day > inMonth ? `${parsing}: day out of range` : undefined;
}
