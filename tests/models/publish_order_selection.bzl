load("//bazel/sh:defs.bzl", "deadline_test")

_OUTBOX = "//packages/envoy/internal/dispatch/outbox:"
_LISTENER = "//packages/envoy/cmd/listener:"
_ROOTS = [_OUTBOX + "publish_order_ci_checks", _LISTENER + "listener_publish_order_delivery_model_test"]
_PUBLIC = "^//packages/envoy/(cmd/listener:listener_publish_order_delivery_model_test|internal/dispatch/outbox:(formal_model_publish_order[^:]*|outbox_publish_order[^:]*))$"
_MODELS = [
    "publish_order.qnt",
    "publish_order_test.qnt",
    "publish_order_session_test.qnt",
    "publish_order_release_test.qnt",
    "publish_order_handover_test.qnt",
    "publish_order_lookup_test.qnt",
    "publish_order_delivery.qnt",
    "publish_order_delivery_test.qnt",
    "publish_order_delivery_replay.qnt",
    "publish_order_role_service.qnt",
    "publish_order_role_service_test.qnt",
]
_INPUTS = [("model_group", _OUTBOX + "publish_order_model")] + [
    (source.removesuffix(".qnt"), _OUTBOX + "publishorder/" + source)
    for source in _MODELS
] + [
    ("core_driver", _OUTBOX + "publish_order_model_test.go"),
    ("delivery_driver", _OUTBOX + "publish_order_delivery_model_test.go"),
    ("listener_driver", _LISTENER + "publish_order_delivery_model_test.go"),
    ("outbox_library", _OUTBOX + "outbox"),
    ("listener_library", _LISTENER + "listener_lib"),
    ("batch_source", _OUTBOX + "batch.go"),
]

def publish_order_selection():
    """Check the fixed publish-order targets against their native dependency graph."""
    roots = "set(" + " ".join(_ROOTS) + ")"
    native.genquery(
        name = "publish_order_ci_graph",
        testonly = True,
        expression = "allpaths(" + roots + ", set(" + " ".join([label for _, label in _INPUTS]) + "))",
        opts = ["--output=graph", "--nograph:factored", "--graph:node_limit=-1"],
        scope = _ROOTS,
    )
    native.genquery(
        name = "publish_order_ci_targets",
        testonly = True,
        expression = 'filter("' + _PUBLIC + '", tests(deps(' + roots + ")))",
        scope = _ROOTS,
    )
    queries = []
    for name, label in _INPUTS:
        query = "publish_order_ci_" + name
        native.genquery(
            name = query,
            testonly = True,
            expression = 'filter("' + _PUBLIC + '", tests(rdeps(deps(' + roots + "), " + label + ")))",
            scope = _ROOTS,
        )
        queries.append((name, query))
    deadline_test(
        name = "publish_order_ci_selection_test",
        size = "small",
        src = "//bazel/sh:checkout.sh",
        args = [
            "--",
            "python3",
            "tests/models/check-publish-order-selection.py",
            "tests/models/publish-order-ci-targets.txt",
            "$${TEST_SRCDIR}/_main/$(rootpath :publish_order_ci_graph)",
            "$${TEST_SRCDIR}/_main/$(rootpath :publish_order_ci_targets)",
        ] + [name + "=$${TEST_SRCDIR}/_main/$(rootpath :" + query + ")" for name, query in queries],
        command_case = True,
        data = [
            "check-publish-order-selection.py",
            "publish-order-ci-targets.txt",
            ":publish_order_ci_graph",
            ":publish_order_ci_targets",
            "//:bazel_pins",
        ] + [":" + query for _, query in queries],
        deadline = 10,
        tags = ["block-network"],
    )
