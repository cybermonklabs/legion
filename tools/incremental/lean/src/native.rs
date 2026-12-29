//! The native code of a project, as `lake build` makes it (`Lake.Module.recBuildLeanCToOExport`,
//! `Lake.Module.recBuildDynlib`, `Lake.LeanLib.recBuildShared`): the object of each module of a library whose code Lean
//! loads, the shared library of such a module and of such a library, and which of them the compile of a module loads, in
//! Lake's order (`Lake.computeModuleDeps`).
//!
//! A step's identity holds its command, the toolchain, and what the C compiler or the linker is ([`cc`], a port of
//! `Lake.CcIdentity`). Where that can not be told, the step has no identity, and so it runs each time.

mod cc;

use crate::graph::{Graph, Node};
use crate::project::{Header, Project, sha256};
use incremental::message::{Asked, Output, Question};
use incremental::place::Below;
use incremental::{Error, Result};
use serde::Deserialize;
use serde_json::json;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::Instant;

/// Goes up with each change of what a step's identity holds.
const VERSION: &str = "1";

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
    /// What it read beside what its identity holds: the outputs of other units.
    pub asked: Vec<Asked>,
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

/// The project and its graph, as the steps see them.
struct View<'a> {
    project: &'a Project,
    graph: &'a Graph,
}

impl<'a> View<'a> {
    fn lib(&self, node: usize) -> Option<usize> {
        self.graph.nodes[node].module.map(|module| self.project.modules[module].lib)
    }

