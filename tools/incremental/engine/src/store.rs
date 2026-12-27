//! Records, outputs and withdrawals in a plain directory. A file in it is written once, under the digest of its content,
//! and checked when it is read.

use crate::message::{Answer, Complete, Ended, Fact, Kept, Question};
use crate::world::{self, Kind, Object};
use crate::{Error, On, Result};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, HashMap};
use std::ffi::{OsStr, OsString};
use std::fs;
use std::io::{self, ErrorKind};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::SystemTime;

const FORMAT: &str = "incremental records 1";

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
    /// The unit.
    pub unit: String,
    /// Who made it.
    pub maker: Rc<Maker>,
    /// When it was written, in milliseconds since 1970.
    pub at_ms: u64,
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
    /// Its outputs.
    pub outputs: BTreeMap<String, Kept>,
    /// The questions with the answers that the run got. The first is [`Question::MayKeep`], the second
    /// [`Question::Asks`].
    pub notes: Vec<Fact>,
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct Written {
    maker: Maker,
    at_ms: u64,
    facts: Vec<Fact>,
    records: Vec<WrittenRecord>,
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct WrittenRecord {
    unit: String,
    under: u64,
    took_ms: u64,
    ended: Ended,
    word: Option<String>,
    complete: Complete,
    outputs: BTreeMap<String, Kept>,
    notes: Vec<usize>,
}

/// What raises the withdrawal number.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Withdrawal {
    /// This record is never used again.
    Record {
        /// [`Record::id`].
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
    records: HashMap<String, String>,
}

impl Withdrawn {
    /// Why this record may not be used.
    pub fn forbids(&self, record: &str) -> Option<String> {
        let one = self.records.get(record).map(|why| format!("it was withdrawn: {why}"));
        one.or_else(|| self.off.as_ref().map(|why| format!("reuse is switched off: {why}")))
    }
}

/// A store in a directory.
pub struct Store {
    dir: PathBuf,
    records: HashMap<String, Vec<Rc<Record>>>,
    /// The files of records that were refused when the store was opened, with the reason.
    pub refused: Vec<Error>,
}

impl Store {
    /// Opens the directory, and makes it if it is not there.
    pub fn open(dir: &Path) -> Result<Self> {
        for part in ["records", "objects", "withdrawals", "scratch"] {
            fs::create_dir_all(dir.join(part)).on(dir.join(part).display())?;
        }
        let mut store = Self { dir: dir.to_owned(), records: HashMap::new(), refused: Vec::new() };
        for entry in fs::read_dir(dir.join("records")).on(dir.display())? {
            let path = entry.on(dir.display())?.path();
            let name = path.file_name().unwrap_or_default().to_string_lossy().into_owned();
            match read(&name, &fs::read(&path).on(path.display())?) {
                Ok(records) => records.into_iter().for_each(|record| store.add(record)),
                Err(error) => store.refused.push(error),
            }
        }
        Ok(store)
    }

    fn add(&mut self, record: Record) {
        let of_unit = self.records.entry(record.unit.clone()).or_default();
        let place = of_unit.partition_point(|other| (other.at_ms, &other.id) > (record.at_ms, &record.id));
        of_unit.insert(place, Rc::new(record));
    }

    /// The records of a unit, the newest first.
    pub fn records(&self, unit: &str) -> &[Rc<Record>] {
        let all = self.records.get(unit).map_or(&[][..], Vec::as_slice);
        &all[..all.len().min(LOOKED_AT)]
    }

    /// Writes these records as one file. Their outputs must be in the store.
    pub fn write(&mut self, maker: Maker, records: Vec<Record>) -> Result<()> {
        if records.is_empty() {
            return Ok(());
        }
        let (name, bytes) = write(maker, records)?;
        let scratch = self.scratch()?;
        fs::write(&scratch, &bytes).on(scratch.display())?;
        let path = self.dir.join("records").join(&name);
        fs::rename(&scratch, &path).on(path.display())?;
        read(&name, &bytes)?.into_iter().for_each(|record| self.add(record));
        Ok(())
    }

    fn scratch(&self) -> Result<PathBuf> {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        let number = NEXT.fetch_add(1, Ordering::Relaxed);
        let path = self.dir.join("scratch").join(format!("{}-{number}", std::process::id()));
        remove(&path)?;
        Ok(path)
    }

    /// Waits until the file system gives another time than now, and gives that. What changed before has an earlier time.
    pub fn tick(&self) -> Result<SystemTime> {
        let now = self.moment()?;
        loop {
            std::thread::sleep(std::time::Duration::from_micros(500));
            let next = self.moment()?;
            if next > now {
                return Ok(next);
            }
        }
    }

    /// The time that the file system gives to a file that is written now.
    pub fn moment(&self) -> Result<SystemTime> {
        let path = self.scratch()?;
        fs::write(&path, b"now").on(path.display())?;
        let time = fs::metadata(&path).and_then(|there| there.modified()).on(path.display())?;
        remove(&path)?;
        Ok(time)
    }

    /// The withdrawals as they are now.
    pub fn withdrawn(&self) -> Result<Withdrawn> {
        let mut withdrawn = Withdrawn::default();
        loop {
            let path = self.withdrawal(withdrawn.number + 1);
            let bytes = match fs::read(&path) {
                Ok(bytes) => bytes,
                Err(error) if error.kind() == ErrorKind::NotFound => return Ok(withdrawn),
                Err(error) => return Err(error).on(path.display()),
            };
            match serde_json::from_slice(&bytes).on(path.display())? {
                Withdrawal::Record { id, why } => {
                    withdrawn.records.insert(id, why);
                }
                Withdrawal::Off { why } => withdrawn.off = Some(why),
                Withdrawal::On => withdrawn.off = None,
            }
            withdrawn.number += 1;
        }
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

    /// Copies what is at this path into the store. Gives its content as the engine answers it, or `None` where nothing is
    /// there.
    pub fn put(&self, path: &Path) -> Result<Option<String>> {
        match world::content(path, &mut |object| self.put_object(object)) {
            Ok(content) => Ok(Some(content)),
            Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
            Err(error) => Err(error).on(path.display()),
        }
    }

    fn put_object(&self, object: Object) -> io::Result<String> {
        let scratch = self.scratch().map_err(|error| io::Error::other(error.to_string()))?;
        let digest = match object {
            Object::File(path) => world::copy(path, Some(&scratch))?,
            Object::List(bytes) => {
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
        let beside = parent.join(format!(".{name}.incremental-{}", std::process::id()));
        remove(&beside)?;
        match self.build(content, &beside).on(path.display())? {
            true => {
                if path.is_dir() || beside.is_dir() {
                    remove(path)?;
                }
                fs::rename(&beside, path).on(path.display())?;
                Ok(true)
            }
            false => {
                remove(&beside)?;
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
            let same = world::copy(&object, Some(path))? == digest;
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

fn remove(path: &Path) -> Result<()> {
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

/// These records as a file, with its name.
pub fn write(maker: Maker, records: Vec<Record>) -> Result<(String, Vec<u8>)> {
    let mut places = HashMap::new();
    let mut facts: Vec<Fact> = Vec::new();
    let mut place = |fact: Fact| {
        *places.entry(fact).or_insert_with_key(|fact| {
            facts.push(fact.clone());
            facts.len() - 1
        })
    };
    let records = records.into_iter().map(|record| WrittenRecord {
        unit: record.unit,
        under: record.under,
        took_ms: record.took_ms,
        ended: record.ended,
        word: record.word,
        complete: record.complete,
        outputs: record.outputs,
        notes: record.notes.into_iter().map(&mut place).collect(),
    });
    let records = records.collect();
    let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    let at_ms = u64::try_from(since.as_millis()).unwrap_or(u64::MAX);
    let body = serde_json::to_vec(&Written { maker, at_ms, facts, records }).on("the records")?;
    let name = world::digest(&body);
    Ok((name.clone(), [format!("{FORMAT} {name}\n").as_bytes(), &body].concat()))
}

/// Reads a file of records. A file with anything wrong in it is refused whole.
pub fn read(name: &str, bytes: &[u8]) -> Result<Vec<Record>> {
    let wrong = |what: &str| Error::new(format!("{name} is no file of records: {what}"));
    let end = bytes.iter().position(|byte| *byte == b'\n').ok_or_else(|| wrong("it has no first line"))?;
    let (first, body) = (&bytes[..end], &bytes[end + 1..]);
    if first != format!("{FORMAT} {name}").as_bytes() {
        return Err(wrong("its first line is not of this version, or not of this name"));
    }
    if world::digest(body) != name {
        return Err(wrong("its content changed"));
    }
    let written: Written = serde_json::from_slice(body).map_err(|error| wrong(&error.to_string()))?;
    let maker = Rc::new(written.maker);
    let mut records = Vec::with_capacity(written.records.len());
    for (place, record) in written.records.into_iter().enumerate() {
        let notes = record.notes.iter().map(|fact| written.facts.get(*fact).cloned()).collect::<Option<Vec<_>>>();
        let notes = notes.ok_or_else(|| wrong("a note has no fact"))?;
        let first = [Question::MayKeep(record.unit.clone()), Question::Asks(record.unit.clone())];
        if !notes.iter().take(2).map(|(question, _)| question).eq(&first) {
            return Err(wrong("a record does not start with whether it may be kept, and what was known"));
        }
        records.push(Record {
            id: format!("{name}:{place}"),
            unit: record.unit,
            maker: maker.clone(),
            at_ms: written.at_ms,
            under: record.under,
            took_ms: record.took_ms,
            ended: record.ended,
            word: record.word,
            complete: record.complete,
            outputs: record.outputs,
            notes,
        });
    }
    Ok(records)
}

/// The answer to the question for an output.
pub fn output(kept: &Kept) -> Answer {
    match kept {
        Kept::Path(_, content) | Kept::Text(content) => Answer::Found(content.clone()),
    }
}
