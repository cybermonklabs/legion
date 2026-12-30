//! What goes of a store at the end of a run, where its host gives a limit: a store that only a collection by hand makes smaller
//! grows without end. A removal can lead to one more run of a unit, and never to a result that is kept and was not before.

use super::{DAY, LOOKED_AT, Maker, Record, Store, Waiting, file_of, remove};
use crate::message::{Complete, Kept};
use crate::profile::{Class, Span};
use crate::views::Digest;
use crate::world::{self, Kind};
use crate::{On, Result, file};
use std::cmp::Reverse;
use std::collections::{HashMap, HashSet};
use std::fs;
use std::io::ErrorKind;
use std::rc::Rc;
use std::time::{Duration, Instant, SystemTime};

/// What a host keeps of its store ([`Engine::keep_within`](crate::engine::Engine::keep_within)).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Limits {
    /// So many records of each unit stay, for each plug-in and version: those that were used last. What was used within a day
    /// stays beside them, up to the [`LOOKED_AT`] that a decision looks at: several checkouts can share a store, and none is to
    /// lose what it needs today because of the others.
    pub newest: usize,
    /// A record goes that nobody used for so many days.
    pub days: u32,
}

/// What [`Store::clean_up`] did with the files of records.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Cleaned {
    /// So many went with all that was in them.
    pub gone: usize,
    /// So many were written anew without some of their records.
    pub anew: usize,
    /// So many stay as they are, though some of their records could go.
    pub left: usize,
}

/// So long at most it takes to write a file of records of a megabyte anew.
const MEGABYTE: Duration = Duration::from_millis(40);

fn of_maker(maker: &Maker) -> (&str, &str) {
    (&maker.plugin, &maker.version)
}

/// When a file of records was written or used last, and its size.
type Marks = HashMap<String, (SystemTime, u64)>;

impl Store {
    /// Removes the records that are beyond the limits, as far as the time goes.
    ///
    /// When a record was used is known for its file alone, and written once a day at most ([`Store::keep_uses`]). So one that was
    /// used within a day can have a mark that is up to two days old, and more stays than has to, never less.
    ///
    /// A unit can rest on what its last runs asked ([`Store::rests_on_runs`]). Those all stay, however old they are: only
    /// [`Store::collect`] takes them, with all that the unit has. This one can stop after any file.
    ///
    /// Nothing goes where a file was refused, because nobody knows of which later runs it has the records, or where the store
    /// was opened together with others.
    pub fn clean_up(&mut self, limits: Limits, time: Duration) -> Result<Cleaned> {
        let _span = Span::new(Class::Write);
        let began = Instant::now();
        let dir = self.dir.join("records");
        let lock = fs::File::open(&dir).on(dir.display())?;
        // Another process takes records out at this moment, and the next run is there for what that leaves.
        if lock.try_lock().is_err() {
            return Ok(Cleaned::default());
        }
        self.refresh()?;
        // Of each version all is known here or nothing: another process can have written a file of one that was taken in.
        let makers: HashSet<(&str, &str)> = self.waiting.iter().map(|one| of_maker(&one.file.maker)).collect();
        if !makers.is_empty() && self.records.values().flatten().any(|one| makers.contains(&of_maker(&one.maker))) {
            self.take_waiting(true);
        }
        if !self.refused.is_empty() || !self.others.is_empty() {
            return Ok(Cleaned::default());
        }
        let marks = self.marks()?;
        let now = SystemTime::now();
        let before = |days: u32| now.checked_sub(DAY * days).unwrap_or(SystemTime::UNIX_EPOCH);
        let unused = before(limits.days.saturating_add(1));
        let goes = self.beyond(limits.newest, before(2), unused, &marks)?;
        let mut cleaned = Cleaned { gone: self.drop_versions(unused, &marks, began, time)?, ..Cleaned::default() };
        let of_before = self.of_before.clone();
        let mut may = |name: &str, go: usize, stay: usize| {
            let size = marks.get(name).map_or(0, |(_, size)| *size);
            // That much is read by nobody and written for little. One of the version before may still serve that version.
            let is_worth_it = go >= stay && !of_before.contains(name);
            let takes = MEGABYTE.mul_f64(size as f64 / 1e6);
            let is_done = stay == 0 && began.elapsed() < time || is_worth_it && began.elapsed() + takes < time;
            match (is_done, stay) {
                (false, _) => cleaned.left += 1,
                (true, 0) => cleaned.gone += 1,
                (true, _) => cleaned.anew += 1,
            }
            is_done
        };
        self.take_out(&goes, Some(&mut may))?;
        Ok(cleaned)
    }

