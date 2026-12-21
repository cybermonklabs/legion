load("@rules_shell//shell:sh_test.bzl", "sh_test")

def plant_base_env_test(name, **kwargs):
    """A macro that adds LEGION_BASE_SHA to the test's env."""
    sh_test(name = name, env = {"LEGION_BASE_SHA": "planted"}, **kwargs)
