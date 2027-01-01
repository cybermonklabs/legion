import { readdir } from "node:fs/promises";

export async function preloadJudgePolicies(): Promise<void> {
  const directory = new URL("../judge-policies/", import.meta.url);
  const entries = await readdir(directory, { withFileTypes: true }).catch(
    (error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return [];
      throw error;
    }
  );
  const filenames = entries
    .filter((entry) => entry.isFile() && entry.name.endsWith(".ts"))
    .map((entry) => entry.name)
    .sort();
  for (const filename of filenames) {
    await import(new URL(encodeURIComponent(filename), directory).href);
  }
}
