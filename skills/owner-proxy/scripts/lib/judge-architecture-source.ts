export interface ArchitectureFile {
  path: string;
  source: string;
  blob: string;
  revision: string;
  date: string;
  text: string;
}

export const architecturePath = /^(?:.*\/)?ARCHITECTURE\.md$/s;
export const gitObject = /^[0-9a-f]{40}(?:[0-9a-f]{24})?$/;

export function architectureFile(
  repository: string,
  file: Omit<ArchitectureFile, "source">,
  cut?: string,
  ReadError: new (message: string) => Error = Error
): ArchitectureFile {
  const date = Date.parse(file.date);
  if (!gitObject.test(file.revision) || !Number.isFinite(date) || (cut && date > Date.parse(cut))) {
    throw new ReadError(`Cannot establish the revision for ${file.path} in ${repository}`);
  }
  const encodedPath = file.path.split("/").map(encodeURIComponent).join("/");
  return {
    ...file,
    date: new Date(date).toISOString(),
    source: `https://github.com/${repository}/blob/${file.revision}/${encodedPath}`,
  };
}

export function trackedBlob(
  repository: string,
  path: string,
  mode: unknown,
  type: unknown,
  sha: unknown,
  ReadError: new (message: string) => Error = Error
): string {
  if (
    (mode !== "100644" && mode !== "100755") ||
    type !== "blob" ||
    typeof sha !== "string" ||
    !gitObject.test(sha)
  ) {
    throw new ReadError(`Cannot read ${path} as a tracked file in ${repository}`);
  }
  return sha;
}
