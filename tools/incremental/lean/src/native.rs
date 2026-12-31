//! The native code of a project, as `lake build` makes it (`Lake.Module.recBuildLeanCToOExport`,
//! `Lake.Module.recBuildDynlib`, `Lake.LeanLib.recBuildShared`): the object of each module of a library whose code Lean
//! loads, the shared library of such a module and of such a library, and which of them the compile of a module loads, in
//! Lake's order (`Lake.computeModuleDeps`).
//!
//! Each step runs under the general recorder, one for the step alone, and its record is what the recorder saw it read
//! ([`run`], [`record`]). A step's identity holds only what the plug-in hands its tool, which no recorder sees it read:
//! the command and the tool's environment ([`identity`]).

pub mod processor;
mod reads;
pub mod record;

use crate::digests::Digests;
use crate::graph::{Graph, Leads, Node, Start};
use crate::project::{self, Module, Project, sha256};
use crate::toolchain::{Stamp, stamp_of};
use incremental::message::{Answer, Asked, Output, Question};
use incremental::place::Below;
use incremental::start::{Started, Watch, recorder};
use incremental::world::{Object, Stamps, content};
use incremental::{Error, Result};
use serde::Deserialize;
use serde_json::json;
use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::ffi::OsString;
use std::io::Read as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Instant;

/// Goes up with each change of what a step's identity holds. At "2" a path of the project or of the toolchain stood in
/// an identity as a path from the one or the other. At "4" the identity holds the command as it runs, with the paths of
/// the project from the root, and the environment, and nothing that the tool reads: the recorder sees that. At "5" a link
/// gets its arguments on its command line, and no response file.
const VERSION: &str = "5";

/// What lakeside says of the native code of a library (`programs/lakeside.lean`, `nativeOf`).
#[derive(Clone, Debug, Default, Deserialize)]
#[allow(missing_docs)]
pub struct Lib {
    pub precompile_modules: bool,
    pub precompile_imports: bool,
    pub should_precompile: bool,
    pub is_plugin: bool,
    pub lib_name: String,
    pub shared_file: PathBuf,
    /// The modules from which Lake collects the library's (`LeanLib.getModuleArray`).
    pub roots: Vec<String>,
    pub weak_leanc_args: Vec<String>,
    pub leanc_args: Vec<String>,
    /// `weakLinkArgs` and then `linkArgs`.
    pub link_args: Vec<String>,
    /// Why its native code is not made here as Lake makes it.
    pub unsupported: Option<String>,
}

/// What the toolchain's native compiles and links use (`programs/lakeside.lean`, `toolsOf`).
#[derive(Clone, Debug, Deserialize)]
#[allow(missing_docs)]
pub struct Tools {
    pub cc: String,
    pub cc_flags: Vec<String>,
    /// The flags of a shared library's link (`LeanInstall.ccLinkFlags true`).
    pub link_flags: Vec<String>,
    pub include_dir: PathBuf,
    pub lean_lib_dir: PathBuf,
    /// The whole environment of a native action, `PATH` first (`nativeSpawnArgs`).
    pub env: Vec<(String, String)>,
}

/// What a step makes.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Made {
    /// A module's object with its exported symbols (`.c.o.export`).
    Object,
    /// A module's own shared library, which loads as a plugin.
    ModuleLib,
    /// A library's shared library.
    LibraryLib,
}

/// One native step, as one job of Lake.
#[derive(Clone, Debug)]
pub struct Step {
    /// Lake's name of the job: `Fast.A:c.o`, `Fast.A:dynlib`, `Fast:shared`. The engine's unit has this name.
    pub name: String,
    /// What it makes.
    pub made: Made,
    /// Its library, in [`Project::libs`].
    pub lib: usize,
    /// Its module, in [`Project::modules`], for an object or a module's library.
    pub module: Option<usize>,
    /// The units that end before it: a module, or other steps.
    pub needs: Vec<String>,
    /// The file that it makes.
    pub output: PathBuf,
    /// The files that it reads beside the toolchain's: a `.c`, or objects.
    pub inputs: Vec<PathBuf>,
}

/// What a step gave.
#[derive(Default)]
pub struct Linked {
    /// Why it failed: the tool's output.
    pub failed: Option<String>,
    /// Its file, as the engine names it: `c.o.export` or `so`.
    pub outputs: BTreeMap<String, Output>,
    /// The outputs of other units that it read.
    pub asked: Vec<Asked>,
    /// Why its record does not hold all that it read, where that is so.
    pub missing: Vec<String>,
    /// The files that its tool listed as read (`-MD`, `--dependency-file`), each named as the recorder names them, or
    /// `None` where the tool can not write that list. It is only the cross-check of the record ([`crate::plug`]).
    pub listed: Option<Vec<String>>,
    /// The paths of the project as the step gave them to its tool, from the root: where the output holds one of them, the
    /// step runs again with whole paths ([`holds_a_path`]).
    pub given: Vec<String>,
    /// What the recorder saw of it, or `None` where it could not start.
    pub watched: Option<Watched>,
    /// How long it took.
    pub took_ms: u64,
}

/// A shared library that a compile loads.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Load {
    /// The step that makes it.
    pub step: String,
    /// Its file.
    pub file: PathBuf,
    /// Whether it loads as a plugin (`ModuleSetup.plugins`), or else as a shared library (`dynlibs`).
    pub plugin: bool,
}

/// How a compile loads the code of an import (`Lake.ImportLib`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
enum Kind {
    /// As the shared library of this module (a node).
    Module(usize),
    /// As the shared library of this library.
    Library(usize),
}

/// What the compile of each node loads, in Lake's order, or why that is not known. Those that load the same share it.
pub(crate) type Loads = Vec<std::result::Result<Arc<[Load]>, String>>;

/// The project and its graph, as the steps see them.
struct View<'a> {
    libs: &'a [project::Lib],
    modules: &'a [Module],
    graph: &'a Graph,
    /// What [`View::deps`] found of each that was asked. Most modules load the same few libraries.
    known: RefCell<HashMap<Kind, std::result::Result<Vec<Kind>, String>>>,
}

impl<'a> View<'a> {
    fn of(project: &'a Project, graph: &'a Graph) -> Self {
        Self { libs: &project.libs, modules: &project.modules, graph, known: RefCell::default() }
    }

    fn lib(&self, node: usize) -> Option<usize> {
        self.graph.nodes[node].module.map(|module| self.modules[module].lib)
    }