    /// Removes each record of a run whose outputs nobody can give back, and then the files of lists that no record names. That is
    /// for a host that removes outputs by a rule of its own, and forgets no run before. `is_lost` says of a record whether what
    /// its outputs name in a place of the host is gone. What is gone from this store itself is found here. Gives how many files
    /// of records went with all that was in them.
    ///
    /// Where that takes one of the last runs on which a unit rests ([`Store::rests_on_runs`]), all that the unit has goes, because
    /// an earlier one could hold without it.
    ///
    /// It removes no object, and it fails where a file of records was refused, as [`Store::collect`] does.
    pub fn drop_lost(&mut self, is_lost: &mut dyn FnMut(&Self, &Record) -> bool) -> Result<usize> {
        let _lock = self.take_all_in()?;
        self.runs.set(None);
        let runs = self.most_runs()?;
        let (mut goes, mut known) = (HashSet::new(), HashMap::new());
        for all in self.records.values() {
            let mut counted: HashMap<(&str, &str), usize> = HashMap::new();
            let mut without: HashSet<(&str, &str)> = HashSet::new();
            for record in all {
                let count = counted.entry(of_maker(&record.maker)).or_default();
                let is_last = record.complete == Complete::Yes && *count < runs;
                *count += usize::from(record.complete == Complete::Yes);
                if !self.has_outputs(record, &mut known)? || is_lost(self, record) {
                    goes.insert(record.id.clone());
                    without.extend(is_last.then_some(of_maker(&record.maker)));
                }
            }
            let of_these = all.iter().filter(|record| without.contains(&of_maker(&record.maker)));
            goes.extend(of_these.map(|record| record.id.clone()));
        }
        let count = self.take_out(&goes, None)?;
        let day = SystemTime::now().checked_sub(DAY).unwrap_or(SystemTime::UNIX_EPOCH);
        let live = self.name_views(&HashSet::new(), SystemTime::UNIX_EPOCH, &mut HashSet::new())?;
        self.sweep("views", |name, written| !live.contains(name) && written < day)?;
        Ok(count)
    }

    /// Whether this store has all outputs of a record. `known` has what was found of a digest before.
    fn has_outputs(&self, record: &Record, known: &mut HashMap<String, bool>) -> Result<bool> {
        for kept in record.outputs.values() {
            if let Kept::Path(_, content) = kept
                && !self.has_all(content, known)?
            {
                return Ok(false);
            }
        }
        Ok(true)
    }

    fn has_all(&self, content: &str, known: &mut HashMap<String, bool>) -> Result<bool> {
        let (kind, digest) = world::kind_of(content);
        if kind == Kind::Link {
            return Ok(true);
        }
        if let Some(is_there) = known.get(digest) {
            return Ok(*is_there);
        }
        let object = self.object(digest);
        let mut is_there = object.try_exists().on(object.display())?;
        if is_there && kind == Kind::Tree {
            let entries = world::read_list(&fs::read(&object).on(object.display())?);
            is_there = entries.is_some();
            for (_, content) in entries.unwrap_or_default() {
                is_there = is_there && self.has_all(&String::from_utf8_lossy(&content), known)?;
            }
        }
        known.insert(digest.to_owned(), is_there);
        Ok(is_there)
    }

    fn marks(&self) -> Result<Marks> {
        let mut marks = Marks::new();
        for name in &self.files {
            let path = self.dir.join("records").join(name);
            match fs::metadata(&path).and_then(|there| Ok((there.modified()?, there.len()))) {
                Err(error) if error.kind() == ErrorKind::NotFound => {}
                mark => drop(marks.insert(name.clone(), mark.on(path.display())?)),
            }
        }
        Ok(marks)
    }

    /// The names of the records that can go: of each unit, plug-in and version all but the `newest` that were used last and those
    /// that are in use, and of these too each that nobody used for long.
    fn beyond(&self, newest: usize, in_use: SystemTime, unused: SystemTime, marks: &Marks) -> Result<HashSet<String>> {
        // Another engine can have said a larger number since this one looked, and its records are read by now.
        self.runs.set(None);
        let runs = self.most_runs()?;
        // One that another process took out meanwhile is let be.
        let used = |record: &Record| marks.get(file_of(record)).map(|(used, _)| *used);
        let mut goes = HashSet::new();
        for all in self.records.values() {
            if all.len() <= newest && all.iter().all(|record| used(record).is_none_or(|used| used >= unused)) {
                continue;
            }
            let mut makers: Vec<(&Maker, Vec<&Rc<Record>>)> = Vec::new();
            for record in all {
                match makers.iter_mut().find(|(maker, _)| of_maker(maker) == of_maker(&record.maker)) {
                    Some((_, records)) => records.push(record),
                    None => makers.push((&*record.maker, vec![record])),
                }
            }
            for (_, mut records) in makers {
                let complete = records.iter().filter(|record| record.complete == Complete::Yes);
                let mut complete = complete.map(|record| record.id.as_str());
                let last: HashSet<&str> = complete.clone().take(runs).collect();
                // The clock can have been set back, and then what was written now looks as if it was used before all others.
                let newest_run = complete.next();
                // The newest comes first where two were used at the same time.
                records.sort_by_key(|record| Reverse(used(record)));
                for (place, record) in records.into_iter().enumerate() {
                    let Some(used) = used(record) else { continue };
                    let id = record.id.as_str();
                    let is_near = place < newest || place < LOOKED_AT && used >= in_use || newest_run == Some(id);
                    if !(used >= unused && is_near) && !last.contains(id) {
                        goes.insert(record.id.clone());
                    }
                }
            }
        }
        Ok(goes)
    }

