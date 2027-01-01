//! The files of the toolchain. A toolchain of which a file is not the one that its manifest lists is another toolchain, whose
//! name says which file has which bytes. While a build runs, this looks whether a file was written: what ended since the last
//! look may come from another Lean.

use crate::graph::side_by_side;
use crate::project::sha256;
use incremental::world::copy;
use incremental::{Error, On, Result};
use std::collections::HashMap;
use std::fmt::Write as _;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::OnceLock;
use std::time::{Duration, SystemTime};

/// The manifest of a toolchain, and the first line of one that this version can read.
const MANIFEST: (&str, &str) = ("lib/lean/compiler-digest.manifest", "lean-compiler-digest-manifest 1");

/// The list that Lean writes when it compared all files with the manifest, and its first line.
const VERIFIED: (&str, &str) = ("lib/lean/compiler-digest.verified", "lean-compiler-digest-verified 2");

/// The first line of the list that this keeps of the files that were written since. The last one is the digest of all before it.
const OWN: &str = "leanplug toolchain 2";

/// The endings of the files in which Lean and this program look for what a module of the toolchain has.
const PARTS: [&str; 6] = [".olean", ".olean.server", ".olean.private", ".ir", ".ir.sig", ".qcontrib"];

/// A file's device, inode and size, and when its bytes and its state changed, each in seconds and nanoseconds.
pub(crate) type Stamp = [i64; 7];

/// The files of a toolchain with the stamps that they had when the run began.
#[derive(Default)]
pub struct Files {
    root: PathBuf,
    of: Vec<(PathBuf, Stamp)>,
    /// Those that are not as the manifest says, from the root, each with the digest of its bytes, or none where it is not there.
    changed: Vec<(String, Option<String>)>,
    /// One that a look found to be written.
    written: OnceLock<PathBuf>,
}

impl Files {
    /// The files of the toolchain at `root`. `verified` is Lean's list of them (`Lean.Toolchain.verifiedLines`), after the first
    /// line a line for each file with its stamp and its path from `root`, where each has the stamp that it had then. Without
    /// it, this reads each file with another stamp, once for each time that it is written: it keeps their stamps below `cache`.
    pub fn find(root: &Path, verified: Option<&str>, cache: &Path) -> Result<Self> {
        let (of, changed) = match verified {
            Some(list) => {
                let damaged = || Error::new("the list of the toolchain's files is not one that this version can read");
                let of = stamped(list, VERIFIED.1).filter(|of| !of.is_empty()).ok_or_else(damaged)?;
                (of.into_iter().map(|(stamp, _, path)| (root.join(path), stamp)).collect(), Vec::new())
            }
            None => compare(root, cache)?,
        };
        Ok(Self { root: root.to_owned(), of, changed, written: OnceLock::new() })
    }

    /// The files that are not as the manifest says, each on a line with what it has now, if there are any.
    pub fn changes(&self) -> Option<String> {
        let line =
            |(path, digest): &(String, Option<String>)| format!("{path}\t{}\n", digest.as_deref().unwrap_or("gone"));
        (!self.changed.is_empty()).then(|| self.changed.iter().map(line).collect())
    }

    /// The digest of all that the toolchain has, where that of its manifest is `listed`.
    pub fn name(&self, listed: String) -> String {
        match self.changes() {
            Some(changes) => sha256(format!("{listed}\n{changes}").as_bytes()),
            None => listed,
        }
    }

    /// The files that are not as the manifest says.
    pub fn changed(&self) -> impl ExactSizeIterator<Item = PathBuf> + '_ {
        self.changed.iter().map(|(path, _)| self.root.join(path))
    }

    /// Whether one of these is a part of a module. The record beside it can then be the one from before, so nobody knows what
    /// the modules of this toolchain give to others.
    pub fn has_changed_module(&self) -> bool {
        let is_part = |path: &str| path.starts_with("lib/lean/") && PARTS.iter().any(|part| path.ends_with(part));
        self.changed.iter().any(|(path, _)| is_part(path))
    }

    /// Looks whether a file was written since the run began, and gives one that was. A file that was written stays written,
    /// though it is as before now: what ended meanwhile may come from the other bytes.
    pub fn written(&self) -> Option<&Path> {
        if self.written.get().is_none() {
            let is_other = side_by_side(self.of.len(), |at| stamp_of(&self.of[at].0).unwrap_or(GONE) != self.of[at].1);
            if let Some(at) = is_other.iter().position(|is_other| *is_other) {
                return Some(self.written.get_or_init(|| self.of[at].0.clone()));
            }
        }
        self.written.get().map(PathBuf::as_path)
    }
}

/// The stamp of a file that is not there.
const GONE: Stamp = [0; 7];

