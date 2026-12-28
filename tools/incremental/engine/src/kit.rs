//! Finds what a record misses, by a change that the record says nothing of.
//!
//! [`change_what_the_plug_in_read`]: where the client accepts `plug-in`, what the plug-in's own processes used outside the
//! units counts for no unit, and the record says so. The recorder still has the list. Each file of it is changed in turn;
//! what the engine keeps then has to be what a new run gives. A plug-in that has run since before the change has to answer
//! as one that has just started, with "the units of the project" first or last in one request.
//!
//! [`in_another_place`]: what the engine keeps where the work is done somewhere else has to be what a new run gives there.
//!
//! [`unwaited`]: a plug-in waits until the clock moved after a unit's last write before it says that the unit ended. One that
//! does not leaves records that say so, and these units are never kept.

use crate::clock::UNWAITED;
use crate::drive::{End, Rerun, drive, rerun, status};
use crate::engine::Engine;
use crate::message::{Answer, Complete, Question};
use crate::plugin::Program;
use crate::store::{Maker, Store, remove, write_whole};
use crate::today::{Answers, Difference};
use crate::world::{Moment, World};
use crate::{Error, On, Result};
use std::collections::BTreeSet;
use std::fs;
use std::path::PathBuf;

/// A way to change a file.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Change {
    /// The last digit is another one, so that a value changes and the form stays.
    Digit,
    /// It has one more line.
    Line,
    /// It is empty.
    Empty,
}

impl Change {
    const ALL: [Self; 3] = [Self::Digit, Self::Line, Self::Empty];

    /// What it does, for a reader.
    pub fn text(self) -> &'static str {
        match self {
            Self::Digit => "its last digit is another one",
            Self::Line => "it has one more line",
            Self::Empty => "it is empty",
        }
    }

    /// The changed content, or `None` where this changes nothing.
    fn of(self, content: &[u8]) -> Option<Vec<u8>> {
        let mut changed = content.to_vec();
        match self {
            Self::Digit => {
                let at = changed.iter().rposition(u8::is_ascii_digit)?;
                changed[at] = if changed[at] == b'9' { b'8' } else { changed[at] + 1 };
            }
            Self::Line => changed.extend_from_slice(b"\nincremental-check\n"),
            Self::Empty => changed.clear(),
        }
        (changed != content).then_some(changed)
    }
}

/// A unit that was kept although a file changed that it depends on.
#[derive(Debug)]
pub struct Missed {
    /// The file, which only the plug-in's own processes read.
    pub file: String,
    /// How it was changed.
    pub change: Change,
    /// The unit, with what was kept and what it gives.
    pub unit: Rerun,
}

/// An answer of the plug-in that a file changed, although it says that it rests on other things and that these are all.
#[derive(Debug)]
pub struct Unsaid {
    /// The file, which only the plug-in's own processes read.
    pub file: String,
    /// How it was changed.
    pub change: Change,
    /// The answer before and after.
    pub answer: Difference,
}

/// An answer of a plug-in that has run since before a change, which is not what one that has just started gives: it did not
/// look at the project again for that request (contract draft 23).
#[derive(Debug)]
pub struct Stale {
    /// The file that was changed, or put back.
    pub file: String,
    /// How it was changed.
    pub change: Change,
    /// Whether it was put back, with "the units of the project" first in the request. Else it was changed, and the units
    /// came last.
    pub is_back: bool,
    /// Who asked, or `None` for all.
    pub asker: Option<String>,
    /// The question.
    pub question: Question,
    /// What the plug-in that has run a while gave.
    pub old: Answer,
    /// What one that had just started gave.
    pub new: Answer,
}

/// What the kit did.
#[derive(Debug, Default)]
pub struct Report {
    /// The files that it changed.
    pub files: BTreeSet<String>,
    /// Those of them with which the plug-in went on to its end, at least with one change.
    pub judged: BTreeSet<String>,
    /// How many units it ran again that the engine had kept.
    pub units: usize,
    /// How many answers of the plug-in it compared, each once for each change.
    pub answers: usize,
    /// Each unit that was kept wrongly.
    pub missed: Vec<Missed>,
    /// Each answer that rests on more than it says.
    pub unsaid: Vec<Unsaid>,
    /// How many requests went to a plug-in that had run since before a change.
    pub looks: usize,
    /// Each answer of such a request that is not what a plug-in that has just started gives.
    pub stale: Vec<Stale>,
    /// The changes with which the plug-in did not run to its end, each with why. Nobody knows what would be kept with these.
    pub stopped: Vec<(String, Change, String)>,
}

/// The answers in `old` that are not as in `new`, by what they say.
fn stale(old: &Answers, new: &Answers, file: &str, change: Change, is_back: bool) -> Vec<Stale> {
    let mut all: Vec<Stale> = old
        .iter()
        .filter_map(|(asked, then)| {
            let now = new.get(asked)?;
            ((&then.answer, then.by_asker) != (&now.answer, now.by_asker)).then(|| Stale {
                file: file.to_owned(),
                change,
                is_back,
                asker: asked.0.clone(),
                question: asked.1.clone(),
                old: then.answer.clone(),
                new: now.answer.clone(),
            })
        })
        .collect();
    all.sort_by(|a, b| (&a.question, &a.asker).cmp(&(&b.question, &b.asker)));
    all
}

