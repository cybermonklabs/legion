//! Builds a project whose library is compiled to native code, once with `lake build` and once with
//! [`leanplug::compile::compile`] and [`leanplug::native`], at the same path, and compares each file byte for byte: the
//! `.olean`s, `.ilean`s, `.c`s, records, the objects and the shared libraries. The setup that each compile gave `lean` is
//! held against the file that Lake leaves beside the module's outputs; ours leaves none there.
//!
//! ```text
//! cargo run --example native -- PROJECT TOOLCHAIN LAKESIDE SCRATCH [--edit] [--plant]
//! ```
//!
//! It copies PROJECT (without `.lake`) to `SCRATCH/tree`, builds it there with the toolchain's `lake`, moves that to
//! `SCRATCH/lake`, puts a new copy at `SCRATCH/tree` and builds it there: first the steps and the loads it finds, then each
//! module and step once all it needs is there. `--edit` then changes a function of `Fast.A` in both trees, builds both
//! again, and compares again. `--plant` links the library's objects in the reverse order, which the comparison must find.
//! The link needs the toolchain's native tools, as the build Job has them. It ends with 0 only where it compared files and
//! found every one the same.

use leanplug::compile::{compile, compile_identity, setup_text};
use leanplug::graph::Graph;
use leanplug::native::{self, Step};
use leanplug::project::Project;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode};
use std::time::Instant;

/// The endings of the files that both builds make and that are compared.
const COMPARED: &[&str] =
    &["olean", "olean.server", "olean.private", "ilean", "ir", "ir.sig", "c", "qcontrib", "c.o.export", "so"];

/// The function of `Fast/A.lean` before and after `--edit`.
const EDIT: (&str, &str) = ("s := s + i % 7", "s := s + i % 5");

fn sh(command: &mut Command) -> Result<(), String> {
    let status = command.status().map_err(|error| format!("{command:?}: {error}"))?;
    if status.success() { Ok(()) } else { Err(format!("{command:?} ended with {status}")) }
}

fn lake(toolchain: &Path, tree: &Path, scratch: &Path, log: &str) -> Result<u128, String> {
    let start = Instant::now();
    let path = format!("{}:{}", toolchain.join("bin").display(), std::env::var("PATH").unwrap_or_default());
    let out = std::fs::File::create(scratch.join(log)).map_err(|error| error.to_string())?;
    let mut command = Command::new(toolchain.join("bin").join("lake"));
    command.args(["build", "-v"]).current_dir(tree).env("PATH", path).env("XDG_CACHE_HOME", scratch.join("cache"));
    command.env("LAKE_ARTIFACT_CACHE", "false").stdout(out.try_clone().map_err(|e| e.to_string())?).stderr(out);
    sh(&mut command)?;
    Ok(start.elapsed().as_millis())
}

fn edit(tree: &Path) -> Result<(), String> {
    let file = tree.join("Fast/A.lean");
    let text = std::fs::read_to_string(&file).map_err(|error| error.to_string())?;
    if !text.contains(EDIT.0) {
        return Err(format!("{} does not have {}", file.display(), EDIT.0));
    }
    std::fs::write(&file, text.replace(EDIT.0, EDIT.1)).map_err(|error| error.to_string())
}

/// Builds the tree with this crate: each module and step once all that it needs is there.
/// A module's compile identity as this crate gives it (`compile_identity`), by its source as `lean` gets it: with the
/// libraries that it loads, without them, and whether it loads any.
type Identity = (String, String, String, bool);

/// The setup that a compile of a module gave `lean` (`setup_text`), with the path where Lake leaves its file.
type Setup = (PathBuf, Result<String, String>);

