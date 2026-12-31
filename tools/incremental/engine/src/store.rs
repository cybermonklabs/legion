//! Records, outputs and withdrawals in a plain directory. A file in it is written once, under the digest of its content,
//! and checked when it is read.

use crate::facts::{Facts, Map, NoteNo, Notes, QuestionNo, Set};
use crate::file::{self, Unread};
use crate::foreseen::{self, Entry};
use crate::hidden;
use crate::links;
use crate::message::{Answer, Complete, Ended, Group, Kept, Observer, Question};
use crate::place::Search;
use crate::profile::{self, Class, Span};
use crate::today::{Key, Layer};
use crate::views::{self, Digest, ViewNo, Views};
use crate::world::{self, Kind, Object, Stamps};
use crate::{Error, On, Result};
use serde::{Deserialize, Serialize};
use std::cell::{Cell, OnceCell, RefCell};
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::ffi::{OsStr, OsString};
use std::fs;
use std::io::{self, ErrorKind, Read as _, Write as _};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::{FileExt as _, OpenOptionsExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::LazyLock;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant, SystemTime};

/// A name of this process that no other has, also none on another machine that uses the same store.
fn engine() -> String {
    static SINCE: LazyLock<u128> =
        LazyLock::new(|| SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default().as_nanos());
    // The number of the process is asked each time: a copy after a `fork(2)` has another one, and the rest is the same.
    format!("{}-{}", std::process::id(), *SINCE)
}

const DAY: Duration = Duration::from_secs(24 * 60 * 60);
/// The directories of a store but `layers` ([`Store::open`]).
const PARTS: [&str; 7] = ["records", "objects", "views", "withdrawals", "scratch", "halves", "originals"];

/// So long a writer of records waits for another one, which needs less than a millisecond.
const WRITES_WITHIN: Duration = Duration::from_secs(1);

/// How many records of one unit are looked at, the newest first. A collection takes its own count
/// ([`Store::collect`]), because a host can promise its users the results of more runs than that.
pub const LOOKED_AT: usize = 16;

/// The directory of the store with a file for each run that found the same answers of `--answers` after its last unit as
/// before its first ([`Store::confirm`]).
const ANSWERS: &str = "answers";

/// The name in [`Maker::by`] under which a record has the commit of the engine that made it ([`crate::COMMIT`]). It decides nothing. Where
/// an engine recorded something wrongly, it says which records that can be.
pub const ENGINE: &str = "engine";

/// A time in milliseconds since 1970.
pub(crate) fn millis(time: SystemTime) -> u64 {
    let since = time.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    u64::try_from(since.as_millis()).unwrap_or(u64::MAX)
}

/// Who made the records of a file. The engine compares `plugin` and `version`, and what [`crate::ability`] notes in `by`; the rest is
/// for a reader, as is the engine itself ([`ENGINE`]).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Maker {
    /// The plug-in.
    pub plugin: String,
    /// Its version.
    pub version: String,
    /// What the caller says of itself, such as the event, the ref and the tree of a run in CI.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub by: BTreeMap<String, String>,
}

/// An earlier result of a unit, with all that its run rested on.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Record {
    /// Its name in the store: the digest of its file, and its place there.
    pub id: String,
    /// The record of the run, where this one only states anew what that rested on.
    pub of: Option<String>,
    /// The unit.
    pub unit: String,
    /// Who made it.
    pub maker: Rc<Maker>,
    /// When it was written, in milliseconds since 1970.
    pub at_ms: u64,
    /// The standpoint of its asker, with the answer when it ran.
    pub standpoint: Option<NoteNo>,
    /// The withdrawal number under which it was decided to run.
    pub under: u64,
    /// How long the run took.
    pub took_ms: u64,
    /// How the unit ended.
    pub ended: Ended,
    /// Whether the notes are all that it rests on.
    pub complete: Complete,
    /// Who vouches for that.
    pub observed_by: Option<Observer>,
    /// Its outputs.
    pub outputs: BTreeMap<String, Kept>,
    /// The questions with the answers that the run got, in lists that records share. The first note is of
    /// [`Question::MayKeep`](crate::message::Question::MayKeep), the second of
    /// [`Question::Asks`](crate::message::Question::Asks).
    pub notes: Vec<Notes>,
    /// What its unit saw and what of it the run used, where the unit sees something that it can use in part.
    pub sees: Option<Sees>,
    /// For each of the last lists of [`Record::notes`]: how many runs before this one asked last what it holds. This run did
    /// not ask it, and each note has the answer of when this run was decided
    /// ([`Unit::carry_runs`](crate::message::Unit::carry_runs)).
    pub carried: Vec<usize>,
}

/// What a run saw and may have used in part ([`Unit::sees`]).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Sees {
    /// The digest of the list that the run saw.
    pub view: Digest,
    /// The name of the object with the keys that it used, or `None` where it used all.
    pub keys: Option<String>,
    /// Whether it used the list itself.
    pub list: bool,
}

impl Record {
    /// What its run asked itself, and what it carries from earlier runs.
    pub fn asked_and_carried(&self) -> (&[Notes], &[Notes]) {
        self.notes.split_at(self.notes.len() - self.carried.len())
    }

    /// The name of the record of the run.
    pub fn first(&self) -> &str {
        self.of.as_deref().unwrap_or(&self.id)
    }

    /// Whether it is taken out of the store with others at this moment, or was when a process stopped ([`Store::give_up`]).
    pub fn is_given_up(&self) -> bool {
        matches!(&self.complete, Complete::No(why) if why.to_string() == GIVEN_UP)
    }
}

/// Why a record that is given up may miss something.
const GIVEN_UP: &str = "it is taken out of the store with others of its unit";

/// What raises the withdrawal number.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Withdrawal {
    /// The result of this record is never used again.
    Record {
        /// [`Record::first`].
        id: String,
        /// Why.
        why: String,
    },
    /// No record is used until [`Withdrawal::On`].
    Off {
        /// Why.
        why: String,
    },
    /// Records are used again.
    On,
}

/// The withdrawals up to one number.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Withdrawn {
    /// The number. It only goes up. A result is given out only under the number under which it was decided.
    pub number: u64,
    off: Option<String>,
    lost: Option<u64>,
    records: HashMap<String, String>,
}

impl Withdrawn {
    /// Reads those of a store that came since the last look, because none ever changes.
    fn read(seen: &mut Rc<Self>, store: &Path) -> Result<()> {
        let dir = store.join("withdrawals");
        let names = fs::read_dir(&dir).on(dir.display())?.map(|entry| entry.map(|entry| entry.file_name()));
        let names = names.collect::<io::Result<Vec<_>>>().on(dir.display())?;
        let numbers = names.iter().filter_map(|name| name.to_str()?.parse::<u64>().ok());
        let numbers: BTreeSet<u64> = numbers.filter(|number| *number > seen.number).collect();
        for number in numbers {
            let path = dir.join(number.to_string());
            let withdrawal = match fs::read(&path) {
                Ok(bytes) => serde_json::from_slice(&bytes).ok(),
                Err(error) if error.kind() == ErrorKind::NotFound => None,
                Err(error) => return Err(error).on(path.display()),
            };
            let withdrawn = Rc::make_mut(seen);
            if number != withdrawn.number + 1 {
                withdrawn.lost = Some(withdrawn.number + 1);
            }
            withdrawn.number = number;
            match withdrawal {
                Some(Withdrawal::Record { id, why }) => {
                    withdrawn.records.insert(id, why);
                }
                Some(Withdrawal::Off { why }) => withdrawn.off = Some(why),
                Some(Withdrawal::On) => (withdrawn.off, withdrawn.lost) = (None, None),
                None => withdrawn.lost = Some(withdrawn.number),
            }
        }
        Ok(())
    }

    /// Why no record at all may be used, where that is so.
    pub fn forbids_all(&self) -> Option<String> {
        let off = self.off.as_ref().map(|why| format!("reuse is switched off: {why}"));
        off.or_else(|| {
            let lost = self.lost?;
            Some(format!("the store lost withdrawal {lost}, and nobody knows what it forbade"))
        })
    }

    /// Why this record may not be used.
    pub fn forbids(&self, record: &str) -> Option<String> {
        let one = self.records.get(record).map(|why| format!("it was withdrawn: {why}"));
        one.or_else(|| self.forbids_all())
    }
}

/// Whose records a store takes in. Those of another version serve no run, and to take them in costs as much as its own.
enum Takes {
    /// Those of each version.
    All,
    /// None before the engine is made, which says of which version it is ([`Store::serve`]).
    None,
    /// Those of this plug-in and version. The others wait ([`Store::waiting`]).
    Of(Maker),
}

/// A file of records that waits, from this store or from one whose results serve here too.
struct Waiting {
    file: Unread,
    dir: PathBuf,
    /// What was withdrawn in that other store.
    withdrawn: Option<Rc<Withdrawn>>,
}

/// Files of records that wait.
#[derive(Default)]
struct Waits {
    files: Vec<Waiting>,
    /// For each unit, the places of those that have a record of it, once somebody asked for one.
    of: OnceCell<HashMap<String, Vec<usize>>>,
}

impl Waits {
    fn note(of: &mut HashMap<String, Vec<usize>>, place: usize, file: &Unread) {
        for unit in file.units() {
            match of.get_mut(unit) {
                Some(places) => places.push(place),
                None => drop(of.insert(unit.clone(), vec![place])),
            }
        }
    }

    fn push(&mut self, one: Waiting) {
        if let Some(of) = self.of.get_mut() {
            Self::note(of, self.files.len(), &one.file);
        }
        self.files.push(one);
    }

    /// Those that have a record of this unit. After a change of the version all files of before wait, and each run asks for each unit.
    fn of(&self, unit: &str) -> impl Iterator<Item = &Waiting> {
        let of = self.of.get_or_init(|| {
            let mut of = HashMap::new();
            self.files.iter().enumerate().for_each(|(place, one)| Self::note(&mut of, place, &one.file));
            of
        });
        of.get(unit).into_iter().flatten().map(|place| &self.files[*place])
    }
}

/// A store in a directory.
pub struct Store {
    dir: PathBuf,
    /// The stores whose results serve here too ([`Store::also_from`]).
    others: Vec<PathBuf>,
    records: HashMap<String, Vec<Rc<Record>>>,
    /// [`Record::first`] of each of these, and maybe of some that went since: a record of another name states none anew.
    firsts: HashSet<Box<str>>,
    takes: Takes,
    waiting: Waits,
    /// The time of the last record in all files that this has read, or read the time of.
    newest: u64,
    /// The files of which it read the time alone ([`Store::last_time`]).
    timed: HashSet<String>,
    /// Whether another writer stood still when this one wrote last ([`Store::writes_alone`]).
    is_passed: bool,
    withdrawn: RefCell<Rc<Withdrawn>>,
    /// The digests that each run noted after its second look, as far as they were read ([`Store::confirmed`]).
    confirmed: RefCell<HashMap<String, Rc<BTreeSet<String>>>>,
    files: HashSet<String>,
    /// The stores whose results serve here too, in the order in which they were given first ([`Store::also_from`]).
    given: Vec<PathBuf>,
    /// The store of each file of another store that was read, by its name.
    other_files: HashMap<String, PathBuf>,
    /// For each file, the records in it that count by what a later file says of them, by [`Record::first`].
    stated_again: HashMap<String, HashSet<String>>,
    /// How often records were taken away while this store was open ([`Store::times_forgotten`]).
    forgotten: u64,
    /// How often a record came while it was open, and how often one that has a link or a directory among its outputs.
    added: u64,
    added_links: u64,
    /// Those that the version before wrote, here or in another store.
    of_before: HashSet<String>,
    checked: RefCell<HashSet<String>>,
    used: RefCell<BTreeSet<String>>,
    written_to: RefCell<Vec<PathBuf>>,
    /// What [`Store::most_runs`] found.
    runs: Cell<Option<usize>>,
    /// The questions and notes of all that was read.
    pub facts: Facts,
    /// The files of records that were refused when the store was opened, with the reason.
    pub refused: Vec<Error>,
    /// Of those, damaged or of another version, the one that was written or used last: when that was, in milliseconds since
    /// 1970, and what is so of it, in words. Nobody knows of which units it had a record.
    pub unread: Option<(u64, String)>,
    /// The file of the stamps where the host named one ([`Store::keep_stamps_in`]); else `stamps` in the store.
    stamps_in: Option<PathBuf>,
    /// Whether the records of other versions were taken in too ([`Store::meet`]).
    took_others: bool,
    /// The objects that no store here holds, but whose bytes the host checked it can bring ([`Store::promise`]).
    promised: HashSet<String>,
}

/// A record by itself ([`Store::packed`]).
pub struct Packed {
    /// The name of its file, which says what is in it.
    pub name: String,
    /// That file.
    pub bytes: Vec<u8>,
    /// The names of the objects of its outputs.
    pub objects: BTreeSet<String>,
    /// [`Record::first`], under which it is withdrawn.
    pub first: String,
    /// Why this record was withdrawn here, where it was.
    pub withdrawn: Option<String>,
    /// Why no record of this store may be used, where that is so.
    pub off: Option<String>,
}

impl Store {
    /// Opens the directory, and makes it if it is not there.
    pub fn open(dir: &Path) -> Result<Self> {
        Self::open_with(dir, Takes::All)
    }

    /// Opens it for an engine that is made next. That one takes in the records of its own version alone, and what it needs of
    /// the others ([`Store::meet`]).
    pub fn open_to_run(dir: &Path) -> Result<Self> {
        Self::open_with(dir, Takes::None)
    }

    fn open_with(dir: &Path, takes: Takes) -> Result<Self> {
        for part in PARTS {
            fs::create_dir_all(dir.join(part)).on(dir.join(part).display())?;
        }
        let layers = dir.join("layers");
        if layers.is_file() {
            remove(&layers)?;
        }
        fs::create_dir_all(&layers).on(layers.display())?;
        let dir = dir.canonicalize().on(dir.display())?;
        let mut store = Self {
            dir,
            others: Vec::new(),
            records: HashMap::new(),
            firsts: HashSet::new(),
            takes,
            waiting: Waits::default(),
            newest: 0,
            timed: HashSet::new(),
            is_passed: false,
            withdrawn: RefCell::default(),
            confirmed: RefCell::default(),
            files: HashSet::new(),
            given: Vec::new(),
            other_files: HashMap::new(),
            stated_again: HashMap::new(),
            forgotten: 0,
            added: 0,
            added_links: 0,
            of_before: HashSet::new(),
            checked: RefCell::default(),
            written_to: RefCell::default(),
            used: RefCell::default(),
            runs: Cell::default(),
            facts: Facts::default(),
            refused: Vec::new(),
            unread: None,
            stamps_in: None,
            took_others: false,
            promised: HashSet::new(),
        };
        store.read_all(&store.dir.clone(), None)?;
        Ok(store)
    }

    /// Makes a store that an engine was done with ([`Engine::into_store`](crate::engine::Engine::into_store)) what one
    /// opened anew for the next engine of the same maker is: what the run before used, wrote, checked and found refused, the
    /// withdrawals, the file of the stamps and how many runs units rest on are read anew where they are asked for, a writer
    /// of records waits again for another one that writes ([`Store::write`]), and the records are taken as
    /// [`Store::refresh`] takes them: those of the files that came since, and none of a file that is gone. A file of records
    /// is not read again while it is there, because it is written once under the digest of what it holds. So a run after
    /// another one reads the files of records that came since, and not all of them again.
    ///
    /// Fails where a part of the store is not there or the records can not be read: then the store is opened anew, which
    /// makes what is not there. A store that took the records of another version as well, or that has other stores
    /// ([`Store::also_from`]), is never made so ([`Store::stays_open`]).
    pub fn again(&mut self) -> Result<()> {
        for part in PARTS.iter().chain(&["layers"]) {
            let path = self.dir.join(part);
            if !fs::metadata(&path).on(path.display())?.is_dir() {
                return Err(Error::new(format!("{}: not a directory", path.display())));
            }
        }
        self.used.get_mut().clear();
        self.written_to.get_mut().clear();
        self.checked.get_mut().clear();
        *self.withdrawn.get_mut() = Rc::default();
        self.runs.set(None);
        self.stamps_in = None;
        self.refused.clear();
        self.unread = None;
        self.is_passed = false;
        self.refresh()
    }