/// Puts a file back when it goes away: its path, its content, how it was, where the store has the content for an engine that
/// is killed before that, and the directory of the store's notes of halves.
struct Put(PathBuf, Vec<u8>, fs::Metadata, PathBuf, PathBuf);

impl Drop for Put {
    fn drop(&mut self) {
        // The same bytes under the old time: nothing of the project is another one afterwards.
        if write_whole(&self.4, &self.0, &self.1).is_ok() {
            let _ = remove(&self.3);
        }
        if let (Ok(time), Ok(file)) = (self.2.modified(), fs::File::options().write(true).open(&self.0)) {
            let _ = file.set_modified(time);
        }
    }
}

/// Gives a file of the project another content until what this gives goes away. `None` where the change changes nothing.
fn put(world: &World, store: &Store, file: &str, change: Change) -> Result<Option<Put>> {
    let at = world.place(file);
    let Ok(there) = fs::metadata(&at) else { return Ok(None) };
    if !there.is_file() {
        return Ok(None);
    }
    let content = fs::read(&at).on(at.display())?;
    let Some(changed) = change.of(&content) else { return Ok(None) };
    let original = store.keep_original(&at, &content, &changed)?;
    let put = Put(at, content, there, original, store.halves());
    store.write_whole(&put.0, &changed)?;
    Ok(Some(put))
}

/// Changes up to `count` files that only the plug-in's own processes used, one at a time. With each it first asks the plug-in
/// again all that the records rest on: an answer that is another one now, though by its own word nothing below it changed,
/// rests on more than it says. A plug-in that runs through all changes gets the same requests, with "the units of the
/// project" in the request of the questions for all, last after a change and first after the file is put back: it has to
/// answer as one that has just started. Then it looks if each unit that the engine keeps is what a new run gives. `open`
/// gives the store and the world anew, and `start` a watched plug-in.
///
/// It writes to the files of the project and puts them back, and it withdraws the records that it finds wrong. Give it a
/// copy of the project and a store of its own. Where it is killed, [`Store::put_back`] puts the file back.
pub fn change_what_the_plug_in_read(
    open: &mut dyn FnMut() -> Result<(World, Store)>,
    start: &mut dyn FnMut(&World, &mut Store) -> Result<Program>,
    maker: &Maker,
    count: usize,
    jobs: usize,
) -> Result<Report> {
    let mut report = Report::default();
    // The plug-in starts anew each time, since it can have read a file only once.
    let mut with = |world: World, mut store: Store, work: &mut dyn FnMut(&mut Engine) -> Result<()>| {
        let mut plugin = start(&world, &mut store)?;
        let mut engine = Engine::new(world, store, Some(&mut plugin), maker.clone())?;
        work(&mut engine)?;
        drop(engine);
        let used = plugin.beside();
        plugin.end().map(|()| used)
    };
    let mut made = Vec::new();
    let (world, store) = open()?;
    let used = with(world, store, &mut |engine| {
        drive(engine, &[], jobs)?;
        made = engine.made().cloned().collect();
        Ok(())
    })?;
    let (mut asked, mut before) = (BTreeSet::new(), Answers::new());
    let (world, store) = open()?;
    let root = world.root().to_owned();
    with(world, store, &mut |engine| {
        status(engine, &[])?;
        asked = engine.asked();
        before = engine.anew_with_units(&asked, true)?;
        Ok(())
    })?;
    let files = used.into_iter().filter_map(|(question, answer)| match (question, answer) {
        // A path that is not below the root is no file of the project, and only its unit changes an output.
        (Question::File(path), Answer::Found(_)) if !path.starts_with('/') => Some(path),
        _ => None,
    });
    let files = files.filter(|path| !made.iter().any(|made| root.join(path).starts_with(made)));
    let files: BTreeSet<String> = files.collect();
    let changes: Vec<(&String, Change)> =
        files.iter().take(count).flat_map(|file| Change::ALL.map(|change| (file, change))).collect();
    // First with each change what the plug-in says, before any unit runs with one and makes other outputs.
    let mut new = Vec::new();
    for (file, change) in &changes {
        let (world, store) = open()?;
        let moment = Moment::now(store.tick()?);
        let Some(_put) = put(&world, &store, file, *change)? else {
            new.push(None);
            continue;
        };
        report.files.insert((*file).clone());
        let (mut unsaid, mut answers) = (Vec::new(), None);
        let done = with(world, store, &mut |engine| {
            answers = Some(engine.anew_with_units(&asked, false)?);
            unsaid = engine.unsaid(&before, moment);
            Ok(())
        });
        match done {
            Ok(_) => report.answers += before.len(),
            Err(error) => report.stopped.push(((*file).clone(), *change, error.to_string())),
        }
        new.push(answers);
        let unsaid = unsaid.into_iter().map(|answer| Unsaid { file: (*file).clone(), change: *change, answer });
        report.unsaid.extend(unsaid);
    }
    // The same requests to one plug-in that runs through all changes (contract draft 23).
    let (world, store) = open()?;
    let (mut at, mut looks, mut stales) = (None, 0, Vec::new());
    let warm = with(world, store, &mut |engine| {
        engine.anew_with_units(&asked, false)?;
        for ((file, change), new) in changes.iter().zip(&new) {
            let Some(new) = new else { continue };
            let (world, store) = open()?;
            let Some(put) = put(&world, &store, file, *change)? else { continue };
            at = Some(((*file).clone(), *change));
            let changed = engine.anew_with_units(&asked, false)?;
            stales.extend(stale(&changed, new, file, *change, false));
            drop(put);
            let back = engine.anew_with_units(&asked, true)?;
            stales.extend(stale(&back, &before, file, *change, true));
            looks += 2;
        }
        Ok(())
    });
    match (warm, at) {
        (Err(error), Some((file, change))) => {
            report.stopped.push((file, change, format!("a plug-in that ran through the changes: {error}")));
        }
        (Err(error), None) => return Err(error),
        (Ok(_), _) => {}
    }
    (report.looks, report.stale) = (looks, stales);
    for (file, change) in &changes {
        let (world, store) = open()?;
        let Some(_put) = put(&world, &store, file, *change)? else { continue };
        let mut done = (0, Vec::new());
        let ended = with(world, store, &mut |engine| {
            drive(engine, &[], jobs)?;
            done = rerun(engine, &[], usize::MAX, jobs)?;
            Ok(())
        });
        if let Err(error) = ended {
            report.stopped.push(((*file).clone(), *change, error.to_string()));
            continue;
        }
        report.judged.insert((*file).clone());
        report.units += done.0;
        report.missed.extend(done.1.into_iter().map(|unit| Missed { file: (*file).clone(), change: *change, unit }));
    }
    Ok(report)
}