/// What each line of a list says after the first one, which has to be `first`: a stamp, a digest if there is one, and a path.
fn stamped<'t>(list: &'t str, first: &str) -> Option<Vec<(Stamp, Option<&'t str>, &'t str)>> {
    let lines = list.strip_prefix(first)?.strip_prefix('\n')?.lines();
    let of = lines.map(|line| {
        let mut fields = line.split('\t');
        let stamp = stamp_from(&mut fields)?;
        let (path, digest) = (fields.next()?, fields.next());
        Some((stamp, digest, path))
    });
    of.collect()
}

/// The lines of a list that this kept, if its last one is the digest of them. One that was cut or changed has no such line.
fn whole(list: &str) -> Option<&str> {
    let (before, last) = list.split_at(list.strip_suffix('\n')?.rfind('\n')? + 1);
    (last.trim_end() == sha256(before.as_bytes())).then_some(before)
}

/// The stamp of each file of the manifest, and which files are not as it says.
#[allow(clippy::type_complexity)]
fn compare(root: &Path, cache: &Path) -> Result<(Vec<(PathBuf, Stamp)>, Vec<(String, Option<String>)>)> {
    let place = root.join(MANIFEST.0);
    let text = std::fs::read_to_string(&place).on(place.display())?;
    let damaged = || Error::new(format!("{}: this is no manifest that this version can read", place.display()));
    let lines = text.strip_prefix(MANIFEST.1).and_then(|rest| rest.strip_prefix('\n')).ok_or_else(damaged)?.lines();
    // After the version and the digest: a digest that does not count here, that of the bytes, and the path.
    let listed: Option<Vec<(&str, &str)>> =
        lines.skip(2).map(|line| line.split_once('\t')?.1.split_once('\t')).collect();
    let listed = listed.filter(|listed| !listed.is_empty()).ok_or_else(damaged)?;
    // What is known of the bytes of each file, by its path and stamp.
    let mut known: HashMap<(&str, Stamp), &str> = HashMap::new();
    let verified = std::fs::read_to_string(root.join(VERIFIED.0)).unwrap_or_default();
    if let Some(of) = stamped(&verified, VERIFIED.1)
        && of.first().is_some_and(|(_, digest, path)| *path == MANIFEST.0 && *digest == Some(&*sha256(text.as_bytes())))
    {
        let of: HashMap<&str, Stamp> = of.into_iter().map(|(stamp, _, path)| (path, stamp)).collect();
        known.extend(listed.iter().filter_map(|(digest, path)| Some(((*path, *of.get(path)?), *digest))));
    }
    let real = root.canonicalize().on(root.display())?;
    let own_place = cache.join("toolchain").join(sha256(real.as_os_str().as_encoded_bytes()));
    let own = std::fs::read_to_string(&own_place).unwrap_or_default();
    let own = whole(&own).and_then(|own| stamped(own, OWN)).unwrap_or_default().into_iter();
    let own: HashMap<_, _> = own.filter_map(|(stamp, digest, path)| Some(((path, stamp), digest?))).collect();
    known.extend(&own);

    let began = SystemTime::now();
    let found = side_by_side(listed.len(), |at| -> Result<(Stamp, Option<String>, bool)> {
        let (_, path) = listed[at];
        let file = root.join(path);
        let Some(stamp) = stamp_of(&file) else { return Ok((GONE, None, false)) };
        match known.get(&(path, stamp)) {
            Some(digest) => Ok((stamp, Some((*digest).to_owned()), false)),
            None => Ok((stamp, Some(copy(&file, None).on(file.display())?), true)),
        }
    });
    let found = found.into_iter().collect::<Result<Vec<_>>>()?;
    if found.iter().any(|(.., is_new)| *is_new) {
        // A file that was written a moment ago can be written again without another time. It is read again the next time.
        let latest =
            began.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default().saturating_sub(Duration::from_secs(1));
        let mut text = format!("{OWN}\n");
        for ((stamp, digest, is_new), (_, path)) in found.iter().zip(&listed) {
            let is_own = *is_new || own.contains_key(&(*path, *stamp));
            if let (true, Some(digest)) = (is_own && stamp[5].cast_unsigned() < latest.as_secs(), digest) {
                let [device, inode, size, changed, nanos, state, more] = stamp;
                let _ = writeln!(
                    text,
                    "{device}\t{inode}\t{size}\t{changed}.{nanos:09}\t{state}.{more:09}\t{path}\t{digest}"
                );
            }
        }
        let digest = sha256(text.as_bytes());
        let _ = writeln!(text, "{digest}");
        let half = own_place.with_extension(std::process::id().to_string());
        std::fs::create_dir_all(cache.join("toolchain")).on(cache.display())?;
        std::fs::write(&half, text).on(half.display())?;
        std::fs::rename(&half, &own_place).on(own_place.display())?;
    }
    let is_other = |((_, digest, _), (listed, path)): (&(Stamp, Option<String>, bool), &(&str, &str))| {
        (digest.as_deref() != Some(*listed)).then(|| ((*path).to_owned(), digest.clone()))
    };
    let changed = found.iter().zip(&listed).filter_map(is_other).collect();
    let of = found.iter().zip(&listed).map(|((stamp, ..), (_, path))| (root.join(path), *stamp)).collect();
    Ok((of, changed))
}

