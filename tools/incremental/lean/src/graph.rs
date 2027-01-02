//! The modules that a build needs, each with its imports.

use crate::hold;
use crate::project::{Header, Import, Lib, Project, import_of, sha256, text_of};
use incremental::{Error, Result};
use memchr::memmem;
use std::collections::HashMap;
use std::fmt::Write as _;
use std::path::{Path, PathBuf};
use std::sync::OnceLock;

/// The option with which Lean reports each read of a clock.
const STRICT: &str = "usage.strict";

/// The format of the file of headers.
const HEADERS: &str = "leanplug headers 1";

/// An import of a module that was found.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Edge {
    /// The module, by its place in [`Graph::nodes`].
    pub node: usize,
    /// `import all`.
    pub all: bool,
    /// `public import`.
    pub public: bool,
    /// `meta import`.
    pub meta: bool,
}

/// Why no compile of a module can begin.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Stops {
    /// Its header can not be read, and why.
    Header(String),
    /// It imports modules that a library takes for its own, and that have no file.
    Lost(Vec<String>),
    /// It imports a module that is nowhere.
    Nobody(String),
    /// It imports itself by way of these modules, the first one at the end again.
    Circle(Vec<String>),
}

/// A module.
#[derive(Clone, Debug, Default)]
pub struct Node {
    /// Its name.
    pub name: String,
    /// Its place in [`Project::modules`], or none for a module of the toolchain.
    pub module: Option<usize>,
    /// Whether it has the `module` header.
    pub is_module: bool,
    /// Its imports in the order of the source, with those that Lean adds.
    pub imports: Vec<Edge>,
    /// The SHA-256 of the source from which these are. Empty for a module of the toolchain.
    pub sha256: String,
    /// Whether its compile may have the option `usage.strict` (`Lake.Usage.mayBeStrict`).
    pub is_strict: bool,
    /// The size of that source.
    pub size: u64,
    /// Why it can not be compiled, such as an import that is not there.
    pub problem: Option<String>,
    /// The same for who says it as Lake does ([`crate::front`]).
    pub stops: Option<Stops>,
}

/// The modules that a build needs.
pub struct Graph {
    /// The modules of the project, and then all of the toolchain.
    pub nodes: Vec<Node>,
    /// The places of all, each after those that it imports.
    pub order: Vec<usize>,
    names: HashMap<String, usize>,
    /// What the compile of each loads, once somebody asked.
    pub(crate) loads: OnceLock<crate::native::Loads>,
    /// What the setups of all compiles share, once there was one ([`crate::compile::Entries::of`]).
    pub(crate) entries: OnceLock<std::sync::Arc<crate::compile::Entries>>,
    /// The file of what the starts of the sources say, and its new text, where it has to be written ([`Graph::keep_headers`]).
    unwritten: Option<(PathBuf, String)>,
    /// What is below each module, once somebody asked. The imports of a run do not change, so it is worked out once; a
    /// graph that is read anew has its own.
    reach: OnceLock<crate::reach::Reach>,
}

/// Where an import leads.
#[derive(Clone, Debug)]
enum To {
    /// To a module of the project, by its place in [`Project::modules`].
    Project(usize),
    /// To a module of the toolchain, by its place in [`Project::toolchain`].
    Toolchain(usize),
    /// Neither has this module.
    Nobody(String),
}

/// An import of a source. Its name is looked up once.
pub(crate) struct Leads {
    to: To,
    all: bool,
    public: bool,
    meta: bool,
}

impl Leads {
    /// The module of the project to which it leads, by its place in [`Project::modules`].
    pub(crate) fn of_project(&self) -> Option<usize> {
        if let To::Project(module) = self.to { Some(module) } else { None }
    }

    fn edge(&self, node: usize) -> Edge {
        Edge { node, all: self.all, public: self.public, meta: self.meta }
    }
}

/// What the start of a source says.
pub(crate) struct Start {
    sha256: String,
    size: u64,
    is_module: bool,
    pub(crate) imports: Vec<Leads>,
}

/// The names that an import can have.
struct Names<'p> {
    project: &'p Project,
    /// Of several modules of the toolchain with one name the first counts.
    toolchain: HashMap<&'p str, usize>,
}