    /// Whether this store may stay open for the next engine ([`Store::again`]): it reads no other store, and it has the
    /// records of one version alone, as one opened anew has them before an engine meets units of which only another version
    /// has records ([`Store::meet`]).
    pub fn stays_open(&self) -> bool {
        self.others.is_empty() && !self.took_others
    }

    /// Whether `path` names this store now: where it leads, through each link and from the directory of the process, is the
    /// directory that the store was opened in. A store that stayed open ([`Store::again`]) serves a path by that alone, and
    /// not by its text: a relative path names another store after the process changed its directory, and so does a path
    /// through a link that was turned since.
    pub fn is_at(&self, path: &Path) -> bool {
        fs::canonicalize(path).is_ok_and(|real| real == self.dir)
    }

    /// Takes in the records of this version, where the store was opened for an engine that is made next.
    pub fn serve(&mut self, maker: &Maker) {
        if !matches!(self.takes, Takes::All) {
            self.takes = Takes::Of(maker.clone());
            self.take_waiting(false);
        }
    }

    /// Takes in the records of the other versions too, where one of these units has a record only there: that says why it runs,
    /// and what it read then says after which others.
    pub fn meet<'u>(&mut self, units: impl IntoIterator<Item = &'u str>) {
        let is_there = |unit: &str| self.waiting.of(unit).next().is_some();
        if !self.waiting.files.is_empty()
            && units.into_iter().any(|unit| !self.records.contains_key(unit) && is_there(unit))
        {
            self.take_waiting(true);
        }
    }

    /// Whether there are records of another version that were not taken in.
    pub fn has_waiting(&self) -> bool {
        !self.waiting.files.is_empty()
    }

    /// Takes in the files that wait: all of them, or those that this store serves.
    fn take_waiting(&mut self, all: bool) {
        let _span = Span::new(Class::Records);
        self.took_others |= all && !self.waiting.files.is_empty();
        for one in std::mem::take(&mut self.waiting).files {
            if all || self.serves(&one.file.maker) { self.take(one) } else { self.waiting.push(one) }
        }
    }

    fn serves(&self, by: &Maker) -> bool {
        match &self.takes {
            Takes::All => true,
            Takes::None => false,
            Takes::Of(maker) => (&maker.plugin, &maker.version) == (&by.plugin, &by.version),
        }
    }

    fn take(&mut self, Waiting { file, dir, withdrawn }: Waiting) {
        match file.records(&mut self.facts).on(dir.join("records").join(&file.name).display()) {
            Ok(records) => {
                let serves =
                    |record: &Record| withdrawn.as_ref().is_none_or(|all| all.forbids(record.first()).is_none());
                records.into_iter().filter(serves).for_each(|record| self.add(record));
            }
            Err(error) => {
                self.files.remove(&file.name);
                self.refuse(error);
            }
        }
    }

    /// Opens the store to read it alone, where there is one: none is made.
    pub fn open_there(dir: &Path) -> Result<Option<Self>> {
        if Self::is_whole(dir)? { Self::open(dir).map(Some) } else { Ok(None) }
    }

    /// Opens the store for a look that runs nothing, which leaves the project as it found it. Where no store is there, it
    /// opens one of its own in a new directory of the system's temporary directory, which goes with what it gives beside the
    /// store: a look writes no store where no run ever made one. Nothing is kept from it, and none of its records can serve.
    pub fn open_for_look(dir: &Path) -> Result<(Self, Option<Apart>)> {
        if Self::is_whole(dir)? {
            return Ok((Self::open_to_run(dir)?, None));
        }
        let apart = Apart::new()?;
        Ok((Self::open_to_run(&apart.0)?, Some(apart)))
    }

    /// The newest record of a good run of this unit, to be carried to another machine. A directory that has this file below
    /// `records/`, these objects below `objects/`, and what was withdrawn below `withdrawals/`, which can be empty, is a store
    /// that [`Store::also_from`] reads. It is given also where it may not be used here, and then with the reason.
    pub fn packed(&self, unit: &str) -> Result<Option<Packed>> {
        self.packed_without(unit, &[])
    }

    /// [`Store::packed`], where these keys of [`Maker::by`] do not go along: what the caller says of itself only here.
    pub fn packed_without(&self, unit: &str, without: &[&str]) -> Result<Option<Packed>> {
        let Some(record) = self.records(unit).iter().find(|record| record.ended == Ended::Done) else {
            return Ok(None);
        };
        let mut objects = HashSet::new();
        for kept in record.outputs.values() {
            if let Kept::Path(_, content) = kept {
                self.name(content, &mut objects)?;
            }
        }
        let first = record.first().to_owned();
        let withdrawn = self.withdrawn()?;
        let (of_it, off) = (withdrawn.records.get(&first).cloned(), withdrawn.forbids_all());
        let carried = Record { of: Some(first.clone()), ..(**record).clone() };
        let mut maker = Maker::clone(&record.maker);
        maker.by.retain(|key, _| !without.contains(&key.as_str()));
        let (name, bytes) = file::write_records(&self.facts, &maker, record.at_ms, &[carried]);
        Ok(Some(Packed { name, bytes, objects: objects.into_iter().collect(), first, withdrawn: of_it, off }))
    }

    /// Whether a store is there with its records and its withdrawals: [`Store::open`] makes those last.
    fn is_whole(dir: &Path) -> Result<bool> {
        let withdrawals = dir.join("withdrawals");
        Ok(withdrawals.try_exists().on(withdrawals.display())? && dir.join("records").is_dir())
    }

    /// Lets the results of another store serve here too, as those of another machine or of a run that writes apart. That
    /// store is only read: what is written goes here. What was withdrawn there until now does not serve, and nothing does
    /// where that can't be told: the store is not there, or not all of it is.
    pub fn also_from(&mut self, dir: &Path) -> Result<()> {
        if !self.given.iter().any(|given| given == dir) {
            self.given.push(dir.to_owned());
        }
        if !Self::is_whole(dir)? {
            return Ok(());
        }
        let mut withdrawn = Rc::default();
        Withdrawn::read(&mut withdrawn, dir)?;
        self.read_all(dir, Some(withdrawn))?;
        self.others.push(dir.to_owned());
        Ok(())
    }

    /// Takes the records that other engines wrote since this store was opened or looked at last, and forgets those that are gone.
    pub fn refresh(&mut self) -> Result<()> {
        self.read_all(&self.dir.clone(), None)
    }

    /// Reads each file of records of a store that this one does not have yet, and takes in those that it serves. `withdrawn` is
    /// what was withdrawn there, where it is another store. One that is refused is noted.
    ///
    /// Another process can remove files meanwhile, the oldest first ([`Store::collect`]). One that went before it was read can
    /// have a later record of a unit than all that were read, and an earlier one must not hold because of that. So this ends
    /// only when the list of the directory is what was read.
    fn read_all(&mut self, dir: &Path, withdrawn: Option<Rc<Withdrawn>>) -> Result<()> {
        let _span = Span::new(Class::Records);
        let records = dir.join("records");
        let mut read = if withdrawn.is_none() { self.files.clone() } else { HashSet::new() };
        loop {
            let there =
                fs::read_dir(&records).and_then(Iterator::collect::<io::Result<Vec<_>>>).on(records.display())?;
            let there: Vec<String> =
                there.iter().map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
            // Its name is the digest of what it holds.
            let (known, new): (Vec<_>, Vec<_>) = there.into_iter().partition(|name| read.contains(name));
            if known.len() < read.len() {
                let known: HashSet<String> = known.into_iter().collect();
                read.retain(|name| !known.contains(name));
                self.forget(&read, dir, withdrawn.is_some())?;
                read.clear();
            } else if new.is_empty() {
                return Ok(());
            } else {
                for names in new.chunks(FILES_AT_ONCE) {
                    for (name, file) in names.iter().zip(read_files(&records, names)) {
                        self.take_file(dir, name, file, withdrawn.as_ref());
                    }
                }
                // Also one that went before it was read: the next list says so.
                read.extend(new);
            }
        }
    }

    /// Forgets the records of files that are gone, and what was read of each directory, so that all is read again: a record can
    /// be in a file beside them that was passed over, because it was known. The directory that is read now, of another store or
    /// not, is left to who reads it.
    fn forget(&mut self, gone: &HashSet<String>, dir: &Path, is_other: bool) -> Result<()> {
        self.forgotten += 1;
        self.records.values_mut().for_each(|all| all.retain(|record| !gone.contains(file_of(record))));
        self.records.retain(|_, all| !all.is_empty());
        self.waiting = Waits::default();
        self.files.clear();
        self.stated_again.clear();
        let others = std::mem::take(&mut self.others);
        if is_other {
            self.read_all(&self.dir.clone(), None)?;
        }
        others.iter().filter(|other| *other != dir).try_for_each(|other| self.also_from(other))
    }

    fn take_file(&mut self, dir: &Path, name: &str, file: ReadFile, withdrawn: Option<&Rc<Withdrawn>>) {
        // Another process took it out before it was read.
        let Some(file) = file else { return };
        match file {
            Ok(file) => {
                self.newest = self.newest.max(file.at_ms);
                if file.is_of_before() {
                    self.of_before.insert(name.to_owned());
                }
                if withdrawn.is_none() {
                    self.files.insert(name.to_owned());
                } else {
                    self.other_files.insert(name.to_owned(), dir.to_owned());
                }
                let one = Waiting { file, dir: dir.to_owned(), withdrawn: withdrawn.cloned() };
                if self.serves(&one.file.maker) {
                    self.take(one);
                } else {
                    // Its results count too where all are gone through.
                    self.added += 1;
                    self.added_links += 1;
                    self.waiting.push(one);
                }
            }
            Err(refused) => {
                let path = dir.join("records").join(name);
                // A whole file that another version wrote can have the latest record of a unit as well as a damaged one can
                // (contract, case 52): an engine of a newer form of records, on the same store.
                let what = match refused.is_damaged {
                    true => format!("{} is damaged", path.display()),
                    false => format!("{} is of another version of the engine", path.display()),
                };
                let at = fs::metadata(&path).and_then(|there| there.modified());
                let of = (millis(at.unwrap_or_else(|_| SystemTime::now())), what);
                self.unread = self.unread.take().max(Some(of));
                self.refuse(Error::new(format!("{}: {}", path.display(), refused.why)));
            }
        }
    }

    /// Notes that a file was refused, once.
    fn refuse(&mut self, error: Error) {
        let text = error.to_string();
        if self.refused.iter().all(|told| told.to_string() != text) {
            self.refused.push(error);
        }
    }

    /// Notes that the result of the record with this name was used.
    pub fn uses_id(&self, id: &str) {
        self.used.borrow_mut().insert(id.split(':').next().unwrap_or_default().to_owned());
    }

    fn add(&mut self, record: Record) {
        self.added += 1;
        self.added_links += u64::from(record.outputs.values().any(links::is_link_or_tree));
        self.newest = self.newest.max(record.at_ms);
        let of_unit = self.records.entry(record.unit.clone()).or_default();
        // A unit can have a great many, so they are searched only where one of them has this name.
        let is_there = !self.firsts.insert(record.first().into());
        let find = || of_unit.iter().position(|other| other.first() == record.first());
        if let Some(place) = is_there.then(find).flatten() {
            let other = &of_unit[place];
            let is_older = order(other) < order(&record);
            let older = if is_older { &**other } else { &record };
            if file_of(other) != file_of(&record) {
                self.stated_again.entry(file_of(older).to_owned()).or_default().insert(older.first().to_owned());
            }
            if !is_older {
                return;
            }
            of_unit.remove(place);
        }
        // The names decide only between two of one moment.
        let is_later = |other: &Rc<Record>| {
            let by_time = other.at_ms.cmp(&record.at_ms);
            by_time.then_with(|| order(other).cmp(&order(&record))).is_gt()
        };
        let place = of_unit.partition_point(is_later);
        of_unit.insert(place, Rc::new(record));
    }

    /// Whether a record is of this store, and not of another one whose results serve here too ([`Store::also_from`]).
    pub fn is_own(&self, record: &Record) -> bool {
        self.files.contains(file_of(record))
    }

    /// The place of the store of a record in the order in which the stores whose results serve here too were given
    /// ([`Store::also_from`]), where it is of one of them.
    pub fn given_from(&self, record: &Record) -> Option<usize> {
        let dir = self.other_files.get(file_of(record)).filter(|_| !self.is_own(record))?;
        self.given.iter().position(|given| given == dir)
    }

    /// How many stores were given whose results serve here too ([`Store::also_from`]).
    pub fn given(&self) -> usize {
        self.given.len()
    }

    /// When the newest record that this store has was written, in milliseconds since 1970. Each that is written later is newer.
    pub fn newest(&self) -> u64 {
        self.newest
    }

    /// The newest records of a unit, the newest first.
    pub fn records(&self, unit: &str) -> &[Rc<Record>] {
        let all = self.all(unit);
        &all[..all.len().min(LOOKED_AT)]
    }

    /// The units of which there are records, of whichever version. One can come more than once.
    pub fn units(&self) -> impl Iterator<Item = &String> {
        self.records.keys().chain(self.waiting.files.iter().flat_map(|one| one.file.units()))
    }

    /// The outputs of this unit in the records of other versions that were not taken in.
    pub fn waiting(&self, unit: &str) -> Vec<BTreeMap<String, Kept>> {
        self.waiting.of(unit).flat_map(|one| one.file.outputs(unit)).collect()
    }

    /// Shows the outputs of each record that there is, of whichever version, with its unit.
    pub fn each_output(&self, mut show: impl FnMut(&str, &BTreeMap<String, Kept>)) {
        for (unit, all) in &self.records {
            all.iter().for_each(|record| show(unit, &record.outputs));
        }
        for one in &self.waiting.files {
            one.file.all_outputs().iter().for_each(|(unit, outputs)| show(unit, outputs));
        }
    }

    /// The questions that the run of the one record asked itself and the other record does not have.
    pub fn new_questions(&self, old: &Record, new: &Record) -> Vec<Question> {
        let questions = |lists: &[Notes]| -> BTreeSet<Question> {
            lists.iter().flat_map(|list| list.iter()).map(|note| self.facts.question(*note).clone()).collect()
        };
        questions(new.asked_and_carried().0).difference(&questions(&old.notes)).cloned().collect()
    }

    /// The records of this unit with the same result for the same answers, itself included.
    pub fn same(&self, record: &Record) -> Vec<Rc<Record>> {
        let answers = |record: &Record| -> BTreeSet<(u32, Answer)> {
            let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| self.facts.notes.get(*note));
            notes.map(|note| (note.question, note.answer.clone())).collect()
        };
        let of = answers(record);
        let is_same = |one: &&Rc<Record>| one.outputs == record.outputs && answers(one) == of;
        self.all(&record.unit).iter().filter(is_same).cloned().collect()
    }

    /// How often records were taken away while this store was open. As long as that stays the same, a unit with as many
    /// records as before has the same ones.
    pub(crate) fn times_forgotten(&self) -> u64 {
        self.forgotten
    }

    /// The records of a unit that are older than those.
    pub fn older(&self, unit: &str) -> &[Rc<Record>] {
        self.all(unit).get(LOOKED_AT..).unwrap_or_default()
    }

    /// Every record of a unit that a decision can use, the newest first.
    pub(crate) fn all(&self, unit: &str) -> &[Rc<Record>] {
        self.records.get(unit).map_or(&[], Vec::as_slice)
    }

    /// When the run of this record began, at the latest, in milliseconds since 1970: the record was written after the run, up to a
    /// minute where the plug-in has to be asked first. `None` where nobody can say that of this project: the record states anew what
    /// an earlier one said, or it is of another store.
    pub fn began(&self, record: &Record) -> Option<u64> {
        let is_known = record.of.is_none() && self.files.contains(file_of(record));
        is_known.then(|| record.at_ms.saturating_sub(record.took_ms))
    }

    /// Another number as soon as a record came or went.
    pub(crate) fn changes(&self) -> u64 {
        self.forgotten + self.added
    }

    /// Another number as soon as a record went, or one came that has a link or a directory among its outputs, which nearly none has.
    pub(crate) fn changes_of_links(&self) -> u64 {
        self.forgotten + self.added_links
    }

    /// Shows the outputs of all results, each with its unit and what gives [`Store::began`].
    pub(crate) fn each_result(&self, mut show: impl FnMut(&str, &BTreeMap<String, Kept>, &dyn Fn() -> Option<u64>)) {
        for (unit, all) in &self.records {
            all.iter().for_each(|record| show(unit, &record.outputs, &|| self.began(record)));
        }
        for one in &self.waiting.files {
            one.file.all_outputs().iter().for_each(|(unit, outputs)| show(unit, outputs, &|| None));
        }
    }

    /// Writes these records as one file, newer than all in this directory. Their outputs must be in the store.
    ///
    /// Another process can have written one since this store was read, and the clock can have been set back since then. Which run
    /// of a unit was the last goes by these times alone. So one at a time writes, and goes by the time that the one before
    /// left. Two that write at once can still get this wrong where one stands still for long, or where they are on two
    /// machines with different clocks and the lock of one does not keep out the other.
    pub fn write(&mut self, maker: &Rc<Maker>, records: Vec<Record>) -> Result<()> {
        let _span = Span::new(Class::Write);
        if records.is_empty() {
            return Ok(());
        }
        let last = self.writes_alone();
        let at_ms = millis(SystemTime::now()).max(self.last_time(last.as_ref())? + 1);
        if let Some(last) = &last {
            // It comes before the records, so a process that is stopped here leaves a time that is too late and never too early.
            last.write_all_at(&at_ms.to_le_bytes(), 0).on(self.dir.join(LAST_TIME).display())?;
        }
        let (name, bytes) = file::write_records(&self.facts, maker, at_ms, &records);
        self.replace(&self.dir.join("records").join(&name), &bytes)?;
        self.files.insert(name.clone());
        for (place, record) in records.into_iter().enumerate() {
            self.add(Record { id: format!("{name}:{place}"), at_ms, maker: maker.clone(), ..record });
        }
        Ok(())
    }

    /// The file [`LAST_TIME`]. It keeps other processes from writing records until it is closed. It is not the lock of a
    /// collection, for which a run would wait. Where the file system has no locks, nobody waits.
    ///
    /// One that was stopped while it wrote, or that hangs on its disk, does not hold up the others: after a second they go on
    /// without the lock, by the time that is there, and wait no more until one of them finds it free again.
    fn writes_alone(&mut self) -> Option<fs::File> {
        let mut options = fs::File::options();
        let file = options.read(true).write(true).create(true).truncate(false).open(self.dir.join(LAST_TIME)).ok()?;
        let began = Instant::now();
        while matches!(file.try_lock(), Err(fs::TryLockError::WouldBlock)) {
            self.is_passed = self.is_passed || began.elapsed() >= WRITES_WITHIN;
            if self.is_passed {
                return Some(file);
            }
            std::thread::sleep(Duration::from_millis(1));
        }
        self.is_passed = false;
        Some(file)
    }

    /// The time of the last record there is, also of one that another process wrote and that this store did not take in. It takes
    /// in none: a run decides by what it read when it began, or looked at again.
    ///
    /// The file says it. Where it says nothing yet, this looks at each file of records that it does not know, and one that
    /// cannot be read says no time. An older engine leaves no time in that file, so once there is one, a record that such an
    /// engine writes counts only where this store has read it.
    fn last_time(&mut self, last: Option<&fs::File>) -> Result<u64> {
        let mut said = [0; 8];
        if last.is_some_and(|last| last.read_exact_at(&mut said, 0).is_ok()) {
            return Ok(self.newest.max(u64::from_le_bytes(said)));
        }
        let dir = self.dir.join("records");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let name = entry.on(dir.display())?.file_name().to_string_lossy().into_owned();
            if self.files.contains(&name) || !self.timed.insert(name.clone()) {
                continue;
            }
            if let Some(file) = fs::read(dir.join(&name)).ok().and_then(|bytes| Unread::new(name, bytes).ok()) {
                self.newest = self.newest.max(file.at_ms);
            }
        }
        Ok(self.newest)
    }

    fn replace(&self, path: &Path, bytes: &[u8]) -> Result<()> {
        let _span = Span::new(Class::Write);
        let scratch = self.scratch();
        fs::write(&scratch, bytes).on(scratch.display())?;
        fs::rename(&scratch, path).on(path.display())
    }

    /// Reads a file that only saves time. One that is refused is as none.
    fn read<T: Default>(&mut self, name: &str, read: impl FnOnce(&mut Facts, &[u8]) -> Result<T>) -> Result<T> {
        let _span = Span::new(Class::Layers);
        let path = self.dir.join(name);
        let bytes = match fs::read(&path) {
            Ok(bytes) => bytes,
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(T::default()),
            Err(error) => return Err(error).on(path.display()),
        };
        profile::bytes(Class::Layers, bytes.len());
        Ok(read(&mut self.facts, &bytes).on(path.display()).unwrap_or_else(|error| {
            self.refused.push(error);
            T::default()
        }))
    }

    /// The layers that were kept last for this version of this plug-in.
    pub fn layers(&mut self, maker: &Maker, asker_no: impl FnMut(String) -> u32) -> Result<Map<Key, Layer>> {
        self.read(&layers_of(maker), |facts, bytes| file::read_layers(facts, maker, asker_no, bytes))
    }

    /// The stamps of files that were kept last. Of a file that the host named, one that is not there, can not be read or is
    /// damaged is as none: a stamp is only a reason not to read a file again.
    pub fn stamps(&mut self) -> Result<Stamps> {
        let Some(path) = &self.stamps_in else {
            return self.read("stamps", |_, bytes| file::read_stamps(bytes));
        };
        let _span = Span::new(Class::Layers);
        let Ok(bytes) = fs::read(path) else { return Ok(Stamps::default()) };
        profile::bytes(Class::Layers, bytes.len());
        Ok(file::read_stamps(&bytes).unwrap_or_default())
    }

    /// Keeps these stamps in place of those before. Into a file that the host named they go beside it first, so that they
    /// come into its place in one step on its own file system; where that can not be written, they are not kept, and that
    /// is no error.
    pub fn keep_stamps(&self, stamps: &Stamps) -> Result<()> {
        let Some(path) = &self.stamps_in else {
            return self.replace(&self.dir.join("stamps"), &file::write_stamps(stamps));
        };
        let _span = Span::new(Class::Write);
        let mut name = path.file_name().unwrap_or_default().to_owned();
        name.push(".");
        name.push(scratch_in(Path::new("")).as_os_str());
        let beside = path.with_file_name(name);
        if fs::write(&beside, file::write_stamps(stamps)).and_then(|()| fs::rename(&beside, path)).is_err() {
            let _ = fs::remove_file(&beside);
        }
        Ok(())
    }

    /// Reads and keeps the stamps in this file of the host's from now on, and not in the store. They are absolute paths of
    /// one checkout: in a store that several share they would only grow and help nobody else.
    pub fn keep_stamps_in(&mut self, path: PathBuf) {
        self.stamps_in = Some(path);
    }

    /// Keeps these layers in place of those before. Somebody can have removed their directory during the run, since they only
    /// save time, and that ends no run.
    pub fn keep_layers(&self, maker: &Maker, askers: &[Rc<String>], layers: &Map<Key, Layer>) -> Result<()> {
        let (dir, path) = (self.dir.join("layers"), self.dir.join(layers_of(maker)));
        let bytes = file::write_layers(&self.facts, maker, askers, layers);
        self.replace(&path, &bytes).or_else(|_| {
            fs::create_dir_all(&dir).on(dir.display())?;
            self.replace(&path, &bytes)
        })
    }

    /// Keeps these lists, and gives the name of their file. A list that they name and that is not among them is kept already.
    pub fn keep_views(&self, views: &Views, which: &[ViewNo]) -> Result<()> {
        let (name, bytes) = file::write_views(&self.facts, views, which);
        self.replace(&self.dir.join("views").join(name), &bytes)
    }

    /// Reads all lists that were kept, here and in the stores whose results serve here too. Gives the digests of those that
    /// this store has.
    pub fn views(&mut self, views: &mut Views) -> Result<Vec<Digest>> {
        let mut written: Vec<views::Written> = self.written_views(&self.dir.clone())?.into_values().flatten().collect();
        let digests = written.iter().map(|one| one.digest).collect();
        for other in self.others.clone() {
            written.extend(self.written_views(&other)?.into_values().flatten());
        }
        views.take(&self.facts, written);
        Ok(digests)
    }

    /// The names of the records of runs that a decision can use.
    pub fn names(&self) -> HashSet<&str> {
        self.records.values().flatten().map(|record| record.first()).collect()
    }

    /// The lists of each file of the store in this directory. One that was made of a single record has none.
    fn written_views(&mut self, store: &Path) -> Result<BTreeMap<String, Vec<views::Written>>> {
        let _span = Span::new(Class::Records);
        let dir = store.join("views");
        let mut all = BTreeMap::new();
        let entries = match fs::read_dir(&dir) {
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(all),
            entries => entries.on(dir.display())?,
        };
        for entry in entries {
            let path = entry.on(dir.display())?.path();
            let name = path.file_name().unwrap_or_default().to_string_lossy().into_owned();
            let bytes = match fs::read(&path) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                bytes => bytes.on(path.display())?,
            };
            profile::bytes(Class::Records, bytes.len());
            match file::read_views(&mut self.facts, &name, &bytes).on(path.display()) {
                Ok(written) => drop(all.insert(name, written)),
                Err(error) => self.refused.push(error),
            }
        }
        Ok(all)
    }

    /// The lists at which records were found to hold too, by this version of this plug-in.
    pub fn keeps(&mut self, maker: &Maker) -> Result<file::Keeps> {
        self.read(&for_version("keeps", maker), |_, bytes| file::read_keeps(maker, bytes))
    }

    /// Keeps these in place of those before.
    pub fn keep_keeps(&self, maker: &Maker, keeps: &file::Keeps) -> Result<()> {
        self.replace(&self.dir.join(for_version("keeps", maker)), &file::write_keeps(maker, keeps))
    }

    /// Under which keys two answers give something else, as this version of this plug-in said.
    pub fn differs(&mut self, maker: &Maker) -> Result<file::Differs> {
        self.read(&for_version("differs", maker), |facts, bytes| file::read_differs(facts, maker, bytes))
    }

    /// Keeps these in place of those before.
    pub fn keep_differs(&self, maker: &Maker, differs: &file::Differs) -> Result<()> {
        self.replace(&self.dir.join(for_version("differs", maker)), &file::write_differs(&self.facts, maker, differs))
    }

    /// Keeps the keys that a run used, and gives the name of their object.
    pub fn put_keys(&self, groups: &[Group]) -> Result<String> {
        self.put_object(Object::List(&views::write_groups(groups)), &mut Search::nothing()).on("the keys of a run")
    }

    /// The keys with this name, or `None` where they are gone or not as they were.
    pub fn keys(&self, name: &str) -> Option<Vec<Group>> {
        let bytes = fs::read(self.object_of_any(name)).ok().filter(|bytes| world::digest(bytes) == name)?;
        views::read_groups(&bytes)
    }

    /// Nothing is at this path: no engine ever had the name.
    fn scratch(&self) -> PathBuf {
        scratch_in(&self.clock_dir())
    }

    /// The key of this store ([`key_in`]).
    pub fn key(&self) -> Result<hidden::Key> {
        key_in(&self.dir)
    }

    /// Where the store writes what it has not finished, and where [`moment_in`] can learn the time of its file system.
    pub fn clock_dir(&self) -> PathBuf {
        self.dir.join("scratch")
    }

    /// Waits until the file system gives another time than now, and gives that. What changed before has an earlier time.
    pub fn tick(&self) -> Result<SystemTime> {
        let mut now = self.moment()?;
        loop {
            std::thread::sleep(Duration::from_micros(500));
            let next = self.moment()?;
            if next > now {
                return Ok(next);
            }
            // The clock can go back.
            now = next;
        }
    }

    /// The time that the file system gives to a file that is written now: that of a file without a name, which leaves the
    /// directory as it was, or, where the file system gives none, of a named file there for a moment ([`moment_in`]). Where
    /// nothing can be written in the store, it is a time before that: more counts as changed since then, and nothing that
    /// rests on it is kept, since nothing can be.
    pub fn moment(&self) -> Result<SystemTime> {
        let dir = self.clock_dir();
        match unnamed_moment(&dir).or_else(|_| moment_in(&dir)) {
            Err(error) if is_shut(&error) => Ok(SystemTime::now() - Duration::from_secs(1)),
            moment => moment.on(dir.display()),
        }
    }

    /// The withdrawals as they are now.
    pub fn withdrawn(&self) -> Result<Rc<Withdrawn>> {
        let mut seen = self.withdrawn.borrow_mut();
        Withdrawn::read(&mut seen, &self.dir)?;
        Ok(seen.clone())
    }

    fn withdrawal(&self, number: u64) -> PathBuf {
        self.dir.join("withdrawals").join(number.to_string())
    }

    /// Withdraws, and gives the new number.
    pub fn withdraw(&self, what: &Withdrawal) -> Result<u64> {
        let scratch = self.scratch();
        fs::write(&scratch, serde_json::to_vec(what).on("the withdrawal")?).on(scratch.display())?;
        fs::File::open(&scratch).and_then(|file| file.sync_all()).on(scratch.display())?;
        let mut number = self.withdrawn()?.number + 1;
        let placed = loop {
            match fs::hard_link(&scratch, self.withdrawal(number)) {
                Ok(()) => break Ok(number),
                Err(error) if error.kind() == ErrorKind::AlreadyExists => number += 1,
                Err(error) => break Err(error).on(self.withdrawal(number).display()),
            }
        };
        remove(&scratch)?;
        placed
    }

    /// Notes that the run of this name ([`crate::answers::RUN`]) found the same answers of `--answers` after its last unit as
    /// before its first: these digests. Only then does a record of that run that rests on one of them hold for another run.
    pub fn confirm(&self, run: &str, digests: &BTreeSet<String>) -> Result<()> {
        let dir = self.dir.join(ANSWERS);
        fs::create_dir_all(&dir).on(dir.display())?;
        let scratch = self.scratch();
        let text: String = digests.iter().map(|digest| format!("{digest}\n")).collect();
        fs::write(&scratch, text).on(scratch.display())?;
        fs::File::open(&scratch).and_then(|file| file.sync_all()).on(scratch.display())?;
        fs::rename(&scratch, dir.join(run)).on(dir.display())
    }

    /// The digests that the run of this name noted ([`Store::confirm`]), here or in one of the other stores. None where it
    /// noted nothing, as where it was killed or stopped before its second look, and none for a name that no run gives.
    pub fn confirmed(&self, run: &str) -> Rc<BTreeSet<String>> {
        if let Some(known) = self.confirmed.borrow().get(run) {
            return known.clone();
        }
        let is_name = !run.is_empty() && run.bytes().all(|byte| byte.is_ascii_hexdigit());
        let read = |dir: &PathBuf| fs::read_to_string(dir.join(ANSWERS).join(run)).ok();
        let text = is_name.then(|| std::iter::once(&self.dir).chain(&self.others).find_map(read)).flatten();
        let digests = Rc::new(text.unwrap_or_default().lines().map(str::to_owned).collect::<BTreeSet<_>>());
        self.confirmed.borrow_mut().insert(run.to_owned(), digests.clone());
        digests
    }

    fn object(&self, digest: &str) -> PathBuf {
        self.dir.join("objects").join(digest)
    }

    /// Where an object with this digest is to be read: in this store, or in one of the others where only that has it.
    fn object_of_any(&self, digest: &str) -> PathBuf {
        let own = self.object(digest);
        let of_others =
            || self.others.iter().map(|dir| dir.join("objects").join(digest)).find(|object| object.exists());
        if own.exists() { own } else { of_others().unwrap_or(own) }
    }

    /// Where the store has the object of this file, without a look at what is in it: `None` for a directory and a link.
    pub fn file_of(&self, content: &str) -> Option<PathBuf> {
        let (kind, digest) = world::kind_of(content);
        matches!(kind, Kind::File | Kind::Program).then(|| self.object_of_any(digest)).filter(|object| object.exists())
    }

    /// Where the store has a file with this content, if it has one that is as it was.
    pub fn file(&self, content: &str) -> Option<PathBuf> {
        let (kind, digest) = world::kind_of(content);
        if matches!(kind, Kind::Tree | Kind::Link) {
            return None;
        }
        let object = self.object_of_any(digest);
        if !object.exists() {
            return None;
        }
        if !self.checked.borrow().contains(digest) {
            world::copy(&object, None).ok().filter(|now| now == digest)?;
            self.checked.borrow_mut().insert(digest.to_owned());
        }
        Some(object)
    }

    /// The output with this name of each good run that has a record here, with its unit and the file of the store that has its
    /// content. A host whose outputs name things that the store does not know, in a cache of its own say, keeps them by this.
    /// Fails where a file of records was refused, because nobody knows what it names. An output whose content is lost is left
    /// out: no run can be given back with it.
    pub fn outputs_named(&self, name: &str) -> Result<BTreeSet<(String, PathBuf)>> {
        if let Some(refused) = self.refused.first() {
            return Err(Error::new(format!("a file cannot be read and may name what is in use: {refused}")));
        }
        if !self.waiting.files.is_empty() {
            return Err(Error::new("the store was opened for a run, and records of another version were not taken in"));
        }
        let good = self.records.values().flatten().filter(|record| record.ended == Ended::Done);
        let of = |record: &Rc<Record>| match record.outputs.get(name)? {
            Kept::Path(_, content) => Some((record.unit.clone(), self.file(content)?)),
            Kept::Text(_) => None,
        };
        Ok(good.filter_map(of).collect())
    }

    /// The record with this name, or one that states it anew.
    pub fn record(&self, id: &str) -> Option<&Record> {
        self.records.values().flatten().find(|record| record.id == id || record.first() == id).map(|record| &**record)
    }

    /// Whether the version before wrote this record into this store. That of another store is only read: what somebody withdraws
    /// there later would not reach a copy.
    pub fn is_of_before(&self, record: &Record) -> bool {
        let file = file_of(record);
        self.of_before.contains(file) && self.files.contains(file)
    }

    /// Notes that the result of this record was used. A file of records goes only a while after its last use.
    pub fn uses(&self, record: &Record) {
        self.used.borrow_mut().insert(file_of(record).to_owned());
    }

    /// Writes when records were used last, to a day.
    pub fn keep_uses(&self) -> Result<()> {
        for name in std::mem::take(&mut *self.used.borrow_mut()) {
            let path = self.dir.join("records").join(name);
            let now = SystemTime::now();
            // Another process can take it out at any moment. Whoever has it open can still say when it was used.
            let file = match fs::File::open(&path) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                file => file.on(path.display())?,
            };
            let written = file.metadata().and_then(|there| there.modified()).on(path.display())?;
            if now.duration_since(written).is_ok_and(|age| age > DAY) {
                file.set_modified(now).on(path.display())?;
            }
        }
        Ok(())
    }

    /// The files that somebody had open for writing when they were copied into the store, since this was asked last. What the
    /// store has of them can be another thing than what they hold later.
    pub fn written_to(&self) -> Vec<PathBuf> {
        std::mem::take(&mut *self.written_to.borrow_mut())
    }

    /// Copies what is at this path into the store, and looks in its bytes for the places. Gives its content as the engine
    /// answers it, or `None` where nothing is there. A symbolic link is kept as the link, where it leads in its content: what
    /// it leads to is no part of the output, and whoever reads through it asks for that.
    pub fn put(&self, path: &Path, search: &mut Search) -> Result<Option<String>> {
        if fs::symlink_metadata(path).is_ok_and(|there| there.is_symlink()) {
            let to = fs::read_link(path).on(path.display())?;
            search.whole(to.as_os_str().as_bytes());
            return Ok(Some(world::link_content(to.as_os_str().as_bytes())));
        }
        self.put_through(path, search)
    }

    /// As [`Store::put`], but a symbolic link at the path is kept as what it leads to: where a host's checkout put it there.
    pub fn put_through(&self, path: &Path, search: &mut Search) -> Result<Option<String>> {
        match world::content(path, &mut |object| self.put_object(object, search)) {
            Ok(content) => Ok(Some(content)),
            Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
            Err(error) => Err(error).on(path.display()),
        }
    }

    fn put_object(&self, object: Object, search: &mut Search) -> io::Result<String> {
        let scratch = self.scratch();
        let digest = match object {
            Object::File(path) => {
                search.begin();
                let (digest, is_written_to) = world::take_in(path, &scratch, &mut |part| search.part(part))?;
                if is_written_to {
                    self.written_to.borrow_mut().push(path.to_owned());
                }
                digest
            }
            Object::List(bytes) => {
                search.whole(bytes);
                fs::write(&scratch, bytes)?;
                world::digest(bytes)
            }
        };
        fs::rename(&scratch, self.object(&digest))?;
        Ok(digest)
    }

    /// Puts this content at a path, in place of what is there. False where the store does not have all of it as it was;
    /// nothing is changed then. `Refused` where the system refused a step in the project, with the path that it names.
    /// A directory that stands at the path is removed only with `dir_goes`, which the caller gives where it is the
    /// unit's own ([`crate::engine::Engine::dir_is_its_own`]); else it stays, with all that is in it, and the refusal
    /// says `EISDIR`, as an open of a directory does.
    pub fn restore(&self, content: &str, path: &Path, dir_goes: bool) -> Result<std::result::Result<bool, Refused>> {
        let Some(parent) = path.parent() else {
            let error = io::Error::new(ErrorKind::InvalidInput, "it has no directory");
            return Ok(Err(Refused { path: path.to_owned(), error }));
        };
        if let Err(refused) = make_dirs(parent) {
            return Ok(Err(refused));
        }
        let name = path.file_name().unwrap_or_default().to_string_lossy();
        let beside = parent.join(format!(".{name}.incremental-{}", engine()));
        if let Err(refused) = remove_refused(&beside) {
            return Ok(Err(refused));
        }
        // An engine that is killed here leaves a half beside the output. The next one in this project finds it by this note.
        let _held = note_half(&self.halves(), &beside)?;
        let restored = self.restore_beside(content, path, &beside, dir_goes);
        // What was built beside goes where the output could not take it: the note stays only where it could not go.
        if !matches!(restored, Ok(true)) && remove_refused(&beside).is_err() {
            return Ok(restored);
        }
        remove(&note_of(&self.halves(), &beside))?;
        Ok(restored)
    }

    /// Whether the store has the object of this content, without a look at what is in it. A link needs none.
    pub fn has_object(&self, content: &str) -> bool {
        let (kind, digest) = world::kind_of(content);
        kind == Kind::Link || self.object_of_any(digest).exists()
    }

    /// Takes the digests of objects that no store here holds, but whose bytes the host checked it can bring, as from
    /// another machine's store, for a look that does not bring them: what it foresees put back counts them as there and
    /// whole ([`Store::has_or_promised`], [`Store::can_restore_or_promised`]). Nothing that puts an output back counts
    /// them. Only the bytes of a file or of a program are promised: a directory is there only where its list is, as what it
    /// holds is read from its list.
    pub fn promise(&mut self, digests: impl IntoIterator<Item = String>) {
        self.promised.extend(digests);
    }

    /// Whether this content is the bytes of a file or a program whose object is promised ([`Store::promise`]).
    fn is_promised(&self, content: &str) -> bool {
        let (kind, digest) = world::kind_of(content);
        matches!(kind, Kind::File | Kind::Program) && self.promised.contains(digest)
    }

    /// [`Store::has_object`], where a promised object ([`Store::promise`]) counts too. Only for what a look foresees.
    pub fn has_or_promised(&self, content: &str) -> bool {
        self.has_object(content) || self.is_promised(content)
    }

    /// What lies at the place of an output and below it once this content is put there, each by its path below it, the
    /// place itself by the empty path: `None` where the store does not have a list of it.
    pub fn entries(&self, content: &str) -> io::Result<Option<Vec<(PathBuf, Entry)>>> {
        let mut entries = Vec::new();
        Ok(self.entries_into(content, PathBuf::new(), &mut entries)?.then_some(entries))
    }

    fn entries_into(&self, content: &str, at: PathBuf, entries: &mut Vec<(PathBuf, Entry)>) -> io::Result<bool> {
        if let Some(to) = world::link_target(content) {
            entries.push((at, Entry::Link(to)));
            return Ok(true);
        }
        let (kind, digest) = world::kind_of(content);
        if kind != Kind::Tree {
            entries.push((at, Entry::File(content.to_owned())));
            return Ok(true);
        }
        let object = self.object_of_any(digest);
        let list = match fs::read(&object) {
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(false),
            list => list?,
        };
        let Some(list) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else { return Ok(false) };
        let kinds = list.iter().map(|(name, content)| (name.clone(), foreseen::kind_in_list(content))).collect();
        entries.push((at.clone(), Entry::Tree(content.to_owned(), kinds)));
        for (name, content) in list {
            let below = at.join(OsString::from_vec(name));
            if let Some(to) = content.strip_prefix(world::LINK) {
                entries.push((below, Entry::Link(to.to_vec())));
            } else if !self.entries_into(&String::from_utf8_lossy(&content), below, entries)? {
                return Ok(false);
            }
        }
        Ok(true)
    }

    /// Whether the store has all of this content as it was, as [`Store::restore`] needs it. It changes nothing.
    pub fn can_restore(&self, content: &str) -> Result<bool> {
        self.has_whole(content, false).on(content)
    }

    /// [`Store::can_restore`], where a promised object ([`Store::promise`]) that no store here holds counts as there and
    /// whole. One that a store holds is read as always: a damaged one is not made good by a promise. The list of a
    /// directory is read as always. Only for what a look foresees: nothing is put back from a promise.
    pub fn can_restore_or_promised(&self, content: &str) -> Result<bool> {
        self.has_whole(content, true).on(content)
    }

    fn has_whole(&self, content: &str, or_promised: bool) -> io::Result<bool> {
        let (kind, digest) = world::kind_of(content);
        if kind == Kind::Link {
            return Ok(true);
        }
        let object = self.object_of_any(digest);
        if !object.exists() {
            return Ok(or_promised && self.is_promised(content));
        }
        if kind != Kind::Tree {
            return Ok(world::copy(&object, None)? == digest);
        }
        let list = fs::read(&object)?;
        let Some(entries) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else {
            return Ok(false);
        };
        for (_, content) in entries {
            if !content.starts_with(world::LINK) && !self.has_whole(&String::from_utf8_lossy(&content), or_promised)? {
                return Ok(false);
            }
        }
        Ok(true)
    }

    /// Keeps the content of a file of the project before a check gives it another one. Gives where, to be removed once the
    /// file is as it was.
    pub fn keep_original(&self, path: &Path, was: &[u8], made: &[u8]) -> Result<PathBuf> {
        let name = path.as_os_str().as_bytes();
        let (scratch, place) = (self.scratch(), self.dir.join("originals").join(world::digest(name)));
        fs::create_dir(&scratch).on(scratch.display())?;
        for (part, bytes) in [("path", name), ("was", was), ("made", made)] {
            fs::write(scratch.join(part), bytes).on(scratch.display())?;
        }
        remove(&place)?;
        fs::rename(&scratch, &place).on(place.display())?;
        Ok(place)
    }

    /// Lets one engine at a time begin that shares a project with others. The lock ends with the file that this gives.
    pub fn begins_alone(&self) -> Result<fs::File> {
        let dir = self.dir.join("originals");
        let lock = || fs::File::open(&dir).and_then(|file| file.lock().map(|()| file));
        lock().on(dir.display())
    }

    /// Puts the files of this project back that a check changed and that it could not put back, because it was killed. Gives
    /// each that somebody edited since then or removed, or that lies behind a symbolic link that a result left, with where its old
    /// content is and why, and leaves it alone.
    pub fn put_back(&self, root: &Path) -> Result<Vec<NotBack>> {
        let dir = self.dir.join("originals");
        let mut edited = Vec::new();
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let place = entry.on(dir.display())?.path();
            let read = |part: &str| fs::read(place.join(part)).on(place.display());
            let path = PathBuf::from(OsString::from_vec(read("path")?));
            if !path.starts_with(root) {
                continue;
            }
            let (was, made) = (read("was")?, read("made")?);
            // The check writes each content whole, so anything else is somebody's.
            match fs::read(&path) {
                Ok(now) if now == was => remove(&place)?,
                // Not over a link that somebody put in its place: the file where it leads can be another one.
                Ok(_) if path.is_symlink() => {
                    let why = "it is a symbolic link now, which can lead to a file of somebody".to_owned();
                    edited.push(NotBack { path, was: place.join("was"), why });
                }
                // A link on the way that a result left can lead to a file of somebody: a unit made it, and nobody can tell where it led then.
                Ok(now) if now == made => match crate::links::left_on_the_way(self, root, &path) {
                    Ok(None) => {
                        self.write_whole(&path, &was)?;
                        remove(&place)?;
                    }
                    Ok(Some(link)) => {
                        let why = format!(
                            "{} on the way to it is a symbolic link that a result left, to {}",
                            link.at.display(),
                            link.to()
                        );
                        edited.push(NotBack { path, was: place.join("was"), why });
                    }
                    Err(error) => edited.push(NotBack { path, was: place.join("was"), why: error.to_string() }),
                },
                _ => edited.push(NotBack { path, was: place.join("was"), why: "somebody edited it since".to_owned() }),
            }
        }
        Ok(edited)
    }

    /// Gives a file of the project this content at once: what is at its path is the old content or the new one, also where
    /// the engine is killed. It keeps its permissions.
    pub fn write_whole(&self, path: &Path, bytes: &[u8]) -> Result<()> {
        write_whole(&self.halves(), path, bytes)
    }

    /// The directory of the notes of halves, which [`Store::clean`] removes.
    pub fn halves(&self) -> PathBuf {
        self.dir.join("halves")
    }

    /// Removes what engines left in this project that were killed while they put an output back or wrote a file whole.
    pub fn clean(&self, root: &Path) -> Result<()> {
        let dir = self.dir.join("halves");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let note = entry.on(dir.display())?.path();
            // Another engine may be done with its note by now, or work on its half at this moment.
            let file = match fs::File::open(&note) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                file => file.on(note.display())?,
            };
            if matches!(file.try_lock(), Err(fs::TryLockError::WouldBlock)) {
                continue;
            }
            let mut half = Vec::new();
            (&file).read_to_end(&mut half).on(note.display())?;
            let half = PathBuf::from(OsString::from_vec(half));
            let is_half = half.file_name().is_some_and(|name| name.to_string_lossy().contains(".incremental-"));
            if !is_half || !half.starts_with(root) {
                continue;
            }
            // A unit made the link, and nobody can tell where it led then: what is at its end can be somebody's.
            match crate::links::left_on_the_way(self, root, &half) {
                Ok(None) => {
                    remove(&half)?;
                    remove(&note)?;
                }
                Ok(Some(link)) => crate::aside::tell(&format!(
                    "{}, which an engine left that was killed, stays: {} is a symbolic link that a result left, to {}",
                    half.display(),
                    link.at.display(),
                    link.to()
                )),
                Err(error) => crate::aside::tell(&format!(
                    "{}, which an engine left that was killed, stays: {error}",
                    half.display()
                )),
            }
        }
        Ok(())
    }

    fn restore_beside(
        &self,
        content: &str,
        path: &Path,
        beside: &Path,
        dir_goes: bool,
    ) -> std::result::Result<bool, Refused> {
        // The system names the half beside the output, which nobody knows of: the output is what it is about.
        let named = |refused: Refused| match refused.path == beside {
            true => Refused { path: path.to_owned(), ..refused },
            false => refused,
        };
        if !self.build(content, beside).map_err(named)? {
            return Ok(false);
        }
        // Not through a link: a link that is put back replaces what is at the path, and nothing where it leads.
        let is_dir = |at: &Path| fs::symlink_metadata(at).is_ok_and(|there| there.is_dir());
        if is_dir(path) {
            // A directory that the unit did not write itself stays where it is, with every file in it: `build` makes
            // the tree of this content beside the output, never here, so nothing of the result is lost by leaving it.
            if !dir_goes {
                return Err(Refused { path: path.to_owned(), error: io::Error::from_raw_os_error(libc::EISDIR) });
            }
            remove_refused(path)?;
        } else if is_dir(beside) {
            remove_refused(path)?;
        }
        fs::rename(beside, path).map_err(|error| Refused::of(path, error))?;
        Ok(true)
    }

    fn build(&self, content: &str, path: &Path) -> std::result::Result<bool, Refused> {
        if let Some(to) = world::link_target(content) {
            std::os::unix::fs::symlink(OsStr::from_bytes(&to), path).map_err(|error| Refused::of(path, error))?;
            return Ok(true);
        }
        let (kind, digest) = world::kind_of(content);
        let object = self.object_of_any(digest);
        if !object.exists() {
            return Ok(false);
        }
        let at = |error| Refused::of(path, error);
        if kind != Kind::Tree {
            let same = world::copy(&object, Some(path)).map_err(at)? == digest;
            let mode = if kind == Kind::Program { 0o755 } else { 0o644 };
            fs::set_permissions(path, fs::Permissions::from_mode(mode)).map_err(at)?;
            return Ok(same);
        }
        let list = fs::read(&object).map_err(|error| Refused { path: object.clone(), error })?;
        let Some(entries) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else {
            return Ok(false);
        };
        fs::create_dir(path).map_err(at)?;
        for (name, content) in entries {
            let below = path.join(OsString::from_vec(name));
            if let Some(to) = content.strip_prefix(world::LINK) {
                std::os::unix::fs::symlink(OsStr::from_bytes(to), &below)
                    .map_err(|error| Refused::of(&below, error))?;
            } else if !self.build(&String::from_utf8_lossy(&content), &below)? {
                return Ok(false);
            }
        }
        Ok(true)
    }
}

