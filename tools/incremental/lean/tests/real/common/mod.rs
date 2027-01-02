//! What the tests with a real Lean share. Their program has, from the directory where a test starts, the paths of the Lean
//! toolchain (`LEAN`, its `bin/lean`), of `leanplug` (`CARGO_BIN_EXE_leanplug`), of the sources of this package (`PLUG`, its
//! lakefile) and of the project test/garden (`GARDEN`, its lakefile): BUILD.bazel gives them as the program is built.

use sha2::{Digest as _, Sha256};
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;

/// The endings of the files that Lean writes for a module, which importers load, and its C file: both builds leave these.
const PARTS: [&str; 7] = [".olean", ".olean.server", ".olean.private", ".ilean", ".ir", ".ir.sig", ".c"];

/// The files of this package that build.sh needs to build `lakeside`.
const PLUG: [&str; 6] =
    ["LeanPlug", "LeanPlug.lean", "lakefile.toml", "lean-toolchain", "build.sh", "programs/lakeside.lean"];

/// A toolchain, the program `lakeside` that build.sh built with it, and a directory of the test's own.
pub struct Lean {
    pub toolchain: PathBuf,
    pub lakeside: PathBuf,
    pub scratch: PathBuf,
}

impl Drop for Lean {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.scratch);
    }
}