    fn native(&self, lib: usize) -> &'a Lib {
        &self.libs[lib].native
    }

    /// The imports of a module that are modules of the project, in the order of its header (`Module.imports`), one for each
    /// line.
    fn lines(&self, node: usize) -> impl Iterator<Item = usize> {
        let edges = self.graph.nodes[node].imports.iter().map(|edge| edge.node);
        edges.filter(|other| self.graph.nodes[*other].module.is_some())
    }

    /// The same, each once.
    fn imports(&self, node: usize) -> Vec<usize> {
        let mut seen = HashSet::new();
        self.lines(node).filter(|other| seen.insert(*other)).collect()
    }

    /// The transitive imports of a module that are modules of the project, each where it is first reached
    /// (`importClosureStep`): each module after its own imports. With `only`, those for which it holds.
    fn closure(&self, node: usize, only: &dyn Fn(usize) -> bool) -> Vec<usize> {
        let mut out = Vec::new();
        self.walk(node, &mut vec![false; self.graph.nodes.len()], &mut out, only);
        out
    }

    /// The same for a module whose walk goes on after another one: what that one met (`seen`) does not come again.
    fn walk(&self, node: usize, seen: &mut [bool], out: &mut Vec<usize>, only: &dyn Fn(usize) -> bool) {
        for other in self.lines(node) {
            if !std::mem::replace(&mut seen[other], true) {
                self.walk(other, seen, out, only);
                if only(other) {
                    out.push(other);
                }
            }
        }
    }

    /// The modules of a library (`LeanLib.recCollectLocalModules`, `localModules`): from each root, its imports in the
    /// library, each after its own.
    fn modules_of(&self, lib: usize) -> std::result::Result<Vec<usize>, String> {
        fn go(view: &View, lib: usize, at: usize, seen: &mut [bool], out: &mut Vec<usize>) {
            if std::mem::replace(&mut seen[at], true) {
                return;
            }
            for other in view.lines(at) {
                if view.lib(other) == Some(lib) {
                    go(view, lib, other, seen, out);
                }
            }
            out.push(at);
        }
        let (mut seen, mut out) = (vec![false; self.graph.nodes.len()], Vec::new());
        for root in &self.native(lib).roots {
            let node = self.graph.node(root).filter(|node| self.graph.nodes[*node].module.is_some());
            let node = node.ok_or_else(|| format!("the build does not have {root}, a module of the library"))?;
            go(self, lib, node, &mut seen, &mut out);
        }
        Ok(out)
    }

    /// Through which libraries a module of `own` loads the code of `imports` (`Lake.importLibs`).
    fn import_libs(&self, own: Option<usize>, imports: &[usize], modules: bool, all: bool) -> Vec<Kind> {
        let name = |lib: usize| self.libs[lib].name.as_str();
        let mut seen: HashSet<&str> = HashSet::new();
        let mut out = Vec::new();
        for &import in imports {
            let Some(lib) = self.lib(import) else { continue };
            if seen.contains(name(lib)) {
                continue;
            }
            if own.is_some_and(|own| name(own) == name(lib)) {
                if modules {
                    out.push(Kind::Module(import));
                }
            } else if all || self.native(lib).should_precompile {
                seen.insert(name(lib));
                out.push(Kind::Library(lib));
            }
        }
        out
    }

    /// The libraries that a library loads with it (`Dynlib.deps`): for a module's, those of its own imports
    /// (`Module.recBuildDynlib`); for a library's, those of its modules' imports (`sharedLibDeps`).
    fn deps(&self, kind: Kind) -> std::result::Result<Vec<Kind>, String> {
        if let Some(known) = self.known.borrow().get(&kind) {
            return known.clone();
        }
        let deps = self.find_deps(kind);
        self.known.borrow_mut().insert(kind, deps.clone());
        deps
    }

    fn find_deps(&self, kind: Kind) -> std::result::Result<Vec<Kind>, String> {
        match kind {
            Kind::Module(node) => Ok(self.import_libs(self.lib(node), &self.imports(node), true, true)),
            Kind::Library(lib) => {
                // All that a module imports is met with it. So what the walks before met is left out of the next one, and the
                // rest comes in the order of its own walk.
                let (mut seen, mut reached) = (vec![false; self.graph.nodes.len()], Vec::new());
                for module in self.modules_of(lib)? {
                    self.walk(module, &mut seen, &mut reached, &|_| true);
                }
                let name = |lib: usize| self.libs[lib].name.clone();
                let mut libs: HashSet<String> = HashSet::from([name(lib)]);
                Ok(reached
                    .into_iter()
                    .filter_map(|node| self.lib(node))
                    .filter(|other| libs.insert(name(*other)))
                    .map(Kind::Library)
                    .collect())
            }
        }
    }

    fn name(&self, kind: Kind) -> String {
        match kind {
            Kind::Module(node) => format!("{}:dynlib", self.graph.nodes[node].name),
            Kind::Library(lib) => format!("{}:shared", self.libs[lib].name),
        }
    }

    /// The name by which Lake orders the library (`Dynlib.name`), its file, and whether it is a plugin.
    fn file(&self, kind: Kind) -> (String, PathBuf, bool) {
        match kind {
            Kind::Module(node) => {
                let module = &self.modules[self.graph.nodes[node].module.expect("a module of the project")];
                let file = self.libs[module.lib].lib_dir.join(format!("{}.so", module.dynlib));
                (module.dynlib.clone(), file, true)
            }
            Kind::Library(lib) => {
                let native = self.native(lib);
                (native.lib_name.clone(), native.shared_file.clone(), native.is_plugin)
            }
        }
    }

    /// What the compile of a module loads, in Lake's order: each library after those it loads with it (`loadOrder`).
    fn plan(&self, node: usize) -> std::result::Result<Vec<Load>, String> {
        let Some(lib) = self.lib(node) else { return Ok(Vec::new()) };
        let native = self.native(lib);
        let imports = if native.precompile_imports {
            self.closure(node, &|_| true)
        } else {
            self.closure(node, &|other| self.lib(other).is_some_and(|lib| self.native(lib).should_precompile))
        };
        self.loads(self.import_libs(Some(lib), &imports, native.precompile_modules, native.precompile_imports))
    }

    /// [`View::plan`] for each node, without a walk through all that it imports. The libraries that a module reaches are those
    /// that its imports reach, in their order: all that a module imports is met with it, so what a later import adds is in the
    /// order in which that one meets it.
    fn plans(&self) -> Loads {
        let nodes = &self.graph.nodes;
        let is_any = |is: fn(&Lib) -> bool| self.libs.iter().any(|lib| is(&lib.native));
        let nothing: Loads = vec![Ok(Arc::from([])); nodes.len()];
        let (of_all, of_some) = (is_any(|lib| lib.precompile_imports), is_any(|lib| lib.should_precompile));
        if !of_all && !of_some {
            return nothing;
        }
        let all = if of_all { self.reached(&|_| true) } else { vec![Vec::new(); nodes.len()] };
        let some = self.reached(&|lib| self.native(lib).should_precompile);
        let mut known: HashMap<Vec<usize>, std::result::Result<Arc<[Load]>, String>> = HashMap::new();
        let of = |(node, nothing)| {
            let Some(own) = self.lib(node) else { return nothing };
            let native = self.native(own);
            let reached = if native.precompile_imports { &all[node] } else { &some[node] };
            let is_own = |lib: &usize| self.libs[*lib].name == self.libs[own].name;
            if native.precompile_modules && reached.iter().any(is_own) {
                return self.plan(node).map(Arc::from);
            }
            let others: Vec<usize> = reached.iter().copied().filter(|lib| !is_own(lib)).collect();
            let load = |libs: &Vec<usize>| self.loads(libs.iter().copied().map(Kind::Library).collect()).map(Arc::from);
            known.entry(others).or_insert_with_key(load).clone()
        };
        nothing.into_iter().enumerate().map(of).collect()
    }

    /// The libraries for which `only` holds of all that each node imports, one for each name, in the order in which Lake first
    /// meets a module of each ([`View::closure`]).
    fn reached(&self, only: &dyn Fn(usize) -> bool) -> Vec<Vec<usize>> {
        let first =
            |lib: &project::Lib| self.libs.iter().position(|other| other.name == lib.name).expect("at least itself");
        let first_of_its_name: Vec<usize> = self.libs.iter().map(first).collect();
        // The node that met a library of this name last.
        let mut met = vec![usize::MAX; self.libs.len()];
        let mut reached: Vec<Vec<usize>> = vec![Vec::new(); self.graph.nodes.len()];
        for node in self.graph.order.iter().copied().filter(|node| self.lib(*node).is_some()) {
            let mut libs: Vec<usize> = Vec::new();
            for import in self.lines(node) {
                let own = self.lib(import).filter(|lib| only(*lib));
                let new = |lib: &usize| std::mem::replace(&mut met[first_of_its_name[*lib]], node) != node;
                libs.extend(reached[import].iter().copied().chain(own).filter(new));
            }
            reached[node] = libs;
        }
        reached
    }

    /// What is loaded for these, in Lake's order: each library after those that it loads with it.
    fn loads(&self, libs: Vec<Kind>) -> std::result::Result<Vec<Load>, String> {
        let mut seen: HashSet<String> = HashSet::new();
        let mut order = Vec::new();
        for kind in libs {
            self.order(kind, &mut Vec::new(), &mut seen, &mut order)?;
        }
        let mut loads = Vec::with_capacity(order.len());
        for kind in order {
            let lib = match kind {
                Kind::Library(lib) => lib,
                Kind::Module(node) => self.lib(node).expect("a module of the project"),
            };
            if let Some(why) = &self.native(lib).unsupported {
                let name = &self.libs[lib].name;
                return Err(format!("it loads the native code of {name}, which is not made here: {why}"));
            }
            let (_, file, plugin) = self.file(kind);
            loads.push(Load { step: self.name(kind), file, plugin });
        }
        Ok(loads)
    }

    fn order(
        &self,
        kind: Kind,
        path: &mut Vec<String>,
        seen: &mut HashSet<String>,
        out: &mut Vec<Kind>,
    ) -> std::result::Result<(), String> {
        let (name, _, _) = self.file(kind);
        if seen.contains(&name) {
            return Ok(());
        }
        if path.contains(&name) {
            return Err(format!("a cycle of libraries: {} and {name}", path.join(", ")));
        }
        path.push(name.clone());
        seen.insert(name);
        for dep in self.deps(kind)? {
            self.order(dep, path, seen, out)?;
        }
        path.pop();
        out.push(kind);
        Ok(())
    }
}