impl<'p> Names<'p> {
    fn of(project: &'p Project) -> Self {
        let mut toolchain = HashMap::with_capacity(project.toolchain.len());
        for (at, module) in project.toolchain.iter().enumerate() {
            toolchain.entry(module.name.as_str()).or_insert(at);
        }
        Self { project, toolchain }
    }

    /// A module of the project is found before one of the toolchain.
    fn leads(&self, import: Import) -> Leads {
        let to = match self.project.module(&import.module) {
            Some(module) => To::Project(module),
            None => match self.toolchain.get(import.module.as_str()) {
                Some(module) => To::Toolchain(*module),
                None => To::Nobody(import.module),
            },
        };
        Leads { to, all: import.all, public: import.public, meta: import.meta }
    }

    fn start(&self, header: Header) -> Start {
        let imports = header.imports.into_iter().map(|import| self.leads(import)).collect();
        Start { sha256: header.sha256, size: header.size, is_module: header.is_module, imports }
    }

    /// A node for each module that the targets of the project need, and what its source starts with, where that can be read.
    /// `read` says it of several modules at once.
    fn reached(
        &self,
        mut read: impl FnMut(&[usize]) -> Result<Vec<std::result::Result<Header, String>>>,
    ) -> Result<(Vec<Node>, Vec<Option<Start>>)> {
        let project = self.project;
        let (mut nodes, mut starts) = (Vec::new(), Vec::new());
        let mut is_met = vec![false; project.modules.len()];
        let mut open: Vec<usize> = Vec::new();
        for target in &project.targets {
            let module = project.module(target).ok_or_else(|| Error::new(format!("there is no module {target}")))?;
            if !std::mem::replace(&mut is_met[module], true) {
                open.push(module);
            }
        }
        while !open.is_empty() {
            let headers = read(&open)?;
            for (module, header) in std::mem::take(&mut open).into_iter().zip(headers) {
                let (problem, start) = match header {
                    Ok(header) => (None, Some(self.start(header))),
                    Err(problem) => (Some(problem), None),
                };
                let others = start.iter().flat_map(|start| &start.imports).filter_map(Leads::of_project);
                open.extend(others.filter(|other| !std::mem::replace(&mut is_met[*other], true)));
                let name = project.modules[module].name.clone();
                let stops = problem.clone().map(Stops::Header);
                nodes.push(Node { name, module: Some(module), problem, stops, ..Node::default() });
                starts.push(start);
            }
            if open.is_empty() {
                // A library whose shared library the build makes is built whole (`LeanLib.recBuildShared`): its roots are
                // targets too.
                let more = crate::native::more_targets(project, &nodes, &starts);
                open.extend(more.into_iter().filter(|module| !std::mem::replace(&mut is_met[*module], true)));
            }
        }
        Ok((nodes, starts))
    }

