export interface Version {
  major: number;
  minor: number;
  patch: number;
}

const FORM = /^(\d+)\.(\d+)\.(\d+)$/;

export function parseVersion(text: string): Version {
  const match = FORM.exec(text);
  if (match === null) throw new RangeError(`not an X.Y.Z version: ${text}`);
  return { major: Number(match[1]), minor: Number(match[2]), patch: Number(match[3]) };
}
