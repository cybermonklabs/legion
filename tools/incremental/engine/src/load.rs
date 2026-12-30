//! The load program of a plug-in (contract, draft 34).
//!
//! A plug-in that loads the project for itself, and is not watched, can name a program that loads it in the same way
//! ([`crate::message::Load`]). The engine starts that program under the recorder, beside the plug-in, in each run. An answer
//! of the plug-in that rests on `{"load": "project"}` rests on all that the load reads. Once the units of a pass ended, the
//! engine asks the load program each such answer of this run, in one request, and looks whether all that the load read is
//! still as it read it ([`crate::engine::Engine::confirm_load`]). A keep that rests on the load stands only where all of
//! that holds: else the units are decided once more, the plug-in started anew, and no keep may rest on the load.
//!
//! What the load read is known only at the end of a run, and nothing keeps it for the next one: so no layer that rests on
//! the load is ever kept ([`crate::today::Today::close`]).

use crate::message::{Answer, Complete, Given, Load, Question};
use crate::plugin::Program;
use crate::start::Seen;
use crate::world::{Moment, Stamps, digest, path_of};
use std::path::Path;

/// Starts the load program, with the digests that the engine knows.
pub type Starts = Box<dyn Fn(Stamps) -> std::result::Result<Program, String>>;

/// How often a run loads the project anew at most, each time because a unit made something that the load read before.
pub const AGAIN: usize = 3;

/// The load of a plug-in in one run.
pub struct State {
    /// What the plug-in names.
    pub load: Load,
    /// The answer to `{"load": "project"}` in this run.
    pub answer: Answer,
    /// The load program, until it is asked and ends, once the units of the first pass ended.
    pub program: Option<Program>,
    /// A moment before any unit of this run could make something.
    pub began: Moment,
    /// How the load program starts, for each time that the project is loaded anew in this run.
    pub starts: Starts,
    /// How often it was loaded anew because a unit had made something anew that the load before had read.
    pub again: usize,
    /// Why the load does not hold in this run, where it does not: no keep may rest on it then.
    pub refused: Option<String>,
}

/// The name in `{"load": "project"}`.
pub const PROJECT: &str = "project";

/// The answer to the load while its program runs: what it reads is known at the end of the run.
pub const LOADING: &str = "what the load that runs now reads";

/// All that the recorder saw the load use, without what is at a path of `leaves_out` or below it. Such a path is from the
/// root or absolute, as the recorder names a path.
pub fn read(seen: Seen, root: &Path, leaves_out: &[String]) -> Vec<(Question, Answer)> {
    let root = root.to_string_lossy();
    let named = |path: &str| -> String {
        match path.strip_prefix(&*root) {
            Some("") => String::new(),
            Some(rest) if rest.starts_with('/') => rest[1..].to_owned(),
            _ => path.trim_end_matches('/').to_owned(),
        }
    };
    let out: Vec<String> = leaves_out.iter().map(|path| named(path)).collect();
    let is_out = |path: &str| {
        let path = named(path);
        out.iter().any(|one| {
            one.is_empty() || path == *one || path.strip_prefix(one.as_str()).is_some_and(|rest| rest.starts_with('/'))
        })
    };
    let all = seen.lists.into_iter().flat_map(|(_, used)| used).chain(seen.own);
    // The recorder says that the load named a file of the root by its whole path, and the engine says where the root is:
    // the load of another checkout then reads other files, and no answer that rests on it holds there.
    let said = |(question, answer): (Question, Answer)| match question {
        Question::Place(_) => (question, Answer::Found(root.to_string())),
        _ => (question, answer),
    };
    let mut read: Vec<(Question, Answer)> =
        all.map(said).filter(|(question, _)| path_of(question).is_none_or(|path| !is_out(path))).collect();
    read.sort();
    read.dedup();
    read
}

/// The answer of the load program, as the engine keeps an answer of the plug-in, or why it is none that can be compared.
/// Only the answer counts, and not its text or what it rests on.
pub fn given(given: Given, question: &Question) -> std::result::Result<Answer, String> {
    let text = serde_json::to_string(question).unwrap_or_default();
    match given {
        Given::Answer(answer) => Ok(answer),
        Given::First { .. } => Err(format!("the load program first wants other answers for {text}")),
        Given::Full(full) => {
            match full.complete {
                Complete::Yes => {}
                Complete::No(why) => return Err(format!("its answer to {text} is not all: {why}")),
                Complete::Unsaid => return Err(format!("its answer to {text} does not say that it is all")),
            }
            match (full.answer, full.value, full.file) {
                (Some(answer), _, _) => Ok(answer),
                (None, Some(value), None) => Ok(Answer::Found(digest(value.to_string().as_bytes()))),
                _ => Err(format!("the load program answers {text} with a file")),
            }
        }
    }
}
