//! Which unit turned out to read what another one makes. A plug-in may not know such a need.
//!
//! A project has few outputs, and its units ask about many paths, most of them the same ones. So this works out once for each
//! question whose output it falls on. An output at another path that comes later is compared with the questions alone.

use crate::facts::{Map, Numbers, QuestionNo, Set};
use crate::makers::parent;
use crate::message::{Ended, Kept, Question, Unit};
use crate::store::{Record, Store};
use crate::today::{AskerNo, Today};
use crate::world::{At, Ways, World};
use std::collections::{BTreeMap, BTreeSet};
use std::os::unix::ffi::OsStrExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;

/// The number of a unit that makes something.
type MakerNo = u32;

/// Set in the number of a maker of a place that the plug-in named ([`Unit::writes`]), and not of one that a result names.
/// A unit that reads such a place is ordered after it, which a read that only turned out so never is.
const SAID: MakerNo = 1 << 31;

/// The makers of a directory and of those above it. `None` where there is none, as for most.
type Above = Option<Rc<[MakerNo]>>;

/// A unit, and those from which it reads.
pub type ReadsFrom = (String, BTreeSet<String>);

/// On what the answers of the plug-in rest, and who asks for a unit.
pub struct Under<'e> {
    /// What was found.
    pub today: &'e Today,
    /// The asker of a unit.
    pub asker: &'e dyn Fn(&str) -> Option<AskerNo>,
}

/// For each asker the questions whose answers rest on nothing that a unit makes.
type Without = Map<Option<AskerNo>, Set<QuestionNo>>;

/// What was worked out of a question.
#[derive(Default)]
struct Compared {
    /// Where it asks. `None` where it asks about no path.
    at: Option<At>,
    /// The makers on whose outputs it falls, each once.
    falls: Vec<MakerNo>,
    /// The looks by which it asks there ([`Reads::turn`]).
    turn: u64,
}

impl Compared {
    /// Notes that there is an output of this maker at this path.
    fn add(&mut self, maker: MakerNo, made: &Path) {
        if let Some(at) = &self.at
            && !self.falls.contains(&maker)
            && at.places().any(|(at, has_below)| is_in(at, made) || has_below && is_in(made, at))
        {
            self.falls.push(maker);
        }
    }
}

/// Whether the one path is the other or below it. Both are as [`Path::components`] gives them, so their bytes say it.
fn is_in(one: &Path, other: &Path) -> bool {
    let (one, other) = (one.as_os_str().as_bytes(), other.as_os_str().as_bytes());
    one.strip_prefix(other).is_some_and(|rest| rest.is_empty() || rest[0] == b'/' || other.ends_with(b"/"))
}

/// The paths at which a write changes the answers of some questions, each with the places of its questions in their list.
#[derive(Default)]
pub struct Places(BTreeMap<PathBuf, Vec<usize>>);

impl Places {
    /// Those of the questions that ask there, or about no path.
    pub fn of<'q>(questions: impl Iterator<Item = Option<&'q At>>) -> Self {
        let mut places: BTreeMap<PathBuf, Vec<usize>> = BTreeMap::new();
        for (place, at) in questions.enumerate() {
            for (path, _) in at.into_iter().flat_map(At::places) {
                places.entry(path.to_owned()).or_default().push(place);
            }
        }
        Self(places)
    }

    /// The questions about what is at this path, above it or below it: whatever writes there can change their answers.
    pub fn at(&self, path: &Path) -> impl Iterator<Item = usize> {
        let path: PathBuf = path.components().collect();
        let above: Vec<&Vec<usize>> = path.ancestors().skip(1).filter_map(|above| self.0.get(above)).collect();
        let below = self.0.range(path.clone()..).take_while(move |(one, _)| one.starts_with(&path));
        above.into_iter().chain(below.map(|(_, places)| places)).flatten().copied()
    }
}

/// What the results of the store say of which path each unit makes, and what is worked out from that.
#[derive(Default)]
pub struct Reads {
    makers: Numbers<String>,
    /// How many records of each maker are in `made`. A store only gets more of them while it is open.
    taken: Map<MakerNo, usize>,
    /// The makers of each path of an output, each once. The bytes are those of the path as [`Path::components`] gives it, so
    /// what is below it begins with them and a slash. There are many paths, and most begin alike: to compare them part by part
    /// takes most of the time of a run in which nothing changed.
    made: BTreeMap<Vec<u8>, Vec<MakerNo>>,
    of: Map<QuestionNo, Compared>,
    /// Counts the looks that were used. A link can lead elsewhere with the next ones.
    turn: u64,
    /// The number of the looks of this turn, where they are kept.
    looks: Option<u64>,
    /// For each directory, who makes it or a directory above it.
    above: Map<Vec<u8>, Above>,
    /// How many questions were compared with the outputs.
    compared: usize,
    /// How often it went from an answer to what that rests on.
    walked: usize,
    /// Whether a call left the questions of its units out, as nobody made anything yet.
    left_out: bool,
}

