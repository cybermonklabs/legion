"""Change one feed rule in a scratch checkout and print the resulting diff."""

from difflib import unified_diff
from functools import partial
from pathlib import Path
import sys


OUTBOX = "packages/envoy/internal/dispatch/outbox/publisher.go"
ROLE = "packages/envoy/internal/dispatch/outbox/role.go"
FEED = "packages/envoy/internal/dispatch/api/controller_feed.go"
PRIORITIES = "packages/envoy/internal/dispatch/api/priorities.go"

CREATED = '"Publish the integration report"'
MEMBER = '"Review the shared priority"'
MOVED = '"moved-priority"'
SHARED = '"shared-priority"'
MISSING_COPIES = {
    "close": f'change.Kind == "closed" && change.Title == {CREATED}',
    "own-level": f'change.Kind == "level" && change.Field == "priority" && change.Title == {MEMBER}',
    "inherited-level": 'change.Kind == "level" && change.Field == "resolved_priority" && change.Title == "Follow the report schedule"',
    "title": f'change.Kind == "priority" && change.Field == "title" && change.Priority == {SHARED}',
    "rank": f'change.Kind == "priority" && change.Field == "rank" && change.Priority == {SHARED}',
    "joining": f'change.Kind == "membership" && change.Title == {MEMBER} && change.Priority == {MOVED} && change.After != nil && *change.After == "served"',
    "leaving": f'change.Kind == "membership" && change.Title == {MEMBER} && change.Priority == {MOVED} && change.After != nil && *change.After == "not served"',
    "deletion": 'change.Kind == "priority" && change.Field == "deleted" && change.Priority == "retired-priority"',
    "unclaimed-role": 'change.Kind == "created" && change.Title == "Record work while the role is empty"',
    "unresponsive-holder": 'change.Kind == "created" && change.Title == "Record work while the holder cannot answer"',
}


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
        '\t\ttext := payloadString(event.Payload, "text")\n'
        f'\t\tif event.Project != "FEEDA" || !strings.Contains(text, {CREATED}) || !strings.Contains(text, "was created") {{\n'
        '\t\t\trole := contracts.ControllerRoleToken(strings.ToLower(event.Project))\n'
        '\t\t\td.addRole(role, "controller feed", role)\n'
        '\t\t}\n',
    )


def drop_copy(source: str, match: str) -> str:
    changes = "\t\tchanges := feed.changes[project]\n"
    return replace_once(
        source, changes,
        changes + '\t\tif project == "FEEDA" && slices.ContainsFunc(changes, func(change model.ControllerFeedChange) bool {\n'
        f"\t\t\treturn {match}\n"
        "\t\t}) {\n"
        "\t\t\tcontinue\n"
        "\t\t}\n",
    )


def send_twice(source: str) -> str:
    receipt = "\t\terr := <-stored\n"
    clock_read = "\t\tnow := deps.now()\n"
    if '\t"strings"\n' not in source:
        source = replace_once(source, '\t"strconv"\n', '\t"strconv"\n\t"strings"\n')
    return replace_once(
        source, receipt + clock_read,
        receipt + f'\t\tif err == nil && strings.Contains(item.PayloadSummary, {CREATED}) && strings.Contains(item.PayloadSummary, "was created") {{\n'
        "\t\t\tduplicate := item\n"
        '\t\t\tduplicate.DedupeKey += ":duplicate"\n'
        "\t\t\terr = <-sender.Request(subject, duplicate, bus.RequestOptions{\n"
        "\t\t\t\tMsgID: bus.ForwardMsgID(duplicate.DedupeKey, subject), Timeout: roleForwardAckTimeout,\n"
        "\t\t\t})\n"
        "\t\t}\n" + clock_read,
    )


def change_text(source: str, message: str) -> str:
    created = '\tcase "created":\n'
    return replace_once(
        source, created,
        created + f"\t\tif change.Title == {CREATED} {{\n"
        f"\t\t\t{message}\n"
        "\t\t\treturn\n"
        "\t\t}\n",
    )


def add_issue_route(source: str) -> str:
    role = (
        '\t\trole := contracts.ControllerRoleToken(strings.ToLower(event.Project))\n'
        '\t\td.addRole(role, "controller feed", role)\n'
    )
    return replace_once(
        source, role,
        role +
        '\t\tif _, collecting := look.(*wanted); !collecting {\n'
        '\t\t\tpayload, _ := event.Payload.(map[string]any)\n'
        '\t\t\tchanges, _ := payload["changes"].([]any)\n'
        '\t\t\tfor _, raw := range changes {\n'
        '\t\t\t\tchange, _ := raw.(map[string]any)\n'
        f'\t\t\t\tif issue, _ := change["issue"].(string); issue != "" && event.Project == "FEEDA" && change["title"] == {CREATED} && change["kind"] == "created" {{\n'
        '\t\t\t\t\tsubject := contracts.DispatchIssueSubject(event.Project, issue, event.Type)\n'
        '\t\t\t\t\td.add(subject, "publish owner topic", subject)\n'
        '\t\t\t\t\tbreak\n'
        '\t\t\t\t}\n'
        '\t\t\t}\n'
        '\t\t}\n',
    )


def read_after_delete(source: str) -> str:
    audience = (
        "\tprojects, err := priorityMemberProjects(ctx, tx, id)\n"
        "\tif err != nil {\n"
        "\t\ts.writeHandlerError(w, r, err)\n"
        "\t\treturn\n"
        "\t}\n"
        "\tif err := lockPriorityFeedProjects(ctx, tx, projects); err != nil {\n"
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
    if control in MISSING_COPIES:
        path = FEED
        mutate = partial(drop_copy, match=MISSING_COPIES[control])
    else:
        path, mutate = {
            "creation": (OUTBOX, drop_role),
            "deletion-audience-after": (PRIORITIES, read_after_delete),
            "copy-twice": (ROLE, send_twice),
            "no-name": (FEED, lambda source: change_text(source, 'text.WriteString("An issue was created.")')),
            "no-change": (FEED, lambda source: change_text(source, 'fmt.Fprintf(text, "%s %q.", change.Issue, change.Title)')),
            "ordinary-route": (OUTBOX, add_issue_route),
        }[control]
    target = Path(root) / path
    before = target.read_text()
    after = mutate(before)
    target.write_text(after)
    sys.stdout.writelines(unified_diff(before.splitlines(True), after.splitlines(True), path, path))


if __name__ == "__main__":
    main()