/// Compares each output that the engine puts into another place with the one that a run gives there. `fresh` has an empty
/// store, and `moved` one that was filled where the root or another place was elsewhere. Both work in the new place. Gives
/// how many units were kept, and which of them would have given something else: such a unit knows where it is, by a way that
/// neither its questions nor the bytes of its outputs show.
pub fn in_another_place(moved: &mut Engine, fresh: &mut Engine, jobs: usize) -> Result<(usize, Vec<Rerun>)> {
    let mut ran = drive(fresh, &[], jobs)?;
    if let Some(unit) =
        ran.iter().find_map(|(unit, end)| matches!(end, End::Kept(_) | End::Restored(_)).then_some(unit))
    {
        return Err(Error::new(format!("{unit} was kept, and its new run is what counts: the store has to be empty")));
    }
    let ends = drive(moved, &[], jobs)?;
    let kept = ends.into_iter().filter(|(_, end)| matches!(end, End::Kept(_) | End::Restored(_)));
    let (mut count, mut differ) = (0, Vec::new());
    for (unit, _) in kept {
        count += 1;
        let outputs = |engine: &Engine| engine.outputs(&unit).cloned().unwrap_or_default();
        let (kept, now) = (outputs(moved), outputs(fresh));
        let failed = match ran.remove(&unit) {
            Some(End::Failed(_, why) | End::CannotRun(why)) => Some(why),
            Some(_) => None,
            None => Some("there is no such unit".to_owned()),
        };
        if failed.is_some() || kept != now {
            differ.push(Rerun { unit, kept, now, failed, new: Vec::new() });
        }
    }
    Ok((count, differ))
}

/// The units of these, or of all where none is given, whose newest record says that an output had the time of the unit's line
/// ([`UNWAITED`]), with what it says, and how many of them have a record. Such a plug-in does not wait for the clock before it
/// says that a unit ended, unless somebody changed the output right then.
pub fn unwaited(engine: &mut Engine, wanted: &[String]) -> Result<(usize, Vec<(String, String)>)> {
    let units = status(engine, wanted)?.into_keys();
    let newest: Vec<_> =
        units.filter_map(|unit| Some((engine.store().records(&unit).first()?.complete.clone(), unit))).collect();
    let unwaited = newest.iter().filter_map(|(complete, unit)| match complete {
        Complete::No(why) if why.contains(UNWAITED) => Some((unit.clone(), why.clone())),
        _ => None,
    });
    Ok((newest.len(), unwaited.collect()))
}

#[cfg(test)]
mod tests {
    use super::Change;

    #[test]
    fn each_change_changes_something() {
        assert_eq!(Change::Digit.of(b"a: 19\n"), Some(b"a: 18\n".to_vec()));
        assert_eq!(Change::Digit.of(b"a: 11\n"), Some(b"a: 12\n".to_vec()));
        assert_eq!(Change::Digit.of(b"a\n"), None);
        assert_eq!(Change::Empty.of(b""), None);
        assert!(Change::ALL.iter().all(|change| change.of(b"1").is_some_and(|changed| changed != b"1")));
    }
}
