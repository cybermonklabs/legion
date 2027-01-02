//! Records, outputs and withdrawals in a plain directory. A file in it is written once, under the digest of its content,
//! and checked when it is read.

use crate::away::{self, Expect, Found, Note, Other, Outcome};
use crate::facts::{Facts, Map, NoteNo, Notes, QuestionNo, Set};
use crate::file::{self, Unread, UnreadViews};
use crate::foreseen::{self, Entry};
use crate::hidden;
use crate::left;
use crate::links;
use crate::message::{Answer, Complete, Ended, Group, Kept, Observer, Question};
use crate::place::{Below, Search};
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
use std::os::fd::{AsRawFd as _, FromRawFd as _};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::{FileExt as _, MetadataExt as _, OpenOptionsExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::LazyLock;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
use std::time::{Duration, Instant, SystemTime};

/// A name of this process that no other has, also none on another machine that uses the same store.
pub(crate) fn engine() -> String {
    static SINCE: LazyLock<u128> =
        LazyLock::new(|| SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default().as_nanos());
    // The number of the process is asked each time: a copy after a `fork(2)` has another one, and the rest is the same.
    format!("{}-{}", std::process::id(), *SINCE)
}

const DAY: Duration = Duration::from_secs(24 * 60 * 60);
/// The file in which each run notes the objects that it found to have the bytes of their digest ([`Store::keep_checked`]).
const SOUND: &str = "sound";
/// The directories of a store but `layers` ([`Store::open`]).
const PARTS: [&str; 7] = ["records", "objects", "views", "withdrawals", "scratch", "halves", "originals"];

/// So long a writer of records waits for another one, which needs less than a millisecond.
const WRITES_WITHIN: Duration = Duration::from_secs(1);

/// How many records of one unit are looked at, the newest first. A collection takes its own count
/// ([`Store::collect`]), because a host can promise its users the results of more runs than that.
pub const LOOKED_AT: usize = 16;

/// A time in milliseconds since 1970.
pub(crate) fn millis(time: SystemTime) -> u64 {
    let since = time.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    u64::try_from(since.as_millis()).unwrap_or(u64::MAX)
}

/// Who made the records of a file. The engine compares `plugin` and `version`, and what [`crate::ability`] notes in `by`; the rest is
/// for a reader.
#[derive(Clone, Debug, Default, PartialEq, Eq, Hash, Serialize, Deserialize)]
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
thread_local! {
    /// How many records this thread read after their files were taken in ([`read_later`]).
    static READ_LATER: Cell<u64> = const { Cell::new(0) };
}

/// How many records this thread read since it began, each where somebody looked at it first, after the store had taken in its
/// file: a file is checked whole when it is taken in, and its records are read one by one where they are looked at. A decision
/// looks at the newest of a unit, and at an older one only where none of those holds.
pub fn read_later() -> u64 {
    READ_LATER.with(Cell::get)
}

/// A record in the store: read, or only gone past and checked ([`file::Unread::glance`]) until somebody looks at it.
struct Slot {
    read: OnceCell<Rc<Record>>,
    /// Its file, and where it lies there, where it was not read whole when it came.
    lies: Option<(Rc<file::Shared>, file::Glance)>,
    /// [`Record::id`].
    id: String,
    /// [`Record::of`].
    of: Option<String>,
    /// [`Record::at_ms`].
    at_ms: u64,
    /// Whether its unit ended well.
    done: bool,
}

impl Slot {
    /// A record that is read already.
    fn new(record: Record) -> Self {
        let (id, of, at_ms, done) = (record.id.clone(), record.of.clone(), record.at_ms, record.ended == Ended::Done);
        Self { read: OnceCell::from(Rc::new(record)), lies: None, id, of, at_ms, done }
    }

    /// A record that lies in its file until somebody looks at it.
    fn in_file(shared: &Rc<file::Shared>, of: Option<String>, glance: file::Glance) -> Self {
        let id = format!("{}:{}", shared.name, glance.place);
        Self {
            read: OnceCell::new(),
            lies: Some((shared.clone(), glance)),
            id,
            of,
            at_ms: shared.at_ms,
            done: glance.done,
        }
    }

    /// The record, which is read from its file the first time.
    fn record(&self) -> &Rc<Record> {
        self.read.get_or_init(|| {
            let (shared, glance) = self.lies.as_ref().expect("a record that was not read lies in its file");
            READ_LATER.with(|count| count.set(count.get() + 1));
            profile::note("records_read_later", 1);
            // The file was checked whole when it was taken in, as reading all of it checks it.
            Rc::new(shared.record(glance).expect("a record that was gone past and checked can be read"))
        })
    }

    /// [`Record::first`].
    fn first(&self) -> &str {
        self.of.as_deref().unwrap_or(&self.id)
    }

    /// Where it stands among the records of its unit ([`order`]).
    fn order(&self) -> (u64, (&str, usize), (&str, usize)) {
        order(self.at_ms, self.first(), &self.id)
    }

    /// Its outputs in the order of their names ([`left::Written`]), in place of what was there. One that was not read gives them
    /// from its file, and stays as it is.
    fn outputs<'e>(&'e self, into: &mut Vec<left::Written<'e>>) {
        into.clear();
        match (self.read.get(), &self.lies) {
            (Some(record), _) => into.extend(record.outputs.values().map(|kept| match kept {
                Kept::Text(content) => (None, content.as_str()),
                Kept::Path(path, content) => (Some((path.place.as_str(), path.path.as_str())), content.as_str()),
            })),
            (None, Some((shared, glance))) => into.extend(shared.outputs_of(glance)),
            (None, None) => {}
        }
    }
}

/// The records of one unit, the newest first.
#[derive(Default)]
struct OfUnit {
    /// Files come in no order, and each record goes in between others: a box is moved, and not all that is known of a record.
    #[allow(clippy::vec_box)]
    all: Vec<Box<Slot>>,
    /// The first [`LOOKED_AT`] of them, read.
    newest: OnceCell<Vec<Rc<Record>>>,
    /// All of them, read.
    whole: OnceCell<Vec<Rc<Record>>>,
    /// [`Store::made_by`].
    made: OnceCell<Made>,
}

impl OfUnit {
    fn newest(&self) -> &[Rc<Record>] {
        self.newest.get_or_init(|| self.all.iter().take(LOOKED_AT).map(|entry| entry.record().clone()).collect())
    }

    fn whole(&self) -> &[Rc<Record>] {
        if self.all.len() <= LOOKED_AT {
            return self.newest();
        }
        self.whole.get_or_init(|| self.all.iter().map(|entry| entry.record().clone()).collect())
    }

    /// A record came or went: what was worked out of them all goes.
    fn changed(&mut self) {
        self.newest.take();
        self.whole.take();
        self.made.take();
    }

    fn made(&self) -> &Made {
        self.made.get_or_init(|| {
            let (mut made, mut known) = (Made::default(), HashMap::<(&str, &str), usize>::new());
            let (mut had, mut now) = (Vec::new(), Vec::new());
            for (place, slot) in self.all.iter().enumerate() {
                slot.outputs(&mut now);
                made.unlike |= place > 0 && !left::leaves_nothing_written(&had, &now);
                for (at, path) in now.iter().filter(|_| slot.done).filter_map(|(path, _)| *path) {
                    let place = *known.entry((at, path)).or_insert_with(|| {
                        made.places.push(Below { place: at.to_owned(), path: path.to_owned() });
                        made.places.len() - 1
                    });
                    made.paths.push(place);
                }
                std::mem::swap(&mut had, &mut now);
            }
            made
        })
    }
}

/// Where the results of a unit put something, as who orders the units reads it ([`crate::reads::Reads`]): each output at a path of
/// each result that ended well, the newest first, and whether one result had a file where the next older one has nothing, or a link
/// where that one has another thing ([`left::leaves_nothing`]). It is worked out from the files of the records that were not read,
/// and reads none of them.
#[derive(Default)]
pub struct Made {
    places: Vec<Below>,
    paths: Vec<usize>,
    /// Whether two results one after the other do not leave the same ([`left::leaves_nothing`]).
    pub unlike: bool,
}

impl Made {
    /// The path of each output of each result that ended well, the newest first, as often as they have it.
    pub fn paths(&self) -> impl Iterator<Item = &Below> {
        self.paths.iter().map(|place| &self.places[*place])
    }
}

/// A record of a unit as a decision first looks at it ([`Store::listed`]): who made it, when, and its first list of notes come from
/// its file where it was not read, and the record is read only where somebody asks for it.
#[derive(Clone, Copy)]
pub(crate) struct Listed<'s>(&'s Slot);

impl<'s> Listed<'s> {
    /// [`Record::maker`].
    pub(crate) fn maker(self) -> &'s Rc<Maker> {
        match &self.0.lies {
            Some((shared, _)) => shared.maker(),
            None => &self.0.record().maker,
        }
    }

    /// [`Record::at_ms`].
    pub(crate) fn at_ms(self) -> u64 {
        self.0.at_ms
    }

    /// The first list of [`Record::notes`], which each record has.
    pub(crate) fn first_list(self) -> &'s Notes {
        let in_file = match (self.0.read.get(), &self.0.lies) {
            (None, Some((shared, glance))) => shared.lists_of(glance).next(),
            _ => None,
        };
        in_file.unwrap_or_else(|| &self.0.record().notes[0])
    }

    /// The record, read where it was not.
    pub(crate) fn record(self) -> &'s Rc<Record> {
        self.0.record()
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

/// What stays of a result whose record a collection took out ([`Store::leave_what_they_had`]).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Had {
    /// Who made it, or nothing where nobody knows it any more. Then it can be anybody.
    pub maker: Option<Rc<Maker>>,
    /// When its record was written, in milliseconds since 1970, or the first of them where this is what stays of several.
    pub at_ms: u64,
    /// Its files. Each can have a content of which nobody knows any more what it was ([`world::any_of`]). Nothing where all results of
    /// the unit have the same places, so nearly always: then these are the places of each result that the store has of it.
    pub outputs: Option<BTreeMap<String, Kept>>,
}

/// The outputs of a result, by their names.
type Outputs = BTreeMap<String, Kept>;

/// Of how many results with the same places the contents stay once these are gone, and how many of their makers are told apart.
const LEFT_OF_EACH: usize = 16;

/// The file with that of one store.
struct Left {
    dir: PathBuf,
    /// Which file that was: its number, its size and its time.
    file: (u64, u64, SystemTime),
    had: HashMap<String, Vec<Had>>,
}

