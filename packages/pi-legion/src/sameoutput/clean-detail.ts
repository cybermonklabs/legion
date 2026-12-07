/**
 * The Legion plugin's capability-detail cleaner, moved here unchanged from lines 548 to 994 of
 * `packages/pi-legion/src/capability-report.ts` at the merge base, f038551e7c34 (R44, row 10a of
 * `rows.json`), when the plugin stopped cleaning the rows it sends: the daemon's `cleanDetail`
 * (`packages/daemon/internal/capabilities/capabilities.go`) is the rule's one source.
 * `clean-detail.test.ts` alone imports it, and holds what it answers in `clean-detail-answers.json`,
 * which `packages/daemon/internal/capabilities/sameoutput` holds to the daemon's cleaner.
 */

/** The longest detail a row carries, in UTF-8 bytes: the daemon's `capabilities.MaxReportDetail`. */
export const MAX_DETAIL_BYTES = 1024;

/** What `cleanDetail` holds a control character as while it redacts, what it holds U+009B as, and
 * what its second reading holds a control sequence's introducer as: the daemon's `held`,
 * `c1Introducer` and `opener`. */
const HELD = "\uffff";
const C1_INTRODUCER = "\ufffe";
const OPENER = "\ufdd0";

/** `cleanDetail`'s readings of held text after the first, in order: the daemon's `heldReadings`,
 * whose second takes no `.` as an intermediate, since it separates a JWT's segments. Each is named
 * for the analyzer rows of `capability-report-patterns.test.ts` (`CLEAN_DETAIL_PATTERNS`). */
export const HELD_READINGS: readonly {
  readonly name: string;
  readonly pattern: RegExp;
  readonly replacement: string;
}[] = [
  {
    name: "introducer-as-opener",
    pattern: /(?:\uffff\[|\ufffe)[0-?]*[!-)+,/-]*/g,
    replacement: OPENER,
  },
  { name: "opener-as-held", pattern: /\ufdd0[@-~]?/g, replacement: HELD },
  { name: "held-as-space", pattern: /\uffff/g, replacement: " " },
];

/** `C1_INTRODUCER`, `OPENER`, held alone, or a held escape with the `[`, parameters and final byte
 * that complete a control sequence: the daemon's `heldSequence`, as regular-expression source. */
const HELD_SEQUENCE = String.raw`\ufffe|\ufdd0|\uffff(?:\[[0-?]*[@-~])?`;

/** `HELD_SEQUENCE` without `OPENER`: what a JWT's first segment runs across, the daemon's
 * `jwtFirstHeldSequence`. */
const JWT_FIRST_HELD_SEQUENCE = String.raw`\ufffe|\uffff(?:\[[0-?]*[@-~])?`;

/** Go's `unicode.IsSpace`, the space runes the daemon's cleanup splits on. */
function isSpace(code: number): boolean {
  return (
    (code >= 0x09 && code <= 0x0d) ||
    code === 0x20 ||
    code === 0x85 ||
    code === 0xa0 ||
    code === 0x1680 ||
    (code >= 0x2000 && code <= 0x200a) ||
    code === 0x2028 ||
    code === 0x2029 ||
    code === 0x202f ||
    code === 0x205f ||
    code === 0x3000
  );
}

/** `text` cut to at most `max` UTF-8 bytes on a character boundary. */
function truncateUtf8(text: string, max: number): string {
  let bytes = 0;
  let end = 0;
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
    if (bytes > max) break;
    end += char.length;
  }
  return text.slice(0, end);
}

/** One credential shape `cleanDetail` replaces: the shared fixture's name for it (`pattern` in
 * `capability-redaction.json`), every regular expression it runs, by name, and the text with every
 * credential of that shape redacted. */
export interface CredentialRule {
  readonly name: string;
  readonly patterns: Readonly<Record<string, RegExp>>;
  readonly redact: (text: string) => string;
}