impl Reads {
    /// The units that make something that each of these units asked about by its path when it ran, as far as the results of
    /// all these units say what each makes, and the plug-in where each writes ([`Unit::writes`]). Every result counts that a
    /// decision can use, since an older one can come back. Each with whether the plug-in says that it writes there.
    ///
    /// A question that falls on no path of its own counts by all on which its answer rests for this unit, which `under` says.
    ///
    /// A maker that was named in an earlier call still counts. Whoever orders the units leaves out one that is no more.
    pub fn of<'u>(
        &mut self,
        store: &Store,
        world: &World,
        units: &[Unit],
        makers: impl Iterator<Item = &'u str>,
        touched: &BTreeMap<String, Vec<PathBuf>>,
        under: &Under,
    ) -> BTreeMap<String, BTreeMap<String, bool>> {
        makers.for_each(|maker| self.take(store, world, maker));
        touched.iter().for_each(|(unit, paths)| self.take_touched(unit, paths));
        units.iter().for_each(|unit| self.take_writes(world, unit));
        let mut reads = BTreeMap::new();
        if self.made.is_empty() {
            self.left_out |= !units.is_empty();
            return reads;
        }
        let looks = world.looks_number();
        if looks.is_none() || looks != self.looks {
            (self.turn, self.looks) = (self.turn + 1, looks);
        }
        let (mut ways, mut without) = (Ways::new(world), Without::default());
        for unit in units {
            let (mut lists, mut found, mut rest) = (Set::default(), BTreeSet::<MakerNo>::new(), Vec::new());
            for list in records(store, &unit.unit).flat_map(|record| &record.notes) {
                // Records share lists.
                if !lists.insert(list.as_ptr()) {
                    continue;
                }
                for note in list.iter() {
                    let question = store.facts.notes.get(*note).question;
                    if self.of.get(&question).is_none_or(|one| one.turn != self.turn) {
                        self.compare(&mut ways, question, store.facts.questions.get(question));
                    }
                    found.extend(&self.of[&question].falls);
                    // An answer that a plug-in gives falls on no path of its own, and what it rests on can be an output
                    // of another unit. Then this unit reads from that one, and the run has to order them.
                    if self.of[&question].at.is_none() {
                        rest.push(question);
                    }
                }
            }
            found.extend(self.below(store, &mut ways, under, &unit.unit, rest, &mut without, true));
            let mut makers: BTreeMap<String, bool> = BTreeMap::new();
            for maker in found {
                let name = self.makers.get(maker & !SAID);
                if *name == unit.unit {
                    continue;
                }
                *makers.entry(name.clone()).or_default() |= maker & SAID != 0;
            }
            if !makers.is_empty() {
                reads.insert(unit.unit.clone(), makers);
            }
        }
        reads
    }

    /// The same for the answers of the plug-in alone: the makers of what these rest on. A path that was followed before is not
    /// followed again.
    pub fn of_answers(
        &mut self,
        store: &Store,
        world: &World,
        units: &[Unit],
        under: &Under,
    ) -> BTreeMap<String, BTreeSet<String>> {
        let mut reads = BTreeMap::new();
        if self.made.is_empty() {
            self.left_out |= !units.is_empty();
            return reads;
        }
        let (mut ways, mut without) = (Ways::new(world), Without::default());
        for unit in units {
            let notes = records(store, &unit.unit).flat_map(|record| &record.notes).flat_map(|list| list.iter());
            let asked: Set<QuestionNo> = notes.map(|note| store.facts.notes.get(*note).question).collect();
            let is_path = |question: &QuestionNo| self.of.get(question).is_some_and(|one| one.at.is_some());
            let asked = asked.into_iter().filter(|question| !is_path(question)).collect();
            let found = self.below(store, &mut ways, under, &unit.unit, asked, &mut without, false);
            let found =
                found.into_iter().map(|maker| self.makers.get(maker & !SAID)).filter(|maker| **maker != unit.unit);
            let found: BTreeSet<String> = found.cloned().collect();
            if !found.is_empty() {
                reads.insert(unit.unit.clone(), found);
            }
        }
        reads
    }

    /// The makers of all on which the answers to these questions rest, for this unit. A question that was compared before is
    /// compared again where `is_anew` and that was not with the looks of now. `without` has the questions below which nothing of
    /// a maker was, for the units of one call.
    #[allow(clippy::too_many_arguments)]
    fn below(
        &mut self,
        store: &Store,
        ways: &mut Ways,
        under: &Under,
        unit: &str,
        mut next: Vec<QuestionNo>,
        without: &mut Without,
        is_anew: bool,
    ) -> BTreeSet<MakerNo> {
        let asker = (under.asker)(unit);
        let walk = under.today.walk_layered(&store.facts, asker);
        let without = without.entry(asker).or_default();
        let (mut walked, mut found) = (Set::default(), BTreeSet::new());
        while let Some(question) = next.pop() {
            if without.contains(&question) || !walked.insert(question) {
                continue;
            }
            self.walked += 1;
            let from = next.len();
            walk.under(question, &mut next);
            for rest in &next[from..] {
                if self.of.get(rest).is_none_or(|one| is_anew && one.turn != self.turn) {
                    self.compare(ways, *rest, store.facts.questions.get(*rest));
                }
                found.extend(&self.of[rest].falls);
            }
        }
        if found.is_empty() {
            without.extend(walked);
        }
        found
    }

    /// How often it went from an answer to what that rests on.
    pub fn walked(&self) -> usize {
        self.walked
    }

    /// How many paths of outputs it knows, each once for each maker.
    pub fn paths(&self) -> usize {
        self.made.values().map(Vec::len).sum()
    }

    /// Whether each path that falls on an output of these makers still leads where it did when it was last followed. An output
    /// can be a link, or have one in it.
    pub fn lead_as_before<'u>(&self, store: &Store, world: &World, makers: impl Iterator<Item = &'u str>) -> bool {
        let makers: BTreeSet<&str> = makers.collect();
        let falls =
            |one: &Compared| one.falls.iter().any(|maker| makers.contains(self.makers.get(*maker & !SAID).as_str()));
        let mut ways = Ways::new(world);
        let mut on_them = self.of.iter().filter(|(_, one)| falls(one));
        on_them.all(|(question, one)| ways.of(store.facts.questions.get(*question)) == one.at)
    }

    /// Which of these makers make what is there, something above it, or something in it.
    pub fn makers_of<'u>(
        &mut self,
        store: &Store,
        world: &World,
        at: &At,
        makers: impl Iterator<Item = &'u str>,
    ) -> Vec<String> {
        makers.for_each(|maker| self.take(store, world, maker));
        let falls: BTreeSet<MakerNo> = self.falls(at).into_iter().map(|maker| maker & !SAID).collect();
        falls.into_iter().map(|maker| self.makers.get(maker).clone()).collect()
    }

    /// Each question that a record of a unit of an earlier call asks, with where it asks where that was worked out with the
    /// looks of now. `None` where a call left the questions of its units out.
    pub fn asked<'s>(&'s self, world: &World) -> Option<impl Iterator<Item = (QuestionNo, Option<Option<&'s At>>)>> {
        let now = world.looks_number().filter(|now| Some(*now) == self.looks);
        let is_now = move |one: &Compared| now.is_some() && one.turn == self.turn;
        (!self.left_out).then(|| self.of.iter().map(move |(no, one)| (*no, is_now(one).then_some(one.at.as_ref()))))
    }

    /// How many questions were compared with the outputs of the project, each time that it was done.
    pub fn compared(&self) -> usize {
        self.compared
    }

    /// Takes the paths that the results of this unit name.
    fn take(&mut self, store: &Store, world: &World, unit: &str) {
        let count = records(store, unit).count();
        let maker = self.makers.number(unit.to_owned());
        if self.taken.insert(maker, count) == Some(count) {
            return;
        }
        let done = records(store, unit).filter(|record| record.ended == Ended::Done);
        let mut ways = Ways::new(world);
        for kept in done.flat_map(|record| record.outputs.values()) {
            let Kept::Path(path, _) = kept else { continue };
            let Some(at) = world.places().at(path) else { continue };
            for at in ways.of_output(at).as_output() {
                self.add(maker, at);
            }
        }
    }

    /// Takes the places at which the plug-in says that a run of this unit, or of those that it makes, can write
    /// ([`Unit::writes`]), as if a result of it named them, with [`SAID`]. They count for who reads from whom, and for nothing
    /// else.
    fn take_writes(&mut self, world: &World, unit: &Unit) {
        if unit.writes.is_empty() {
            return;
        }
        let maker = self.makers.number(unit.unit.clone()) | SAID;
        let mut ways = Ways::new(world);
        for below in &unit.writes {
            let Some(at) = world.places().at(below) else { continue };
            for at in ways.of_output(at).as_output() {
                self.add(maker, at);
            }
        }
    }

    /// Takes the paths that a run of this unit wrote and that no output stands for ([`Ran::touched`](crate::message::Ran)).
    /// They are already as [`Ways::of_output`] gives them.
    fn take_touched(&mut self, unit: &str, paths: &[PathBuf]) {
        let maker = self.makers.number(unit.to_owned());
        for path in paths {
            self.add(maker, path);
        }
    }

    /// Notes that this maker makes what is at this path.
    fn add(&mut self, maker: MakerNo, made: &Path) {
        let makers = self.made.entry(made.as_os_str().as_bytes().to_vec()).or_default();
        if !makers.contains(&maker) {
            makers.push(maker);
            self.of.values_mut().for_each(|one| one.add(maker, made));
            self.above.clear();
        }
    }

    /// Works out on whose outputs this question falls by the looks of now: what is at its path is one, is in one, or has one
    /// in it.
    fn compare(&mut self, ways: &mut Ways, no: QuestionNo, question: &Question) {
        let at = ways.of(question);
        if let Some(known) = self.of.get_mut(&no).filter(|known| known.at == at) {
            known.turn = self.turn;
            return;
        }
        let falls = at.as_ref().map(|at| self.falls(at).into_iter().collect()).unwrap_or_default();
        self.compared += usize::from(at.is_some());
        self.of.insert(no, Compared { at, falls, turn: self.turn });
    }

    /// Who makes what is there or above it, or, where it asks about that, below it.
    fn falls(&mut self, at: &At) -> BTreeSet<MakerNo> {
        let mut falls = BTreeSet::new();
        for (path, has_below) in at.places() {
            let path = path.as_os_str().as_bytes();
            falls.extend(self.made.get(path).into_iter().flatten());
            falls.extend(parent(path).and_then(|parent| self.above(parent)).iter().flat_map(|above| above.iter()));
            if has_below {
                let mut begin = path.to_vec();
                if !path.is_empty() && !path.ends_with(b"/") {
                    begin.push(b'/');
                }
                let below = self.made.range(begin.clone()..).take_while(|(one, _)| one.starts_with(&begin));
                falls.extend(below.flat_map(|(_, makers)| makers));
            }
        }
        falls
    }

    /// Who makes this directory or one above it.
    fn above(&mut self, dir: &[u8]) -> Above {
        if let Some(above) = self.above.get(dir) {
            return above.clone();
        }
        let mut makers = parent(dir).and_then(|parent| self.above(parent));
        if let Some(own) = self.made.get(dir) {
            let all: BTreeSet<MakerNo> = makers.iter().flat_map(|above| above.iter()).chain(own).copied().collect();
            makers = Some(all.into_iter().collect());
        }
        self.above.insert(dir.to_vec(), makers.clone());
        makers
    }
}