/// Where the system refused a step of a restore in the project, and its error.
#[derive(Debug)]
pub struct Refused {
    /// The path that the error is about: a directory that can not be written in, where it made or removed an entry in it,
    /// and else what it made or removed.
    pub path: PathBuf,
    /// The error of the system.
    pub error: io::Error,
}

impl Refused {
    /// The error of a step that made or removed this entry, named as [`Refused::path`] says.
    fn of(entry: &Path, error: io::Error) -> Self {
        let in_dir = error.kind() == ErrorKind::PermissionDenied && entry.parent().is_some();
        let path = if in_dir { entry.parent().unwrap_or(entry) } else { entry };
        Self { path: path.to_owned(), error }
    }
}

/// Makes a directory and each above it that is not there.
fn make_dirs(dir: &Path) -> std::result::Result<(), Refused> {
    let mut missing = Vec::new();
    for one in dir.ancestors() {
        match fs::metadata(one) {
            Ok(there) if there.is_dir() => break,
            Ok(_) => return Err(Refused { path: one.to_owned(), error: io::Error::from_raw_os_error(libc::ENOTDIR) }),
            Err(_) => missing.push(one),
        }
    }
    for one in missing.into_iter().rev() {
        match fs::create_dir(one) {
            Err(error) if error.kind() != ErrorKind::AlreadyExists => return Err(Refused::of(one, error)),
            _ => {}
        }
    }
    Ok(())
}

