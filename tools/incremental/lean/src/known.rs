//! The results that a build knows of the units that it reads on the build service: of each file, the digest as the service names
//! it (`<SHA-256>/<size>`), from the result that the engine holds for the unit, or that the service made in this build. A compile
//! or a native step there is handed these digests, never those of what lies at a file's place: another build can put a file or a
//! note of another result there at any time, and take one away. A note ([`crate::compile::THERE`]) is read from the store, by the
//! digest that the record names for it, and so is the size of a file, and what goes to the service by its path ([`Known::file`]).

use incremental::message::Kept;
use incremental::store::Record;
use incremental::world::{Kind, kind_of};
use incremental::{Error, Result};
use sha2::{Digest as _, Sha256};
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, OnceLock, PoisonError};

/// What is known of the result of each unit, by the file of its note, with the notes read from the store.
#[derive(Default)]
pub(crate) struct Known {
    results: Mutex<HashMap<PathBuf, Arc<Outputs>>>,
    notes: Mutex<HashMap<String, Arc<HashMap<String, String>>>>,
    /// The directories of the store's objects, in the order in which the store reads them.
    objects: OnceLock<Vec<PathBuf>>,
}

/// The files of one result, by their part.
#[derive(Default)]
struct Outputs {
    parts: HashMap<String, Of>,
}

enum Of {
    /// The digest that the service gave for the file, where its run there made it in this build.
    Made(String),
    /// The content of the file as the engine's record names it ([`Kept::Path`]).
    Content(String),
}

/// Where a digest comes from.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum From {
    /// What the service said, where it made the file in this build.
    Made,
    /// The record, with the size of the store's object of that content.
    Stored,
    /// The result's note, as the store holds it.
    Note,
}

impl Known {
    /// Where the store keeps its objects ([`incremental::store::Store::objects`]).
    pub(crate) fn read_from(&self, objects: Vec<PathBuf>) {
        let _ = self.objects.set(objects);
    }

    /// The result that the engine keeps or puts back for a unit whose note is `note`, as `record` says. Without a record the unit
    /// is not known.
    pub(crate) fn result(&self, note: &Path, record: Option<&Record>) {
        let mut results = self.results.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(record) = record else {
            results.remove(note);
            return;
        };
        let parts = record.outputs.iter().filter_map(|(part, kept)| match kept {
            Kept::Path(_, content) => Some((part.clone(), Of::Content(content.clone()))),
            Kept::Text(_) => None,
        });
        results.insert(note.to_owned(), Arc::new(Outputs { parts: parts.collect() }));
    }

    /// The result that the service made in this build for a unit whose note is `note`: the digest of each of its parts, and
    /// whether it has a note.
    pub(crate) fn made(&self, note: &Path, parts: impl IntoIterator<Item = (String, String)>, has_note: bool) {
        let note_part = has_note.then(|| (crate::compile::THERE.to_owned(), Of::Made(String::new())));
        let parts = parts.into_iter().map(|(part, digest)| (part, Of::Made(digest))).chain(note_part).collect();
        let mut results = self.results.lock().unwrap_or_else(PoisonError::into_inner);
        results.insert(note.to_owned(), Arc::new(Outputs { parts }));
    }

    /// Whether the result of the unit whose note is `note` has a note.
    pub(crate) fn has_note(&self, note: &Path) -> bool {
        let results = self.results.lock().unwrap_or_else(PoisonError::into_inner);
        results.get(note).is_some_and(|result| result.parts.contains_key(crate::compile::THERE))
    }

    /// The digest of the part `part` of the result of the unit whose note is `note`, as the service names it, and where it comes
    /// from. `file` is where the part lies here, for the words of an error: nothing is read there. An error where the build knows no
    /// such result, the result has no such part, or the store has no object of it.
    pub(crate) fn digest(&self, note: &Path, part: &str, file: &Path) -> Result<(String, From)> {
        let result = self.results.lock().unwrap_or_else(PoisonError::into_inner).get(note).cloned();
        let Some(result) = result else {
            return Err(Error::new(format!("{} is of no result that this build knows", file.display())));
        };
        match result.parts.get(part) {
            Some(Of::Made(digest)) => return Ok((digest.clone(), From::Made)),
            Some(Of::Content(content)) if part != crate::compile::THERE => {
                let bare =
                    bare(content).ok_or_else(|| Error::new(format!("{} is no file in its result", file.display())))?;
                // The size too comes from the store, where no other build writes: not from what lies at the place.
                let gone =
                    || Error::new(format!("the store has no {} of the result that this build knows", file.display()));
                let size = self.object(bare).and_then(|object| std::fs::metadata(object).ok()).ok_or_else(gone)?.len();
                return Ok((format!("{bare}/{size}"), From::Stored));
            }
            _ => {}
        }
        if let Some(Of::Content(content)) = result.parts.get(crate::compile::THERE) {
            let lines = self.note(content)?;
            if let Some(digest) = lines.get(part) {
                return Ok((digest.clone(), From::Note));
            }
        }
        Err(Error::new(format!("the result that this build knows has no {}", file.display())))
    }

    /// The store's object with this digest as the service names it (`<SHA-256>/<size>`): the bytes of a file of a result, in a
    /// place where no other build writes, to send by its path. None where the store has no such object.
    pub(crate) fn file(&self, digest: &str) -> Option<PathBuf> {
        let (bare, size) = digest.split_once('/')?;
        let object = self.object(bare)?;
        (std::fs::metadata(&object).ok()?.len().to_string() == size).then_some(object)
    }

    /// The store's object with this SHA-256, where the store has one.
    fn object(&self, bare: &str) -> Option<PathBuf> {
        let objects = self.objects.get().map(Vec::as_slice).unwrap_or_default();
        objects.iter().map(|dir| dir.join(bare)).find(|object| object.is_file())
    }

    /// The lines of the note with this content, part by digest, as the store holds it.
    fn note(&self, content: &str) -> Result<Arc<HashMap<String, String>>> {
        if let Some(lines) = self.notes.lock().unwrap_or_else(PoisonError::into_inner).get(content) {
            return Ok(lines.clone());
        }
        let missing = || Error::new(format!("the store has no note {content}, which the record names"));
        let bare = bare(content).ok_or_else(missing)?;
        let bytes = self.object(bare).and_then(|object| std::fs::read(object).ok()).ok_or_else(missing)?;
        // The store's object is the note only where its bytes have that digest.
        if hex(&Sha256::digest(&bytes)) != bare {
            return Err(missing());
        }
        let text = String::from_utf8(bytes).map_err(|_| missing())?;
        let lines: HashMap<String, String> = text
            .lines()
            .filter_map(|line| line.split_once('\t'))
            .map(|(part, digest)| (part.to_owned(), digest.to_owned()))
            .collect();
        let lines = Arc::new(lines);
        self.notes.lock().unwrap_or_else(PoisonError::into_inner).insert(content.to_owned(), lines.clone());
        Ok(lines)
    }
}

/// The digest of the bytes of a file, or of a file that can run, as a content answer names it; none for anything else.
fn bare(content: &str) -> Option<&str> {
    match kind_of(content) {
        (Kind::File | Kind::Program, bare) => Some(bare),
        _ => None,
    }
}

fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|byte| format!("{byte:02x}")).collect()
}
