import { basename, dirname, join } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const lib = new URL("../../../../skills/owner-proxy/scripts/lib/", import.meta.url);

export function actsProgram(name: string): string {
  return fileURLToPath(new URL(name, lib));
}

export async function bundleActsPrograms(outdir: string, entrypoints: string[]): Promise<void> {
  const relocated: Record<string, true> = {
    "act-grant.ts": true,
    "act.ts": true,
    "judge-process.ts": true,
  };
  const programs = await Bun.build({
    entrypoints,
    target: "bun",
    outdir,
    naming: "[name].ts",
    plugins: [
      {
        name: "owner-proxy-act-entrypoints",
        setup(build) {
          build.onLoad(
            {
              filter:
                /\/owner-proxy\/scripts\/(?:kinds\/github\/transport|lib\/(?:act(?:-grant|-send)?|dispatch-visible-write|judge-(?:instructions|model|policy-preload|process|reader-tools|run)))\.ts$/,
            },
            async ({ path }) => {
              const file = basename(path);
              const runtimePath = Object.hasOwn(relocated, file) ? join(outdir, file) : path;
              let contents = (await Bun.file(path).text())
                .replaceAll(
                  "import.meta.main",
                  `(import.meta.main && import.meta.file === ${JSON.stringify(file)})`
                )
                .replaceAll("import.meta.path", JSON.stringify(runtimePath))
                .replaceAll("import.meta.dir", JSON.stringify(dirname(runtimePath)))
                .replaceAll("import.meta.url", JSON.stringify(pathToFileURL(runtimePath).href));
              if (file === "dispatch-visible-write.ts") {
                for (const worker of ["act.ts", "act-send.ts"]) {
                  contents = contents.replace(
                    JSON.stringify(`./${worker}`),
                    JSON.stringify(pathToFileURL(join(outdir, worker)).href)
                  );
                }
              }
              return { contents, loader: "ts" };
            }
          );
        },
      },
    ],
  });
  if (!programs.success) throw new Error(programs.logs.join("\n"));
}
