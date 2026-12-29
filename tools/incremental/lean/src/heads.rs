//! What the starts of the contribution records say of the modules below a module, which no key stands for: whether the import
//! refuses two of them together, and whether a record there says all that its compile read.

use crate::contrib::{self, Merge, UNVOUCHED, flag, merge, view};
use crate::dec::{ANONYMOUS, Digest, prefixes, with_last};
use crate::graph::{Graph, Node, side_by_side};
use crate::project::Project;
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
    /// What the whole record says of the names that it declares, once somebody asked for that.
    whole: Option<Whole>,
}

/// What a whole record says of the names that its module declares, as a file without the `module` header loads them.
#[derive(Default)]
struct Whole {
    /// The names above them, in order.
    above: Vec<u64>,
    /// What the import compares of each.
    merges: HashMap<u64, Merge, Same>,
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
    /// Where the import refuses the declarations of one name there: the modules that declare it ([`Heads::refused`]). A compile
    /// that ended was not refused, so a module without this can be kept, whatever else changed about such a name. What a module
    /// uses of the name has keys of its own. A file with the `module` header compiles whenever a record there is another one,
    /// so nothing is said of it.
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
        whole: None,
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

    /// Whether two of these modules declare a name of which the import can refuse two declarations.
    fn shares(&self, is_below: &[bool]) -> bool {
        let count = |name| self.many[name].iter().filter(|holder| is_below[**holder as usize]).count();
        self.suspects.iter().flatten().any(|name| count(name) > 1)
    }

    /// Reads the whole records, and finds the modules that declare a name below one of the suspects. This is only for a project
    /// where the import could refuse something.
    fn read_whole(&mut self, project: &Project, graph: &Graph) -> Result<()> {
        if self.under.is_some() {
            return Ok(());
        }
        let is_new = |node: &usize| self.of[*node].as_ref().is_some_and(|known| known.whole.is_none());
        let new: Vec<usize> = (0..self.of.len()).filter(is_new).collect();
        let found = side_by_side(new.len(), |at| whole(&std::fs::read(record_of(project, graph, new[at])).ok()?).ok());
        for (node, found) in new.iter().zip(found) {
            let found = found.ok_or_else(|| wrong(graph, *node, &"it can not be read"))?;
            self.of[*node].as_mut().expect("it was read").whole = Some(found);
        }
        self.find_under();
        Ok(())
    }

    fn find_under(&mut self) {
        let mut under: HashMap<u64, Vec<usize>, Same> = HashMap::default();
        for (node, known) in self.of.iter().enumerate() {
            let Some(whole) = known.as_ref().and_then(|known| known.whole.as_ref()) else { continue };
            for name in self.suspects.iter().flatten().filter(|name| whole.above.binary_search(name).is_ok()) {
                under.entry(*name).or_default().push(node);
            }
        }
        self.under = Some(under);
    }

