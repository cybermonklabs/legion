//! Which unit turned out to read what another one makes. A plug-in may not know such a need.
//!
//! A project has few outputs, and its units ask about many paths, most of them the same ones. So this works out once for each
//! question whose output it falls on. An output at another path that comes later is compared with the questions alone.

use crate::facts::{Map, Numbers, QuestionNo, Set};
use crate::message::{Ended, Kept, Question, Unit};
use crate::place::real_path;
use crate::store::{Record, Store};
use crate::world::World;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::os::unix::ffi::OsStrExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;

/// The number of a unit that makes something.
type MakerNo = u32;

/// The makers of a directory and of those above it. `None` where there is none, as for most.
type Above = Option<Rc<[MakerNo]>>;

/// What was worked out of a question.
#[derive(Default)]
struct Compared {
    /// Its path, and whether it asks about what is below that too. `None` where it asks about no path.
    at: Option<(PathBuf, bool)>,
    /// The makers on whose outputs it falls, each once.
    falls: Vec<MakerNo>,
}

impl Compared {
    /// Notes that there is an output of this maker at this path.
    fn add(&mut self, maker: MakerNo, made: &Path) {
        if let Some((at, has_below)) = &self.at
            && !self.falls.contains(&maker)
            && (is_in(at, made) || *has_below && is_in(made, at))
        {
            self.falls.push(maker);
        }
    }
}

/// The path that a question asks about, where it does, and whether it asks about what is below that too.
fn asks_at(question: &Question) -> Option<(&str, bool)> {
    match question {
        Question::File(path) | Question::Link(path) | Question::May(path, _) => Some((path, false)),
        Question::Dir(path) | Question::DirWithout(path, _) | Question::OthersIn(path, _) | Question::Tree(path) => {
            Some((path, true))
        }
        _ => None,
    }
}

/// Whether the one path is the other or below it. Both are as [`Path::components`] gives them, so their bytes say it.
fn is_in(one: &Path, other: &Path) -> bool {
    let (one, other) = (one.as_os_str().as_bytes(), other.as_os_str().as_bytes());
    one.strip_prefix(other).is_some_and(|rest| rest.is_empty() || rest[0] == b'/' || other.ends_with(b"/"))
}

/// The paths that some questions ask about, each with the places of its questions in their list.
#[derive(Default)]
pub struct Places(BTreeMap<PathBuf, Vec<usize>>);

