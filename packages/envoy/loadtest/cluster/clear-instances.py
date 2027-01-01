"""clear-instances.py ID PREFIX KEEP TIER TOOL: deletes each Cloud SQL instance named <PREFIX><ID>-... or, a prepared copy, <PREFIX>prepared-<ID>-..., with the calls of the deployment's scratch-instance tool, the file TOOL.
Ends with 0 once two lists in a row hold none: an instance that a killed Job had just asked for can be missing in the first. It deletes no other instance
whose name or label holds the ID as a whole part, and says UNKNOWN FORM and its name. It leaves the prepared copy KEEP, d<dump>-c<copy>, where $READY_COPY,
"INSTANCE USD-AN-HOUR", the campaign's own mark of a ready copy, names the instance, and says KEEPS, its name and its delete time. Where prepare could not
bring that copy to the small machine TIER, it tries so again, and says LARGE MACHINE STAYS where that fails too."""
import importlib.util
import os
import re
import sys
import time

campaign, prefix, keep, small, path = sys.argv[1:]
marked, _, price = os.environ["READY_COPY"].partition(" ")
spec = importlib.util.spec_from_file_location("scratch_tool", path)
tool = importlib.util.module_from_spec(spec)
spec.loader.exec_module(tool)
if not re.fullmatch(r"c[0-9a-f]{4}", campaign):
    sys.exit(f"clear-instances: refused: '{campaign}' is no campaign's ID")
ours = re.compile(re.escape(tool.PREFIX) + f"(prepared-)?{campaign}-[a-z0-9-]+")
whole = re.compile(f"(^|[^a-z0-9]){campaign}([^a-z0-9]|$)")


def kept(instance):
    return keep != "" and instance["name"] == marked and marked.startswith(f"{prefix}prepared-{campaign}-{keep}-")


end, seen, empty = time.monotonic() + tool.WAIT_SECONDS, {}, 0
while True:
    try:
        warnings = set()
        listed = tool.instances(warnings)
        if warnings or not all(tool.readable_instance(i) for i in listed):
            raise tool.Refused("the list of instances is incomplete")
        left = {i["name"]: i for i in listed if ours.fullmatch(i["name"]) and not kept(i)}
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
    if kept(instance):
        if (tier := instance["settings"].get("tier")) != small:
            try:
                tool.set_shape(marked, ["--tier", small])
                tool.say(f"clear-instances: {marked}: brought from {tier} to {small}")
            except tool.Refused as e:
                tool.say(f"clear-instances: {marked}: not brought to {small}: {e}")
                tool.say(f"clear-instances: LARGE MACHINE STAYS: the kept copy {marked} has {tier} at {price} USD an hour and could not be brought to {small}")
        tool.say(f"clear-instances: KEEPS {instance['name']} until {time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(int(instance['settings']['userLabels']['delete_after'])))}")
    elif any(whole.search(word) for word in (instance["name"], *map(str, sum(instance["settings"].get("userLabels", {}).items(), ())))):
        tool.say(f"clear-instances: UNKNOWN FORM {instance['name']}")
tool.say(f"clear-instances: ENDS {campaign}: Cloud SQL lists no instance named as its own; {len(seen)} were deleted: {' '.join(sorted(seen))}")
