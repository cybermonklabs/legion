import { join, resolve } from "node:path";

const [arm, sourceDir, outDir] = process.argv.slice(2);
if (!arm || !sourceDir || !outDir) throw new Error("expected control, source checkout and overlay output directory");
const controlDir = resolve(outDir);
const api = join(resolve(sourceDir), "packages/envoy/internal/dispatch/api");
const pass = join(api, "independent_pass.go");
const close = join(api, "close_basis.go");
const file = arm === "open" ? close : pass;
let input = await Bun.file(file).text();
function replace(pattern: RegExp, replacement: string, wanted = 1) {
  const count = [...input.matchAll(pattern)].length;
  if (count !== wanted) throw new Error(`${arm}: ${file} matched ${count} times, expected ${wanted}: ${pattern}`);
  input = input.replace(pattern, replacement);
}
switch (arm) {
  case "self":
    replace(/payload->'author'->>'agent_key'/g, "payload->'author'->>'session'", 3);
    break;
  case "unbound":
    replace(/if len\(missing\) != 0 \|\| !commitid\.Valid\(pr\.Head\) \{/g,
      'if (len(missing) != 0 && pr.TaskID != "") || !commitid.Valid(pr.Head) {');
    break;
  case "legacy":
    replace(/const engineRunWorkRecord = `[^`]*`/g,
      'const engineRunWorkRecord = `select 0::bigint as record_revision from issues where key=$1`');
    break;
  case "open":
    replace(/(if err != nil && !errors\.Is\(err, pgx\.ErrNoRows\) \{\s*return nil, err\s*\})\s*(\}\s*return merges, nil)/g,
      `$1
        if errors.Is(err, pgx.ErrNoRows) {
            err = q.QueryRow(ctx, \`select head_sha, base_ref from pull_request_heads
                where lower(repo)=$$1 and number=$$2 and state='open' and read_via is null\`,
                merge.repo, member.Number).Scan(&merge.commit, &merge.branch)
            if err != nil && !errors.Is(err, pgx.ErrNoRows) { return nil, err }
        }
    $2`);
    break;
  default:
    throw new Error(`unknown delivery control: ${arm}`);
}
const patched = join(controlDir, `${arm}.go`);
const overlay = join(controlDir, `${arm}.json`);
await Bun.write(patched, input);
await Bun.write(overlay, JSON.stringify({ Replace: { [file]: patched } }));
console.log(overlay);
