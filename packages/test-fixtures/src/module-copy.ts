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
