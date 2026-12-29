//! What the starts of the contribution records say of the modules below a module, which no key stands for: whether the import
//! refuses two of them together, and whether a record there says all that its compile read.

use crate::contrib::{self, UNVOUCHED, flag};
use crate::dec::{ANONYMOUS, Digest, with_last};
use crate::graph::{Graph, side_by_side};
use crate::project::{Project, sha256};
use incremental::Result;
use std::collections::{BTreeSet, HashMap};
use std::fs::File;
use std::os::unix::fs::{FileExt, MetadataExt};
use std::path::{Path, PathBuf};

/// The prefix of the modules of which each compile asks whether there is one.
pub const LEAN: &str = "Lean";

/// By which a file is another one: its inode, its size and its times.
type Stamp = (u64, u64, i64, i64, i64, i64);

/// What the start of a record says.
#[derive(Default)]
struct Known {
    stamp: Stamp,
    /// The names that the module declares, each with the statement of a theorem.
    declared: Vec<(u64, Option<Digest>)>,
    /// The extensions of which it does not say what a search gives.
    unsearched: Vec<u64>,
    /// Whether nothing vouches for some part of it.
    is_marked: bool,
    /// Whether who opens the module can read what no record says.
    is_sealed: bool,
    /// Whether its compile may have read something that its record does not say, for an importer that is not strict and for
    /// one that is ([`crate::graph::Node::is_strict`]).
    is_doubtful: [bool; 2],
}

/// What the starts of the records say, by the places of the modules.
pub struct Heads {
    of: Vec<Option<Known>>,
    /// The modules that were looked at since they were settled. Nothing changes them any more in this run.
    is_settled: Vec<bool>,
    /// Whether a module below this one is Lean's own.
    has_lean: Vec<bool>,
    /// A module that declares each name, or [`MANY`].
    names: HashMap<u64, u32, Same>,
    /// The modules that declare a name of which there are several.
    many: HashMap<u64, Vec<u32>, Same>,
    /// The names of which the import can refuse two declarations, where that is known.
    suspects: Option<Vec<u64>>,
    /// The modules whose records do not say all that their compile read, for the two kinds of importers.
    doubtful: [BTreeSet<usize>; 2],
}

const MANY: u32 = u32::MAX;

/// Hashes of names are spread already.
type Same = std::hash::BuildHasherDefault<Itself>;

#[derive(Default)]
struct Itself(u64);

impl std::hash::Hasher for Itself {
    fn finish(&self) -> u64 {
        self.0
    }
    fn write(&mut self, _: &[u8]) {
        unreachable!("only numbers are hashed");
    }
    fn write_u64(&mut self, number: u64) {
        self.0 = number.rotate_left(20);
    }
}

/// What a module has below it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Below {
    /// Whether a module of Lean's own is there.
    pub has_lean: bool,
    /// Whether some record there does not say all that its compile read. Then nobody can say what the importer sees.
    pub is_doubtful: bool,
    /// The modules there that declare a name which another one there declares too, so that the import may refuse them together:
    /// in the order in which they are loaded, each with the digest of its record. The same ones with the same records in the
    /// same order are refused or not as they were.
    pub clash: Vec<(usize, String)>,
}

/// The file of the contribution record of a module.
pub fn record_of(project: &Project, graph: &Graph, node: usize) -> PathBuf {
    let node = &graph.nodes[node];
    match node.module {
        Some(module) => {
            let module = &project.modules[module];
            project.lib(module).lib_dir.join(format!("{}.qcontrib", module.path))
        }
        None => project.sysroot.join("lib/lean").join(format!("{}.qcontrib", node.name.replace('.', "/"))),
    }
}

fn stamp(file: &File) -> std::io::Result<Stamp> {
    let is = file.metadata()?;
    Ok((is.ino(), is.size(), is.mtime(), is.mtime_nsec(), is.ctime(), is.ctime_nsec()))
}