/// What the compile of a module loads, in Lake's order, or why it is not known here.
pub(crate) fn plan(project: &Project, graph: &Graph, node: usize) -> std::result::Result<Arc<[Load]>, String> {
    graph.loads.get_or_init(|| View::of(project, graph).plans())[node].clone()
}

/// What the compile of the module `node` loads, in Lake's order. The compile of the module needs these steps. Where that
/// is not known, it is nothing, and the compile fails with the reason ([`crate::compile`]).
pub fn loads(project: &Project, graph: &Graph, node: usize) -> Arc<[Load]> {
    plan(project, graph, node).unwrap_or_else(|_| Arc::from([]))
}

/// The files of a module's object: its `.c`, and the object.
fn object_files(project: &Project, module: usize) -> (PathBuf, PathBuf) {
    let module = &project.modules[module];
    let base = project.lib(module).ir_dir.join(&module.path).display().to_string();
    (PathBuf::from(format!("{base}.c")), PathBuf::from(format!("{base}.c.o.export")))
}

/// Every native step that a build of the graph has, each after those it needs.
pub fn steps(project: &Project, graph: &Graph) -> Result<Vec<Step>> {
    let view = View::of(project, graph);
    let mut open: Vec<Kind> = Vec::new();
    let mut is_met: HashSet<String> = HashSet::new();
    for node in 0..graph.nodes.len() {
        for load in loads(project, graph, node).iter().filter(|load| !is_met.contains(&load.step)).collect::<Vec<_>>() {
            is_met.insert(load.step.clone());
            open.extend(load.step.rsplit_once(':').and_then(|(name, kind)| match kind {
                "dynlib" => graph.node(name).map(Kind::Module),
                _ => project.libs.iter().position(|lib| lib.name == name).map(Kind::Library),
            }));
        }
    }
    let mut seen: HashSet<Kind> = HashSet::new();
    let mut objects: Vec<usize> = Vec::new();
    let mut libs: Vec<Step> = Vec::new();
    while let Some(kind) = open.pop() {
        if !seen.insert(kind) {
            continue;
        }
        let deps = view.deps(kind).map_err(Error::new)?;
        let (_, output, _) = view.file(kind);
        let (lib, module, made, nodes) = match kind {
            Kind::Module(node) => {
                (view.lib(node).expect("a module"), graph.nodes[node].module, Made::ModuleLib, vec![node])
            }
            Kind::Library(lib) => (lib, None, Made::LibraryLib, view.modules_of(lib).map_err(Error::new)?),
        };
        if view.native(lib).unsupported.is_some() {
            continue;
        }
        let mut needs = Vec::new();
        let mut inputs = Vec::new();
        for node in nodes {
            needs.push(format!("{}:c.o", graph.nodes[node].name));
            inputs.push(object_files(project, graph.nodes[node].module.expect("a module")).1);
            if !objects.contains(&node) {
                objects.push(node);
            }
        }
        needs.extend(deps.iter().map(|dep| view.name(*dep)));
        open.extend(deps);
        libs.push(Step { name: view.name(kind), made, lib, module, needs, output, inputs });
    }
    let mut steps: Vec<Step> = objects
        .into_iter()
        .map(|node| {
            let module = graph.nodes[node].module.expect("a module");
            let (c, output) = object_files(project, module);
            let name = graph.nodes[node].name.clone();
            let lib = project.modules[module].lib;
            let needs = vec![name.clone()];
            Step {
                name: format!("{name}:c.o"),
                made: Made::Object,
                lib,
                module: Some(module),
                needs,
                output,
                inputs: vec![c],
            }
        })
        .collect();
    // Each library after those that it needs
    let mut placed: HashSet<String> = steps.iter().map(|step| step.name.clone()).collect();
    while !libs.is_empty() {
        let ready = libs.iter().position(|step| {
            step.needs
                .iter()
                .all(|need| placed.contains(need) || !need.ends_with(":dynlib") && !need.ends_with(":shared"))
        });
        let Some(ready) = ready else {
            return Err(Error::new("the native libraries need each other in a cycle"));
        };
        let step = libs.remove(ready);
        placed.insert(step.name.clone());
        steps.push(step);
    }
    Ok(steps)
}

/// The modules that the build needs beside those that the targets reach: the roots of each library whose shared library
/// it makes (`LeanLib.recBuildShared` builds all modules of the library). `found` has the header of each node that has one.
///
/// A module asks for the libraries of all that it imports, also through others: for those that precompile, and for each where
/// its own library precompiles its imports or is made itself. To look at what each module names is enough. On the way to a
/// module further below, the first library that is another one is asked for, and then asks for the next itself; and one that
/// precompiles is asked for by the last module before it that is of another one.
pub(crate) fn more_targets(project: &Project, nodes: &[Node], found: &[Option<Start>]) -> Vec<usize> {
    let count = project.libs.len();
    let (lib, native) = (|module: usize| project.modules[module].lib, |lib: usize| &project.libs[lib].native);
    // Whether a module of the one library names one of the other.
    let mut imports = vec![false; count * count];
    for (node, start) in nodes.iter().zip(found) {
        let (Some(module), Some(start)) = (node.module, start) else { continue };
        for import in start.imports.iter().filter_map(Leads::of_project) {
            imports[lib(module) * count + lib(import)] = true;
        }
    }
    let mut is_made = vec![false; count];
    loop {
        let before = is_made.clone();
        for own in 0..count {
            for other in (0..count).filter(|other| *other != own && imports[own * count + other]) {
                is_made[other] |= native(own).precompile_imports || is_made[own] || native(other).should_precompile;
            }
        }
        if is_made == before {
            break;
        }
    }
    let made = (0..count).filter(|lib| is_made[*lib]);
    let mut more: Vec<usize> =
        made.flat_map(|lib| native(lib).roots.iter().filter_map(|root| project.module(root))).collect();
    more.sort_unstable();
    more
}

