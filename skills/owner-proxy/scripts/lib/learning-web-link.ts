export function learningWebLink(ref: string): string {
  if (!ref.startsWith("dispatch://")) return ref;
  const origin = process.env.DISPATCH_PUBLIC_URL ?? process.env.DISPATCH_URL;
  if (!origin) return ref;
  const base = new URL(origin);
  if ((base.protocol !== "https:" && base.protocol !== "http:") || base.username || base.password) {
    throw new Error("The configured Dispatch link origin is invalid");
  }
  const item =
    /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)\/(ask|comment)\/([a-f0-9-]+)(#b-[a-z0-9-]+)?$/i.exec(ref);
  if (item)
    return new URL(`/issues/${item[1]}/${item[2]}s/${item[3]}${item[4] ?? ""}`, base).toString();
  const documentAsk =
    /^dispatch:\/\/([A-Z][A-Z0-9]*)\/artifact\/([a-z0-9_.-]+)\/ask\/([a-f0-9-]+)(#b-[a-z0-9-]+)?$/i.exec(
      ref
    );
  if (!documentAsk) return ref;
  return new URL(
    `/projects/${documentAsk[1]}/documents/${documentAsk[2]}?ask=${documentAsk[3]}${documentAsk[4] ?? ""}`,
    base
  ).toString();
}