/// Reads the start of a record. `None` where the file is as it was, or where there is none.
fn read(path: &Path, was: Option<Stamp>) -> Option<Result<Known>> {
    let file = File::open(path).ok()?;
    let stamp = stamp(&file).ok()?;
    if was == Some(stamp) {
        return None;
    }
    let size = usize::try_from(stamp.1).ok()?;
    // A guess that is enough for most.
    let mut bytes = vec![0; size.min(1 << 14)];
    loop {
        let read = file.read_exact_at(&mut bytes, 0);
        let known =
            read.map_err(|error| incremental::Error::new(error.to_string())).and_then(|()| known(&bytes, stamp));
        if known.is_ok() || bytes.len() == size {
            return Some(known);
        }
        bytes.resize((bytes.len() * 4).min(size), 0);
    }
}

fn known(bytes: &[u8], stamp: Stamp) -> Result<Known> {
    let head = contrib::head(bytes)?;
    let is_part = head.flags & flag::COMPLETE == 0;
    Ok(Known {
        stamp,
        declared: head.statements().collect(),
        unsearched: head.unsearched.iter().collect(),
        is_marked: head.views.iter().any(|(_, digest)| *digest == UNVOUCHED),
        is_sealed: head.flags & flag::SEALED != 0,
        is_doubtful: [head.reads_past(false)? || is_part, head.reads_past(true)? || is_part],
    })
}

impl Heads {
    /// Nothing is read yet.
    pub fn new(graph: &Graph) -> Self {
        let count = graph.nodes.len();
        let is_lean = |node: usize| {
            let name = &graph.nodes[node].name;
            name.strip_prefix(LEAN).is_some_and(|rest| rest.is_empty() || rest.starts_with('.'))
        };
        let mut has_lean = vec![false; count];
        for node in &graph.order {
            has_lean[*node] = graph.nodes[*node].imports.iter().any(|edge| has_lean[edge.node] || is_lean(edge.node));
        }
        Self {
            of: std::iter::repeat_with(|| None).take(count).collect(),
            is_settled: vec![false; count],
            has_lean,
            names: HashMap::default(),
            many: HashMap::default(),
            suspects: None,
            doubtful: Default::default(),
        }
    }

    /// Reads the records of all modules below these. All those are settled, so that each is read once in a run.
    fn settle(&mut self, project: &Project, graph: &Graph, nodes: &[usize]) -> Result<()> {
        let mut new = Vec::new();
        let mut open: Vec<usize> = nodes.to_vec();
        let mut is_met = std::mem::take(&mut self.is_settled);
        while let Some(node) = open.pop() {
            for edge in &graph.nodes[node].imports {
                if !std::mem::replace(&mut is_met[edge.node], true) {
                    new.push(edge.node);
                    open.push(edge.node);
                }
            }
        }
        self.is_settled = is_met;
        let of = &self.of;
        let one = |at: usize| {
            let node = new[at];
            let was = of[node].as_ref().map(|known| known.stamp);
            (was.is_some(), read(&record_of(project, graph, node), was))
        };
        let found = side_by_side(new.len(), one);
        for (node, (was_known, known)) in new.iter().zip(found) {
            match known {
                Some(known) => self.take(*node, known.map_err(|error| wrong(graph, *node, &error))?),
                None if was_known => {}
                None => return Err(wrong(graph, *node, &"it is not there")),
            }
        }
        for node in new {
            // Who opens a module of Lean's that keeps others from its data can read past the records.
            let opens = graph.nodes[node].module.is_some() && self.opens_a_sealed_one(graph, node);
            let is_doubtful = self.of[node].as_ref().map_or([true; 2], |known| known.is_doubtful);
            for (all, is_doubtful) in self.doubtful.iter_mut().zip(is_doubtful) {
                if opens || is_doubtful {
                    all.insert(node);
                } else {
                    all.remove(&node);
                }
            }
        }
        Ok(())
    }

    fn take(&mut self, node: usize, known: Known) {
        self.suspects = None;
        let number = u32::try_from(node).expect("there are not so many modules");
        for (name, _) in self.of[node].take().into_iter().flat_map(|before| before.declared) {
            match self.many.get_mut(&name) {
                Some(all) => all.retain(|one| *one != number),
                None => drop(self.names.remove(&name)),
            }
        }
        for (name, _) in &known.declared {
            match self.names.insert(*name, number) {
                None => {}
                Some(MANY) => {
                    self.names.insert(*name, MANY);
                    self.many.entry(*name).or_default().push(number);
                }
                Some(other) if other == number => {}
                Some(other) => {
                    self.names.insert(*name, MANY);
                    self.many.insert(*name, vec![other, number]);
                }
            }
        }
        self.of[node] = Some(known);
    }