/// How many steps this process ran, for the names of their files.
static RUNS: AtomicU64 = AtomicU64::new(0);

fn tools(project: &Project) -> Result<&Tools> {
    project.native.as_ref().ok_or_else(|| Error::new("lakeside said nothing of the native tools"))
}

/// How a step names the paths of the project to its tool.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Paths {
    /// From the root, where the step runs. A whole path below the root would tell the recorder that the step knows where
    /// the project is, and its record would hold in this checkout alone.
    FromRoot,
    /// Whole, as Lake names them, for a step whose output holds a path as its tool got it ([`holds_a_path`]). Its record
    /// holds in this checkout alone, and its bytes are those of Lake's.
    Whole,
}

/// A path as a step's tool gets it.
fn named(project: &Project, path: &Path, paths: Paths) -> String {
    match (paths, path.strip_prefix(&project.root)) {
        (Paths::FromRoot, Ok(below)) => below.display().to_string(),
        _ => path.display().to_string(),
    }
}

/// The arguments of a step's tool, where `out` is the file that it writes. An object's compile reads its `.c` where the
/// module's compile wrote it: Lake's private copy (`Internal.compileLeanO`) guards against another build that replaces it
/// meanwhile, and the recorder sees that. A link gets the arguments that Lake writes into a response file
/// (`mkLeanLinkArgs`) on its command line: a file that the plug-in wrote would be a question of the step's record, and one
/// that the step wrote would need a shell, which asks where it is.
fn command(project: &Project, step: &Step, out: &Path, paths: Paths) -> Result<Vec<String>> {
    let tools = tools(project)?;
    let lib = &project.libs[step.lib].native;
    let out = named(project, out, paths);
    Ok(match step.made {
        Made::Object => {
            let c = &step.inputs[0];
            let dir = named(project, c.parent().unwrap_or(Path::new(".")), paths);
            let mut args = vec!["-c".to_owned(), "-o".to_owned(), out, named(project, c, paths)];
            args.extend(["-iquote".to_owned(), dir, "-I".to_owned(), tools.include_dir.display().to_string()]);
            args.extend(tools.cc_flags.iter().chain(&lib.weak_leanc_args).chain(&lib.leanc_args).cloned());
            args.push("-DLEAN_EXPORTING".to_owned());
            args
        }
        Made::ModuleLib | Made::LibraryLib => {
            let mut args = vec!["-shared".to_owned(), "-o".to_owned(), out];
            args.extend(step.inputs.iter().map(|file| named(project, file, paths)));
            args.extend(lib.link_args.iter().cloned());
            args.extend(["-L".to_owned(), tools.lean_lib_dir.display().to_string()]);
            args.extend(tools.link_flags.iter().cloned());
            args
        }
    })
}

/// The identity of a step, for the question `{"own": ["native", name]}`: what the plug-in hands its tool, which no
/// recorder sees it read. That is the command, each path of the project from the root, and the environment of the tool.
/// All that the tool reads, its own programs and libraries and headers included, is in the step's record, which the
/// recorder made ([`run`]).
pub fn identity(project: &Project, step: &Step) -> Result<String> {
    let tools = tools(project)?;
    let lib = &project.libs[step.lib].native;
    if let Some(why) = &lib.unsupported {
        return Err(Error::new(why.clone()));
    }
    let command = command(project, step, &step.output, Paths::FromRoot)?;
    let made = format!("{:?}", step.made);
    let mut of = vec![json!(VERSION), json!(step.name), json!(made), json!(tools.cc), json!(command), json!(tools.env)];
    if processor::is_asked_for(&command) {
        // A record that was made before the step had that question says nothing of the processor.
        of.push(json!(PROCESSOR));
    }
    Ok(sha256(json!(of).to_string().as_bytes()))
}

/// The kind of the question for the processor of this machine.
pub const PROCESSOR: &str = "processor";

/// What a step asks the plug-in: its identity, and which processor this machine has where an argument asks for code for that one
/// ([`processor`]). The second is a question of its own, so that a run on another machine names it as its reason.
pub fn asks(project: &Project, step: &Step) -> Vec<Question> {
    let own = |kind: &str, of: &str| Question::Own(kind.to_owned(), of.to_owned());
    let args = command(project, step, &step.output, Paths::FromRoot).unwrap_or_default();
    let processor = processor::is_asked_for(&args).then(|| own(PROCESSOR, "of this machine"));
    [own("native", &step.name)].into_iter().chain(processor).collect()
}

/// The output `file` of a step, as the engine names it: in the place of this kind of the package that holds it.
fn output_of(project: &Project, kind: &str, file: &Path) -> Result<Output> {
    let places = project.places.iter().filter(|(name, _)| name.starts_with(kind));
    let found = places.filter_map(|(name, rel)| Some((name, file.strip_prefix(project.root.join(rel)).ok()?)));
    match found.min_by_key(|(_, path)| path.components().count()) {
        Some((name, path)) => Ok(Output::Path(Below { place: name.clone(), path: path.display().to_string() })),
        None => Err(Error::new(format!("no place of the project holds {}", file.display()))),
    }
}

fn on(path: &Path, error: impl std::fmt::Display) -> Error {
    Error::new(format!("{}: {error}", path.display()))
}

/// What the recorder saw of a step that ran, for the engine to read ([`incremental::plugin::watched`]).
pub type Watched = Box<dyn Started>;

/// What a run of a step's tool gave: the process, for the engine to read what it saw, how it failed, and what it said on its
/// output and its errors.
type Ran = (Option<Watched>, Result<Option<String>>, String);

