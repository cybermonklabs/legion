import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";

// Parsers for documents the cap harness reads. No parser starts a process or calls a route.
const read = (path: string): string => readFileSync(path, "utf8");
const emit = (value: unknown): void => console.log(JSON.stringify(value));
const quoted = (text: string): string[] =>
  [...text.matchAll(/"(?:[^"\\]|\\.)*"/g)].map((match) => JSON.parse(match[0]) as string);
const sourceRepository = "https://github.com/cybermonklabs/legion";

function object(value: unknown): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value))
    throw new Error("expected an object");
  return value as Record<string, unknown>;
}

function roleOf(member: string, reader: boolean, artifact: boolean): string {
  if (reader && !artifact && member.startsWith("packages/envoy/internal/cipher/")) return "broker";
  if (reader && !artifact && member.startsWith("packages/envoy/internal/dispatch/"))
    return "dispatch";
  if (!artifact && member.startsWith("packages/dispatch/web/")) return "web";
  if (!artifact && member.startsWith("packages/envoy-client/src/")) return "client";
  if (reader && (!artifact || member.endsWith(".md"))) return "operator-procedure";
  return "artifact";
}

function inventory(path: string): void {
  const source = read(path);
  const start = source.indexOf("var pendingReaderContracts =");
  const end = source.indexOf("\nfunc pendingFiles(", start);
  const recording = source.indexOf("func pendingRecordingContract()");
  if (start < 0 || end < 0 || recording < 0) throw new Error("inventory declarations missing");
  const blocks = [...source.slice(start, end).matchAll(/\n\t\{\n([\s\S]*?)\n\t\},/g)].map((m) => {
    const block = m[1];
    if (block === undefined) throw new Error("inventory row cannot be parsed");
    return block;
  });
  blocks.push(source.slice(recording));
  const seen = new Set<string>();
  for (const block of blocks) {
    const why = block.match(/\bwhy:\s*("(?:[^"\\]|\\.)*")/)?.[1];
    const files = block.match(
      /\bfiles:\s*(pendingFiles\("(?:[^"\\]|\\.)*",\s*`[\s\S]*?`\)|\[\]string\{[^}]*\})/
    )?.[1];
    if (why === undefined || files === undefined) throw new Error("inventory row cannot be parsed");
    let members: string[];
    if (files.startsWith("pendingFiles")) {
      const prefix = quoted(files)[0];
      if (prefix === undefined) throw new Error("inventory names missing");
      const names = files.match(/`([\s\S]*?)`/)?.[1];
      if (names === undefined) throw new Error("inventory names missing");
      members = names
        .trim()
        .split(/\s+/)
        .map((name) => prefix + name);
    } else members = quoted(files);
    const tests = [
      ...block.matchAll(
        /(?:goTest|tsTest)\(("(?:[^"\\]|\\.)*"),\s*("(?:[^"\\]|\\.)*")\)|where:\s*("(?:[^"\\]|\\.)*"),\s*name:\s*("(?:[^"\\]|\\.)*")/g
      ),
    ].map((m) => {
      const where = m[1] ?? m[3];
      const name = m[2] ?? m[4];
      if (where === undefined || name === undefined)
        throw new Error("inventory row cannot be parsed");
      return { where: JSON.parse(where), name: JSON.parse(name) };
    });
    const reason = JSON.parse(why) as string;
    for (const member of members) {
      if (seen.has(member)) throw new Error("duplicate inventory member");
      seen.add(member);
      const artifact =
        /(?:_test\.go$|\.test\.[^.]+$|\.e2e\.ts$|\/testdata\/|\/__[^/]+__\/|\/fixtures\/|\.md$|\.ya?ml$|\.json$|\.txt$|\.har$|\/migrations\/)/.test(
          member
        );
      const reader = /^(reader|reader\/producer|reader\/contract|documented reader)/.test(reason);
      const role = roleOf(member, reader, artifact);
      emit({ member, required_behavior: reason, tests, role });
    }
  }
  if (!seen.size) throw new Error("empty inventory");
}

function approval(path: string, current: string, redacted?: string): void {
  const html = read(path);
  const forms = [...html.matchAll(/<form\b[^>]*>[\s\S]*?<\/form>/g)].map((m) => m[0]);
  const decisionForms = forms.filter((form) => /<button\b[^>]*name="decision"/.test(form));
  const records = decisionForms.map(
    (form) => form.match(/<input\b[^>]*name="record"[^>]*value="([a-f0-9]{64})"/)?.[1]
  );
  if (records.some((id) => !id)) throw new Error("decision form has no record id");
  const note = html.match(
    /(\d+) more pending requests are not shown here; they appear once these are decided\./
  );
  const currentCards = [...html.matchAll(new RegExp(`id="record-${current}"`, "g"))].length;
  emit({
    records,
    decision_forms: records.length,
    current_occurrences: records.filter((id) => id === current).length,
    current_cards: currentCards,
    unshown: note ? Number(note[1]) : 0,
  });
  if (redacted) {
    const redactedForms = decisionForms.map((form) =>
      form.replace(/<input\b[^>]*>/g, (input) => (/name="record"/.test(input) ? input : ""))
    );
    writeFileSync(redacted, `${redactedForms.join("\n")}\n${note ? `<p>${note[0]}</p>\n` : ""}`);
  }
}

