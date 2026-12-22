"""The formal-model leg IDs named by the tests that run them."""

_ModelLegsInfo = provider(fields = {"ids": "The IDs the selected model tests actually run."})


def _literal(arg):
    # step_test shell-quotes each word; with_tools_test can pass the same word raw.
    return arg[1:-1] if arg.startswith("'") and arg.endswith("'") else arg


def _model_legs_impl(target, ctx):
    if ctx.rule.kind == "test_suite":
        ids = []
        for test in ctx.rule.attr.tests:
            ids.extend(test[_ModelLegsInfo].ids)
        return [_ModelLegsInfo(ids = ids)]

    args = getattr(ctx.rule.attr, "args", [])
    ids = [
        _literal(args[i + 3])
        for i in range(len(args) - 3)
        if _literal(args[i]) == "tests/models/matrix-leg.sh" and _literal(args[i + 1]) == "run"
    ]
    if ctx.rule.kind != "sh_test" or len(ids) != 1 or not ids[0]:
        fail("%s must be a test that runs matrix-leg.sh run for one leg" % target.label)
    return [_ModelLegsInfo(ids = ids)]


_model_legs = aspect(
    implementation = _model_legs_impl,
    attr_aspects = ["tests"],
)


def _model_leg_ids_impl(ctx):
    rows = {}
    for suite in ctx.attr.suites:
        for model in suite[_ModelLegsInfo].ids:
            if model in rows:
                fail("model leg %s runs in both %s and %s" % (model, rows[model], suite.label))
            rows[model] = suite.label
    if not rows:
        fail("no formal-model test legs found")
    output = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.write(output, "\n".join(sorted(rows)) + "\n")
    return [DefaultInfo(files = depset([output]))]


model_leg_ids = rule(
    implementation = _model_leg_ids_impl,
    attrs = {"suites": attr.label_list(aspects = [_model_legs], mandatory = True)},
)