/// A store in a directory.
pub struct Store {
    dir: PathBuf,
    /// The stores whose results serve here too ([`Store::also_from`]).
    others: Vec<PathBuf>,
    /// The records of each unit.
    by_unit: HashMap<String, OfUnit>,
    /// [`Record::first`] of each of these, and maybe of some that went since: a record of another name states none anew.
    firsts: HashSet<Box<str>>,
    takes: Takes,
    waiting: Vec<Waiting>,
    /// What results had whose records a collection took out, here and in each other store ([`Store::leave_what_they_had`]).
    left: Vec<Left>,
    /// The time of the last record in all files that this has read, or read the time of.
    newest: u64,
    /// The files of which it read the time alone ([`Store::last_time`]).
    timed: HashSet<String>,
    /// Whether another writer stood still when this one wrote last ([`Store::writes_alone`]).
    is_passed: bool,
    withdrawn: RefCell<Rc<Withdrawn>>,
    files: HashSet<String>,
    /// The stores whose results serve here too, in the order in which they were given first ([`Store::also_from`]).
    given: Vec<PathBuf>,
    /// The store of each file of another store that was read, by its name.
    other_files: HashMap<String, PathBuf>,
    /// For each file, the records in it that count by what a later file says of them, by [`Record::first`].
    stated_again: HashMap<String, HashSet<String>>,
    /// How often records were taken away while this store was open ([`Store::times_forgotten`]).
    forgotten: u64,
    /// How often a record came while it was open.
    added: u64,
    /// Those that the version before wrote, here or in another store.
    of_before: HashSet<String>,
    /// Each object that this process or an earlier run found to have its content ([`world::check`]), or that the store wrote
    /// itself, by its digest: the stamp that it had then, and the most links since. It is read again where what is there now
    /// has another stamp ([`Store::is_checked`]): only a name that the store made itself moves the stamp that is kept here
    /// ([`Store::link_object`]).
    checked: RefCell<HashMap<String, (world::Stamp, u64)>>,
    /// Those of them that this process found since it noted them for later runs last ([`Store::keep_checked`]).
    to_note: RefCell<BTreeSet<String>>,
    /// What earlier runs noted of objects, by digest, and whether that file is better written anew ([`file::read_sound`]). It is
    /// read where somebody asks for an object that this process did not check itself: most runs ask for none.
    checked_before: RefCell<Option<(HashMap<Digest, world::Stamp>, bool)>>,
    /// The path and the stamps of each file right before and right after a name that the store made of it itself, which moved
    /// nothing but its time of a change, since this was asked last ([`Store::named`]).
    named: RefCell<Vec<(PathBuf, world::Stamp, world::Stamp)>>,
    /// For each file of the outputs that are kept now, the file of the host's that it says has the same bytes
    /// ([`Store::copies_are`]).
    copies: RefCell<HashMap<PathBuf, PathBuf>>,
    /// Of each file of the host's that the store kept as its object since this was asked last, by each path at which it was read
    /// (the output's, and the host's own): the stamp, links and digest as the read found them, before the store's name of it moved
    /// its time of a change ([`Store::read_before`]).
    read_before: RefCell<Vec<(PathBuf, world::Stamp, u64, String)>>,
    /// The path of the file whose stamp [`Store::put_stamped`] takes as the store reads it, and that stamp once it has one.
    stamp_read: RefCell<Option<(PathBuf, Option<world::Stamp>)>>,
    /// The device of a file in `scratch/`, and so in `objects/`, where each file of `scratch/` goes ([`Store::file_device`]).
    file_device: Cell<Option<u64>>,
    /// The object that the last [`Store::restore`] found damaged, where it did, and where it is now ([`Store::set_aside`]).
    object_damaged: RefCell<Option<(PathBuf, PathBuf)>>,
    /// What the last [`Store::restore`] put, as it wrote it ([`Store::stamps_put`]).
    put: RefCell<Option<Vec<(PathBuf, world::Stamp)>>>,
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
            by_unit: HashMap::new(),
            firsts: HashSet::new(),
            takes,
            waiting: Vec::new(),
            left: Vec::new(),
            newest: 0,
            timed: HashSet::new(),
            is_passed: false,
            withdrawn: RefCell::default(),
            files: HashSet::new(),
            given: Vec::new(),
            other_files: HashMap::new(),
            stated_again: HashMap::new(),
            forgotten: 0,
            added: 0,
            of_before: HashSet::new(),
            checked: RefCell::default(),
            to_note: RefCell::default(),
            checked_before: RefCell::default(),
            named: RefCell::default(),
            copies: RefCell::default(),
            read_before: RefCell::default(),
            stamp_read: RefCell::default(),
            file_device: Cell::default(),
            object_damaged: RefCell::default(),
            put: RefCell::default(),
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
        self.to_note.get_mut().clear();
        *self.checked_before.get_mut() = None;
        self.named.get_mut().clear();
        self.copies.get_mut().clear();
        self.object_damaged.get_mut().take();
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
        let is_there = |unit: &str| self.waiting.iter().any(|one| one.file.has(unit));
        if !self.waiting.is_empty() && units.into_iter().any(|unit| !self.by_unit.contains_key(unit) && is_there(unit))
        {
            self.take_waiting(true);
        }
    }

    /// Whether there are records of another version that were not taken in.
    pub fn has_waiting(&self) -> bool {
        !self.waiting.is_empty()
    }

    /// Takes in the files that wait: all of them, or those that this store serves.
    fn take_waiting(&mut self, all: bool) {
        let _span = Span::new(Class::Records);
        self.took_others |= all && !self.waiting.is_empty();
        for one in std::mem::take(&mut self.waiting) {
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

    /// Takes in the questions and notes of a file, and its records where they lie, each checked: a record is read where somebody
    /// looks at it first ([`Slot::record`]).
    fn take(&mut self, Waiting { file, dir, withdrawn }: Waiting) {
        let (name, path) = (file.name.clone(), dir.join("records").join(&file.name));
        match file.glance(&mut self.facts).on(path.display()) {
            Ok((shared, glanced)) => {
                for file::Glanced { unit, of, at_once, glance } in glanced {
                    let slot = Slot::in_file(&shared, of, glance);
                    if at_once {
                        let _ = slot.read.get_or_init(|| {
                            Rc::new(
                                shared.record(&glance).expect("a record that was gone past and checked can be read"),
                            )
                        });
                    }
                    if withdrawn.as_ref().is_none_or(|all| all.forbids(slot.first()).is_none()) {
                        self.add_slot(unit, slot);
                    }
                }
            }
            Err(error) => {
                self.files.remove(&name);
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
                return self.read_left(dir);
            } else {
                new.iter().for_each(|name| self.read_one(dir, name, withdrawn.as_ref()));
                // Also one that went before it was read: the next list says so.
                read.extend(new);
            }
        }
    }

    /// Reads what results had whose records are gone. It comes after the records: a collection writes it before it takes the first of
    /// them out, so what a record said that is not there any more is here.
    ///
    /// Where it can't be read, nobody can tell whose a file in a project is, and a unit could be kept that looks at one. So that is an
    /// error.
    fn read_left(&mut self, dir: &Path) -> Result<()> {
        let path = dir.join(LEFT);
        let read = |mut from: fs::File| {
            let there = from.metadata()?;
            let file = (there.ino(), there.len(), there.modified()?);
            if self.left.iter().any(|one| one.dir == dir && one.file == file) {
                return Ok(None);
            }
            let mut bytes = Vec::new();
            from.read_to_end(&mut bytes)?;
            Ok(Some((file, bytes)))
        };
        let read = match fs::File::open(&path).and_then(read) {
            Err(error) if error.kind() == ErrorKind::NotFound => {
                self.left.retain(|one| one.dir != dir);
                return Ok(());
            }
            read => read.on(path.display())?,
        };
        let Some((file, bytes)) = read else { return Ok(()) };
        profile::bytes(Class::Records, bytes.len());
        let had = file::read_left(&bytes).map_err(|why| {
            let what = "it says which files in a project units left there. Without it nobody can tell, so remove the whole store";
            Error::new(format!("{}: {why}: {what}", path.display()))
        })?;
        self.left.retain(|one| one.dir != dir);
        self.left.push(Left { dir: dir.to_owned(), file, had });
        // These count too where all results are gone through.
        self.added += 1;
        Ok(())
    }

    /// Forgets the records of files that are gone, and what was read of each directory, so that all is read again: a record can
    /// be in a file beside them that was passed over, because it was known. The directory that is read now, of another store or
    /// not, is left to who reads it.
    fn forget(&mut self, gone: &HashSet<String>, dir: &Path, is_other: bool) -> Result<()> {
        self.forgotten += 1;
        for of_unit in self.by_unit.values_mut() {
            of_unit.all.retain(|slot| !gone.contains(file_of_id(&slot.id)));
            of_unit.changed();
        }
        self.by_unit.retain(|_, of_unit| !of_unit.all.is_empty());
        self.waiting.clear();
        self.files.clear();
        self.stated_again.clear();
        let others = std::mem::take(&mut self.others);
        if is_other {
            self.read_all(&self.dir.clone(), None)?;
        }
        others.iter().filter(|other| *other != dir).try_for_each(|other| self.also_from(other))
    }

    fn read_one(&mut self, dir: &Path, name: &str, withdrawn: Option<&Rc<Withdrawn>>) {
        let path = dir.join("records").join(name);
        let file = match fs::read(&path) {
            Err(error) if error.kind() == ErrorKind::NotFound => return,
            Err(why) => Err(file::Refused { why: Error::new(why.to_string()), is_damaged: true }),
            Ok(bytes) => {
                profile::bytes(Class::Records, bytes.len());
                profile::note("record_files_read", 1);
                Unread::new(name.to_owned(), bytes)
            }
        };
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
                if self.serves(&one.file.maker) { self.take(one) } else { self.waiting.push(one) }
            }
            Err(refused) => {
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
        self.add_slot(record.unit.clone(), Slot::new(record));
    }

    fn add_slot(&mut self, unit: String, slot: Slot) {
        self.added += 1;
        self.newest = self.newest.max(slot.at_ms);
        let of_unit = self.by_unit.entry(unit).or_default();
        // A unit can have a great many, so they are searched only where one of them has this name.
        let is_there = !self.firsts.insert(slot.first().into());
        let find = || of_unit.all.iter().position(|other| other.first() == slot.first());
        if let Some(place) = is_there.then(find).flatten() {
            let other = &of_unit.all[place];
            let is_older = other.order() < slot.order();
            let older = if is_older { &**other } else { &slot };
            if file_of_id(&other.id) != file_of_id(&slot.id) {
                self.stated_again.entry(file_of_id(&older.id).to_owned()).or_default().insert(older.first().to_owned());
            }
            if !is_older {
                return;
            }
            of_unit.all.remove(place);
        }
        // The names decide only between two of one moment.
        let place = of_unit.all.partition_point(|other| {
            let by_time = other.at_ms.cmp(&slot.at_ms);
            by_time.then_with(|| other.order().cmp(&slot.order())).is_gt()
        });
        of_unit.all.insert(place, Box::new(slot));
        of_unit.changed();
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

    /// The newest records of a unit, the newest first.
    pub fn records(&self, unit: &str) -> &[Rc<Record>] {
        self.by_unit.get(unit).map_or(&[], OfUnit::newest)
    }

    /// Each record of a unit that a decision can use, the newest first, read where it is looked at: [`Store::all`], one at a time.
    pub(crate) fn each(&self, unit: &str) -> impl Iterator<Item = &Rc<Record>> + Clone {
        self.by_unit.get(unit).into_iter().flat_map(|of_unit| of_unit.all.iter().map(|slot| slot.record()))
    }

    /// How many records of a unit a decision can use.
    pub(crate) fn count(&self, unit: &str) -> usize {
        self.by_unit.get(unit).map_or(0, |of_unit| of_unit.all.len())
    }

    /// Whether a unit has records older than its newest ([`Store::older`]).
    pub(crate) fn has_older(&self, unit: &str) -> bool {
        self.count(unit) > LOOKED_AT
    }

    /// The oldest record of a unit that a decision can use.
    pub(crate) fn oldest(&self, unit: &str) -> Option<&Rc<Record>> {
        self.by_unit.get(unit)?.all.last().map(|slot| slot.record())
    }

    /// Where the results of a unit put something ([`Made`]).
    pub(crate) fn made_by(&self, unit: &str) -> Option<&Made> {
        self.by_unit.get(unit).map(OfUnit::made)
    }

    /// Each record of a unit that a decision can use, the newest first, as [`Listed`] has it: read only where somebody looks at more.
    pub(crate) fn listed(&self, unit: &str) -> impl Iterator<Item = Listed<'_>> + Clone {
        self.by_unit.get(unit).into_iter().flat_map(|of_unit| of_unit.all.iter().map(|slot| Listed(slot)))
    }

    /// Shows each list of notes of each record of a unit, the newest record first, as [`Record::notes`] has them: also of a record
    /// that nobody looked at, which stays in its file.
    pub(crate) fn each_list<'s>(&'s self, unit: &str, mut show: impl FnMut(&'s Notes)) {
        for slot in self.by_unit.get(unit).into_iter().flat_map(|of_unit| &of_unit.all) {
            match (slot.read.get(), &slot.lies) {
                (Some(record), _) => record.notes.iter().for_each(&mut show),
                (None, Some((shared, glance))) => shared.lists_of(glance).for_each(&mut show),
                (None, None) => {}
            }
        }
    }

    /// Each record that a decision can use, of each unit.
    fn each_record(&self) -> impl Iterator<Item = &Rc<Record>> {
        self.by_unit.values().flat_map(|of_unit| of_unit.whole())
    }

    /// The units of which there are records, of whichever version. One can come more than once.
    pub fn units(&self) -> impl Iterator<Item = &String> {
        let waiting = self.waiting.iter().flat_map(|one| one.file.units());
        self.by_unit.keys().chain(waiting).chain(self.left.iter().flat_map(|one| one.had.keys()))
    }

    /// The outputs of this unit in the records of other versions that were not taken in, and in those that a collection took out. Of
    /// some of these only the places are known ([`world::any_of`]).
    pub fn waiting(&self, unit: &str) -> Vec<BTreeMap<String, Kept>> {
        let mut all = self.all_left(unit, |_| true);
        all.extend(self.waiting.iter().flat_map(|one| one.file.outputs(unit)));
        all
    }

    /// The same without the places that results have which the store still has ([`Store::has_forgotten`]).
    pub fn waiting_apart(&self, unit: &str) -> Vec<BTreeMap<String, Kept>> {
        let apart = self.left(unit).filter_map(|had| had.outputs.clone());
        self.waiting.iter().flat_map(|one| one.file.outputs(unit)).chain(apart).collect()
    }

    /// Whether [`Store::waiting_apart`] gives something.
    pub fn is_waiting(&self, unit: &str) -> bool {
        self.waiting.iter().any(|one| one.file.has(unit)) || self.left(unit).any(|had| had.outputs.is_some())
    }

    /// Whether this unit had other contents than those that are known at the places of its results.
    pub fn has_forgotten(&self, unit: &str) -> bool {
        self.left(unit).any(|had| had.outputs.is_none())
    }

    /// What those results of this unit had that count and whose records a collection took out.
    pub fn all_left(&self, unit: &str, counts: impl Fn(&Had) -> bool) -> Vec<BTreeMap<String, Kept>> {
        let mut all: Vec<BTreeMap<String, Kept>> = Vec::new();
        let mut add = |outputs: BTreeMap<String, Kept>| {
            if !all.contains(&outputs) {
                all.push(outputs);
            }
        };
        for had in self.left(unit).filter(|had| counts(had)) {
            match &had.outputs {
                Some(outputs) => add(outputs.clone()),
                // The same places as those that stay, of whichever version these are.
                None => {
                    self.all(unit).iter().for_each(|record| add(places_of(&record.outputs)));
                    let waiting = self.waiting.iter().flat_map(|one| one.file.outputs(unit));
                    waiting.for_each(|outputs| add(places_of(&outputs)));
                }
            }
        }
        all
    }

    /// What results of this unit had whose records a collection took out.
    pub fn left(&self, unit: &str) -> impl Iterator<Item = &Had> {
        self.left.iter().flat_map(move |one| one.had.get(unit).into_iter().flatten())
    }

    /// Shows the outputs of each record that there is, of whichever version, with its unit.
    pub fn each_output(&self, mut show: impl FnMut(&str, &BTreeMap<String, Kept>)) {
        for (unit, all) in self.by_unit.iter().map(|(unit, of_unit)| (unit, of_unit.whole())) {
            all.iter().for_each(|record| show(unit, &record.outputs));
        }
        for one in &self.waiting {
            one.file.all_outputs().iter().for_each(|(unit, outputs)| show(unit, outputs));
        }
        for (unit, had) in self.left.iter().flat_map(|one| &one.had) {
            had.iter().filter_map(|had| had.outputs.as_ref()).for_each(|outputs| show(unit, outputs));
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
        self.by_unit.get(unit).map_or(&[], OfUnit::whole)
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

    /// Shows the outputs of all results, each with its unit and [`Store::began`].
    pub(crate) fn each_result(&self, mut show: impl FnMut(&str, &BTreeMap<String, Kept>, Option<u64>)) {
        for (unit, all) in self.by_unit.iter().map(|(unit, of_unit)| (unit, of_unit.whole())) {
            all.iter().for_each(|record| show(unit, &record.outputs, self.began(record)));
        }
        for one in &self.waiting {
            one.file.all_outputs().iter().for_each(|(unit, outputs)| show(unit, outputs, None));
        }
        for (unit, had) in self.left.iter().flat_map(|one| &one.had) {
            had.iter().filter_map(|had| had.outputs.as_ref()).for_each(|outputs| show(unit, outputs, None));
            // Of a link or a directory that is an output now another one can have been there.
            let is_forgotten = had.iter().any(|had| had.outputs.is_none());
            let is_link_or_tree = |kept: &Kept| match kept {
                Kept::Path(_, content) => matches!(world::kind_of(content).0, Kind::Link | Kind::Tree),
                Kept::Text(_) => false,
            };
            for record in self.all(unit).iter().filter(|_| is_forgotten) {
                if record.outputs.values().any(is_link_or_tree) {
                    show(unit, &places_of(&record.outputs), None);
                }
            }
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

    /// Lets all lists be found that were kept, here and in the stores whose results serve here too. Gives the digests of those that
    /// this store has.
    pub fn views(&mut self, views: &mut Views) -> Result<HashSet<Digest>> {
        let here = self.unread_views(&self.dir.clone())?;
        let digests = here.iter().flat_map(UnreadViews::digests).copied().collect();
        views.add_files(here);
        for other in self.others.clone() {
            views.add_files(self.unread_views(&other)?);
        }
        Ok(digests)
    }

    /// The files of lists in this directory of a store, by their names. Each is checked, and one that is refused is noted.
    fn unread_views(&mut self, store: &Path) -> Result<Vec<UnreadViews>> {
        let dir = store.join("views");
        let mut names = match fs::read_dir(&dir) {
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(Vec::new()),
            entries => {
                let names = entries
                    .on(dir.display())?
                    .map(|entry| Ok(entry.on(dir.display())?.file_name().to_string_lossy().into_owned()));
                names.collect::<Result<Vec<String>>>()?
            }
        };
        names.sort_unstable();
        let read = on_threads(&names, |name| match fs::read(dir.join(name)) {
            Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
            bytes => {
                let bytes = bytes.on(dir.join(name).display())?;
                profile::bytes(Class::Records, bytes.len());
                Ok(Some(UnreadViews::new(name, bytes).on(dir.join(name).display())))
            }
        });
        let mut all = Vec::with_capacity(names.len());
        for file in read {
            match file? {
                Some(Ok(file)) => all.push(file),
                Some(Err(error)) => self.refused.push(error),
                None => {}
            }
        }
        Ok(all)
    }

    /// The names of the records of runs that a decision can use.
    pub fn names(&self) -> HashSet<&str> {
        self.by_unit.values().flat_map(|of_unit| &of_unit.all).map(|slot| slot.first()).collect()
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

    /// The lists at which records were found last not to hold, by this version of this plug-in.
    pub fn refused(&mut self, maker: &Maker) -> Result<file::Refusals> {
        self.read(&for_version("refused", maker), |_, bytes| file::read_refused(maker, bytes))
    }

    /// Keeps these in place of those before.
    pub fn keep_refused(&self, maker: &Maker, refused: &file::Refusals) -> Result<()> {
        self.replace(&self.dir.join(for_version("refused", maker)), &file::write_refused(maker, refused))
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

    /// The directories of the objects that this store reads, in that order: an object is the file there that has its digest as
    /// its name ([`Store::file`]). A reader that has no store can find one there, and has to check its bytes.
    pub fn objects(&self) -> Vec<PathBuf> {
        [&self.dir].into_iter().chain(&self.others).map(|dir| dir.join("objects")).collect()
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

    /// Where the store has the object of this file with the bytes of its digest ([`Store::sound`]): `None` for a directory
    /// and a link, and where it has none or one with other bytes.
    pub fn file_of(&self, content: &str) -> Option<PathBuf> {
        self.file(content)
    }

    /// Where the store has a file with this content, with the bytes of its digest ([`Store::sound`]). One that has the stamp
    /// now that it had when it was found so is not read again.
    pub fn file(&self, content: &str) -> Option<PathBuf> {
        let (kind, digest) = world::kind_of(content);
        if !matches!(kind, Kind::File | Kind::Program) {
            return None;
        }
        let object = self.object_of_any(digest);
        self.sound(&object, digest, true).ok().flatten().map(|_| object)
    }

    /// The one way out of the store for the bytes of a file: the stamp and links of the object at `object` where it has the
    /// bytes that `digest` says. It was found so before, by this process or an earlier run, and has the same stamp now
    /// ([`Store::is_checked`]), or it is read whole now. One with other bytes goes out of the store's way
    /// ([`Store::set_aside`]) and gives `None`, with a line where `tells`; else [`Store::damaged_object`] names it. So the store
    /// never hands out bytes that are not those of their digest.
    fn sound(&self, object: &Path, digest: &str, tells: bool) -> io::Result<Option<(world::Stamp, u64)>> {
        let there = fs::metadata(object)?;
        if self.is_checked(digest, &there) {
            return Ok(Some((world::Stamp::of(&there), there.nlink())));
        }
        let Some(checked) = world::check(object, digest)? else {
            let place = self.set_aside(object, digest, tells);
            *self.object_damaged.borrow_mut() = Some((object.to_owned(), place));
            return Ok(None);
        };
        self.is_sound(digest, checked);
        Ok(Some(checked))
    }

    /// Whether the object with this digest was found to have its content, by this process or an earlier run, and has the
    /// same stamp now. Each name that is made or removed of it moves its time of a change, and so does an edit that puts the
    /// times back: only the store's own names move the stamp that is kept ([`Store::link_object`]), and any other move is read.
    fn is_checked(&self, digest: &str, there: &fs::Metadata) -> bool {
        let mut checked = self.checked.borrow_mut();
        if !checked.contains_key(digest)
            && let Some(stamp) = self.noted(digest)
        {
            checked.insert(digest.to_owned(), (stamp, 0));
        }
        let Some((stamp, links)) = checked.get_mut(digest) else { return false };
        *links = there.nlink().max(*links);
        *stamp == world::Stamp::of(there)
    }

    /// Moves an object with other bytes than its digest says out of the store's way, to `damaged/` in this store: nothing is
    /// put back from it again, the unit runs or its result is fetched, and whoever wants to know what came into it finds it
    /// there. Each other name of the file stays as it is: a person's file that is one of them is his. One of another store,
    /// or one that can not be moved, stays where it is. With `tells`, one line says so. Gives where it is now.
    fn set_aside(&self, object: &Path, digest: &str, tells: bool) -> PathBuf {
        self.checked.borrow_mut().remove(digest);
        self.to_note.borrow_mut().remove(digest);
        self.forget_noted(digest);
        let dir = self.dir.join("damaged");
        let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
        let place = dir.join(format!("{digest}-{}", since.as_millis()));
        let is_own = *object == self.object(digest);
        let moved = is_own && fs::create_dir_all(&dir).and_then(|()| fs::rename(object, &place)).is_ok();
        let place = if moved { place } else { object.to_owned() };
        if tells {
            crate::aside::tell(&damaged_line(object, &place));
        }
        place
    }

    /// Takes that the object with this digest has its bytes, with this stamp and so many links.
    fn is_sound(&self, digest: &str, now: (world::Stamp, u64)) {
        self.checked.borrow_mut().insert(digest.to_owned(), now);
        self.to_note.borrow_mut().insert(digest.to_owned());
    }

    /// The stamp with which an earlier run found or made the object with this digest with its bytes, where one noted that
    /// ([`Store::keep_checked`]): one that has the same stamp now is not read again.
    pub fn noted(&self, digest: &str) -> Option<world::Stamp> {
        self.in_noted(|before, _| before.get(&views::from_hex(digest)?).copied())
    }

    /// Takes back what an earlier run noted of this object, here and for later runs.
    fn forget_noted(&self, digest: &str) {
        self.in_noted(|before, is_anew| {
            *is_anew |= views::from_hex(digest).and_then(|digest| before.remove(&digest)).is_some();
        });
    }

    fn in_noted<T>(&self, with: impl FnOnce(&mut HashMap<Digest, world::Stamp>, &mut bool) -> T) -> T {
        let mut before = self.checked_before.borrow_mut();
        let (before, is_anew) = before.get_or_insert_with(|| {
            let _span = Span::new(Class::Layers);
            let bytes = fs::read(self.dir.join(SOUND)).unwrap_or_default();
            profile::bytes(Class::Layers, bytes.len());
            file::read_sound(&bytes)
        });
        with(before, is_anew)
    }

    /// Notes for later runs each object that was found or made with the bytes of its digest since this was done last and still
    /// has the stamp that it had then. So one removal of outputs costs one read of each object, and the next command reads none
    /// of those that nobody touched.
    ///
    /// A run adds its own to the file, and neither reads nor writes what is there: a store has very many objects, and most runs
    /// make few. Two runs at once add one after the other. Where somebody read the file and it is better written anew, it is,
    /// with those alone that still have their stamp; what another run adds at that moment can be lost, and costs a read.
    ///
    /// Nothing is noted on a file system where that nobody has a file open for writing says too little
    /// ([`crate::start::nobody_stands_after`]): each run reads there what it hands out.
    pub fn keep_checked(&self) -> Result<()> {
        let to_note = std::mem::take(&mut *self.to_note.borrow_mut());
        let is_anew = matches!(&*self.checked_before.borrow(), Some((_, true)));
        if to_note.is_empty() && !is_anew {
            return Ok(());
        }
        if crate::start::nobody_stands_after(&self.dir.join("objects")) != Some(0) {
            return Ok(());
        }
        let _span = Span::new(Class::Write);
        let still_has = |digest: &str, stamp: &world::Stamp| {
            fs::metadata(self.object(digest)).is_ok_and(|there| world::Stamp::of(&there) == *stamp)
        };
        let checked = self.checked.borrow();
        let new = to_note.iter().filter_map(|digest| {
            let (stamp, _) = checked.get(digest).filter(|(stamp, _)| still_has(digest, stamp))?;
            Some((views::from_hex(digest)?, *stamp))
        });
        let new: Vec<(Digest, world::Stamp)> = new.collect();
        let path = self.dir.join(SOUND);
        if let Some((before, is_anew)) = self.checked_before.borrow_mut().as_mut().filter(|(_, is_anew)| *is_anew) {
            before.retain(|digest, stamp| still_has(&views::to_hex(digest), stamp));
            before.extend(new);
            *is_anew = false;
            return self.replace(&path, &file::write_sound(&*before));
        }
        if new.is_empty() {
            return Ok(());
        }
        let part = file::write_sound(new.iter().map(|(digest, stamp)| (digest, stamp)));
        let mut file = fs::OpenOptions::new().append(true).create(true).open(&path).on(path.display())?;
        file.write_all(&part).on(path.display())
    }

    /// The path and the stamps of each file right before and right after a name that the store made of it itself since this
    /// was asked last, which moved nothing but its time of a change ([`world::is_named_between`]).
    pub fn named(&self) -> Vec<(PathBuf, world::Stamp, world::Stamp)> {
        std::mem::take(&mut *self.named.borrow_mut())
    }

    /// Takes that the host has a file with the same bytes as each of these files of the outputs that are kept now, by their
    /// whole paths ([`crate::message::Ran::copies`]), in place of those that it named before.
    pub fn copies_are(&self, copies: &BTreeMap<PathBuf, PathBuf>) {
        let mut ours = self.copies.borrow_mut();
        ours.clear();
        ours.extend(copies.iter().map(|(path, copy)| (path.clone(), copy.clone())));
    }

    /// The output with this name of each good run that has a record here, with its unit and the file of the store that has its
    /// content. A host whose outputs name things that the store does not know, in a cache of its own say, keeps them by this.
    /// Fails where a file of records was refused, because nobody knows what it names. An output whose content is lost is left
    /// out: no run can be given back with it.
    pub fn outputs_named(&self, name: &str) -> Result<BTreeSet<(String, PathBuf)>> {
        if let Some(refused) = self.refused.first() {
            return Err(Error::new(format!("a file cannot be read and may name what is in use: {refused}")));
        }
        if !self.waiting.is_empty() {
            return Err(Error::new("the store was opened for a run, and records of another version were not taken in"));
        }
        let good = self.each_record().filter(|record| record.ended == Ended::Done);
        let of = |record: &Rc<Record>| match record.outputs.get(name)? {
            Kept::Path(_, content) => Some((record.unit.clone(), self.file(content)?)),
            Kept::Text(_) => None,
        };
        Ok(good.filter_map(of).collect())
    }

    /// The record with this name, or one that states it anew.
    pub fn record(&self, id: &str) -> Option<&Record> {
        let mut all = self.by_unit.values().flat_map(|of_unit| &of_unit.all);
        all.find(|slot| slot.id == id || slot.first() == id).map(|slot| &**slot.record())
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

    /// Of each file of the host's that the store kept as its object since this was asked last, by each path at which it was read
    /// (the output's, and the host's own): the stamp, links and digest as its read found them. The name that the store made of it
    /// later moved its time of a change.
    pub fn read_before(&self) -> Vec<(PathBuf, world::Stamp, u64, String)> {
        std::mem::take(&mut *self.read_before.borrow_mut())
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

    /// As [`Store::put`], and the stamp of the file at the path as the store's read found it: that of the open file right before
    /// the read, where it still had that one right after it. `None` where no such file was read there: a directory, a link, or a
    /// file whose stamp moved during the read. It costs a look at the open file before the read and one after.
    pub fn put_stamped(&self, path: &Path, search: &mut Search) -> (Result<Option<String>>, Option<world::Stamp>) {
        *self.stamp_read.borrow_mut() = Some((path.to_owned(), None));
        let put = self.put(path, search);
        (put, self.stamp_read.borrow_mut().take().and_then(|(_, stamp)| stamp))
    }

    /// Whether the file at this path is the one whose stamp [`Store::put_stamped`] takes.
    fn takes_stamp(&self, path: &Path) -> bool {
        self.stamp_read.borrow().as_ref().is_some_and(|(wanted, _)| wanted == path)
    }

    /// Takes the stamp that the read of that file found.
    fn found_stamp(&self, stamp: Option<world::Stamp>) {
        if let Some((_, found)) = &mut *self.stamp_read.borrow_mut() {
            *found = stamp;
        }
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
        if let Object::File(path) = object
            && let Some(digest) = self.put_beside(path, search)?
        {
            return Ok(digest);
        }
        let scratch = self.scratch();
        let digest = match object {
            Object::File(path) => {
                search.begin();
                let stamps = self.takes_stamp(path);
                let (digest, is_written_to, stamp) =
                    world::take_in_stamped(path, &scratch, stamps, &mut |part| search.part(part))?;
                if stamps {
                    self.found_stamp(stamp);
                }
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
        let placed = self.object(&digest);
        // The store wrote it itself, under a name that nobody else has. The look right before the rename, the clock, the
        // rename, the clock, the look after: where only its time of a change moved, and within the two clocks, it still has
        // the bytes that were written ([`world::is_named_between`]). Else the first use reads it. Once renamed, the object has
        // a name that anybody can find, and who writes it then and puts its times back moves no more than the rename does:
        // so the store holds a lease for reading of it from before the first look to after the last, and the looks count only
        // where nobody waited to open it for writing in between ([`world::lease_own`]). Without a lease the first use reads it.
        let held = fs::File::open(&scratch).ok().filter(world::lease_own);
        let before = fs::metadata(&scratch).ok().map(|there| world::Stamp::of(&there));
        let from = SystemTime::now();
        fs::rename(&scratch, &placed)?;
        let to = SystemTime::now();
        if let Some(held) = &held
            && let Some(before) = before
            && let Ok(there) = fs::metadata(&placed)
            && world::is_named_between(&before, &world::Stamp::of(&there), from, to)
            && world::is_still_leased(held)
        {
            self.is_sound(&digest, (world::Stamp::of(&there), there.nlink()));
        }
        drop(held);
        Ok(digest)
    }

    /// Keeps the file of the host's that it says has the same bytes as the one at `path` ([`Store::copies_are`]) as the object,
    /// in place of a copy, where that is so ([`world::take_in_beside`]): both are one file then, and nothing is written. An
    /// object with that digest that is another file goes, as it would for a copy. Gives `None` where the host named no such
    /// file or it can't be kept, and the caller copies.
    /// The object then has every name the host's file has (its cache's copy, say, and a project file that a checkout linked to
    /// it) and one more, in this store's private directory, and since a file is kept so only where nobody may write to it
    /// (no write bit), only someone who first makes it writable (or root) can change its bytes through that private name, which
    /// then changes what a push or a checkout of the host's file gives just as a write through the host's own names does
    /// without this.
    fn put_beside(&self, path: &Path, search: &mut Search) -> io::Result<Option<String>> {
        let Some(beside) = self.copies.borrow().get(path).cloned() else { return Ok(None) };
        let Some(device) = self.file_device() else { return Ok(None) };
        let scratch = self.scratch();
        search.begin();
        let objects = self.dir.join("objects");
        let stamps = self.takes_stamp(path);
        let (taken, stamped) =
            world::take_in_beside(path, &beside, &objects, device, &scratch, stamps, &mut |part| search.part(part))?;
        let world::Beside::Same { digest, is_written_to, at_scratch, named, read } = taken else {
            return Ok(None);
        };
        if stamps {
            self.found_stamp(stamped);
        }
        let object = self.object(&digest);
        if at_scratch {
            fs::rename(&scratch, &object)?;
        }
        // The clock after the name and the rename, the look: where only the time of a change moved, and within the two
        // clocks, the store moved it itself, and the file holds what the read found.
        let to = SystemTime::now();
        if let Some((before, from)) = named
            && let Ok(now) = fs::metadata(&object)
            && world::is_named_between(&before, &world::Stamp::of(&now), from, to)
        {
            let after = world::Stamp::of(&now);
            self.is_sound(&digest, (after, now.nlink()));
            self.named.borrow_mut().push((beside.clone(), before, after));
        }
        if is_written_to {
            self.written_to.borrow_mut().push(path.to_owned());
        }
        let mut read_before = self.read_before.borrow_mut();
        read_before.push((path.to_owned(), read.0, read.1, digest.clone()));
        read_before.push((beside, read.0, read.1, digest.clone()));
        Ok(Some(digest))
    }

    /// The device that `stat` gives a file of `scratch/`, and so of `objects/`, to which each one goes by a rename. It is not
    /// always that of the directory: on an overlay a file has the device of the layer that holds it, and a directory that of
    /// the overlay. `None` where no file can be written there: the store copies then.
    fn file_device(&self) -> Option<u64> {
        if self.file_device.get().is_none() {
            let probe = self.scratch();
            let device = fs::File::create(&probe).and_then(|file| file.metadata()).map(|there| there.dev());
            let _ = fs::remove_file(&probe);
            self.file_device.set(device.ok());
        }
        self.file_device.get()
    }

    /// Puts this content at a path, in place of what is there. `None` where the store does not have all of it as it was;
    /// nothing is changed then, and [`Store::damaged_object`] names an object that is there with other bytes. `Refused` where
    /// the system refused a step in the project, with the path that it names.
    ///
    /// `there` is what the engine found at the path as it decided ([`World::stands`](crate::world::World::stands)), and only
    /// that goes. Anything else is somebody's and lies beside the path then, which a line has to say ([`tell_beside`]).
    ///
    /// A directory that stands at the path is removed only with `dir_goes`, which the caller gives where it is the
    /// unit's own ([`crate::engine::Engine::dir_is_its_own`]); else it stays, with all that is in it, and the refusal
    /// says `EISDIR`, as an open of a directory does.
    /// With `by_link`, each file of it is put there as another name of the store's file where it can be
    /// ([`crate::message::PutAnswer::Link`]), and else as a copy.
    pub fn restore(
        &self,
        content: &str,
        path: &Path,
        dir_goes: bool,
        by_link: bool,
        there: &Expect,
    ) -> Result<std::result::Result<Option<Outcome>, Refused>> {
        self.object_damaged.borrow_mut().take();
        self.put.borrow_mut().take();
        let Some(parent) = path.parent() else {
            let error = io::Error::new(ErrorKind::InvalidInput, "it has no directory");
            return Ok(Err(Refused { path: path.to_owned(), error }));
        };
        if let Err(refused) = make_dirs(parent) {
            return Ok(Err(refused));
        }
        let beside = away::private_name(path);
        let note = Note::of(&self.halves(), &beside).on(self.halves().display())?;
        match self.build_beside(content, path, &beside, dir_goes, by_link) {
            Ok(Some(built)) => Ok(self.come_in(note, content, path, &beside, there, built).map(Some)),
            // What was built beside goes where the output could not take it: the note stays only where it could not go.
            not => {
                if remove_refused(&beside).is_ok() {
                    note.done();
                }
                Ok(not.map(|_| None))
            }
        }
    }

    /// The object that the last [`Store::restore`] found with other bytes than its digest says, where it found one, and where
    /// it is now ([`Store::set_aside`]): something wrote to it, through another name of the file, say.
    pub fn damaged_object(&self) -> Option<(PathBuf, PathBuf)> {
        self.object_damaged.borrow_mut().take()
    }

    /// Each file, link and directory that the last [`Store::restore`] put, by its path, with the stamp that the store's own write
    /// left on it, which it took right after that write: what is there with another stamp later is not what the store wrote. A
    /// later look can't say that, as somebody can have written in between. `None` where nothing was put, or where something else
    /// than the store moved what it put, right as it came to its place.
    pub fn stamps_put(&self) -> Option<Vec<(PathBuf, world::Stamp)>> {
        self.put.borrow_mut().take()
    }

    /// Reads the objects of these contents, several at once, where they were not found sound yet ([`Store::sound`]): the
    /// files of what one round puts back, before any of them goes out. The compare comes before the name, never after it.
    /// Of a directory, each file in it. One with other bytes goes out of the store's way at once, with one line, and the
    /// unit whose output it is runs. An object that can not be read is left to the restore, which names it.
    ///
    /// One that somebody may write never goes out by another name ([`Store::link_object`]), and a copy of it is compared as it is
    /// written, so it is not read before.
    pub fn sound_all(&self, contents: &[&str]) {
        let mut digests = BTreeSet::new();
        for content in contents {
            self.digests_of_files(content, &mut digests);
        }
        let open = |digest: String| {
            let object = self.object_of_any(&digest);
            let there = fs::metadata(&object).ok()?;
            (there.mode() & 0o222 == 0 && !self.is_checked(&digest, &there)).then_some((object, digest))
        };
        let todo: Vec<(PathBuf, String)> = digests.into_iter().filter_map(open).collect();
        let threads =
            std::thread::available_parallelism().map_or(1, std::num::NonZero::get).clamp(1, 16).min(todo.len());
        if threads == 0 {
            return;
        }
        let size = todo.len().div_ceil(threads);
        let read = |(object, digest): &(PathBuf, String)| world::check(object, digest);
        let found: Vec<_> = std::thread::scope(|scope| {
            let reads: Vec<_> = todo
                .chunks(size)
                .map(|part| (part, scope.spawn(move || part.iter().map(read).collect::<Vec<_>>())))
                .collect();
            // A thread that stopped read none of its part for sure: each of them is left to the restore.
            let stopped = |part: &[(PathBuf, String)]| -> Vec<io::Result<_>> {
                part.iter().map(|_| Err(io::Error::other("unread"))).collect()
            };
            reads.into_iter().flat_map(|(part, read)| read.join().unwrap_or_else(|_| stopped(part))).collect()
        });
        for ((object, digest), found) in todo.iter().zip(found) {
            match found {
                Ok(Some(checked)) => self.is_sound(digest, checked),
                Ok(None) => drop(self.set_aside(object, digest, true)),
                Err(_) => {}
            }
        }
    }

    /// The digests of the objects of the files of this content: its own where it is a file, each file's in it where it is a
    /// directory whose list the store has.
    fn digests_of_files(&self, content: &str, digests: &mut BTreeSet<String>) {
        let Ok(Some(entries)) = self.entries(content) else { return };
        for (_, entry) in entries {
            if let Entry::File(content) = entry
                && let (Kind::File | Kind::Program, digest) = world::kind_of(&content)
            {
                digests.insert(digest.to_owned());
            }
        }
    }

    /// Puts files at places below `root` at which nothing is, several at a time ([`crate::store::threads`]). Each gets its name only once
    /// all of it is there with a checked digest, so whoever kills this program leaves no half of one, and nothing is ever replaced.
    ///
    /// What can not come in this way is left to [`Store::restore`], which says why it can not come at all, and puts an object with other
    /// bytes out of the store's way.
    pub fn fill(&self, root: &Path, files: &[Fill<'_>]) -> Vec<Filled> {
        let Ok(top) = fs::File::open(root) else { return files.iter().map(|_| Filled::Not).collect() };
        let dirs: BTreeSet<&Path> = files.iter().filter_map(|file| file.at.strip_prefix(root).ok()?.parent()).collect();
        // Where one can not be made, no file comes there.
        dirs.into_iter().for_each(|dir| drop(links::make_without_links(&top, dir)));
        let stores = [&self.dir].into_iter().chain(&self.others).map(|dir| dir.join("objects")).collect::<Vec<_>>();
        shared_out(files, |file| fill(&stores, root, &top, file).unwrap_or(Filled::Not), || Filled::Not)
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
        self.has_whole(content, false).map_err(|refused| refused.error).on(content)
    }

    /// [`Store::can_restore`], where a promised object ([`Store::promise`]) that no store here holds counts as there and
    /// whole. One that a store holds is read as always: a damaged one is not made good by a promise. The list of a
    /// directory is read as always. Only for what a look foresees: nothing is put back from a promise. Where the system
    /// refuses a read of an object, that object and the error, as [`Store::restore`] names them there.
    pub fn can_restore_or_promised(&self, content: &str) -> std::result::Result<bool, Refused> {
        self.has_whole(content, true)
    }

    /// Whether a look counts this content as there only because another place holds an object of it ([`Store::promise`]):
    /// the object of a file or a program is not here and is promised, or that of one below the list of a directory is. It
    /// reads no bytes of a file. Only for what a look foresees, after [`Store::can_restore_or_promised`] said yes.
    pub fn rests_on_promise(&self, content: &str) -> Result<bool> {
        self.only_promised(content).on(content)
    }

    fn only_promised(&self, content: &str) -> io::Result<bool> {
        let (kind, digest) = world::kind_of(content);
        if kind == Kind::Link {
            return Ok(false);
        }
        let object = self.object_of_any(digest);
        if !object.exists() {
            return Ok(self.is_promised(content));
        }
        if kind != Kind::Tree {
            return Ok(false);
        }
        let list = fs::read(&object)?;
        let Some(entries) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else {
            return Ok(false);
        };
        for (_, content) in entries {
            if !content.starts_with(world::LINK) && self.only_promised(&String::from_utf8_lossy(&content))? {
                return Ok(true);
            }
        }
        Ok(false)
    }

    fn has_whole(&self, content: &str, or_promised: bool) -> std::result::Result<bool, Refused> {
        let (kind, digest) = world::kind_of(content);
        if kind == Kind::Link {
            return Ok(true);
        }
        let object = self.object_of_any(digest);
        if !object.exists() {
            return Ok(or_promised && self.is_promised(content));
        }
        let refused = |error| Refused { path: object.clone(), error };
        if kind != Kind::Tree {
            return Ok(world::copy(&object, None).map_err(refused)? == digest);
        }
        let list = fs::read(&object).map_err(refused)?;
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
    /// file is as it was. `None` where that of an earlier check is still there: the file was not put back since, and that is the
    /// only copy of what it was.
    pub fn keep_original(&self, path: &Path, was: &[u8], made: &[u8]) -> Result<Option<PathBuf>> {
        let name = path.as_os_str().as_bytes();
        let (scratch, place) = (self.scratch(), self.dir.join("originals").join(world::digest(name)));
        fs::create_dir(&scratch).on(scratch.display())?;
        for (part, bytes) in [("path", name), ("was", was), ("made", made)] {
            fs::write(scratch.join(part), bytes).on(scratch.display())?;
        }
        match fs::rename(&scratch, &place) {
            Err(error) if matches!(error.kind(), ErrorKind::DirectoryNotEmpty | ErrorKind::AlreadyExists) => {
                remove(&scratch).map(|()| None)
            }
            kept => kept.on(place.display()).map(|()| Some(place)),
        }
    }

    /// Lets one engine at a time begin that shares a project with others. The lock ends with the file that this gives.
    pub fn begins_alone(&self) -> Result<fs::File> {
        let dir = self.dir.join("originals");
        let lock = || fs::File::open(&dir).and_then(|file| file.lock().map(|()| file));
        lock().on(dir.display())
    }

    /// Puts the files of this project back that a check changed and that it could not put back, because it was killed. Gives
    /// each that somebody edited since then or removed, with where its old content is, and leaves it alone.
    pub fn put_back(&self, root: &Path) -> Result<Vec<(PathBuf, PathBuf)>> {
        // What the killed check had moved from its place is there again then, or beside it.
        self.clean(root)?;
        let dir = self.dir.join("originals");
        let mut edited = Vec::new();
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let place = entry.on(dir.display())?.path();
            // It came here whole. So one that lacks a part is one whose removal was cut off, after the file was as it had been.
            let lacks = |part: &&str| {
                fs::symlink_metadata(place.join(part)).is_err_and(|error| error.kind() == ErrorKind::NotFound)
            };
            if ["path", "was", "made"].iter().any(lacks) {
                remove(&place)?;
                continue;
            }
            let read = |part: &str| fs::read(place.join(part)).on(place.display());
            let path = PathBuf::from(OsString::from_vec(read("path")?));
            if !path.starts_with(root) {
                continue;
            }
            let (was, made) = (read("was")?, read("made")?);
            // The check writes each content whole, so anything else is somebody's.
            let is_back = match fs::read(&path) {
                Ok(now) if now == was => true,
                Ok(now) if now == made => {
                    let outcome = replace_whole(&self.halves(), &path, &made, &was, None)?;
                    outcome.beside.iter().for_each(|beside| tell_beside(root, &path, beside));
                    if outcome.done {
                        crate::aside::tell(&format!(
                            "{}: put back as it was before a check that was stopped",
                            path.strip_prefix(root).unwrap_or(&path).display()
                        ));
                    }
                    outcome.done
                }
                _ => false,
            };
            match is_back {
                true => remove(&place)?,
                false => edited.push((path, place.join("was"))),
            }
        }
        Ok(edited)
    }

    /// The directory of the notes of what the engine moves from its place or builds beside it ([`Note`]).
    pub fn halves(&self) -> PathBuf {
        self.dir.join("halves")
    }

    /// Sees to what engines left in this project that were killed while they put an output back, wrote a file whole or took
    /// something away. A half goes. Anything else is at its place then, or beside it, and a line says where.
    pub fn clean(&self, root: &Path) -> Result<()> {
        let shown = |path: &Path| path.strip_prefix(root).unwrap_or(path).display().to_string();
        for Found { at, beside } in away::found(&self.halves(), root)? {
            let is = match beside {
                Some(beside) => match moved_on(&beside) {
                    Some(says) => format!(", {says}"),
                    None => format!(
                        ". What was there, or was to come there, is {} now; delete it if you don't need it",
                        shown(&beside)
                    ),
                },
                None => ". What was there, or was to come there, is at its place now".to_owned(),
            };
            crate::aside::tell(&format!(
                "{}: a run was stopped while it replaced this or took it away{is}",
                shown(&at)
            ));
        }
        Ok(())
    }

    /// Builds this content under a name of its own beside its place, which nobody else knows, and gives each part of it with its
    /// stamp, right after the store wrote it. `None` as for [`Store::restore`].
    fn build_beside(
        &self,
        content: &str,
        path: &Path,
        beside: &Path,
        dir_goes: bool,
        by_link: bool,
    ) -> std::result::Result<Option<Built>, Refused> {
        // The system names the half beside the output, which nobody knows of: the output is what it is about.
        let named = |refused: Refused| match refused.path == beside {
            true => Refused { path: path.to_owned(), ..refused },
            false => refused,
        };
        if !self.build(content, beside, by_link).map_err(named)? {
            return Ok(None);
        }
        // Not through a link: a link that is put back replaces what is at the path, and nothing where it leads.
        if !dir_goes && fs::symlink_metadata(path).is_ok_and(|there| there.is_dir()) {
            // A directory that the unit did not write itself stays where it is, with every file in it: `build` makes
            // the tree of this content beside the output, never here, so nothing of the result is lost by leaving it.
            return Err(Refused { path: path.to_owned(), error: io::Error::from_raw_os_error(libc::EISDIR) });
        }
        let mut built = Vec::new();
        Ok(Some(stamps(beside.to_owned(), &mut built).ok().map(|()| built)))
    }

    /// Puts what was built beside its place there ([`Note::put_in`]). The step moves the time of a change of what is at the top,
    /// and of nothing in it. Where that is a name of the store's object, it moves the object's time of a change too: the look
    /// right before, the clock, the step, the clock, the look after, with nothing between them, note that move as the store's
    /// own ([`Store::named`]), as for the name itself ([`Store::link_object`]).
    fn come_in(
        &self,
        note: Note,
        content: &str,
        path: &Path,
        beside: &Path,
        there: &Expect,
        built: Built,
    ) -> std::result::Result<Outcome, Refused> {
        let (kind, digest) = world::kind_of(content);
        let before = fs::symlink_metadata(beside).ok().map(|there| world::Stamp::of(&there));
        let checked = || self.checked.borrow().get(digest).map(|(stamp, _)| *stamp).or_else(|| self.noted(digest));
        let is_object = matches!(kind, Kind::File | Kind::Program) && before.is_some() && before == checked();
        let from = SystemTime::now();
        let outcome = note.put_in(path, there, Other::Beside).map_err(|error| Refused::of(path, error))?;
        let to = outcome.moved.unwrap_or(from);
        let now = fs::symlink_metadata(path).ok();
        let after = now.as_ref().map(world::Stamp::of);
        if let (true, Some(before), Some(now), Some(after)) = (is_object, before, &now, after)
            && world::is_named_between(&before, &after, from, to)
        {
            self.is_sound(digest, (after, now.nlink()));
            self.named.borrow_mut().push((path.to_owned(), before, after));
        }
        // Some file systems move no time at all with a rename.
        let is_moved = |before: world::Stamp, after: world::Stamp| {
            before == after || world::is_named_between(&before, &after, from, to)
        };
        let top = before.zip(after).filter(|(before, after)| is_moved(*before, *after)).map(|(_, after)| after);
        let put = |(at, stamp): (PathBuf, world::Stamp)| match at.strip_prefix(beside) {
            Ok(below) if below.as_os_str().is_empty() => Some((path.to_owned(), top?)),
            Ok(below) => Some((path.join(below), stamp)),
            Err(_) => None,
        };
        *self.put.borrow_mut() = built.and_then(|built| built.into_iter().map(put).collect());
        Ok(outcome)
    }

    /// Puts the object of a file or a program at a path as another name of it ([`crate::message::PutAnswer::Link`]):
    /// `Some(true)` where it is there so, `Some(false)` where the object has other bytes than its digest says, which
    /// [`Store::damaged_object`] names then, and nothing is made; `None` where it is to be copied: nobody may write the
    /// object only where it has no right to write, it may be run where a program is put and only then, and the system lets
    /// the name be made only on the object's file system and up to as many names as it allows.
    /// The object is compared with its digest before the name, never after it ([`Store::sound`]): one that the project got
    /// before is a way to write it, and who writes through it and puts its times and its rights back leaves a stamp that
    /// differs only in its time of a change. So only a stamp that this store saw with those bytes counts, and the name that
    /// it makes now moves it as its own: the look right before, the clock, the name, the clock, the look after, with nothing
    /// between them ([`world::is_named_between`]). Where anything else moved it too, the bytes are read once more through the
    /// new name; other ones there and the name goes again.
    fn link_object(
        &self,
        object: &Path,
        digest: &str,
        kind: Kind,
        path: &Path,
    ) -> std::result::Result<Option<bool>, Refused> {
        // A read of the store's object that the system refuses names that object, as the copy of `build` names it; what
        // is done at the place names the place
        let of_object = |error| Refused { path: object.to_owned(), error };
        let at = |error| Refused::of(path, error);
        let there = fs::metadata(object).map_err(of_object)?;
        let runs = there.mode() & 0o100 != 0;
        if there.mode() & 0o222 != 0 || runs != (kind == Kind::Program) {
            return Ok(None);
        }
        let Some((mut sound, _)) = self.sound(object, digest, false).map_err(of_object)? else {
            return Ok(Some(false));
        };
        let mut before = world::Stamp::of(&fs::metadata(object).map_err(of_object)?);
        if before != sound {
            let Some((again, _)) = self.sound(object, digest, false).map_err(of_object)? else {
                return Ok(Some(false));
            };
            (sound, before) = (again, world::Stamp::of(&fs::metadata(object).map_err(of_object)?));
            if before != sound {
                return Ok(None);
            }
        }
        let from = SystemTime::now();
        let linked = fs::hard_link(object, path);
        let to = SystemTime::now();
        if let Err(error) = linked {
            return match error.raw_os_error() {
                Some(libc::EXDEV | libc::EMLINK | libc::EPERM) => Ok(None),
                _ => Err(at(error)),
            };
        }
        let now = fs::symlink_metadata(path).map_err(at)?;
        let after = world::Stamp::of(&now);
        if world::is_named_between(&before, &after, from, to) {
            self.is_sound(digest, (after, now.nlink()));
            self.named.borrow_mut().push((path.to_owned(), before, after));
            return Ok(Some(true));
        }
        if let Some(checked) = world::check(path, digest).map_err(at)? {
            self.is_sound(digest, checked);
            return Ok(Some(true));
        }
        fs::remove_file(path).map_err(at)?;
        let place = self.set_aside(object, digest, false);
        *self.object_damaged.borrow_mut() = Some((object.to_owned(), place));
        Ok(Some(false))
    }

    fn build(&self, content: &str, path: &Path, by_link: bool) -> std::result::Result<bool, Refused> {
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
            if by_link && let Some(linked) = self.link_object(&object, digest, kind, path)? {
                return Ok(linked);
            }
            // A read of the store's object that the system refuses names that object, not the output's place: nothing at
            // the place keeps the output out
            let copied = world::copy_into(&object, path).map_err(|error| Refused { path: object.clone(), error })?;
            let same = copied.map_err(at)? == digest;
            fs::File::open(path).and_then(|file| finish(&file, kind)).map_err(at)?;
            if !same {
                let place = self.set_aside(&object, digest, false);
                *self.object_damaged.borrow_mut() = Some((object, place));
            }
            return Ok(same);
        }
        let list = fs::read(&object).map_err(|error| Refused { path: object.clone(), error })?;
        let Some(entries) = world::read_list(&list).filter(|_| world::digest(&list) == digest) else {
            let place = self.set_aside(&object, digest, false);
            *self.object_damaged.borrow_mut() = Some((object, place));
            return Ok(false);
        };
        fs::create_dir(path).map_err(at)?;
        for (name, content) in entries {
            let below = path.join(OsString::from_vec(name));
            if let Some(to) = content.strip_prefix(world::LINK) {
                std::os::unix::fs::symlink(OsStr::from_bytes(to), &below)
                    .map_err(|error| Refused::of(&below, error))?;
            } else if !self.build(&String::from_utf8_lossy(&content), &below, by_link)? {
                return Ok(false);
            }
        }
        Ok(true)
    }
}

/// The words for an object of the store that had other bytes than its digest says, at `was`, and is now at `now`: in
/// `damaged/` of its store, or where it was where it could not go ([`Store::set_aside`]).
pub fn damaged_line(was: &Path, now: &Path) -> String {
    let line = format!("the store's file {} has other bytes than it had", was.display());
    if was == now { line } else { format!("{line}, and goes to {}", now.display()) }
}

/// Each part of what [`Store::restore`] built beside its place, by its path, with its stamp. `None` where it could not be asked.
type Built = Option<Vec<(PathBuf, world::Stamp)>>;

/// A file of the store that is to come to a place at which nothing is ([`Store::fill`]).
pub struct Fill<'f> {
    /// Its content.
    pub content: &'f str,
    /// The place.
    pub at: &'f Path,
}

/// What became of a file that was to come to a place ([`Store::fill`]).
pub enum Filled {
    /// It is there. Beside it what the system said of it right after it had its name, and whether nobody had changed it by then.
    Came(fs::Metadata, bool),
    /// Something is at the place, a link is on the way, the system refused a step, or the store does not have all of it as it was.
    Not,
}

/// No other system gives a name to a file that has none.
#[cfg(not(target_os = "linux"))]
fn fill(_: &[PathBuf], _: &Path, _: &fs::File, _: &Fill<'_>) -> io::Result<Filled> {
    Ok(Filled::Not)
}

#[cfg(target_os = "linux")]
fn fill(stores: &[PathBuf], root: &Path, top: &fs::File, file: &Fill<'_>) -> io::Result<Filled> {
    use std::ffi::CString;

    let (kind, digest) = world::kind_of(file.content);
    let (Ok(below), Some(name)) = (file.at.strip_prefix(root), file.at.file_name()) else { return Ok(Filled::Not) };
    if !matches!(kind, Kind::File | Kind::Program) {
        return Ok(Filled::Not);
    }
    let dir = links::open_without_links(top, below.parent().unwrap_or(Path::new("")))?;
    let unnamed = open_in(&dir, c".", libc::O_TMPFILE | libc::O_WRONLY)?;
    let object = stores.iter().map(|objects| objects.join(digest)).find(|object| object.exists());
    let Some(object) = object else { return Ok(Filled::Not) };
    if world::copy_object(&object, &unnamed)? != digest {
        return Ok(Filled::Not);
    }
    finish(&unnamed, kind)?;
    let before = world::Stamp::of(&unnamed.metadata()?);
    let name = CString::new(name.as_bytes())?;
    // A thread can have open files of its own.
    let own = CString::new(format!("/proc/thread-self/fd/{}", unnamed.as_raw_fd()))?;
    let from = SystemTime::now();
    let follow = libc::AT_SYMLINK_FOLLOW;
    if unsafe { libc::linkat(libc::AT_FDCWD, own.as_ptr(), dir.as_raw_fd(), name.as_ptr(), follow) } != 0 {
        return Err(io::Error::last_os_error());
    }
    let to = SystemTime::now();
    let there = unnamed.metadata()?;
    let is_as_named = world::is_named_between(&before, &world::Stamp::of(&there), from, to);
    Ok(Filled::Came(there, is_as_named))
}

#[cfg(target_os = "linux")]
fn open_in(dir: &fs::File, name: &std::ffi::CStr, flags: libc::c_int) -> io::Result<fs::File> {
    let fd = unsafe { libc::openat(dir.as_raw_fd(), name.as_ptr(), flags | libc::O_CLOEXEC, 0o600) };
    if fd < 0 { Err(io::Error::last_os_error()) } else { Ok(unsafe { fs::File::from_raw_fd(fd) }) }
}

/// Gives a file that nobody else knows yet its rights, and its content a time from before now: whoever writes in it once it is in its place
/// moves that time, also in the same tick of the clock ([`crate::clock::right_before`]).
fn finish(file: &fs::File, kind: Kind) -> io::Result<()> {
    file.set_modified(crate::clock::right_before(file.metadata()?.modified()?))?;
    let mode = if kind == Kind::Program { 0o755 } else { 0o644 };
    file.set_permissions(fs::Permissions::from_mode(mode))
}

/// How many threads this process gives to work on files.
pub fn threads() -> usize {
    std::thread::available_parallelism().map_or(1, usize::from).min(8)
}

/// Does this work for each item, on [`threads`]. The items are taken one after the other, so a long one keeps no other waiting. Where
/// a thread ends early, an item is as `else_` says.
fn shared_out<N: Sync, T: Send>(items: &[N], work: impl Fn(&N) -> T + Sync, else_: impl Fn() -> T) -> Vec<T> {
    const AT_ONCE: usize = 4;
    let next = AtomicUsize::new(0);
    let works = || {
        let mut did = Vec::new();
        loop {
            let from = next.fetch_add(AT_ONCE, Ordering::Relaxed);
            let Some(part) = items.get(from..(from + AT_ONCE).min(items.len())).filter(|part| !part.is_empty()) else {
                return did;
            };
            did.extend(part.iter().enumerate().map(|(number, item)| (from + number, work(item))));
        }
    };
    let did = std::thread::scope(|scope| {
        let others = 1..threads().min(items.len().div_ceil(AT_ONCE));
        // Where the system gives no more threads, the others do it all.
        let others: Vec<_> =
            others.filter_map(|_| std::thread::Builder::new().spawn_scoped(scope, works).ok()).collect();
        let mut did = works();
        others.into_iter().for_each(|one| did.extend(one.join().unwrap_or_default()));
        did
    });
    let mut all: Vec<T> = items.iter().map(|_| else_()).collect();
    did.into_iter().for_each(|(number, one)| all[number] = one);
    all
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

/// What [`Store::collect_by`] would remove, as [`Store::would_collect`] tells it.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct WouldGo {
    /// Files of records that would go with all that is in them, as [`Collected::records`] counts them.
    pub records: usize,
    /// Each output that [`Store::outputs_named`] gives now and would not give after the collection: its name, its unit and the
    /// file of its content. Only records that would go have it.
    pub outputs: BTreeSet<(String, String, PathBuf)>,
}

/// What [`Store::give_up`] writes, by plug-in and version, and the names of the records that it gives up.
type GivenUp = (Vec<(Rc<Maker>, Vec<Record>)>, HashSet<String>);

/// What the caller of [`Store::collect_by`] promises to the records whose maker has its key in [`Maker::by`]: for each text
/// of the key, how many of the newest records of a unit stay, and since when a unit stays that nobody used. The engine
/// gives the key no meaning of its own.
#[derive(Clone, Debug, Default)]
pub struct Keeps {
    /// The key.
    pub key: String,
    /// Each text with its number and since when ([`Since`]).
    pub of: HashMap<String, (usize, Since)>,
}

/// Since when a unit counts as used for a collection ([`Store::collect_by`]): where a file of its records was written or used
/// at that moment or after it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Since {
    /// So long before the clock that the collection reads once it holds the lock of the records: a caller that measured the
    /// age from its own clock, read earlier, gets a limit that much later.
    Age(Duration),
    /// This moment, which the caller read, as it is: the collection reads no clock for it.
    At(SystemTime),
}

impl Since {
    /// The moment, where the collection's own clock says `now`.
    fn at(self, now: SystemTime) -> SystemTime {
        match self {
            Since::Age(age) => now.checked_sub(age).unwrap_or(SystemTime::UNIX_EPOCH),
            Since::At(at) => at,
        }
    }
}

impl From<Duration> for Since {
    fn from(age: Duration) -> Self {
        Since::Age(age)
    }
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
    ///   was.
    ///
    /// What each record had that goes stays: the places of its files, and where these are not always the same also their digests
    /// ([`Store::leave_what_they_had`]). Else nobody knew that a unit made a file that still lies in a project, and whoever reads it would be
    /// kept.
    ///
    /// Units share files. What goes is taken out of a file that another unit keeps too ([`Store::take_out`]).
    ///
    /// Beside a run it has two limits. Each costs one more run of a unit later, and nothing is kept wrongly:
    ///
    /// * An object that a run writes again just after this looked at its age is removed all the same.
    /// * A record that nobody used for `age` goes also while a run decides by it, because a run marks what it used at its end.
    ///
    /// So `collect(Duration::ZERO, _)` still empties the store, also of what results had, and a unit that lives keeps the results the
    /// caller promised.
    pub fn collect(&mut self, age: Duration, newest: usize) -> Result<Collected> {
        self.collect_by(age, newest, None, &InUse::new())
    }

    /// [`Store::collect`], where the caller promises results for each text of one key of [`Maker::by`] by itself
    /// ([`Keeps`]), and where `since` takes the place of the age: an age as there ([`Since::Age`]), or a moment that the
    /// caller read ([`Since::At`]), so that a unit used at the start of the oldest run the caller keeps stays, however late
    /// this reads its clock. A record whose maker has the key is kept by the promise for its text: the newest of its unit,
    /// plug-in, version and text, and its unit and text used since the promise's [`Since`]. A record with a text that has no
    /// promise (a maker that the caller does not answer for) is kept as a record without the key while its file was written
    /// or used within the last day, and goes after that: the caller may not know a maker yet that wrote a moment ago. A
    /// record without the key is kept by `newest` and `since`, among all records of its unit, plug-in and version, as by
    /// [`Store::collect`]: so a store of such records alone is collected as there, and later records with the key put them
    /// out of the newest.
    ///
    /// Beside all that, it keeps for each result in `in_use` the newest record of its unit that has those outputs, whatever its
    /// age and its text. Where two records have them, the older one is not kept by that. Where those that have them are not
    /// complete, did not end well or were withdrawn, none is kept by that, and an empty map of outputs keeps nothing. Where no
    /// record of the unit has them, or the caller can't tell which result it uses ([`Used::outputs`] is `None`), nobody knows
    /// which record it is. Then every record of the unit stays whose maker says one of the texts of [`Used::by`], or no text
    /// of the key, whatever it is: in doubt, a record stays. An unknown unit keeps nothing.
    pub fn collect_by(
        &mut self,
        since: impl Into<Since>,
        newest: usize,
        keeps: Option<&Keeps>,
        in_use: &InUse,
    ) -> Result<Collected> {
        let since = since.into();
        let dir = self.dir.join("records");
        // Who takes records out goes by what is there, and nobody else does it meanwhile ([`Store::take_out`]).
        let _lock = fs::File::open(&dir).and_then(|dir| dir.lock().map(|()| dir)).on(dir.display())?;
        let now = SystemTime::now();
        let goes = self.goes(now, since, newest, keeps, in_use, None)?;
        let oldest = since.at(now);
        let mut named = HashSet::new();
        for record in self.each_record().filter(|record| !goes.contains(&record.id)) {
            for kept in record.outputs.values() {
                if let Kept::Path(_, content) = kept {
                    self.name(content, &mut named)?;
                }
            }
        }
        let day = Since::Age(DAY).at(now);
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
        // Who empties the store means all of it. A moment is none that empties it.
        let is_all = matches!(since, Since::Age(age) if age.is_zero()) && keeps.is_none() && in_use.is_empty();
        if !is_all {
            self.leave_what_they_had(&goes)?;
            // Of a directory that went the list stays that says what was in it. This comes last: where a list is named, all below it is.
            let left =
                self.left.iter().flat_map(|one| one.had.values().flatten()).filter_map(|had| had.outputs.as_ref());
            for kept in left.flat_map(BTreeMap::values) {
                if let Kept::Path(_, content) = kept {
                    self.name_lists(content, &mut named)?;
                }
            }
        }
        for part in OLDER_PARTS {
            remove(&self.dir.join(part))?;
        }
        let records = self.take_out(&goes)?;
        if is_all {
            remove(&self.dir.join(LEFT))?;
            self.left.clear();
        }
        let objects = self.sweep_shared("objects", |name, written| !named.contains(name) && written < day)?;
        self.sweep_shared("scratch", |_, written| written < day)?;
        if objects > 0 {
            self.in_noted(|_, is_anew| *is_anew = true);
            self.keep_checked()?;
        }
        Ok(Collected { records, objects })
    }

    /// What [`Store::collect_by`] would remove with these, by the same rule, and nothing is removed or written: as many files
    /// of records as it counts ([`Collected::records`]), and each output that [`Store::outputs_named`] gives now and would not
    /// give after it. One that shows what a collection would leave reads [`Store::outputs_named`] less these.
    ///
    /// Beside a run it has the limits of [`Store::collect_by`]: what a run writes or uses after this looked is not in it.
    pub fn would_collect(
        &mut self,
        since: impl Into<Since>,
        newest: usize,
        keeps: Option<&Keeps>,
        in_use: &InUse,
    ) -> Result<WouldGo> {
        let goes = self.goes(SystemTime::now(), since.into(), newest, keeps, in_use, None)?;
        let (_, given_up) = self.giving_up(&goes)?;
        let all = self.each_record();
        let go: HashSet<&str> = all
            .filter(|record| goes.contains(&record.id) || given_up.contains(record.first()))
            .map(|record| record.id.as_str())
            .collect();
        // A file goes when all of its records go ([`Store::take_out`])
        let mut whole: HashMap<&str, bool> = self.files.iter().map(|name| (name.as_str(), true)).collect();
        for record in self.each_record() {
            if let Some(all_go) = whole.get_mut(file_of(record)) {
                *all_go &= go.contains(record.id.as_str());
            }
        }
        let records = whole.values().filter(|all_go| **all_go).count();
        // As [`Store::outputs_named`] reads them, now and after
        let given = |after: bool| -> BTreeSet<(&str, &str, &str)> {
            let good = self.each_record().filter(|record| record.ended == Ended::Done);
            let good = good.filter(|record| !after || !go.contains(record.id.as_str()));
            good.flat_map(|record| {
                record.outputs.iter().filter_map(|(name, kept)| match kept {
                    Kept::Path(_, content) => Some((name.as_str(), record.unit.as_str(), content.as_str())),
                    Kept::Text(_) => None,
                })
            })
            .collect()
        };
        let outputs = given(false)
            .difference(&given(true))
            .filter_map(|(name, unit, content)| Some(((*name).to_owned(), (*unit).to_owned(), self.file(content)?)))
            .collect();
        Ok(WouldGo { records, outputs })
    }

    /// Removes the records of these units beyond the caller's count, by the rule of [`Store::collect_by`] for counts alone, as
    /// a run's end does for the units that it wrote: so the store holds what the caller promised and no more between two
    /// collections, at the cost of those units alone. Here no unit goes for its age, no record of another unit goes, nor one
    /// whose text of the key the caller makes no promise for (another project's), nor, where the caller gives a key, one
    /// without it, and no object goes: a collection removes those that nothing names any more. A record that `in_use` names
    /// stays. What the records that go had in a project is written to `left` before the first of them goes, by the function
    /// that [`Store::collect_by`] uses ([`Store::leave_what_they_had`]), so that a unit that reads a file one of them left
    /// starts as it does after a collection. How many files of records went whole.
    ///
    /// Beside a run it has the limits of [`Store::collect_by`]: a record beyond the count that another run decides by goes all
    /// the same, which costs that run one more run of the unit.
    pub fn prune(
        &mut self,
        units: &HashSet<String>,
        newest: usize,
        keeps: Option<&Keeps>,
        in_use: &InUse,
    ) -> Result<usize> {
        self.prune_with(units, newest, keeps, in_use, |_| ())
    }

    /// [`Store::prune`], which calls `between` with the store's directory where what the records that go had is in `left` and
    /// none of them went yet: so a test can read the store at that seam too.
    #[doc(hidden)]
    pub fn prune_with(
        &mut self,
        units: &HashSet<String>,
        newest: usize,
        keeps: Option<&Keeps>,
        in_use: &InUse,
        between: impl FnOnce(&Path),
    ) -> Result<usize> {
        let dir = self.dir.join("records");
        // Who takes records out goes by what is there, and nobody else does it meanwhile ([`Store::take_out`]).
        let _lock = fs::File::open(&dir).and_then(|dir| dir.lock().map(|()| dir)).on(dir.display())?;
        // Each record counts as used, so that only the counts decide
        let always = Since::At(SystemTime::UNIX_EPOCH);
        let keeps = keeps.map(|keeps| Keeps {
            key: keeps.key.clone(),
            of: keeps.of.iter().map(|(text, (newest, _))| (text.clone(), (*newest, always))).collect(),
        });
        let mut goes = self.goes(SystemTime::now(), always, newest, keeps.as_ref(), in_use, Some(units))?;
        if let Some(keeps) = &keeps {
            let own =
                |record: &&Rc<Record>| text_of(record, Some(keeps)).is_some_and(|text| keeps.of.contains_key(text));
            let of_units =
                self.by_unit.iter().filter(|(unit, _)| units.contains(*unit)).flat_map(|(_, of_unit)| of_unit.whole());
            let mine: HashSet<&str> = of_units.filter(own).map(|record| record.id.as_str()).collect();
            goes.retain(|id| mine.contains(id.as_str()));
        }
        if !goes.is_empty() {
            self.leave_what_they_had(&goes)?;
        }
        between(&self.dir);
        self.take_out(&goes)
    }

    /// The names of the records that [`Store::collect_by`] removes by its rule, before [`Store::give_up`] adds those that go with
    /// them. Nothing is removed or written here. Where a file was refused, it refuses, because nobody knows what that names.
    fn goes(
        &mut self,
        now: SystemTime,
        since: Since,
        newest: usize,
        keeps: Option<&Keeps>,
        in_use: &InUse,
        units: Option<&HashSet<String>>,
    ) -> Result<HashSet<String>> {
        self.refresh()?;
        self.take_waiting(true);
        if let Some(refused) = self.refused.first() {
            let what = "nothing is removed, because a file cannot be read and may name what is in use";
            return Err(Error::new(format!("{what}; --drop-refused removes that file: {refused}")));
        }
        let most = self.most_runs()?;
        let newest = newest.max(most);
        let oldest = since.at(now);
        let a_day_ago = Since::Age(DAY).at(now);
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
            let (newest, since) = *keeps?.of.get(text)?;
            Some((newest.max(most), since.at(now)))
        };
        let withdrawn = self.withdrawn()?;
        let mut goes: HashSet<String> = HashSet::new();
        let named = |unit: &String| units.is_none_or(|units| units.contains(unit));
        for (unit, all) in
            self.by_unit.iter().filter(|(unit, _)| named(unit)).map(|(unit, of_unit)| (unit, of_unit.whole()))
        {
            let is_used = all.iter().any(|record| used_since(record, oldest));
            let mut used_of: HashSet<&str> = HashSet::new();
            for record in all {
                let text =
                    text_of(record, keeps).filter(|text| promised(text).is_some_and(|(_, at)| used_since(record, at)));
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
                }
            }
        }
        Ok(goes)
    }

    /// Leaves what each of these records had that go: which files, at which places and with which contents, and none of its answers and of
    /// what was in the files. A unit makes a file and can write elsewhere in a later run. Then only its earlier results say that nobody
    /// made the file that still lies in a project, and a unit that reads it must not be kept
    /// ([`Engine::note_left`](crate::engine::Engine::note_left)). So what goes can lead to one more run, and never to a unit that is kept.
    ///
    /// It does not grow with the number of results that go. Of those of a unit with the same places the contents of the latest stay
    /// ([`LEFT_OF_EACH`]), and of the ones before only the places: whatever lies there counts as left then, and is not taken away. Nearly
    /// all results of a unit have the same places, and of these only that stays, as one short entry for the unit. All this goes when the
    /// whole store is emptied, and not before: a file can lie in a project for years, and nobody knows all projects with this store.
    ///
    /// It is on the disk before the first record goes, and one who reads the store reads the records first ([`Store::read_left`]).
    fn leave_what_they_had(&mut self, goes: &HashSet<String>) -> Result<()> {
        let mut left: BTreeMap<String, Vec<Had>> = BTreeMap::new();
        for unit in self.units().collect::<BTreeSet<_>>() {
            let all = self.all(unit);
            let before = self.left.iter().filter(|one| one.dir == self.dir);
            let before: Vec<&Had> = before.flat_map(|one| one.had.get(unit).into_iter().flatten()).collect();
            if before.is_empty() && !all.iter().any(|record| goes.contains(&record.id)) {
                continue;
            }
            let (go, stay): (Vec<_>, Vec<_>) = all.iter().partition(|record| goes.contains(&record.id));
            // A run that failed and has nothing says nothing.
            let says = |record: &&Rc<Record>| record.ended == Ended::Done || !places_of(&record.outputs).is_empty();
            let mut had: Vec<(Option<Rc<Maker>>, u64, Outputs)> = go
                .into_iter()
                .filter(says)
                .map(|record| (Some(record.maker.clone()), record.at_ms, files_of(&record.outputs)))
                .collect();
            for one in before {
                let outputs = match &one.outputs {
                    Some(outputs) => vec![outputs.clone()],
                    None => all.iter().map(|record| places_of(&record.outputs)).collect(),
                };
                had.extend(outputs.into_iter().map(|outputs| (one.maker.clone(), one.at_ms, outputs)));
            }
            let stay: HashSet<_> = stay.into_iter().map(|record| places_of(&record.outputs)).collect();
            let places: HashSet<_> =
                had.iter().map(|(.., outputs)| places_of(outputs)).chain(stay.iter().cloned()).collect();
            // One that had nothing says something only beside one that had a file.
            if places.iter().all(BTreeMap::is_empty) {
                continue;
            }
            // The latest come first, and of two that are equal the earlier time says more of whose it is.
            had.sort_by_key(|(_, at_ms, _)| std::cmp::Reverse(*at_ms));
            let mut known: HashMap<Outputs, HashSet<Outputs>> = HashMap::new();
            let mut makers: HashSet<Rc<Maker>> = HashSet::new();
            let mut found: Vec<Had> = Vec::new();
            for (mut maker, at_ms, mut outputs) in had {
                let at = places_of(&outputs);
                let of_these = known.entry(at.clone()).or_default();
                let is_one_more = !of_these.contains(&outputs) && of_these.len() == LEFT_OF_EACH;
                if places.len() == 1 || outputs == at || is_one_more {
                    outputs = at;
                    // Whoever comes before these can be anybody.
                    maker = maker.filter(|one| {
                        makers.contains(one) || makers.len() < LEFT_OF_EACH && makers.insert(one.clone())
                    });
                } else {
                    of_these.insert(outputs.clone());
                }
                let outputs = Some(outputs).filter(|outputs| places.len() > 1 || !stay.contains(outputs));
                match found.iter_mut().find(|one| one.maker == maker && one.outputs == outputs) {
                    Some(one) => one.at_ms = at_ms,
                    None => found.push(Had { maker, at_ms, outputs }),
                }
            }
            left.insert(unit.clone(), found);
        }
        if left.is_empty() && !self.left.iter().any(|one| one.dir == self.dir) {
            return Ok(());
        }
        let (path, scratch, bytes) = (self.dir.join(LEFT), self.scratch(), file::write_left(&left));
        let write = |mut to: fs::File| to.write_all(&bytes).and_then(|()| to.sync_all());
        fs::File::create(&scratch).and_then(write).on(scratch.display())?;
        fs::rename(&scratch, &path).on(path.display())?;
        fs::File::open(&self.dir).and_then(|dir| dir.sync_all()).on(self.dir.display())?;
        self.read_left(&self.dir.clone())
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
        for record in self.each_record() {
            files.entry(file_of(record).to_owned()).and_modify(|all| all.push(record.clone()));
        }
        let mut files: Vec<(String, Vec<Rc<Record>>)> = files.into_iter().collect();
        files.sort_by_key(|(name, all)| (all.first().map(|record| record.at_ms), name.clone()));
        let all = self.each_record();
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
                if let Some(of_unit) = self.by_unit.get_mut(&record.unit) {
                    of_unit.all.retain(|one| one.id != record.id);
                    of_unit.changed();
                }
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
        self.by_unit.retain(|_, of_unit| !of_unit.all.is_empty());
        Ok(count)
    }

    /// Names the list of this directory and those of the ones in it, and none of the files.
    fn name_lists(&self, content: &str, named: &mut HashSet<String>) -> Result<()> {
        let (kind, digest) = world::kind_of(content);
        if kind != Kind::Tree || world::is_any(content) || !named.insert(digest.to_owned()) {
            return Ok(());
        }
        let list = match fs::read(self.object(digest)) {
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(()),
            list => list.on(self.object(digest).display())?,
        };
        let entries = world::read_list(&list).unwrap_or_default();
        entries.into_iter().try_for_each(|(_, content)| self.name_lists(&String::from_utf8_lossy(&content), named))
    }

    /// Says of the records of a unit that go that they may miss something, where one of them could hold with another one gone and
    /// does not now ([`Store::holds_without_one`]). It is written first, in one file for each plug-in and version, which comes at
    /// once and goes last: from then on none of these records holds, and none counts as a run. Gives the names of the records
    /// that go now.
    fn give_up(&mut self, goes: &HashSet<String>) -> Result<HashSet<String>> {
        let (of_maker, given_up) = self.giving_up(goes)?;
        for (maker, records) in of_maker {
            self.write(&maker, records)?;
        }
        let all = self.each_record();
        let go = all.filter(|record| goes.contains(&record.id) || given_up.contains(record.first()));
        Ok(go.map(|record| record.id.clone()).collect())
    }

    /// What [`Store::give_up`] writes, by plug-in and version, and the names of the records that it gives up, which go with
    /// all that states them anew. Nothing is written here.
    fn giving_up(&self, goes: &HashSet<String>) -> Result<GivenUp> {
        let runs = self.most_runs()?;
        let mut of_maker: Vec<(Rc<Maker>, Vec<Record>)> = Vec::new();
        for all in self.by_unit.values().map(OfUnit::whole) {
            let mut makers: HashMap<(&str, &str), (Ranks, Vec<Ranked>)> = HashMap::new();
            for record in all.iter().filter(|record| record.complete == Complete::Yes) {
                let of_these = (record.maker.plugin.as_str(), record.maker.version.as_str());
                let (ranks, go) = makers.entry(of_these).or_default();
                let newer = ranks.newer_than(record);
                if goes.contains(&record.id) {
                    go.push((newer, record));
                }
            }
            let go = makers.into_values().map(|(_, go)| go);
            let go = go.filter(|go| self.holds_without_one(go, runs));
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
        Ok((of_maker, given_up))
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
        let records = self.each_record().filter(|record| !goes.contains(&record.id));
        let sees: Vec<Sees> = records.filter_map(|record| record.sees.clone()).collect();
        named.extend(sees.iter().filter_map(|sees| sees.keys.clone()));
        let mut open: Vec<Digest> = sees.into_iter().map(|sees| sees.view).collect();
        for entry in fs::read_dir(&self.dir).on(self.dir.display())? {
            let entry = entry.on(self.dir.display())?;
            let name = entry.file_name().to_string_lossy().into_owned();
            let is_keeps = name.starts_with("keeps-");
            if !is_keeps && !name.starts_with("differs-") && !name.starts_with("refused-") {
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

    fn sweep(&self, part: &str, goes: impl FnMut(&str, SystemTime) -> bool) -> Result<usize> {
        self.sweep_by(part, fs::Metadata::modified, goes)
    }

    /// As [`Store::sweep`], for `objects` and `scratch`, where a file can be one that the host has too ([`written_or_named`]).
    fn sweep_shared(&self, part: &str, goes: impl FnMut(&str, SystemTime) -> bool) -> Result<usize> {
        self.sweep_by(part, written_or_named, goes)
    }

    fn sweep_by(
        &self,
        part: &str,
        age: fn(&fs::Metadata) -> io::Result<SystemTime>,
        mut goes: impl FnMut(&str, SystemTime) -> bool,
    ) -> Result<usize> {
        let dir = self.dir.join(part);
        let mut count = 0;
        for entry in fs::read_dir(&dir).on(dir.display())? {
            let entry = entry.on(dir.display())?;
            let written = match entry.metadata().and_then(|there| age(&there)) {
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

/// When a file of `objects` or `scratch` was written, for its age: the later of its time of a modification and its time of a
/// change where it has other names. A run that keeps a host's file as the object ([`Store::put_beside`]) gives it a name here,
/// which moves only its time of a change, however long ago the host wrote it, and names it in a record only later. A file of
/// the store's own has one name, and its time of a modification says when the store wrote it, also in a store that was copied
/// with its times. Another name or a change of its mode only makes a file younger: it goes later, never earlier.
fn written_or_named(there: &fs::Metadata) -> io::Result<SystemTime> {
    let written = there.modified()?;
    if there.nlink() < 2 {
        return Ok(written);
    }
    let seconds = u64::try_from(there.ctime()).unwrap_or(0);
    let changed = SystemTime::UNIX_EPOCH + Duration::new(seconds, u32::try_from(there.ctime_nsec()).unwrap_or(0));
    Ok(written.max(changed))
}

/// A thread is not started for fewer files than these: that costs about as much as to read two.
const FILES_FOR_A_THREAD: usize = 32;

/// What `read` gives of each of these files, in their order, on several threads where there are many.
fn on_threads<T: Send>(names: &[String], read: impl Fn(&String) -> T + Sync) -> Vec<T> {
    let read = |names: &[String]| names.iter().map(&read).collect::<Vec<T>>();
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
    file_of_id(&record.id)
}

/// The name of the file that has the record of this name.
fn file_of_id(id: &str) -> &str {
    id.split(':').next().unwrap_or_default()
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
fn order<'r>(at_ms: u64, first: &'r str, id: &'r str) -> (u64, (&'r str, usize), (&'r str, usize)) {
    (at_ms, name_and_place(first), name_and_place(id))
}

/// The files among these outputs.
fn files_of(outputs: &BTreeMap<String, Kept>) -> BTreeMap<String, Kept> {
    outputs
        .iter()
        .filter(|(_, kept)| matches!(kept, Kept::Path(..)))
        .map(|(name, kept)| (name.clone(), kept.clone()))
        .collect()
}

/// The places of these outputs, each with a content of which nobody knows what it was.
fn places_of(outputs: &BTreeMap<String, Kept>) -> BTreeMap<String, Kept> {
    let place = |(name, kept): (&String, &Kept)| match kept {
        Kept::Path(path, content) => Some((name.clone(), Kept::Path(path.clone(), world::any_of(content)))),
        Kept::Text(_) => None,
    };
    outputs.iter().filter_map(place).collect()
}

/// The text of the caller's key in the maker of a record ([`Keeps`]), where both are there.
fn text_of<'r>(record: &'r Record, keeps: Option<&Keeps>) -> Option<&'r str> {
    keeps.and_then(|keeps| record.maker.by.get(&keeps.key)).map(String::as_str)
}

/// Where the layers of a version of a plug-in are.
fn layers_of(maker: &Maker) -> String {
    format!("layers/{}", world::digest(format!("{}\0{}", maker.plugin, maker.version).as_bytes()))
}

/// Where a store keeps something of this kind for a version of a plug-in.
fn for_version(kind: &str, maker: &Maker) -> String {
    format!("{kind}-{}", world::digest(format!("{}\0{}", maker.plugin, maker.version).as_bytes()))
}

/// The file of a store with what results had whose records a collection took out ([`Store::leave_what_they_had`]).
const LEFT: &str = "left";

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
#[cfg(target_os = "linux")]
fn unnamed_moment(dir: &Path) -> io::Result<SystemTime> {
    let file = fs::OpenOptions::new().write(true).mode(0o600).custom_flags(libc::O_TMPFILE).open(dir)?;
    file.metadata()?.modified()
}

#[cfg(not(target_os = "linux"))]
fn unnamed_moment(_: &Path) -> io::Result<SystemTime> {
    Err(ErrorKind::Unsupported.into())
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

/// Gives a file of the project that has the content `was` this one at once: what is at its path is the one or the other, also
/// where the engine is killed. It keeps its permissions, and gets this time of the last write where one is given. `halves` is
/// [`Store::halves`].
///
/// Where the file has another content as it changes, somebody saved it meanwhile. Then it comes back to its place, and nothing
/// is done. If it can't come back it lies beside, and this is done: the new content is at the path.
pub fn replace_whole(
    halves: &Path,
    path: &Path,
    was: &[u8],
    bytes: &[u8],
    time: Option<SystemTime>,
) -> Result<Outcome> {
    let replace = || {
        let permissions = fs::metadata(path)?.permissions();
        let content = |bytes| world::digest(bytes) + if permissions.mode() & 0o100 != 0 { " x" } else { "" };
        let new = away::private_name(path);
        let note = Note::of(halves, &new)?;
        let write = || {
            fs::write(&new, bytes)?;
            if let Some(time) = time {
                fs::File::options().write(true).open(&new)?.set_modified(time)?;
            }
            fs::set_permissions(&new, permissions.clone())
        };
        if let Err(error) = write() {
            if remove(&new).is_ok() {
                note.done();
            }
            return Err(error);
        }
        note.put_in(path, &Expect { look: None, content: Some(content(was)) }, Other::Back(&content(bytes)))
    };
    replace().on(path.display())
}

/// The answer to the question for an output.
pub fn output(kept: &Kept) -> Answer {
    match kept {
        Kept::Path(_, content) | Kept::Text(content) => Answer::Found(content.clone()),
    }
}

/// Says where something lies that was at this path of a project as the engine put another thing there or took it away, and that
/// was not as the engine had found it.
pub fn tell_beside(root: &Path, at: &Path, beside: &Path) {
    let shown = |path: &Path| path.strip_prefix(root).unwrap_or(path).display().to_string();
    if let Some(says) = moved_on(beside) {
        return crate::aside::tell(&format!("{}: the engine replaced this or took it away, {says}", shown(at)));
    }
    let whole = if beside.is_dir() && !beside.is_symlink() { ", with all that is in it" } else { "" };
    crate::aside::tell(&format!(
        "{}: somebody saved something here as the engine replaced this or took it away, or it can't be removed. What was here is {} now{whole}; \
         delete it if you don't need it",
        shown(at),
        shown(beside)
    ));
}

/// What a line says where nothing is at the path that a thing was moved to: the directory around it can have another name now, or
/// a link on the way leads elsewhere.
fn moved_on(to: &Path) -> Option<String> {
    let is_gone = fs::symlink_metadata(to).is_err_and(|error| error.kind() == ErrorKind::NotFound);
    let name = to.file_name().unwrap_or_default().to_string_lossy();
    is_gone.then(|| {
        format!(
            "and what it had moved isn't where it was. If you miss something here, look for a file named {name} in this project; a \
             directory may have been renamed"
        )
    })
}

/// The stamp of this and of all that is below it.
fn stamps(at: PathBuf, all: &mut Vec<(PathBuf, world::Stamp)>) -> io::Result<()> {
    let there = fs::symlink_metadata(&at)?;
    let below = if there.is_dir() { Some(fs::read_dir(&at)?) } else { None };
    all.push((at, world::Stamp::of(&there)));
    below.into_iter().flatten().try_for_each(|entry| stamps(entry?.path(), all))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Read;
    use std::os::fd::FromRawFd;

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