/// Removes what is at a path, if something is there, naming where the system refused.
fn remove_refused(path: &Path) -> std::result::Result<(), Refused> {
    let there = match fs::symlink_metadata(path) {
        Err(error) if error.kind() == ErrorKind::NotFound => return Ok(()),
        there => there.map_err(|error| Refused::of(path, error))?,
    };
    if there.is_dir() {
        let entries = fs::read_dir(path).and_then(Iterator::collect::<io::Result<Vec<_>>>);
        for entry in entries.map_err(|error| Refused { path: path.to_owned(), error })? {
            remove_refused(&entry.path())?;
        }
        fs::remove_dir(path).map_err(|error| Refused::of(path, error))
    } else {
        fs::remove_file(path).map_err(|error| Refused::of(path, error))
    }
}

impl Store {}

/// What [`Store::collect`] removed.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Collected {
    /// Files of records, with all that was in them. One that was written anew without some of them does not count.
    pub records: usize,
    /// Files with the content of outputs and of values.
    pub objects: usize,
}

/// What the caller of [`Store::collect_by`] promises to the records whose maker has its key in [`Maker::by`]: for each text
/// of the key, how many of the newest records of a unit stay, and for how long a unit stays that nobody used. The engine
/// gives the key no meaning of its own.
#[derive(Clone, Debug, Default)]
pub struct Keeps {
    /// The key.
    pub key: String,
    /// Each text with its number and its age.
    pub of: HashMap<String, (usize, Duration)>,
}