    /// Whether this module opens one that keeps others from its data. What is below it was looked at.
    pub fn opens_a_sealed_one(&self, graph: &Graph, node: usize) -> bool {
        let is_sealed = |node: usize| self.of[node].as_ref().is_none_or(|known| known.is_sealed);
        graph.nodes[node].imports.iter().any(|edge| edge.all && is_sealed(edge.node))
    }

    /// The names of which the import can refuse two declarations: all but those that only state the same theorem again.
    fn suspects(&mut self) -> &[u64] {
        if self.suspects.is_none() {
            let (many, of) = (&self.many, &self.of);
            let can_clash = |(name, holders): (&u64, &Vec<u32>)| {
                let statements = holders.iter().flat_map(|holder| {
                    let declared = &of[*holder as usize].as_ref().expect("it was read").declared;
                    declared.iter().filter(|one| one.0 == *name).map(|one| one.1)
                });
                let statements: Vec<Option<Digest>> = statements.collect();
                let is_one =
                    statements.first().is_none_or(|first| first.is_some() && statements.iter().all(|one| one == first));
                (holders.len() > 1 && !is_one).then_some(*name)
            };
            self.suspects = Some(many.iter().filter_map(can_clash).collect());
        }
        self.suspects.as_deref().expect("it was made")
    }

    /// What each of these modules has below it. All of that is settled.
    pub fn below(&mut self, project: &Project, graph: &Graph, nodes: &[usize]) -> Result<Vec<Below>> {
        self.settle(project, graph, nodes)?;
        let is_simple = self.suspects().is_empty() && self.doubtful[1].is_empty();
        let mut all = Vec::with_capacity(nodes.len());
        for node in nodes {
            let mut below = Below { has_lean: self.has_lean[*node], is_doubtful: false, clash: Vec::new() };
            if !is_simple {
                let order = graph.below(*node);
                let mut is_below = vec![false; graph.nodes.len()];
                for one in &order {
                    is_below[*one] = true;
                }
                let doubtful = &self.doubtful[usize::from(graph.nodes[*node].is_strict)];
                below.is_doubtful = doubtful.iter().any(|one| is_below[*one]);
                let mut clashes: BTreeSet<usize> = BTreeSet::new();
                for name in self.suspects.iter().flatten() {
                    let here = self.many[name].iter().map(|holder| *holder as usize).filter(|holder| is_below[*holder]);
                    let here: Vec<usize> = here.collect();
                    clashes.extend(here.iter().filter(|_| here.len() > 1));
                }
                for one in order.into_iter().filter(|one| clashes.contains(one)) {
                    let record = std::fs::read(record_of(project, graph, one));
                    below.clash.push((one, sha256(&record.map_err(|error| wrong(graph, one, &error))?)));
                }
            }
            all.push(below);
        }
        Ok(all)
    }

    /// The modules whose records do not say all that their compile read, as far as they were looked at.
    pub fn doubtful(&self) -> impl Iterator<Item = usize> {
        self.doubtful[0].iter().copied()
    }

    /// The modules below this one that give something for which nothing vouches: of any kind, or to a search in one of these
    /// extensions.
    pub fn unvouched(&self, graph: &Graph, node: usize, searched: &[u64]) -> Vec<usize> {
        let mut found = graph.below(node);
        found.retain(|one| {
            let known = self.of[*one].as_ref();
            known.is_none_or(|known| known.is_marked || searched.iter().any(|name| known.unsearched.contains(name)))
        });
        found
    }
}

fn wrong(graph: &Graph, node: usize, why: &dyn std::fmt::Display) -> incremental::Error {
    incremental::Error::new(format!("the contribution record of {}: {why}", graph.nodes[node].name))
}

/// The hash of [`LEAN`] as a name.
pub fn lean() -> u64 {
    with_last(ANONYMOUS, LEAN)
}
