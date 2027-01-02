import { asObject } from "./json.ts";

const localOrigin = "http://dispatch";
const uploadPath = "/api/v2/artifacts";
const legacyUploadPath = /^\/api\/v[12]\/(issues|projects)\/([A-Z][A-Z0-9]*(?:-\d+)?)\/artifacts$/;
const editPath =
  /^\/api\/v([12])\/artifacts\/([0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})\/edits$/;
const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
const projectKey = /^[A-Z][A-Z0-9]*$/;
const uploadMembers = ["name", "content", "summary", "actor", "precondition"];
const editMembers = ["ops", "summary", "actor", "precondition", "delete_count"];

function validId(value: unknown): value is string {
  return typeof value === "string" && value.length > 0 && !/[\s\p{Cc}]/u.test(value);
}

function validMetadata(input: Record<string, unknown>, members: string[]): boolean {
  return (
    Object.keys(input).every((member) => members.includes(member)) &&
    (input.summary === undefined || typeof input.summary === "string") &&
    (input.actor === undefined || asObject(input.actor) !== null)
  );
}

function validPrecondition(value: unknown, edit: boolean): boolean {
  if (value === undefined) return true;
  const precondition = asObject(value);
  if (!precondition) return false;
  const { document, blocks } = precondition;
  return (
    Object.keys(precondition).every(
      (member) => member === "document" || (edit && member === "blocks")
    ) &&
    (document === undefined || validId(document)) &&
    (blocks === undefined ||
      (Array.isArray(blocks) &&
        blocks.every((block) => {
          const object = asObject(block);
          return (
            object &&
            Object.keys(object).length === 2 &&
            validId(object.id) &&
            validId(object.token)
          );
        }))) &&
    (document !== undefined || (Array.isArray(blocks) && blocks.length > 0))
  );
}

function validEdit(input: Record<string, unknown>): boolean {
  const { ops, delete_count: deleteCount } = input;
  return (
    validMetadata(input, editMembers) &&
    validId(asObject(input.precondition)?.document) &&
    validPrecondition(input.precondition, true) &&
    Array.isArray(ops) &&
    ops.length > 0 &&
    ops.every((operation) => validId(asObject(operation)?.op)) &&
    (deleteCount === undefined ||
      (typeof deleteCount === "number" && Number.isSafeInteger(deleteCount) && deleteCount >= 0))
  );
}

function validLedger(input: Record<string, unknown>, raw: string): boolean {
  const { name, content, actor: inputActor } = input;
  const actor = asObject(inputActor);
  const day =
    typeof name === "string"
      ? /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/.exec(name)?.[1]
      : undefined;
  return (
    !!day &&
    name === `owner-proxy-record-${day}.md` &&
    content === `# Owner proxy record ${day}\n` &&
    Object.keys(input).length === 3 &&
    actor?.kind === "session" &&
    validId(actor.id) &&
    Object.keys(actor).length === 2 &&
    Array.from(raw.matchAll(/"(?:[^"\\]|\\.)*"\s*(:)?/gs)).filter((token) => token[1]).length === 5
  );
}

function uploadOwner(path: string, url: URL, allowLegacy: boolean) {
  if (url.pathname === uploadPath) {
    const owners = [...url.searchParams].filter(([field]) => field !== "free_name");
    const [scope, id] = owners[0] ?? [];
    const freeNameFlags = url.searchParams.getAll("free_name");
    if (
      owners.length !== 1 ||
      freeNameFlags.length > 1 ||
      (freeNameFlags.length === 1 && freeNameFlags[0] !== "true") ||
      !validId(id)
    )
      return;
    const freeName = freeNameFlags.length === 1;
    if (scope === "issue" && issueKey.test(id)) return { scope, id, freeName };
    if (scope === "project" && projectKey.test(id)) return { scope, id, freeName };
    if (scope === "agent") return { scope, id, freeName };
    return;
  }
  if (!allowLegacy) return;
  const [, collection, id] = legacyUploadPath.exec(path) ?? [];
  if (collection === "issues" && id && issueKey.test(id))
    return { scope: "issue", id, freeName: false } as const;
  if (collection === "projects" && id && projectKey.test(id))
    return { scope: "project", id, freeName: false } as const;
}

export function artifactPostDestination(
  path: string,
  body: string | undefined,
  ledgerOnly = false,
  allowLegacy = false
): string | undefined {
  const url = URL.parse(path, localOrigin);
  if (body === undefined || path.includes("#") || url?.href !== `${localOrigin}${path}`) return;
  let input: Record<string, unknown> | null;
  try {
    input = asObject(JSON.parse(body));
  } catch {
    return;
  }
  if (!input) return;
  const [, apiVersion, artifact] = editPath.exec(path) ?? [];
  if (artifact) {
    if (ledgerOnly || (apiVersion === "1" && !allowLegacy) || !validEdit(input)) return;
    return `dispatch://artifact/${artifact}`;
  }
  const owner = uploadOwner(path, url, allowLegacy);
  if (!owner || !validMetadata(input, uploadMembers)) return;
  if (ledgerOnly) {
    if (owner.scope !== "project" || owner.freeName || !validLedger(input, body)) return;
  } else if (
    typeof input.name !== "string" ||
    !input.name.trim() ||
    typeof input.content !== "string" ||
    !validPrecondition(input.precondition, false) ||
    (owner.freeName && input.precondition !== undefined)
  ) {
    return;
  }
  return owner.scope === "agent"
    ? `dispatch://agent/${encodeURIComponent(owner.id)}`
    : `dispatch://${owner.id}`;
}
