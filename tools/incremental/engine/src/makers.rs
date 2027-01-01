//! Which unit has an output at which path.
//!
//! No two units may make the same thing, so this is asked for each output of each unit, and nearly always nobody else makes
//! anything there. Two looks in a table say that. Only where they do not, the paths are gone through.

use crate::facts::Set;
use crate::world::is_as_parts;
use memchr::memrchr;
use std::borrow::Cow;
use std::collections::BTreeMap;
use std::ffi::OsStr;
use std::os::unix::ffi::OsStrExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;

/// The outputs of all units that are settled.
#[derive(Default)]
pub struct Makers {
    /// The unit that makes what is at each path. The bytes are those of the path as [`Path::components`] gives it, so what is
    /// below it begins with them and a slash.
    of: BTreeMap<Vec<u8>, Rc<str>>,
    /// Each directory above one of these paths, with all above that. One stays where its outputs are forgotten.
    above: Set<Vec<u8>>,
    /// Whether one of these paths was ever above another one. It stays so.
    is_nested: bool,
}

/// The bytes of a path as [`Path::components`] gives it.
fn plain(path: &Path) -> Cow<'_, [u8]> {
    let bytes = path.as_os_str().as_bytes();
    if is_as_parts(bytes) {
        return Cow::Borrowed(bytes);
    }
    Cow::Owned(path.components().collect::<PathBuf>().into_os_string().as_bytes().to_vec())
}

/// The directory of a plain path, as [`Path::parent`] gives it.
pub fn parent(path: &[u8]) -> Option<&[u8]> {
    match memrchr(b'/', path) {
        _ if path.is_empty() || path == b"/" => None,
        Some(0) => Some(b"/"),
        Some(end) => Some(&path[..end]),
        None => Some(b""),
    }
}

impl Makers {
    /// Notes that this unit makes what is at this path.
    pub fn insert(&mut self, path: &Path, unit: &Rc<str>) {
        let path = plain(path);
        self.is_nested |= self.above.contains(&*path);
        let mut rest = &*path;
        while let Some(dir) = parent(rest)
            && !self.above.contains(dir)
        {
            self.is_nested |= self.of.contains_key(dir);
            self.above.insert(dir.to_vec());
            rest = dir;
        }
        self.of.insert(path.into_owned(), unit.clone());
    }

    /// Forgets the outputs of each unit of which this says no.
    pub fn retain(&mut self, mut stays: impl FnMut(&str) -> bool) {
        self.of.retain(|_, unit| stays(unit));
    }

    /// All paths.
    pub fn paths(&self) -> impl Iterator<Item = PathBuf> {
        self.of.keys().map(|path| Path::new(OsStr::from_bytes(path)).to_owned())
    }

    /// Another unit than this one that makes what is at this path, something above it or something below it.
    pub fn other(&self, path: &Path, unit: &str) -> Option<&str> {
        let path = plain(path);
        if self.is_free(&path, unit) {
            return None;
        }
        let other = |(_, one): &(&[u8], &str)| *one != unit;
        let below = self.below(&path).filter(other).min_by_key(|(path, _)| Path::new(OsStr::from_bytes(path)));
        self.above(&path).find(|one| *one != unit).or(below.map(|(_, one)| one))
    }

    /// Whether nobody but this unit makes anything there, as far as the tables say it alone.
    ///
    /// Something below this path would have it in `above`. Something above it would be the directory of this path, or above
    /// that. That directory is in `above`, so all that is above it is in there too, and an output that is in there makes
    /// `is_nested` true.
    fn is_free(&self, path: &[u8], unit: &str) -> bool {
        !self.is_nested
            && !self.above.contains(path)
            && parent(path).is_some_and(|dir| self.above.contains(dir))
            && self.of.get(path).is_none_or(|one| **one == *unit)
    }

    /// Whether an output is at this path or above it.
    pub fn is_in_one(&self, path: &Path) -> bool {
        self.above(&plain(path)).next().is_some()
    }

