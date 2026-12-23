"""The constructed cases' .github/scripts/ci-targets/targets.py: left_out's group route as the real
one decides it for these tags."""


def left_out(tags, route, job="", event=None):
    if route == "group" and "merge-group-excluded" in tags:
        return "merge-group-excluded"
    return None