/// A result that the caller still uses of a unit ([`Store::collect_by`]). The engine gives it no meaning of its own.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct Used {
    /// Some of its outputs, by name, with the content that [`Kept::Path`] says of each. `None`: the caller can't tell which
    /// result of the unit it uses, so all of the unit stays that can be it.
    pub outputs: Option<BTreeMap<String, String>>,
    /// Who uses it: texts of the caller's key ([`Keeps`]). Where no record of the unit has the outputs, or they are `None`,
    /// each record of the unit stays whose maker says one of these texts, and each one that says none.
    #[serde(default)]
    pub by: BTreeSet<String>,
}

/// The results that the caller still uses, by unit ([`Used`]).
pub type InUse = HashMap<String, Vec<Used>>;

impl Store {
    /// Removes the files of records that were refused when the store was opened. Another version may have written them.
    pub fn drop_refused(&mut self) -> Result<()> {
        let dir = self.dir.join("records");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let path = entry.on(dir.display())?.path();
            if !self.files.contains(&*path.file_name().unwrap_or_default().to_string_lossy()) {
                remove(&path)?;
            }
        }
        self.refused.clear();
        self.unread = None;
        Ok(())
    }

    /// Removes each record that its unit does not keep, and each object that nothing names any more. An object that was written
    /// within the last day stays, because its record may not be written yet. Where a file was refused, nothing is removed,
    /// because nobody knows what it names. It also removes what older engines kept and this one never reads ([`OLDER_PARTS`]).
    ///
    /// What a unit keeps, by the caller's two numbers:
    ///
    /// * `newest`, per unit, plug-in and version: its `newest` newest COMPLETE records, or as many as units of this store rest
    ///   on where that is more ([`Store::rests_on_runs`]), and each one of the same millisecond as the last of these
    ///   ([`Ranks`]). A record that is not complete does not count towards that number and
    ///   is kept by none of the two, because a decision that rests on an earlier record rests on the complete ones
    ///   ([`Store::older`]);
    ///   [`LOOKED_AT`] is what a decision itself reads.
    /// * `age`, per UNIT, not per record: where nobody wrote or used ANY record of a unit for `age`, they all go together,
    ///   so a unit never loses a part of what it rests on and then keeps a result it would not have kept. Where one of them
    ///   is younger than that, none of the unit's `newest` goes, however old it is. A record was used last when any of its file
    ///   was. A unit of which one result can have left something where another one has nothing ([`can_have_left`]) keeps its
    ///   `newest` also where nobody used one, as long as somebody used any record of the store: only they say what was left, and
    ///   whoever looks there can have a result that stays.
    ///
    /// Beside these it keeps each record without which nobody knew what a result of the unit left in a project
    /// ([`keep_who_left_something`]).
    ///
    /// Units share files. What goes is taken out of a file that another unit keeps too ([`Store::take_out`]).
    ///
    /// Beside a run it has two limits. Each costs one more run of a unit later, and nothing is kept wrongly:
    ///
    /// * An object that a run writes again just after this looked at its age is removed all the same.
    /// * A record that nobody used for `age` goes also while a run decides by it, because a run marks what it used at its end.
    ///
    /// So `collect(Duration::ZERO, _)` still empties the store, and a unit that lives keeps the results the caller promised.
    pub fn collect(&mut self, age: Duration, newest: usize) -> Result<Collected> {
        self.collect_by(age, newest, None, &InUse::new())
    }

    /// [`Store::collect`], where the caller promises results for each text of one key of [`Maker::by`] by itself
    /// ([`Keeps`]). A record whose maker has the key is kept by the promise for its text: the newest of its unit, plug-in,
    /// version and text, and its unit and text used within that age. A record with a text that has no promise (a maker that
    /// the caller does not answer for) is kept as a record without the key while its file was written or used within the
    /// last day, and goes after that: the caller may not know a maker yet that wrote a moment ago. A record without the key
    /// is kept by `newest` and `age`, among all records of its unit, plug-in and version, as by [`Store::collect`]: so a
    /// store of such records alone is collected as there, and later records with the key put them out of the newest.
    ///
    /// Beside all that, it keeps for each result in `in_use` the newest record of its unit that has those outputs, whatever its
    /// age and its text. Where two records have them, the older one is not kept by that. Where those that have them are not
    /// complete, did not end well or were withdrawn, none is kept by that, and an empty map of outputs keeps nothing. Where no
    /// record of the unit has them, or the caller can't tell which result it uses ([`Used::outputs`] is `None`), nobody knows
    /// which record it is. Then every record of the unit stays whose maker says one of the texts of [`Used::by`], or no text
    /// of the key, whatever it is: in doubt, a record stays. An unknown unit keeps nothing.
    pub fn collect_by(
        &mut self,
        age: Duration,
        newest: usize,
        keeps: Option<&Keeps>,
        in_use: &InUse,
    ) -> Result<Collected> {
        let dir = self.dir.join("records");
        // Who takes records out goes by what is there, and nobody else does it meanwhile ([`Store::take_out`]).
        let _lock = fs::File::open(&dir).and_then(|dir| dir.lock().map(|()| dir)).on(dir.display())?;
        self.refresh()?;
        self.take_waiting(true);
        if let Some(refused) = self.refused.first() {
            let what = "nothing is removed, because a file cannot be read and may name what is in use";
            return Err(Error::new(format!("{what}; --drop-refused removes that file: {refused}")));
        }
        let most = self.most_runs()?;
        let newest = newest.max(most);
        let since = |age| SystemTime::now().checked_sub(age).unwrap_or(SystemTime::UNIX_EPOCH);
        let oldest = since(age);
        let a_day_ago = since(DAY);
        // When each file of records was last written or used. Nothing is removed here: the two rules below read it.
        let mut used_at: HashMap<String, SystemTime> = HashMap::new();
        self.sweep("records", |name, used| {
            used_at.insert(name.to_owned(), used);
            false
        })?;
        let used_since =
            |record: &Record, oldest: SystemTime| used_at.get(file_of(record)).is_none_or(|used| *used >= oldest);
        // What the caller promised to the records of a text: how many of the newest, and since when one has to be used.
        let promised = |text: &str| {
            let (newest, age) = *keeps?.of.get(text)?;
            Some((newest.max(most), since(age)))
        };
        let withdrawn = self.withdrawn()?;
        let is_used_at_all = |record: &Rc<Record>| {
            used_since(record, oldest)
                || text_of(record, keeps).and_then(promised).is_some_and(|(_, at)| used_since(record, at))
        };
        let is_store_used = !in_use.is_empty() || self.records.values().flatten().any(is_used_at_all);
        let mut goes: HashSet<String> = HashSet::new();
        for (unit, all) in &self.records {
            let stays_used = is_store_used && can_have_left(all);
            let is_used = stays_used || all.iter().any(|record| used_since(record, oldest));
            let mut used_of: HashSet<&str> = HashSet::new();
            for record in all {
                let text = text_of(record, keeps)
                    .filter(|text| promised(text).is_some_and(|(_, at)| stays_used || used_since(record, at)));
                if let Some(text) = text {
                    used_of.insert(text);
                }
            }
            let mut ranks: HashMap<(&str, &str), Ranks> = HashMap::new();
            let mut ranks_of: HashMap<(&str, &str, &str), Ranks> = HashMap::new();
            for record in all {
                let (plugin, version) = (record.maker.plugin.as_str(), record.maker.version.as_str());
                let stays = record.complete == Complete::Yes && {
                    let newer = ranks.entry((plugin, version)).or_default().newer_than(record);
                    match text_of(record, keeps) {
                        None => is_used && newer < newest,
                        Some(text) => match promised(text) {
                            Some((most, _)) => {
                                let newer = ranks_of.entry((plugin, version, text)).or_default().newer_than(record);
                                used_of.contains(text) && newer < most
                            }
                            // In doubt for a day, as without the key
                            None => used_since(record, a_day_ago) && is_used && newer < newest,
                        },
                    }
                };
                if !stays {
                    goes.insert(record.id.clone());
                }
            }
            let mut kept_in_use = false;
            for used in in_use.get(unit).into_iter().flatten() {
                let found = match &used.outputs {
                    Some(outputs) if outputs.is_empty() => continue,
                    Some(outputs) => {
                        let has = |record: &Record| {
                            outputs.iter().all(|(name, content)| {
                                matches!(record.outputs.get(name), Some(Kept::Path(_, its)) if its == content)
                            })
                        };
                        let is_good = |record: &&Rc<Record>| {
                            record.complete == Complete::Yes
                                && record.ended == Ended::Done
                                && !withdrawn.records.contains_key(record.first())
                        };
                        let with_them: Vec<&Rc<Record>> = all.iter().filter(|record| has(record)).collect();
                        match with_them.iter().copied().find(is_good) {
                            Some(record) => Some(vec![record]),
                            // A record that has them and may not be used is the one in use all the same: nothing else stays
                            None if !with_them.is_empty() => Some(Vec::new()),
                            None => None,
                        }
                    }
                    None => None,
                };
                // In doubt, all that can be the result in use stays
                let stays = found.unwrap_or_else(|| {
                    let is_of = |record: &&Rc<Record>| text_of(record, keeps).is_none_or(|text| used.by.contains(text));
                    all.iter().filter(is_of).collect()
                });
                for record in stays {
                    goes.remove(&record.id);
                    kept_in_use = true;
                }
            }
            if is_used || !used_of.is_empty() || kept_in_use {
                keep_who_left_something(all, &mut goes);
            }
        }
        let mut named = HashSet::new();
        for record in self.records.values().flatten().filter(|record| !goes.contains(&record.id)) {
            for kept in record.outputs.values() {
                if let Kept::Path(_, content) = kept {
                    self.name(content, &mut named)?;
                }
            }
        }
        let day = since(DAY);
        let live_views = self.name_views(&goes, oldest, &mut named)?;
        self.sweep("views", |name, written| !live_views.contains(name) && written < day)?;
        self.sweep("layers", |_, written| written < oldest)?;
        let dir = self.dir.join("layers");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let name = Path::new("layers").join(entry.on(dir.display())?.file_name());
            for content in self.read(&name.to_string_lossy(), file::values_of_layers)? {
                self.name(&content, &mut named)?;
            }
        }
        for part in OLDER_PARTS {
            remove(&self.dir.join(part))?;
        }
        // The note of a run that its answers held goes with the last record of that run.
        let runs: HashSet<String> = self
            .records
            .values()
            .flatten()
            .filter(|record| !goes.contains(&record.id))
            .filter_map(|record| record.maker.by.get(crate::answers::RUN).cloned())
            .collect();
        let records = self.take_out(&goes)?;
        if self.dir.join(ANSWERS).is_dir() {
            self.sweep(ANSWERS, |name, written| !runs.contains(name) && written < day)?;
        }
        let objects = self.sweep("objects", |name, written| !named.contains(name) && written < day)?;
        self.sweep("scratch", |_, written| written < day)?;
        Ok(Collected { records, objects })
    }

    /// Removes the records with these names. A file goes when none of its records stays. Else those that stay are written into a
    /// new file, and then the old one goes. Gives how many files went with all that was in them.
    ///
    /// The oldest go first. So one that reads the store meanwhile ([`Store::read_all`]), or after this process was stopped,
    /// never has an earlier record of a unit without a later one that was there. Where that is not enough, none of them holds
    /// from the start ([`Store::give_up`]). A record that two files have counts once ([`Store::add`]), and goes from both. A file
    /// that another engine wrote since this store was read stays.
    fn take_out(&mut self, goes: &HashSet<String>) -> Result<usize> {
        self.forgotten += 1;
        // What this writes itself on the way is none of the files that went.
        let there = self.files.clone();
        let goes = &self.give_up(goes)?;
        let mut files: HashMap<String, Vec<Rc<Record>>> =
            self.files.iter().map(|name| (name.clone(), Vec::new())).collect();
        for record in self.records.values().flatten() {
            files.entry(file_of(record).to_owned()).and_modify(|all| all.push(record.clone()));
        }
        let mut files: Vec<(String, Vec<Rc<Record>>)> = files.into_iter().collect();
        files.sort_by_key(|(name, all)| (all.first().map(|record| record.at_ms), name.clone()));
        let all = self.records.values().flatten();
        let first: HashSet<String> =
            all.filter(|record| goes.contains(&record.id)).map(|record| record.first().to_owned()).collect();
        let mut count = 0;
        for (name, all) in files {
            let has_one = self.stated_again.get(&name).is_some_and(|all| !all.is_disjoint(&first));
            let (go, mut stay): (Vec<_>, Vec<_>) = all.into_iter().partition(|record| goes.contains(&record.id));
            if go.is_empty() && !stay.is_empty() && !has_one {
                continue;
            }
            for record in go.iter().chain(&stay) {
                self.records.entry(record.unit.clone()).and_modify(|all| all.retain(|one| one.id != record.id));
            }
            count += usize::from(stay.is_empty() && there.contains(&name));
            if !stay.is_empty() {
                stay.sort_by_key(|record| place_of(record));
                self.write_anew(&name, &stay)?;
            }
            remove(&self.dir.join("records").join(&name))?;
            self.files.remove(&name);
            self.stated_again.remove(&name);
        }
        self.records.retain(|_, all| !all.is_empty());
        Ok(count)
    }

    /// Says of the records of a unit that go that they may miss something, where one of them could hold with another one gone and
    /// does not now ([`Store::holds_without_one`]), or could be put back beside a file of which nobody knows any more
    /// ([`leaves_something`]), or could say on the way that the unit has more than it has ([`says_more_on_the_way`]): one that is given
    /// up does not say that. It is written first, in one file for each plug-in and version, which comes at
    /// once and goes last: from then on none of these records holds, and none counts as a run. Gives the names of the records
    /// that go now.
    fn give_up(&mut self, goes: &HashSet<String>) -> Result<HashSet<String>> {
        let runs = self.most_runs()?;
        let mut of_maker: Vec<(Rc<Maker>, Vec<Record>)> = Vec::new();
        for all in self.records.values() {
            let mut makers: HashMap<(&str, &str), (Ranks, Vec<Ranked>)> = HashMap::new();
            // Then one that may miss something is given up too, as it counts for what the unit has like all others.
            let says_more = says_more_on_the_way(all, goes);
            for record in all.iter().filter(|record| says_more || record.complete == Complete::Yes) {
                let of_these = (record.maker.plugin.as_str(), record.maker.version.as_str());
                let (ranks, go) = makers.entry(of_these).or_default();
                let newer = ranks.newer_than(record);
                if goes.contains(&record.id) {
                    go.push((newer, record));
                }
            }
            let go = makers.into_values().map(|(_, go)| go);
            let go = go.filter(|go| says_more || self.holds_without_one(go, runs) || leaves_something(all, goes, go));
            for (_, record) in go.flatten() {
                let given_up = Record {
                    id: String::new(),
                    of: Some(record.first().to_owned()),
                    complete: Complete::No(GIVEN_UP.into()),
                    notes: record.notes[..1].to_vec(),
                    carried: Vec::new(),
                    sees: None,
                    ..Record::clone(record)
                };
                match of_maker.iter_mut().find(|(maker, _)| *maker == record.maker) {
                    Some((_, records)) => records.push(given_up),
                    None => of_maker.push((record.maker.clone(), vec![given_up])),
                }
            }
        }
        let given_up: HashSet<String> =
            of_maker.iter().flat_map(|(_, all)| all).filter_map(|one| one.of.clone()).collect();
        for (maker, records) in of_maker {
            self.write(&maker, records)?;
        }
        let all = self.records.values().flatten();
        let go = all.filter(|record| goes.contains(&record.id) || given_up.contains(record.first()));
        Ok(go.map(|record| record.id.clone()).collect())
    }

    /// Whether one of these records of a unit, which all go, the oldest first, can hold on the way and did not before, where
    /// units rest on so many of their last runs ([`Store::rests_on_runs`]). Such a record holds only while it has all that those
    /// runs asked. Of runs one after the other each has what the ones before it asked, and those go before it. But two at once
    /// have nothing of each other, and then the later one lacks what the earlier one asked, which nobody knows once that is
    /// gone.
    fn holds_without_one(&self, go: &[Ranked], runs: usize) -> bool {
        let questions = |list: &Notes| list.iter().map(|note| self.facts.notes.get(*note).question).collect::<Vec<_>>();
        go.iter().filter(|(newer, _)| *newer < runs).any(|(newer, run)| {
            let itself = run.notes.len() - run.carried.len();
            let before = std::iter::repeat_n(0, itself).chain(run.carried.iter().copied());
            let counts = |(before, _): &(usize, &Notes)| before.saturating_add(newer + 1) <= runs;
            let asked: Set<QuestionNo> =
                before.zip(&run.notes).filter(counts).flat_map(|(_, list)| questions(list)).collect();
            go.iter().filter(|(_, other)| other.at_ms >= run.at_ms).any(|(_, other)| {
                let has: Set<QuestionNo> = other.notes.iter().flat_map(&questions).collect();
                !asked.is_subset(&has)
            })
        })
    }

    /// Writes these records of one file into a new one. They keep their names ([`Record::first`]), when they were written, and
    /// when that file was used last. All of it is on the disk before this returns.
    fn write_anew(&mut self, file: &str, records: &[Rc<Record>]) -> Result<()> {
        let dir = self.dir.join("records");
        let used = match fs::metadata(dir.join(file)).and_then(|there| there.modified()) {
            // Another process has taken it out meanwhile.
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(()),
            used => used.on(dir.join(file).display())?,
        };
        let again = |record: &Rc<Record>| Record { of: Some(record.first().to_owned()), ..(**record).clone() };
        let records: Vec<Record> = records.iter().map(again).collect();
        let (name, bytes) = file::write_records(&self.facts, &records[0].maker, records[0].at_ms, &records);
        let scratch = self.scratch();
        let write = |mut to: fs::File| {
            to.write_all(&bytes)?;
            to.set_modified(used)?;
            to.sync_all()
        };
        fs::File::create(&scratch).and_then(write).on(scratch.display())?;
        fs::rename(&scratch, dir.join(&name)).on(dir.join(&name).display())?;
        fs::File::open(&dir).and_then(|dir| dir.sync_all()).on(dir.display())?;
        for (place, record) in records.into_iter().enumerate() {
            self.add(Record { id: format!("{name}:{place}"), ..record });
        }
        self.files.insert(name);
        Ok(())
    }

    /// Notes that units rest on what their last so many runs asked ([`Unit::carry_runs`](crate::message::Unit::carry_runs)).
    /// Who collects has no plug-in to ask. The largest number of all who used this store counts, so each has a file of its own.
    pub fn rests_on_runs(&self, runs: usize) -> Result<()> {
        if runs <= self.most_runs()? {
            return Ok(());
        }
        let dir = self.dir.join("runs");
        fs::create_dir_all(&dir).on(dir.display())?;
        fs::write(dir.join(runs.to_string()), "").on(dir.display())?;
        self.runs.set(Some(runs));
        Ok(())
    }

    fn most_runs(&self) -> Result<usize> {
        if let Some(runs) = self.runs.get() {
            return Ok(runs);
        }
        let dir = self.dir.join("runs");
        let all = match fs::read_dir(&dir).and_then(Iterator::collect::<io::Result<Vec<_>>>) {
            Err(error) if error.kind() == ErrorKind::NotFound => Vec::new(),
            all => all.on(dir.display())?,
        };
        let numbers = all.iter().filter_map(|entry| entry.file_name().to_str()?.parse().ok());
        let most = numbers.max().unwrap_or(0);
        self.runs.set(Some(most));
        Ok(most)
    }

    /// The names of the files of lists that have one that a record that stays saw, or at which it was found to hold too, or that
    /// such a list names. Adds the contents that they name, by which a plug-in can say where two answers differ, and the
    /// keys of these records.
    fn name_views(
        &mut self,
        goes: &HashSet<String>,
        oldest: SystemTime,
        named: &mut HashSet<String>,
    ) -> Result<HashSet<String>> {
        let records = self.records.values().flatten().filter(|record| !goes.contains(&record.id));
        let sees: Vec<Sees> = records.filter_map(|record| record.sees.clone()).collect();
        named.extend(sees.iter().filter_map(|sees| sees.keys.clone()));
        let mut open: Vec<Digest> = sees.into_iter().map(|sees| sees.view).collect();
        for entry in fs::read_dir(&self.dir).on(self.dir.display())? {
            let entry = entry.on(self.dir.display())?;
            let name = entry.file_name().to_string_lossy().into_owned();
            let is_keeps = name.starts_with("keeps-");
            if !is_keeps && !name.starts_with("differs-") {
                continue;
            }
            let written = entry.metadata().and_then(|there| there.modified()).on(entry.path().display())?;
            if written < oldest {
                remove(&entry.path())?;
            } else if is_keeps {
                open.extend(self.read(&name, |_, bytes| file::views_of_keeps(bytes))?);
            }
        }
        let files = self.written_views(&self.dir.clone())?;
        let mut place: HashMap<Digest, (&String, &views::Written)> = HashMap::new();
        for (name, written) in &files {
            place.extend(written.iter().map(|one| (one.digest, (name, one))));
        }
        let (mut live, mut seen) = (HashSet::new(), HashSet::new());
        while let Some(digest) = open.pop() {
            let Some((name, written)) = place.get(&digest).filter(|_| seen.insert(digest)) else { continue };
            live.insert((*name).clone());
            for item in &written.items {
                match item {
                    views::WrittenItem::View(digest) => open.push(*digest),
                    views::WrittenItem::Note(note) => {
                        if let Answer::Found(content) = &self.facts.notes.get(*note).answer {
                            named.insert(world::kind_of(content).1.to_owned());
                        }
                    }
                }
            }
        }
        Ok(live)
    }

    /// Adds the digests that this content names. A link names none.
    fn name(&self, content: &str, named: &mut HashSet<String>) -> Result<()> {
        let (kind, digest) = world::kind_of(content);
        if kind == Kind::Link || !named.insert(digest.to_owned()) || kind != Kind::Tree {
            return Ok(());
        }
        let list = match fs::read(self.object(digest)) {
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(()),
            list => list.on(self.object(digest).display())?,
        };
        for (_, content) in world::read_list(&list).unwrap_or_default() {
            if !content.starts_with(world::LINK) {
                self.name(&String::from_utf8_lossy(&content), named)?;
            }
        }
        Ok(())
    }

    fn sweep(&self, part: &str, mut goes: impl FnMut(&str, SystemTime) -> bool) -> Result<usize> {
        let dir = self.dir.join(part);
        let mut count = 0;
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let entry = entry.on(dir.display())?;
            let written = match entry.metadata().and_then(|there| there.modified()) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                written => written.on(entry.path().display())?,
            };
            if goes(&entry.file_name().to_string_lossy(), written) {
                remove(&entry.path())?;
                count += 1;
            }
        }
        Ok(count)
    }
}