    /// Removes the records of each other version that nobody used for long, the oldest first ([`Store::take_out`]). They were not
    /// taken in, so all of a version go or none. Gives how many files went.
    fn drop_versions(&mut self, unused: SystemTime, marks: &Marks, began: Instant, time: Duration) -> Result<usize> {
        let is_used = |one: &Waiting| marks.get(&one.file.name).is_none_or(|(used, _)| *used >= unused);
        let used = self.waiting.iter().filter(|one| is_used(one)).map(|one| of_maker(&one.file.maker));
        let in_use: HashSet<(String, String)> = used.map(|(plugin, version)| (plugin.into(), version.into())).collect();
        let stays = |one: &Waiting| {
            let (plugin, version) = of_maker(&one.file.maker);
            in_use.contains(&(plugin.to_owned(), version.to_owned()))
        };
        self.waiting.sort_by_cached_key(|one| (one.file.at_ms(), one.file.name.clone()));
        let (mut count, mut waiting) = (0, Vec::new());
        for one in std::mem::take(&mut self.waiting) {
            if stays(&one) || began.elapsed() >= time {
                waiting.push(one);
                continue;
            }
            remove(&self.dir.join("records").join(&one.file.name))?;
            self.files.remove(&one.file.name);
            count += 1;
        }
        self.waiting = waiting;
        Ok(count)
    }

    /// The lists that a record names, or what was found of one ([`Store::keeps`]), of whichever version. None where a file was
    /// refused: nobody knows what it names.
    pub(crate) fn named_views(&mut self) -> Result<Option<HashSet<Digest>>> {
        if !self.refused.is_empty() {
            return Ok(None);
        }
        let sees = self.records.values().flatten().filter_map(|record| record.sees.as_ref());
        let waiting = self.waiting.iter().flat_map(|one| one.file.views());
        let mut named: HashSet<Digest> = sees.map(|sees| &sees.view).chain(waiting).copied().collect();
        for entry in fs::read_dir(&self.dir).on(self.dir.display())? {
            let name = entry.on(self.dir.display())?.file_name().to_string_lossy().into_owned();
            if name.starts_with("keeps-") {
                named.extend(self.read(&name, |_, bytes| file::views_of_keeps(bytes))?);
            }
        }
        Ok(Some(named))
    }

    /// Removes the files of lists of which none is live, as far as the time goes, and gives the lists that were in them. One that
    /// was written within the last day stays, because the record that names it may not be written yet.
    pub(crate) fn take_out_views(&mut self, live: &HashSet<Digest>, time: Duration) -> Result<HashSet<Digest>> {
        let _span = Span::new(Class::Write);
        let began = Instant::now();
        let day = SystemTime::now().checked_sub(DAY).unwrap_or(SystemTime::UNIX_EPOCH);
        let mut gone = HashSet::new();
        let mut files = self.view_files.borrow_mut();
        let dead: Vec<String> = files
            .iter()
            .filter(|(_, all)| !all.iter().any(|one| live.contains(one)))
            .map(|(name, _)| name.clone())
            .collect();
        for name in dead {
            if began.elapsed() >= time {
                break;
            }
            let path = self.dir.join("views").join(&name);
            let is_old = match fs::metadata(&path).and_then(|there| there.modified()) {
                Err(error) if error.kind() == ErrorKind::NotFound => true,
                written => written.on(path.display())? < day,
            };
            if is_old {
                remove(&path)?;
                gone.extend(files.remove(&name).unwrap_or_default());
            }
        }
        // Another file can have one of them too.
        let still: HashSet<&Digest> = files.values().flatten().collect();
        gone.retain(|one| !still.contains(one));
        Ok(gone)
    }
}
