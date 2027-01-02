//! Finds what a record misses, by a change that the record says nothing of.
//!
//! [`change_what_the_plug_in_read`]: where the client accepts `plug-in`, what the plug-in's own processes used outside the
//! units counts for no unit, and the record says so. The recorder still has the list. Each file of it is changed in turn;
//! what the engine keeps then has to be what a new run gives.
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
use crate::store::{Maker, Store, forget_original, replace_whole, tell_beside};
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
    /// The changes with which the plug-in did not run to its end, each with why. Nobody knows what would be kept with these.
    pub stopped: Vec<(String, Change, String)>,
}

/// A file that has another content until this goes away.
struct Put {
    root: PathBuf,
    path: PathBuf,
    /// Its content before, and the one that it has now.
    was: Vec<u8>,
    made: Vec<u8>,
    /// How it was before.
    there: fs::Metadata,
    /// Where the store has the content of before, for an engine that is killed before this goes away.
    original: PathBuf,
    /// [`Store::halves`].
    halves: PathBuf,
}

impl Drop for Put {
    fn drop(&mut self) {
        // The same bytes under the old time: nothing of the project is another one afterwards.
        let time = self.there.modified().ok();
        match replace_whole(&self.halves, &self.path, &self.made, &self.was, time) {
            Ok(outcome) => {
                outcome.beside.iter().for_each(|beside| tell_beside(&self.root, &self.path, beside));
                if outcome.done {
                    let _ = forget_original(&self.original);
                    return;
                }
                crate::aside::tell(&format!(
                    "{}: a check had changed this file, and somebody edited it since. It is left as it is. What it was before the \
                     check is in {}",
                    self.path.display(),
                    self.original.join("was").display()
                ));
            }
            // The next engine puts it back.
            Err(error) => {
                crate::aside::tell(&format!("a check could not put a file back that it had changed: {error}"))
            }
        }
    }
}

/// Gives a file of the project another content until what this gives goes away. `None` where the change changes nothing, or where
/// somebody saves the file at that moment: it is his then, and stays as it is.
fn put(world: &World, store: &Store, file: &str, change: Change) -> Result<Option<Put>> {
    let mut path = world.place(file);
    if path.is_symlink() {
        // The link stays one, and the file at its end is changed. A link can be on the way to the project too.
        let (Ok(end), Ok(root)) = (path.canonicalize(), world.root().canonicalize()) else { return Ok(None) };
        let Ok(below) = end.strip_prefix(root) else {
            crate::aside::tell(&format!(
                "{file}: this link leads out of the project, so what is at its end was not checked"
            ));
            return Ok(None);
        };
        path = world.root().join(below);
    }
    let Ok(there) = fs::metadata(&path) else { return Ok(None) };
    if !there.is_file() {
        return Ok(None);
    }
    let was = fs::read(&path).on(path.display())?;
    let Some(made) = change.of(&was) else { return Ok(None) };
    let Some(original) = store.keep_original(&path, &was, &made)? else {
        crate::aside::tell(&format!(
            "{file}: a check before this one changed this file, and it was not put back since, so it was not checked. The next run \
             puts it back, or says where the store has what it was"
        ));
        return Ok(None);
    };
    // The content that is kept for the way back is the one that comes out here. With any other one nothing is done, or the new one
    // is there all the same, as it could not be taken out again: then the old one is put back at the end like each other.
    let outcome = replace_whole(&store.halves(), &path, &was, &made, None)?;
    outcome.beside.iter().for_each(|beside| tell_beside(world.root(), &path, beside));
    if !outcome.done {
        crate::aside::tell(&format!(
            "{file}: somebody saved this file as the check was about to change it, so it was not checked"
        ));
        forget_original(&original)?;
        return Ok(None);
    }
    Ok(Some(Put { root: world.root().to_owned(), path, was, made, there, original, halves: store.halves() }))
}

/// Changes up to `count` files that only the plug-in's own processes used, one at a time. With each it first asks the plug-in
/// again all that the records rest on: an answer that is another one now, though by its own word nothing below it changed,
/// rests on more than it says. Then it looks if each unit that the engine keeps is what a new run gives. `open` gives the
/// store and the world anew, and `start` a watched plug-in.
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
        made = engine.made().collect();
        Ok(())
    })?;
    let (mut asked, mut before) = (BTreeSet::new(), Answers::new());
    let (world, store) = open()?;
    let root = world.root().to_owned();
    with(world, store, &mut |engine| {
        status(engine, &[])?;
        asked = engine.asked();
        before = engine.anew(&asked)?;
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
    for (file, change) in &changes {
        let (world, store) = open()?;
        let moment = Moment::now(store.tick()?);
        let Some(_put) = put(&world, &store, file, *change)? else { continue };
        report.files.insert((*file).clone());
        let mut unsaid = Vec::new();
        let done = with(world, store, &mut |engine| {
            engine.anew(&asked)?;
            unsaid = engine.unsaid(&before, moment);
            Ok(())
        });
        match done {
            Ok(_) => report.answers += before.len(),
            Err(error) => report.stopped.push(((*file).clone(), *change, error.to_string())),
        }
        let unsaid = unsaid.into_iter().map(|answer| Unsaid { file: (*file).clone(), change: *change, answer });
        report.unsaid.extend(unsaid);
    }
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
            Some(End::Unplaced(unplaced)) => Some(unplaced.to_string()),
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
        Complete::No(missing) if missing.why.contains(UNWAITED) => Some((unit.clone(), missing.why.clone())),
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
