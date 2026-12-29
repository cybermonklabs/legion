// The engine keys each item by a Dispatch reference or a GitHub URL (C-record).
// A graph record is a file in the graph's repository, so its key is the URL of
// that file, and the kind maps the key back to the record path before it reads
// or acts.
const BLOB = "/blob/HEAD/";

export function graphItemUrl(repository: string, path: string): string {
  const encoded = path.split("/").map(encodeURIComponent).join("/");
  return `https://github.com/${repository}${BLOB}${encoded}`;
}

export function graphItemPath(repository: string, url: string): string | null {
  const prefix = `https://github.com/${repository}${BLOB}`;
  if (!url.startsWith(prefix)) return null;
  let path: string;
  try {
    path = url.slice(prefix.length).split("/").map(decodeURIComponent).join("/");
  } catch {
    return null;
  }
  return path !== "" && graphItemUrl(repository, path) === url ? path : null;
}
