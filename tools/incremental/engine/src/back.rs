//! What the engine put back in this run, by the files themselves and not by their paths.
//!
//! Which files go where a result is put back is worked out from paths, and a path can lead to a place in a way that nobody
//! thought of. So this knows each file that was put back, whatever leads to it. A unit is said to be restored only while all of
//! its files are the ones that the engine wrote.

use crate::world::Stamp;
use std::collections::BTreeMap;
use std::fs;
use std::io;
use std::path::{Path, PathBuf};

fn is_dir(stamp: &Stamp) -> bool {
    stamp.mode & 0o170_000 == 0o040_000
}

/// Whether what is there with the stamp `now` is what the store put with the stamp `put`: the same stamp, with the time of a
/// change, which nobody can set back, or one to which only the store moved it since. Of a directory only which one it is: others
/// can write in it.
fn holds(put: &Stamp, now: &Stamp, is_ours: &impl Fn(&Stamp, &Stamp) -> bool) -> bool {
    if is_dir(put) { put.file == now.file } else { put == now || is_ours(put, now) }
}

/// This and all that is below it, as it is now.
fn looks(at: PathBuf, all: &mut Vec<(PathBuf, Stamp)>) -> io::Result<()> {
    let there = fs::symlink_metadata(&at)?;
    let below = if there.is_dir() { Some(fs::read_dir(&at)?) } else { None };
    all.push((at, Stamp::of(&there)));
    below.into_iter().flatten().try_for_each(|entry| looks(entry?.path(), all))
}

/// Each unit of which an output is not as it was put back, with the first such output and the path.
pub type Changed = BTreeMap<String, (String, PathBuf)>;

/// An output that is in its place.
struct One {
    at: PathBuf,
    /// Each file of it with the stamp that a write of the store left, or nothing where it has none.
    files: Option<Vec<(PathBuf, Stamp)>>,
}

/// What was put back.
#[derive(Default)]
pub struct Back {
    /// Each output of the units that are put back in this round, by the unit and its name. Nobody was told of them yet.
    now: BTreeMap<(String, String), One>,
}

impl Back {
    /// A round begins.
    pub fn begins(&mut self) {
        self.now.clear();
    }

    /// Notes that this output of a unit that is put back is in its place now. `put` is what the store put for it, and `wrote` the
    /// stamps that each write of the store for the unit left, each taken right after that write
    /// ([`crate::store::Store::stamps_put`]). One output can lie in another one, or at its place by another path, so what is
    /// there now can be what the store wrote for another output of the unit. A look from now says only what is there now, and
    /// somebody can have written since the store did: so each file that is there now holds only where it has one of those
    /// stamps, and each one that the store put for this output is still there.
    pub fn note(&mut self, unit: &str, output: &str, at: &Path, put: Option<Vec<(PathBuf, Stamp)>>, wrote: &[Stamp]) {
        let is_written =
            |now: &Stamp| wrote.iter().any(|put| if is_dir(put) { put.file == now.file } else { put == now });
        let files = put.and_then(|put| {
            let mut now = Vec::new();
            looks(at.to_owned(), &mut now).ok()?;
            let is_there = put.iter().all(|(path, _)| now.iter().any(|(there, _)| there == path));
            (is_there && now.iter().all(|(_, stamp)| is_written(stamp))).then_some(now)
        });
        let one = One { at: at.to_owned(), files };
        self.now.insert((unit.to_owned(), output.to_owned()), one);
    }

    /// The same for a file at a place of its own, where nothing was before, with the stamp that the store left on it: nothing where
    /// somebody had changed it by then.
    pub fn note_filled(&mut self, unit: &str, output: &str, at: &Path, put: Option<Stamp>) {
        let one = One { at: at.to_owned(), files: put.map(|stamp| vec![(at.to_owned(), stamp)]) };
        self.now.insert((unit.to_owned(), output.to_owned()), one);
    }

    /// Each unit of this round of which a file is gone or another one than was put back, with the output and the path of the
    /// first one. This looks at each of them anew, and gives each file that is the one that was put back, and no directory, with
    /// the stamp that this look found. `is_ours` says whether the store itself moved a file from one stamp to the other since, as a
    /// name of the same object for another output moves its time of a change ([`crate::world::World::is_ours`]).
    pub fn changed(&self, is_ours: impl Fn(&Stamp, &Stamp) -> bool) -> (Changed, Vec<(PathBuf, Stamp)>) {
        let (mut changed, mut found) = (Changed::new(), Vec::new());
        for ((unit, output), one) in &self.now {
            let mut is_other = |(path, put): &&(PathBuf, Stamp)| {
                let now = fs::symlink_metadata(path).ok().map(|there| Stamp::of(&there));
                let now = now.filter(|now| holds(put, now, &is_ours));
                found.extend(now.filter(|now| !is_dir(now)).map(|now| (path.clone(), now)));
                now.is_none()
            };
            let other = match &one.files {
                Some(files) => files.iter().find(&mut is_other).map(|(path, _)| path),
                None => Some(&one.at),
            };
            if let Some(path) = other {
                changed.entry(unit.clone()).or_insert_with(|| (output.clone(), path.clone()));
            }
        }
        (changed, found)
    }
}