/// Every record of a unit that a decision can use.
fn records<'s>(store: &'s Store, unit: &str) -> impl Iterator<Item = &'s Rc<Record>> {
    store.records(unit).iter().chain(store.older(unit))
}

#[cfg(test)]
mod tests {
    use super::*;

    const PATHS: [&str; 7] = ["a", "a/b", "a/b/c", "a-b", "a-b/c", "ab", "d/e"];

    /// Three outputs at each of these paths in each order, of two makers. All is asked after each of them, so that what was
    /// remembered before the next one came is asked too.
    #[test]
    fn it_finds_who_makes_something_there_as_a_look_at_each_path_does() {
        let root = std::env::temp_dir().join(format!("incremental-reads-{}", std::process::id()));
        let world = World::new(&root);
        let mut ways = Ways::new(&world);
        let questions = PATHS.iter().flat_map(|path| [Question::File, Question::Tree].map(|of| of((*path).to_owned())));
        let asked: Vec<At> = questions.map(|question| ways.of(&question).unwrap()).collect();
        let (places, count) = (PATHS.map(|path| root.join(path)), PATHS.len());
        let (mut found, mut free) = (0, 0);
        for number in 0..count.pow(3) * 8 {
            let (paths, makers) = (number % count.pow(3), number / count.pow(3));
            let mut reads = Reads::default();
            let mut all: Vec<(MakerNo, &Path)> = Vec::new();
            for turn in 0..3 {
                let made = &places[paths / count.pow(turn) % count];
                let maker = MakerNo::from(makers >> turn & 1 == 1);
                reads.add(maker, made);
                all.push((maker, made));
                for at in &asked {
                    let falls = |made: &Path| {
                        at.places().any(|(at, has_below)| at.starts_with(made) || has_below && made.starts_with(at))
                    };
                    let slow: BTreeSet<MakerNo> =
                        all.iter().filter(|(_, made)| falls(made)).map(|(maker, _)| *maker).collect();
                    let place = at.places().next();
                    assert_eq!(reads.falls(at), slow, "{place:?} among {all:?}");
                    found += usize::from(!slow.is_empty());
                    free += usize::from(slow.is_empty());
                }
            }
        }
        assert!(found > 10_000 && free > 10_000, "{found} {free}");
    }
}