    /// The modules that declare a name of which the import of a file without the `module` header refuses the declarations, if
    /// there is one, as Lake finds it (`Lake.Usage.Memo.conflict?`): its declarations can not stand together ([`can_stand`]),
    /// and the import compares them. It does not where one of its lines leads to a module that had all modules which declare the
    /// name, or one below it, and so compared them itself (`Lake.Usage.Closure.skips`). `order` is that in which the modules are
    /// loaded, and `covered` is of [`covered`].
    fn refused(&self, order: &[usize], covered: &[u64]) -> Option<Vec<usize>> {
        let mut place = vec![None; self.of.len()];
        for (at, one) in order.iter().enumerate() {
            place[*one] = Some(at);
        }
        let declared = |name: u64| {
            let one = self.names.get(&name).filter(|one| **one != MANY);
            let all = one.into_iter().chain(self.many.get(&name).into_iter().flatten()).map(|one| *one as usize);
            let merge = |one: usize| self.of[one].as_ref()?.whole.as_ref()?.merges.get(&name);
            let mut all: Vec<(usize, usize, &Merge)> =
                all.filter_map(|one| Some((place[one]?, one, merge(one)?))).collect();
            all.sort_unstable_by_key(|(place, _, _)| *place);
            all
        };
        let arity = |of: u64| declared(of).first().and_then(|(_, _, merge)| merge.arity);
        let under = self.under.as_ref().expect("the whole records were read");
        self.suspects.iter().flatten().find_map(|name| {
            let all = declared(*name);
            let merges: Vec<&Merge> = all.iter().map(|(_, _, merge)| *merge).collect();
            let holders = all.iter().map(|(_, one, _)| *one);
            let lower = under.get(name).into_iter().flatten().copied().filter(|one| place[*one].is_some());
            let is_compared = || holders.clone().chain(lower).fold(!0, |common, one| common & covered[one]) == 0;
            (!can_stand(&merges, arity) && is_compared()).then(|| holders.clone().collect())
        })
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
                if !graph.nodes[*node].is_module && self.shares(&is_below) {
                    self.read_whole(project, graph)?;
                    let refused = self.refused(&order, &covered(&graph.nodes, *node, &order));
                    let names = |all: Vec<usize>| all.iter().map(|one| &*graph.nodes[*one].name).collect::<Vec<_>>();
                    below.clash = refused.map(|all| names(all).join(", "));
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

fn whole(record: &[u8]) -> Result<Whole> {
    let mut whole = Whole::default();
    for (_, name, merge) in
        contrib::read(record)?.declared.iter().filter(|one| [view::PLAIN, view::PRIVATE].contains(&one.0))
    {
        let mut names = prefixes(name)?;
        whole.merges.insert(names.pop().expect("the last is the name"), *merge);
        whole.above.extend(names);
    }
    whole.above.sort_unstable();
    whole.above.dedup();
    Ok(whole)
}

/// Whether the import takes these declarations of one name together. They are in the order in which it loads them, and `arity` is
/// [`Merge::arity`] of the first declaration of another name.
///
/// This is the fold of `checkImportConflicts` with `subsumesInfo` (`Lean.Environment`), as `Lake.Usage.declarationsConflict` has
/// it. All that these two read is here:
///
/// - the kinds: a theorem stands beside a theorem or a safe axiom, an axiom beside one that is as safe, all else beside nothing;
/// - what both state, which has to be the same: the type, the universe parameters, and the theorems of the same `mutual`;
/// - for two axioms, whether the type is a proposition at a glance: `∀ …, p a₁ … aₙ`, and the first declaration of `p` that is
///   loaded has the type `∀ x₁ … xₙ, Prop`;
/// - the order, since each is held against the one that the import has kept so far.
///
/// Nothing else of the modules counts: not a proof, not the value of a definition, and not what else they declare.
fn can_stand(all: &[&Merge], arity: impl Fn(u64) -> Option<u64>) -> bool {
    let holds = |one: &Merge, other: &Merge| {
        one.statement == other.statement
            && match (one.kind, other.kind) {
                (merge::THEOREM, merge::THEOREM | merge::AXIOM) => true,
                (merge::AXIOM, merge::AXIOM) | (merge::UNSAFE_AXIOM, merge::UNSAFE_AXIOM) => {
                    one.head.is_some_and(|(of, count)| arity(of) == Some(count))
                }
                _ => false,
            }
    };
    let Some((mut kept, rest)) = all.split_first() else { return true };
    for one in rest {
        if holds(one, kept) {
            kept = one;
        } else if !holds(kept, one) {
            return false;
        }
    }
    true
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
    use crate::graph::Edge;

    /// Two axioms of one name, a theorem of it, two modules that import one axiom each, and one that imports all three.
    const IMPORTS: [&[usize]; 6] = [&[], &[], &[], &[0], &[1], &[0, 2, 1]];
    const NAME: u64 = 7;
    /// A constant with which the axioms begin.
    const FAIR: u64 = 9;

    const fn states(kind: u8, statement: u64) -> Merge {
        Merge { kind, statement: [statement; 2], head: None, arity: None }
    }
    const AXIOM: Merge = Merge { head: Some((FAIR, 1)), ..states(merge::AXIOM, 1) };
    const THEOREM: Merge = states(merge::THEOREM, 1);
    const DEFINITION: Merge = states(merge::OTHER, 0);
    const PREDICATE: Merge = Merge { arity: Some(1), ..DEFINITION };
    /// The axioms can not stand together here, since nobody says what [`FAIR`] is.
    const DECLARED: [&[(u64, Merge)]; 6] = [&[(NAME, AXIOM)], &[(NAME, AXIOM)], &[(NAME, THEOREM)], &[], &[], &[]];

    fn nodes(imports: [&[usize]; 6]) -> Vec<Node> {
        let edge = |node: &usize| Edge { node: *node, all: false, public: true, meta: false };
        let node = |(at, imports): (usize, &[usize])| Node {
            name: format!("M{at}"),
            imports: imports.iter().map(edge).collect(),
            ..Node::default()
        };
        imports.into_iter().enumerate().map(node).collect()
    }

    /// Puts this module after all that it imports, as Lean loads them.
    fn load(nodes: &[Node], one: usize, order: &mut Vec<usize>) {
        nodes[one].imports.iter().for_each(|edge| load(nodes, edge.node, order));
        if !order.contains(&one) {
            order.push(one);
        }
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

    /// The same six modules, of which each declares these names, and those in `under` one below [`NAME`].
    fn six(declared: [&[(u64, Merge)]; 6], under: &[usize]) -> Heads {
        let mut heads = unread(6);
        for (at, names) in declared.iter().enumerate() {
            let statement = |of: &Merge| (of.kind == merge::THEOREM).then_some(of.statement);
            let start: Vec<(u64, Option<Digest>)> = names.iter().map(|(name, of)| (*name, statement(of))).collect();
            let above = if under.contains(&at) { vec![NAME] } else { Vec::new() };
            let whole = Whole { above, merges: names.iter().copied().collect() };
            heads.take(at, Known { whole: Some(whole), ..declares(&start) });
        }
        heads.suspects();
        heads.find_under();
        heads
    }

    /// The modules of which a file that has these imports is refused the declarations.
    fn refused(heads: &Heads, imports: [&[usize]; 6], importer: &[usize]) -> Option<Vec<usize>> {
        let edge = |node: &usize| Edge { node: *node, all: false, public: true, meta: false };
        let mut nodes = nodes(imports);
        nodes.push(Node { imports: importer.iter().map(edge).collect(), ..Node::default() });
        let mut order = Vec::new();
        importer.iter().for_each(|one| load(&nodes, *one, &mut order));
        heads.refused(&order, &covered(&nodes, 6, &order))
    }

    #[test]
    fn two_declarations_stand_together_as_lean_has_it() {
        let (other_theorem, bare) = (states(merge::THEOREM, 2), Merge { head: None, ..AXIOM });
        let (not_safe, wider) =
            (Merge { kind: merge::UNSAFE_AXIOM, ..AXIOM }, Merge { head: Some((FAIR, 2)), ..AXIOM });
        let other = states(merge::OTHER, 1);
        let is = |all: &[&Merge]| can_stand(all, |of| (of == FAIR).then_some(1));
        for one in [&THEOREM, &AXIOM, &not_safe, &bare, &wider, &other] {
            assert!(is(&[one]), "{one:?}");
        }
        for good in [
            &[&THEOREM, &THEOREM][..],
            &[&THEOREM, &AXIOM],
            &[&AXIOM, &THEOREM],
            &[&THEOREM, &bare, &bare],
            &[&bare, &THEOREM, &bare],
            &[&AXIOM, &AXIOM],
            &[&not_safe, &not_safe],
        ] {
            assert!(is(good), "{good:?}");
        }
        for bad in [
            &[&THEOREM, &other_theorem][..],
            &[&THEOREM, &not_safe],
            &[&not_safe, &THEOREM],
            &[&AXIOM, &not_safe],
            &[&bare, &bare],
            &[&bare, &bare, &THEOREM],
            &[&wider, &wider],
            &[&other, &other],
            &[&other, &THEOREM],
            &[&AXIOM, &other],
            &[&THEOREM, &AXIOM, &other_theorem],
        ] {
            assert!(!is(bad), "{bad:?}");
        }
        assert!(!can_stand(&[&AXIOM, &AXIOM], |_| None), "nobody declares what they state");
    }

    #[test]
    fn the_import_is_refused_by_what_it_compares_and_by_nothing_else() {
        let heads = six(DECLARED, &[]);
        assert_eq!(refused(&heads, IMPORTS, &[0, 1]), Some(vec![0, 1]));
        assert_eq!(refused(&heads, IMPORTS, &[1, 0, 2]), Some(vec![1, 0, 2]), "in the order in which they are loaded");
        // The theorem stands beside both, if it comes before the second.
        assert_eq!(refused(&heads, IMPORTS, &[2, 0, 1]), None);
        assert_eq!(refused(&heads, IMPORTS, &[0, 2, 1]), None);
        assert_eq!(refused(&heads, IMPORTS, &[0]), None);
        // The first declaration of what they state says whether it is a proposition.
        let mut declared = DECLARED;
        (declared[3], declared[4]) = (&[(FAIR, PREDICATE)], &[(FAIR, DEFINITION)]);
        let heads = six(declared, &[]);
        assert_eq!(refused(&heads, IMPORTS, &[3, 1]), None);
        assert_eq!(refused(&heads, IMPORTS, &[0, 4]), Some(vec![0, 1]));
        // A definition of the name stands beside nothing.
        declared[2] = &[(NAME, DEFINITION)];
        assert_eq!(refused(&six(declared, &[]), IMPORTS, &[2, 0]), Some(vec![2, 0]));
    }

    #[test]
    fn what_one_import_had_together_is_not_compared_again() {
        let compares = |imports: [&[usize]; 6], importer: &[usize], under: &[usize]| {
            refused(&six(DECLARED, under), imports, importer).is_some()
        };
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
        let mut many = [3; 66];
        (many[64], many[65]) = (4, 5);
        assert!(compares(IMPORTS, &many, &[]));
        (many[62], many[63]) = (4, 5);
        assert!(!compares(IMPORTS, &many, &[]));
    }

    #[test]
    fn whole_records_are_read_only_where_two_modules_can_clash() {
        let mut heads = six(DECLARED, &[]);
        assert!(heads.shares(&[true, true, false, false, false, false]));
        assert!(!heads.shares(&[true, false, false, true, true, true]));
        // The same theorem again is no clash.
        heads.take(0, declares(&[(NAME, Some([1, 1]))]));
        heads.take(1, declares(&[(NAME, Some([1, 1]))]));
        heads.suspects();
        assert!(!heads.shares(&[true; 6]));
        heads.take(1, declares(&[(NAME, Some([2, 2]))]));
        heads.suspects();
        assert!(heads.shares(&[true; 6]));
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
