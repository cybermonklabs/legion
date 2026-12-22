"""Change one feed rule in a scratch checkout and print the resulting diff."""

from difflib import unified_diff
from pathlib import Path
import sys


OUTBOX = "packages/envoy/internal/dispatch/outbox/publisher.go"
PRIORITIES = "packages/envoy/internal/dispatch/api/priorities.go"


def replace_once(source: str, old: str, new: str) -> str:
    count = source.count(old)
    if count != 1:
        raise ValueError(f"expected exactly one mutation site, found {count}: {old!r}")
    return source.replace(old, new, 1)


def drop_role(source: str) -> str:
    return replace_once(
        source,
        '\t\trole := contracts.ControllerRoleToken(strings.ToLower(event.Project))\n'
        '\t\td.addRole(role, "controller feed", role)\n',
        '\t\tif !strings.Contains(payloadString(event.Payload, "text"), "Publish the integration report") {\n'
        '\t\t\trole := contracts.ControllerRoleToken(strings.ToLower(event.Project))\n'
        '\t\t\td.addRole(role, "controller feed", role)\n'
        '\t\t}\n',
    )


def add_issue_route(source: str) -> str:
    return replace_once(
        source,
        "func OwnerSubjects(event model.Event, item contracts.Envelope) []string {\n"
        "\tif event.Type == model.ControllerFeedEventType {\n"
        "\t\treturn nil\n",
        "func OwnerSubjects(event model.Event, item contracts.Envelope) []string {\n"
        "\tif event.Type == model.ControllerFeedEventType {\n"
        "\t\tpayload, _ := event.Payload.(map[string]any)\n"
        "\t\tchanges, _ := payload[\"changes\"].([]any)\n"
        "\t\tfor _, raw := range changes {\n"
        "\t\t\tchange, _ := raw.(map[string]any)\n"
        "\t\t\tif issue, _ := change[\"issue\"].(string); issue != \"\" {\n"
        "\t\t\t\treturn []string{contracts.DispatchIssueSubject(event.Project, issue, event.Type)}\n"
        "\t\t\t}\n"
        "\t\t}\n"
        "\t\treturn nil\n",
    )


def read_after_delete(source: str) -> str:
    audience = (
        "\tprojects, err := s.priorityMemberProjects(ctx, tx, id, filled)\n"
        "\tif err != nil {\n"
        "\t\ts.writeHandlerError(w, r, err)\n"
        "\t\treturn\n"
        "\t}\n"
        "\tfeed, err := s.lockPriorityFeedProjects(ctx, tx, projects)\n"
        "\tif err != nil {\n"
        "\t\ts.writeHandlerError(w, r, err)\n"
        "\t\treturn\n"
        "\t}\n"
    )
    delete = (
        "\tif err := prioritystore.SetState(r.Context(), tx, id, prioritystore.StateGone, actor, s.clock().Now().UTC()); err != nil {\n"
        "\t\ts.refusePriorityWrite(w, r, id, err)\n"
        "\t\treturn\n"
        "\t}\n"
    )
    return replace_once(source, audience + delete, delete + audience)


def main() -> None:
    root, control = sys.argv[1:]
    path, mutate = {
        "no-role": (OUTBOX, drop_role),
        "post-delete": (PRIORITIES, read_after_delete),
        "ordinary-route": (OUTBOX, add_issue_route),
    }[control]
    target = Path(root) / path
    before = target.read_text()
    after = mutate(before)
    target.write_text(after)
    sys.stdout.writelines(unified_diff(before.splitlines(True), after.splitlines(True), path, path))


if __name__ == "__main__":
    main()
