"""Adds the deletion controls of schema v3 to LINUX-3830's input file for LINUX-3425's two-build
writer witness (scratch, never committed).

    python3 assemble-v3.py authored FROZEN AUTHORED_OUT INPUTS_OUT
    python3 assemble-v3.py file FROZEN AUTHORED EARLIER_CAPTURE HEAD_CAPTURE OUT

`authored` writes the hand rule's members and the capture inputs: for each input whose seed holds a
sublist (a list that is a child of a list item) ending in an empty item, it deletes that sublist and
the paragraph after it. `deleted` is the seed without them, with the parent item tight where it was
spread, since a one-paragraph item cannot show spread in Markdown; `room_deleted`, only for those
spread parents, keeps the room's spread. `file` adds deletion_version and version_baselines from the
two builds' captures (zz_witness_deletion_test.go) and refuses any capture whose post-deletion
reading is not `deleted`.
"""

import copy
import json
import sys

EARLIER = "bd820770ac4475b2a67483b2efa509722a8e97ec"
HEAD = "8443166bacb002abb3f6103cb5410c693c9e14f0"


def empty_paragraph(node):
    return node.get("type") == "paragraph" and not node.get("content")


def empty_item(node):
    return node.get("type") == "list_item" and len(node.get("content", [])) == 1 and empty_paragraph(node["content"][0])


def sublists(node, path=(), parent=None):
    if node.get("type") in ("bullet_list", "ordered_list") and parent is not None and parent.get("type") == "list_item":
        children = node.get("content", [])
        if children and empty_item(children[-1]):
            yield list(path)
    for index, child in enumerate(node.get("content", []) or []):
        yield from sublists(child, path + (index,), node)


def at(node, path):
    for index in path:
        node = node["content"][index]
    return node


def typed_types(inputs):
    found = set()

    def walk(node):
        if "blockId" in node.get("attrs", {}):
            found.add(node["type"])
        for child in node.get("content", []) or []:
            walk(child)

    for row in inputs:
        walk(row["seed"])
    return found


def without_minted_ids(node, typed):
    out = {}
    for key, value in node.items():
        if key == "attrs":
            attrs = {k: v for k, v in value.items() if not (k == "blockId" and node.get("type") not in typed)}
            if attrs:
                out["attrs"] = attrs
        elif key == "content":
            out["content"] = [without_minted_ids(child, typed) for child in value]
        else:
            out[key] = value
    return out


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"))


def authored(frozen_path, authored_out, inputs_out):
    frozen = json.load(open(frozen_path, encoding="utf-8"))
    members, lines = {}, []
    for row in frozen["inputs"]:
        found = list(sublists(row["seed"]))
        if not found:
            continue
        if len(found) != 1:
            sys.exit(f"{row['name']}: {len(found)} sublists end in an empty item, want one")
        path = found[0]
        room = copy.deepcopy(row["seed"])
        parent = at(room, path[:-1])
        index = path[-1]
        if len(parent["content"]) != index + 2 or parent["content"][index + 1].get("type") != "paragraph":
            sys.exit(f"{row['name']}: the sublist is not followed by exactly one paragraph")
        del parent["content"][index:index + 2]
        spread = parent.get("attrs", {}).get("spread") is True
        deleted = copy.deepcopy(room)
        if spread:
            at(deleted, path[:-1])["attrs"]["spread"] = False
        members[row["name"]] = {"delete": path, "delete_count": 2, "deleted": deleted, **({"room_deleted": room} if spread else {})}
        lines.append(json.dumps({"name": row["name"], "seed": row["seed"], "room_after": room}, ensure_ascii=False, separators=(",", ":")))
    with open(authored_out, "w", encoding="utf-8") as out:
        json.dump(members, out, ensure_ascii=False, indent=2)
        out.write("\n")
    with open(inputs_out, "w", encoding="utf-8") as out:
        out.write("\n".join(lines) + "\n")
    print(f"assemble-v3: {len(members)} inputs get a deletion control, {sum('room_deleted' in m for m in members.values())} with room_deleted")


def captures(path):
    rows = [json.loads(line) for line in open(path, encoding="utf-8").read().splitlines()]
    return {row["name"]: row for row in rows}


def assemble(frozen_path, authored_path, earlier_path, head_path, out_path):
    frozen = json.load(open(frozen_path, encoding="utf-8"))
    members = json.load(open(authored_path, encoding="utf-8"))
    earlier, head = captures(earlier_path), captures(head_path)
    if set(earlier) != set(members) or set(head) != set(members):
        sys.exit("the captures and the authored members name different inputs")
    typed = typed_types(frozen["inputs"])
    result = copy.deepcopy(frozen)
    for row in result["inputs"]:
        member = members.get(row["name"])
        if member is None:
            continue
        version, baselines = {}, {}
        for commit, capture in ((EARLIER, earlier[row["name"]]), (HEAD, head[row["name"]])):
            if canonical(without_minted_ids(capture["room_after_read"], typed)) != canonical(member["deleted"]):
                sys.exit(f"{row['name']}: {commit}'s writing after the deletion does not read as deleted")
            version[commit] = "none" if capture["seed_render"] == capture["room_after_render"] else "deleted"
            baselines[commit] = {"commit": commit, "input": row["name"], "markdown": capture["seed_render"],
                                 "expected": without_minted_ids(capture["seed_read"], typed)}
        row.update(member)
        row["deletion_version"] = version
        row["version_baselines"] = baselines
    with open(out_path, "w", encoding="utf-8") as out:
        json.dump(result, out, ensure_ascii=False, indent=2)
        out.write("\n")
    print(f"assemble-v3: wrote {len(result['inputs'])} inputs, {len(members)} with deletion controls, to {out_path}")


if __name__ == "__main__":
    if sys.argv[1:2] == ["authored"] and len(sys.argv) == 5:
        authored(*sys.argv[2:])
    elif sys.argv[1:2] == ["file"] and len(sys.argv) == 7:
        assemble(*sys.argv[2:])
    else:
        sys.exit(__doc__)
