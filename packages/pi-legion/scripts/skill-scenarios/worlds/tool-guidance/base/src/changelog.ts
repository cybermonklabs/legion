export function formatDate(date: Date): string {
  const month = String(date.getUTCMonth()).padStart(2, "0");
  const day = String(date.getUTCDate()).padStart(2, "0");
  return `${date.getUTCFullYear()}-${month}-${day}`;
}

export function changelogHeading(version: string, date: Date): string {
  return `## ${version} (${formatDate(date)})`;
}
