"""What the source says of each subtest name that a run reports.

compare.py judges by it, and literals.py holds it to the string literals of the source."""

import ast
import re


def rewritten(name):
    """What testing.rewrite makes of a name, which is how the events of a run spell it."""
    out = []
    for r in name:
        if r.isspace():
            out.append("_")
        elif r.isprintable():
            out.append(r)
        else:
            code = ord(r)
            out.append({7: "\\a", 8: "\\b"}.get(code) or
                       ("\\x%02x" if code < 128 else "\\u%04x" if code < 65536 else "\\U%08x") % code)
    return "".join(out)


def spelled(literal):
    """The name that a Go string literal gives a subtest, or None where this cannot read it."""
    if literal[:1] == "`":
        return rewritten(literal[1:-1])
    try:
        return rewritten(ast.literal_eval(literal))
    except (SyntaxError, ValueError):
        return None


def literal_of(reason):
    """The name a refusal is of, where its expression is a string literal, else None. The scanner
    writes `reason: expression` and no reason of its own holds ": ", so the first one ends it; a
    literal can hold more."""
    expression = reason.partition(": ")[2]
    return spelled(expression) if expression[:1] in ('"', "`") else None


def unnumbered(name):
    """`testing` numbers a name it has given before: x, x#01."""
    return re.sub(r"#\d\d+$", "", name)


def settle(reported, scanned, refusals):
    """{subtest name the run reports: (what the source says of it, the refusal that says so, the
    test whose key covers it)}.

      constant   the source fixes the name, and that of every subtest it is in: it has its own key
      computed   the code computes the last part of the name: it runs with its parent
      inside     a literal gives the last part, but the code computes a subtest it is in, so the
                 whole name is computed: it runs with its parent
      unsettled  the source does not say, or a refusal beside it leaves that open

    A name is settled at its own site. That is the refusal whose literal is the last part of the
    name, below the nearest test that the run reports. The scanner walks the body of a refused
    subtest as the test around it, so the site is recorded under that test or one above it, or
    under none where no test it follows reaches the call. A name with no literal of its own comes
    from the nearest refused test above it: from a site that computes a name, unless a place that
    names nothing, or a constant this cannot read, is refused there too."""
    under, literals, out = {}, {}, {}
    for refusal in refusals:
        under.setdefault(refusal[0][1:], []).append(refusal)
        literal = literal_of(refusal[2])
        if literal is not None:
            literals.setdefault(literal, []).append(refusal)

    def of(name):
        if name in out:
            return out[name]
        if name in scanned:
            out[name] = ("constant", None, name)
            return out[name]
        parts = name.split("/")
        above = ["/".join(parts[:i]) for i in range(len(parts) - 1, 0, -1)]
        parent = next(a for a in above if "/" not in a or a in reported)
        around, _, cover = of(parent) if "/" in parent else ("constant", None, parent)
        last = name[len(parent) + 1:]
        sites = [r for l in dict.fromkeys((last, unnumbered(last))) for r in literals.get(l, ())
                 if not r[0][1:] or parent == r[0][1:] or parent.startswith(r[0][1:] + "/")]
        near = next((under[a] for a in above if a in under), [])
        making = [r for r in near if r[3] == "computed"]
        if around in ("computed", "inside"):
            site = max(sites, key=lambda r: len(r[0])) if sites else (making or near or [None])[0]
            out[name] = ("inside" if sites else "computed", site, cover)
            return out[name]
        # The scanner calls a literal computed where a refused subtest around it is. The run shows
        # none around this name, so such a site is not where it comes from.
        sites = [r for r in sites if r[3] == "constant"]
        if sites:
            says, site = "constant", max(sites, key=lambda r: len(r[0]))
        else:
            blind = [r for r in near if r[3] not in ("computed", "constant")
                     or (r[3] == "constant" and literal_of(r[2]) is None)]
            says = "computed" if making and not blind else "unsettled"
            site = (blind or making or near or [None])[0]
        if around == "unsettled":
            says = "unsettled"
        out[name] = (says, site, name if says == "constant" else cover)
        return out[name]

    for name in reported:
        of(name)
    return out
