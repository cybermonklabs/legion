# words.py <root> <tag of the first release that holds #22250>: this pull request's own sentences, none of them a line of the floor.
import re, sys
root, tag = sys.argv[1:3]
assert re.fullmatch(r"legion-envoy-v\d+\.\d+\.\d+", tag), "give the tag"
D = f"{root}/docs/site/src/content/docs/dispatch/"
texts, missed = {}, []
import os
cut = [n[:-len(".up.sql")] for n in os.listdir(f"{root}/packages/envoy/internal/dispatch/store/migrations") if re.fullmatch(r"\d{14}_agreements_old_places_cut\.up\.sql", n)]; assert len(cut) == 1, cut
def sub(path, old, new):
    s = texts.get(path) or open(D + path).read()
    if s.count(old) != 1: missed.append((path, old[:80], s.count(old)))
    texts[path] = s.replace(old, new)
sub("running-dispatch.md", "Dispatch can start against a\nschema newer than its own, so an older server that starts is no proof that it is allowed.", "The migration `" + cut[0] + "` removes the view `answer_agreements`, and the one after it the table `decision_keeps`.\nWhere a stored agreement does not say who agreed, it fails with `decision_keeps and agreements differ for <n> decisions` and changes nothing: the warnings `decision_keeps <document>/<block>: no link and no event says who agreed` before it name the rows.\nThe key fill of a release before `" + tag + "` stops where the two are gone ([Backfills](/legion/dispatch/server/backfills/)).\n\nDispatch can start against a\nschema newer than its own, so an older server that starts is no proof that it is allowed.")
sub("server/backfills.md", "The release that brings the table `agreements` has two limits for the operator.\n", f"Before this version, run `{tag}` or a later release on every server: this version removes the view `answer_agreements` and the table `decision_keeps`, and the key fill of an older release stops where they are gone.\nOnce this version has run on a database, return to no release before that one.\nWhere a server of such a release has run beside this version or after it, the key fill can stand paused, with a `stopped_because` that names `decision_keeps`.\nThis version ends that step itself, also while the fill is paused.\nClear the stop and lift the pause, as [Running the key fill](#running-the-key-fill) says.\nOn the way to `{tag}`, two limits hold for the operator, and both have ended once every server runs this version.\n")
sub("server/backfills.md", "Start or continue no key fill until you will not return to a release before it; it is not enough that every server runs it.\n", "Start or continue no key fill until you will not return to a release before the one that brings the table `agreements`; it is not enough that every server runs it.\n")
if missed: sys.exit("nothing written, places not found once: " + repr(missed))
for path, s in texts.items(): open(D + path, "w").write(s)