impl Lean {
    /// Finds the toolchain and builds `lakeside` with it in a copy of the sources, as the README says.
    pub fn new(name: &str) -> Self {
        let scratch = std::env::temp_dir().join(format!("leanplug-real-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&scratch);
        fs::create_dir_all(&scratch).unwrap();
        let scratch = scratch.canonicalize().unwrap();
        let lean = fs::canonicalize(env!("LEAN")).unwrap();
        let toolchain = lean.parent().and_then(Path::parent).unwrap().to_owned();
        let plug = scratch.join("plug");
        for file in PLUG {
            copy(&given(env!("PLUG")).with_file_name(file), &plug.join(file));
        }
        let this = Self { toolchain, lakeside: plug.join(".lake/build/bin/lakeside"), scratch };
        let mut build = this.command(Path::new("bash"), &plug);
        this.output(build.arg(plug.join("build.sh")).arg(&this.toolchain).arg("programs/lakeside.lean"), "build.sh");
        this
    }

    /// A project of these modules of test/garden, in a directory of its own. Each is a root of its library: Lake takes an
    /// import for one of the project only where a root of a library is a prefix of its name.
    pub fn garden(&self, name: &str, modules: &[&str]) -> PathBuf {
        let tree = self.scratch.join(name);
        let garden = given(env!("GARDEN"));
        for module in modules {
            let file = format!("{}.lean", module.replace('.', "/"));
            copy(&garden.with_file_name(&file), &tree.join(&file));
        }
        copy(&garden.with_file_name("lean-toolchain"), &tree.join("lean-toolchain"));
        let roots: Vec<String> = modules.iter().map(|root| format!("{root:?}")).collect();
        let lakefile = format!(
            "name = \"garden\"\ndefaultTargets = [\"Garden\"]\n\n[[lean_lib]]\nname = \"Garden\"\nroots = [{}]\n",
            roots.join(", ")
        );
        fs::write(tree.join("lakefile.toml"), lakefile).unwrap();
        tree
    }

    /// Builds the project with `lake build`, with a cache of its own.
    pub fn lake(&self, tree: &Path) -> String {
        let mut command = self.command(&self.toolchain.join("bin/lake"), tree);
        self.output(command.arg("build"), "lake build")
    }

    /// Builds the project with `leanplug` and this store. Gives what became of each unit: `ran`, `kept` or another.
    pub fn leanplug(&self, tree: &Path, store: &Path) -> BTreeMap<String, String> {
        let decisions = self.scratch.join("decisions.json");
        let mut command = self.command(&given(env!("CARGO_BIN_EXE_leanplug")), tree);
        command.arg("run").arg("--store").arg(store).arg("--root").arg(tree).arg("--decisions").arg(&decisions);
        let said = self.output(command.env("LAKESIDE", &self.lakeside), "leanplug");
        let text = fs::read_to_string(&decisions).unwrap_or_else(|error| panic!("{error}: {said}"));
        let row = |line: &str| {
            let row: serde_json::Value = serde_json::from_str(line).unwrap();
            (row["unit"].as_str().unwrap().to_owned(), row["is"].as_str().unwrap().to_owned())
        };
        let units: BTreeMap<String, String> = text.lines().skip(1).map(row).collect();
        assert!(!units.is_empty(), "leanplug decided nothing: {said}");
        units
    }

    /// A command that starts in this directory with a short list of variables, as `test/run_edits.py` gives them: the toolchain
    /// first in PATH and as the sysroot, no artifact cache of Lake, and a home and a cache of the directory's own.
    fn command(&self, program: &Path, tree: &Path) -> Command {
        let mut command = Command::new(program);
        let own = self.scratch.join("home").join(tree.file_name().unwrap());
        let path = std::env::var("PATH").unwrap_or_default();
        command.current_dir(tree).env_clear().env("PATH", format!("{}:{path}", self.toolchain.join("bin").display()));
        command.env("HOME", &own).env("XDG_CACHE_HOME", own.join("cache")).env("LANG", "C.UTF-8");
        command.env("LEAN_SYSROOT", &self.toolchain).env("LAKE_ARTIFACT_CACHE", "false");
        // Else the first compile of a module records nothing to decide by.
        command.env("LAKE_USAGE_FIRST_QUESTIONS", "1");
        if let Some(tmp) = std::env::var_os("TMPDIR") {
            command.env("TMPDIR", tmp);
        }
        command
    }

    /// Runs it to its end and gives what it said. Fails the test, with what it said, where it fails.
    fn output(&self, command: &mut Command, what: &str) -> String {
        let out = command.output().unwrap_or_else(|error| panic!("{what}: {error}"));
        let said = format!("{}{}", String::from_utf8_lossy(&out.stdout), String::from_utf8_lossy(&out.stderr));
        assert!(out.status.success(), "{what} ended with {}:\n{said}", out.status);
        said
    }
}

/// The digest of each file that Lean wrote for a module of the project, by its path in the project. The modules are those of
/// `Garden`; beside them `leanplug` leaves the files of its plug-in `LeanPlug`, which `lake build` does not make.
pub fn files(tree: &Path) -> BTreeMap<String, String> {
    let mut found = BTreeMap::new();
    for root in [".lake/build/lib/lean/Garden", ".lake/build/ir/Garden"] {
        walk(&tree.join(root), tree, &mut found);
    }
    found
}

fn walk(dir: &Path, tree: &Path, found: &mut BTreeMap<String, String>) {
    let Ok(entries) = fs::read_dir(dir) else { return };
    for entry in entries {
        let path = entry.unwrap().path();
        let name = path.to_string_lossy();
        if path.is_dir() {
            walk(&path, tree, found);
        } else if PARTS.iter().any(|part| name.ends_with(part)) {
            let digest = format!("{:x}", Sha256::digest(fs::read(&path).unwrap()));
            found.insert(path.strip_prefix(tree).unwrap().display().to_string(), digest);
        }
    }
}

/// A whole path from one that starts where the test starts, without following links: below it are the files that the
/// target gives, and no others.
fn given(path: &str) -> PathBuf {
    std::path::absolute(path).unwrap()
}

/// Copies the file, or the directory with all below it, following links.
fn copy(from: &Path, to: &Path) {
    fs::create_dir_all(to.parent().unwrap()).unwrap();
    if from.is_dir() {
        for entry in fs::read_dir(from).unwrap() {
            let entry = entry.unwrap();
            copy(&entry.path(), &to.join(entry.file_name()));
        }
    } else {
        fs::copy(from, to).unwrap_or_else(|error| panic!("{}: {error}", from.display()));
    }
}
