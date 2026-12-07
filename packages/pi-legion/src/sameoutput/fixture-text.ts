/** Test data alone uses a string or {parts: string[]}; only tests join the parts. */
export type FixtureText = string | { readonly parts: readonly string[] };

/** Join fixture text throughout a parsed JSON value without changing its other members. */
export function joinFixtureParts(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(joinFixtureParts);
  if (value === null || typeof value !== "object") return value;
  if ("parts" in value) {
    if (
      Object.keys(value).length !== 1 ||
      !Array.isArray(value.parts) ||
      !value.parts.every((part: unknown) => typeof part === "string")
    ) {
      throw new Error("fixture text must be a string or an object holding only string parts");
    }
    return value.parts.join("");
  }
  return Object.fromEntries(
    Object.entries(value).map(([key, member]) => [key, joinFixtureParts(member)])
  );
}

/** The public credential formats the generated texts can contain, including named values.
 * These match JSON string tokens, as the public check does, not the cleaner's rules.
 * Splitting changes storage only: no character of the generated text is removed or replaced. */
const CREDENTIAL = new RegExp(
  [
    String.raw`\bgh[pousr]_[A-Za-z0-9]{36,}|\bgithub_pat_[A-Za-z0-9_]{22,}|\bglpat-[A-Za-z0-9_-]{20,}`,
    String.raw`\bsk-ant-[a-z]+[0-9]*-[A-Za-z0-9_-]{20,}|\bsk-(proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`,
    String.raw`\bsk-[A-Za-z0-9]{32,}|\b(AKIA|ASIA)[0-9A-Z]{16}\b|\bAIza[0-9A-Za-z_-]{35}`,
    String.raw`\bya29\.[0-9A-Za-z_-]{20,}|\bxox[abposr]-[0-9A-Za-z-]{10,}|\bnpm_[A-Za-z0-9]{36}\b`,
    String.raw`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`,
    String.raw`\b[Aa][Uu][Tt][Hh][Oo][Rr][Ii][Zz][Aa][Tt][Ii][Oo][Nn]:[ \t\n\v\f\r]*(?:[Bb][Aa][Ss][Ii][Cc]|[Tt][Oo][Kk][Ee][Nn])[ \t\n\v\f\r]+(?![^ \t\n\v\f\r]*not[-_]a[-_]secret)[A-Za-z0-9._~+/=-]{16,}`,
    String.raw`\b[Bb][Ee][Aa][Rr][Ee][Rr][ \t\n\v\f\r]+(?![^ \t\n\v\f\r]*not[-_]a[-_]secret)[A-Za-z0-9._~+/-]{20,}=*`,
    String.raw`\b[A-Za-z][A-Za-z0-9+.-]*://[^/ \t\n\v\f\r:@]+:(?!(?:[Pp][Aa][Ss][Ss](?:[Ww][Oo][Rr][Dd]|[Ww][Dd])?|[Ss][Ee][Cc][Rr][Ee][Tt]|[Tt][Oo][Kk][Ee][Nn]|[Xx]+)@)(?![^@ \t\n\v\f\r]*not[-_]a[-_]secret)[^/ \t\n\v\f\r@$<>{}*\[\]]{3,}@[^ \t\n\v\f\r/]+`,
    String.raw`\b[A-Za-z0-9_.-]{0,40}(?:[Pp][Aa][Ss][Ss][Ww][Oo][Rr][Dd]|[Pp][Aa][Ss][Ss][Ww][Dd]|[Pp][Aa][Ss][Ss][Pp][Hh][Rr][Aa][Ss][Ee]|[Aa][Pp][Ii][_-]?[Kk][Ee][Yy]|[Ss][Ee][Cc][Rr][Ee][Tt][_-]?[Kk][Ee][Yy]|[Aa][Cc][Cc][Ee][Ss][Ss][_-]?[Kk][Ee][Yy]|[Aa][Uu][Tt][Hh][_-]?[Tt][Oo][Kk][Ee][Nn]|[Aa][Cc][Cc][Ee][Ss][Ss][_-]?[Tt][Oo][Kk][Ee][Nn]|[Rr][Ee][Ff][Rr][Ee][Ss][Hh][_-]?[Tt][Oo][Kk][Ee][Nn]|[Cc][Ll][Ii][Ee][Nn][Tt][_-]?[Ss][Ee][Cc][Rr][Ee][Tt])["']?[ \t\n\v\f\r]*[:=][ \t\n\v\f\r]*["'](?![A-Z][A-Z0-9_]*["'])(?![^"']*not[-_]a[-_]secret)[^ \t\n\v\f\r"'$<>{}*]{8,}["']`,
    String.raw`\b(?:[Pp][Aa][Ss][Ss][Ww][Oo][Rr][Dd]|[Pp][Ww][Dd])=(?![^; \t\n\v\f\r]*not[-_]a[-_]secret)[^; \t\n\v\f\r"'$<>{}*]{6,};`,
    String.raw`\b(?:[A-Z0-9]+_)*(?:PASSWORD|PASSWD|PASSPHRASE|SECRET_KEY|API_KEY|APIKEY|ACCESS_KEY|CLIENT_SECRET|[A-Z0-9]+_TOKEN)=(?![^ \t\n\v\f\r]*not[-_]a[-_]secret)[^ \t\n\v\f\r"'$<>{}*\x60]{12,}`,
  ].join("|"),
  "g"
);

/** The check matches bytes, not Unicode whitespace or UTF-16 code units. Latin-1 gives each
 * UTF-8 byte one regex character, including each byte of a multi-byte password character. */
function credentialMatches(text: string): RegExpExecArray[] {
  return [...Buffer.from(JSON.stringify(text), "utf8").toString("latin1").matchAll(CREDENTIAL)];
}

/** Leave ordinary text plain; cut a credential only at the first character boundary that makes
 * fewer credential matches. Repeating that rule leaves the rest of each text in whole pieces. */
export function storeFixtureText(text: string): FixtureText {
  const matches = credentialMatches(text);
  const first = matches[0];
  if (first === undefined) return text;
  let encodedOffset = 1;
  let boundary = 0;
  for (const character of text) {
    boundary += character.length;
    encodedOffset += Buffer.byteLength(JSON.stringify(character)) - 2;
    if (encodedOffset <= first.index) continue;
    if (encodedOffset >= first.index + first[0].length) break;
    const left = text.slice(0, boundary);
    const right = text.slice(boundary);
    const remaining = credentialMatches(left).length + credentialMatches(right).length;
    if (remaining >= matches.length) continue;
    const before = storeFixtureText(left);
    const after = storeFixtureText(right);
    return {
      parts: [
        ...(typeof before === "string" ? [before] : before.parts),
        ...(typeof after === "string" ? [after] : after.parts),
      ],
    };
  }
  throw new Error("a generated credential has no split at a character boundary");
}
