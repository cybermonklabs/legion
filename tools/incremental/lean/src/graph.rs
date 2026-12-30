//! The modules that a build needs, each with its imports.

use crate::digests::Found;
use crate::project::{Header, Import, Project, import_of, sha256, text_of};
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

/// A module.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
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
    /// What the setups of all compiles share, once there was one.
    pub(crate) entries: OnceLock<crate::compile::Entries>,
    /// The file of what the starts of the sources say, and its new text, where it has to be written ([`Graph::keep_headers`]).
    unwritten: Option<(PathBuf, String)>,
    /// What is below each module, once somebody asked. The imports of a run do not change, so it is worked out once; a
    /// graph that is read anew has its own.
    reach: OnceLock<crate::reach::Reach>,
}

/// What the starts of sources say, by the SHA-256 of the source, kept in a file.
struct Headers {
    file: PathBuf,
    of: HashMap<String, Header>,
    is_new: bool,
}

impl Headers {
    fn open(cache: &Path, project: &Project) -> Self {
        // Another compiler can read a source in another way.
        let file = cache.join(format!("headers-{}", project.compiler_digest));
        let of = std::fs::read_to_string(&file).ok().and_then(|text| Self::read(&text)).unwrap_or_default();
        Self { file, of, is_new: false }
    }

    fn read(text: &str) -> Option<HashMap<String, Header>> {
        let (first, rest) = text.split_once('\n')?;
        if first != format!("{HEADERS} {}", sha256(rest.as_bytes())) {
            return None;
        }
        let one = |line: &str| {
            let mut parts = line.split('\t');
            let sha256 = parts.next()?.to_owned();
            let (size, is_module) = (parts.next()?.parse().ok()?, parts.next()? == "1");
            let imports = parts.map(import_of).collect::<Option<_>>()?;
            Some((sha256.clone(), Header { sha256, size, is_module, imports }))
        };
        rest.lines().map(one).collect()
    }

    /// The new text of the file, with those of these sources. `None` where the file can stay.
    fn text(&self, used: &[&str]) -> Option<String> {
        if !self.is_new && self.of.len() < used.len() * 2 {
            return None;
        }
        let mut text = String::new();
        let mut used = used.to_vec();
        used.sort_unstable();
        used.dedup();
        for header in used.iter().filter_map(|sha| self.of.get(*sha)) {
            let _ = write!(text, "{}\t{}\t{}", header.sha256, header.size, u8::from(header.is_module));
            for import in &header.imports {
                let _ = write!(text, "\t{}", text_of(import));
            }
            text.push('\n');
        }
        Some(format!("{HEADERS} {}\n{text}", sha256(text.as_bytes())))
    }
}

/// What was seen of a source: the SHA-256 of its text, whether that names [`STRICT`], and its size.
type Look = Option<(String, bool, u64)>;

/// The sources that this process read. The graph that is a guess and the one that is compared with it read the same files, and
/// the second reads those alone whose stamp is another one ([`Found`]).
#[derive(Default)]
pub struct Sources(Found<(String, bool, u64)>);

impl Sources {
    fn look(&self, path: &Path) -> Look {
        let read = |path: &Path| {
            let bytes = std::fs::read(path)?;
            Ok((sha256(&bytes), memmem::find(&bytes, STRICT.as_bytes()).is_some(), bytes.len() as u64))
        };
        self.0.found(path, read).ok()
    }
}

