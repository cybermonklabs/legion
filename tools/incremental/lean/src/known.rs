//! What a build on a build service knows of the results that its compiles and native steps are handed.
//!
//! Such a result is the one that the engine holds of a unit ([`incremental::store::Record`]), or that the service just made. What runs
//! there is handed the digests that this result names, never those of what lies at a file's place: another build can put a file of
//! another result there at any time, and take one away. Which files stayed on the service is a text of the result itself
//! ([`crate::compile::THERE`]), so it lies at no place. What goes to the service by its path is the store's copy, and the store says
//! how large a file is ([`Known::file`]).
//!
//! What a record says of such a file comes from here too ([`Known::stayed_text_of`]): the bytes that a run gets and the name that its record
//! has for them are of one result. Where the store lost an object, what lies at the file's place stands in for it only where its
//! bytes have the digest that the record names.

use incremental::message::Kept;
use incremental::store::Record;
use incremental::world::{Kind, kind_of};
use incremental::{Error, Result};
use sha2::{Digest as _, Sha256};
use std::collections::HashMap;
use std::io::Read as _;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, OnceLock, PoisonError};

/// The results that the compiles and steps of one build on the build service are handed, by their unit.
#[derive(Default)]
pub(crate) struct Known {
    results: Mutex<HashMap<String, Arc<Outputs>>>,
    /// The directories of the store's objects, in the order in which the store reads them.
    objects: OnceLock<Vec<PathBuf>>,
}

/// The files of one result.
#[derive(Default)]
struct Outputs {
    /// Those that lie here, by their part.
    parts: HashMap<String, Of>,
    /// Which ones stayed on the service, if any did.
    stayed: Option<Stayed>,
}

/// Which files of a result stayed on the service.
struct Stayed {
    /// As the record has it: a line for each, with its part and its digest there.
    text: String,
    /// The same by the part.
    lines: HashMap<String, String>,
}

impl Stayed {
    fn of(text: String) -> Self {
        let lines = lines_of(&text).map(|(part, digest)| (part.to_owned(), digest.to_owned())).collect();
        Self { text, lines }
    }
}

/// The text that says which files stayed on the service, each by its part with its digest there, in this order.
pub(crate) fn stayed_text<'n>(lines: impl IntoIterator<Item = (&'n str, &'n str)>) -> String {
    lines.into_iter().map(|(part, digest)| format!("{part}\t{digest}\n")).collect()
}

/// What such a text says: the part of each file, and its digest as the service names it.
fn lines_of(text: &str) -> impl Iterator<Item = (&str, &str)> {
    text.lines().filter_map(|line| line.split_once('\t'))
}

enum Of {
    /// What the engine's record says of the file: its content, as the store names it.
    Content(String),
    /// What the service said when it made the file in this build: its digest there, with the size.
    Made(String),
}

/// Where a file's digest comes from, and so which question of a record it answers.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum From {
    /// It lies here, and the record of its module names it.
    Stored,
    /// It stayed on the service, and the record says so.
    Stayed,
    /// The service made it in this build.
    Made,
}

impl Known {
    /// The store whose objects these directories have.
    pub(crate) fn read_from(&self, objects: Vec<PathBuf>) {
        let _ = self.objects.set(objects);
    }

    fn of(&self, unit: &str) -> Option<Arc<Outputs>> {
        self.results.lock().unwrap_or_else(PoisonError::into_inner).get(unit).cloned()
    }

    /// The result that the engine keeps or puts back for this unit, as `record` says. Without a record the unit is not known.
    pub(crate) fn result(&self, unit: &str, record: Option<&Record>) {
        let mut results = self.results.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(record) = record else {
            results.remove(unit);
            return;
        };
        let mut outputs = Outputs::default();
        for (part, kept) in &record.outputs {
            match kept {
                Kept::Path(_, content) => drop(outputs.parts.insert(part.clone(), Of::Content(content.clone()))),
                Kept::Text(text) if part == crate::compile::THERE => outputs.stayed = Some(Stayed::of(text.clone())),
                Kept::Text(_) => {}
            }
        }
        results.insert(unit.to_owned(), Arc::new(outputs));
    }

    /// The result that the service made in this build for this unit: the digest of each of its parts, and the text that says which
    /// ones stayed there, where some did.
    pub(crate) fn made(&self, unit: &str, parts: impl IntoIterator<Item = (String, String)>, stayed: Option<String>) {
        let parts = parts.into_iter().map(|(part, digest)| (part, Of::Made(digest))).collect();
        let outputs = Outputs { parts, stayed: stayed.map(Stayed::of) };
        self.results.lock().unwrap_or_else(PoisonError::into_inner).insert(unit.to_owned(), Arc::new(outputs));
    }

