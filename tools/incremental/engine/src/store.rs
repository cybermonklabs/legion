//! Records, outputs and withdrawals in a plain directory. A file in it is written once, under the digest of its content,
//! and checked when it is read.

use crate::facts::{Facts, Map, NoteNo, Notes};
use crate::file;
use crate::message::{Answer, Complete, Ended, Fact, Kept, Load, Observer, Question, Unit};
use crate::place::Search;
use crate::profile::{self, Class, Span};
use crate::sets::{FactSet, KEPT_SETS, Left};
use crate::today::{Key, Layer};
use crate::world::{self, Kind, Object, Stamps};
use crate::{Error, On, Result};
use serde::{Deserialize, Serialize};
use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::ffi::{OsStr, OsString};
use std::fs;
use std::io::{self, ErrorKind};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::LazyLock;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, SystemTime};

/// A name of this process that no other has, also none on another machine that uses the same store.
static ENGINE: LazyLock<String> = LazyLock::new(|| {
    let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    format!("{}-{}", std::process::id(), since.as_nanos())
});

const DAY: Duration = Duration::from_secs(24 * 60 * 60);

/// How many records of one unit are looked at, the newest first.
const LOOKED_AT: usize = 16;

/// Who made the records of a file. The engine compares `plugin` and `version`; the rest is for a reader.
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
    /// How the language says that.
    pub word: Option<String>,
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
}

impl Record {
    /// The name of the record of the run.
    pub fn first(&self) -> &str {
        self.of.as_deref().unwrap_or(&self.id)
    }
}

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
    /// Why this record may not be used.
    pub fn forbids(&self, record: &str) -> Option<String> {
        let one = self.records.get(record).map(|why| format!("it was withdrawn: {why}"));
        let off = || self.off.as_ref().map(|why| format!("reuse is switched off: {why}"));
        let lost =
            || self.lost.map(|lost| format!("the store lost withdrawal {lost}, and nobody knows what it forbade"));
        one.or_else(off).or_else(lost)
    }
}

/// A store in a directory.
pub struct Store {
    dir: PathBuf,
    records: HashMap<String, Vec<Rc<Record>>>,
    newest: u64,
    withdrawn: RefCell<Rc<Withdrawn>>,
    files: HashSet<String>,
    checked: RefCell<HashSet<String>>,
    used: RefCell<BTreeSet<String>>,
    /// The questions and notes of all that was read.
    pub facts: Facts,
    /// The files of records that were refused when the store was opened, with the reason.
    pub refused: Vec<Error>,
}

impl Store {
    /// Opens the directory, and makes it if it is not there.
    pub fn open(dir: &Path) -> Result<Self> {
        Self::open_with(dir, true)
    }

    /// Opens the directory without reading its records: for a run that needs only its fact sets.
    pub fn open_without_records(dir: &Path) -> Result<Self> {
        Self::open_with(dir, false)
    }