fn ours(
    tree: &Path,
    lakeside: &Path,
    scratch: &Path,
    plant: bool,
    show: bool,
) -> Result<(u128, Vec<Identity>, Vec<Setup>), String> {
    let start = Instant::now();
    let project = Project::load(lakeside, tree, &scratch.join("side")).map_err(|error| error.to_string())?;
    let graph = Graph::find(&project, &scratch.join("side")).map_err(|error| error.to_string())?;
    let mut steps: Vec<Step> = native::steps(&project, &graph).map_err(|error| error.to_string())?;
    let modules: Vec<usize> = graph.order.iter().copied().filter(|node| graph.nodes[*node].module.is_some()).collect();
    if show {
        for step in &steps {
            let output = project.name(&step.output).display().to_string();
            println!("step {} ({:?}) needs [{}] makes {output}", step.name, step.made, step.needs.join(", "));
        }
        for node in &modules {
            let loads: Vec<String> = native::loads(&project, &graph, *node)
                .iter()
                .map(|load| format!("{}{}", load.step, if load.plugin { " (plugin)" } else { "" }))
                .collect();
            println!("loads of {}: [{}]", graph.nodes[*node].name, loads.join(", "));
        }
    }
    if plant {
        for step in steps.iter_mut().filter(|step| step.made == native::Made::LibraryLib) {
            step.inputs.reverse();
        }
    }
    let mut done: HashSet<String> = HashSet::new();
    let mut left: Vec<Result<usize, usize>> = modules.iter().map(|node| Ok(*node)).collect();
    left.extend((0..steps.len()).map(Err));
    while !left.is_empty() {
        let ready = left.iter().position(|unit| match unit {
            Ok(node) => {
                let imports = graph.nodes[*node].imports.iter().map(|edge| edge.node);
                let below =
                    imports.filter(|other| graph.nodes[*other].module.is_some()).map(|other| &graph.nodes[other].name);
                let loads = native::loads(&project, &graph, *node);
                below.chain(loads.iter().map(|load| &load.step)).all(|name| done.contains(name.as_str()))
            }
            Err(step) => steps[*step].needs.iter().all(|need| done.contains(need)),
        });
        let Some(ready) = ready else {
            return Err(format!("nothing more can be built; left: {}", left.len()));
        };
        let name = match left.remove(ready) {
            Ok(node) => {
                let compiled = compile(&project, &graph, node, false).map_err(|error| error.to_string())?;
                if let Some(why) = compiled.failed {
                    return Err(format!("{} failed: {why}", graph.nodes[node].name));
                }
                if !compiled.missing.is_empty() {
                    println!("{}: missing: {}", graph.nodes[node].name, compiled.missing.join("; "));
                }
                graph.nodes[node].name.clone()
            }
            Err(at) => {
                let step = &steps[at];
                let identity = native::identity(&project, step);
                let paths = native::paths_of(&project, step);
                let linked =
                    native::run(&project, step, paths, &Default::default()).map_err(|error| error.to_string())?;
                if let Some(why) = linked.failed {
                    return Err(format!("{} failed: {why}", step.name));
                }
                if show {
                    let identity = identity.unwrap_or_else(|error| format!("none: {error}"));
                    println!(
                        "ran {} in {} ms, identity {identity}, asked {:?}",
                        step.name, linked.took_ms, linked.asked
                    );
                }
                step.name.clone()
            }
        };
        done.insert(name);
    }
    let took = start.elapsed().as_millis();
    let mut identities = Vec::new();
    let mut setups = Vec::new();
    for node in modules {
        let module = &project.modules[graph.nodes[node].module.expect("a module")];
        let file = project.lib(module).ir_dir.join(format!("{}.setup.json", module.path));
        setups.push((file, setup_text(&project, &graph, node)));
        let id = |libs: bool| compile_identity(&project, &graph, node, libs).map_err(|error| error.to_string());
        let loads = !native::loads(&project, &graph, node).is_empty();
        identities.push((module.source_name.clone(), id(true)?, id(false)?, loads));
    }
    Ok((took, identities, setups))
}

