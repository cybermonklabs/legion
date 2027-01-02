function pinned(from: string): Record<string, string> {
  const versions: Record<string, string> = {};
  const walked = new Set<string>();
  const walk = (directory: string, names: string[]): void => {
    for (const name of names) {
      const at = dirname(Bun.resolveSync(`${name}/package.json`, directory));
      if (walked.has(at)) continue;
      walked.add(at);
      const { version, dependencies } = JSON.parse(readFileSync(join(at, "package.json"), "utf8"));
      if (versions[name] !== undefined && versions[name] !== version) {
        throw new Error(`the workspace has ${name} at ${versions[name]} and at ${version}`);
      }
      versions[name] = version;
      walk(at, Object.keys(dependencies ?? {}));
    }
  };
  walk(from, ["remark-parse", "remark-gfm"]);
  return versions;
}
