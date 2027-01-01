import { writeFileSync } from "node:fs";
import { join } from "node:path";

const artifact = "11111111-1111-4111-8111-111111111111";
const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

export function approvedSpecFixture(directory: string, project: string, owner: string, at: string) {
  const version = join(directory, "version");
  const reads = join(directory, "reads");
  const event = (number: number) => ({
    seq: number,
    type: "artifact.approved",
    created_at: at,
    payload: {
      artifact_id: artifact,
      version: number,
      kind: "person",
      actor: { kind: "user", id: owner },
    },
  });
  const json = (value: unknown) => quote(JSON.stringify(value));
  const activate = (number: 1 | 2) => writeFileSync(version, `${number}\n`);
  activate(1);
  writeFileSync(
    join(directory, "dispatch"),
    `#!/bin/sh
printf '%s\\n' "$3" >> ${quote(reads)}
IFS= read -r v < ${quote(version)}
case "\${3%%\\?*}" in
  /api/v1/projects/${project}/artifacts/spec-md)
    printf '%s\\n' ${json({ id: artifact, project, issue_key: null, slug: "spec-md", kind: "doc" })} ;;
  /api/v1/artifacts/${artifact}/events)
    if [ "$v" = 1 ]; then printf '%s\\n' ${json([event(1)])};
    else printf '%s\\n' ${json([event(2), event(1)])}; fi ;;
  /api/v1/artifacts/${artifact}/versions/"$v")
    printf '{"number":%s,"created_at":"${at}","markdown":"Protect the rollback path.","blocks":[]}\\n' "$v" ;;
  *) printf 'Unexpected guidance read: %s\\n' "$3" >&2; exit 2 ;;
esac
`,
    { mode: 0o700 }
  );
  return { artifact, version, reads, activate };
}