impl Places {
    /// Those of these questions.
    pub fn of<'q>(world: &World, questions: impl Iterator<Item = &'q Question>) -> Self {
        let mut places: BTreeMap<PathBuf, Vec<usize>> = BTreeMap::new();
        for (place, question) in questions.enumerate() {
            if let Some((path, _)) = asks_at(question) {
                places.entry(world.place(path).components().collect()).or_default().push(place);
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
    /// The makers of each path of an output.
    made: BTreeMap<PathBuf, BTreeSet<MakerNo>>,
    of: Map<QuestionNo, Compared>,
    /// For each directory, who makes it or a directory above it.
    above: HashMap<PathBuf, Above>,
    /// How many questions were compared with the outputs.
    compared: usize,
}

impl Reads {
    /// The units that make something that each of these units asked about by its path when it ran, as far as the results of
    /// all these units say what each makes. Every result counts that a decision can use, since an older one can come back.
    ///
    /// A maker that was named in an earlier call still counts. Whoever orders the units leaves out one that is no more.
    pub fn of<'u>(
        &mut self,
        store: &Store,
        world: &World,
        units: &[Unit],
        makers: impl Iterator<Item = &'u str>,
    ) -> BTreeMap<String, BTreeSet<String>> {
        makers.for_each(|maker| self.take(store, world, maker));
        let mut reads = BTreeMap::new();
        if self.made.is_empty() {
            return reads;
        }
        for unit in units {
            let (mut lists, mut found) = (Set::default(), BTreeSet::new());
            for list in records(store, &unit.unit).flat_map(|record| &record.notes) {
                // Records share lists.
                if !lists.insert(list.as_ptr()) {
                    continue;
                }
                for note in list.iter() {
                    let question = store.facts.notes.get(*note).question;
                    let compared = match self.of.get(&question) {
                        Some(compared) => compared,
                        None => {
                            let compared = self.compare(world, store.facts.questions.get(question));
                            self.of.entry(question).or_insert(compared)
                        }
                    };
                    found.extend(&compared.falls);
                }
            }
            let found = found.into_iter().map(|maker| self.makers.get(maker)).filter(|maker| **maker != unit.unit);
            let found: BTreeSet<String> = found.cloned().collect();
            if !found.is_empty() {
                reads.insert(unit.unit.clone(), found);
            }
        }
        reads
    }

    /// Which of these makers make what this question asks about, something above it, or something in it: a directory is there
    /// once something is in it.
    ///
    /// A path can lead to an output and say nothing of it, by a link to it or by a link on the way. So, where no output is at
    /// the path as it reads, where it leads is looked at too. That look is taken once for a question of the load of the host,
    /// which is where this is asked, and not at all for a project whose paths lead where they say.
    pub fn makers_of<'u>(
        &mut self,
        store: &Store,
        world: &World,
        question: &Question,
        makers: impl Iterator<Item = &'u str>,
    ) -> Vec<String> {
        makers.for_each(|maker| self.take(store, world, maker));
        let Some((path, _)) = asks_at(question) else { return Vec::new() };
        let (at, mut falls) = self.falls(world, path, true);
        if falls.is_empty()
            && let Some(leads_to) = real_path(&at).filter(|leads_to| *leads_to != at)
        {
            falls = self.falls_at(leads_to, true).1;
        }
        falls.into_iter().map(|maker| self.makers.get(maker).clone()).collect()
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
        for kept in done.flat_map(|record| record.outputs.values()) {
            if let Kept::Path(path, _) = kept
                && let Some(at) = world.places().at(path)
            {
                let at: PathBuf = at.components().collect();
                if self.made.entry(at.clone()).or_default().insert(maker) {
                    self.of.values_mut().for_each(|one| one.add(maker, &at));
                    self.above.clear();
                }
            }
        }
    }

    /// On whose outputs this question falls: what is at its path is one, is in one, or has one in it.
    fn compare(&mut self, world: &World, question: &Question) -> Compared {
        let Some((path, has_below)) = asks_at(question) else { return Compared::default() };
        self.compared += 1;
        let (path, falls) = self.falls(world, path, has_below);
        Compared { at: Some((path, has_below)), falls: falls.into_iter().collect() }
    }

    /// Who makes what is at this path or above it, or, where `has_below` says so, below it; with the path from the root.
    fn falls(&mut self, world: &World, path: &str, has_below: bool) -> (PathBuf, BTreeSet<MakerNo>) {
        self.falls_at(world.place(path).components().collect(), has_below)
    }

    /// The same, where the path from the root is worked out already.
    fn falls_at(&mut self, path: PathBuf, has_below: bool) -> (PathBuf, BTreeSet<MakerNo>) {
        let mut falls: BTreeSet<MakerNo> = self.made.get(&path).into_iter().flatten().copied().collect();
        falls.extend(path.parent().and_then(|parent| self.above(parent)).iter().flat_map(|above| above.iter()));
        if has_below {
            let below = self.made.range(path.clone()..).take_while(|(one, _)| one.starts_with(&path));
            falls.extend(below.flat_map(|(_, makers)| makers));
        }
        (path, falls)
    }

    /// Who makes this directory or one above it.
    fn above(&mut self, dir: &Path) -> Above {
        if let Some(above) = self.above.get(dir) {
            return above.clone();
        }
        let mut makers = dir.parent().and_then(|parent| self.above(parent));
        if let Some(own) = self.made.get(dir) {
            let all: BTreeSet<MakerNo> = makers.iter().flat_map(|above| above.iter()).chain(own).copied().collect();
            makers = Some(all.into_iter().collect());
        }
        self.above.insert(dir.to_owned(), makers.clone());
        makers
    }
}

/// Every record of a unit that a decision can use.
fn records<'s>(store: &'s Store, unit: &str) -> impl Iterator<Item = &'s Rc<Record>> {
    store.records(unit).iter().chain(store.older(unit))
}
