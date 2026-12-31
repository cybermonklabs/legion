//! Which unit turned out to read what another one makes. A plug-in may not know such a need.
//!
//! A project has few outputs, and its units ask about many paths, most of them the same ones. So this works out once for each
//! question whose output it falls on. An output at another path that comes later is compared with the questions alone.

use crate::facts::{Map, NoteNo, Numbers, QuestionNo, Set};
use crate::left;
use crate::makers::parent;
use crate::message::{Ended, Kept, Question, Unit};
use crate::place::Below;
use crate::store::Store;
use crate::today::{AskerNo, Grounds, Today};
use crate::world::{At, Ways, World, is_as_parts, path_of};
use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsStr;
use std::ops::Bound;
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

/// The units from which each unit reads, each with whether the plug-in says that it writes there ([`Unit::writes`]).
pub type WhoReads = BTreeMap<String, BTreeMap<String, bool>>;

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

/// On what the answers of the plug-in rest, for whoever asks.
pub struct Rests<'e, A> {
    /// The asker of a unit, where it has one.
    pub asker_of: A,
    /// What was found.
    pub today: &'e Today,
}

/// The outputs, each at its path, with who makes it. The bytes are those of the path as [`Path::components`] gives it.
///
/// A project has many outputs, many of them in one directory, and hardly a question is about one of them. So they lie by
/// directory, and the names in one are sorted out once a question asks there.
#[derive(Default)]
struct Made {
    /// The number of each directory in which an output is, by its path.
    dirs: Map<Rc<[u8]>, DirNo>,
    /// By the number of the directory.
    in_dir: Vec<InDir>,
    /// The directories in the order of their paths, so that all below one lie side by side behind `directory/`. It is there
    /// once a question asked what is below its path.
    in_order: Option<BTreeMap<Rc<[u8]>, DirNo>>,
    /// Gets larger with each path that was not known of its maker.
    count: usize,
}

/// The outputs in one directory.
struct InDir {
    path: Rc<[u8]>,
    /// The makers of each output by its name, each once.
    named: Map<Vec<u8>, Vec<MakerNo>>,
    /// Outputs that are not in `named` yet, as each result names them: the name of each lies in `names` right behind that of
    /// the one before it, up to this place.
    waiting: Vec<(MakerNo, usize)>,
    names: Vec<u8>,
}

impl InDir {
    /// The outputs with none that waits.
    fn named(&mut self) -> &mut Map<Vec<u8>, Vec<MakerNo>> {
        let mut begin = 0;
        for (maker, end) in std::mem::take(&mut self.waiting) {
            add_to(&mut self.named, &self.names[begin..end], maker);
            begin = end;
        }
        self.names = Vec::new();
        &mut self.named
    }
}

/// Notes that this maker makes what has this name. False where that was known.
fn add_to(named: &mut Map<Vec<u8>, Vec<MakerNo>>, name: &[u8], maker: MakerNo) -> bool {
    match named.get_mut(name) {
        Some(makers) if makers.contains(&maker) => return false,
        Some(makers) => makers.push(maker),
        None => drop(named.insert(name.to_vec(), vec![maker])),
    }
    true
}

/// The number of a directory with outputs.
type DirNo = u32;

/// A path as its directory and its name. The root of the file system and the empty path have no name.
fn split(path: &[u8]) -> (&[u8], &[u8]) {
    let Some(dir) = parent(path) else { return (path, b"") };
    let name = &path[dir.len()..];
    (dir, name.strip_prefix(b"/").filter(|_| dir != b"/").unwrap_or(name))
}

impl Made {
    /// The number of this directory.
    fn dir(&mut self, dir: &[u8]) -> DirNo {
        if let Some(number) = self.dirs.get(dir) {
            return *number;
        }
        let number = DirNo::try_from(self.in_dir.len()).expect("fewer than 2^32 directories");
        let dir: Rc<[u8]> = dir.into();
        self.in_dir.push(InDir { path: dir.clone(), named: Map::default(), waiting: Vec::new(), names: Vec::new() });
        if let Some(in_order) = &mut self.in_order {
            in_order.insert(dir.clone(), number);
        }
        self.dirs.insert(dir, number);
        number
    }