function image(directory: string, pin: string): void {
  const receipt = object(JSON.parse(read(join(directory, "receipt.json"))));
  const raw = readFileSync(join(directory, "image-manifest.json"));
  const digest = createHash("sha256").update(raw).digest("hex");
  if (
    !/^[A-Za-z0-9][A-Za-z0-9._/:+-]*@sha256:[a-f0-9]{64}$/.test(pin) ||
    receipt.image !== pin ||
    receipt.manifest_sha256 !== digest ||
    !pin.endsWith(`@sha256:${digest}`)
  ) {
    throw new Error("registry receipt is not bound to the pin");
  }
  if (
    typeof receipt.captured_at !== "string" ||
    !Number.isFinite(Date.parse(receipt.captured_at))
  ) {
    throw new Error("registry capture time missing");
  }
  const manifest = object(JSON.parse(raw.toString("utf8")));
  const media = JSON.parse(read(join(directory, "media-type.json"))) as unknown;
  const platforms = JSON.parse(read(join(directory, "platforms.json"))) as unknown;
  if (
    manifest.mediaType !== media ||
    !isDeepStrictEqual(receipt.manifest, manifest) ||
    !Array.isArray(platforms) ||
    !isDeepStrictEqual(receipt.platforms, platforms)
  ) {
    throw new Error("registry capture documents disagree");
  }
  const serving = [`sha256:${digest}`];
  let expected: string[];
  if (typeof media === "string" && /image\.index|manifest\.list/.test(media)) {
    if (!Array.isArray(manifest.manifests)) throw new Error("index descriptors missing");
    expected = [];
    for (const value of manifest.manifests) {
      const descriptor = object(value);
      const platform = object(descriptor.platform);
      if (platform.os === "unknown" && platform.architecture === "unknown") continue;
      if (
        typeof platform.os !== "string" ||
        !platform.os ||
        typeof platform.architecture !== "string" ||
        !platform.architecture ||
        (platform.variant !== undefined && typeof platform.variant !== "string") ||
        typeof descriptor.digest !== "string" ||
        !/^sha256:[a-f0-9]{64}$/.test(descriptor.digest)
      ) {
        throw new Error("invalid real platform descriptor");
      }
      expected.push(
        `${platform.os}/${platform.architecture}${platform.variant ? `/${platform.variant}` : ""}`
      );
      serving.push(descriptor.digest);
    }
  } else if (
    typeof media === "string" &&
    /image\.manifest|distribution\.manifest\.v2/.test(media)
  ) {
    expected = ["single"];
  } else throw new Error("unsupported registry media type");
  if (
    !expected.length ||
    new Set(expected).size !== expected.length ||
    platforms.length !== expected.length
  )
    throw new Error("real platform coverage missing");
  let revision: string | undefined;
  for (const [index, value] of platforms.entries()) {
    const platform = object(value);
    const labels = object(platform.labels);
    const named = labels["org.opencontainers.image.revision"];
    if (
      platform.platform !== expected[index] ||
      labels["org.opencontainers.image.source"] !== sourceRepository ||
      typeof named !== "string" ||
      !/^[a-f0-9]{40}$/.test(named) ||
      (revision !== undefined && revision !== named)
    ) {
      throw new Error("platform labels absent, foreign or disagreeing");
    }
    revision = named;
  }
  emit({
    image: pin,
    manifest_sha256: digest,
    captured_at: receipt.captured_at,
    revision,
    source: sourceRepository,
    platforms: expected,
    serving_digests: serving,
  });
}

function pin(path: string, key: string): void {
  const text = read(path);
  try {
    const parsed: unknown = JSON.parse(text);
    const root = object(parsed);
    let value: unknown = root[key];
    if (!Object.hasOwn(root, key)) {
      value = root;
      for (const part of key.split(".")) value = object(value)[part];
    }
    if (typeof value !== "string") throw new Error("pin key is not a string");
    console.log(value);
    return;
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
  }
  // Pulumi stack files use literal, sometimes quoted, keys (including their namespace colon).
  const values = text.split("\n").flatMap((line) => {
    const trimmed = line.trimStart();
    const prefix = [key, `"${key}"`, `'${key}'`].find((candidate) =>
      trimmed.startsWith(`${candidate}:`)
    );
    if (!prefix) return [];
    let value = trimmed.slice(prefix.length + 1).trim();
    if (value.startsWith('"')) value = JSON.parse(value);
    else if (value.startsWith("'") && value.endsWith("'"))
      value = value.slice(1, -1).replaceAll("''", "'");
    else value = value.replace(/\s+#.*$/, "");
    return [value];
  });
  if (values.length !== 1 || !values[0]) throw new Error("pin key absent or repeated");
  console.log(values[0]);
}

function windowStart(fleet: string, apply: string, end: string): void {
  const instant = (value: string): bigint => {
    const parts = value.match(
      /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/
    );
    if (!parts) throw new Error("invalid observation time");
    const dateTime = parts[1];
    const zone = parts[3];
    if (dateTime === undefined || zone === undefined) throw new Error("invalid observation time");
    const ms = Date.parse(dateTime + zone);
    if (!Number.isFinite(ms)) throw new Error("invalid observation time");
    return BigInt(ms) * 1_000_000n + BigInt((parts[2] ?? "").padEnd(9, "0"));
  };
  const start = instant(fleet) >= instant(apply) ? fleet : apply;
  if (instant(start) > instant(end)) throw new Error("observation window ends before it starts");
  console.log(start);
}

try {
  const [mode, ...args] = process.argv.slice(2);
  const required = (at: number): string => {
    const value = args[at];
    if (value === undefined) throw new Error("missing parser argument");
    return value;
  };
  switch (mode) {
    case "inventory":
      inventory(required(0));
      break;
    case "approval":
      approval(required(0), required(1), args[2]);
      break;
    case "image":
      image(required(0), required(1));
      break;
    case "pin":
      pin(required(0), required(1));
      break;
    case "window":
      windowStart(required(0), required(1), required(2));
      break;
    default:
      throw new Error("unknown parser");
  }
} catch {
  console.error("pending-cap-evidence: document missing, malformed or unsupported");
  process.exitCode = 1;
}
