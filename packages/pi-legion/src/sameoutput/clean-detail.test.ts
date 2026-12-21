import { describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import fc from "fast-check";
import {
  type FixtureText,
  joinFixtureParts,
  storeFixtureText,
} from "../comparisondata/fixture-text";
import { CREDENTIAL_RULES, cleanDetail } from "./clean-detail";

/**
 * R44, row 10a of `rows.json`: the plugin's old cleaner (`clean-detail.ts`) beside its replacement,
 * the daemon's `cleanDetail`, which `packages/daemon/internal/capabilities/sameoutput` runs on the
 * same inputs. Both read `clean-detail-inputs.json`: the recorded inputs first, from the merge
 * base's `packages/contracts/fixtures/capability-redaction.json` (kept as `KEPT_FIXTURE`) and from
 * `capability-redaction-plugin-report.json`, then the 1,000 texts fast-check makes from seed 6472.
 * `clean-detail-answers.json` holds what the old copy answers for each input. `UPDATE_FIXTURES=1`
 * writes both files; each test fails, naming the first input that differs, where its file is not
 * what the recordings, the seed and the old copy give.
 */

const INPUTS = path.join(import.meta.dir, "clean-detail-inputs.json");
const ANSWERS = path.join(import.meta.dir, "clean-detail-answers.json");
const KEPT_FIXTURE = path.resolve(
  import.meta.dir,
  "../../../daemon/internal/capabilities/sameoutput/testdata/capability-redaction.json"
);
const PLUGIN_REPORT = path.resolve(
  import.meta.dir,
  "../../../contracts/fixtures/capability-redaction-plugin-report.json"
);
const SEED = 6472;
const GENERATED = 1_000;
/** The longest generated text, in UTF-8 bytes: four times the cut, so the cut at 1,024 bytes lands
 * inside a credential and inside a rune. */
const LONGEST = 4_096;
/** The bytes each linear unit is repeated to. */
const LINEAR_BYTES = 65_536;

/** One input: a text, or a unit the text repeats until it holds `minimum_bytes` UTF-8 bytes. */
type Input<Text = string> = { readonly name: string } & (
  | { readonly text: Text }
  | { readonly unit: string; readonly minimum_bytes: number }
);

/** The text an input stands for, as the daemon's test builds it from the same file. */
function textOf(input: Input): string {
  if ("text" in input) return input.text;
  return input.unit.repeat(Math.ceil(input.minimum_bytes / Buffer.byteLength(input.unit)));
}

interface KeptFixture {
  readonly patterns: readonly {
    readonly pattern: string;
    readonly name: string;
    readonly pad?: number;
    readonly detail: string;
  }[];
  readonly branches: readonly { readonly name: string; readonly upstream: string }[];
  readonly linear: readonly { readonly name: string; readonly unit: string }[];
}

/** The recorded inputs: each pattern detail alone, and after its pad where it has one; each
 * branch's upstream text; each linear unit repeated to 65,536 bytes; and each detail of the
 * plugin's report. */
function recordedInputs(): Input[] {
  const fixture = joinFixtureParts(JSON.parse(readFileSync(KEPT_FIXTURE, "utf8"))) as KeptFixture;
  const report = JSON.parse(readFileSync(PLUGIN_REPORT, "utf8")) as {
    readonly rows: readonly { readonly name: string; readonly detail: string }[];
  };
  return [
    ...fixture.patterns.map(({ pattern, name, detail }) => ({
      name: `pattern ${pattern}: ${name}`,
      text: detail,
    })),
    ...fixture.patterns.flatMap(({ pattern, name, pad, detail }) =>
      pad === undefined
        ? []
        : [{ name: `pattern ${pattern}: ${name}, after its pad`, text: "a".repeat(pad) + detail }]
    ),
    ...fixture.branches.map(({ name, upstream }) => ({ name: `branch ${name}`, text: upstream })),
    ...fixture.linear.map(({ name, unit }) => ({
      name: `linear ${name}`,
      unit,
      minimum_bytes: LINEAR_BYTES,
    })),
    ...report.rows.map(({ name, detail }) => ({ name: `plugin report ${name}`, text: detail })),
  ];
}

const ALPHANUMERIC = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";

/** The runes the cleaner holds: C0 controls but the spaces, DEL, C1 controls but NEL and U+009B,
 * U+FFFD and the cleaner's own three markers. */
const CONTROL_RUNE = fc.constantFrom(
  "\u0000",
  "\u0001",
  "\u0007",
  "\u0008",
  "\u000e",
  "\u001b",
  "\u001f",
  "\u007f",
  "\u0080",
  "\u0090",
  "\u009c",
  "\u009f",
  "\ufffd",
  "\ufffe",
  "\uffff",
  "\ufdd0"
);
/** `ESC [`, parameters, and a final byte or none. */
const ESCAPE_SEQUENCE = fc
  .tuple(
    fc.constantFrom("", "0", "1", "1;31", "38;5;208", "?25"),
    fc.constantFrom("", "m", "K", "H", "@", "~")
  )
  .map(([parameters, final]) => `\u001b[${parameters}${final}`);
/** U+009B, the C1 introducer, alone or with parameters and a final byte. */
const C1_SEQUENCE = fc
  .tuple(fc.constantFrom("", "0", "1;31"), fc.constantFrom("", "m", "K"))
  .map(([parameters, final]) => `\u009b${parameters}${final}`);
/** Every space rune Go's `unicode.IsSpace` reads, a few of each kind. */
const SPACE_RUNE = fc.constantFrom(
  " ",
  "\t",
  "\n",
  "\u000b",
  "\u000c",
  "\r",
  "\u0085",
  "\u00a0",
  "\u1680",
  "\u2003",
  "\u200a",
  "\u2028",
  "\u2029",
  "\u202f",
  "\u205f",
  "\u3000"
);
/** Runes of two, three and four UTF-8 bytes, U+212A and U+017F among them, which Go's `(?i)` folds
 * to `k` and `s` where JavaScript's `/i` does not. */
const MULTI_BYTE_RUNE = fc.constantFrom("é", "ñ", "\u017f", "\u212a", "€", "日", "🔑", "😀", "𝄞");
const NOISE = fc.oneof(CONTROL_RUNE, ESCAPE_SEQUENCE, C1_SEQUENCE, SPACE_RUNE, MULTI_BYTE_RUNE);

/** A credential's value: base64url characters, now and then a piece of noise. */
function value(minLength: number, maxLength: number): fc.Arbitrary<string> {
  return fc
    .array(
      fc.oneof(
        { weight: 12, arbitrary: fc.constantFrom(...ALPHANUMERIC, "-", "_") },
        { weight: 1, arbitrary: NOISE }
      ),
      { minLength, maxLength }
    )
    .map((characters) => characters.join(""));
}

/** The credential forms of each rule of `CREDENTIAL_RULES`, by the rule's name. */
const FORMS: Readonly<Record<string, fc.Arbitrary<string>>> = {
  "url-userinfo": fc
    .tuple(
      fc.constantFrom("https", "http", "git+ssh", "s3", "postgres", "1https"),
      value(1, 12),
      fc.option(value(1, 24), { nil: undefined }),
      fc.constantFrom("mcp.example/sse", "db.example:5432/legion", "git.example/acme/widgets.git")
    )
    .map(
      ([scheme, user, password, rest]) =>
        `${scheme}://${user}${password === undefined ? "" : `:${password}`}@${rest}`
    ),
  "query-credential": fc
    .tuple(
      fc.constantFrom("?", "&"),
      fc.constantFrom(
        "token",
        "KEY",
        "secret",
        "password",
        "access_token",
        "api_key",
        "client_secret",
        "sig",
        "X-Amz-Signature",
        "x-goog-signature"
      ),
      value(1, 40)
    )
    .map(
      ([separator, key, secret]) =>
        `https://api.example/v1/search?q=jujutsu${separator}${key}=${secret}`
    ),
  "connection-string-password": fc
    .tuple(
      fc.constantFrom("password", "Password", "PASSWORD"),
      fc.constantFrom("=", " = ", "\u0001=\u0001"),
      fc.oneof(
        value(1, 24),
        value(0, 24).map((secret) => `'${secret}'`),
        value(0, 24).map((secret) => `'${secret}`)
      )
    )
    .map(
      ([label, equals, secret]) =>
        `host=db.example user=legion ${label}${equals}${secret} sslmode=require`
    ),
  "authorization-header": fc
    .tuple(
      fc.constantFrom("Authorization", "authorization", "AUTHORIZATION"),
      fc.constantFrom(": ", "=", '": "', '\\": \\"', ": ["),
      fc.constantFrom("", "Bearer ", "Basic ", "token ", "Digest "),
      value(1, 40),
      fc.constantFrom("", '"', "]", ")", "\\")
    )
    .map(
      ([label, separator, scheme, secret, close]) =>
        `${label}${separator}${scheme}${secret}${close}`
    ),
  "api-key-header": fc
    .tuple(
      fc.constantFrom(
        "api-key",
        "Application-Key",
        "Ocp-Apim-Subscription-Key",
        "X-Subscription-Token"
      ),
      fc.constantFrom(": ", "=", '": "', '\\":\\"', ":"),
      value(1, 40),
      fc.constantFrom("", ",", ").", "\\", "?x", '"')
    )
    .map(([label, separator, secret, after]) => `${label}${separator}${secret}${after}`),
  "json-member": fc
    .tuple(
      fc.constantFrom('"api_key"', '"access_token"', '\\"api_key\\"', "'access_token'"),
      fc.constantFrom(": ", ":"),
      fc.constantFrom('"', '\\"', "'"),
      value(1, 40)
    )
    .map(([key, colon, quote, secret]) => `{${key}${colon}${quote}${secret}${quote}}`),
  bearer: fc
    .tuple(
      fc.constantFrom("Bearer", "bearer", "BEARER"),
      fc.constantFrom(" ", "  ", "\u001b", "\t"),
      value(1, 48),
      fc.constantFrom("", ",", ")", ".", "!)x")
    )
    .map(([label, space, secret, after]) => `${label}${space}${secret}${after}`),
  "github-token": fc
    .tuple(fc.constantFrom("ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"), value(16, 60))
    .map(([prefix, secret]) => prefix + secret),
  jwt: fc
    .tuple(value(5, 40), value(6, 40), value(0, 40))
    .map(([header, payload, signature]) => `eyJ${header}.${payload}.${signature}`),
  "prefixed-token": fc
    .tuple(
      fc.constantFrom(
        "sk-",
        "dsp_",
        "ddsat_",
        "ddpat_",
        "ddapp_",
        "ya29.",
        "xoxb-",
        "glpat-",
        "npm_"
      ),
      value(16, 50)
    )
    .map(([prefix, secret]) => prefix + secret),
  "google-api-key": value(30, 45).map((secret) => `AIza${secret}`),
  "aws-access-key-id": fc
    .tuple(
      fc.constantFrom("AKIA", "ASIA"),
      fc.array(
        fc.oneof(
          { weight: 10, arbitrary: fc.constantFrom(..."ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") },
          { weight: 1, arbitrary: NOISE }
        ),
        { minLength: 14, maxLength: 18 }
      ),
      fc.constantFrom("", " ", "/", "x")
    )
    .map(([prefix, characters, after]) => `${prefix}${characters.join("")}${after}`),
};

const WORDS = fc.constantFrom(
  "fetch",
  "failed:",
  "error:",
  "401",
  "(HTTP",
  "403)",
  "Unauthorized",
  "token",
  "the",
  "status",
  "denied",
  "retrying",
  "dial",
  "https://api.example/v1"
);

/** `text` cut to at most `max` UTF-8 bytes, a whole code point at a time. */
function withinBytes(text: string, max: number): string {
  let bytes = 0;
  let end = 0;
  for (const character of text) {
    bytes += Buffer.byteLength(character);
    if (bytes > max) break;
    end += character.length;
  }
  return text.slice(0, end);
}

/** A detail as an upstream error might quote it, `length` UTF-8 bytes at most, from 0 to
 * `LONGEST`: up to 1,100 letters that push what follows across the cut, then words, noise and
 * credential forms, each after a space, nothing or noise, those pieces again until the text is
 * that long, and the text then cut to it a whole code point at a time. */
const TEXT = fc
  .tuple(
    fc.nat({ max: LONGEST }),
    fc.nat({ max: 1_100 }),
    fc.array(
      fc.tuple(
        fc.oneof(
          { weight: 6, arbitrary: fc.constant(" ") },
          { weight: 2, arbitrary: fc.constant("") },
          { weight: 2, arbitrary: NOISE }
        ),
        fc.oneof(
          { weight: 4, arbitrary: fc.oneof(...Object.values(FORMS)) },
          { weight: 3, arbitrary: NOISE },
          { weight: 4, arbitrary: WORDS }
        )
      ),
      { minLength: 1, maxLength: 60 }
    )
  )
  .map(([length, letters, pieces]) => {
    const run = pieces.map(([before, piece]) => before + piece).join("");
    let text = "a".repeat(letters);
    while (Buffer.byteLength(text) < length) text += run;
    return withinBytes(text, length);
  });

type Comparison = {
  inputs: Input<FixtureText>[];
  answers: { name: string; answer: FixtureText }[];
};

/** Every input, recorded then generated, and what the old copy answers for each: made once, in
 * the first test that asks. */
let made: Comparison | undefined;
function comparison(): Comparison {
  if (made !== undefined) return made;
  const generated = fc.sample(TEXT, { seed: SEED, numRuns: GENERATED });
  const inputs: Input[] = [
    ...recordedInputs(),
    ...generated.map((text, index) => ({
      name: `generated ${index} (fast-check seed ${SEED})`,
      text,
    })),
  ];
  made = {
    inputs: inputs.map((input) =>
      "text" in input ? { ...input, text: storeFixtureText(input.text) } : input
    ),
    answers: inputs.map((input) => ({
      name: input.name,
      answer: storeFixtureText(cleanDetail(textOf(input))),
    })),
  };
  return made;
}

/** `committed` and `wanted`, each a list of named entries, where the first entry that differs is
 * named; the file's text is then held to `text` byte for byte. */
function expectFile(file: string, key: string, wanted: readonly { name: string }[], text: string) {
  if (process.env.UPDATE_FIXTURES === "1") writeFileSync(file, text);
  const read = readFileSync(file, "utf8");
  const committed = (JSON.parse(read) as Record<string, unknown[]>)[key] ?? [];
  const differs = wanted.findIndex(
    (entry, index) => !Bun.deepEquals(joinFixtureParts(committed[index]), joinFixtureParts(entry))
  );
  if (differs !== -1) {
    expect(
      committed[differs],
      `${path.basename(file)} differs at ${wanted[differs]?.name}`
    ).toEqual(wanted[differs]);
  }
  expect(committed.length, `${path.basename(file)} holds another number of entries`).toBe(
    wanted.length
  );
  expect(read).toBe(text);
}

describe("the old cleanDetail of row 10a", () => {
  test("has a credential form for each rule of CREDENTIAL_RULES, and none for another", () => {
    expect(Object.keys(FORMS).sort()).toEqual(CREDENTIAL_RULES.map((rule) => rule.name).sort());
  });

  test("fixture storage joins credential parts without changing text or splitting ordinary text", () => {
    for (const plain of ["ordinary é日 text", "", "Bearer not-a-secret-placeholder"]) {
      expect(storeFixtureText(plain)).toBe(plain);
    }
    for (const credential of [
      "token " + "ghp_" + "A".repeat(36),
      "fetch https:" + "//u:ab\u00a0cd@mcp.example/sse",
      "fetch https:" + "//u:🔑@mcp.example/sse",
    ]) {
      const stored = storeFixtureText(credential);
      expect(typeof stored).toBe("object");
      expect(joinFixtureParts({ text: stored, pad: 0 })).toEqual({ text: credential, pad: 0 });
    }
    expect(joinFixtureParts({ parts: [] })).toBe("");
    expect(() => joinFixtureParts({ parts: [1] })).toThrow("string parts");
    expect(() => joinFixtureParts({ parts: ["a"], other: true })).toThrow("string parts");
  });

  test("clean-detail-inputs.json holds the recorded inputs and the 1,000 that seed 6472 gives", () => {
    const { inputs } = comparison();
    expect(inputs.length).toBe(recordedInputs().length + GENERATED);
    expectFile(
      INPUTS,
      "inputs",
      inputs,
      `${JSON.stringify(
        {
          "//": "Written by `UPDATE_FIXTURES=1 bun test src/sameoutput/clean-detail.test.ts` in packages/pi-legion: the inputs of R44 row 10a, recorded and then generated by fast-check from the seed. An input is a text, or a unit repeated until it holds minimum_bytes UTF-8 bytes. packages/daemon/internal/capabilities/sameoutput reads it.",
          seed: SEED,
          inputs,
        },
        null,
        2
      )}\n`
    );
  });

  test("clean-detail-answers.json holds what the old copy answers for each input", () => {
    expectFile(
      ANSWERS,
      "answers",
      comparison().answers,
      `${JSON.stringify(
        {
          "//": "Written by `UPDATE_FIXTURES=1 bun test src/sameoutput/clean-detail.test.ts` in packages/pi-legion: what the old cleanDetail answers for each input of clean-detail-inputs.json, in its order. packages/daemon/internal/capabilities/sameoutput holds the daemon's cleaner to it.",
          answers: comparison().answers,
        },
        null,
        2
      )}\n`
    );
  });
});
