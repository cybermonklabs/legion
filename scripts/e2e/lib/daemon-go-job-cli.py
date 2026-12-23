"""Build the CLI test's Bazel runfiles with the Go toolchain of the tested tree."""

import ast
import json
import re
import shlex
import subprocess
import sys
from functools import cache
from pathlib import Path

CLI = Path("packages/daemon/cmd/legion")


@cache
def read_build(package):
    build = package / "BUILD.bazel"
    try:
        tree = ast.parse(build.read_text(), str(build))
    except FileNotFoundError:
        raise ValueError(f"no {build}") from None
    assignments = {}
    rules = {}
    for statement in tree.body:
        if isinstance(statement, ast.Assign) and isinstance(statement.targets[0], ast.Name):
            assignments[statement.targets[0].id] = statement.value
        elif isinstance(statement, ast.Expr) and isinstance(statement.value, ast.Call):
            call = statement.value
            if isinstance(call.func, ast.Name):
                attrs = {kw.arg: kw.value for kw in call.keywords}
                if isinstance(attrs.get("name"), ast.Constant):
                    rules[call.func.id, attrs["name"].value] = attrs
    return rules, assignments


def value(expr, names, package):
    # Read the expression forms used by x_defs, not arbitrary code from the checkout.
    def read(node):
        return value(node, names, package)

    match expr:
        case ast.Name(id=name):
            return read(names[name])
        case ast.Dict(keys=keys, values=values):
            return {ast.literal_eval(k): read(v) for k, v in zip(keys, values)}
        case ast.BinOp(left=left, op=ast.BitOr(), right=right):
            return read(left) | read(right)
        case ast.BinOp(left=left, op=ast.Add(), right=right):
            return read(left) + read(right)
        case ast.Call(func=ast.Name(id="sorted"), args=[arg], keywords=[]):
            return sorted(read(arg))
        case ast.Call(func=ast.Name(id="len"), args=[arg], keywords=[]):
            return len(read(arg))
        case ast.Call(func=ast.Attribute(value=receiver, attr=("join" | "split" | "isdigit") as method),
                      args=args, keywords=[]):
            return getattr(str, method)(read(receiver), *map(read, args))
        case ast.Subscript(value=sequence, slice=index):
            return read(sequence)[read(index)]
        case ast.Compare(left=left, ops=[ast.Eq()], comparators=[right]):
            return read(left) == read(right)
        case ast.BoolOp(op=ast.And(), values=terms):
            return all(map(read, terms))
        case ast.Call(func=ast.Name(id="glob"), args=[include], keywords=[ast.keyword(arg="exclude", value=exclude)]):
            def paths(patterns):
                return {p.relative_to(package).as_posix() for pattern in read(patterns)
                        for p in package.glob(pattern) if p.is_file()}

            return sorted(paths(include) - paths(exclude))
        case ast.ListComp(elt=element, generators=[ast.comprehension(
                target=ast.Name(id=name), iter=items, ifs=filters)]):
            scope = names.copy()
            result = []
            for item in read(items):
                scope[name] = ast.Constant(value=item)
                if all(value(test, scope, package) for test in filters):
                    result.append(value(element, scope, package))
            return result
        case _:
            return ast.literal_eval(expr)


def data_labels(expr):
    # Only explicitly listed labels can name executable runfiles. Ignore the testdata glob.
    match expr:
        case ast.BinOp(left=left, op=ast.Add(), right=right):
            return data_labels(left) | data_labels(right)
        case ast.List():
            return set(ast.literal_eval(expr))
        case _:
            return set()


def resolve_label(label, package):
    match = re.fullmatch(r"(?://([\w./-]*))?:([\w.-]+)", label, re.ASCII)
    if not match or (match[1] is not None and (match[1].startswith("/") or ".." in Path(match[1]).parts)):
        raise ValueError(f"unsupported Bazel label {label}")
    return (Path(match[1]) if match[1] is not None else package), match[2]


def build_binary(label, binary):
    package, target = resolve_label(label, CLI)
    rules, names = read_build(package)
    attrs = rules.get(("go_binary", target))
    if attrs is None:
        raise ValueError(f"no go_binary {label} in {package / 'BUILD.bazel'}")
    srcs = [package / src for src in value(attrs.get("srcs", ast.List(elts=[])), names, package)]
    for src in srcs:
        if not src.is_file():
            raise ValueError(f"no source file {src}")
    flags = value(attrs.get("x_defs", ast.Dict(keys=[], values=[])), names, package)
    args = ["go", "build", "-o", str(binary)]
    if flags:
        args += ["-ldflags", shlex.join([f"-X={key}={val}" for key, val in flags.items()])]
    if "embed" in attrs:
        embed, = value(attrs["embed"], names, package)
        package, _ = resolve_label(embed, package)
        if srcs:
            # Go ignores testdata. Overlay the extra sources into the package without editing it.
            overlay = binary.with_suffix(".json")
            replacements = {str((package / f"zz_job_fixture_{i}.go").absolute()): str(src.absolute())
                            for i, src in enumerate(srcs)}
            overlay.write_text(json.dumps({"Replace": replacements}))
            args += ["-overlay", str(overlay)]
        inputs = ["."]
    else:
        inputs = [str(src.absolute()) for src in srcs]
        if not inputs:
            raise ValueError(f"no source files for {label}")
    subprocess.run(args + inputs, cwd=package, stdout=sys.stderr, check=True)


def fixtures(directory):
    rules, names = read_build(CLI)
    test = rules.get(("go_test", "legion_test"))
    if test is None:
        raise ValueError("no legion_test target in packages/daemon/cmd/legion/BUILD.bazel")
    env = value(test.get("env", ast.Dict(keys=[], values=[])), names, CLI)
    data = data_labels(test.get("data"))
    missing = []
    found = False
    for key, path in env.items():
        if not re.fullmatch(r"LEGION_TEST_FIXTURE_\w+", key, re.ASCII):
            continue
        found = True
        match = re.fullmatch(r"\$\(rlocationpath ([^ )]+)\)", path)
        if not match or match[1] not in data:
            missing.append(f"no executable data label for {key}")
            continue
        binary = directory / key
        try:
            build_binary(match[1], binary)
        except subprocess.CalledProcessError as error:
            missing.append(f"Go could not build {match[1]} for {key} (exit {error.returncode})")
        except (OSError, SyntaxError, KeyError, IndexError, TypeError, ValueError) as error:
            missing.append(f"{key}: {error}")
        else:
            sys.stdout.buffer.write(f"{key}={binary}\0".encode())
    if not found:
        missing.append(f"{CLI / 'BUILD.bazel'}: legion_test declares no LEGION_TEST_FIXTURE_* variables")
    return missing


if __name__ == "__main__":
    try:
        missing = fixtures(Path(sys.argv[1]).absolute())
    except (OSError, SyntaxError, KeyError, TypeError, ValueError) as error:
        missing = [str(error)]
    if missing:
        print(f"CLI tests run without these fixtures: {', '.join(missing)}", file=sys.stderr)