    /// Notes that this maker makes what has this name in that directory. False where that was known.
    fn add(&mut self, dir: DirNo, name: &[u8], maker: MakerNo) -> bool {
        let is_new = add_to(self.in_dir[dir as usize].named(), name, maker);
        self.count += usize::from(is_new);
        is_new
    }

    /// The same where nobody has to know whether that was known.
    fn add_first(&mut self, dir: DirNo, name: &[u8], maker: MakerNo) {
        let of_dir = &mut self.in_dir[dir as usize];
        of_dir.names.extend_from_slice(name);
        of_dir.waiting.push((maker, of_dir.names.len()));
        self.count += 1;
    }

    /// The makers of what is at this path.
    fn at(&mut self, path: &[u8]) -> &[MakerNo] {
        let (dir, name) = split(path);
        let Some(dir) = self.dirs.get(dir) else { return &[] };
        self.in_dir[*dir as usize].named().get(name).map_or(&[], Vec::as_slice)
    }

    /// The makers of what is below this path.
    fn below(&mut self, path: &[u8]) -> impl Iterator<Item = MakerNo> {
        let dirs = &self.dirs;
        let in_order =
            self.in_order.get_or_insert_with(|| dirs.iter().map(|(dir, number)| (dir.clone(), *number)).collect());
        let mut begin = path.to_vec();
        if !path.is_empty() && !path.ends_with(b"/") {
            begin.push(b'/');
        }
        // What is right in it has its path as the directory. The root ends with a slash, and is behind itself.
        let own = self.dirs.get(path).filter(|_| !path.starts_with(&begin)).copied();
        let from = in_order.range::<[u8], _>((Bound::Included(begin.as_slice()), Bound::Unbounded));
        let below = from.take_while(move |(dir, _)| dir.starts_with(&begin));
        let dirs = own.into_iter().chain(below.map(|(_, number)| *number));
        dirs.flat_map(|dir| {
            let of_dir = &self.in_dir[dir as usize];
            of_dir.named.values().flatten().chain(of_dir.waiting.iter().map(|(maker, _)| maker))
        })
        .copied()
    }
}

/// The directories of the outputs that are taken in one call, each looked at once: which it is, and where a link leads it. So
/// it is for one moment, as [`Ways`] is.
struct Dirs<'s, 'w> {
    world: &'w World,
    ways: Ways<'w>,
    /// By the place and the path below it, as the results name them. `None` where that text is not the path itself.
    known: Map<(&'s str, &'s str), Option<Vec<DirNo>>>,
}

impl<'s, 'w> Dirs<'s, 'w> {
    fn new(world: &'w World) -> Self {
        Self { world, ways: Ways::new(world), known: Map::default() }
    }

    /// The directories in which this output is, as it is written and where a link leads that, and its name. `None` where its
    /// text does not say the directory and the name.
    fn of(&mut self, made: &mut Made, output: &'s Below) -> Option<(&[DirNo], &'s str)> {
        let (dir, name) = output.path.rsplit_once('/').unwrap_or(("", &output.path));
        if matches!(name, "" | "." | "..") || output.path.starts_with('/') {
            return None;
        }
        let (world, ways) = (self.world, &mut self.ways);
        let dirs = self.known.entry((&output.place, dir)).or_insert_with(|| {
            let mut at = world.places().at(&Below { place: output.place.clone(), path: dir.to_owned() })?;
            if dir.is_empty() {
                // A path below a place with nothing after it ends with a slash.
                at = at.components().collect();
            }
            if !is_as_parts(at.as_os_str().as_bytes()) {
                return None;
            }
            let way = ways.of_dir(&at);
            let ends = [at.as_path()].into_iter().chain(way.as_deref().map(crate::world::Way::end));
            Some(ends.map(|dir| made.dir(dir.as_os_str().as_bytes())).collect())
        });
        Some((dirs.as_deref()?, name))
    }
}

/// What was worked out in one call of the questions of its units. Nobody writes a record or gives an answer during it, so what a
/// question falls on is the same for each unit with the same asker. The next call works it out again.
struct Known {
    /// By the number of a question, the place in `groups` of what it falls on for a unit without an asker, or [`OPEN`].
    without_asker: Vec<u32>,
    /// The same for the askers.
    of_asker: Map<(AskerNo, QuestionNo), u32>,
    /// The makers on whose outputs a question falls, itself or through what its answer rests on. The first group is empty: most
    /// questions fall on none.
    groups: Vec<Vec<MakerNo>>,
}