    fn open_with(dir: &Path, with_records: bool) -> Result<Self> {
        for part in ["records", "objects", "withdrawals", "scratch", "halves", "originals", "sets", "loads"] {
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
            records: HashMap::new(),
            newest: 0,
            withdrawn: RefCell::default(),
            files: HashSet::new(),
            checked: RefCell::default(),
            used: RefCell::default(),
            facts: Facts::default(),
            refused: Vec::new(),
        };
        if !with_records {
            return Ok(store);
        }
        let _span = Span::new(Class::Records);
        for entry in fs::read_dir(store.dir.join("records")).on(store.dir.display())? {
            let path = entry.on(store.dir.display())?.path();
            let name = path.file_name().unwrap_or_default().to_string_lossy().into_owned();
            // Another engine can collect at this moment.
            let bytes = match fs::read(&path) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                bytes => bytes.on(path.display()),
            };
            if let Ok(bytes) = &bytes {
                profile::bytes(Class::Records, bytes.len());
            }
            match bytes.and_then(|bytes| file::read_records(&mut store.facts, &name, &bytes).on(path.display())) {
                Ok(records) => {
                    store.files.insert(name);
                    records.into_iter().for_each(|record| store.add(record));
                }
                Err(error) => store.refused.push(error),
            }
        }
        Ok(store)
    }

    /// The fact sets that were kept for this version of this plug-in, the newest first.
    pub fn sets(&mut self, maker: &Maker) -> Result<Vec<FactSet>> {
        self.read(&sets_of(maker), |facts, bytes| file::read_sets(facts, maker, bytes))
    }

    /// Keeps the fact set that a run left, before those of earlier runs of its plug-in, and keeps [`KEPT_SETS`] at most. One
    /// that is the same as an earlier one takes its place. Where the run left none, the earlier ones stay: each holds only
    /// where every fact on which it rests has the same answer.
    pub fn keep_left(&mut self, left: Left) -> Result<()> {
        let Left::Set(set) = left else {
            return Ok(());
        };
        let maker = set.maker.clone();
        let mut sets = self.sets(&maker)?;
        sets.retain(|older| !older.is_as(&set));
        sets.insert(0, set);
        sets.truncate(KEPT_SETS);
        self.replace(&self.dir.join(sets_of(&maker)), &file::write_sets(&self.facts, &maker, &sets))
    }

    /// What the load program of this version of this plug-in read when it was recorded last, each with its answer then, the
    /// digest of what it was handed ([`crate::load::handed`]), and the questions that it was asked. Nothing where it was
    /// never recorded, or by an engine that kept no such digest or questions: that is another load.
    pub fn load(&mut self, maker: &Maker, load: &Load) -> Result<RecordedLoad> {
        self.read(&load_of(maker, load), |_, bytes| {
            let (form, handed, read, asked): (String, String, Vec<Fact>, Vec<Question>) =
                serde_json::from_slice(bytes).map_err(|error| Error::new(error.to_string()))?;
            if form != LOADS {
                return Err(Error::new(format!("it is not of the form {LOADS:?}")));
            }
            Ok((handed, read, asked))
        })
    }

    /// Keeps what this load read, the digest of what it was handed, and what it was asked, in place of what it read before.
    pub fn keep_load(&self, maker: &Maker, load: &Load, handed: &str, read: &[Fact], asked: &[Question]) -> Result<()> {
        let bytes = serde_json::to_vec(&(LOADS, handed, read, asked)).map_err(|error| Error::new(error.to_string()))?;
        self.replace(&self.dir.join(load_of(maker, load)), &bytes)
    }

    /// Forgets all sets. One from before a forced run names the results that this run replaces, and holds as well.
    pub fn forget_sets(&self) -> Result<()> {
        let dir = self.dir.join("sets");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let path = entry.on(dir.display())?.path();
            fs::remove_file(&path).on(path.display())?;
        }
        Ok(())
    }

    /// Notes that the result of the record with this name was used.
    pub fn uses_id(&self, id: &str) {
        self.used.borrow_mut().insert(id.split(':').next().unwrap_or_default().to_owned());
    }

    fn add(&mut self, record: Record) {
        self.newest = self.newest.max(record.at_ms);
        let of_unit = self.records.entry(record.unit.clone()).or_default();
        if let Some(place) = of_unit.iter().position(|other| other.first() == record.first()) {
            if (of_unit[place].at_ms, &of_unit[place].id) > (record.at_ms, &record.id) {
                return;
            }
            of_unit.remove(place);
        }
        let place = of_unit.partition_point(|other| (other.at_ms, &other.id) > (record.at_ms, &record.id));
        of_unit.insert(place, Rc::new(record));
    }

    /// The newest records of a unit, the newest first.
    pub fn records(&self, unit: &str) -> &[Rc<Record>] {
        let all = self.all(unit);
        &all[..all.len().min(LOOKED_AT)]
    }

    /// The units that make something that each of these units asked about by its path when it ran: its needs that a plug-in
    /// may not know. Every record of a unit counts, since a decision can use an older one. `made` gives each path with a unit
    /// that makes it.
    pub fn reads(
        &self,
        units: &[Unit],
        made: impl FnOnce() -> BTreeSet<(PathBuf, String)>,
        place: impl Fn(&str) -> PathBuf,
    ) -> BTreeMap<String, BTreeSet<String>> {
        let mut asked: Map<&String, Vec<(PathBuf, bool)>> = Map::default();
        for unit in units {
            let records = self.records(&unit.unit).iter().chain(self.older(&unit.unit));
            let notes = records.flat_map(|record| &record.notes).flat_map(|list| list.iter());
            let questions: HashSet<u32> = notes.map(|note| self.facts.notes.get(*note).question).collect();
            let paths = questions.into_iter().filter_map(|question| match self.facts.questions.get(question) {
                Question::File(path) | Question::Link(path) => Some((place(path), false)),
                Question::Dir(path)
                | Question::DirWithout(path, _)
                | Question::OthersIn(path, _)
                | Question::Tree(path) => Some((place(path), true)),
                _ => None,
            });
            let paths: Vec<(PathBuf, bool)> = paths.collect();
            if !paths.is_empty() {
                asked.insert(&unit.unit, paths);
            }
        }
        let mut reads = BTreeMap::new();
        if asked.is_empty() {
            return reads;
        }
        let made = made();
        let mut by_path: HashMap<&Path, Vec<&String>> = HashMap::new();
        for (path, unit) in &made {
            by_path.entry(path).or_default().push(unit);
        }
        for (unit, paths) in asked {
            let mut makers = BTreeSet::new();
            for (path, below) in &paths {
                makers.extend(path.ancestors().filter_map(|path| by_path.get(path)).flatten().copied());
                if *below {
                    let in_it =
                        made.range((path.clone(), String::new())..).take_while(|(one, _)| one.starts_with(path));
                    makers.extend(in_it.map(|(_, unit)| unit));
                }
            }
            makers.remove(unit);
            if !makers.is_empty() {
                reads.insert(unit.clone(), makers.into_iter().cloned().collect());
            }
        }
        reads
    }

    /// The questions of the one record that the other does not have.
    pub fn new_questions(&self, old: &Record, new: &Record) -> Vec<Question> {
        let questions = |record: &Record| -> BTreeSet<Question> {
            record.notes.iter().flat_map(|list| list.iter()).map(|note| self.facts.question(*note).clone()).collect()
        };
        questions(new).difference(&questions(old)).cloned().collect()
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

    /// The records of a unit that are older than those.
    pub fn older(&self, unit: &str) -> &[Rc<Record>] {
        self.all(unit).get(LOOKED_AT..).unwrap_or_default()
    }

    fn all(&self, unit: &str) -> &[Rc<Record>] {
        self.records.get(unit).map_or(&[], Vec::as_slice)
    }

    /// Writes these records as one file, newer than all that this store has. Their outputs must be in the store.
    pub fn write(&mut self, maker: &Rc<Maker>, records: Vec<Record>) -> Result<()> {
        let _span = Span::new(Class::Write);
        if records.is_empty() {
            return Ok(());
        }
        let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
        let at_ms = u64::try_from(since.as_millis()).unwrap_or(u64::MAX).max(self.newest + 1);
        let (name, bytes) = file::write_records(&self.facts, maker, at_ms, &records);
        self.replace(&self.dir.join("records").join(&name), &bytes)?;
        self.files.insert(name.clone());
        for (place, record) in records.into_iter().enumerate() {
            self.add(Record { id: format!("{name}:{place}"), maker: maker.clone(), at_ms, ..record });
        }
        Ok(())
    }

    fn replace(&self, path: &Path, bytes: &[u8]) -> Result<()> {
        let _span = Span::new(Class::Write);
        let scratch = self.scratch()?;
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

    /// The stamps of files that were kept last.
    pub fn stamps(&mut self) -> Result<Stamps> {
        self.read("stamps", |_, bytes| file::read_stamps(bytes))
    }

    /// Keeps these stamps in place of those before.
    pub fn keep_stamps(&self, stamps: &Stamps) -> Result<()> {
        self.replace(&self.dir.join("stamps"), &file::write_stamps(stamps))
    }

    /// Keeps these layers in place of those before.
    pub fn keep_layers(&self, maker: &Maker, askers: &[Rc<String>], layers: &Map<Key, Layer>) -> Result<()> {
        self.replace(&self.dir.join(layers_of(maker)), &file::write_layers(&self.facts, maker, askers, layers))
    }

    fn scratch(&self) -> Result<PathBuf> {
        let path = scratch_in(&self.clock_dir());
        remove(&path)?;
        Ok(path)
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

    /// The time that the file system gives to a file that is written now.
    pub fn moment(&self) -> Result<SystemTime> {
        let dir = self.clock_dir();
        moment_in(&dir).on(dir.display())
    }

    /// The withdrawals as they are now. Only those that came since the last look are read, because none ever changes.
    pub fn withdrawn(&self) -> Result<Rc<Withdrawn>> {
        let mut seen = self.withdrawn.borrow_mut();
        let dir = self.dir.join("withdrawals");
        let names = fs::read_dir(&dir).on(dir.display())?.map(|entry| entry.map(|entry| entry.file_name()));
        let names = names.collect::<io::Result<Vec<_>>>().on(dir.display())?;
        let numbers = names.iter().filter_map(|name| name.to_str()?.parse::<u64>().ok());
        let numbers: BTreeSet<u64> = numbers.filter(|number| *number > seen.number).collect();
        for number in numbers {
            let path = self.withdrawal(number);
            let withdrawal = match fs::read(&path) {
                Ok(bytes) => serde_json::from_slice(&bytes).ok(),
                Err(error) if error.kind() == ErrorKind::NotFound => None,
                Err(error) => return Err(error).on(path.display()),
            };
            let withdrawn = Rc::make_mut(&mut seen);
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
        Ok(seen.clone())
    }

    fn withdrawal(&self, number: u64) -> PathBuf {
        self.dir.join("withdrawals").join(number.to_string())
    }

    /// Withdraws, and gives the new number.
    pub fn withdraw(&self, what: &Withdrawal) -> Result<u64> {
        let scratch = self.scratch()?;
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

    fn object(&self, digest: &str) -> PathBuf {
        self.dir.join("objects").join(digest)
    }

    /// Where the store has a file with this content, if it has one that is as it was.
    pub fn file(&self, content: &str) -> Option<PathBuf> {
        let (kind, digest) = world::kind_of(content);
        let object = self.object(digest);
        if kind == Kind::Tree || !object.exists() {
            return None;
        }
        if !self.checked.borrow().contains(digest) {
            world::copy(&object, None, &mut |_| {}).ok().filter(|now| now == digest)?;
            self.checked.borrow_mut().insert(digest.to_owned());
        }
        Some(object)
    }

    /// The record with this name, or one that states it anew.
    pub fn record(&self, id: &str) -> Option<&Record> {
        self.records.values().flatten().find(|record| record.id == id || record.first() == id).map(|record| &**record)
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
            let written = match fs::metadata(&path).and_then(|there| there.modified()) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                written => written.on(path.display())?,
            };
            if now.duration_since(written).is_ok_and(|age| age > DAY) {
                let file = fs::File::options().append(true).open(&path);
                file.and_then(|file| file.set_modified(now)).on(path.display())?;
            }
        }
        Ok(())
    }

    /// Copies what is at this path into the store, and looks in its bytes for the places. Gives its content as the engine
    /// answers it, or `None` where nothing is there.
    pub fn put(&self, path: &Path, search: &mut Search) -> Result<Option<String>> {
        match world::content(path, &mut |object| self.put_object(object, search)) {
            Ok(content) => Ok(Some(content)),
            Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
            Err(error) => Err(error).on(path.display()),
        }
    }

    fn put_object(&self, object: Object, search: &mut Search) -> io::Result<String> {
        let scratch = self.scratch().map_err(|error| io::Error::other(error.to_string()))?;
        let digest = match object {
            Object::File(path) => {
                search.begin();
                world::copy(path, Some(&scratch), &mut |part| search.part(part))?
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
    /// nothing is changed then.
    pub fn restore(&self, content: &str, path: &Path) -> Result<bool> {
        let parent = path.parent().ok_or_else(|| Error::new(format!("{} has no directory", path.display())))?;
        fs::create_dir_all(parent).on(parent.display())?;
        let name = path.file_name().unwrap_or_default().to_string_lossy();
        let beside = parent.join(format!(".{name}.incremental-{}", *ENGINE));
        remove(&beside)?;
        // An engine that is killed here leaves a half beside the output. The next one in this project finds it by this note.
        let note = self.dir.join("halves").join(world::digest(beside.as_os_str().as_bytes()));
        fs::write(&note, beside.as_os_str().as_bytes()).on(note.display())?;
        let restored = self.restore_beside(content, path, &beside);
        remove(&note)?;
        restored
    }

    /// Whether the store has all of this content as it was, as [`Store::restore`] needs it. It changes nothing.
    pub fn can_restore(&self, content: &str) -> Result<bool> {
        self.has_whole(content).on(content)
    }

    fn has_whole(&self, content: &str) -> io::Result<bool> {
        let (kind, digest) = world::kind_of(content);
        let object = self.object(digest);
        if !object.exists() {
            return Ok(false);
        }
        if kind != Kind::Tree {
            return Ok(world::copy(&object, None, &mut |_| {})? == digest);
        }
        let list = fs::read(&object)?;
        let Some(entries) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else {
            return Ok(false);
        };
        for (_, content) in entries {
            if !content.starts_with(world::LINK) && !self.has_whole(&String::from_utf8_lossy(&content))? {
                return Ok(false);
            }
        }
        Ok(true)
    }

    /// Keeps the content of a file of the project before a check gives it another one. Gives where, to be removed once the
    /// file is as it was.
    pub fn keep_original(&self, path: &Path, was: &[u8], made: &[u8]) -> Result<PathBuf> {
        let name = path.as_os_str().as_bytes();
        let (scratch, place) = (self.scratch()?, self.dir.join("originals").join(world::digest(name)));
        fs::create_dir(&scratch).on(scratch.display())?;
        for (part, bytes) in [("path", name), ("was", was), ("made", made)] {
            fs::write(scratch.join(part), bytes).on(scratch.display())?;
        }
        remove(&place)?;
        fs::rename(&scratch, &place).on(place.display())?;
        Ok(place)
    }

    /// Puts the files of this project back that a check changed and that it could not put back, because it was killed. Gives
    /// each that somebody edited since then or removed, with where its old content is, and leaves it alone.
    pub fn put_back(&self, root: &Path) -> Result<Vec<(PathBuf, PathBuf)>> {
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
                Ok(now) if now == made => {
                    self.write_whole(&path, &was)?;
                    remove(&place)?;
                }
                _ => edited.push((path, place.join("was"))),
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
            // An engine in another project may be done with its note by now.
            let half = match fs::read(&note) {
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                half => PathBuf::from(OsString::from_vec(half.on(note.display())?)),
            };
            let is_half = half.file_name().is_some_and(|name| name.to_string_lossy().contains(".incremental-"));
            if is_half && half.starts_with(root) {
                remove(&half)?;
                remove(&note)?;
            }
        }
        Ok(())
    }

    fn restore_beside(&self, content: &str, path: &Path, beside: &Path) -> Result<bool> {
        match self.build(content, beside).on(path.display())? {
            true => {
                if path.is_dir() || beside.is_dir() {
                    remove(path)?;
                }
                fs::rename(beside, path).on(path.display())?;
                Ok(true)
            }
            false => {
                remove(beside)?;
                Ok(false)
            }
        }
    }

    fn build(&self, content: &str, path: &Path) -> io::Result<bool> {
        let (kind, digest) = world::kind_of(content);
        let object = self.object(digest);
        if !object.exists() {
            return Ok(false);
        }
        if kind != Kind::Tree {
            let same = world::copy(&object, Some(path), &mut |_| {})? == digest;
            let mode = if kind == Kind::Program { 0o755 } else { 0o644 };
            fs::set_permissions(path, fs::Permissions::from_mode(mode))?;
            return Ok(same);
        }
        let list = fs::read(&object)?;
        let Some(entries) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else {
            return Ok(false);
        };
        fs::create_dir(path)?;
        for (name, content) in entries {
            let at = path.join(OsString::from_vec(name));
            if let Some(to) = content.strip_prefix(world::LINK) {
                std::os::unix::fs::symlink(OsStr::from_bytes(to), &at)?;
            } else if !self.build(&String::from_utf8_lossy(&content), &at)? {
                return Ok(false);
            }
        }
        Ok(true)
    }
}

/// What [`Store::collect`] removed.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Collected {
    /// Files of records.
    pub records: usize,
    /// Files with the content of outputs and of values.
    pub objects: usize,
}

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
        Ok(())
    }

    /// Removes each file of records in which no record is among the newest of its unit, or that nobody wrote or used for
    /// `age`, and each object that nothing names any more. An object that was written within the last day stays, because
    /// its record may not be written yet. Where a file was refused, nothing is removed, because nobody knows what it names.
    pub fn collect(&mut self, age: Duration) -> Result<Collected> {
        if let Some(refused) = self.refused.first() {
            let what = "nothing is removed, because a file cannot be read and may name what is in use";
            return Err(Error::new(format!("{what}; --drop-refused removes that file: {refused}")));
        }
        let since = |age| SystemTime::now().checked_sub(age).unwrap_or(SystemTime::UNIX_EPOCH);
        let of = |record: &Record| file_of(record).to_owned();
        let newest = self.records.values().flat_map(|all| all.iter().take(LOOKED_AT));
        let mut live: HashSet<String> = newest.map(|record| of(record)).collect();
        let oldest = since(age);
        self.sweep("records", |name, used| {
            if used < oldest {
                live.remove(name);
            }
            false
        })?;
        let mut named = HashSet::new();
        for record in self.records.values().flatten().filter(|record| live.contains(&of(record))) {
            for kept in record.outputs.values() {
                if let Kept::Path(_, content) = kept {
                    self.name(content, &mut named)?;
                }
            }
        }
        self.sweep("layers", |_, written| written < oldest)?;
        let dir = self.dir.join("layers");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let name = Path::new("layers").join(entry.on(dir.display())?.file_name());
            for content in self.read(&name.to_string_lossy(), file::values_of_layers)? {
                self.name(&content, &mut named)?;
            }
        }
        // A fact set can put an output back: what it names stays while the set does.
        self.sweep("sets", |_, written| written < oldest)?;
        let dir = self.dir.join("sets");
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let name = Path::new("sets").join(entry.on(dir.display())?.file_name());
            for content in self.read(&name.to_string_lossy(), file::outputs_of_sets)? {
                self.name(&content, &mut named)?;
            }
        }
        let day = since(DAY);
        // Another engine can have written a file since this store was opened.
        let records = self.sweep("records", |name, _| !live.contains(name) && self.files.contains(name))?;
        self.records.values_mut().for_each(|all| all.retain(|record| live.contains(&of(record))));
        let objects = self.sweep("objects", |name, written| !named.contains(name) && written < day)?;
        self.sweep("scratch", |_, written| written < day)?;
        Ok(Collected { records, objects })
    }

    /// Adds the digests that this content names.
    fn name(&self, content: &str, named: &mut HashSet<String>) -> Result<()> {
        let (kind, digest) = world::kind_of(content);
        if !named.insert(digest.to_owned()) || kind != Kind::Tree {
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

/// The name of the file that has a record.
fn file_of(record: &Record) -> &str {
    record.id.split(':').next().unwrap_or_default()
}

/// Where the layers of a version of a plug-in are.
fn layers_of(maker: &Maker) -> String {
    format!("layers/{}", world::digest(format!("{}\0{}", maker.plugin, maker.version).as_bytes()))
}

/// Where the fact sets of a version of a plug-in are.
fn sets_of(maker: &Maker) -> String {
    format!("sets/{}", world::digest(format!("{}\0{}", maker.plugin, maker.version).as_bytes()))
}

/// The form of the file of a load.
const LOADS: &str = "incremental load 3";

/// A record of a load: the digest of what it was handed, what it read with each answer then, and what it was asked.
pub type RecordedLoad = (String, Vec<Fact>, Vec<Question>);

/// Where what a load of a version of a plug-in read is. Another program, other arguments or other paths that it leaves out
/// are another load.
fn load_of(maker: &Maker, load: &Load) -> String {
    let named = serde_json::to_string(&(&maker.plugin, &maker.version, load)).unwrap_or_default();
    format!("loads/{}", world::digest(named.as_bytes()))
}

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

/// A path in this directory that no other one gets, in this process or another engine.
fn scratch_in(dir: &Path) -> PathBuf {
    static NEXT: AtomicU64 = AtomicU64::new(0);
    let number = NEXT.fetch_add(1, Ordering::Relaxed);
    dir.join(format!("{}-{number}", *ENGINE))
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

/// [`Store::write_whole`] with the directory of the notes of halves of a store.
pub fn write_whole(halves: &Path, path: &Path, bytes: &[u8]) -> Result<()> {
    let parent = path.parent().ok_or_else(|| Error::new(format!("{} has no directory", path.display())))?;
    let name = path.file_name().unwrap_or_default().to_string_lossy();
    let beside = parent.join(format!(".{name}.incremental-{}", *ENGINE));
    remove(&beside)?;
    // An engine that is killed here leaves a half beside the file. The next one in this project finds it by this note.
    let note = halves.join(world::digest(beside.as_os_str().as_bytes()));
    fs::write(&note, beside.as_os_str().as_bytes()).on(note.display())?;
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
    remove(&note)?;
    written
}

/// The answer to the question for an output.
pub fn output(kept: &Kept) -> Answer {
    match kept {
        Kept::Path(_, content) | Kept::Text(content) => Answer::Found(content.clone()),
    }
}