    /// These nodes with what their sources start with, and behind them those of the toolchain. `has_strict` says whether the
    /// source of a module, by its digest, may name the option [`STRICT`].
    fn joined(
        &self,
        mut nodes: Vec<Node>,
        starts: Vec<Option<Start>>,
        has_strict: impl Fn(usize, &str) -> bool,
    ) -> Result<Vec<Node>> {
        let project = self.project;
        let first = nodes.len();
        let mut place = vec![None; project.modules.len()];
        for (at, node) in nodes.iter().enumerate() {
            node.module.into_iter().for_each(|module| place[module] = Some(at));
        }
        let is_claimed = |name: &str| project.claims.iter().any(|claim| claim.has(name));
        // Of each module of the toolchain, once an import asked.
        let mut is_claimed_too: Vec<Option<bool>> = vec![None; project.toolchain.len()];
        let names_strict = |lib: &Lib| {
            lib.lean_args.iter().any(|arg| arg.contains(STRICT)) || lib.options.to_string().contains(STRICT)
        };
        let names_strict: Vec<bool> = project.libs.iter().map(names_strict).collect();
        for (node, start) in nodes.iter_mut().zip(starts) {
            let Some(start) = start else { continue };
            (node.is_module, node.sha256, node.size) = (start.is_module, start.sha256, start.size);
            // Lake looks for a module that a library takes for its own there alone.
            let lost = start.imports.iter().filter_map(|import| match &import.to {
                To::Project(_) => None,
                To::Toolchain(at) => {
                    let name = &project.toolchain[*at].name;
                    is_claimed_too[*at].get_or_insert_with(|| is_claimed(name)).then_some(name)
                }
                To::Nobody(name) => is_claimed(name).then_some(name),
            });
            let lost: Vec<String> = lost.cloned().collect();
            if let Some(name) = lost.first() {
                node.problem = Some(format!("a library has the module {name}, and its file is not there"));
                node.stops = Some(Stops::Lost(lost));
                continue;
            }
            let edge = |import: &Leads| match &import.to {
                To::Project(module) => Ok(import.edge(place[*module].expect("each module that one imports was met"))),
                To::Toolchain(at) => Ok(import.edge(first + at)),
                To::Nobody(name) => Err(format!("unknown module prefix or module: {name}")),
            };
            // Lake takes such an import only where each of the packages gives the same, and each compiles it with its own name.
            let several = start.imports.iter().filter_map(Leads::of_project).find(|at| project.modules[*at].several);
            match start.imports.iter().map(edge).collect() {
                Ok(edges) => {
                    node.imports = edges;
                    node.problem = several.map(|module| {
                        let name = &project.modules[module].name;
                        let why = "multiple packages provide distinct definitions";
                        format!("could not disambiguate the module `{name}`; {why}")
                    });
                }
                Err(problem) => {
                    let nobody = start.imports.iter().find_map(|import| match &import.to {
                        To::Nobody(name) => Some(name.clone()),
                        _ => None,
                    });
                    (node.problem, node.stops) = (Some(problem), nobody.map(Stops::Nobody));
                }
            }
            let module = node.module.expect("only such a node has a source");
            node.is_strict = names_strict[project.modules[module].lib] || has_strict(module, &node.sha256);
        }
        for module in &project.toolchain {
            let edge = |import: &Import| {
                // The toolchain was built without the project.
                let is_other = project.module(&import.module).is_some_and(|module| place[module].is_some());
                let to = self.toolchain.get(import.module.as_str()).filter(|_| !is_other)?;
                Some(Edge { node: first + to, all: import.all, public: import.public, meta: import.meta })
            };
            let imports = module.imports.iter().map(edge).collect::<Option<_>>().ok_or_else(|| {
                let (name, why) = (&module.name, "is not there, or which the project has too");
                Error::new(format!("the toolchain's module {name} imports one that {why}"))
            })?;
            nodes.push(Node { name: module.name.clone(), is_module: module.is_module, imports, ..Node::default() });
        }
        Ok(nodes)
    }
}

/// What the starts of sources say, by the SHA-256 of the source, kept in a file.
struct Headers<'t> {
    /// The line of each source that the file has.
    lines: HashMap<&'t str, &'t str>,
    /// What Lean read in this run, as such lines.
    new: HashMap<String, String>,
}

impl<'t> Headers<'t> {
    /// Another compiler can read a source in another way.
    fn file(cache: &Path, project: &Project) -> PathBuf {
        cache.join(format!("headers-{}", project.compiler_digest))
    }

    fn of(text: &'t str) -> Self {
        Self { lines: Self::lines(text).unwrap_or_default(), new: HashMap::new() }
    }

    fn lines(text: &'t str) -> Option<HashMap<&'t str, &'t str>> {
        let (first, rest) = text.split_once('\n')?;
        if first != format!("{HEADERS} {}", sha256(rest.as_bytes())) {
            return None;
        }
        rest.lines().map(|line| Some((line.split_once('\t')?.0, line))).collect()
    }

    /// What the file or Lean says of the source with this digest.
    fn get(&self, sha256: &str) -> Option<Header> {
        let line = self.new.get(sha256).map(String::as_str).or_else(|| self.lines.get(sha256).copied())?;
        let mut parts = line.split('\t');
        let sha256 = parts.next()?.to_owned();
        let (size, is_module) = (parts.next()?.parse().ok()?, parts.next()? == "1");
        Some(Header { sha256, size, is_module, imports: parts.map(import_of).collect::<Option<_>>()? })
    }

