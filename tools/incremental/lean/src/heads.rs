//! What the starts of the contribution records say of the modules below a module, which no key stands for: whether the import
//! refuses two of them together, and whether a record there says all that its compile read.

use crate::contrib::{self, UNVOUCHED, flag};
use crate::dec::{ANONYMOUS, Digest, prefixes, with_last};
use crate::graph::{Edge, Graph, Node, side_by_side};
use crate::project::{Project, sha256};
use incremental::Result;
use serde_json::json;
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
    /// See [`Heads::shape`], once somebody asked for it.
    shape: Option<String>,
    /// The names that stand above one of those that it declares, once somebody asked for them.
    above: Option<Vec<u64>>,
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
    /// The modules that declare a name below one of the suspects, once somebody asked for them.
    under: Option<HashMap<u64, Vec<usize>, Same>>,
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
    /// Where the import compares two declarations of one name there, and can refuse them: all by which it does so or not, as
    /// one digest ([`Heads::clash`]). A compile that ended was not refused, so where nothing is compared nothing changed.
    pub clash: Option<String>,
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
        shape: None,
        above: None,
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
            under: None,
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
        (self.suspects, self.under) = (None, None);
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

    /// The modules of these that declare a name which another one of them declares too, where the import can refuse the two.
    fn clashing(&self, is_below: &[bool]) -> BTreeSet<usize> {
        let mut found = BTreeSet::new();
        for name in self.suspects.iter().flatten() {
            let here = self.many[name].iter().map(|holder| *holder as usize).filter(|holder| is_below[*holder]);
            let here: Vec<usize> = here.collect();
            found.extend(here.iter().filter(|_| here.len() > 1));
        }
        found
    }

    /// Whether the import compares two declarations of one of these names: not where one import of the importer had all modules
    /// that declare the name, or one below it, and compared them itself (`Lake.Usage.Closure.skips`). `covered` is of
    /// [`covered`], and `under` says which modules declare a name below one of these.
    fn compares(&self, is_below: &[bool], covered: &[u64], under: &HashMap<u64, Vec<usize>, Same>) -> bool {
        self.suspects.iter().flatten().any(|name| {
            let holders = self.many[name].iter().map(|holder| *holder as usize).filter(|holder| is_below[*holder]);
            let holders: Vec<usize> = holders.collect();
            let lower = under.get(name).into_iter().flatten().copied().filter(|one| is_below[*one]);
            holders.len() > 1 && holders.iter().copied().chain(lower).fold(!0, |common, one| common & covered[one]) == 0
        })
    }

    /// The modules that declare a name below one of the suspects. For this the whole records are read, but only in a project
    /// where the import could refuse something.
    fn find_under(&mut self, project: &Project, graph: &Graph) -> Result<()> {
        if self.under.is_some() {
            return Ok(());
        }
        let is_new = |node: &usize| self.of[*node].as_ref().is_some_and(|known| known.above.is_none());
        let new: Vec<usize> = (0..self.of.len()).filter(is_new).collect();
        let found = side_by_side(new.len(), |at| above(&std::fs::read(record_of(project, graph, new[at])).ok()?).ok());
        for (node, names) in new.iter().zip(found) {
            let names = names.ok_or_else(|| wrong(graph, *node, &"it can not be read"))?;
            self.of[*node].as_mut().expect("it was read").above = Some(names);
        }
        let mut under: HashMap<u64, Vec<usize>, Same> = HashMap::default();
        for (node, known) in self.of.iter().enumerate() {
            let Some(names) = known.as_ref().and_then(|known| known.above.as_ref()) else { continue };
            for name in self.suspects.iter().flatten().filter(|name| names.binary_search(name).is_ok()) {
                under.entry(*name).or_default().push(node);
            }
        }
        self.under = Some(under);
        Ok(())
    }

    /// What of a module says which declarations of others an import compares: its import lines, since two that one import of
    /// the importer had together are not compared again, and the names that it declares, since one below a name of two others
    /// has these two compared all the same.
    fn shape(&mut self, nodes: &[Node], at: usize) -> &str {
        let known = self.of[at].as_mut().expect("it was read");
        known.shape.get_or_insert_with(|| {
            let node = &nodes[at];
            let line = |edge: &Edge| json!([nodes[edge.node].name, edge.all, edge.public, edge.meta]);
            let lines: Vec<serde_json::Value> = node.imports.iter().map(line).collect();
            let names: Vec<u64> = known.declared.iter().map(|(name, _)| *name).collect();
            sha256(json!([node.name, node.is_module, lines, names]).to_string().as_bytes())
        })
    }

    /// All by which the import refuses two of these modules together or not: their order, the shape of each, and the whole
    /// records of those that clash.
    fn clash(
        &mut self,
        nodes: &[Node],
        order: &[usize],
        clashing: &BTreeSet<usize>,
        record: impl Fn(usize) -> Result<Vec<u8>>,
    ) -> Result<String> {
        let mut all = String::new();
        for one in order {
            all.push_str(self.shape(nodes, *one));
            if clashing.contains(one) {
                all.push_str(&sha256(&record(*one)?));
            }
            all.push('\n');
        }
        Ok(sha256(all.as_bytes()))
    }

    /// What each of these modules has below it. All of that is settled.
    pub fn below(&mut self, project: &Project, graph: &Graph, nodes: &[usize]) -> Result<Vec<Below>> {
        // Of the modules of a toolchain with a changed one nobody knows what they give.
        if project.toolchain_files.has_changed_module() {
            let below = |node: &usize| Below { has_lean: self.has_lean[*node], is_doubtful: true, clash: None };
            return Ok(nodes.iter().map(below).collect());
        }
        self.settle(project, graph, nodes)?;
        let is_simple = self.suspects().is_empty() && self.doubtful[1].is_empty();
        let mut all = Vec::with_capacity(nodes.len());
        for node in nodes {
            let mut below = Below { has_lean: self.has_lean[*node], is_doubtful: false, clash: None };
            if !is_simple {
                let order = graph.below(*node);
                let mut is_below = vec![false; graph.nodes.len()];
                for one in &order {
                    is_below[*one] = true;
                }
                let doubtful = &self.doubtful[usize::from(graph.nodes[*node].is_strict)];
                below.is_doubtful = doubtful.iter().any(|one| is_below[*one]);
                let clashing = self.clashing(&is_below);
                let mut is_compared = !clashing.is_empty();
                // What a file with the `module` header has of each module is not the whole of it.
                if is_compared && !graph.nodes[*node].is_module {
                    self.find_under(project, graph)?;
                    let covered = covered(&graph.nodes, *node, &order);
                    is_compared = self.compares(&is_below, &covered, self.under.as_ref().expect("it was found"));
                }
                if is_compared {
                    let record =
                        |one| std::fs::read(record_of(project, graph, one)).map_err(|error| wrong(graph, one, &error));
                    below.clash = Some(self.clash(&graph.nodes, &order, &clashing, record)?);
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

/// The names above those that a record declares, each once.
fn above(record: &[u8]) -> Result<Vec<u64>> {
    let mut all = Vec::new();
    for (_, name) in contrib::read(record)?.given {
        let mut names = prefixes(name)?;
        names.pop();
        all.extend(names);
    }
    all.sort_unstable();
    all.dedup();
    Ok(all)
}

/// For each module below one without the `module` header, a bit for each of the first 64 imports of that one which loaded all of
/// the module, and so compared what it declares with all else that it loaded (`Lake.Usage.Closure.covered`). `order` is that in
/// which they are loaded.
fn covered(nodes: &[Node], node: usize, order: &[usize]) -> Vec<u64> {
    // Which of them loaded something of each module, and which all.
    let (mut some, mut all) = (vec![0_u64; nodes.len()], vec![0_u64; nodes.len()]);
    let mut plain = 0;
    for (at, edge) in nodes[node].imports.iter().take(64).enumerate() {
        some[edge.node] |= 1 << at;
        all[edge.node] |= 1 << at;
        if !nodes[edge.node].is_module {
            plain |= 1 << at;
        }
    }
    for one in order.iter().rev() {
        for edge in &nodes[*one].imports {
            let passed = some[*one] & if edge.public { !0 } else { all[*one] };
            some[edge.node] |= passed;
            all[edge.node] |= (passed & plain) | if edge.all { all[*one] } else { 0 };
        }
    }
    some.iter().zip(&all).map(|(some, all)| some & all).collect()
}

fn wrong(graph: &Graph, node: usize, why: &dyn std::fmt::Display) -> incremental::Error {
    incremental::Error::new(format!("the contribution record of {}: {why}", graph.nodes[node].name))
}

/// The hash of [`LEAN`] as a name.
pub fn lean() -> u64 {
    with_last(ANONYMOUS, LEAN)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Two axioms of one name, a theorem of it, two modules that import one axiom each, and one that imports all three.
    const ORDER: [usize; 6] = [0, 3, 1, 4, 2, 5];
    const IMPORTS: [&[usize]; 6] = [&[], &[], &[], &[0], &[1], &[0, 2, 1]];
    const NAME: u64 = 7;
    const DECLARED: [&[(u64, Option<Digest>)]; 6] =
        [&[(NAME, None)], &[(NAME, None)], &[(NAME, Some([1, 1]))], &[], &[(8, None)], &[]];

    fn nodes(imports: [&[usize]; 6]) -> Vec<Node> {
        let edge = |node: &usize| Edge { node: *node, all: false, public: true, meta: false };
        let node = |(at, imports): (usize, &[usize])| Node {
            name: format!("M{at}"),
            imports: imports.iter().map(edge).collect(),
            ..Node::default()
        };
        imports.into_iter().enumerate().map(node).collect()
    }

    /// So many modules of which nothing is known.
    fn unread(count: usize) -> Heads {
        Heads {
            of: std::iter::repeat_with(|| None).take(count).collect(),
            is_settled: vec![false; count],
            has_lean: vec![false; count],
            names: HashMap::default(),
            many: HashMap::default(),
            suspects: None,
            under: None,
            doubtful: Default::default(),
        }
    }

    fn declares(names: &[(u64, Option<Digest>)]) -> Known {
        Known { declared: names.to_vec(), ..Known::default() }
    }

    /// What an importer of all six is told of the clash. The record of a module is `record` with its place.
    fn clash(
        imports: [&[usize]; 6],
        declared: [&[(u64, Option<Digest>)]; 6],
        order: &[usize],
        record: &str,
    ) -> Option<String> {
        let mut heads = unread(6);
        declared.iter().enumerate().for_each(|(at, names)| heads.take(at, declares(names)));
        heads.suspects();
        let clashing = heads.clashing(&[true; 6]);
        let record = |at: usize| Ok(format!("{record} {at}").into_bytes());
        (!clashing.is_empty()).then(|| heads.clash(&nodes(imports), order, &clashing, record).unwrap())
    }

    #[test]
    fn a_clash_hangs_on_all_that_the_import_looks_at() {
        let then = clash(IMPORTS, DECLARED, &ORDER, "record");
        assert!(then.is_some());
        assert_eq!(then, clash(IMPORTS, DECLARED, &ORDER, "record"));
        // The last module drops one axiom, which stays where it was, since another module imports it too.
        let mut imports = IMPORTS;
        imports[5] = &[0, 2];
        assert_ne!(then, clash(imports, DECLARED, &ORDER, "record"));
        // A module that has nothing to do with the name declares one more, which can stand below it.
        let mut declared = DECLARED;
        declared[4] = &[(8, None), (9, None)];
        assert_ne!(then, clash(IMPORTS, declared, &ORDER, "record"));
        assert_ne!(then, clash(IMPORTS, DECLARED, &[0, 3, 2, 1, 4, 5], "record"));
        assert_ne!(then, clash(IMPORTS, DECLARED, &ORDER, "another record"));
    }

    /// Whether a module that imports the last three of [`IMPORTS`], or these, compares the axioms. The modules in `under` declare
    /// a name below them.
    fn compares(imports: [&[usize]; 6], importer: &[usize], under: &[usize]) -> bool {
        let mut heads = unread(6);
        DECLARED.iter().enumerate().for_each(|(at, names)| heads.take(at, declares(names)));
        heads.suspects();
        let edge = |node: &usize| Edge { node: *node, all: false, public: true, meta: false };
        let mut nodes = nodes(imports);
        nodes.push(Node { imports: importer.iter().map(edge).collect(), ..Node::default() });
        let mut under_name: HashMap<u64, Vec<usize>, Same> = HashMap::default();
        under_name.insert(NAME, under.to_vec());
        heads.compares(&[true; 6], &covered(&nodes, 6, &ORDER), &under_name)
    }

    #[test]
    fn what_one_import_had_together_is_not_compared_again() {
        assert!(!compares(IMPORTS, &[3, 4, 5], &[]));
        assert!(!compares(IMPORTS, &[3, 4, 5], &[0, 5]));
        // The last one drops an axiom, which another module still imports.
        let mut imports = IMPORTS;
        imports[5] = &[0, 2];
        assert!(compares(imports, &[3, 4, 5], &[]));
        // A module that the last one does not import declares a name below that of the axioms.
        assert!(compares(IMPORTS, &[3, 4, 5], &[4]));
        // Nobody had both.
        assert!(compares(IMPORTS, &[3, 4], &[]));
        // Lean counts the first 64 imports only.
        let mut many = [3; 65];
        many[64] = 5;
        assert!(compares(IMPORTS, &many, &[]));
        (many[63], many[64]) = (5, 3);
        assert!(!compares(IMPORTS, &many, &[]));
    }

    #[test]
    fn only_the_records_of_those_that_clash_are_read() {
        let mut heads = unread(6);
        DECLARED.iter().enumerate().for_each(|(at, names)| heads.take(at, declares(names)));
        heads.suspects();
        let clashing = heads.clashing(&[true; 6]);
        assert_eq!(clashing, BTreeSet::from([0, 1, 2]));
        let record = |at: usize| if at < 3 { Ok(Vec::new()) } else { panic!("{at} declares no such name") };
        heads.clash(&nodes(IMPORTS), &ORDER, &clashing, record).unwrap();
        // One of them alone clashes with nobody.
        assert!(heads.clashing(&[true, false, false, true, true, true]).is_empty());
    }

    #[test]
    fn the_same_theorem_twice_is_no_clash() {
        let mut declared = DECLARED;
        (declared[0], declared[1]) = (&[(NAME, Some([1, 1]))], &[(NAME, Some([1, 1]))]);
        assert_eq!(clash(IMPORTS, declared, &ORDER, "record"), None);
        declared[1] = &[(NAME, Some([1, 2]))];
        assert!(clash(IMPORTS, declared, &ORDER, "record").is_some());
    }

    /// The names of which there can be a clash, after records came again and again, against the same from the records alone.
    #[test]
    fn a_record_that_is_read_again_takes_the_place_of_the_one_before() {
        let (mut heads, mut all) = (unread(5), vec![Vec::new(); 5]);
        let mut chance = 1_u64;
        let mut number = |below: u64| {
            chance = chance.wrapping_mul(0x5851_f42d_4c95_7f2d).wrapping_add(1);
            (chance >> 33) % below
        };
        let mut found = 0;
        for _ in 0..2000 {
            let at = number(5) as usize;
            let statement = |of: u64| (of > 0).then_some([of, of]);
            let names: BTreeSet<u64> = (0..number(5)).map(|_| number(6)).collect();
            all[at] = names.into_iter().map(|name| (name, statement(number(3)))).collect();
            heads.take(at, declares(&all[at]));
            let can_clash = |name: &u64| {
                let of_name = all.iter().flatten().filter(|(one, _)| one == name).map(|(_, statement)| *statement);
                let of_name: Vec<Option<Digest>> = of_name.collect();
                of_name.len() > 1 && !(of_name[0].is_some() && of_name.iter().all(|one| *one == of_name[0]))
            };
            let expected: Vec<u64> = (0..6).filter(can_clash).collect();
            let mut suspects = heads.suspects().to_vec();
            suspects.sort_unstable();
            assert_eq!(suspects, expected);
            found += expected.len();
        }
        assert!(found > 1000, "{found}");
    }
}
