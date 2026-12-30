//! The native code of a project, as `lake build` makes it (`Lake.Module.recBuildLeanCToOExport`,
//! `Lake.Module.recBuildDynlib`, `Lake.LeanLib.recBuildShared`): the object of each module of a library whose code Lean
//! loads, the shared library of such a module and of such a library, and which of them the compile of a module loads, in
//! Lake's order (`Lake.computeModuleDeps`).
//!
//! A step's identity holds its command, the toolchain, and what the C compiler or the linker is ([`cc`], a port of
//! `Lake.CcIdentity`). Where that can not be told, the step has no identity, and so it runs each time.

mod cc;
mod reads;

use crate::digests::Digests;
use crate::graph::{Graph, Leads, Node, Start};
use crate::project::{self, Module, Project, sha256};
use crate::toolchain::{Stamp, stamp_of};
use incremental::message::{Answer, Asked, Output, Question};
use incremental::place::Below;
use incremental::world::{Object, content};
use incremental::{Error, Result};
use serde::Deserialize;
use serde_json::json;
use std::cell::RefCell;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Instant;

/// Goes up with each change of what a step's identity holds. At "2" a path of the project or of the toolchain stands in
/// an identity as a path from the one or the other, so that two checkouts share one store. At "3" a step whose
/// arguments name a path that leaves the project, or hide its place in the output, keeps its own place in its identity.
const VERSION: &str = "3";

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
#[derive(Clone, Debug, Default)]
pub struct Linked {
    /// Why it failed: the tool's output.
    pub failed: Option<String>,
    /// Its file, as the engine names it: `c.o.export` or `so`.
    pub outputs: BTreeMap<String, Output>,
    /// What it read beside what its identity holds: the outputs of other units, and the files that its tool listed.
    pub asked: Vec<Asked>,
    /// Why its record does not hold all that it read, where that is so.
    pub missing: Vec<String>,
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

/// The arguments of a step's tool. `out` is where it writes, `src` the directory of the copy of the `.c` that it reads,
/// and `rsp` the file of the link's arguments.
fn command(project: &Project, step: &Step, out: &Path, src: &Path, rsp: &Path) -> Result<Vec<String>> {
    let tools = tools(project)?;
    let lib = &project.libs[step.lib].native;
    Ok(match step.made {
        Made::Object => {
            let c = &step.inputs[0];
            let dir = c.parent().unwrap_or(Path::new(".")).display().to_string();
            let base = c.file_name().unwrap_or_default();
            let mut args = vec!["-c".to_owned(), "-o".to_owned(), out.display().to_string()];
            args.push(src.join(base).display().to_string());
            args.extend(["-iquote".to_owned(), dir.clone(), "-I".to_owned(), tools.include_dir.display().to_string()]);
            args.extend(tools.cc_flags.iter().chain(&lib.weak_leanc_args).chain(&lib.leanc_args).cloned());
            args.push("-DLEAN_EXPORTING".to_owned());
            args.push(format!("-ffile-prefix-map={}={dir}", src.display()));
            args
        }
        Made::ModuleLib | Made::LibraryLib => {
            vec!["-shared".to_owned(), "-o".to_owned(), out.display().to_string(), format!("@{}", rsp.display())]
        }
    })
}

/// The arguments of a link that its response file holds (`mkLeanLinkArgs`).
fn link_args(project: &Project, step: &Step) -> Result<Vec<String>> {
    let tools = tools(project)?;
    let mut args: Vec<String> = step.inputs.iter().map(|file| file.display().to_string()).collect();
    args.extend(project.libs[step.lib].native.link_args.iter().cloned());
    args.extend(["-L".to_owned(), tools.lean_lib_dir.display().to_string()]);
    args.extend(tools.link_flags.iter().cloned());
    Ok(args)
}

/// The text of a response file (`rspContents`): each argument quoted on a line of its own.
fn rsp_text(args: &[String]) -> String {
    let quoted = |arg: &String| {
        arg.chars().fold(String::new(), |mut text, c| {
            if c == '\\' || c == '"' {
                text.push('\\');
            }
            text.push(c);
            text
        })
    };
    args.iter().map(|arg| format!("\"{}\"\n", quoted(arg))).collect()
}

/// What the C compiler or the linker of a step is, and the arguments of a link that its response file holds.
fn tool_of(project: &Project, step: &Step) -> Result<(cc::Identity, Vec<String>)> {
    let tools = tools(project)?;
    let lib = &project.libs[step.lib].native;
    if let Some(why) = &lib.unsupported {
        return Err(Error::new(why.clone()));
    }
    let root = &project.root;
    let (tool, link) = match step.made {
        Made::Object => (cc::compiler(tools, &compile_args(tools, lib), &project.sysroot, root), Vec::new()),
        Made::ModuleLib | Made::LibraryLib => {
            let link = link_args(project, step)?;
            (cc::linker(tools, &link_opts(tools, lib), &project.sysroot, root), link)
        }
    };
    let tool = tool.map_err(|why| Error::new(format!("what the C compiler is can not be told: {why}")))?;
    Ok((tool, link))
}

/// The arguments of an object's compile that its identity holds: all but its input and output files.
fn compile_args(tools: &Tools, lib: &Lib) -> Vec<String> {
    let mut args = vec!["-I".to_owned(), tools.include_dir.display().to_string()];
    args.extend(tools.cc_flags.iter().chain(&lib.weak_leanc_args).chain(&lib.leanc_args).cloned());
    args.push("-DLEAN_EXPORTING".to_owned());
    args
}

/// The arguments of a library's link that the linker's identity holds: all of [`link_args`] but the inputs, after
/// `-shared`.
fn link_opts(tools: &Tools, lib: &Lib) -> Vec<String> {
    let mut opts = vec!["-shared".to_owned()];
    opts.extend(lib.link_args.iter().cloned());
    opts.extend(["-L".to_owned(), tools.lean_lib_dir.display().to_string()]);
    opts.extend(tools.link_flags.iter().cloned());
    opts
}

/// Begins to find what the C compiler and the linker are as soon as lakeside has said what the tools are, beside the making
/// of the graph and of the units: with the arguments of each library whose native code can be made ([`cc::begin`]). A step
/// that asks later waits for that answer. Where no library makes native code, no module loads any, and nothing begins.
pub fn begin_finding_tools(project: &Project) {
    let Some(tools) = &project.native else { return };
    let natives = || project.libs.iter().map(|lib| &lib.native);
    if !natives().any(|native| native.should_precompile || native.precompile_imports) {
        return;
    }
    let (mut compiles, mut links) = (Vec::new(), Vec::new());
    for native in natives().filter(|native| native.unsupported.is_none()) {
        let (args, opts) = (compile_args(tools, native), link_opts(tools, native));
        if !compiles.contains(&args) {
            compiles.push(args);
        }
        if !links.contains(&opts) {
            links.push(opts);
        }
    }
    cc::begin(tools, &compiles, &links, &project.sysroot, &project.root);
}

/// `text` with each path below `place` as a path from `name`. A path ends at the boundary of a name, so `<place>2/x`
/// is not below `place` and stays as it is.
fn below(text: &str, place: &str, name: &str) -> String {
    if place.is_empty() {
        return text.to_owned();
    }
    let (mut out, mut rest) = (String::with_capacity(text.len()), text);
    while let Some(at) = rest.find(place) {
        let after = &rest[at + place.len()..];
        out.push_str(&rest[..at]);
        out.push_str(if after.is_empty() || after.starts_with('/') { name } else { place });
        rest = after;
    }
    out.push_str(rest);
    out
}

/// A text of the identity, with each path below the project's root, or below the toolchain, as a path from it. Two
/// checkouts of one project ask the same question of a step, so that one store serves both: what a step reads is a
/// question of its own ([`reads`]), and the toolchain's files are the question of its digest.
fn without_places(project: &Project, text: &str) -> String {
    let (root, sysroot) = (project.root.display().to_string(), project.sysroot.display().to_string());
    let (first, second) = if root.len() >= sysroot.len() {
        ((root, "<root>"), (sysroot, "<toolchain>"))
    } else {
        ((sysroot, "<toolchain>"), (root, "<root>"))
    };
    below(&below(text, &first.0, first.1), &second.0, second.1)
}

/// Whether a text asks for an output in which the place of the project is no text of it, so that the look for that
/// place ([`incremental::place`]) does not find it and a step with one keeps its own place: what it made in one
/// checkout is no file of another. Two such arguments are known:
///
/// - debug sections that are compressed (`-gz`, `--compress-debug-sections`);
/// - the code of a link in parts (`-flto`, `-flto=…`): the directory of the compile is in the sections of the parts,
///   whether `-g` is given or not. Measured with gcc 14.2.0 on one file in two directories, with one
///   `-frandom-seed`: with `-g` alone the two objects are the same after the place in their plain bytes is put
///   right, and with `-flto` they are not, with `-g` and without it.
fn hides(text: &str) -> bool {
    let hiding = ["-gz", "--compress-debug-sections", "-flto"];
    text.split([',', '=', ' ']).any(|part| hiding.contains(&part))
}

/// The identity of a step, for the question `{"own": ["native", name]}`: its command and the arguments of its link, the
/// environment of its tool, the toolchain, and what the compiler or linker is. Each path of the project or of the
/// toolchain stands in it as a path from the one or the other ([`without_places`]), so that one store serves two
/// checkouts. A path that leaves the project again (`<root>/../shared/x.h`) stands there as it was named, and what a
/// step reads is asked for by the name from the root ([`reads`]), so each checkout answers with its own file. Where an
/// argument hides the project's place in the output ([`hides`]), the identity holds the project's own place and no
/// other checkout takes the step's outputs.
pub fn identity(project: &Project, step: &Step) -> Result<String> {
    let tools = tools(project)?;
    let (tool, link) = tool_of(project, step)?;
    let said = |text: &String| without_places(project, text);
    let command = command(project, step, &step.output, Path::new("<src>"), Path::new("<rsp>"))?;
    let values: Vec<&String> = tools.env.iter().map(|(_, value)| value).collect();
    let bound = command.iter().chain(&link).chain(values).any(|text| hides(text));
    let place = bound.then(|| project.root.display().to_string());
    let command: Vec<String> = command.iter().map(said).collect();
    let link: Vec<String> = link.iter().map(said).collect();
    let env: Vec<(String, String)> = tools.env.iter().map(|(name, value)| (name.clone(), said(value))).collect();
    let made = format!("{:?}", step.made);
    let of = json!([VERSION, step.name, made, command, link, env, project.toolchain_digest, tool.hash, place]);
    Ok(sha256(of.to_string().as_bytes()))
}

/// Why no record of a step can hold all that made its output, where that is so: its C compiler or linker runs a script
/// outside the toolchain ([`cc::script`]). A step whose identity can not be told has none, and runs each time anyway.
pub fn unbound(project: &Project, step: &Step) -> Option<String> {
    told(project, step).ok().flatten()
}

/// What [`unbound`] says, and `Err` where the tools of the step could not be told at all. A caller that holds the answer
/// for the run holds only what was told: a failure that comes of the load of the machine says nothing of the tools, and
/// would else make a step look keepable for the rest of the run.
pub fn told(project: &Project, step: &Step) -> Result<Option<String>> {
    ASKED.fetch_add(1, Ordering::Relaxed);
    let (tool, _) = tool_of(project, step)?;
    Ok(cc::script(&tool.tools, tools(project)?, &project.sysroot))
}

/// How often [`told`] was asked, for a test that holds it against the number of compiles.
static ASKED: AtomicU64 = AtomicU64::new(0);

/// How often this process asked whether a step runs a script ([`told`]). It grows with the number of steps, never with the
/// number of compiles.
pub fn steps_asked() -> u64 {
    ASKED.load(Ordering::Relaxed)
}

/// How many tools this process read the start of, to tell machine code from a script ([`cc::script`]). It grows with the
/// number of files that the C compiler and the linker of the project run, and with how often they are found once more
/// ([`tools_found_again`]), never with the number of steps or of compiles.
pub fn looks_at_tools() -> u64 {
    cc::looks()
}

/// How often this process found once more what the C compiler and the linker are, before it recorded what steps made.
pub fn tools_found_again() -> u64 {
    cc::found_again()
}

/// Why the records of the steps that ended can not be kept, where that is so: a program of a C compiler or linker, or a
/// library that it loads, is not the one whose bytes this process read for the identities ([`cc::replaced`]), or what they
/// are is another thing now ([`cc::is_another`]).
pub fn replaced(project: &Project) -> Option<String> {
    let Some(file) = cc::replaced() else {
        let is_another = project.native.as_ref().is_some_and(|tools| cc::is_another(tools, &project.sysroot));
        return is_another.then(|| {
            "what the C compiler or the linker is, or where it looks, changed while this build ran: a step that ended after \
             that may have run another one than its identity says"
                .to_owned()
        });
    };
    Some(format!(
        "{} changed while this build ran, and a C compiler or linker runs or loads it: a step that ended after that may \
         have run another one than its identity says",
        file.display()
    ))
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

/// Runs a step as Lake does: the tool writes a new file beside its output, which is then renamed over it
/// (`writeNativeOutput`). An object's compile reads a private copy of the `.c`, whose directory the object's names map back
/// to the `.c`'s own (`Internal.compileLeanO`). Where an argument of the library can name a file ([`reads::is_closed`]),
/// the tool also writes the list of the files that it read (`-MD`, `--dependency-file`), which its identity does not
/// hold, and each of them is a question of the step ([`reads`]).
pub fn run(project: &Project, step: &Step) -> Result<Linked> {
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
    let ext = if step.made == Made::Object { "export" } else { "so" };
    let tmp = PathBuf::from(format!("{}.{unique}.tmp.{ext}", step.output.display()));
    let rsp = PathBuf::from(format!("{}.{unique}.tmp.rsp", step.output.display()));
    let dep = PathBuf::from(format!("{}.{unique}.tmp.d", step.output.display()));
    let src = project.libs[step.lib].stages.join(format!("native.{unique}.src"));
    let own = match step.made {
        Made::Object => lib.weak_leanc_args.iter().chain(&lib.leanc_args).cloned().collect::<Vec<_>>(),
        Made::ModuleLib | Made::LibraryLib => lib.link_args.clone(),
    };
    // The toolchain's own flags name files, and its files are in its digest: only what the library adds can name one
    // that no question holds.
    let mut asks = !own.iter().all(|arg| reads::is_closed(arg));
    if let Some(dir) = step.output.parent() {
        std::fs::create_dir_all(dir).map_err(|error| on(dir, error))?;
    }
    let spawn = |args: &[String]| -> Result<std::process::Output> {
        let driver =
            cc::find_program(&tools.cc).ok_or_else(|| Error::new(format!("no program {} is found", tools.cc)))?;
        let mut spawn = Command::new(driver);
        spawn.arg0(&tools.cc).args(args).env_clear().envs(tools.env.iter().map(|(k, v)| (k, v)));
        spawn.current_dir(&project.root).stdin(Stdio::null());
        spawn.output().map_err(|error| Error::new(format!("{}: {error}", tools.cc)))
    };
    let mut missing = Vec::new();
    let ran = (|| -> Result<std::process::Output> {
        match step.made {
            Made::Object => {
                let c = &step.inputs[0];
                let bytes = std::fs::read(c).map_err(|error| on(c, error))?;
                std::fs::create_dir_all(&src).map_err(|error| on(&src, error))?;
                let copy = src.join(c.file_name().unwrap_or_default());
                std::fs::write(&copy, bytes).map_err(|error| on(&copy, error))?;
            }
            Made::ModuleLib | Made::LibraryLib => {
                std::fs::write(&rsp, rsp_text(&link_args(project, step)?)).map_err(|error| on(&rsp, error))?;
            }
        }
        // The list goes after all that the identity holds, and changes no byte of the output.
        let args = command(project, step, &tmp, &src, &rsp)?;
        let mut listing = args.clone();
        match step.made {
            Made::Object => listing.extend(["-MD", "-MF", &dep.display().to_string(), "-MT", "x"].map(str::to_owned)),
            Made::ModuleLib | Made::LibraryLib => listing.push(format!("-Wl,--dependency-file={}", dep.display())),
        }
        if !asks {
            return spawn(&args);
        }
        let output = spawn(&listing)?;
        let refused = String::from_utf8_lossy(&output.stderr).contains("dependency-file");
        if output.status.success() || !refused || step.made == Made::Object {
            return Ok(output);
        }
        // A linker that can not write the list
        asks = false;
        missing
            .push(format!("its linker can not list what it read: {}", String::from_utf8_lossy(&output.stderr).trim()));
        spawn(&args)
    })();
    let _ = std::fs::remove_dir_all(&src);
    let _ = std::fs::remove_file(&rsp);
    let listed = asks.then(|| std::fs::read_to_string(&dep).ok()).flatten();
    let _ = std::fs::remove_file(&dep);
    let output = match ran {
        Ok(output) => output,
        Err(error) => {
            let _ = std::fs::remove_file(&tmp);
            return Err(error);
        }
    };
    if !output.status.success() {
        let _ = std::fs::remove_file(&tmp);
        let text = String::from_utf8_lossy(&output.stderr).trim().to_owned();
        let failed = format!("{} exited with {}: {text}", tools.cc, output.status);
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
    let mut asked: Vec<Asked> = inputs.into_iter().map(Input::asked).collect();
    if asks {
        match listed.map(|text| reads::depfile(&text)).filter(|listed| !listed.is_empty()) {
            None => missing.push(format!("{} wrote no list of the files that it read", tools.cc)),
            Some(listed) => {
                let root = &project.root;
                let listed: Vec<reads::Named> = listed.iter().map(|path| reads::named(root, path)).collect();
                match listed_asks(project, tools, step, &src, &own, &listed) {
                    Ok((more, why)) => {
                        asked.extend(more);
                        missing.extend(why);
                    }
                    Err(why) => missing.push(why),
                }
                let is_toolchain = |path: &Path| cc::is_under(path, &project.sysroot);
                for (arg, file) in reads::named_files(root, &own) {
                    if !is_toolchain(&file) && !listed.iter().any(|one| one.path == file) {
                        let tool = if step.made == Made::Object { "the C compiler" } else { "the linker" };
                        missing.push(format!(
                            "`{arg}` names {}, which {tool} does not list among what it read",
                            file.display()
                        ));
                    }
                }
            }
        }
    }
    Ok(Linked { failed: None, outputs, asked, missing, took_ms: took(start) })
}

/// The questions of what a step read, from the list that its tool wrote ([`reads`]), and why that list leaves something
/// with no question.
fn listed_asks(
    project: &Project,
    tools: &Tools,
    step: &Step,
    src: &Path,
    own: &[String],
    listed: &[reads::Named],
) -> std::result::Result<(Vec<Asked>, Vec<String>), String> {
    let root = &project.root;
    let is_toolchain = |path: &Path| cc::is_under(path, &project.sysroot);
    let inputs: Vec<PathBuf> = step.inputs.iter().map(|input| reads::lexical(root, input)).collect();
    // Where the units of this build write: no question of the engine says what is there.
    let made: Vec<PathBuf> = project.places.iter().map(|(_, rel)| reads::lexical(root, Path::new(rel))).collect();
    if step.made != Made::Object {
        return Ok(reads::link_asked(root, &is_toolchain, &inputs, &made, own, listed));
    }
    let lib = &project.libs[step.lib].native;
    let (dirs, gone) = cc::search_list(tools, &compile_args(tools, lib), &project.sysroot, root)
        .map_err(|why| format!("where the C compiler looks for headers can not be told: {why}"))?;
    let named = |dirs: Vec<PathBuf>| dirs.iter().map(|dir| reads::named_path(root, dir)).collect::<Vec<_>>();
    let (dirs, gone) = (named(dirs), named(gone));
    let hashed: Vec<&PathBuf> =
        dirs.iter().filter(|dir| cc::is_hashed(&dir.path, &project.sysroot, root)).map(|dir| &dir.path).collect();
    let is_hashed = |path: &Path| hashed.iter().any(|dir| path.starts_with(dir));
    // `-iquote` names the directory of the `.c`, which a `#include "…"` looks at first
    let quote = inputs[0].parent().map(Path::to_path_buf).unwrap_or_else(|| root.clone());
    let compile = reads::Compile {
        root,
        is_toolchain: &is_toolchain,
        hashed: &is_hashed,
        staged: &[reads::lexical(root, src), inputs[0].clone()],
        dirs: &dirs,
        gone: &gone,
        includers: &[reads::named_path(root, root), reads::named_path(root, &quote)],
        made: &made,
    };
    Ok(compile.asked(listed))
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

    /// A path stands as one from the project only where the name ends there: `/w/a2` is not below `/w/a`.
    #[test]
    fn a_path_below_the_root_ends_at_the_name() {
        assert_eq!(below("/w/a/x.c", "/w/a", "<root>"), "<root>/x.c");
        assert_eq!(below("/w/a", "/w/a", "<root>"), "<root>");
        assert_eq!(below("-I/w/a/native", "/w/a", "<root>"), "-I<root>/native");
        assert_eq!(below("/w/a2/x.c", "/w/a", "<root>"), "/w/a2/x.c");
        assert_eq!(below("/w/a2/x.c", "/w/a2", "<root>"), "<root>/x.c");
        assert_eq!(below("-L/w/a/n:/w/a2/n", "/w/a", "<root>"), "-L<root>/n:/w/a2/n");
        assert_eq!(below("/w/a/x.c", "", "<root>"), "/w/a/x.c");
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
}