/// A question that no unit of this call asked yet.
const OPEN: u32 = u32::MAX;

impl Known {
    fn new(questions: usize) -> Self {
        Self { without_asker: vec![OPEN; questions], of_asker: Map::default(), groups: vec![Vec::new()] }
    }

    /// What this question falls on, where that is known.
    fn get(&self, asker: Option<AskerNo>, question: QuestionNo) -> Option<&[MakerNo]> {
        let group = match asker {
            None => self.without_asker[question as usize],
            Some(asker) => self.of_asker.get(&(asker, question)).copied().unwrap_or(OPEN),
        };
        (group != OPEN).then(|| self.groups[group as usize].as_slice())
    }

    fn keep(&mut self, asker: Option<AskerNo>, question: QuestionNo, falls: Vec<MakerNo>) {
        let group = if falls.is_empty() { 0 } else { u32::try_from(self.groups.len()).expect("fewer than 2^32") };
        if group > 0 {
            self.groups.push(falls);
        }
        match asker {
            None => self.without_asker[question as usize] = group,
            Some(asker) => drop(self.of_asker.insert((asker, question), group)),
        }
    }
}

/// What the results of the store say of which path each unit makes, and what is worked out from that.
#[derive(Default)]
pub struct Reads {
    makers: Numbers<String>,
    /// How many records of each maker are in `made`, and how often the store had forgotten some by then: after that, as many
    /// can be other ones.
    taken: Map<MakerNo, (usize, u64)>,
    /// Those of them of which one result had a file where the next older one has nothing, or a link where that has something else
    /// ([`Reads::last_of_equals`]).
    unlike: Set<MakerNo>,
    made: Made,
    /// What was worked out of each question about a path. The others fall on none of their own.
    of: Map<QuestionNo, Compared>,
    /// Counts the looks that were used. A link can lead elsewhere with the next ones.
    turn: u64,
    /// The number of the looks of this turn, where they are kept.
    looks: Option<u64>,
    /// For each directory, who makes it or a directory above it.
    above: Map<Vec<u8>, Above>,
    /// How many questions were compared with the outputs.
    compared: usize,
    /// How many answers and paths it went through to see on what an answer rests.
    walked: usize,
    /// Whether a call left the questions of its units out, as nobody made anything yet.
    left_out: bool,
}

