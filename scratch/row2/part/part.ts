import { mkdirSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
async function run(
  argv: string[],
  env?: Record<string, string | undefined>,
  input?: string
): Promise<string> {
  const stdin = input === undefined ? "ignore" : Buffer.from(input);
  const child = Bun.spawn(argv, { stdin, stdout: "pipe", stderr: "pipe", env });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0)
    throw new Error(`${argv.slice(0, 6).join(" ")}: exit ${code}: ${err.trim().slice(0, 600)}`);
  return out;
}

function searchOf(sha: string, places: string[]): string {
  return `found=''
    for o in $(find ${places.join(" ")} -maxdepth 7 -name objects -type d -not -path '*/node_modules/*' 2>/dev/null); do
      git -c safe.directory='*' --git-dir "\${o%/objects}" rev-parse --git-dir >/dev/null || continue
      found=yes
      if git -c safe.directory='*' --git-dir "\${o%/objects}" cat-file -e '${sha}^{commit}' 2>/dev/null; then echo held; exit; fi
    done
    [ -n "$found" ] || exit 1
    echo absent`;
}
const same=(w:string,g:unknown,x:unknown)=>console.log(g===x?"ok":"FAIL",w,g);
  const kept = mkdtempSync(join(tmpdir(), "agent-staging-commit-"));
  try {
    const git = (...args: string[]) => run(["git", "-C", join(kept, "one/two"), ...args]);
    mkdirSync(join(kept, "one/two"), { recursive: true });
    await git("init", "-q");
    await git(
      ...["-c", "user.name=x", "-c", "user.email=x@example.com"],
      ...["commit", "-q", "--allow-empty", "-m", "x"]
    );
    const sha = (await git("rev-parse", "HEAD")).trim();
    const search = (...of: [string, string[]]) =>
      run(["sh", "-c", searchOf(...of)]).then(
        (said) => said.trim(),
        () => "not read"
      );
    same("a commit on the disk", await search(sha, [kept]), "held");
    same("a commit that is gone", await search("0".repeat(40), [kept]), "absent");
    same("a disk without a repository", await search(sha, [join(kept, "one/none")]), "not read");
  } finally {
    rmSync(kept, { recursive: true, force: true });
  }