    fn native(&self, lib: usize) -> &'a Lib {
        &self.project.libs[lib].native
    }

    /// The imports of a module that are modules of the project, each once, in the order of its header (`Module.imports`).
    fn imports(&self, node: usize) -> Vec<usize> {
        let mut seen = HashSet::new();
        let edges = self.graph.nodes[node].imports.iter().map(|edge| edge.node);
        edges.filter(|other| self.graph.nodes[*other].module.is_some() && seen.insert(*other)).collect()
    }

    /// The transitive imports of a module that are modules of the project, each where it is first reached
    /// (`importClosureStep`): each module after its own imports. With `only`, those for which it holds.
    fn closure(&self, node: usize, only: &dyn Fn(usize) -> bool) -> Vec<usize> {
        fn go(view: &View, at: usize, seen: &mut HashSet<usize>, out: &mut Vec<usize>, only: &dyn Fn(usize) -> bool) {
            for other in view.imports(at) {
                if seen.insert(other) {
                    go(view, other, seen, out, only);
                    if only(other) {
                        out.push(other);
                    }
                }
            }
        }
        let mut out = Vec::new();
        go(self, node, &mut HashSet::new(), &mut out, only);
        out
    }

    /// The modules of a library (`LeanLib.recCollectLocalModules`, `localModules`): from each root, its imports in the
    /// library, each after its own.
    fn modules(&self, lib: usize) -> std::result::Result<Vec<usize>, String> {
        fn go(view: &View, lib: usize, at: usize, seen: &mut HashSet<usize>, out: &mut Vec<usize>) {
            if !seen.insert(at) {
                return;
            }
            for other in view.imports(at) {
                if view.lib(other) == Some(lib) {
                    go(view, lib, other, seen, out);
                }
            }
            out.push(at);
        }
        let (mut seen, mut out) = (HashSet::new(), Vec::new());
        for root in &self.native(lib).roots {
            let node = self.graph.node(root).filter(|node| self.graph.nodes[*node].module.is_some());
            let node = node.ok_or_else(|| format!("the build does not have {root}, a module of the library"))?;
            go(self, lib, node, &mut seen, &mut out);
        }
        Ok(out)
    }

    /// Through which libraries a module of `own` loads the code of `imports` (`Lake.importLibs`).
    fn import_libs(&self, own: Option<usize>, imports: &[usize], modules: bool, all: bool) -> Vec<Kind> {
        let name = |lib: usize| self.project.libs[lib].name.as_str();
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
        match kind {
            Kind::Module(node) => Ok(self.import_libs(self.lib(node), &self.imports(node), true, true)),
            Kind::Library(lib) => {
                let mut seen: HashSet<usize> = HashSet::new();
                let mut reached = Vec::new();
                for module in self.modules(lib)? {
                    reached.extend(self.closure(module, &|_| true).into_iter().filter(|node| seen.insert(*node)));
                }
                let name = |lib: usize| self.project.libs[lib].name.clone();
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
            Kind::Library(lib) => format!("{}:shared", self.project.libs[lib].name),
        }
    }

    /// The name by which Lake orders the library (`Dynlib.name`), its file, and whether it is a plugin.
    fn file(&self, kind: Kind) -> (String, PathBuf, bool) {
        match kind {
            Kind::Module(node) => {
                let module = &self.project.modules[self.graph.nodes[node].module.expect("a module of the project")];
                let file = self.project.lib(module).lib_dir.join(format!("{}.so", module.dynlib));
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
        let libs = self.import_libs(Some(lib), &imports, native.precompile_modules, native.precompile_imports);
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
                let name = &self.project.libs[lib].name;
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
pub(crate) fn plan(project: &Project, graph: &Graph, node: usize) -> std::result::Result<Vec<Load>, String> {
    View { project, graph }.plan(node)
}

/// What the compile of the module `node` loads, in Lake's order. The compile of the module needs these steps. Where that
/// is not known, it is nothing, and the compile fails with the reason ([`crate::compile`]).
pub fn loads(project: &Project, graph: &Graph, node: usize) -> Vec<Load> {
    plan(project, graph, node).unwrap_or_default()
}

/// The files of a module's object: its `.c`, and the object.
fn object_files(project: &Project, module: usize) -> (PathBuf, PathBuf) {
    let module = &project.modules[module];
    let base = project.lib(module).ir_dir.join(&module.path).display().to_string();
    (PathBuf::from(format!("{base}.c")), PathBuf::from(format!("{base}.c.o.export")))
}

/// Every native step that a build of the graph has, each after those it needs.
pub fn steps(project: &Project, graph: &Graph) -> Result<Vec<Step>> {
    let view = View { project, graph };
    let mut open: Vec<Kind> = Vec::new();
    for node in (0..graph.nodes.len()).filter(|node| graph.nodes[*node].module.is_some()) {
        if let Ok(loads) = view.plan(node) {
            let kinds = loads.iter().filter_map(|load| {
                let (name, kind) = load.step.rsplit_once(':')?;
                match kind {
                    "dynlib" => graph.node(name).map(Kind::Module),
                    _ => project.libs.iter().position(|lib| lib.name == name).map(Kind::Library),
                }
            });
            open.extend(kinds);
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
            Kind::Library(lib) => (lib, None, Made::LibraryLib, view.modules(lib).map_err(Error::new)?),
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
pub(crate) fn more_targets(project: &Project, nodes: &[Node], found: &[Option<Header>]) -> Vec<usize> {
    let modules: Vec<(usize, Vec<usize>)> = nodes
        .iter()
        .zip(found)
        .filter_map(|(node, header)| {
            let imports = header.as_ref()?.imports.iter().filter_map(|import| project.module(&import.module));
            Some((node.module?, imports.collect()))
        })
        .collect();
    let index: HashMap<usize, usize> = modules.iter().enumerate().map(|(at, (module, _))| (*module, at)).collect();
    let lib = |module: usize| project.modules[module].lib;
    // For each module, the libraries of its transitive imports: all of them, and those that precompile
    let mut memo: Vec<Option<(HashSet<usize>, HashSet<usize>)>> = vec![None; modules.len()];
    fn reach(
        at: usize,
        modules: &[(usize, Vec<usize>)],
        index: &HashMap<usize, usize>,
        memo: &mut Vec<Option<(HashSet<usize>, HashSet<usize>)>>,
        project: &Project,
    ) -> (HashSet<usize>, HashSet<usize>) {
        if let Some(known) = &memo[at] {
            return known.clone();
        }
        let (mut all, mut precompiled) = (HashSet::new(), HashSet::new());
        for import in &modules[at].1 {
            let other = project.modules[*import].lib;
            all.insert(other);
            if project.libs[other].native.should_precompile {
                precompiled.insert(other);
            }
            if let Some(next) = index.get(import) {
                let (a, p) = reach(*next, modules, index, memo, project);
                all.extend(a);
                precompiled.extend(p);
            }
        }
        memo[at] = Some((all.clone(), precompiled.clone()));
        (all, precompiled)
    }
    let mut shared: HashSet<usize> = HashSet::new();
    loop {
        let before = shared.len();
        for at in 0..modules.len() {
            let own = lib(modules[at].0);
            let (all, precompiled) = reach(at, &modules, &index, &mut memo, project);
            let wanted =
                if project.libs[own].native.precompile_imports || shared.contains(&own) { all } else { precompiled };
            shared.extend(wanted.into_iter().filter(|other| *other != own));
        }
        if shared.len() == before {
            break;
        }
    }
    let mut more: Vec<usize> = shared
        .into_iter()
        .flat_map(|lib| project.libs[lib].native.roots.iter().filter_map(|root| project.module(root)))
        .collect();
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

/// The identity of a step, for the question `{"own": ["native", name]}`: its command and the arguments of its link, the
/// environment of its tool, the toolchain, and what the compiler or linker is.
pub fn identity(project: &Project, step: &Step) -> Result<String> {
    let tools = tools(project)?;
    let lib = &project.libs[step.lib].native;
    if let Some(why) = &lib.unsupported {
        return Err(Error::new(why.clone()));
    }
    let root = &project.root;
    let (tool, link) = match step.made {
        Made::Object => {
            let mut args = vec!["-I".to_owned(), tools.include_dir.display().to_string()];
            args.extend(tools.cc_flags.iter().chain(&lib.weak_leanc_args).chain(&lib.leanc_args).cloned());
            args.push("-DLEAN_EXPORTING".to_owned());
            (cc::compiler(tools, &args, &project.sysroot, root), Vec::new())
        }
        Made::ModuleLib | Made::LibraryLib => {
            let mut opts = vec!["-shared".to_owned()];
            let link = link_args(project, step)?;
            opts.extend(link.iter().skip(step.inputs.len()).cloned());
            (cc::linker(tools, &opts, &project.sysroot, root), link)
        }
    };
    let tool = tool.map_err(|why| Error::new(format!("what the C compiler is can not be told: {why}")))?;
    let command = command(project, step, &step.output, Path::new("<src>"), Path::new("<rsp>"))?;
    let made = format!("{:?}", step.made);
    let of = json!([VERSION, step.name, made, command, link, tools.env, project.toolchain_digest, tool]);
    Ok(sha256(of.to_string().as_bytes()))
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
/// to the `.c`'s own (`Internal.compileLeanO`).
pub fn run(project: &Project, step: &Step) -> Result<Linked> {
    let start = Instant::now();
    let tools = tools(project)?;
    let took = |start: Instant| u64::try_from(start.elapsed().as_millis()).unwrap_or(u64::MAX);
    if let Some(why) = &project.libs[step.lib].native.unsupported {
        return Ok(Linked { failed: Some(why.clone()), took_ms: took(start), ..Linked::default() });
    }
    let count = RUNS.fetch_add(1, Ordering::Relaxed);
    let unique = format!("{}.{count}", std::process::id());
    let ext = if step.made == Made::Object { "export" } else { "so" };
    let tmp = PathBuf::from(format!("{}.{unique}.tmp.{ext}", step.output.display()));
    let rsp = PathBuf::from(format!("{}.{unique}.tmp.rsp", step.output.display()));
    let src = project.libs[step.lib].stages.join(format!("native.{unique}.src"));
    if let Some(dir) = step.output.parent() {
        std::fs::create_dir_all(dir).map_err(|error| on(dir, error))?;
    }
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
        let args = command(project, step, &tmp, &src, &rsp)?;
        let driver =
            cc::find_program(&tools.cc).ok_or_else(|| Error::new(format!("no program {} is found", tools.cc)))?;
        let mut spawn = Command::new(driver);
        spawn.arg0(&tools.cc).args(&args).env_clear().envs(tools.env.iter().map(|(k, v)| (k, v)));
        spawn.current_dir(&project.root).stdin(Stdio::null());
        spawn.output().map_err(|error| Error::new(format!("{}: {error}", tools.cc)))
    })();
    let _ = std::fs::remove_dir_all(&src);
    let _ = std::fs::remove_file(&rsp);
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
    let asked = step
        .needs
        .iter()
        .filter_map(|need| match step.made {
            Made::Object => Some(Question::Output(need.clone(), "c".to_owned())),
            _ => need.ends_with(":c.o").then(|| Question::Output(need.clone(), "c.o.export".to_owned())),
        })
        .map(Asked::Alone)
        .collect();
    Ok(Linked { failed: None, outputs, asked, took_ms: took(start) })
}