impl Reads {
    /// The units that make something that each of these units asked about by its path when it ran, as far as the results of
    /// all these units say what each makes, and the plug-in where each writes ([`Unit::writes`]). Every result counts that a
    /// decision can use, since an older one can come back. Each with whether the plug-in says that it writes there.
    ///
    /// A question that falls on no path of its own counts by all on which its answer rests, which `rests` says.
    ///
    /// A maker that was named in an earlier call still counts. Whoever orders the units leaves out one that is no more.
    pub fn of<'u>(
        &mut self,
        store: &Store,
        world: &World,
        units: &[Unit],
        makers: impl Iterator<Item = &'u str>,
        touched: &BTreeMap<String, Vec<PathBuf>>,
        rests: &Rests<impl Fn(&str) -> Option<AskerNo>>,
    ) -> WhoReads {
        self.take_all(store, world, makers);
        touched.iter().for_each(|(unit, paths)| self.take_touched(unit, paths));
        units.iter().for_each(|unit| self.take_writes(world, unit));
        let mut reads = BTreeMap::new();
        if self.made.count == 0 {
            self.left_out |= !units.is_empty();
            return reads;
        }
        let looks = world.looks_number();
        if looks.is_none() || looks != self.looks {
            (self.turn, self.looks) = (self.turn + 1, looks);
        }
        let (mut ways, mut known) = (Ways::new(world), Known::new(store.facts.questions.len()));
        let (mut lists, mut found): (Vec<&[NoteNo]>, Vec<MakerNo>) = (Vec::new(), Vec::new());
        for unit in units {
            let asker = (rests.asker_of)(&unit.unit);
            // Records share lists.
            lists.extend(store.all(&unit.unit).iter().flat_map(|record| &record.notes).map(|list| &**list));
            lists.sort_unstable_by_key(|list| list.as_ptr());
            lists.dedup_by_key(|list| list.as_ptr());
            for note in lists.drain(..).flatten() {
                let question = store.facts.notes.get(*note).question;
                if known.get(asker, question).is_none() {
                    // An answer that a plug-in gives falls on no path of its own, and what it rests on can be an output of
                    // another unit. Then this unit reads from that one, and the run has to order them.
                    if path_of(store.facts.questions.get(question)).is_none() {
                        let grounds = rests.today.layered_grounds(&store.facts, asker);
                        self.below(&grounds, (asker, question), &mut known, |reads, no| {
                            reads.compared_now(store, &mut ways, no).to_vec()
                        });
                    } else {
                        known.keep(asker, question, self.compared_now(store, &mut ways, question).to_vec());
                    }
                }
                found.extend(known.get(asker, question).into_iter().flatten());
            }
            found.sort_unstable();
            found.dedup();
            let mut makers: BTreeMap<String, bool> = BTreeMap::new();
            for maker in found.drain(..) {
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
    pub fn of_answers<'u>(
        &mut self,
        store: &Store,
        world: &World,
        mut units: impl Iterator<Item = &'u Unit>,
        rests: &Rests<impl Fn(&str) -> Option<AskerNo>>,
    ) -> BTreeMap<String, BTreeSet<String>> {
        let mut reads = BTreeMap::new();
        if self.made.count == 0 {
            self.left_out |= units.next().is_some();
            return reads;
        }
        let (mut ways, mut known) = (Ways::new(world), Known::new(store.facts.questions.len()));
        for unit in units {
            let asker = (rests.asker_of)(&unit.unit);
            let mut found: BTreeSet<MakerNo> = BTreeSet::new();
            for note in store.all(&unit.unit).iter().flat_map(|record| &record.notes).flat_map(|list| list.iter()) {
                let question = store.facts.notes.get(*note).question;
                // A path that the unit asked about itself does not count here.
                if path_of(store.facts.questions.get(question)).is_some() {
                    continue;
                }
                if known.get(asker, question).is_none() {
                    let grounds = rests.today.layered_grounds(&store.facts, asker);
                    self.below(&grounds, (asker, question), &mut known, |reads, no| {
                        reads.compared(store, &mut ways, no).to_vec()
                    });
                }
                found.extend(known.get(asker, question).into_iter().flatten());
            }
            let found =
                found.into_iter().map(|maker| self.makers.get(maker & !SAID)).filter(|maker| **maker != unit.unit);
            let found: BTreeSet<String> = found.cloned().collect();
            if !found.is_empty() {
                reads.insert(unit.unit.clone(), found);
            }
        }
        reads
    }

    /// Works out on whose outputs that falls on which the answer to this question rests, and keeps it in `known`. What is known is
    /// not gone through again: a package rests on those that it imports, and a unit asks about all of them. Where all of it falls
    /// on none, that is so for each question on the way too. `compared` gives on whose outputs a question falls by itself.
    fn below(
        &mut self,
        grounds: &Grounds,
        (asker, question): (Option<AskerNo>, QuestionNo),
        known: &mut Known,
        mut compared: impl FnMut(&mut Self, QuestionNo) -> Vec<MakerNo>,
    ) {
        let (mut next, mut seen, mut falls) = (vec![question], Set::default(), Vec::new());
        while let Some(question) = next.pop() {
            if let Some(all) = known.get(asker, question) {
                falls.extend(all);
                continue;
            }
            if seen.insert(question) {
                self.walked += 1;
                falls.extend(compared(self, question));
                grounds.of(question, &mut next);
            }
        }
        if falls.is_empty() {
            seen.into_iter().for_each(|question| known.keep(asker, question, Vec::new()));
        } else {
            falls.sort_unstable();
            falls.dedup();
            known.keep(asker, question, falls);
        }
    }

    /// How many answers and paths it went through on the way from an answer to what that rests on.
    pub fn count_walked(&self) -> usize {
        self.walked
    }

    /// A number that gets larger with each path of an output that was not known of its maker.
    pub fn paths(&self) -> usize {
        self.made.count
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
        self.take_all(store, world, makers);
        let falls: BTreeSet<MakerNo> = self.falls(at).into_iter().map(|maker| maker & !SAID).collect();
        falls.into_iter().map(|maker| self.makers.get(maker).clone()).collect()
    }

    /// Each question about a path that a record of a unit of an earlier call asks, or on which an answer in one rests, with where
    /// it asks where that was worked out with the looks of now. `None` where a call left the questions of its units out.
    pub fn asked<'s>(&'s self, world: &World) -> Option<impl Iterator<Item = (QuestionNo, Option<Option<&'s At>>)>> {
        let now = world.looks_number().filter(|now| Some(*now) == self.looks);
        let is_now = move |one: &Compared| now.is_some() && one.turn == self.turn;
        (!self.left_out).then(|| self.of.iter().map(move |(no, one)| (*no, is_now(one).then_some(one.at.as_ref()))))
    }

    /// How many questions were compared with the outputs of the project, each time that it was done.
    pub fn count_compared(&self) -> usize {
        self.compared
    }

    /// Takes the paths that the results of these units name.
    fn take_all<'u>(&mut self, store: &Store, world: &World, units: impl Iterator<Item = &'u str>) {
        let mut dirs = Dirs::new(world);
        let is_first = self.taken.is_empty() && self.of.is_empty();
        units.for_each(|unit| self.take(store, &mut dirs, unit, is_first));
    }

    /// Takes the paths that the results of this unit name. `is_first` where no question was compared with an output yet.
    fn take<'s>(&mut self, store: &'s Store, dirs: &mut Dirs<'s, '_>, unit: &str, is_first: bool) {
        let records = store.all(unit);
        let maker = self.makers.number(unit.to_owned());
        let taken = (records.len(), store.times_forgotten());
        if self.taken.insert(maker, taken) == Some(taken) {
            return;
        }
        // Nearly all results of a unit have their outputs at the same places, and of those that follow each other and do so one says
        // it all. The paths are at hand here, as this goes through all of them.
        let (mut newer, mut is_unlike, mut is_taken): (Option<&BTreeMap<String, Kept>>, _, _) = (None, false, false);
        let mut done = Vec::new();
        for record in records {
            if let Some(newer) = newer.replace(&record.outputs)
                && !left::are_alike(newer, &record.outputs)
            {
                is_unlike = is_unlike || !left::leaves_nothing(newer, &record.outputs);
                is_taken = false;
            }
            if record.ended == Ended::Done && !std::mem::replace(&mut is_taken, true) {
                done.push(&record.outputs);
            }
        }
        match is_unlike {
            false => self.unlike.remove(&maker),
            true => self.unlike.insert(maker),
        };
        for kept in done.into_iter().flat_map(BTreeMap::values) {
            let Kept::Path(path, _) = kept else { continue };
            if let Some((places, name)) = dirs.of(&mut self.made, path) {
                for dir in places {
                    if is_first {
                        self.add_first(maker, *dir, name.as_bytes());
                    } else {
                        self.add_in(maker, *dir, name.as_bytes());
                    }
                }
                continue;
            }
            let Some(at) = dirs.world.places().at(path) else { continue };
            for at in dirs.ways.of_output(at).as_output() {
                self.add(maker, at);
            }
        }
    }

    /// The outputs of the oldest result of this unit, where none of the others left a file at a place where that one has nothing.
    /// So what this one left, all of them did. `None` where that is not so, or where it was not looked at since the last result
    /// came or one went.
    pub fn last_of_equals<'s>(&self, store: &'s Store, unit: &str) -> Option<&'s BTreeMap<String, Kept>> {
        let (records, maker) = (store.all(unit), self.makers.find(&unit.to_owned())?);
        let is_known = self.taken.get(&maker) == Some(&(records.len(), store.times_forgotten()));
        records.last().filter(|_| is_known && !self.unlike.contains(&maker)).map(|record| &record.outputs)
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
        let (dir, name) = split(made.as_os_str().as_bytes());
        let dir = self.made.dir(dir);
        self.add_in(maker, dir, name);
    }

    /// The same as [`Reads::add_in`] where no question was compared with an output yet.
    fn add_first(&mut self, maker: MakerNo, dir: DirNo, name: &[u8]) {
        self.above.clear();
        self.made.add_first(dir, name, maker);
    }

    /// Notes that this maker makes what has this name in that directory.
    fn add_in(&mut self, maker: MakerNo, dir: DirNo, name: &[u8]) {
        if !self.made.add(dir, name, maker) {
            return;
        }
        self.above.clear();
        if self.of.is_empty() {
            return;
        }
        let made = Path::new(OsStr::from_bytes(&self.made.in_dir[dir as usize].path)).join(OsStr::from_bytes(name));
        self.of.values_mut().for_each(|one| one.add(maker, &made));
    }

    /// On whose outputs this question falls by the looks of now: what is at its path is one, is in one, or has one in it. One
    /// that is about no path falls on none.
    fn compared_now(&mut self, store: &Store, ways: &mut Ways, no: QuestionNo) -> &[MakerNo] {
        let question = store.facts.questions.get(no);
        if path_of(question).is_none() {
            return &[];
        }
        if self.of.get(&no).is_none_or(|one| one.turn != self.turn) {
            self.compare(ways, no, question);
        }
        &self.of[&no].falls
    }

    /// The same by the looks with which it was worked out last.
    fn compared(&mut self, store: &Store, ways: &mut Ways, no: QuestionNo) -> &[MakerNo] {
        let question = store.facts.questions.get(no);
        if path_of(question).is_none() {
            return &[];
        }
        if !self.of.contains_key(&no) {
            self.compare(ways, no, question);
        }
        &self.of[&no].falls
    }

    /// Works out on whose outputs this question falls by the looks of now.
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
            falls.extend(self.made.at(path));
            falls.extend(parent(path).and_then(|parent| self.above(parent)).iter().flat_map(|above| above.iter()));
            if has_below {
                falls.extend(self.made.below(path));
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
        let own = self.made.at(dir);
        if !own.is_empty() {
            let all: BTreeSet<MakerNo> = makers.iter().flat_map(|above| above.iter()).chain(own).copied().collect();
            makers = Some(all.into_iter().collect());
        }
        self.above.insert(dir.to_vec(), makers.clone());
        makers
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::store::Record;

    const PATHS: [&str; 7] = ["a", "a/b", "a/b/c", "a-b", "a-b/c", "ab", "d/e"];

    /// Answers of the plug-in: `rests` has who asks, the question, and on which ones the answer rests that this one gets.
    fn answers(rests: &[(Option<AskerNo>, QuestionNo, &[QuestionNo])]) -> Today {
        let mut today = Today::default();
        rests.iter().for_each(|(asker, question, on)| today.answer_rests_on((*asker, *question), on));
        today
    }

    /// `1` rests on `2`, and that on `3`, which falls on the output of the maker 7. `4` rests on `5` and that on `6`, which fall on
    /// none. In whichever order they are asked about, each has what lies below it, and what was found once is not gone through again.
    #[test]
    fn what_is_known_of_a_question_is_what_lies_below_it_in_whichever_order_they_are_asked_about() {
        let today = answers(&[(None, 1, &[2]), (None, 2, &[3]), (None, 4, &[5]), (None, 5, &[6])]);
        // Each with its steps. From above, 2 is gone through twice and 3 three times, since what falls on an output is only known of
        // the question that was asked; 5 and 6 are known to have nothing. From below, each is gone through once.
        for (order, steps) in [([1, 2, 3, 4, 5, 6], 9), ([2, 1, 3, 5, 4, 6], 7), ([6, 5, 4, 3, 2, 1], 6)] {
            let (mut reads, mut known) = (Reads::default(), Known::new(8));
            for question in order {
                let falls = |_: &mut Reads, no: QuestionNo| if no == 3 { vec![7] } else { Vec::new() };
                reads.below(&today.grounds(None), (None, question), &mut known, falls);
            }
            let all = [1, 2, 3, 4, 5, 6].map(|question| known.get(None, question).map(<[MakerNo]>::to_vec));
            let (makes, none) = (Some(vec![7]), Some(Vec::new()));
            assert_eq!(all, [makes.clone(), makes.clone(), makes, none.clone(), none.clone(), none], "{order:?}");
            assert_eq!(reads.count_walked(), steps, "{order:?}");
        }
    }

    /// The same question rests on what another unit makes for one asker, and on nothing for the other one.
    #[test]
    fn what_is_known_for_one_asker_is_not_known_for_another_one() {
        let today = answers(&[(Some(0), 1, &[3]), (Some(1), 1, &[])]);
        for order in [[0, 1], [1, 0]] {
            let (mut reads, mut known) = (Reads::default(), Known::new(8));
            for asker in order {
                assert_eq!(known.get(Some(asker), 1), None, "{asker} did not ask yet");
                let falls = |_: &mut Reads, no: QuestionNo| if no == 3 { vec![7] } else { Vec::new() };
                reads.below(&today.grounds(Some(asker)), (Some(asker), 1), &mut known, falls);
            }
            assert_eq!([0, 1].map(|asker| known.get(Some(asker), 1).unwrap().len()), [1, 0], "{order:?}");
        }
    }

    /// Where nobody made anything yet, no question is compared. So nobody may take those that were compared for all there are.
    #[test]
    fn where_nobody_made_anything_it_does_not_say_that_all_questions_were_compared() {
        let dir = std::env::temp_dir().join(format!("incremental-reads-none-{}", std::process::id()));
        let (store, today) = (Store::open(&dir).unwrap(), Today::default());
        let world = World::new(&dir);
        let rests = Rests { asker_of: |_: &str| None, today: &today };
        let mut reads = Reads::default();
        assert!(reads.of_answers(&store, &world, [].iter(), &rests).is_empty() && !reads.left_out);
        let unit: Unit = serde_json::from_value(serde_json::json!({ "unit": "a" })).unwrap();
        assert!(reads.of_answers(&store, &world, [unit].iter(), &rests).is_empty() && reads.left_out);
        drop(store);
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// Four results of a unit in each order, each with one of these outputs, whole or not. What is taken of them is what each whole
    /// one has, also where one between two alike ones has something else or is not whole.
    #[test]
    fn of_results_with_the_same_places_nothing_is_lost() {
        let root = std::env::temp_dir().join(format!("incremental-reads-alike-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let path = |path: &str, content: &str| (path.to_owned(), Kept::Path(path.into(), content.to_owned()));
        let kinds = [
            vec![path("out/a", "1")],
            vec![path("out/a", "2"), path("out/b", "1")],
            vec![path("out/b", "1")],
            vec![("text".to_owned(), Kept::Text("1".to_owned()))],
        ];
        let count = kinds.len() * 2;
        let mut unlike = 0;
        for number in 0..count.pow(4) {
            let dir = root.join(number.to_string());
            let (mut store, world) = (Store::open(&dir).unwrap(), World::new(&root));
            let maker = Rc::new(crate::store::Maker::default());
            let may = Question::MayKeep("a".to_owned());
            let first: Rc<[NoteNo]> = [may, Question::Asks("a".to_owned())]
                .map(|question| store.facts.note(question, crate::message::Answer::Absent))
                .into();
            let results: Vec<(usize, bool)> =
                (0..4).map(|turn| number / count.pow(turn) % count).map(|one| (one / 2, one % 2 == 0)).collect();
            for (kind, is_whole) in &results {
                let record = Record {
                    id: String::new(),
                    of: None,
                    unit: "a".to_owned(),
                    maker: maker.clone(),
                    at_ms: 0,
                    standpoint: None,
                    under: 0,
                    took_ms: 0,
                    ended: if *is_whole { Ended::Done } else { Ended::Failed },
                    complete: crate::message::Complete::Yes,
                    observed_by: None,
                    outputs: kinds[*kind].iter().cloned().collect(),
                    notes: vec![first.clone()],
                    sees: None,
                    carried: Vec::new(),
                };
                store.write(&maker, vec![record]).unwrap();
            }
            let mut reads = Reads::default();
            reads.take_all(&store, &world, ["a"].into_iter());
            let outputs = |kind: usize| -> BTreeMap<String, Kept> { kinds[kind].iter().cloned().collect() };
            for name in ["out/a", "out/b"] {
                let has = results.iter().any(|(kind, is_whole)| *is_whole && outputs(*kind).contains_key(name));
                assert_eq!(
                    !reads.made.at(root.join(name).as_os_str().as_bytes()).is_empty(),
                    has,
                    "{name} {results:?}"
                );
            }
            // The newest is the last one that was written.
            let leaves = results.windows(2).any(|two| !left::leaves_nothing(&outputs(two[1].0), &outputs(two[0].0)));
            assert_eq!(reads.last_of_equals(&store, "a").is_none(), leaves, "{results:?}");
            unlike += usize::from(leaves);
            std::fs::remove_dir_all(&dir).unwrap();
        }
        std::fs::remove_dir_all(&root).unwrap();
        assert!(unlike > 1000 && unlike < 4096, "{unlike}");
    }

    /// Three outputs at each of these paths in each order, of two makers. All is asked after each of them, so that what was
    /// remembered before the next one came is asked too. The first one or the first two come as the first ones of a run do.
    #[test]
    fn it_finds_who_makes_something_there_as_a_look_at_each_path_does() {
        let root = std::env::temp_dir().join(format!("incremental-reads-{}", std::process::id()));
        let world = World::new(&root);
        let mut ways = Ways::new(&world);
        let questions = PATHS.iter().flat_map(|path| [Question::File, Question::Tree].map(|of| of((*path).to_owned())));
        let asked: Vec<At> = questions.map(|question| ways.of(&question).unwrap()).collect();
        let (places, count) = (PATHS.map(|path| root.join(path)), PATHS.len());
        let (mut found, mut free) = (0, 0);
        for number in 0..count.pow(3) * 8 * 2 {
            let (paths, makers, first) = (number % count.pow(3), number / count.pow(3) % 8, number / count.pow(3) / 8);
            let mut reads = Reads::default();
            assert!(asked.iter().all(|at| reads.falls(at).is_empty()));
            let mut all: Vec<(MakerNo, &Path)> = Vec::new();
            for turn in 0..3 {
                let made = &places[paths / count.pow(turn) % count];
                let maker = MakerNo::from(makers >> turn & 1 == 1);
                all.push((maker, made));
                if turn as usize <= first {
                    let (dir, name) = split(made.as_os_str().as_bytes());
                    let dir = reads.made.dir(dir);
                    reads.add_first(maker, dir, name);
                } else {
                    reads.add(maker, made);
                }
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

    /// Where an output is comes from its directory, which is followed once for all that lie there. That is where the path of the
    /// output itself leads, also through links, `..` and a place that is no directory, and however its text is written.
    #[test]
    fn an_output_is_in_its_directory_where_its_own_path_leads() {
        let root = std::env::temp_dir().join(format!("incremental-reads-dirs-{}", std::process::id()));
        std::fs::create_dir_all(root.join("real/sub")).unwrap();
        std::fs::write(root.join("file"), "").unwrap();
        let links = [("link", "real"), ("real/up", "../real/sub"), ("lost", "nowhere/at/all"), ("round", "round")];
        for (link, to) in links {
            std::os::unix::fs::symlink(to, root.join(link)).unwrap();
        }
        let mut world = World::new(&root);
        world.name_places(BTreeMap::from([("place".to_owned(), "link".to_owned())])).unwrap();
        let dirs = [
            "",
            "real",
            "real/sub",
            "link",
            "link/up",
            "link/sub",
            "lost",
            "round",
            "file",
            "none",
            "link/..",
            "real/up/..",
        ];
        let odd = ["real//sub", "./real", "real/./sub", "/real", "real/", "."];
        let (mut by_dir, mut alone, mut elsewhere) = (0, 0, 0);
        for place in ["", "place", "nobody names it"] {
            for (dir, name) in
                dirs.iter().chain(&odd).flat_map(|dir| ["a", "sub", "up", "..", ".", ""].map(|name| (dir, name)))
            {
                let path = if dir.is_empty() { name.to_owned() } else { format!("{dir}/{name}") };
                let output = Below { place: place.to_owned(), path };
                let Some(at) = world.places().at(&output) else {
                    assert!(Dirs::new(&world).of(&mut Made::default(), &output).is_none(), "{output}");
                    continue;
                };
                let at = Ways::new(&world).of_output(at);
                let own: Vec<&[u8]> = at.as_output().map(|path| path.as_os_str().as_bytes()).collect();
                let (mut made, mut dirs) = (Made::default(), Dirs::new(&world));
                // The second time it is known.
                for _ in 0..2 {
                    let Some((places, name)) = dirs.of(&mut made, &output) else {
                        alone += 1;
                        continue;
                    };
                    let places = places.to_vec();
                    let found = places.iter().map(|dir| {
                        Path::new(OsStr::from_bytes(&made.in_dir[*dir as usize].path)).join(name).into_os_string()
                    });
                    assert_eq!(
                        found.collect::<Vec<_>>(),
                        own.iter().map(|one| OsStr::from_bytes(one)).collect::<Vec<_>>()
                    );
                    by_dir += 1;
                    elsewhere += usize::from(places.len() > 1);
                }
            }
        }
        std::fs::remove_dir_all(&root).unwrap();
        assert!(by_dir > 100 && alone > 50 && elsewhere > 30, "{by_dir} {alone} {elsewhere}");
    }
}