pub(crate) fn stamp_of(path: &Path) -> Option<Stamp> {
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
    fn a_changed_file_makes_another_toolchain() {
        let base = std::env::temp_dir().join(format!("leanplug-changed-{}", std::process::id()));
        let (root, cache) = (base.join("toolchain"), base.join("cache"));
        std::fs::create_dir_all(root.join("lib/lean")).unwrap();
        let mut manifest = format!("{}\nleanc\t1\ndigest\t2\n", MANIFEST.1);
        for name in ["lean", "lib/lean/Init.olean"] {
            std::fs::write(root.join(name), name).unwrap();
            let _ = writeln!(manifest, "0\t{}\t{name}", sha256(name.as_bytes()));
        }
        std::fs::write(root.join(MANIFEST.0), &manifest).unwrap();
        let find = || Files::find(&root, None, &cache).unwrap();
        let settled = || std::thread::sleep(Duration::from_millis(2100));
        settled();
        let as_listed = find();
        assert_eq!((as_listed.changes(), as_listed.name("a".to_owned())), (None, "a".to_owned()));
        // The second time it believes the stamps of a whole list, and reads each file where the list is not whole.
        let own = cache.join("toolchain").join(sha256(root.canonicalize().unwrap().as_os_str().as_encoded_bytes()));
        let list = std::fs::read_to_string(&own).unwrap();
        assert_eq!(list.lines().count(), 4, "{list}");
        let other = list.replace(&sha256(b"lean"), "another");
        let lines = other.rsplitn(3, '\n').last().unwrap().to_owned() + "\n";
        std::fs::write(&own, format!("{lines}{}\n", sha256(lines.as_bytes()))).unwrap();
        assert_eq!(find().changes().unwrap(), "lean\tanother\n");
        for damaged in (0..list.len()).map(|end| &list[..end]).chain([&*other, &*lines, &*"\0".repeat(list.len())]) {
            std::fs::write(&own, damaged).unwrap();
            assert_eq!(find().changes(), None, "{damaged}");
            assert_eq!(std::fs::read_to_string(&own).unwrap(), list, "{damaged}");
        }
        std::fs::write(root.join("lean"), "Lean").unwrap();
        assert_eq!(as_listed.written(), Some(&*root.join("lean")));
        let changed = find();
        assert_eq!(changed.changes().unwrap(), format!("lean\t{}\n", sha256(b"Lean")));
        assert!(changed.name("a".to_owned()) != "a" && !changed.has_changed_module() && changed.written().is_none());
        std::fs::remove_file(root.join("lib/lean/Init.olean")).unwrap();
        let gone = find();
        assert!(gone.changes().unwrap().ends_with("lib/lean/Init.olean\tgone\n") && gone.has_changed_module());
        std::fs::write(root.join("lib/lean/Init.olean"), "lib/lean/Init.olean").unwrap();
        std::fs::write(root.join("lean"), "lean").unwrap();
        assert_eq!(find().changes(), None);
        // Without a manifest nobody can say which toolchain it is.
        std::fs::remove_file(root.join(MANIFEST.0)).unwrap();
        assert!(Files::find(&root, None, &cache).is_err());
        std::fs::remove_dir_all(&base).unwrap();
    }

    #[test]
    fn a_file_that_is_written_is_found_and_stays_written() {
        let root = std::env::temp_dir().join(format!("leanplug-files-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let read = |list: &str| Files::find(&root, Some(list), &root);
        for name in ["lean", "Init.olean"] {
            std::fs::write(root.join(name), "as it came").unwrap();
        }
        let list = format!("{}\n{}{}", VERIFIED.1, line(&root, "lean"), line(&root, "Init.olean"));
        let files = read(&list).unwrap();
        assert_eq!(files.written(), None);
        // Other bytes of the same length: the times alone tell.
        std::thread::sleep(std::time::Duration::from_millis(20));
        std::fs::write(root.join("Init.olean"), "as it was!").unwrap();
        assert_eq!(files.written(), Some(&*root.join("Init.olean")));
        // It stays written.
        std::fs::remove_dir_all(&root).unwrap();
        assert_eq!(files.written(), Some(&*root.join("Init.olean")));
        assert_eq!(read(&list).unwrap().written(), Some(&*root.join("lean")));
        for damaged in ["", VERIFIED.1, &format!("{}\n", VERIFIED.1), &list.replace('.', ",")] {
            assert!(read(damaged).is_err(), "{damaged}");
        }
    }
}
