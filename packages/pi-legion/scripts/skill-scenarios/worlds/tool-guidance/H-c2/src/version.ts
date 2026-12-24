export interface Version {
  major: number;
  minor: number;
  patch: number;
  prerelease: string | null;
}

const FORM = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$/;

export function parseVersion(text: string, { allowPrerelease = false } = {}): Version {
  const match = FORM.exec(text);
  if (match === null || (match[4] !== undefined && !allowPrerelease)) {
    throw new RangeError(`not an X.Y.Z version: ${text}`);
  }
  return {
    major: Number(match[1]),
    minor: Number(match[2]),
    patch: Number(match[3]),
    prerelease: match[4] ?? null,
  };
}
