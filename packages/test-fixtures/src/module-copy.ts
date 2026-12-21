/**
 * A second copy of the TypeScript module at the absolute path `file`, loaded as Oh My Pi's
 * extension loader loads a package module that an extension imports: a Bun plugin serves the
 * file's source under `<file>?mtime=<mtime>`, which Bun keeps as a module of its own beside the one
 * a plain import of `file` loads, with classes of its own. A plain import with the query and no
 * plugin is the same module. `mtime` tells copies apart. The file's own imports resolve as usual.
 */
export async function moduleCopy<Module>(file: string, mtime: number): Promise<Module> {
  if (!file.startsWith("/") || !file.endsWith(".ts")) {
    throw new Error(`moduleCopy loads an absolute path to a .ts file, not ${file}`);
  }
  const escaped = file.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  Bun.plugin({
    name: `module copy ${mtime} of ${file}`,
    setup(build) {
      build.onLoad(
        { filter: new RegExp(`^${escaped}\\?mtime=${mtime}$`), namespace: "file" },
        async () => ({ contents: await Bun.file(file).text(), loader: "ts" })
      );
    },
  });
  return (await import(`${file}?mtime=${mtime}`)) as Module;
}