/// `work` for each number below `count`, on several threads, in their order.
pub fn side_by_side<T: Send>(count: usize, work: impl Fn(usize) -> T + Sync) -> Vec<T> {
    if count <= 16 {
        return (0..count).map(work).collect();
    }
    let threads = std::thread::available_parallelism().map_or(1, usize::from).min(8);
    let size = count.div_ceil(threads).max(64);
    std::thread::scope(|scope| {
        let work = &work;
        let part = |from: usize| scope.spawn(move || (from..(from + size).min(count)).map(work).collect::<Vec<T>>());
        let parts: Vec<_> = (0..count).step_by(size).map(part).collect();
        parts.into_iter().flat_map(|part| part.join().expect("no thread panics")).collect()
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

    /// Finds all modules that the targets of the project need. What the starts of the sources say is kept below `cache`, once
    /// somebody calls [`Graph::keep_headers`].
    pub fn find(project: &Project, cache: &Path, sources: &Sources) -> Result<Self> {
        Self::found(project, cache, sources, |modules, _| {
            let sources: Vec<&Path> = modules.iter().map(|module| project.modules[*module].source.as_path()).collect();
            project.headers(&sources)
        })
    }

    /// The same for a run that begins before Lean can be asked ([`Project::kept`]). What a source imports that Lean did not read
    /// yet, this reads itself ([`crate::imports`]). `None` where it can not say it of one. Whether it was right, the graph of
    /// [`Graph::find`] says ([`Graph::is_same`]).
    pub fn guess(project: &Project, cache: &Path, sources: &Sources) -> Option<Self> {
        let graph = Self::found(project, cache, sources, |modules, looks| {
            let one = |at: usize| {
                let (sha256, _, size) = looks[modules[at]].clone()?;
                // Where this is another text than the one that was looked at, the comparison finds it.
                let text = std::fs::read(&project.modules[modules[at]].source).ok()?;
                let (is_module, imports) = crate::imports::of(&text)?;
                Some(Header { sha256, size, is_module, imports })
            };
            let all: Option<Vec<Header>> = side_by_side(modules.len(), one).into_iter().collect();
            let all = all.ok_or_else(|| Error::new("only Lean can say what this source imports"))?;
            Ok(all.into_iter().map(Ok).collect())
        });
        // What a source imports by this guess is not to be written down as what Lean read in it.
        graph.ok().map(|graph| Self { unwritten: None, ..graph })
    }

    /// Whether this is the same graph: the same modules in the same order, each with the same text, imports and faults.
    pub fn is_same(&self, other: &Self) -> bool {
        self.nodes == other.nodes
    }

    /// Writes what the starts of the sources say. Without the file, Lean reads them again.
    pub fn keep_headers(&self) -> Result<()> {
        match &self.unwritten {
            Some((file, text)) => crate::kept::replace(file, text),
            None => Ok(()),
        }
    }

    fn found(
        project: &Project,
        cache: &Path,
        sources: &Sources,
        ask: impl Fn(&[usize], &[Look]) -> Result<Vec<std::result::Result<Header, String>>>,
    ) -> Result<Self> {
        let looks: Vec<Look> = side_by_side(project.modules.len(), |at| sources.look(&project.modules[at].source));
        let mut headers = Headers::open(cache, project);
        let mut graph = Self::named(Vec::new(), HashMap::new());
        let mut is_met = vec![false; project.modules.len()];
        let mut open: Vec<usize> = Vec::new();
        for target in &project.targets {
            let module = project.module(target).ok_or_else(|| Error::new(format!("there is no module {target}")))?;
            if !std::mem::replace(&mut is_met[module], true) {
                open.push(module);
            }
        }
        let mut found: Vec<Option<Header>> = Vec::new();
        // In rounds: Lean reads all new sources of a round at once.
        loop {
            while !open.is_empty() {
                let known = |module: usize| looks[module].as_ref().and_then(|(sha, ..)| headers.of.get(sha)).cloned();
                let mut round: Vec<std::result::Result<Header, String>> = Vec::with_capacity(open.len());
                let mut new: Vec<usize> = Vec::new();
                for module in &open {
                    round.push(known(*module).ok_or_else(|| {
                        new.push(round.len());
                        String::new()
                    }));
                }
                let modules: Vec<usize> = new.iter().map(|at| open[*at]).collect();
                for (at, header) in new.iter().zip(ask(&modules, &looks)?) {
                    // What Lean read can be of a later moment than the digest here. Then the module has what Lean read.
                    if let Ok(header) = &header {
                        headers.of.insert(header.sha256.clone(), header.clone());
                        headers.is_new = true;
                    }
                    round[*at] = header;
                }
                for (module, header) in std::mem::take(&mut open).into_iter().zip(round) {
                    for import in header.iter().flat_map(|header| &header.imports) {
                        let other = project.module(&import.module);
                        if let Some(other) = other.filter(|other| !std::mem::replace(&mut is_met[*other], true)) {
                            open.push(other);
                        }
                    }
                    let name = project.modules[module].name.clone();
                    let (problem, header) = match header {
                        Ok(header) => (None, Some(header)),
                        Err(problem) => (Some(problem), None),
                    };
                    graph.nodes.push(Node { name, module: Some(module), problem, ..Node::default() });
                    found.push(header);
                }
            }
            // A library whose shared library the build makes is built whole (`LeanLib.recBuildShared`): its roots are
            // targets too.
            let more = crate::native::more_targets(project, &graph.nodes, &found);
            open = more.into_iter().filter(|module| !std::mem::replace(&mut is_met[*module], true)).collect();
            if open.is_empty() {
                break;
            }
        }
        let used: Vec<&str> = found.iter().flatten().map(|header| header.sha256.as_str()).collect();
        graph.unwritten = headers.text(&used).map(|text| (headers.file.clone(), text));
        graph.names = graph.nodes.iter().enumerate().map(|(at, node)| (node.name.clone(), at)).collect();
        let first = graph.nodes.len();
        for module in &project.toolchain {
            // A module of the project is found before one of the toolchain.
            graph.names.entry(module.name.clone()).or_insert(graph.nodes.len());
            graph.nodes.push(Node { name: module.name.clone(), is_module: module.is_module, ..Node::default() });
        }
        for (at, header) in found.into_iter().enumerate() {
            let Some(header) = header else { continue };
            // Lake looks for a module that a library takes for its own there alone.
            let is_lost = |import: &&Import| {
                project.module(&import.module).is_none() && project.claims.iter().any(|claim| claim.has(&import.module))
            };
            if let Some(import) = header.imports.iter().find(is_lost) {
                let node = &mut graph.nodes[at];
                (node.is_module, node.sha256, node.size) = (header.is_module, header.sha256, header.size);
                node.problem = Some(format!("a library has the module {}, and its file is not there", import.module));
                continue;
            }
            let edges = graph.edges(&header.imports);
            // Lake takes such an import only where each of the packages gives the same, and each compiles it with its own name.
            let is_several = |edge: &&Edge| graph.nodes[edge.node].module.is_some_and(|at| project.modules[at].several);
            let several = edges.as_ref().ok().and_then(|edges| edges.iter().find(is_several));
            let several = several.map(|edge| {
                let name = &graph.nodes[edge.node].name;
                format!("could not disambiguate the module `{name}`; multiple packages provide distinct definitions")
            });
            let is_strict = graph.nodes[at].module.is_none_or(|module| {
                let lib = project.lib(&project.modules[module]);
                let is_named =
                    lib.lean_args.iter().any(|arg| arg.contains(STRICT)) || lib.options.to_string().contains(STRICT);
                // Another text than the one that was looked at can name it.
                is_named || !matches!(&looks[module], Some((sha, false, _)) if *sha == header.sha256)
            });
            let node = &mut graph.nodes[at];
            node.is_strict = is_strict;
            (node.is_module, node.sha256, node.size) = (header.is_module, header.sha256, header.size);
            match edges {
                Ok(edges) => node.imports = edges,
                Err(name) => node.problem = Some(format!("unknown module prefix or module: {name}")),
            }
            node.problem = node.problem.take().or(several);
        }
        for (at, module) in (first..).zip(&project.toolchain) {
            // The toolchain was built without the project.
            let is_other = |edges: &[Edge]| edges.iter().any(|edge| edge.node < first);
            graph.nodes[at].imports = match graph.edges(&module.imports) {
                Ok(edges) if !is_other(&edges) => edges,
                _ => {
                    let name = &module.name;
                    let why = "is not there, or which the project has too";
                    return Err(Error::new(format!("the toolchain's module {name} imports one that {why}")));
                }
            };
        }
        graph.order = graph.in_order()?;
        Ok(graph)
    }

    fn edges(&self, imports: &[Import]) -> std::result::Result<Vec<Edge>, String> {
        let one = |import: &Import| {
            let node = self.names.get(&import.module).copied().ok_or_else(|| import.module.clone())?;
            Ok(Edge { node, all: import.all, public: import.public, meta: import.meta })
        };
        imports.iter().map(one).collect()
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

    fn in_order(&self) -> Result<Vec<usize>> {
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
                    let names = way[from..].iter().chain([&edge.node]).map(|one| self.nodes[*one].name.as_str());
                    let names: Vec<&str> = names.collect();
                    return Err(Error::new(format!("these modules import each other: {}", names.join(", "))));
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
