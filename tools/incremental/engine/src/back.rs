//! What the engine put back in this run, by the files themselves and not by their paths.
//!
//! Which files go where a result is put back is worked out from paths, and a path can lead to a place in a way that nobody
//! thought of. So this knows each file that was put back, whatever leads to it. A unit is said to be restored only while all of
//! its files are the ones that the engine wrote.

use std::collections::BTreeMap;
use std::fs::{self, Metadata};
use std::io;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

/// Which file it is, and what a write to it changes. Of a directory only which one it is: others can write in it.
#[derive(PartialEq, Eq)]
struct Mark {
    file: (u64, u64),
    wrote: Option<(u64, i64, i64)>,
}

impl Mark {
    fn of(there: &Metadata) -> Self {
        let wrote = (there.size(), there.mtime(), there.mtime_nsec());
        Self { file: (there.dev(), there.ino()), wrote: (!there.is_dir()).then_some(wrote) }
    }
}

/// An output that is in its place.
struct One {
    at: PathBuf,
    /// Each file of it with its mark, or nothing where it could not be looked at.
    files: Option<Vec<(PathBuf, Mark)>>,
}

/// What was put back.
#[derive(Default)]
pub struct Back {
    /// Each output of the units that are put back in this round, by the unit and its name. Nobody was told of them yet.
    now: BTreeMap<(String, String), One>,
}

/// This and all that is below it.
fn marks(at: PathBuf, all: &mut Vec<(PathBuf, Mark)>) -> io::Result<()> {
    let there = fs::symlink_metadata(&at)?;
    let below = if there.is_dir() { Some(fs::read_dir(&at)?) } else { None };
    all.push((at, Mark::of(&there)));
    below.into_iter().flatten().try_for_each(|entry| marks(entry?.path(), all))
}

impl Back {
    /// A round begins.
    pub fn begins(&mut self) {
        self.now.clear();
    }

    /// Notes that this output of a unit that is put back is in its place now.
    pub fn note(&mut self, unit: &str, output: &str, at: &Path) {
        let mut files = Vec::new();
        let files = marks(at.to_owned(), &mut files).is_ok().then_some(files);
        let one = One { at: at.to_owned(), files };
        self.now.insert((unit.to_owned(), output.to_owned()), one);
    }

    /// Each unit of this round of which a file is gone or another one than was put back, with the output and the path of the
    /// first one. This looks at each of them anew.
    pub fn changed(&self) -> BTreeMap<String, (String, PathBuf)> {
        let mut changed = BTreeMap::new();
        for ((unit, output), one) in &self.now {
            let is_other = |(path, mark): &&(PathBuf, Mark)| {
                !fs::symlink_metadata(path).is_ok_and(|there| Mark::of(&there) == *mark)
            };
            let other = match &one.files {
                Some(files) => files.iter().find(is_other).map(|(path, _)| path),
                None => Some(&one.at),
            };
            if let Some(path) = other {
                changed.entry(unit.clone()).or_insert_with(|| (output.clone(), path.clone()));
            }
        }
        changed
    }
}