/// A file of records that was read, or why it is refused. `None` where it was gone by then.
type ReadFile = Option<std::result::Result<Unread, file::Refused>>;

/// So many files are read before what they have is taken in: their bytes are all there at once.
const FILES_AT_ONCE: usize = 1024;

/// A thread is not started for fewer files than these: that costs about as much as to read two.
const FILES_FOR_A_THREAD: usize = 32;

/// Reads these files of records and checks each against its name, on several threads where there are many. That rests on nothing but
/// the file, and is much of what it costs to open a store. In the order of the names.
fn read_files(records: &Path, names: &[String]) -> Vec<ReadFile> {
    let read = |name: &String| match fs::read(records.join(name)) {
        Err(error) if error.kind() == ErrorKind::NotFound => None,
        Err(why) => Some(Err(file::Refused { why: Error::new(why.to_string()), is_damaged: true })),
        Ok(bytes) => {
            profile::bytes(Class::Records, bytes.len());
            profile::note("record_files_read", 1);
            Some(Unread::new(name.clone(), bytes))
        }
    };
    let read = |names: &[String]| names.iter().map(read).collect::<Vec<_>>();
    let threads = std::thread::available_parallelism().map_or(1, usize::from).min(8);
    let mut parts = names.chunks(names.len().div_ceil(threads).max(FILES_FOR_A_THREAD));
    let first = parts.next().unwrap_or_default();
    std::thread::scope(|scope| {
        let read = &read;
        let begin = |part| (part, std::thread::Builder::new().spawn_scoped(scope, move || read(part)));
        let others: Vec<_> = parts.map(begin).collect();
        let mut files = read(first);
        for (part, thread) in others {
            // Where the system gives no more threads, this one reads them itself.
            files.extend(thread.map_or_else(|_| read(part), |one| one.join().unwrap_or_else(|_| read(part))));
        }
        files
    })
}

/// The name of the file that has a record.
fn file_of(record: &Record) -> &str {
    record.id.split(':').next().unwrap_or_default()
}

/// Its place in that file.
fn place_of(record: &Record) -> usize {
    record.id.split_once(':').and_then(|(_, place)| place.parse().ok()).unwrap_or_default()
}

/// A name of a record, `FILE:PLACE`, with the place as a number: `:10` comes after `:9`.
fn name_and_place(id: &str) -> (&str, usize) {
    let (name, place) = id.split_once(':').unwrap_or((id, ""));
    (name, place.parse().unwrap_or_default())
}

/// A record, and how many of its unit are newer ([`Ranks`]).
type Ranked<'r> = (usize, &'r Rc<Record>);

/// Counts how many of the records of a unit that a decision goes by are surely newer than each of them. It is given them as
/// [`Store::records`] has them, the newest first.
///
/// Two engines at once can write in the same millisecond, and nobody can say later which of the two was the last one. Their
/// order in the store is always the same one, and it says nothing of that. So neither counts as newer than the other: both
/// are among the last runs of the unit, or none is.
#[derive(Debug, Default)]
pub struct Ranks {
    counted: usize,
    newer: usize,
    at_ms: Option<u64>,
}

impl Ranks {
    /// How many of those that it was given are newer than this one, which comes after them.
    pub fn newer_than(&mut self, record: &Record) -> usize {
        if self.at_ms.replace(record.at_ms) != Some(record.at_ms) {
            self.newer = self.counted;
        }
        self.counted += 1;
        self.newer
    }
}

/// Where a record stands among the records of its unit, the larger the newer: when it was written, then the record of the run
/// that it states ([`Record::first`]), then its own name. A file that is written anew keeps the time and the record of the run
/// of each record in it, and so its place among records of the same millisecond, which two engines at once can write. The own
/// name decides only between two statements of one record.
fn order(record: &Record) -> (u64, (&str, usize), (&str, usize)) {
    (record.at_ms, name_and_place(record.first()), name_and_place(&record.id))
}

/// A place in a project, and the path below it.
type At<'r> = (&'r str, &'r str);

/// What a record has at each place, and whether that is a directory.
type Places<'r> = HashMap<At<'r>, (&'r str, bool)>;

/// Where each output of this record is, what it has there, and whether that is a directory.
fn places_of<'r>(record: &'r Record) -> Places<'r> {
    let place = |kept: &'r Kept| match kept {
        Kept::Path(at, content) => {
            Some(((at.place.as_str(), at.path.as_str()), (content.as_str(), world::kind_of(content).0 == Kind::Tree)))
        }
        Kept::Text(_) => None,
    };
    record.outputs.values().filter_map(place).collect()
}

/// The text of the caller's key in the maker of a record ([`Keeps`]), where both are there.
fn text_of<'r>(record: &'r Record, keeps: Option<&Keeps>) -> Option<&'r str> {
    keeps.and_then(|keeps| record.maker.by.get(&keeps.key)).map(String::as_str)
}