/// Runs a step as Lake does: the tool writes a new file beside its output, which is then renamed over it
/// (`writeNativeOutput`).
///
/// The step runs under the general recorder, which sees what it reads: nothing here works out what its tool may read. The
/// tool also writes its own list of what it read (`-MD`, `--dependency-file`), which is only a cross-check of the record
/// ([`Linked::listed`]). Where the recorder can not start, the step runs all the same, and says why nobody saw it: then
/// nothing of it is kept, and the next run does it again. `read_in_run` has the digests of the files that the steps before
/// read in this run ([`incremental::plugin::Plugin::read_in_run`]): the recorder reads such a file again only where its
/// stamp moved.
pub fn run(project: &Project, step: &Step, paths: Paths, read_in_run: &Mutex<Stamps>) -> Result<Linked> {
    let start = Instant::now();
    let tools = tools(project)?;
    let took = |start: Instant| u64::try_from(start.elapsed().as_millis()).unwrap_or(u64::MAX);
    let lib = &project.libs[step.lib].native;
    if let Some(why) = &lib.unsupported {
        return Ok(Linked { failed: Some(why.clone()), took_ms: took(start), ..Linked::default() });
    }
    let part = if step.made == Made::Object { "c" } else { "c.o.export" };
    // The first of the needs are the units that made the inputs, in their order.
    let inputs = step.needs.iter().zip(&step.inputs).map(|(need, file)| Input::of(&project.digests, need, part, file));
    let inputs = inputs.collect::<Result<Vec<_>>>()?;
    let count = RUNS.fetch_add(1, Ordering::Relaxed);
    let unique = format!("{}.{count}", std::process::id());
    let beside = |what: &str| PathBuf::from(format!("{}.{unique}.tmp.{what}", step.output.display()));
    let ext = if step.made == Made::Object { "export" } else { "so" };
    let (tmp, dep) = (beside(ext), beside("d"));
    if let Some(dir) = step.output.parent() {
        std::fs::create_dir_all(dir).map_err(|error| on(dir, error))?;
    }
    // The tool writes only these, below where the results are, so what it reads of them is no question of the record. A
    // tool that reads its output before it writes there (`ar r`, `ld -r`, `>>`) must find nothing: a file of an earlier
    // process with the same number would be in the result, and no question would name it.
    for file in [&tmp, &dep] {
        match std::fs::remove_file(file) {
            Err(error) if error.kind() != std::io::ErrorKind::NotFound => return Err(on(file, error)),
            _ => {}
        }
    }
    let args = command(project, step, &tmp, paths)?;
    let listing = match step.made {
        Made::Object => {
            vec!["-MD".to_owned(), "-MF".to_owned(), named(project, &dep, paths), "-MT".to_owned(), "x".to_owned()]
        }
        Made::ModuleLib | Made::LibraryLib => vec![format!("-Wl,--dependency-file={}", named(project, &dep, paths))],
    };
    let mut missing = Vec::new();
    let listing = [args.clone(), listing].concat();
    // What earlier steps of this run read, as it is when the tool starts. A test hears which files that names.
    let given = || {
        let given = read_in_run.lock().unwrap_or_else(PoisonError::into_inner).clone();
        let paths = || given.files.keys().map(|path| format!("{}\n", path.display())).collect();
        crate::hold::tell(&format!("given to {}", step.name), paths);
        given
    };
    let (mut watched, mut ended, mut said) = started(project, tools, &listing, given(), &mut missing);
    let mut listed = std::fs::read_to_string(&dep).ok().map(|text| reads::depfile(&text));
    // A linker that can not write the list: then there is no cross-check, and the record decides as everywhere.
    if matches!(ended, Ok(Some(_))) && step.made != Made::Object && said.contains("dependency-file") {
        (watched, ended, said) = started(project, tools, &args, given(), &mut missing);
        listed = None;
    }
    let _ = std::fs::remove_file(&dep);
    if let Some(why) = ended? {
        let _ = std::fs::remove_file(&tmp);
        let failed = format!("{} {why}: {}", tools.cc, said.trim());
        return Ok(Linked { failed: Some(failed), took_ms: took(start), ..Linked::default() });
    }
    std::fs::rename(&tmp, &step.output).map_err(|error| on(&step.output, error))?;
    incremental::clock::settle(std::slice::from_ref(&step.output));
    let pkg = |name: &str| format!("{name} ");
    let (part, kind) = match step.made {
        Made::Object => ("c.o.export", pkg("ir")),
        Made::ModuleLib => ("so", pkg("lib")),
        Made::LibraryLib => ("so", pkg("native")),
    };
    let outputs = BTreeMap::from([(part.to_owned(), output_of(project, &kind, &step.output)?)]);
    let asked: Vec<Asked> = inputs.into_iter().map(Input::asked).collect();
    let listed = listed.map(|listed| listed.iter().map(|path| reads::name_of(&project.root, path)).collect());
    // What the step gave its tool from the root, which the tool can put into the output as it got it: for a compile the
    // directory of the source, with which the path of the source and of each header beside it begins.
    let given = match step.made {
        Made::Object => vec![named(project, step.inputs[0].parent().unwrap_or(Path::new(".")), Paths::FromRoot)],
        Made::ModuleLib | Made::LibraryLib => {
            step.inputs.iter().map(|input| named(project, input, Paths::FromRoot)).collect()
        }
    };
    Ok(Linked { failed: None, outputs, asked, missing, listed, given, watched, took_ms: took(start) })
}

/// Starts the tool of a step under the recorder, with what it writes to its errors in its output, and waits for it. The
/// recorder takes the digests `given` for files with the same stamp. Where the recorder can not start, it says so in
/// `missing` and the step runs without one: then nothing of it is kept.
fn started(project: &Project, tools: &Tools, args: &[String], given: Stamps, missing: &mut Vec<String>) -> Ran {
    let mut command = vec![OsString::from(&tools.cc)];
    command.extend(args.iter().map(OsString::from));
    // Where the step writes: the places of the project. What it asked about a path there and then wrote there itself is
    // its own result and no input.
    let results = project.places.iter().map(|(_, rel)| project.root.join(rel)).collect();
    let watch = Watch {
        given: tools.env.iter().map(|(name, _)| name.clone()).collect(),
        environment: Some(tools.env.iter().map(|(name, value)| (name.clone(), OsString::from(value))).collect()),
        results,
        stamps: given,
        unmarked: true,
        errors_into_output: true,
        ..Watch::default()
    };
    match recorder(watch).and_then(|mut starter| starter.start(&command, &project.root)) {
        Ok(mut process) => {
            let mut said = Vec::new();
            if let Some((to, mut from)) = process.pipes() {
                drop(to);
                let _ = from.read_to_end(&mut said);
            }
            let ended = process.wait();
            (Some(process), ended, String::from_utf8_lossy(&said).into_owned())
        }
        Err(why) => {
            missing.push(format!("the recorder could not start, so nobody saw what it read: {why}"));
            match plainly(project, tools, &command) {
                Ok((ended, said)) => (None, Ok(ended), said),
                Err(error) => (None, Err(error), String::new()),
            }
        }
    }
}

/// Runs the tool where the recorder can not start, with what it writes to its errors in its output. Nothing of such a step
/// is kept ([`started`]).
fn plainly(project: &Project, tools: &Tools, command: &[OsString]) -> Result<(Option<String>, String)> {
    let [program, rest @ ..] = command else { return Err(Error::new("a step has no command")) };
    let fault = |error: std::io::Error| Error::new(format!("{}: {error}", tools.cc));
    let (mut from, to) = std::io::pipe().map_err(fault)?;
    let mut spawn = Command::new(program);
    spawn.args(rest).env_clear().envs(tools.env.iter().map(|(name, value)| (name, value)));
    spawn.current_dir(&project.root).stdin(Stdio::null()).stdout(to.try_clone().map_err(fault)?).stderr(to);
    let mut child = spawn.spawn().map_err(fault)?;
    // The pipe ends once the tool and all that it started have ended, and this process holds no end of it to write.
    drop(spawn);
    let mut said = Vec::new();
    let _ = from.read_to_end(&mut said);
    let ended = child.wait().map_err(fault)?;
    Ok(((!ended.success()).then(|| format!("ended with {ended}")), String::from_utf8_lossy(&said).into_owned()))
}