    fn insert(&mut self, header: &Header) {
        let mut line = format!("{}\t{}\t{}", header.sha256, header.size, u8::from(header.is_module));
        for import in &header.imports {
            let _ = write!(line, "\t{}", text_of(import));
        }
        self.new.insert(header.sha256.clone(), line);
    }

    /// The new text of the file, with those of these sources. `None` where the file can stay.
    fn text(&self, mut used: Vec<&str>) -> Option<String> {
        if self.new.is_empty() && self.lines.len() < used.len() * 2 {
            return None;
        }
        used.sort_unstable();
        used.dedup();
        let mut text = String::new();
        for sha256 in used {
            let line = self.new.get(sha256).map(String::as_str).or_else(|| self.lines.get(sha256).copied());
            line.into_iter().for_each(|line| text.extend([line, "\n"]));
        }
        Some(format!("{HEADERS} {}\n{text}", sha256(text.as_bytes())))
    }
}

/// `work` for each number below `count`, on several threads, in their order.
pub fn side_by_side<T: Send>(count: usize, work: impl Fn(usize) -> T + Sync) -> Vec<T> {
    if count <= 16 {
        return (0..count).map(work).collect();
    }
    let threads = std::thread::available_parallelism().map_or(1, usize::from).min(8);
    let size = count.div_ceil(threads).max(64);
    let part = |from: usize| (from..(from + size).min(count)).map(&work).collect::<Vec<T>>();
    let part = &part;
    std::thread::scope(|scope| {
        let begin = |from| (from, std::thread::Builder::new().spawn_scoped(scope, move || part(from)));
        let parts: Vec<_> = (0..count).step_by(size).map(begin).collect();
        // Where the system gives no more threads, this one does that part itself.
        let made = |(from, thread): (_, std::io::Result<std::thread::ScopedJoinHandle<_>>)| {
            thread.map_or_else(|_| part(from), |one| one.join().expect("no thread panics"))
        };
        parts.into_iter().flat_map(made).collect()
    })
}

impl Graph {
    fn named(nodes: Vec<Node>, names: HashMap<String, usize>) -> Self {
        let (loads, entries, reach) = (OnceLock::new(), OnceLock::new(), OnceLock::new());
        Self { nodes, order: Vec::new(), names, loads, entries, unwritten: None, reach }
    }

    /// What is below each module. The first one to ask works it out for all.
    pub(crate) fn reach(&self) -> &crate::reach::Reach {
        self.reach.get_or_init(|| crate::reach::Reach::of(&self.nodes, &self.order))
    }

    /// Writes what the starts of the sources say. Without the file, Lean reads them again. It is put in place at once: where
    /// that fails, or a run is broken off there, the one from before stays.
    pub fn keep_headers(&self) {
        let Some((file, text)) = &self.unwritten else { return };
        let new = file.with_extension(format!("{}.new", std::process::id()));
        let written = std::fs::write(&new, text);
        hold::at("headers are written");
        if written.and_then(|()| std::fs::rename(&new, file)).is_err() {
            let _ = std::fs::remove_file(&new);
        }
    }

    /// Finds all modules that the targets of the project need. What the starts of the sources say is kept below `cache`, once
    /// somebody calls [`Graph::keep_headers`].
    pub fn find(project: &Project, cache: &Path) -> Result<Self> {
        Self::find_as(project, cache, false)
    }

    /// The same, where modules that import each other are no reason to build none: one of them can not compile then.
    pub fn find_beside_circles(project: &Project, cache: &Path) -> Result<Self> {
        Self::find_as(project, cache, true)
    }