    /// The text of this unit's result that says which of its files stayed on the service, as its record has it. None where none did,
    /// or the build knows no result of it.
    pub(crate) fn stayed_text_of(&self, unit: &str) -> Option<String> {
        self.of(unit)?.stayed.as_ref().map(|stayed| stayed.text.clone())
    }

    /// The files of this unit's result that stayed on the service, each by its part with its digest there. An error where the build
    /// knows no result of it.
    pub(crate) fn stayed(&self, unit: &str) -> Result<Vec<(String, String)>> {
        let result = self.of(unit).ok_or_else(|| Error::new(format!("this build knows no result of {unit}")))?;
        let text = result.stayed.as_ref().map_or("", |stayed| &stayed.text);
        Ok(lines_of(text).map(|(part, digest)| (part.to_owned(), digest.to_owned())).collect())
    }

    /// The digest of the part `part` of this unit's result, as the service names it, and where it comes from. `file` is where the part
    /// lies here: it is read only where the store lost its object ([`Known::size`]). An error where the build knows no result of the
    /// unit, the result has no such part, or nobody has its bytes any more.
    pub(crate) fn digest(&self, unit: &str, part: &str, file: &Path) -> Result<(String, From)> {
        let none = || Error::new(format!("{} is of no result of {unit} that this build knows", file.display()));
        let result = self.of(unit).ok_or_else(none)?;
        match result.parts.get(part) {
            Some(Of::Made(digest)) => return Ok((digest.clone(), From::Made)),
            Some(Of::Content(content)) => {
                let bare =
                    bare(content).ok_or_else(|| Error::new(format!("{} is no file in its result", file.display())))?;
                let gone = || Error::new(format!("the store has no {} of its result", file.display()));
                let size = self.size(bare, file).ok_or_else(gone)?;
                return Ok((format!("{bare}/{size}"), From::Stored));
            }
            None => {}
        }
        let stayed = result.stayed.as_ref().and_then(|stayed| stayed.lines.get(part));
        stayed.map(|digest| (digest.clone(), From::Stayed)).ok_or_else(none)
    }

    /// The store's object with this digest as the service names it (`<SHA-256>/<size>`): the bytes of a file of a result, in a
    /// place where no other build writes, to send by its path. None where the store has no such object. Its bytes are read only
    /// where `is_read`, which is for a file that has to go: the client sends none whose bytes are not those of the digest.
    pub(crate) fn file(&self, digest: &str, is_read: bool) -> Option<PathBuf> {
        let (bare, size) = digest.split_once('/')?;
        let is_it = |object: &PathBuf| {
            std::fs::metadata(object).is_ok_and(|meta| meta.is_file() && meta.len().to_string() == size)
                && (!is_read || size_of(object, bare).is_some())
        };
        self.objects_of(bare).find(is_it)
    }

    /// Where the store can have an object with this SHA-256.
    fn objects_of(&self, bare: &str) -> impl Iterator<Item = PathBuf> {
        self.objects.get().map(Vec::as_slice).unwrap_or_default().iter().map(move |dir| dir.join(bare))
    }

    /// The size of the file of a result with this SHA-256, whose place is `file`. The store's object says it, where no other build
    /// writes, with the file at the place as its witness: where the two have one size nothing is read. Else one of them is
    /// gone, damaged or of another result, and the first one whose bytes have the digest says it.
    fn size(&self, bare: &str, file: &Path) -> Option<u64> {
        let length =
            |path: &Path| std::fs::metadata(path).ok().filter(std::fs::Metadata::is_file).map(|meta| meta.len());
        let stored = self.objects_of(bare).find_map(|object| length(&object));
        if stored.is_some() && stored == length(file) {
            return stored;
        }
        self.objects_of(bare).chain([file.to_owned()]).find_map(|path| size_of(&path, bare))
    }
}

/// The SHA-256 of a file's bytes, where this content is a file.
fn bare(content: &str) -> Option<&str> {
    match kind_of(content) {
        (Kind::File | Kind::Program, bare) => Some(bare),
        _ => None,
    }
}

/// The size of a file, where its bytes have this SHA-256.
fn size_of(file: &Path, bare: &str) -> Option<u64> {
    let mut file = std::fs::File::open(file).ok()?;
    let (mut hash, mut size, mut part) = (Sha256::new(), 0, vec![0; 1 << 16]);
    loop {
        match file.read(&mut part).ok()? {
            0 => {
                let found: String = hash.finalize().iter().map(|byte| format!("{byte:02x}")).collect();
                return (found == bare).then_some(size);
            }
            count => {
                hash.update(&part[..count]);
                size += count as u64;
            }
        }
    }
}