/// Where the C tools of a project are installed: two levels above the real path of its compiler driver, as `/usr` for
/// `/usr/bin/x86_64-linux-gnu-gcc-16`, where its compiler proper, its assembler and its linkers are too ([`record`]).
/// `None` where the driver can not be found, or that would be all of the machine.
pub fn installed(project: &Project) -> Option<PathBuf> {
    let tools = project.native.as_ref()?;
    let driver = if tools.cc.contains('/') {
        project.root.join(&tools.cc)
    } else {
        let path = tools.env.iter().find(|(name, _)| name == "PATH")?;
        std::env::split_paths(&path.1).map(|dir| dir.join(&tools.cc)).find(|file| file.is_file())?
    };
    let real = driver.canonicalize().ok()?;
    real.parent()?.parent().filter(|dir| *dir != Path::new("/")).map(Path::to_owned)
}

/// Whether the output of a step holds one of these paths from the root, as its tool got them: a `__FILE__` in the source
/// or in a header, or `-g`, puts that path into the object, and Lake's object has the whole path there. Such a step runs
/// once more with whole paths ([`Paths::Whole`]). `read` is the output's bytes where somebody read them already.
pub fn holds_a_path(output: &Path, read: Option<Vec<u8>>, names: &[String]) -> Result<bool> {
    let bytes = match read {
        Some(bytes) => bytes,
        None => std::fs::read(output).map_err(|error| on(output, error))?,
    };
    Ok(holds_any(&bytes, names.iter().map(String::as_bytes)).0)
}

/// Whether these bytes hold one of these names anywhere, and the work that took: each byte that a search went past, and
/// each step from one byte of a name to the next where it compared names. An empty name is in no bytes.
///
/// A link has hundreds of names and an output of hundreds of megabytes, so the bytes are not gone through once for each
/// name. The names are put together by their first part, up to and with the first `/` after their first byte, as
/// `.lake/`: one search for each such part, and where it is, one walk along the names that begin with it. So the work
/// grows with the size of the output times the number of first parts, and not times the number of names.
fn holds_any<'n>(bytes: &[u8], names: impl IntoIterator<Item = &'n [u8]>) -> (bool, usize) {
    let mut groups: BTreeMap<&[u8], Trie> = BTreeMap::new();
    for name in names.into_iter().filter(|name| !name.is_empty()) {
        let first = name[1..].iter().position(|byte| *byte == b'/').map_or(name, |at| &name[..at + 2]);
        groups.entry(first).or_default().put(name);
    }
    let mut work = 0;
    for (first, names) in &groups {
        let finder = memchr::memmem::Finder::new(first);
        let mut from = 0;
        while let Some(at) = finder.find(&bytes[from..]) {
            work += at + 1;
            // Where one occurrence of the first part overlaps the next, both are looked at.
            from += at;
            if names.begins(&bytes[from..], &mut work) {
                return (true, work);
            }
            from += 1;
        }
        work += bytes.len() - from;
    }
    (false, work)
}

/// Names by their bytes, each node with the bytes that can follow it, and whether a name ends there.
struct Trie(Vec<(Vec<(u8, usize)>, bool)>);

impl Default for Trie {
    fn default() -> Self {
        Self(vec![(Vec::new(), false)])
    }
}

impl Trie {
    fn put(&mut self, name: &[u8]) {
        let mut at = 0;
        for byte in name {
            at = match self.0[at].0.iter().find(|(next, _)| next == byte) {
                Some((_, node)) => *node,
                None => {
                    self.0.push((Vec::new(), false));
                    let node = self.0.len() - 1;
                    self.0[at].0.push((*byte, node));
                    node
                }
            };
        }
        self.0[at].1 = true;
    }

    /// Whether one of the names is where these bytes begin.
    fn begins(&self, bytes: &[u8], work: &mut usize) -> bool {
        let mut at = 0;
        for byte in bytes {
            *work += 1;
            match self.0[at].0.iter().find(|(next, _)| next == byte) {
                Some((_, node)) => at = *node,
                None => return false,
            }
            if self.0[at].1 {
                return true;
            }
        }
        false
    }
}

/// Where a step's tool writes what it throws away: `TMPDIR` of its environment, else `/tmp`. The names there are new in
/// each run, so what the record asks of them is the step's own and in no shared list ([`record`]).
pub fn scratch(project: &Project) -> PathBuf {
    let env = project.native.as_ref().map(|tools| tools.env.as_slice()).unwrap_or_default();
    let given = env.iter().find(|(name, _)| name == "TMPDIR").map(|(_, value)| value.as_str());
    PathBuf::from(given.filter(|value| !value.is_empty()).unwrap_or("/tmp"))
}

/// How a step names the paths of the project to its tool at first: whole where an argument hides a path in the output from
/// the look for it ([`holds_a_path`], [`hides`]), else from the root.
pub fn paths_of(project: &Project, step: &Step) -> Paths {
    let lib = &project.libs[step.lib].native;
    let own = lib.weak_leanc_args.iter().chain(&lib.leanc_args).chain(&lib.link_args);
    let tools = project.native.as_ref().map(|tools| tools.cc_flags.iter().chain(&tools.link_flags));
    if own.chain(tools.into_iter().flatten()).any(|arg| hides(arg)) { Paths::Whole } else { Paths::FromRoot }
}

/// Whether an argument asks for an output in which a path is no text of it, so that the look for one does not find it.
/// Two such arguments are known:
///
/// - debug sections that are compressed (`-gz`, `--compress-debug-sections`);
/// - the code of a link in parts (`-flto`, `-flto=…`): the directory of the compile is in the sections of the parts,
///   whether `-g` is given or not. Measured with gcc 14.2.0 on one file in two directories, with one `-frandom-seed`: with
///   `-g` alone the two objects are the same after the place in their plain bytes is put right, and with `-flto` they
///   are not, with `-g` and without it.
fn hides(text: &str) -> bool {
    let hiding = ["-gz", "--compress-debug-sections", "-flto"];
    text.split([',', '=', ' ']).any(|part| hiding.contains(&part))
}

/// What the C tools of a step ask about the machine that says nothing of what they write ([`record::BESIDE`]), by the arguments of the
/// step. That holds for the tools' own code and for arguments that can be read here, so it is nothing where one of them stands in a
/// file (`@file`, `-specs`), names another program or where to look for one (`-wrapper`, `-B`, `-fuse-ld` and `--ld-path` with a path),
/// or loads code into a tool (`-fplugin`, `-fpass-plugin`, `-Xclang`, `-plugin`, the variables `LD_PRELOAD` and `LD_AUDIT`). With
/// `-flto` the number of processors can say into how many parts the work is cut, so there it counts.
pub fn beside(project: &Project, step: &Step) -> Vec<&'static str> {
    let mut env = project.native.iter().flat_map(|tools| &tools.env);
    if env.any(|(name, _)| ["LD_PRELOAD", "LD_AUDIT"].contains(&name.as_str())) {
        return Vec::new();
    }
    let args = command(project, step, &step.output, Paths::FromRoot);
    args.map_or_else(|_| Vec::new(), |args| of_machine(&args))
}

