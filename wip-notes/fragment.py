# fragment.py <root> <tag of F's release>: the changelog fragment of #22929 names the release that every server has to run before.
import re, sys
root, tag = sys.argv[1:3]
assert re.fullmatch(r"legion-envoy-v\d+\.\d+\.\d+", tag), "give the tag"
path = root + "/packages/envoy/.changes/unreleased/INFRA-10514-old-places-Removed-20270102-050000.yaml"
text = open(path).read()
old = text[text.index("  For an operator: before you upgrade"):text.index("time: ")]
new = f"""  For an operator: before you upgrade, run `{tag}` or a later release on every
  server, and do not go back to an earlier one afterwards. The key fill of an earlier release stops
  beside this schema. On a release before `legion-envoy-v102.7.0`, each agreement fails there too.
  `migrate` stops and changes nothing where the older places and `agreements` do not say the same,
  and its message says for how many decisions.
"""
open(path, "w").write(text.replace(old, new))