    fn find_as(project: &Project, cache: &Path, goes_on: bool) -> Result<Self> {
        let look = |at: usize| {
            let bytes = std::fs::read(&project.modules[at].source).ok()?;
            Some((sha256(&bytes), memmem::find(&bytes, STRICT.as_bytes()).is_some()))
        };
        let looks = side_by_side(project.modules.len(), look);
        let file = Headers::file(cache, project);
        let text = std::fs::read_to_string(&file).unwrap_or_default();
        let (mut headers, names) = (Headers::of(&text), Names::of(project));
        let (nodes, starts) = names.reached(|modules| {
            let known = |module: &usize| looks[*module].as_ref().and_then(|(sha, _)| headers.get(sha));
            let mut all: Vec<std::result::Result<Header, String>> =
                modules.iter().map(|module| known(module).ok_or_else(String::new)).collect();
            let new: Vec<usize> = (0..all.len()).filter(|at| all[*at].is_err()).collect();
            // Lean reads all new sources at once.
            let sources: Vec<&Path> = new.iter().map(|at| project.modules[modules[*at]].source.as_path()).collect();
            for (at, header) in new.into_iter().zip(project.headers(&sources)?) {
                // What Lean read can be of a later moment than the digest here. Then the module has what Lean read.
                header.iter().for_each(|header| headers.insert(header));
                all[at] = header;
            }
            Ok(all)
        })?;
        let used = starts.iter().flatten().map(|start| start.sha256.as_str()).collect();
        let unwritten = headers.text(used).map(|text| (file, text));
        // Another text than the one that was looked at can name it.
        let has_strict = |module: usize, sha: &str| !matches!(&looks[module], Some((of, false)) if of == sha);
        let nodes = names.joined(nodes, starts, has_strict)?;
        let mut places: HashMap<String, usize> = HashMap::with_capacity(nodes.len());
        for (at, node) in nodes.iter().enumerate() {
            // A module of the project is found before one of the toolchain.
            places.entry(node.name.clone()).or_insert(at);
        }
        let mut graph = Self::named(nodes, places);
        graph.unwritten = unwritten;
        graph.order = loop {
            let circle = match graph.in_order() {
                Ok(order) => break order,
                Err(circle) => circle,
            };
            let names: Vec<String> = circle.iter().map(|at| graph.nodes[*at].name.clone()).collect();
            let why = format!("these modules import each other: {}", names.join(", "));
            if !goes_on {
                return Err(Error::new(why));
            }
            let first = &mut graph.nodes[circle[0]];
            (first.problem, first.stops) = (Some(why), Some(Stops::Circle(names)));
            first.imports.clear();
        };
        Ok(graph)
    }

    /// The place of the module with this name.
    pub fn node(&self, name: &str) -> Option<usize> {
        self.names.get(name).copied()
    }

    /// The graph of these modules, for a test.
    #[cfg(test)]
    pub(crate) fn of(nodes: Vec<Node>) -> Self {
        let names = nodes.iter().enumerate().map(|(at, node)| (node.name.clone(), at)).collect();
        let mut graph = Self::named(nodes, names);
        graph.order = graph.in_order().expect("no module imports itself");
        graph
    }

    /// Each module after those that it imports, or modules that import each other, the first one at the end again.
    fn in_order(&self) -> std::result::Result<Vec<usize>, Vec<usize>> {
        const DONE: usize = usize::MAX;
        // How many imports of each were followed.
        let (mut next, mut order) = (vec![0; self.nodes.len()], Vec::with_capacity(self.nodes.len()));
        for start in 0..self.nodes.len() {
            let mut way = if next[start] == DONE { Vec::new() } else { vec![start] };
            while let Some(&at) = way.last() {
                let Some(edge) = self.nodes[at].imports.get(next[at]) else {
                    next[at] = DONE;
                    order.push(at);
                    way.pop();
                    continue;
                };
                next[at] += 1;
                if let Some(from) = way.iter().rposition(|one| *one == edge.node).filter(|_| next[edge.node] != DONE) {
                    return Err(way[from..].iter().chain([&edge.node]).copied().collect());
                }
                if next[edge.node] != DONE {
                    way.push(edge.node);
                }
            }
        }
        Ok(order)
    }

