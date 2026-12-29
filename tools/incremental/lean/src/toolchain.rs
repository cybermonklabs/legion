//! The files of the toolchain. When a run begins they are the ones that its manifest lists, or `lakeside` says that they are not.
//! From then on this looks whether one was written: what ended after that may come from another Lean.

use incremental::{Error, Result};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::time::Instant;

/// The first line of the list, which names its format.
const FORMAT: &str = "lean-compiler-digest-verified 2";

/// A file's device, inode and size, and when its bytes and its state changed, each in seconds and nanoseconds.
type Stamp = [i64; 7];

/// The files of a toolchain with the stamps that they had when the run began.
pub struct Files {
    of: Vec<(PathBuf, Stamp)>,
    last: Mutex<Look>,
}

#[derive(Default)]
struct Look {
    began: Option<Instant>,
    /// A file that was written before it.
    written: Option<PathBuf>,
}

impl Files {
    /// Reads the list that Lean writes when it compared all files with the manifest (`Lean.Toolchain.verifiedLines`): after the
    /// format a line for each file, with its stamp and its path from `root`.
    pub fn read(root: &Path, list: &str) -> Result<Self> {
        let damaged = || Error::new("the list of the toolchain's files is not one that this version can read");
        let lines = list.strip_prefix(FORMAT).and_then(|rest| rest.strip_prefix('\n')).ok_or_else(damaged)?;
        let of = lines.lines().map(|line| {
            let mut fields = line.split('\t');
            let stamp = stamp_from(&mut fields)?;
            Some((root.join(fields.next()?), stamp))
        });
        let of: Vec<_> = of.collect::<Option<_>>().filter(|of: &Vec<_>| !of.is_empty()).ok_or_else(damaged)?;
        Ok(Self { of, last: Mutex::default() })
    }

    /// Why nothing that ended before this call may be kept, where a file was written since the run began. Those who ask while
    /// another one looks share the next look.
    pub fn written(&self) -> Option<String> {
        let asked = Instant::now();
        let mut last = self.last.lock().unwrap_or_else(PoisonError::into_inner);
        if last.written.is_none() && last.began.is_none_or(|began| began < asked) {
            last.began = Some(Instant::now());
            let written = self.of.iter().find(|(path, stamp)| stamp_of(path) != Some(*stamp));
            last.written = written.map(|(path, _)| path.clone());
        }
        let file = last.written.as_ref()?.display();
        Some(format!("{file} of the toolchain was written since this build began, so another Lean may have made this"))
    }
}

fn stamp_of(path: &Path) -> Option<Stamp> {
    let is = std::fs::metadata(path).ok()?;
    let [device, inode, size] = [is.dev(), is.ino(), is.size()].map(u64::cast_signed);
    Some([device, inode, size, is.mtime(), is.mtime_nsec(), is.ctime(), is.ctime_nsec()])
}

fn stamp_from<'t>(fields: &mut impl Iterator<Item = &'t str>) -> Option<Stamp> {
    let mut stamp = [0; 7];
    for one in &mut stamp[..3] {
        *one = fields.next()?.parse::<u64>().ok()?.cast_signed();
    }
    for [at, more] in stamp[3..].as_chunks_mut::<2>().0 {
        let (seconds, nanos) = fields.next()?.split_once('.')?;
        (*at, *more) = (seconds.parse().ok()?, nanos.parse().ok().filter(|_| nanos.len() == 9)?);
    }
    Some(stamp)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn line(root: &Path, name: &str) -> String {
        let [device, inode, size, changed, nanos, state, more] = stamp_of(&root.join(name)).unwrap();
        format!("{device}\t{inode}\t{size}\t{changed}.{nanos:09}\t{state}.{more:09}\t{name}\n")
    }

    #[test]
    fn a_file_that_is_written_is_found_by_whoever_ends_after_it() {
        let root = std::env::temp_dir().join(format!("leanplug-files-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        for name in ["lean", "Init.olean"] {
            std::fs::write(root.join(name), "as it came").unwrap();
        }
        let list = format!("{FORMAT}\n{}{}", line(&root, "lean"), line(&root, "Init.olean"));
        let files = Files::read(&root, &list).unwrap();
        assert_eq!(files.written(), None);
        // Other bytes of the same length: the times alone tell.
        std::thread::sleep(std::time::Duration::from_millis(20));
        std::fs::write(root.join("Init.olean"), "as it was!").unwrap();
        assert!(files.written().unwrap().contains("Init.olean"));
        // It stays found: what ended meanwhile may have read the other bytes.
        std::fs::remove_dir_all(&root).unwrap();
        assert!(files.written().unwrap().contains("Init.olean"));
        assert!(Files::read(&root, &list).unwrap().written().unwrap().contains("lean"));
        assert!(Files::read(&root, "").is_err());
        assert!(Files::read(&root, &format!("{FORMAT}\n")).is_err());
        assert!(Files::read(&root, &list.replace('.', ",")).is_err());
    }
}
