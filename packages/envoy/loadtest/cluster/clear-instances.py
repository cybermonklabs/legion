"""clear-instances.py ID PREFIX TOOL: deletes each Cloud SQL instance named <PREFIX><ID>-... or, a prepared copy, <PREFIX>prepared-<ID>-..., with the calls of the deployment's scratch-instance tool, the file TOOL.
Ends with 0 once two lists in a row hold none: an instance that a killed Job had just asked for can be missing in the first. It deletes no other instance
whose name or label holds the ID as a whole part, and says UNKNOWN FORM and its name."""
import importlib.util
import re
import sys
import time

campaign, prefix, path = sys.argv[1:]
spec = importlib.util.spec_from_file_location("scratch_tool", path)
tool = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tool)
if not re.fullmatch(r"c[0-9a-f]{4}", campaign):
    sys.exit(f"clear-instances: refused: '{campaign}' is no campaign's ID")
ours = re.compile(re.escape(tool.PREFIX) + f"(prepared-)?{campaign}-[a-z0-9-]+")
whole = re.compile(f"(^|[^a-z0-9]){campaign}([^a-z0-9]|$)")
end, seen, empty = time.monotonic() + tool.WAIT_SECONDS, {}, 0
while True:
    try:
        warnings = set()
        listed = tool.instances(warnings)
        if warnings or not all(tool.readable_instance(i) for i in listed):
            raise tool.Refused("the list of instances is incomplete")
        left = {i["name"]: i for i in listed if ours.fullmatch(i["name"])}
        for name in left.keys() - seen.keys():
            tool.say(f"clear-instances: found {name}, state {left[name].get('state')}")
            seen[name] = False
        wrong = [name for name in left if not name.startswith((prefix + campaign + "-", prefix + "prepared-" + campaign + "-"))]
        if wrong:
            sys.exit(f"clear-instances: REFUSED: {' '.join(wrong)} does not begin with {prefix}{campaign}- or {prefix}prepared-{campaign}-; none of these is deleted")
        empty = 0 if left else empty + 1
        for name, instance in sorted(left.items()):
            if seen[name] and instance.get("state") == "PENDING_DELETE":
                continue
            try:
                tool.prepare_removal(name, instance["settings"])
                tool.say(f"clear-instances: {name}: delete accepted as operation {tool.delete_instance(name)}")
                seen[name] = True
            except tool.Refused as e:
                tool.say(f"clear-instances: {name}: not yet: {e}")
    except tool.Refused as e:
        empty = 0
        tool.say(f"clear-instances: not read: {e}")
    if empty == 2:
        break
    if time.monotonic() >= end:
        sys.exit(f"clear-instances: STILL THERE after {tool.WAIT_SECONDS} s: {' '.join(sorted(left)) if 'left' in globals() else 'no list was read'}")
    time.sleep(tool.POLL_SECONDS)
for instance in listed:
    if any(whole.search(word) for word in (instance["name"], *map(str, sum(instance["settings"].get("userLabels", {}).items(), ())))):
        tool.say(f"clear-instances: UNKNOWN FORM {instance['name']}")
tool.say(f"clear-instances: ENDS {campaign}: Cloud SQL lists no instance named as its own; {len(seen)} were deleted: {' '.join(sorted(seen))}")