    /// The units that make what is at this path, something above it or something below it.
    pub fn around(&self, path: &Path) -> Vec<&str> {
        let path = plain(path);
        self.above(&path).chain(self.below(&path).map(|(_, unit)| unit)).collect()
    }

    /// The units that make what is at this path or something above it, and not those that make something below it.
    pub fn at_or_above(&self, path: &Path) -> Vec<&str> {
        self.above(&plain(path)).collect()
    }

    /// Who makes what is at this path, and then each directory above it.
    fn above<'m>(&'m self, path: &[u8]) -> impl Iterator<Item = &'m str> {
        std::iter::successors(Some(path), |path| parent(path)).filter_map(|path| self.of.get(path)).map(|unit| &**unit)
    }

    /// What is below this path, with who makes it.
    fn below(&self, path: &[u8]) -> impl Iterator<Item = (&[u8], &str)> {
        let mut begin = path.to_vec();
        if !path.is_empty() && !path.ends_with(b"/") {
            begin.push(b'/');
        }
        let is_there = self.above.contains(path);
        let from = is_there.then(|| self.of.range(begin.clone()..));
        let below = from.into_iter().flatten().take_while(move |(one, _)| one.starts_with(&begin));
        below.map(|(one, unit)| (&**one, &**unit))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const PATHS: [&str; 8] = ["/", "/a", "/a//b/", "/a/./b/c", "/a/b/c/d", "/a/bc", "/a-b/c", "/a-b/d"];

    /// Each path with its unit, compared by [`Path`] alone.
    #[derive(Clone, Default)]
    struct Slow(BTreeMap<PathBuf, String>);

    impl Slow {
        fn other(&self, path: &Path, unit: &str) -> Option<&str> {
            let above = path.ancestors().filter_map(|path| self.0.get(path));
            let below = self.0.range(path.to_owned()..).take_while(|(one, _)| one.starts_with(path));
            above.chain(below.map(|(_, one)| one)).find(|one| *one != unit).map(String::as_str)
        }

        fn at_or_above(&self, path: &Path) -> Vec<&str> {
            let mut found: Vec<&str> =
                path.ancestors().filter_map(|path| self.0.get(path)).map(String::as_str).collect();
            found.sort_unstable();
            found
        }
    }

    /// Three outputs at each of these paths in each order, of two units, one of which is forgotten or not.
    #[test]
    fn it_finds_who_else_makes_something_there_as_a_look_at_each_path_does() {
        let units: [Rc<str>; 2] = ["u", "v"].map(Rc::from);
        let count = PATHS.len();
        let (mut found, mut free) = (0, 0);
        for number in 0..count.pow(3) * 8 * 2 {
            let (places, rest) = (number % count.pow(3), number / count.pow(3));
            let (of, forgets) = (rest % 8, rest / 8 == 1);
            let (mut makers, mut slow) = (Makers::default(), Slow::default());
            for turn in 0..3 {
                let path = Path::new(PATHS[places / count.pow(turn) % count]);
                let unit = &units[of >> turn & 1];
                makers.insert(path, unit);
                slow.0.insert(path.to_owned(), unit.to_string());
                if turn == 1 && forgets {
                    makers.retain(|unit| unit != "u");
                    slow.0.retain(|_, unit| unit != "u");
                }
            }
            for path in PATHS.map(Path::new) {
                let around = makers.around(path);
                let mut above = makers.at_or_above(path);
                above.sort_unstable();
                assert_eq!(above, slow.at_or_above(path), "{path:?} among {:?}", slow.0);
                for unit in &units {
                    let other = slow.other(path, unit);
                    assert_eq!(makers.other(path, unit), other, "{path:?} for {unit} among {:?}", slow.0);
                    assert_eq!(
                        around.iter().any(|one| *one != &**unit),
                        other.is_some(),
                        "{path:?} among {:?}",
                        slow.0
                    );
                    found += usize::from(other.is_some());
                    free += usize::from(makers.is_free(&plain(path), unit));
                }
            }
        }
        assert!(found > 10_000 && free > 10_000, "{found} {free}");
    }
}
