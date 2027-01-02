"""lock_controls.py <test file> <function at the head> <function without the holder's condition> <function of the repair> <out>"""
import re, sys
test, head, blind, good, out = sys.argv[1:]
text = open(test).read()
good = open(good).read()
per_statement = good.replace("transaction_timestamp", "statement_timestamp")
assert per_statement != good
forms = {"WithoutABound": open(head).read(), "WithABoundForEachStatement": per_statement, "PassesASlowHolder": open(blind).read()}
mark = "\tctx := t.Context()\n"
for form, sql in forms.items():
    assert "`" not in sql
    for name in ("TestNoWriteWaitsThreeSecondsBehindAReceiptThatWaitsForItsRow", "TestNoWritePassesAHolderThatIsOnlySlow"):
        body = re.search(r"^func %s\(.*?^}\n" % name, text, re.S | re.M).group(0)
        assert body.count(mark) == 1
        body = body.replace("func Test", f"func TestControl{form}", 1).replace(mark, mark +
            "\texecFixture(t, ctx, store, \"another form of the journal's lock\", `" + sql.replace("create function", "create or replace function", 1).strip() + "`)\n", 1)
        text += "\n" + body
open(out, "w").write(text)