/// Takes those of these records of a unit from the ones that go that alone say what a result left in a project.
///
/// Where a result is put back, the engine takes away what others left, or says that it was left, so that nobody is kept who looks
/// there. It knows that from their records alone, whether they are complete or not, and only of what is as one of them had it: a file
/// or a directory at a place where this result has nothing, and a directory at the place of an output that is none in this result,
/// without which it could not be put back at all. So a record stays where one of those that stay would need to know what it left,
/// and none of them has the same content there. One that stays by this counts with the others then, so this goes on until none is
/// found. Where all results of a unit have files at the same places, whichever is put back writes over the other one, and none
/// stays by this. Where none of a unit would stay, as where each of its runs may miss something, the newest does: the next run can
/// have other places.
///
/// What a unit has to which a run does not come is what all of its good results have that are whole in their places
/// ([`Engine::has_now`](crate::engine::Engine)), and where all have the same places, nobody looks whether one is whole. So that must not
/// be more without those that go:
/// - One that has nothing at a place stays where each good one that stays has something there. That is one for each place at most.
/// - One stays that can be whole in one project with one that stays and has more ([`can_be_beside`]). It can go where a good one that stays
///   has nothing but what this one has, since that is whole wherever this one is, and lacks the same. The more often results differ
///   in what they have at one place, the fewer stay by this.
///
/// One case is left: a file or a directory in one project whose record went when all results of the unit had the same places, and a
/// result with other places that another project made after that.
fn keep_who_left_something(all: &[Rc<Record>], goes: &mut HashSet<String>) {
    let good: HashSet<&str> =
        all.iter().filter(|record| record.ended == Ended::Done).map(|record| record.id.as_str()).collect();
    let all: Vec<_> = all.iter().map(|record| (record.id.as_str(), places_of(record))).collect();
    // Of those that stay: how many have each place, where one has something else than a directory, and what they have there.
    let mut there: HashMap<At, usize> = HashMap::new();
    let mut no_dirs: HashSet<At> = HashSet::new();
    let mut said: HashSet<(At, &str)> = HashSet::new();
    let mut new: Vec<_> = all.iter().filter(|(name, _)| !goes.contains(*name)).collect();
    let mut count = 0;
    loop {
        for (_, places) in new {
            count += 1;
            for (at, (content, is_dir)) in places {
                *there.entry(*at).or_default() += 1;
                said.insert((*at, content));
                if !is_dir {
                    no_dirs.insert(*at);
                }
            }
        }
        let is_needed = |at: &At, is_dir: bool| {
            is_dir && no_dirs.contains(at) || there.get(at).is_none_or(|records| *records < count)
        };
        let says_alone = |(name, places): &&(&str, Places)| {
            let says = |(at, (content, is_dir)): (&At, &(&str, bool))| {
                is_needed(at, *is_dir) && !said.contains(&(*at, *content))
            };
            goes.contains(*name) && places.iter().any(says)
        };
        let stay: Vec<_> = all.iter().filter(|(name, _)| good.contains(name) && !goes.contains(*name)).collect();
        // What each good one has that stays.
        let each_has: Vec<&At> = stay.first().map_or(Vec::new(), |(_, first)| {
            first.keys().filter(|at| stay.iter().all(|(_, places)| places.contains_key(at))).collect()
        });
        let says_what_it_lacks = |(name, places): &&(&str, Places)| {
            if !goes.contains(*name) || !good.contains(name) {
                return false;
            }
            let mut beside = stay.iter().filter(|(_, one)| can_be_beside(one, places)).peekable();
            each_has.iter().any(|at| !places.contains_key(at))
                || beside.peek().is_some() && beside.all(|(_, one)| has_more(one, places))
        };
        let Some(one) = all.iter().find(|one| says_alone(one) || says_what_it_lacks(one)) else { return };
        goes.remove(one.0);
        new = vec![one];
    }
}

/// Whether one of these records of a unit can have left something where a good one has nothing.
fn can_have_left(all: &[Rc<Record>]) -> bool {
    let [first, others @ ..] = all else { return false };
    let first = places_of(first);
    // Nearly all results of a unit have the same places.
    let is_alike = |places: Places| places.len() == first.len() && !has_more(&places, &first);
    if others.iter().all(|record| is_alike(places_of(record))) {
        return false;
    }
    let all: Vec<_> = all.iter().map(|record| (record.ended == Ended::Done, places_of(record))).collect();
    let mut good = all.iter().filter(|(is_good, _)| *is_good);
    good.any(|(_, places)| all.iter().any(|(_, one)| has_more(one, places)))
}

/// Whether the first of these two results has something at a place where the second one has nothing.
fn has_more(one: &Places, than: &Places) -> bool {
    one.keys().any(|at| !than.contains_key(at))
}

/// Whether both of these results can be whole in one project: they have the same wherever both have something.
fn can_be_beside(one: &Places, other: &Places) -> bool {
    one.iter().all(|(at, what)| other.get(at).is_none_or(|its| its == what))
}

/// Whether what a unit has could be more on the way, as one of these records of it that go is gone and another one is not
/// ([`keep_who_left_something`]). Where a good one stays, one stays that lacks what those that go lack.
fn says_more_on_the_way(all: &[Rc<Record>], goes: &HashSet<String>) -> bool {
    let good = all.iter().filter(|record| record.ended == Ended::Done);
    let (go, stay): (Vec<_>, Vec<_>) = good.partition(|record| goes.contains(&record.id));
    let go: Vec<_> = go.into_iter().map(|record| places_of(record)).collect();
    let is_more = |one, than| has_more(one, than) && (stay.is_empty() || can_be_beside(one, than));
    go.iter().any(|one| go.iter().any(|than| is_more(one, than)))
}

/// Whether one of these records, which are complete and go, could be put back on the way when nobody knows any more what
/// another result of the unit left, or could not be for that ([`keep_who_left_something`]). `all` are those of the unit, and
/// the oldest go first.
fn leaves_something(all: &[Rc<Record>], goes: &HashSet<String>, go: &[Ranked]) -> bool {
    let (going, staying): (Vec<&Rc<Record>>, Vec<_>) = all.iter().partition(|record| goes.contains(&record.id));
    let staying = staying.into_iter().flat_map(|record| places_of(record));
    let known: HashSet<(At, &str)> = staying.map(|(at, (content, _))| (at, content)).collect();
    // Each place of which something goes that no other record says, with whether that is a directory, and since when.
    let mut open: HashMap<(At, bool), u64> = HashMap::new();
    for record in going {
        for (at, (content, is_dir)) in places_of(record) {
            if !known.contains(&(at, content)) {
                let since = open.entry((at, is_dir)).or_insert(record.at_ms);
                *since = record.at_ms.min(*since);
            }
        }
    }
    go.iter().any(|(_, record)| {
        let own = places_of(record);
        let needs = |at: &At, is_dir: bool| match own.get(at) {
            None => true,
            Some((_, has_dir)) => is_dir && !has_dir,
        };
        open.iter().any(|((at, is_dir), since)| *since <= record.at_ms && needs(at, *is_dir))
    })
}

/// Where the layers of a version of a plug-in are.
fn layers_of(maker: &Maker) -> String {
    format!("layers/{}", world::digest(format!("{}\0{}", maker.plugin, maker.version).as_bytes()))
}

/// Where a store keeps something of this kind for a version of a plug-in.
fn for_version(kind: &str, maker: &Maker) -> String {
    format!("{kind}-{}", world::digest(format!("{}\0{}", maker.plugin, maker.version).as_bytes()))
}

/// The file of a store with the time of its last record. Who writes records has it locked meanwhile.
const LAST_TIME: &str = "last-time";

/// What older engines kept in the store and this one never reads: `sets`, the fact sets for a run without the plug-in, and
/// `loads`, what the load program of a plug-in read, which spared the next run its load. A run leaves them alone, so none
/// fails on them; [`Store::collect`] removes them, as nothing reads them, and their own README says that they can be deleted
/// at any moment.
pub const OLDER_PARTS: [&str; 2] = ["sets", "loads"];

/// Removes what is at a path, if something is there.
pub fn remove(path: &Path) -> Result<()> {
    let removed = match fs::symlink_metadata(path) {
        Ok(there) if there.is_dir() => fs::remove_dir_all(path),
        Ok(_) => fs::remove_file(path),
        Err(error) => Err(error),
    };
    match removed {
        Err(error) if error.kind() != ErrorKind::NotFound => Err(error).on(path.display()),
        _ => Ok(()),
    }
}

/// Whether nothing can be written at a place, whoever is right about it: a look at a store that is only read still serves.
fn is_shut(error: &io::Error) -> bool {
    use ErrorKind::{PermissionDenied, QuotaExceeded, ReadOnlyFilesystem, StorageFull};
    matches!(error.kind(), PermissionDenied | QuotaExceeded | ReadOnlyFilesystem | StorageFull)
}

/// The key of the store in this directory, where one is there: nothing is made.
fn key_there(dir: &Path) -> Result<Option<hidden::Key>> {
    let path = dir.join("key");
    match fs::read(&path) {
        Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
        bytes => Ok(hidden::Key::new(&bytes.on(path.display())?)),
    }
}

/// The key with which a look that runs nothing hides the values of variables, for a host that has none of its own: that of
/// the store in this directory, or, where it has none, one that nobody has and that nothing keeps. Such a store holds no
/// value hidden with a key there either, so nothing is compared otherwise than with the key that a run makes.
pub fn key_for_look(dir: &Path) -> Result<hidden::Key> {
    key_there(dir)?.map_or_else(hidden::Key::random, Ok)
}

/// The key with which the values of variables are hidden in the store in this directory, for a host that has none of its own
/// ([`hidden`]). The first who asks makes it. Nobody else may read it, and a copy of the store that goes
/// elsewhere is better made without it.
pub fn key_in(dir: &Path) -> Result<hidden::Key> {
    let path = dir.join("key");
    let read = || key_there(dir);
    if let Some(key) = read()? {
        return Ok(key);
    }
    let (scratch, key) = (scratch_in(&dir.join("scratch")), hidden::Key::random()?);
    let file = fs::OpenOptions::new().write(true).create_new(true).mode(0o600).open(&scratch);
    match file.and_then(|mut file| file.write_all(key.bytes())) {
        // Nothing that is made with this key can be written there either.
        Err(error) if is_shut(&error) => return Ok(key),
        written => written.on(scratch.display())?,
    }
    match fs::hard_link(&scratch, &path) {
        // Another engine was first, or what is there is no key.
        Err(error) if error.kind() == ErrorKind::AlreadyExists => match read()? {
            Some(other) => fs::remove_file(&scratch).on(scratch.display()).map(|()| other),
            None => fs::rename(&scratch, &path).on(path.display()).map(|()| key),
        },
        linked => linked.and_then(|()| fs::remove_file(&scratch)).on(path.display()).map(|()| key),
    }
}

/// A path in this directory that no other one gets, in this process or another engine.
fn scratch_in(dir: &Path) -> PathBuf {
    static NEXT: AtomicU64 = AtomicU64::new(0);
    let number = NEXT.fetch_add(1, Ordering::Relaxed);
    dir.join(format!("{}-{number}", engine()))
}

/// The time that the file system of this directory gives to a file that is written now. What was written before has the same
/// time or an earlier one, and what is written after it has the same time or a later one.
pub fn moment_in(dir: &Path) -> io::Result<SystemTime> {
    let path = scratch_in(dir);
    fs::write(&path, b"now")?;
    let time = fs::metadata(&path).and_then(|there| there.modified());
    fs::remove_file(&path)?;
    time
}

/// [`moment_in`] from a file without a name, which leaves the directory and its times as they were.
fn unnamed_moment(dir: &Path) -> io::Result<SystemTime> {
    let file = fs::OpenOptions::new().write(true).mode(0o600).custom_flags(libc::O_TMPFILE).open(dir)?;
    file.metadata()?.modified()
}

/// A directory of the system's temporary directory that nobody else has, which goes with all that is in it when this goes
/// ([`Store::open_for_look`]).
#[derive(Debug)]
pub struct Apart(PathBuf);

impl Apart {
    /// Where it is, until it goes.
    pub fn path(&self) -> &Path {
        &self.0
    }

    fn new() -> Result<Self> {
        let path = scratch_in(&std::env::temp_dir().join("incremental-look"));
        fs::create_dir_all(&path).on(path.display())?;
        Ok(Self(path))
    }
}

