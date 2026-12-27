//! The digests of files whose stamp has not moved. Only content is evidence, and this is the one exception; without it a
//! short test pays for the digest of its whole runtime each time.

use crate::answer::Stamp;
use std::collections::HashMap;
use std::io::Write;
use std::path::{Path, PathBuf};

/// The digest of each file by its stamp.
#[derive(Default)]
pub struct Cache {
    path: Option<PathBuf>,
    known: HashMap<Stamp, String>,
    /// Lines for the file: what this run had to read.
    new: String,
}

impl Cache {
    /// What an earlier run wrote to this file, if there is one.
    pub fn open(path: Option<&Path>) -> Self {
        let text = path
            .and_then(|path| std::fs::read_to_string(path).ok())
            .unwrap_or_default();
        let known = text.lines().filter_map(|line| {
            let mut words = line.split(' ');
            let mut number = || words.next()?.parse::<i64>().ok();
            let (dev, ino) = (number()?.cast_unsigned(), number()?.cast_unsigned());
            let (size, mtime, ctime) = (number()?, (number()?, number()?), (number()?, number()?));
            // A line that a crash cut short has no whole digest, and is no answer.
            let sum = words.next().filter(|sum| sum.len() == 64)?;
            Some((
                Stamp {
                    dev,
                    ino,
                    size,
                    mtime,
                    ctime,
                },
                sum.to_owned(),
            ))
        });
        Self {
            path: path.map(Path::to_owned),
            known: known.collect(),
            new: String::new(),
        }
    }

    /// The digest of the file that has this stamp.
    pub fn get(&self, stamp: &Stamp) -> Option<&String> {
        self.known.get(stamp)
    }

    /// Takes the digest of a file that was read.
    pub fn note(&mut self, stamp: Stamp, sum: &str) {
        let Stamp {
            dev,
            ino,
            size,
            mtime,
            ctime,
        } = stamp;
        if self.known.insert(stamp, sum.to_owned()).is_none() && self.path.is_some() {
            let (dev, ino) = (dev.cast_signed(), ino.cast_signed());
            let line = format!(
                "{dev} {ino} {size} {} {} {} {} {sum}\n",
                mtime.0, mtime.1, ctime.0, ctime.1
            );
            self.new.push_str(&line);
        }
    }

    /// Adds what is new in one write, so that runs side by side can share the file.
    pub fn save(&mut self) -> std::io::Result<()> {
        if let Some(path) = &self.path
            && !self.new.is_empty()
        {
            let new = std::mem::take(&mut self.new);
            std::fs::OpenOptions::new()
                .create(true)
                .append(true)
                .open(path)?
                .write_all(new.as_bytes())?;
        }
        Ok(())
    }
}
