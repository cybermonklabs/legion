// Turns the public copy of a generated fixture (make-sample.mjs --public-out, which a private
// repository's oracle Job writes in place of argv) back into the argv list, where the repository can
// be read. It reads the commit through git (no checkout needed), takes each identifier in the
// commit's changed files (then, for a value not found there, in the whole tree) and each directory of
// a changed file, and keeps the one whose SHA-256 and byte count match each placeholder. Each
// rebuilt argv must match its argvSha256. It prints only counts; the fixture it writes holds the
// repository's symbol names and paths, so keep it where the repository may be read.
//
// node resolve-sample.mjs --git-dir <repository that holds the commit> --public <public.json> --out <fixture.json>
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

const { values } = parseArgs({
  options: { "git-dir": { type: "string" }, public: { type: "string" }, out: { type: "string" } },
});
for (const name of ["git-dir", "public", "out"]) {
  if (!values[name]) throw new Error(`--${name} is required`);
}
const pub = JSON.parse(readFileSync(values.public, "utf8"));
const commit = pub.commit;
const parent = pub.sample?.parent;
if (!/^[0-9a-f]{40}$/.test(commit ?? "")) throw new Error("the public fixture names no commit");
const sha256 = (text) => createHash("sha256").update(text).digest("hex");
const git = (...args) =>
  execFileSync("git", ["--git-dir", values["git-dir"], ...args], { maxBuffer: 1024 * 1024 * 1024 });

const wanted = new Map(Object.entries(pub.values ?? {}));
const found = new Map();
const offer = (text) => {
  if (found.size === wanted.size) return;
  const digest = sha256(text);
  for (const [key, want] of wanted) {
    if (!found.has(key) && want.sha256 === digest && want.bytes === Buffer.byteLength(text))
      found.set(key, text);
  }
};

const changed = parent
  ? git("diff", "--no-renames", "--name-only", "-z", parent, commit)
      .toString()
      .split("\0")
      .filter(Boolean)
  : [];
if (parent && sha256(changed.join("\0")) !== pub.sample.changedFilesSha256) {
  console.log(
    "UNKNOWN: this repository's diff of the commit and its parent is not the one the Job read"
  );
  process.exit(2);
}
for (const path of changed) {
  for (let i = path.indexOf("/"); i !== -1; i = path.indexOf("/", i + 1)) offer(path.slice(0, i));
}
const identifiers = /[A-Za-z_$][A-Za-z0-9_$]*/g;
const present = new Set(
  git("ls-tree", "-r", "-z", "--name-only", commit).toString().split("\0").filter(Boolean)
);
for (const path of changed) {
  if (found.size === wanted.size) break;
  if (!present.has(path)) continue;
  for (const m of git("show", `${commit}:${path}`).toString("latin1").matchAll(identifiers))
    offer(m[0]);
}
if (found.size < wanted.size) {
  // A caller or a fallback symbol can be defined in a file that did not change. Search the whole
  // tree only for whole words of each missing value's byte length, which keeps the output small.
  const lengths = [
    ...new Set([...wanted].filter(([key]) => !found.has(key)).map(([, want]) => want.bytes)),
  ];
  for (const length of lengths) {
    if (found.size === wanted.size || length < 1) break;
    const pattern = `[A-Za-z_$][A-Za-z0-9_$]{${length - 1}}`;
    let out = "";
    try {
      out = git("grep", "-I", "-h", "-o", "-w", "-E", pattern, commit).toString("latin1");
    } catch {
      continue; // git grep exits 1 when nothing matches
    }
    for (const word of new Set(out.split("\n"))) {
      if (word.length === length) offer(word);
      if (found.size === wanted.size) break;
    }
  }
}

const fill = (text) =>
  typeof text === "string"
    ? text.replace(/^\{([a-z]\d+)\}$/, (all, key) => found.get(key) ?? all)
    : text;
let matched = 0;
const commands = pub.commands.map((c) => {
  const argv = c.template.map(fill);
  if (sha256(JSON.stringify(argv)) === c.argvSha256) matched++;
  return {
    name: c.name,
    tool: Object.fromEntries(Object.entries(c.tool).map(([k, v]) => [k, fill(v)])),
    argv,
  };
});
console.log(
  `resolved ${found.size} of ${wanted.size} values; ${matched} of ${commands.length} argv match their SHA-256; changed files ${changed.length}`
);
if (found.size !== wanted.size || matched !== commands.length) process.exit(1);
writeFileSync(
  values.out,
  `${JSON.stringify({ repo: pub.repo, commit, generator: pub.generator, resolvedFrom: "public fixture", sample: pub.sample, commands }, null, 2)}\n`,
  { mode: 0o600 }
);