fn of_machine(args: &[String]) -> Vec<&'static str> {
    let begins = |text: &str, names: &[&str]| names.iter().any(|name| text.starts_with(name));
    let is_other = |arg: &String| {
        let names_a_path = |part: &str| begins(part, &["-fuse-ld=", "--ld-path"]) && part.contains('/');
        let is_one =
            |part: &str| begins(part, &["@", "-plugin", "--plugin"]) && !begins(part, &["-plugin-opt", "--plugin-opt"]);
        begins(arg, &["-wrapper", "-B", "-specs", "--specs", "-fplugin", "-fpass-plugin", "-Xclang"])
            || arg.split([',', ' ']).any(|part| is_one(part) || names_a_path(part))
    };
    if args.iter().any(is_other) {
        return Vec::new();
    }
    let counts = |one: &str| one == "cpus" && args.iter().any(|arg| arg.starts_with("-flto"));
    record::BESIDE.into_iter().filter(|one| !counts(one)).collect()
}

/// A file that another unit made, as a run gets it. The engine can not always tell that itself: other steps write into the same
/// directories while this one runs, and it then has to take the directory for another one.
pub(crate) struct Input<'p> {
    question: Question,
    file: &'p Path,
    stamp: Option<Stamp>,
    content: String,
}

impl<'p> Input<'p> {
    /// Looks at the output `part` of `unit` before the run does.
    pub(crate) fn of(digests: &Digests, unit: &str, part: &str, file: &'p Path) -> Result<Self> {
        let stamp = stamp_of(file);
        let mut digest = |object: Object| match object {
            Object::File(path) => digests.of(path),
            list => list.digest(),
        };
        let content = content(file, &mut digest).map_err(|error| on(file, error))?;
        Ok(Self { question: Question::Output(unit.to_owned(), part.to_owned()), file, stamp, content })
    }