/** The rule that replaces every match of `pattern` with `replacement`. */
function replacing(name: string, pattern: RegExp, replacement: string): CredentialRule {
  return {
    name,
    patterns: { [name]: pattern },
    redact: (text) => text.replace(pattern, replacement),
  };
}

/** The userinfo rule's pattern: a scheme, `://` and a userinfo up to its `@`; or else the whole run
 * of scheme characters a search starts in, which `redactUserinfo` gives back as it is. That second
 * branch is what starts the rule only where a run of scheme characters starts: the next search
 * begins after the run, never inside it, so no run is read once per character in it. It takes the
 * place of a look-behind for a scheme character, which recheck's automaton checker cannot read. */
const URL_USERINFO = /([0-9+.-]*[a-z][a-z0-9+.-]*:\/\/)[^ /?#]+@|[a-z0-9+.-]+/gi;

/** `text` with every URL's userinfo replaced by `***`, its scheme kept. */
function redactUserinfo(text: string): string {
  return text.replace(URL_USERINFO, (match, scheme: string | undefined) =>
    scheme === undefined ? match : `${scheme}***@`
  );
}

/** A JWT's first segment and the dot that ends it, from each of its three starts, each read only
 * at the `eyJ` it starts on (`jwtStartAt` says which, from the text before it): a first segment
 * that runs across a `JWT_FIRST_HELD_SEQUENCE`; one right after held, which crosses no held
 * character and no opener, only a C1 introducer; and one right after a held `[`, its parameters
 * and an optional final byte or `\uXXXX`, which holds a C1 introducer and crosses nothing else
 * held. */
const JWT_FIRST_UNHELD = new RegExp(
  String.raw`eyJ(?:[A-Za-z0-9_-]|${JWT_FIRST_HELD_SEQUENCE}){8,}\.`,
  "y"
);
const JWT_FIRST_AFTER_HELD = /eyJ(?:[A-Za-z0-9_-]|\ufffe){8,}\./y;
const JWT_FIRST_AFTER_SEQUENCE = /eyJ[A-Za-z0-9_-]*\ufffe(?:[A-Za-z0-9_-]|\ufffe)*\./y;

/** A JWT's second segment and the dot that ends it, and its third segment. No segment reads a
 * dot, so each ends at the one dot that can follow it, and reading the three one after another
 * matches what one pattern of all three would. */
const JWT_SECOND = new RegExp(String.raw`(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){8,}\.`, "y");
const JWT_THIRD = new RegExp(`(?:[A-Za-z0-9_-]|${HELD_SEQUENCE})*`, "y");

/** Whether `code` is a hexadecimal digit, `0`–`9`, `A`–`F` or `a`–`f`. */
function isHexDigit(code: number): boolean {
  return (
    (code >= 0x30 && code <= 0x39) ||
    (code >= 0x41 && code <= 0x46) ||
    (code >= 0x61 && code <= 0x66)
  );
}

/** Whether `code` is a character a JWT's first segment reads as its own: a base64url character,
 * held or a C1 introducer. */
function isJwtValue(code: number): boolean {
  return (
    (code >= 0x41 && code <= 0x5a) ||
    (code >= 0x61 && code <= 0x7a) ||
    (code >= 0x30 && code <= 0x39) ||
    code === 0x5f ||
    code === 0x2d ||
    code === 0xfffe ||
    code === 0xffff
  );
}

/** Whether a `\uXXXX` escape ends at `end` in `text`. */
function escapeEndsAt(text: string, end: number): boolean {
  if (end < 6 || text.charCodeAt(end - 6) !== 0x5c || text.charCodeAt(end - 5) !== 0x75) {
    return false;
  }
  for (let at = end - 4; at < end; at++) if (!isHexDigit(text.charCodeAt(at))) return false;
  return true;
}

/** Whether a percent escape (`%` and two hexadecimal digits) ends at `end` in `text`. */
function percentEndsAt(text: string, end: number): boolean {
  return (
    end >= 3 &&
    text.charCodeAt(end - 3) === 0x25 &&
    isHexDigit(text.charCodeAt(end - 2)) &&
    isHexDigit(text.charCodeAt(end - 1))
  );
}

/** Whether a held `[` and its parameters (`0`–`?`) end at `end` in `text`. A `[` is no parameter,
 * so the parameters are the whole run of them before `end`. */
function parametersEndAt(text: string, end: number): boolean {
  let at = end;
  while (at > 0 && text.charCodeAt(at - 1) >= 0x30 && text.charCodeAt(at - 1) <= 0x3f) at--;
  return at >= 2 && text.charCodeAt(at - 1) === 0x5b && text.charCodeAt(at - 2) === 0xffff;
}

/** Whether a held `[` and its parameters, then a final byte (`@`–`~`), a `\uXXXX` escape or
 * nothing, end at `end` in `text`. */
function sequenceEndsAt(text: string, end: number): boolean {
  if (parametersEndAt(text, end)) return true;
  const last = end > 0 ? text.charCodeAt(end - 1) : -1;
  if (last >= 0x40 && last <= 0x7e && parametersEndAt(text, end - 1)) return true;
  return escapeEndsAt(text, end) && parametersEndAt(text, end - 6);
}

/** The JWT rule's first segment that may read the `eyJ` at `at` in `text`, as the text before it
 * allows, or undefined where none may. At most one does: after a held `[` and its parameters
 * (`sequenceEndsAt`), only `JWT_FIRST_AFTER_SEQUENCE`; right after held, only
 * `JWT_FIRST_AFTER_HELD`; and `JWT_FIRST_UNHELD` after neither, where no value character stands
 * right before `eyJ` or a percent or `\uXXXX` escape ends there. */
function jwtStartAt(text: string, at: number): RegExp | undefined {
  if (sequenceEndsAt(text, at)) return JWT_FIRST_AFTER_SEQUENCE;
  const before = at > 0 ? text.charCodeAt(at - 1) : -1;
  if (before === 0xffff) return JWT_FIRST_AFTER_HELD;
  if (!isJwtValue(before) || percentEndsAt(text, at) || escapeEndsAt(text, at)) {
    return JWT_FIRST_UNHELD;
  }
  return undefined;
}

/** Where the sticky `pattern`, read at `at` in `text`, ends, or -1 where it does not match there. */
function matchEnd(pattern: RegExp, text: string, at: number): number {
  pattern.lastIndex = at;
  return pattern.test(text) ? pattern.lastIndex : -1;
}

/** Where the JWT that starts at `at` in `text` ends, or -1 where none starts there. */
function jwtEnd(text: string, at: number): number {
  const first = jwtStartAt(text, at);
  if (first === undefined) return -1;
  const afterFirst = matchEnd(first, text, at);
  if (afterFirst === -1) return -1;
  const afterSecond = matchEnd(JWT_SECOND, text, afterFirst);
  return afterSecond === -1 ? -1 : matchEnd(JWT_THIRD, text, afterSecond);
}

/** `text` with every JWT replaced by `***`, searched as a global regular expression is: at each
 * `eyJ` from where the last JWT ended, from the one start the text before it allows. */
function redactJwts(text: string): string {
  let redacted = "";
  let kept = 0;
  for (let at = text.indexOf("eyJ"); at !== -1; ) {
    const end = jwtEnd(text, at);
    if (end === -1) {
      at = text.indexOf("eyJ", at + 1);
      continue;
    }
    redacted += `${text.slice(kept, at)}***`;
    kept = end;
    at = text.indexOf("eyJ", end);
  }
  return `${redacted}${text.slice(kept)}`;
}

/** The value of the API-key and bare bearer rules, as the daemon's `labeledWord`, whose comment
 * explains it: the word after the label up to the next space or quote, held markers included,
 * whatever its shape, except a trailing run of backslashes, closing brackets and the punctuation
 * `,;:.!?`, which stays outside the word where only a space, a quote or the line's end follows it.
 * So a quoted value keeps its closing quote, a word keeps the punctuation of the sentence after it
 * (`Bearer ***, retrying`), a header the Authorization rule masked keeps its closing bracket and
 * the text after it where only that punctuation or a space follows the bracket (`): 401`), and a
 * word made only of such characters is not masked. A run that any other character follows is
 * masked with the word (a URL's `://`, `ab).x`, `ab).)x`), a masked header's bracket glued to
 * anything else among them (`)\n401`), whose tail is then lost: where the word's end is in doubt
 * the rule masks too much and never too little. Only the run's alternative takes a character of
 * the run, and the run shares no character with the one that must follow it, so the word reads
 * each run once, from the character that starts it: JavaScriptCore backtracks, where the daemon's
 * RE2 does not, and an alternative that could start inside a run would read that run once per
 * start. */
const LABELED_WORD = String.raw`(?:[^ "'\\)\]}>,;:.!?]|[\\)\]}>,;:.!?]+[^ "'\\)\]}>,;:.!?])+`;

/**
 * The credential shapes `cleanDetail` replaces, as the daemon's `credentialRules` in
 * `packages/daemon/internal/capabilities` and in its order, which its comment explains. The shared
 * fixture is the fixed list of the shapes they cover, each with an example; a secret that no named
 * pattern marks, such as a positional argument (`mysql -p hunter2`, `curl -u user:pw`), is not
 * masked. A value class runs across a `HELD_SEQUENCE`, and a separator takes a space or `HELD`. The
 * userinfo rule starts only where a run of scheme characters starts. After an API-key label or a
 * bare `Bearer`, the word up to the next space or quote is masked (`LABELED_WORD`, which says what
 * it leaves outside), whatever its shape, so a URL there reads `Bearer ***` with or without a
 * userinfo. The JWT rule starts nowhere its first segment's class could have run on from: not
 * after held, a C1 introducer or a value character, and not after a held `[` and its parameters,
 * followed by any final byte or by a `\uXXXX` escape whose backslash is that final byte. It may
 * start after an opener, which its first segment does not run across, and right after a percent or
 * `\u` escape that no held sequence closes. It may also start right after held when its first
 * segment crosses no held character and no opener, only a C1 introducer, and right after a held
 * `[`, its parameters and an optional final byte or `\uXXXX` when its first segment holds a C1
 * introducer and crosses nothing else held, as the daemon's comment explains. These segments stop
 * at the next held character, and a first segment ends at its one dot, so no start reads another's
 * run: JavaScriptCore backtracks, where the daemon's RE2 does not, and a start inside a run its
 * first segment reads through would read that run once per start. The two rules that look at the
 * text before a start read it in code (`redactUserinfo`, `redactJwts`) rather than in a
 * look-behind, so recheck's automaton checker reads every pattern here
 * (`capability-report-patterns.test.ts`).
 */
export const CREDENTIAL_RULES: readonly CredentialRule[] = [
  { name: "url-userinfo", patterns: { "url-userinfo": URL_USERINFO }, redact: redactUserinfo },
  replacing(
    "query-credential",
    /([?&](?:token|key|secret|password|access_token|accesstoken|refresh_token|id_token|auth_token|private_token|api_key|apikey|client_secret|sig|signature|x-amz-security-token|x-amz-signature|x-goog-signature)=)[^ &#"'<>]+/gi,
    "$1***"
  ),
  replacing(
    "connection-string-password",
    /\b(password[ \ufffe\uffff]*=[ \ufffe\uffff]*)(?:(')(?:[^'\\]|\\.)*('?)|[^ &#"'<>]+)/gi,
    "$1$2***$3"
  ),
  replacing(
    "authorization-header",
    /(authorization\\?["']?[ \ufffe\uffff]*[:=][ \ufffe\uffff]*)(?:(\\["'](?:(?:bearer|basic|token|digest)[ \ufffe\uffff]+)?)[^"'\\]+|(["'](?:(?:bearer|basic|token|digest)[ \ufffe\uffff]+)?)(?:[^"'\\]|\\.)+|(\[?(?:(?:bearer|basic|token|digest)[ \ufffe\uffff]+)?)[^)\]}>]+)/gi,
    "$1$2$3$4***"
  ),
  replacing(
    "api-key-header",
    new RegExp(
      String.raw`((?:api-key|application-key|ocp-apim-subscription-key|x-subscription-token)\\?["']?[ \ufffe\uffff]*[:=][ \ufffe\uffff]*\\?["']?)${LABELED_WORD}`,
      "gi"
    ),
    "$1***"
  ),
  replacing(
    "json-member",
    /(\\?["'](?:api_key|access_token)\\?["'][ \ufffe\uffff]*:[ \ufffe\uffff]*\\?["'])[^"'\\]+/gi,
    "$1***"
  ),
  replacing(
    "bearer",
    new RegExp(String.raw`\b(bearer[ \ufffe\uffff]+)${LABELED_WORD}`, "gi"),
    "$1***"
  ),
  replacing(
    "github-token",
    new RegExp(String.raw`\b(gh[pousr]_|github_pat_)(?:[A-Za-z0-9._-]|${HELD_SEQUENCE}){20,}`, "g"),
    "$1***"
  ),
  {
    name: "jwt",
    patterns: {
      "jwt-first-unheld": JWT_FIRST_UNHELD,
      "jwt-first-after-held": JWT_FIRST_AFTER_HELD,
      "jwt-first-after-sequence": JWT_FIRST_AFTER_SEQUENCE,
      "jwt-second": JWT_SECOND,
      "jwt-third": JWT_THIRD,
    },
    redact: redactJwts,
  },
  replacing(
    "prefixed-token",
    new RegExp(
      String.raw`\b(sk-|dsp_|ddsat_|ddpat_|ddapp_|ya29\.|xox[a-z]-|glpat-|npm_)(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){20,}`,
      "g"
    ),
    "$1***"
  ),
  replacing(
    "google-api-key",
    new RegExp(String.raw`\b(AIza)(?:[A-Za-z0-9_-]|${HELD_SEQUENCE}){35,}`, "g"),
    "$1***"
  ),
  replacing(
    "aws-access-key-id",
    new RegExp(String.raw`\b(AKIA|ASIA)(?:(?:${HELD_SEQUENCE})*[A-Z0-9]){16}\b`, "g"),
    "$1***"
  ),
];

/** Every regular expression `cleanDetail` runs, by name: each rule's and each held reading's. The
 * analyzer rows of `capability-report-patterns.test.ts` read each one; its trailing-space trim
 * runs none (`withoutTrailingSpaces`). */
export const CLEAN_DETAIL_PATTERNS: Readonly<Record<string, RegExp>> = Object.fromEntries([
  ...CREDENTIAL_RULES.flatMap((rule) => Object.entries(rule.patterns)),
  ...HELD_READINGS.map(({ name, pattern }) => [name, pattern] as const),
]);

/** The most passes `redactCredentials` makes: the daemon's `maxRedactionPasses`. */
const MAX_REDACTION_PASSES = 8;

/**
 * The work `cleanDetail` has done in this process, counted where it is spent, so a test holds it
 * to the length of the detail rather than to the time it took: each character a rule's pass is
 * handed (`redactCredentials`), and each character its trailing-space trim is handed
 * (`withoutTrailingSpaces`). A step a regular expression takes inside one pass is not counted,
 * because JavaScriptCore counts none; recheck's reading of each pattern is what holds a pass
 * linear (`capability-report-patterns.test.ts`).
 */
let ruleCharactersHanded = 0;
let trimCharactersHanded = 0;

/** How many characters the passes of `CREDENTIAL_RULES` have been handed in this process. */
export function credentialRuleCharacters(): number {
  return ruleCharactersHanded;
}

/** How many characters `cleanDetail`'s trailing-space trim has been handed in this process. */
export function trailingSpaceTrimCharacters(): number {
  return trimCharactersHanded;
}

/** `text` with every `CREDENTIAL_RULES` match replaced, rule by rule, pass after pass until a pass
 * changes nothing (at most `MAX_REDACTION_PASSES`), as the daemon's `redactCredentials` does. */
function redactCredentials(text: string): string {
  let line = text;
  for (let pass = 0; pass < MAX_REDACTION_PASSES; pass++) {
    let next = line;
    for (const rule of CREDENTIAL_RULES) {
      ruleCharactersHanded += next.length;
      next = rule.redact(next);
    }
    if (next === line) break;
    line = next;
  }
  return line;
}

/** `text` without its trailing spaces: the daemon's `strings.TrimRight(cut, " ")`. It reads back
 * from the end once, where the pattern `/ +$/` it replaces starts a scan at every space of a run,
 * which recheck reads as quadratic. */
function withoutTrailingSpaces(text: string): string {
  trimCharactersHanded += text.length;
  let end = text.length;
  while (end > 0 && text.charCodeAt(end - 1) === 0x20) end--;
  return text.slice(0, end);
}

/** `text` without its last code point, a surrogate pair's two halves together. */
function withoutLastCodePoint(text: string): string {
  const last = text.charCodeAt(text.length - 1);
  return text.slice(0, last >= 0xdc00 && last <= 0xdfff && text.length > 1 ? -2 : -1);
}

/**
 * A detail as the daemon's `cleanDetail` (`packages/daemon/internal/capabilities`) keeps it, in its
 * steps, which its comment explains, and held to the same shared fixture: one line, every
 * credential redacted, cut at 1024 UTF-8 bytes. Every space rune is a space, U+009B is held as
 * `C1_INTRODUCER`, and every other control character (and each marker itself) is held; the rules
 * run on that, then, when anything was held, on each of `HELD_READINGS` in turn, each time until a
 * pass changes nothing. After a cut, trailing space goes, then trailing words, and within a last
 * word trailing characters, while the rules would still change what is left, but never the last
 * character; so cleaning what this returns gives it back unchanged, and a cut never empties a
 * detail that had text. The daemon cleans the report again, which leaves it as it is; this copy
 * keeps a credential inside the pod when the daemon is a contract-21 release from before that
 * cleaning (legion-v11.5.0, v11.5.1).
 */
export function cleanDetail(text: string): string {
  let marked = "";
  for (const char of text) {
    const code = char.codePointAt(0) ?? 0;
    // Go's unicode.IsControl (C0, DEL and C1), the three markers themselves, and the replacement
    // character an invalid UTF-8 byte decodes to.
    const control =
      code < 0x20 ||
      (code >= 0x7f && code < 0xa0) ||
      code === 0xfffe ||
      code === 0xfdd0 ||
      code === 0xfffd;
    marked += isSpace(code) ? " " : code === 0x9b ? C1_INTRODUCER : control ? HELD : char;
  }
  let redacted = redactCredentials(marked);
  if (marked.includes(HELD) || marked.includes(C1_INTRODUCER)) {
    for (const { pattern, replacement } of HELD_READINGS) {
      const read = redacted.replace(pattern, replacement);
      if (read !== redacted) redacted = redactCredentials(read);
    }
  }
  const line = redacted
    .split(" ")
    .filter((field) => field !== "")
    .join(" ");
  let cut = withoutTrailingSpaces(truncateUtf8(line, MAX_DETAIL_BYTES));
  if (cut.length < line.length) {
    while (redactCredentials(cut) !== cut) {
      const space = cut.lastIndexOf(" ");
      cut = space > 0 ? cut.slice(0, space) : withoutLastCodePoint(cut);
    }
  }
  return cut;
}