    /// The modules that Lean loads for this one where neither has the `module` header, in its order: each once, after those that
    /// it imports.
    pub fn below(&self, node: usize) -> Vec<usize> {
        let mut is_seen = vec![false; self.nodes.len()];
        let mut order = Vec::new();
        let mut way: Vec<(usize, usize)> = vec![(node, 0)];
        is_seen[node] = true;
        while let Some((at, next)) = way.last_mut() {
            if let Some(edge) = self.nodes[*at].imports.get(*next) {
                *next += 1;
                if !std::mem::replace(&mut is_seen[edge.node], true) {
                    way.push((edge.node, 0));
                }
            } else {
                order.push(*at);
                way.pop();
            }
        }
        order.pop();
        order
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::project::{Module, OfToolchain};
    use serde_json::json;
    use std::collections::{BTreeMap, BTreeSet};

    #[test]
    fn a_part_whose_thread_is_refused_is_made_all_the_same() {
        let all: Vec<usize> = (0..1000).map(|n| n * n).collect();
        let made = |after, many| crate::refused_threads::refused(after, many, || side_by_side(1000, |n| n * n));
        let (_, parts) = made(0, usize::MAX);
        assert!(parts > 0);
        assert_eq!(made(0, usize::MAX), (all.clone(), parts));
        (0..parts).for_each(|after| assert_eq!(made(after, 1), (all.clone(), 1), "thread {after}"));
    }

    /// Numbers that look like chance and are the same in each run.
    struct Chance(u64);

    impl Chance {
        fn below(&mut self, count: usize) -> usize {
            self.0 = self.0.wrapping_mul(0x5851_f42d_4c95_7f2d).wrapping_add(1);
            (self.0 >> 33) as usize % count
        }

        fn is_one_of(&mut self, count: usize) -> bool {
            self.below(count) == 0
        }
    }

    type Said = std::result::Result<Header, String>;

    fn import(chance: &mut Chance, module: String) -> Import {
        Import { module, all: chance.is_one_of(3), public: chance.is_one_of(2), meta: chance.is_one_of(4) }
    }

    fn some_lib(chance: &mut Chance, at: usize) -> Lib {
        let mut lib = Lib { name: format!("L{at}"), options: json!({}), ..Lib::default() };
        lib.native.precompile_imports = chance.is_one_of(6);
        lib.native.should_precompile = chance.is_one_of(5);
        lib.lean_args = chance.is_one_of(6).then(|| format!("-D{STRICT}=true")).into_iter().collect();
        if chance.is_one_of(6) {
            lib.options = json!({STRICT: true});
        }
        lib
    }

    /// A project where some module of the toolchain has the name of one of the project, some library takes names for its own
    /// that nobody has, or that the toolchain has, and several packages have a module. It says too what each source starts with.
    fn some_project(chance: &mut Chance) -> (Project, Vec<Said>) {
        let mut libs: Vec<Lib> = (0..4).map(|at| some_lib(chance, at)).collect();
        let mut modules: Vec<Module> = Vec::new();
        for at in 0..2 + chance.below(12) {
            // The toolchain has a T0 to T5.
            let name = if chance.is_one_of(16) { format!("T{at}") } else { format!("M{at}") };
            let lib = chance.below(libs.len());
            if chance.is_one_of(3) {
                libs[lib].native.roots.push(name.clone());
            }
            modules.push(Module { name, lib, several: chance.is_one_of(12), ..Module::default() });
        }
        let mut toolchain = Vec::new();
        for at in 0..6 {
            let mut imports: Vec<Import> = Vec::new();
            for _ in 0..chance.below(3).min(at) {
                let to = chance.below(at);
                imports.push(import(chance, format!("T{to}")));
            }
            if chance.is_one_of(60) {
                imports.push(import(chance, "M0".to_owned()));
            }
            toolchain.push(OfToolchain { name: format!("T{at}"), is_module: chance.is_one_of(2), imports });
        }
        let mut said = Vec::new();
        for at in 0..modules.len() {
            let mut imports = Vec::new();
            for _ in 0..chance.below(4) {
                let name = match chance.below(24) {
                    0 => "Claimed.One".to_owned(),
                    1 => "Nobody".to_owned(),
                    2..6 => format!("T{}", chance.below(6)),
                    _ if at == 0 => continue,
                    _ => modules[chance.below(at)].name.clone(),
                };
                imports.push(import(chance, name));
            }
            let header = Header { sha256: format!("{at}"), size: at as u64, is_module: chance.is_one_of(2), imports };
            said.push(if chance.is_one_of(16) { Err(format!("no header {at}")) } else { Ok(header) });
        }
        let glob = if chance.is_one_of(3) { json!(["one", "T3"]) } else { json!(["below", "Claimed"]) };
        let claim = json!({"dir": "", "roots": [], "globs": [glob]});
        let targets = (0..1 + chance.below(2)).map(|_| modules[chance.below(modules.len())].name.clone()).collect();
        let claims = vec![serde_json::from_value(claim).unwrap()];
        let mut project = Project::of(modules);
        (project.libs, project.toolchain, project.claims, project.targets) = (libs, toolchain, claims, targets);
        (project, said)
    }

    /// The modules of the project that a build needs, by what the rules say, and how many of them the targets do not reach.
    fn needed(project: &Project, said: &[Said]) -> (BTreeSet<usize>, usize) {
        let imports = |at: usize| said[at].iter().flat_map(|header| &header.imports);
        let imports = |at: usize| imports(at).filter_map(|import| project.module(&import.module));
        let below = |from: BTreeSet<usize>| {
            let (mut all, mut open) = (from.clone(), Vec::from_iter(from));
            while let Some(at) = open.pop() {
                open.extend(imports(at).filter(|other| all.insert(*other)));
            }
            all
        };
        let mut needed = below(project.targets.iter().map(|target| project.module(target).unwrap()).collect());
        let (reached, mut shared) = (needed.len(), BTreeSet::new());
        loop {
            let before = (needed.len(), shared.len());
            for at in needed.iter().filter(|at| said[**at].is_ok()) {
                let own = project.modules[*at].lib;
                let takes_all = project.libs[own].native.precompile_imports || shared.contains(&own);
                let libs = below(imports(*at).collect()).into_iter().map(|other| project.modules[other].lib);
                let is_loaded = |lib: &usize| *lib != own && (takes_all || project.libs[*lib].native.should_precompile);
                shared.extend(libs.filter(is_loaded).collect::<Vec<_>>());
            }
            let roots = shared.iter().flat_map(|lib| &project.libs[*lib].native.roots);
            needed.extend(below(roots.map(|root| project.module(root).unwrap()).collect()));
            if before == (needed.len(), shared.len()) {
                let more = needed.len() - reached;
                return (needed, more);
            }
        }
    }

    /// The nodes are what the rules say of each name, one after the other.
    #[test]
    fn each_import_leads_where_its_name_does() {
        let mut chance = Chance(1);
        let mut seen: BTreeMap<&str, usize> = BTreeMap::new();
        for _ in 0..6000 {
            let (project, said) = some_project(&mut chance);
            let (needed, more) = needed(&project, &said);
            *seen.entry("needed by a library alone").or_default() += more;
            let is_in_project = |name: &str| project.module(name).is_some_and(|at| needed.contains(&at));
            let names = Names::of(&project);
            let (nodes, starts) = names.reached(|open| Ok(open.iter().map(|at| said[*at].clone()).collect())).unwrap();
            let met: Vec<usize> = nodes.iter().map(|node| node.module.unwrap()).collect();
            assert_eq!((met.len(), BTreeSet::from_iter(met)), (needed.len(), needed.clone()));

            let nodes = names.joined(nodes, starts, |module, sha| {
                assert_eq!(sha, module.to_string());
                module % 5 == 0
            });
            let is_other = |import: &Import| is_in_project(&import.module) || !import.module.starts_with('T');
            if project.toolchain.iter().flat_map(|module| &module.imports).any(is_other) {
                let error = nodes.unwrap_err().to_string();
                assert!(error.contains("imports one that is not there, or which the project has too"), "{error}");
                *seen.entry("the toolchain imports the project").or_default() += 1;
                continue;
            }
            let nodes = nodes.unwrap();
            assert_eq!(nodes.len(), needed.len() + project.toolchain.len());
            // Where an import leads: the name, and whether the project has it.
            let to = |edge: &Edge| {
                let node = &nodes[edge.node];
                (node.name.as_str(), node.module.is_some(), [edge.all, edge.public, edge.meta])
            };
            let leads = |import: &'_ Import| [import.all, import.public, import.meta];
            for node in &nodes[..needed.len()] {
                let at = node.module.unwrap();
                let module = &project.modules[at];
                assert_eq!(node.name, module.name);
                let header = match &said[at] {
                    Err(problem) => {
                        assert_eq!((node.problem.as_ref(), node.imports.len()), (Some(problem), 0));
                        continue;
                    }
                    Ok(header) => header,
                };
                assert_eq!((&node.sha256, node.size, node.is_module), (&header.sha256, header.size, header.is_module));
                let of = |import: &Import| project.module(&import.module);
                let is_claimed = |import: &&Import| project.claims[0].has(&import.module);
                let lost = header.imports.iter().filter(|import| of(import).is_none()).find(is_claimed);
                let nobody =
                    header.imports.iter().find(|import| of(import).is_none() && !import.module.starts_with('T'));
                let several =
                    header.imports.iter().find(|import| of(import).is_some_and(|at| project.modules[at].several));
                let (what, problem) = if let Some(import) = lost {
                    ("lost", Some(format!("a library has the module {}, and its file is not there", import.module)))
                } else if nobody.is_some() {
                    ("nobody", Some("unknown module prefix or module: Nobody".to_owned()))
                } else if let Some(import) = several {
                    let why = "multiple packages provide distinct definitions";
                    ("several", Some(format!("could not disambiguate the module `{}`; {why}", import.module)))
                } else {
                    ("without a problem", None)
                };
                // Where nobody has it, its name stands in the reason, whichever of the two it is.
                let problem = problem.map(|text| text.replace("Nobody", nobody.map_or("", |import| &import.module)));
                *seen.entry(what).or_default() += 1;
                assert_eq!(node.problem, problem, "{}", node.name);
                let imports = node.imports.iter().map(to);
                if lost.is_some() || nobody.is_some() {
                    assert!(node.imports.is_empty());
                } else {
                    let expected =
                        header.imports.iter().map(|import| (&*import.module, of(import).is_some(), leads(import)));
                    assert_eq!(Vec::from_iter(imports), Vec::from_iter(expected), "{}", node.name);
                }
                let lib = &project.libs[module.lib];
                let is_strict = at % 5 == 0 || !lib.lean_args.is_empty() || lib.options != json!({});
                assert_eq!(node.is_strict, is_strict && lost.is_none(), "{}", node.name);
                *seen.entry("strict").or_default() += usize::from(node.is_strict);
            }
            for (node, module) in nodes[needed.len()..].iter().zip(&project.toolchain) {
                assert_eq!((&node.name, node.is_module, node.module), (&module.name, module.is_module, None));
                let expected = module.imports.iter().map(|import| (&*import.module, false, leads(import)));
                assert_eq!(Vec::from_iter(node.imports.iter().map(to)), Vec::from_iter(expected), "{}", node.name);
                let has_both = project.module(&module.name).is_some();
                *seen.entry("a name that both have").or_default() += usize::from(has_both);
            }
        }
        assert!(seen.len() == 8 && seen.values().all(|count| *count > 100), "this shows little: {seen:?}");
    }

    #[test]
    fn what_the_starts_of_the_sources_say_is_found_in_the_file() {
        let header = |at: u64| {
            let mut chance = Chance(at);
            let imports = (0..at).map(|to| import(&mut chance, format!("A.«b {to}»"))).collect();
            Header { sha256: sha256(&[at as u8]), size: at, is_module: at.is_multiple_of(2), imports }
        };
        let all: Vec<Header> = (0..6).map(header).collect();
        let mut headers = Headers::of("");
        all.iter().for_each(|header| headers.insert(header));
        let used = |count: usize| all[..count].iter().map(|header| header.sha256.as_str()).collect::<Vec<_>>();
        let text = headers.text(used(5)).expect("it has new ones");
        let read = Headers::of(&text);
        for (at, header) in all.iter().enumerate() {
            assert_eq!(read.get(&header.sha256).as_ref(), (at < 5).then_some(header));
        }
        // It is written anew once half of it is of no use.
        assert_eq!(read.text(used(3)), None);
        assert_eq!(read.text(used(2)).as_ref().map(|text| Headers::of(text).lines.len()), Some(2));
        let damaged = text.replacen("\t2\t", "\t3\t", 1);
        assert!(damaged != text && Headers::of(&damaged).lines.is_empty());
    }
}