/// Holds each setup against Lake's file at the same path in its tree, and looks that ours left no file there.
fn report_setups(round: &str, lake: &Path, ours: &Path, setups: &[Setup]) -> bool {
    let mut wrong = Vec::new();
    for (file, text) in setups {
        let path = file.strip_prefix(ours).unwrap_or(file);
        match (text, std::fs::read(lake.join(path))) {
            (Ok(text), Ok(lakes)) if text.as_bytes() == lakes => {}
            (Ok(_), Ok(_)) => wrong.push(format!("{} differs", path.display())),
            (Err(why), _) => wrong.push(format!("{}: no setup: {why}", path.display())),
            (_, Err(_)) => wrong.push(format!("{} is not in Lake's", path.display())),
        }
        if file.exists() {
            wrong.push(format!("{} is in our build directory", path.display()));
        }
    }
    println!("{round}: compared {} setups, {} wrong", setups.len(), wrong.len());
    for one in &wrong {
        println!("  {one}");
    }
    if setups.is_empty() {
        println!("{round}: UNKNOWN: no setup was compared");
    }
    !setups.is_empty() && wrong.is_empty()
}

/// The compile identity that Lake gave `lean` (`--qtrace-identity`) for each source that its build compiled, from its log.
fn lake_identities(log: &Path) -> Result<HashMap<String, String>, String> {
    let text = std::fs::read_to_string(log).map_err(|error| format!("{}: {error}", log.display()))?;
    let mut found = HashMap::new();
    for line in text.lines() {
        let after = |flag: &str| line.split(flag).nth(1).and_then(|rest| rest.split(' ').next()).map(str::to_owned);
        if let (Some(identity), Some(source)) = (after("--qtrace-identity="), after("--stdin ")) {
            found.insert(source, identity);
        }
    }
    Ok(found)
}

/// Compares each module's identity with Lake's, and, as the control, the identity without the libraries that a compile
/// loads: that one must differ from Lake's for each module that loads any.
fn report_identities(round: &str, log: &Path, ours: &[Identity]) -> Result<bool, String> {
    let lake = lake_identities(log)?;
    let (mut equal, mut compared, mut caught, mut loading) = (0, 0, 0, 0);
    for (source, with, without, loads) in ours {
        let Some(theirs) = lake.get(source) else { continue };
        compared += 1;
        if with == theirs {
            equal += 1;
        } else {
            println!("  {source}: ours {with}, Lake's {theirs}");
        }
        if *loads {
            loading += 1;
            caught += usize::from(without != theirs);
        }
    }
    println!(
        "{round}: identity equal to Lake's for {equal} of {compared} compiles; control without the libraries: {caught} of {loading} that load libraries differ"
    );
    if compared == 0 || loading == 0 {
        println!("{round}: UNKNOWN: no identity was compared, or no compile loads a library");
    }
    Ok(compared > 0 && equal == compared && loading > 0 && caught == loading)
}

fn files(dir: &Path, out: &mut Vec<PathBuf>) {
    for entry in std::fs::read_dir(dir).into_iter().flatten().flatten() {
        let path = entry.path();
        if path.is_dir() { files(&path, out) } else { out.push(path) }
    }
}

fn kind(path: &Path) -> Option<&'static str> {
    let name = path.file_name()?.to_str()?;
    COMPARED.iter().copied().filter(|end| name.ends_with(&format!(".{end}"))).max_by_key(|end| end.len())
}

/// Compares every file of the compared kinds in the two build directories. Returns how many were compared and the wrong.
fn compare(lake: &Path, ours: &Path) -> (BTreeMap<&'static str, usize>, Vec<String>) {
    let (mut counts, mut wrong) = (BTreeMap::new(), Vec::new());
    let (mut theirs, mut mine) = (Vec::new(), Vec::new());
    files(lake, &mut theirs);
    files(ours, &mut mine);
    let rel = |base: &Path, file: &Path| file.strip_prefix(base).map(Path::to_path_buf).unwrap_or_default();
    let mine: HashSet<PathBuf> = mine.iter().filter(|file| kind(file).is_some()).map(|file| rel(ours, file)).collect();
    let mut seen = HashSet::new();
    for file in theirs.iter().filter(|file| kind(file).is_some()) {
        let path = rel(lake, file);
        seen.insert(path.clone());
        *counts.entry(kind(file).unwrap_or_default()).or_insert(0) += 1;
        match std::fs::read(ours.join(&path)) {
            Ok(bytes) if std::fs::read(file).is_ok_and(|theirs| theirs == bytes) => {}
            Ok(_) => wrong.push(format!("{} differs", path.display())),
            Err(_) => wrong.push(format!("{} is not in ours", path.display())),
        }
    }
    wrong.extend(mine.difference(&seen).map(|path| format!("{} is only in ours", path.display())));
    (counts, wrong)
}

