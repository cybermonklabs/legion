import { dirname, join } from "node:path";
import { readFileSync } from "node:fs";
const walk = (from: string) => {
  const seen = new Map<string, Set<string>>();
  const done = new Set<string>();
  const go = (dir: string, names: string[]) => {
    for (const name of names) {
      let at: string;
      try { at = dirname(Bun.resolveSync(`${name}/package.json`, dir)); } catch { continue; }
      const m = JSON.parse(readFileSync(join(at, "package.json"), "utf8"));
      (seen.get(name) ?? seen.set(name, new Set()).get(name)!).add(m.version);
      if (done.has(at)) continue;
      done.add(at);
      go(at, Object.keys(m.dependencies ?? {}));
    }
  };
  go(from, ["remark-parse", "remark-gfm"]);
  return seen;
};
const [here, oracle] = process.argv.slice(2).map(walk);
for (const name of new Set([...here.keys(), ...oracle.keys()])) {
  const a = [...(here.get(name) ?? [])].sort().join(), b = [...(oracle.get(name) ?? [])].sort().join();
  if (a !== b) console.log(`${name}: workspace ${a || "none"}, oracle ${b || "none"}`);
}
console.log("compared", here.size, "packages");
