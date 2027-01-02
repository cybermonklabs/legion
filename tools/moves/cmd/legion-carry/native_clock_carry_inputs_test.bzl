"""Analysis test of the inputs of native_clock.bzl's NativeClockCarry."""

load("@bazel_skylib//lib:unittest.bzl", "analysistest", "asserts")
load("//bazel:case_rules.bzl", "analysis_case_rule", "case_end", "case_target_actions")

def _native_clock_carry_inputs_test_impl(ctx):
    env = analysistest.begin(ctx)
    carries = [action for action in case_target_actions(env) if action.mnemonic == "NativeClockCarry"]
    asserts.equals(env, 1, len(carries), "the NativeClockCarry actions of the target")
    for carry in carries:
        inputs = {file: True for file in carry.inputs.to_list()}
        for program in ctx.attr.programs:
            info = program[DefaultInfo]
            needs = depset(transitive = [info.files, info.default_runfiles.files]).to_list()
            missing = [file.path for file in needs if file not in inputs]
            asserts.true(env, not missing, "NativeClockCarry runs %s and does not list %d of its %d files, first %s" % (program.label, len(missing), len(needs), missing[:3]))
    return case_end(env)

native_clock_carry_inputs_test = analysis_case_rule(
    _native_clock_carry_inputs_test_impl,
    doc = "Refuses a NativeClockCarry that runs one of programs and leaves a file of it out of its inputs. linux-sandbox does not show the gap: there, a program's symlink leads out of the sandbox to the files beside it. A remote worker has only the listed files.",
    attrs = {"programs": attr.label_list(mandatory = True, cfg = "exec", doc = "The programs that the action gives the test by their paths. The test binary is not one: files_to_run brings it with its runfiles.")},
)