fn report(round: &str, lake: &Path, ours: &Path) -> bool {
    let (counts, wrong) = compare(lake, ours);
    let total: usize = counts.values().sum();
    println!("{round}: compared {total} files {counts:?}, {} wrong", wrong.len());
    for one in &wrong {
        println!("  {one}");
    }
    if total == 0 {
        println!("{round}: UNKNOWN: no file was compared");
    }
    total > 0 && wrong.is_empty()
}

fn run() -> Result<bool, String> {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let [project, toolchain, lakeside, scratch, ..] = args.as_slice() else {
        return Err("usage: native PROJECT TOOLCHAIN LAKESIDE SCRATCH [--edit] [--plant]".to_owned());
    };
    let (is_edit, plant) = (args.iter().any(|arg| arg == "--edit"), args.iter().any(|arg| arg == "--plant"));
    let (toolchain, lakeside, scratch) = (Path::new(toolchain), Path::new(lakeside), Path::new(scratch));
    let (tree, lake_tree, ours_tree) = (scratch.join("tree"), scratch.join("lake"), scratch.join("ours"));
    for dir in [&tree, &lake_tree, &ours_tree, &scratch.join("cache"), &scratch.join("side")] {
        let _ = std::fs::remove_dir_all(dir);
    }
    std::fs::create_dir_all(scratch).map_err(|error| error.to_string())?;
    let copy = |to: &Path| -> Result<(), String> {
        sh(Command::new("cp").arg("-a").arg(project).arg(to))?;
        let _ = std::fs::remove_dir_all(to.join(".lake"));
        Ok(())
    };
    copy(&tree)?;
    let took = lake(toolchain, &tree, scratch, "lake-1.log")?;
    println!("lake build from nothing: {took} ms");
    std::fs::rename(&tree, &lake_tree).map_err(|error| error.to_string())?;
    copy(&tree)?;
    let (took, identities, setups) = ours(&tree, lakeside, scratch, plant, true)?;
    println!("ours from nothing: {took} ms");
    let mut same = report("from nothing", &lake_tree.join(".lake/build"), &tree.join(".lake/build"));
    same &= report_setups("from nothing", &lake_tree, &tree, &setups);
    same &= report_identities("from nothing", &scratch.join("lake-1.log"), &identities)?;
    if is_edit {
        // Lake builds at the path of its first build: its trees trade places
        std::fs::rename(&tree, &ours_tree).map_err(|error| error.to_string())?;
        std::fs::rename(&lake_tree, &tree).map_err(|error| error.to_string())?;
        edit(&tree)?;
        let took = lake(toolchain, &tree, scratch, "lake-2.log")?;
        println!("lake build after the edit: {took} ms");
        std::fs::rename(&tree, &lake_tree).map_err(|error| error.to_string())?;
        std::fs::rename(&ours_tree, &tree).map_err(|error| error.to_string())?;
        edit(&tree)?;
        let (took, identities, setups) = ours(&tree, lakeside, scratch, plant, false)?;
        println!("ours after the edit (all again): {took} ms");
        same &= report("after the edit", &lake_tree.join(".lake/build"), &tree.join(".lake/build"));
        same &= report_setups("after the edit", &lake_tree, &tree, &setups);
        same &= report_identities("after the edit", &scratch.join("lake-2.log"), &identities)?;
    }
    Ok(same)
}

fn main() -> ExitCode {
    match run() {
        Ok(true) => ExitCode::SUCCESS,
        Ok(false) => ExitCode::FAILURE,
        Err(error) => {
            eprintln!("native: {error}");
            ExitCode::FAILURE
        }
    }
}