    /// What the run asked, once it ended: with the answer that it got, where the file is still the same.
    pub(crate) fn asked(self) -> Asked {
        if self.stamp.is_some() && stamp_of(self.file) == self.stamp {
            Asked::Got(self.question, Answer::Found(self.content))
        } else {
            Asked::Alone(self.question)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::graph::Edge;

    /// Numbers that look like chance and are the same in each run.
    struct Chance(u64);

    impl Chance {
        fn below(&mut self, count: usize) -> usize {
            self.0 = self.0.wrapping_mul(0x5851_f42d_4c95_7f2d).wrapping_add(1);
            (self.0 >> 33) as usize % count
        }
    }

    fn some_lib(chance: &mut Chance, at: usize) -> project::Lib {
        let (precompile_modules, is_plugin) = (chance.below(3) == 0, chance.below(4) == 0);
        let native = Lib {
            precompile_modules,
            is_plugin,
            precompile_imports: chance.below(4) == 0,
            should_precompile: precompile_modules || is_plugin,
            lib_name: format!("lib{at}"),
            shared_file: format!("lib{at}.so").into(),
            unsupported: (chance.below(12) == 0).then(|| "a reason".to_owned()),
            ..Lib::default()
        };
        // Two packages can have a library of one name.
        project::Lib { name: format!("L{}", at % 4), native, ..project::Lib::default() }
    }

    fn some_node(chance: &mut Chance, at: usize) -> Node {
        let edge = |node| Edge { node, all: false, public: true, meta: false };
        let imports = (0..chance.below(4).min(at)).map(|_| edge(chance.below(at))).collect();
        Node { name: format!("M{at}"), module: Some(at), imports, ..Node::default() }
    }

    /// For each node what [`View::plans`] says is what the walk through all its imports finds.
    #[test]
    fn what_each_loads_is_found_without_the_walk() {
        let mut chance = Chance(1);
        let (mut several, mut own, mut refused) = (0, 0, 0);
        for _ in 0..3000 {
            let libs: Vec<project::Lib> = (0..5).map(|at| some_lib(&mut chance, at)).collect();
            let count = 2 + chance.below(12);
            let module = |at| Module { lib: chance.below(5), dynlib: format!("M{at}"), ..Module::default() };
            let modules: Vec<Module> = (0..count).map(module).collect();
            let graph = Graph::of((0..count).map(|at| some_node(&mut chance, at)).collect());
            let view = View { libs: &libs, modules: &modules, graph: &graph, known: RefCell::default() };
            for (node, plan) in view.plans().into_iter().enumerate() {
                let walked = view.plan(node);
                several += usize::from(walked.as_ref().is_ok_and(|loads| loads.len() > 1));
                own += usize::from(walked.iter().flatten().any(|load| load.step.ends_with(":dynlib")));
                refused += usize::from(walked.is_err());
                assert_eq!(plan.map(|loads| loads.to_vec()), walked, "M{node}");
            }
        }
        assert!(several > 1000 && own > 1000 && refused > 1000, "{several}, {own}, {refused}");
    }

    /// What a library loads with it is what the walk from each of its modules alone meets, each library where the first of these
    /// meets it.
    #[test]
    fn what_a_library_loads_with_it_is_found_in_one_walk() {
        let mut chance = Chance(1);
        let mut several = 0;
        for _ in 0..3000 {
            let count = 2 + chance.below(12);
            let mut libs: Vec<project::Lib> = (0..5).map(|at| some_lib(&mut chance, at)).collect();
            let module = |at| Module { lib: chance.below(5), dynlib: format!("M{at}"), ..Module::default() };
            let modules: Vec<Module> = (0..count).map(module).collect();
            for (at, lib) in libs.iter_mut().enumerate() {
                let own = (0..count).filter(|module| modules[*module].lib == at && chance.below(2) == 0);
                lib.native.roots = own.map(|module| format!("M{module}")).collect();
            }
            let graph = Graph::of((0..count).map(|at| some_node(&mut chance, at)).collect());
            let view = View { libs: &libs, modules: &modules, graph: &graph, known: RefCell::default() };
            for lib in 0..libs.len() {
                let mut names = vec![libs[lib].name.as_str()];
                let mut alone = Vec::new();
                for module in view.modules_of(lib).unwrap() {
                    for other in view.closure(module, &|_| true) {
                        let other = modules[graph.nodes[other].module.unwrap()].lib;
                        if !names.contains(&libs[other].name.as_str()) {
                            names.push(&libs[other].name);
                            alone.push(Kind::Library(other));
                        }
                    }
                }
                several += usize::from(alone.len() > 1);
                // The second time it is known.
                assert_eq!(
                    [view.deps(Kind::Library(lib)), view.deps(Kind::Library(lib))],
                    [Ok(alone.clone()), Ok(alone)]
                );
            }
        }
        assert!(several > 1000, "{several}");
    }

    /// The arguments with which what the C tools ask of the machine counts, and those with which only the number of processors does.
    #[test]
    fn an_argument_that_brings_another_program_or_code_lets_all_count_that_a_step_asks_of_the_machine() {
        let of = |args: &str| of_machine(&args.split(' ').map(str::to_owned).collect::<Vec<_>>());
        let plain =
            ["-c -o a.o a.c -O3", "-shared -o a.so a.o -fuse-ld=lld -Wl,-rpath,/lib", "-shared -L /b -Wl,--threads=4"];
        for args in plain {
            assert_eq!(of(args), record::BESIDE, "{args}");
        }
        for args in ["-c a.c -flto=auto", "-shared -flto a.o", "-flto=4 a.c"] {
            assert_eq!(of(args), ["memory", "limits", "identity", "terminal"], "{args}");
        }
        for args in [
            "-c a.c -wrapper gdb,--args",
            "-c a.c -B/tools",
            "-c a.c -B tools",
            "-c a.c -specs=own",
            "-c a.c --specs=own",
            "-c a.c -fplugin=own.so",
            "-c a.c -fpass-plugin=own.so",
            "-c a.c -Xclang -load",
            "-shared a.o -fuse-ld=/own/ld.lld",
            "-shared a.o --ld-path=/own/ld.lld",
            "-shared a.o -Wl,-plugin,own.so",
            "-shared a.o -Wl,@more",
            "-shared @more",
        ] {
            assert_eq!(of(args), [""; 0], "{args}");
        }
    }

    /// A step whose compiler writes code for the processor of this machine asks which one that is, and a record from before it asked is
    /// not its own. No other step has anything of the processor in it: what a store holds of it stays good.
    #[test]
    fn a_step_with_code_for_this_processor_asks_which_one_it_is() {
        let step = |made| Step {
            name: "A:c.o".to_owned(),
            made,
            lib: 0,
            module: None,
            needs: Vec::new(),
            output: "a.o".into(),
            inputs: vec!["a.c".into()],
        };
        let of = |lib: Lib, made| {
            let (cc, cc_flags, link_flags) = ("cc".to_owned(), Vec::new(), Vec::new());
            let (include_dir, lean_lib_dir, env) = (PathBuf::new(), PathBuf::new(), Vec::new());
            let mut project = Project::default();
            project.native = Some(Tools { cc, cc_flags, link_flags, include_dir, lean_lib_dir, env });
            project.libs.push(project::Lib { native: lib, ..project::Lib::default() });
            let asks: Vec<String> = asks(&project, &step(made)).iter().map(|one| json!(one).to_string()).collect();
            (identity(&project, &step(made)).unwrap(), asks)
        };
        let native_alone = [r#"{"own":["native","A:c.o"]}"#];
        let both = [native_alone[0], r#"{"own":["processor","of this machine"]}"#];
        let native = || vec!["-march=native".to_owned()];
        for (what, lib, made) in [
            ("leancArgs", Lib { leanc_args: native(), ..Lib::default() }, Made::Object),
            ("weakLeancArgs", Lib { weak_leanc_args: native(), ..Lib::default() }, Made::Object),
            ("linkArgs", Lib { link_args: native(), ..Lib::default() }, Made::LibraryLib),
        ] {
            assert_eq!(of(lib, made).1, both, "{what}");
        }
        for made in [Made::Object, Made::LibraryLib] {
            assert_eq!(of(Lib::default(), made).1, native_alone, "{made:?}");
        }
        // As it was before there was that question, and with it the name of the question and nothing of the answer.
        let known = |args: &[&str], more: &[&str]| {
            let command = [&["-c", "-o", "a.o", "a.c", "-iquote", "", "-I", ""], args, &["-DLEAN_EXPORTING"]].concat();
            let step = vec![json!("5"), json!("A:c.o"), json!("Object"), json!("cc"), json!(command), json!([])];
            let all: Vec<_> = step.into_iter().chain(more.iter().map(|one| json!(one))).collect();
            sha256(json!(all).to_string().as_bytes())
        };
        assert_eq!(of(Lib::default(), Made::Object).0, known(&[], &[]));
        let asking = Lib { leanc_args: native(), ..Lib::default() };
        assert_eq!(of(asking, Made::Object).0, known(&["-march=native"], &["processor"]));
    }

    /// Debug sections that are compressed hide the place of the project in an output from the look for it.
    #[test]
    fn an_argument_that_hides_the_place_is_seen() {
        for text in [
            "-gz",
            "-gz=zlib",
            "-Wl,--compress-debug-sections=zlib",
            "-Wa,--compress-debug-sections",
            "-flto",
            "-flto=auto",
            "-flto=thin",
        ] {
            assert!(hides(text), "{text}");
        }
        for text in ["-g", "-g3", "-gdwarf-4", "-DGZ=1", "-lz", "-fno-lto", "-DFLTO"] {
            assert!(!hides(text), "{text}");
        }
    }

    /// A look for each name alone, as the look for a path in an output was.
    fn alone(bytes: &[u8], names: &[Vec<u8>]) -> bool {
        names.iter().any(|name| !name.is_empty() && bytes.windows(name.len()).any(|at| at == name.as_slice()))
    }

    /// The look for many names finds what a look for each name alone finds: with names that overlap, one that begins
    /// another, one at the very end of the bytes, an empty one, and one longer than the bytes.
    #[test]
    fn a_look_for_many_names_finds_what_a_look_for_each_finds() {
        fn some(chance: &mut Chance, most: usize) -> Vec<u8> {
            (0..chance.below(most + 1)).map(|_| b"ab/."[chance.below(4)]).collect()
        }
        let mut chance = Chance(7);
        let (mut found, cases) = (0, 20_000);
        for _ in 0..cases {
            let bytes = some(&mut chance, 40);
            let mut names: Vec<Vec<u8>> = (0..chance.below(6)).map(|_| some(&mut chance, 8)).collect();
            if !bytes.is_empty() && chance.below(2) == 0 {
                let start = chance.below(bytes.len());
                let end =
                    if chance.below(3) == 0 { bytes.len() } else { start + 1 + chance.below(bytes.len() - start) };
                names.push(bytes[start..end].to_vec());
            }
            if let Some(name) = names.first().cloned()
                && chance.below(2) == 0
            {
                names.push([name.as_slice(), b"/a"].concat());
            }
            let is_there = alone(&bytes, &names);
            found += usize::from(is_there);
            let shown = |text: &[u8]| String::from_utf8_lossy(text).into_owned();
            let all: Vec<String> = names.iter().map(|name| shown(name)).collect();
            assert_eq!(
                holds_any(&bytes, names.iter().map(Vec::as_slice)).0,
                is_there,
                "{all:?} in {:?}",
                shown(&bytes)
            );
        }
        // Both answers come often enough to say something.
        assert!(found > cases / 5 && found < cases * 4 / 5, "found in {found} of {cases}");
    }

    /// The work of the look grows with the size of the output times the number of first parts of the names, and not times
    /// the number of names: with 560 names, the link of a library of a few hundred megabytes took 24 s.
    #[test]
    fn a_look_for_many_names_goes_through_the_bytes_once_for_each_first_part() {
        let mut bytes = vec![b'x'; 1 << 20];
        // The first part of the names comes often, and none of the names.
        let mut hits = 0;
        for at in (0..bytes.len() - 64).step_by(1000) {
            bytes[at..at + 16].copy_from_slice(b".lake/build/ir/Q");
            hits += 1;
        }
        let names: Vec<String> = (0..500).map(|at| format!(".lake/build/ir/M{at}.c.o.export")).collect();
        let (found, work) = holds_any(&bytes, names.iter().map(String::as_bytes));
        assert!(!found);
        assert!(work <= bytes.len() + hits * 16, "{work} for {} bytes, {hits} times the first part", bytes.len());
        let names: Vec<String> = (0..500).map(|at| format!("D{}/M{at}.c", at % 10)).collect();
        let (found, work) = holds_any(&bytes, names.iter().map(String::as_bytes));
        assert!(!found);
        assert!(work <= 10 * bytes.len(), "{work} for {} bytes and 10 first parts", bytes.len());
        bytes.extend_from_slice(names[499].as_bytes());
        assert!(holds_any(&bytes, names.iter().map(String::as_bytes)).0, "a name at the very end");
    }
}