impl Drop for Apart {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

/// A file that a check changed, which a killed engine left so, and which a later one does not put back ([`Store::put_back`]).
#[derive(Debug)]
pub struct NotBack {
    /// The file.
    pub path: PathBuf,
    /// Where its content from before the check is.
    pub was: PathBuf,
    /// Why it is not put back.
    pub why: String,
}

/// [`Store::write_whole`] with the directory of the notes of halves of a store.
pub fn write_whole(halves: &Path, path: &Path, bytes: &[u8]) -> Result<()> {
    let parent = path.parent().ok_or_else(|| Error::new(format!("{} has no directory", path.display())))?;
    let name = path.file_name().unwrap_or_default().to_string_lossy();
    let beside = parent.join(format!(".{name}.incremental-{}", engine()));
    remove(&beside)?;
    // An engine that is killed here leaves a half beside the file. The next one in this project finds it by this note.
    let _held = note_half(halves, &beside)?;
    let write = || {
        let permissions = fs::metadata(path)?.permissions();
        fs::write(&beside, bytes)?;
        fs::set_permissions(&beside, permissions)?;
        fs::rename(&beside, path)
    };
    let written = write().on(path.display());
    if written.is_err() {
        remove(&beside)?;
    }
    remove(&note_of(halves, &beside))?;
    written
}

/// Where the note of a half lies.
fn note_of(halves: &Path, half: &Path) -> PathBuf {
    halves.join(world::digest(half.as_os_str().as_bytes()))
}

/// Notes a half before it is there. The note is locked for as long as the file that this gives lives, so also while its
/// engine does, and [`Store::clean`] of another engine leaves the half alone.
fn note_half(halves: &Path, half: &Path) -> Result<fs::File> {
    let note = note_of(halves, half);
    let write = || -> io::Result<fs::File> {
        let mut file = fs::File::create(&note)?;
        // Before the path is in it: a note without one is of an engine that has no half yet. Only [`Store::clean`] of
        // another engine can hold it now, for a moment. Where the file system has no locks, it can take this half, and the
        // engine that writes it then says so.
        let _ = file.lock();
        file.write_all(half.as_os_str().as_bytes())?;
        Ok(file)
    };
    write().on(note.display())
}

/// The answer to the question for an output.
pub fn output(kept: &Kept) -> Answer {
    match kept {
        Kept::Path(_, content) | Kept::Text(content) => Answer::Found(content.clone()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Read;
    use std::os::fd::FromRawFd;

    /// Outputs of one kind out of these: at one place and at others, a text, a directory, and a link that leads to one place or another.
    fn outputs(kind: usize) -> BTreeMap<String, Kept> {
        let path =
            |name: &str, path: &str, content: &str| (name.to_owned(), Kept::Path(path.into(), content.to_owned()));
        let link = |to: &str| world::link_content(to.as_bytes());
        let of = match kind {
            0 => vec![path("a", "out/a", "1")],
            1 => vec![path("a", "out/a", "2")],
            2 => vec![path("a", "out/b", "1")],
            3 => vec![path("a", "out/a", "1"), path("b", "out/b", "1")],
            4 => vec![path("b", "out/a", "1")],
            5 => vec![("a".to_owned(), Kept::Text("out/a".to_owned()))],
            6 => vec![path("a", "out/a", &link("x"))],
            7 => vec![path("a", "out/a", &link("y"))],
            8 => vec![path("a", "out/a", "tree 1")],
            9 => vec![path("a", "", "1")],
            _ => Vec::new(),
        };
        of.into_iter().collect()
    }

    fn record(facts: &mut Facts, unit: &str, kind: usize, ended: Ended) -> Record {
        let first = [Question::MayKeep(unit.to_owned()), Question::Asks(unit.to_owned())];
        let own = Question::File(format!("src/{unit}/{kind}"));
        let notes = first.into_iter().chain([own]).map(|question| facts.note(question, Answer::Absent)).collect();
        Record {
            id: String::new(),
            of: None,
            unit: unit.to_owned(),
            maker: Rc::default(),
            at_ms: 0,
            standpoint: None,
            under: 0,
            took_ms: 1 + u64::try_from(kind).unwrap(),
            ended,
            complete: Complete::Yes,
            observed_by: None,
            outputs: outputs(kind),
            notes: vec![notes],
            sees: None,
            carried: Vec::new(),
        }
    }

    /// Whatever results go, a unit does not count as one that has a place which it would not have counted for with all of them
    /// ([`Engine::has_now`](crate::engine::Engine)). Each case of three results with two places, of which some go and some ended badly,
    /// with each state of the project. That holds on the way too, whichever of them went already. Those that are given up first only take
    /// away then.
    #[test]
    fn what_a_unit_has_grows_by_no_result_that_goes() {
        let contents = [None, Some("1"), Some("2")];
        let states: Vec<[Option<&str>; 2]> = contents.iter().flat_map(|a| contents.map(|b| [*a, b])).collect();
        let places = ["out/a", "out/b"];
        let mut facts = Facts::default();
        let mut of = |state: &[Option<&str>; 2], ended: Ended| {
            let outputs = places.iter().zip(state).filter_map(|(at, content)| {
                content.map(|content| ((*at).to_owned(), Kept::Path((*at).into(), content.to_owned())))
            });
            Record { outputs: outputs.collect(), ..record(&mut facts, "u", 0, ended) }
        };
        let kinds: Vec<(usize, bool, Record)> = (0..states.len())
            .flat_map(|state| [true, false].map(|is_good| (state, is_good)))
            .map(|(state, is_good)| {
                (state, is_good, of(&states[state], if is_good { Ended::Done } else { Ended::Failed }))
            })
            .collect();
        // Which places those of these results have in common that are as they are in this project, or all where none is so. Beside results
        // that are given up, it has nothing where no other one is so.
        let has = |all: &[usize], given_up: &[usize], here: &[Option<&str>; 2]| -> Option<[bool; 2]> {
            let good = |all: &[usize]| -> Vec<[Option<&str>; 2]> {
                all.iter().filter(|kind| kinds[**kind].1).map(|kind| states[kinds[*kind].0]).collect()
            };
            let is_whole =
                |state: &[Option<&str>; 2]| state.iter().zip(here).all(|(has, is)| has.is_none() || has == is);
            let (all, given_up) = (good(all), good(given_up));
            let whole: Vec<_> = all.iter().filter(|state| is_whole(state)).collect();
            let of: Vec<_> = match (whole.is_empty(), given_up.is_empty()) {
                (true, true) => all.iter().collect(),
                (true, false) => return Some([false; 2]),
                (false, _) => whole.into_iter().chain(given_up.iter().filter(|state| is_whole(state))).collect(),
            };
            (!of.is_empty()).then(|| [0, 1].map(|at| of.iter().all(|state| state[at].is_some())))
        };
        // Those that stay, those that go, and whether these are given up first.
        let after = |all: &[usize], going: usize| -> (Vec<usize>, Vec<usize>, bool) {
            let named =
                |(place, kind): (usize, &usize)| Rc::new(Record { id: place.to_string(), ..kinds[*kind].2.clone() });
            let records: Vec<_> = all.iter().enumerate().map(named).collect();
            let mut goes =
                (0..all.len()).filter(|place| going >> place & 1 == 1).map(|place| place.to_string()).collect();
            keep_who_left_something(&records, &mut goes);
            let (go, stay): (Vec<_>, Vec<_>) = (0..all.len()).partition(|place| goes.contains(&place.to_string()));
            let kinds_of = |places: Vec<usize>| places.into_iter().map(|place| all[place]).collect();
            (kinds_of(stay), kinds_of(go), says_more_on_the_way(&records, &goes))
        };
        let (mut went, mut on_the_way, mut together, mut count) = (0, 0, 0, 0);
        for number in 0..kinds.len().pow(3) {
            let all = [0, 1, 2].map(|place| number / kinds.len().pow(place) % kinds.len());
            for going in 1..8 {
                let (stay, go, are_given_up) = after(&all, going);
                went += usize::from(stay.len() < 3);
                on_the_way += usize::from(go.len() > 1);
                together += usize::from(are_given_up);
                for still in 0..1 << go.len() {
                    let still = go.iter().enumerate().filter(|(place, _)| still >> place & 1 == 1);
                    let mut still: Vec<usize> = still.map(|(_, kind)| *kind).collect();
                    let mut there = stay.clone();
                    if !are_given_up {
                        there.append(&mut still);
                    }
                    for here in &states {
                        let (now, before) = (has(&there, &still, here), has(&all, &[], here));
                        let (Some(now), Some(before)) = (now, before) else { continue };
                        let is_more = now.iter().zip(before).any(|(now, before)| *now && !before);
                        assert!(
                            !is_more,
                            "{all:?} {going:b}: {there:?} and {still:?}, of which {stay:?} stay, in {here:?}"
                        );
                        count += 1;
                    }
                }
            }
        }
        let shows = went > 3000 && on_the_way > 1000 && together > 300 && count > 100_000;
        assert!(shows, "this shows little: {went} {on_the_way} {together} {count}");
        // One goes all the same where one that stays has the same, and where it ended badly.
        let kind = |state: [Option<&str>; 2], is_good: bool| {
            kinds.iter().position(|(of, good, _)| states[*of] == state && *good == is_good).unwrap()
        };
        let (both, one) = (kind([Some("1"); 2], true), [Some("1"), None]);
        assert_eq!(after(&[both, kind(one, true), kind(one, true)], 0b100).0, [both, kind(one, true)]);
        assert_eq!(after(&[both, both, kind(one, false)], 0b100).0, [both, both]);
        assert_eq!(after(&[both, both, kind(one, true)], 0b100).0.len(), 3);
        // Two go together here, and the first one can go before the second one. Where the second one is whole, it alone would say then
        // that the unit has both. The two that stay are not whole there.
        let all = [[Some("2"), None], [Some("2"), Some("1")], [Some("1"), None], [Some("1"); 2]]
            .map(|state| kind(state, true));
        assert_eq!(after(&all, 0b1100), (all[..2].to_vec(), all[2..].to_vec(), true));
    }

    /// A store that lives on says of each unit what one says that is opened on the same directory now: when units were met of which only
    /// another version has results, after another process wrote or took a file out, beside another store. And a collection of the one takes the
    /// same out as one of the other.
    #[test]
    fn a_store_of_two_versions_says_the_same_as_one_that_is_opened_now() {
        let dir = std::env::temp_dir().join(format!("incremental-versions-{}", std::process::id()));
        let other = dir.with_extension("other");
        let of_version =
            |version: &str| Maker { plugin: "test".to_owned(), version: version.to_owned(), by: BTreeMap::new() };
        let makers = ["1", "2"].map(|version| Rc::new(of_version(version)));
        let seed = Cell::new(1_u64);
        let below = |limit: usize| {
            seed.set(seed.get().wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407));
            (seed.get() >> 33) as usize % limit
        };
        let (mut of_others, mut taken, mut waits, stated) = (0, 0, 0, Cell::new(0));
        let (mut went, mut stayed) = (0, 0);
        for turn in 0..90 {
            let mut writer = Store::open(&dir).unwrap();
            // Some units have results of one version alone.
            let whose: Vec<Option<usize>> = (0..6).map(|_| [None, None, Some(0), Some(1)][below(4)]).collect();
            let write = |writer: &mut Store, count: usize| {
                for _ in 0..count {
                    let mut all = [Vec::new(), Vec::new()];
                    for (unit, whose) in whose.iter().enumerate().filter(|_| below(3) > 0) {
                        let (unit, maker) = (format!("u{unit}"), whose.unwrap_or_else(|| below(2)));
                        let ended = if below(5) > 0 { Ended::Done } else { Ended::Failed };
                        all[maker].push(record(&mut writer.facts, &unit, below(11), ended));
                        let known: Vec<_> = writer.all(&unit).iter().filter(|one| one.maker == makers[maker]).collect();
                        if below(4) == 0 && !known.is_empty() {
                            let again = known[below(known.len())];
                            let of = Some(again.first().to_owned());
                            all[maker].push(Record { of, ..Record::clone(again) });
                            stated.set(stated.get() + 1);
                        }
                    }
                    for (maker, records) in makers.iter().zip(all).filter(|(_, records)| !records.is_empty()) {
                        writer.write(maker, records).unwrap();
                    }
                }
            };
            write(&mut writer, 1 + below(LOOKED_AT * 2));
            let mut lives = Store::open_to_run(&dir).unwrap();
            lives.serve(&makers[0]);
            let is_beside = turn % 3 == 1;
            for step in 0..6 {
                let mut now = Store::open(&dir).unwrap();
                if is_beside && step > 3 {
                    now.also_from(&other).unwrap();
                }
                let units = |store: &Store| -> BTreeSet<String> { store.units().cloned().collect() };
                assert_eq!(units(&lives), units(&now), "{turn} {step}");
                let each = |store: &Store| {
                    let mut each = BTreeSet::new();
                    store.each_output(|unit, outputs| {
                        each.insert(format!("{unit} {outputs:?}"));
                    });
                    store.each_result(|unit, outputs, began| {
                        // As long as some of a unit wait, the store cannot say when they began.
                        let began = began().filter(|_| lives.waiting(unit).is_empty());
                        each.insert(format!("{unit} {outputs:?}, began {began:?}"));
                    });
                    each
                };
                assert_eq!(each(&lives), each(&now), "{turn} {step}");
                for unit in units(&now) {
                    let of = |store: &Store, maker: usize| -> Vec<(String, String)> {
                        let all = store.all(&unit).iter().filter(|one| one.maker == makers[maker]);
                        all.map(|one| (one.id.clone(), format!("{:?}", one.outputs))).collect()
                    };
                    let outputs =
                        |all: Vec<(String, String)>| all.into_iter().map(|(_, one)| one).collect::<BTreeSet<_>>();
                    assert_eq!(of(&lives, 0), of(&now, 0), "{turn} {step} {unit}: of this version");
                    let mut there = outputs(of(&lives, 1));
                    taken += usize::from(!there.is_empty());
                    let waiting = lives.waiting(&unit);
                    waits += usize::from(!waiting.is_empty());
                    there.extend(waiting.iter().map(|one| format!("{one:?}")));
                    assert_eq!(there, outputs(of(&now, 1)), "{turn} {step} {unit}: of the other version");
                }
                match step {
                    0 => {
                        let met = ["u1", "u3", "nobody"];
                        lives.meet(met);
                        for unit in met {
                            assert_eq!(lives.all(unit).is_empty(), now.all(unit).is_empty(), "{turn} {unit}");
                            of_others += usize::from(lives.all(unit).iter().any(|one| one.maker == makers[1]));
                        }
                    }
                    1 => {
                        write(&mut writer, 2);
                        lives.refresh().unwrap();
                        let own = record(&mut lives.facts, "u5", below(11), Ended::Done);
                        lives.write(&makers[0], vec![own]).unwrap();
                    }
                    2 => {
                        let gone = now.files.iter().min().unwrap();
                        fs::remove_file(dir.join("records").join(gone)).unwrap();
                        lives.refresh().unwrap();
                        lives.meet(["u4"]);
                    }
                    // Beside the other store.
                    4 => {
                        fs::remove_file(dir.join("records").join(now.files.iter().max().unwrap())).unwrap();
                        lives.refresh().unwrap();
                    }
                    3 if is_beside => {
                        write(&mut Store::open(&other).unwrap(), 3);
                        lives.also_from(&other).unwrap();
                    }
                    _ => {}
                }
            }
            if turn % 3 == 2 {
                for part in PARTS {
                    fs::create_dir_all(other.join(part)).unwrap();
                    for file in fs::read_dir(dir.join(part)).into_iter().flatten().map(|file| file.unwrap()) {
                        fs::copy(file.path(), other.join(part).join(file.file_name())).unwrap();
                    }
                }
                let mut copy = Store::open(&other).unwrap();
                let gone =
                    [&mut lives, &mut copy].map(|store| store.collect(Duration::from_secs(3600), 2).unwrap().records);
                assert_eq!(gone[0], gone[1], "{turn}");
                let stay = |dir: &Path| -> BTreeMap<String, Vec<String>> {
                    let store = Store::open(dir).unwrap();
                    let of =
                        |one: &Rc<Record>| format!("{:?} {:?} {:?} {}", one.outputs, one.ended, one.maker, one.at_ms);
                    store.records.iter().map(|(unit, all)| (unit.clone(), all.iter().map(of).collect())).collect()
                };
                assert_eq!(stay(&dir), stay(&other), "{turn}");
                went += gone[0];
                stayed += stay(&dir).values().map(Vec::len).sum::<usize>();
            }
            fs::remove_dir_all(&dir).unwrap();
            fs::remove_dir_all(&other).ok();
        }
        let counts = [of_others, taken, waits, stated.get(), went, stayed];
        assert!(counts.iter().all(|count| *count > 40), "{counts:?}");
    }

    /// However many files of records there are, a store has all of them.
    #[test]
    fn a_store_has_all_files_though_they_are_read_a_part_at_a_time() {
        let dir = std::env::temp_dir().join(format!("incremental-many-files-{}", std::process::id()));
        fs::create_dir_all(dir.join("records")).unwrap();
        let maker = Maker::default();
        let count = FILES_AT_ONCE as u64 * 2 + 3;
        for no in 0..count {
            let (name, bytes) = file::write_records(&Facts::default(), &maker, no, &[]);
            fs::write(dir.join("records").join(name), bytes).unwrap();
        }
        let store = Store::open(&dir).unwrap();
        assert_eq!((store.files.len() as u64, store.newest, store.refused.len()), (count, count - 1, 0));
        fs::remove_dir_all(&dir).unwrap();
    }

    /// Files are read in the order of their names, however many threads read them, and each is what one read alone is: whole, damaged,
    /// of another version, gone, or a directory.
    #[test]
    fn files_that_are_read_by_several_threads_come_in_the_order_of_their_names() {
        let dir = std::env::temp_dir().join(format!("incremental-files-{}", std::process::id()));
        fs::create_dir_all(dir.join("dir")).unwrap();
        let maker = Maker { plugin: "test".to_owned(), version: "1".to_owned(), by: BTreeMap::new() };
        let mut names = Vec::new();
        for no in 0..FILES_FOR_A_THREAD as u64 * 3 + 7 {
            let (name, mut bytes) = file::write_records(&Facts::default(), &maker, no, &[]);
            match no % 7 {
                3 => bytes.push(0),
                5 => bytes = [b"incremental records 0 ".as_slice(), &bytes].concat(),
                _ => {}
            }
            fs::write(dir.join(&name), bytes).unwrap();
            names.push(name);
        }
        names[40] = "none".to_owned();
        names[70] = "dir".to_owned();
        let what = |file: ReadFile| match file {
            None => "gone".to_owned(),
            Some(Ok(file)) => format!("{} of {}", file.name, file.at_ms),
            Some(Err(refused)) => format!("{} {}", refused.why, refused.is_damaged),
        };
        let all: Vec<String> = read_files(&dir, &names).into_iter().map(what).collect();
        let alone: Vec<String> =
            names.iter().flat_map(|name| read_files(&dir, std::slice::from_ref(name))).map(what).collect();
        assert_eq!(all, alone);
        let count = |of: &dyn Fn(&String) -> bool| all.iter().filter(|one| of(one)).count();
        let (whole, gone) = (count(&|one| one.contains(" of ")), count(&|one| one == "gone"));
        let refused = count(&|one| one.ends_with(" true") || one.ends_with(" false"));
        assert!(whole > 60 && gone == 1 && refused > 25 && whole + gone + refused == names.len(), "{all:#?}");
        fs::remove_dir_all(&dir).unwrap();
    }

    /// Nobody looks whether something has the name of a scratch file already, so no two are the same, also in the copy after
    /// a `fork(2)`, which goes on with all that this process had.
    #[test]
    fn a_copy_of_the_process_has_other_scratch_names() {
        let dir = Path::new("/d");
        let first = scratch_in(dir);
        let mut ends = [0; 2];
        // SAFETY: the array has the two places that it fills.
        assert_eq!(unsafe { libc::pipe(ends.as_mut_ptr()) }, 0);
        // SAFETY: the child calls nothing that another thread could have held a lock for, but the allocator, which libc makes
        // fit for use in the child.
        let child = unsafe { libc::fork() };
        if child == 0 {
            let name = scratch_in(dir);
            let bytes = name.as_os_str().as_bytes();
            // SAFETY: the bytes live until the call returns, and the child ends at once.
            unsafe {
                libc::write(ends[1], bytes.as_ptr().cast(), bytes.len());
                libc::_exit(0)
            }
        }
        let own = scratch_in(dir);
        // SAFETY: nobody else has these two.
        let [mut from, to] = ends.map(|end| unsafe { fs::File::from_raw_fd(end) });
        drop(to);
        let mut name = String::new();
        from.read_to_string(&mut name).unwrap();
        let mut status = 0;
        // SAFETY: it waits for that child.
        assert_eq!(unsafe { libc::waitpid(child, &raw mut status, 0) }, child);
        assert_eq!(status, 0);
        assert!(name.starts_with("/d/"), "{name}");
        let names = [first, own, PathBuf::from(name)];
        assert_eq!(names.iter().collect::<std::collections::BTreeSet<_>>().len(), 3, "{names:?}");
    }
}
