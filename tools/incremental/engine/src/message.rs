//! What the engine and a plug-in say to each other. Each message is one line of JSON.
//!
//! The engine writes a [`Request`] to the plug-in's standard input and reads the [`Reply`] from its standard output.
//! A host that drives the engine writes [`Host`] lines and reads [`Told`] lines.

use serde::de::{self, Deserializer, Visitor};
use serde::{Deserialize, Serialize, Serializer};
use serde_json::Value;
use std::collections::BTreeMap;
use std::fmt;

/// The version of these messages. A plug-in says which one it speaks, and the engine refuses another.
pub const SPEAKS: u32 = 1;

/// What was found: `"text"`, `false` where nothing is there, `null` where it is not known.
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Answer {
    /// The text that was found, such as a digest or a value. The engine only compares it. Where the answer is a list or a
    /// set, the text covers the order, if that matters, and what is missing, so that a new item changes it.
    Found(String),
    /// Nothing is there.
    Absent,
    /// It is not known. It never equals anything, itself included, so the unit runs.
    Unknown,
}

impl Serialize for Answer {
    fn serialize<S: Serializer>(&self, to: S) -> Result<S::Ok, S::Error> {
        match self {
            Self::Found(text) => to.serialize_str(text),
            Self::Absent => to.serialize_bool(false),
            Self::Unknown => to.serialize_unit(),
        }
    }
}

impl<'de> Deserialize<'de> for Answer {
    fn deserialize<D: Deserializer<'de>>(from: D) -> Result<Self, D::Error> {
        struct Read;
        impl Visitor<'_> for Read {
            type Value = Answer;
            fn expecting(&self, to: &mut fmt::Formatter) -> fmt::Result {
                to.write_str("a text, false or null")
            }
            fn visit_str<E: de::Error>(self, text: &str) -> Result<Answer, E> {
                Ok(Answer::Found(text.to_owned()))
            }
            fn visit_string<E: de::Error>(self, text: String) -> Result<Answer, E> {
                Ok(Answer::Found(text))
            }
            fn visit_bool<E: de::Error>(self, there: bool) -> Result<Answer, E> {
                if there { Err(E::custom("true is no answer")) } else { Ok(Answer::Absent) }
            }
            fn visit_unit<E: de::Error>(self) -> Result<Answer, E> {
                Ok(Answer::Unknown)
            }
        }
        from.deserialize_any(Read)
    }
}

/// Whether nothing is missing: `true`, or a text that says what is or may be missing. A message that leaves it out says
/// that something may be missing.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Complete {
    /// Nothing is missing.
    Yes,
    /// Why something may be missing.
    No(String),
}

impl Default for Complete {
    fn default() -> Self {
        Self::No("nobody said that it is complete".to_owned())
    }
}

impl Serialize for Complete {
    fn serialize<S: Serializer>(&self, to: S) -> Result<S::Ok, S::Error> {
        match self {
            Self::Yes => to.serialize_bool(true),
            Self::No(why) => to.serialize_str(why),
        }
    }
}

impl<'de> Deserialize<'de> for Complete {
    fn deserialize<D: Deserializer<'de>>(from: D) -> Result<Self, D::Error> {
        #[derive(Deserialize)]
        #[serde(untagged)]
        enum Read {
            Said(bool),
            Why(String),
        }
        Ok(match Read::deserialize(from)? {
            Read::Said(true) => Self::Yes,
            Read::Said(false) => Self::default(),
            Read::Why(why) => Self::No(why),
        })
    }
}

/// Something that can be looked up today, named by what it asks. Paths are relative to the root in which the work is done,
/// or absolute.
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Question {
    /// `{"file": "path"}`: the content of a file, and whether it may be executed. The engine answers it.
    File(String),
    /// `{"dir": "path"}`: the names in a directory, and which are files or directories. Not what is in them. The engine
    /// answers it.
    Dir(String),
    /// `{"tree": "path"}`: a directory with all that is below it. The engine answers it.
    Tree(String),
    /// `{"variable": "NAME"}`: an environment variable. The engine answers it.
    Variable(String),
    /// `{"program": "name"}`: the file that `PATH` gives for this name, and its content. The engine answers it.
    Program(String),
    /// `{"output": ["unit", "name"]}`: an output of a unit. The engine answers it.
    Output(String, String),
    /// `{"units": null}`: the units of the project. `{"units": "unit"}`: the units that this unit makes, once it is
    /// settled. The plug-in answers it with a value that is a list of [`Unit`].
    Units(Option<String>),
    /// `{"asks": "unit"}`: what is known to matter before this unit runs. The plug-in answers it with a value that is an
    /// [`Asks`]. The engine puts it second in every record, so a question that comes or goes runs the unit.
    Asks(String),
    /// `{"may_keep": "unit"}`: may this unit be kept at all? The plug-in answers it with any text, such as `"yes"`, where it
    /// may, and with null where it may not. The engine asks it for each unit on every attempt, never keeps the answer for
    /// another one, and puts it first in every record.
    MayKeep(String),
    /// `{"own": ["kind", "of what"]}`: a question of the plug-in. The engine only compares its two texts.
    Own(String, String),
}

/// A question with its answer: `[question, answer]`.
pub type Fact = (Question, Answer);

/// A unit of work.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Unit {
    /// Its name. It stays the same when its content changes.
    pub unit: String,
    /// Who asks where an answer depends on who asks. Many units can have one asker. Null where that does not happen.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub asker: Option<String>,
    /// The units that must be settled before this one, as far as that is known now.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub needs: Vec<String>,
    /// It makes other units. Once it is settled, the engine asks which, and a unit that needs this one needs them too.
    #[serde(default, skip_serializing_if = "is_false")]
    pub makes: bool,
    /// How many units at most may run at the same time as this one, itself included.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub beside: Option<usize>,
    /// How long it may take.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub time_ms: Option<u64>,
}

/// What is known to matter before a unit runs.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Asks {
    /// The questions. The engine finds their answers before the unit runs and puts them in its record.
    #[serde(default)]
    pub asks: Vec<Question>,
    /// Whether nothing else can matter. The record of a run that asks something else is then never used.
    #[serde(default)]
    pub complete: Complete,
}

/// What the engine asks of a plug-in.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", deny_unknown_fields)]
pub enum Request {
    /// Today's answers to these questions. The reply is [`Reply::Answers`], in the same order.
    Answer {
        /// Who asks: [`Unit::asker`], or null where the question is asked for all.
        asker: Option<String>,
        /// What is asked.
        questions: Vec<Question>,
        /// Values that the plug-in gave before and that are still good, or that it gave just now: of what these questions
        /// rested on before, and of what the plug-in asked for with [`Given::First`].
        values: Vec<(Question, Value)>,
    },
    /// Do the work of these units. The reply is any number of [`Reply::Facts`], [`Reply::Shared`] and [`Reply::Ran`]
    /// lines, with one `ran` for each unit as soon as it ends, and then [`Reply::Done`].
    Run {
        /// None of them needs another one of them.
        units: Vec<String>,
        /// How many the plug-in may work on at the same time.
        jobs: usize,
    },
}

/// What a plug-in says.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", deny_unknown_fields)]
pub enum Reply {
    /// The first line of every plug-in, before it is asked anything.
    Plugin {
        /// The version of these messages, [`SPEAKS`].
        speaks: u32,
        /// The name of the plug-in.
        name: String,
        /// Changes whenever an old record or an old answer can no longer be compared with a new one: another way to
        /// record, or another meaning of a question. Nothing that another version made is used.
        version: String,
    },
    /// The answers, in the order asked.
    Answers(Vec<Given>),
    /// Facts to which [`Asked::Fact`] refers. They are numbered from 0 on, over all such lines of one `run`.
    Facts(Vec<Asked>),
    /// Questions that belong to no unit alone, such as those of the start-up of one process.
    Shared {
        /// The name that [`Ran::shared`] uses.
        name: String,
        /// The questions.
        asked: Vec<Asked>,
    },
    /// A unit ended.
    Ran(Ran),
    /// Nothing more comes for this `run`.
    Done,
    /// The plug-in cannot do what it was asked.
    Failed(String),
}

/// An answer from a plug-in.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Given {
    /// The answer alone. The engine asks again on each attempt.
    Answer(Answer),
    /// The answer with more.
    Full(Full),
    /// `{"by_asker": true}`: it depends on who asks. The engine then asks for each asker.
    ByAsker {
        /// Always true.
        by_asker: bool,
    },
    /// `{"first": […]}`: the plug-in needs the values of these questions to answer. The engine finds them and asks again
    /// with them.
    First {
        /// Questions of the plug-in.
        first: Vec<Question>,
    },
}

/// `{"answer": …, "value": …, "rests_on": […], "complete": true}`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Full {
    /// The answer. Where it is left out, it is the digest of the value.
    #[serde(default, deserialize_with = "given", skip_serializing_if = "Option::is_none")]
    pub answer: Option<Answer>,
    /// What the plug-in wants back. The engine keeps it with the answer.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<Value>,
    /// The cheaper questions on which the answer rests. They name the list or the set that was looked through, and what
    /// was looked for and is not there, not only what was found.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub rests_on: Vec<Question>,
    /// Whether `rests_on` names all. The engine then keeps the answer, and next time asks those questions in its place, for
    /// as long as their answers stay the same.
    #[serde(default)]
    pub complete: Complete,
}

fn given<'de, D: Deserializer<'de>>(from: D) -> Result<Option<Answer>, D::Error> {
    Answer::deserialize(from).map(Some)
}

/// Something a unit asked while it ran.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Asked {
    /// The number of a fact that a [`Reply::Facts`] line of this `run` gives, before or after this line.
    Fact(usize),
    /// `[question, answer]`: with the answer that the run got.
    Got(Question, Answer),
    /// The question alone, where the engine is the one that answers it. The engine finds the answer after the run.
    Alone(Question),
}

/// How a unit ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Ended {
    /// It has a result, which may be kept.
    Done,
    /// It has no result. This is recorded and never kept, and what needs this unit cannot run.
    Failed,
    /// It did not run to its end, because of another unit in its process. The engine asks for it again.
    NotRun,
}

/// How a unit ran.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Ran {
    /// Its name.
    pub unit: String,
    /// How it ended.
    pub ended: Ended,
    /// How the language says that, such as `"skipped"`, or why it failed. It is for a reader.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub word: Option<String>,
    /// Its outputs by name.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub outputs: BTreeMap<String, Output>,
    /// What it asked.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub asked: Vec<Asked>,
    /// The names of the [`Reply::Shared`] lines that count for it, before or after this line.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub shared: Vec<String>,
    /// Units of the same process whose traces it used, such as a server that an earlier one started. All that they asked
    /// counts for it too.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub after: Vec<String>,
    /// Whether everything that this run used is noted, here or in the shared lines or in [`Asks::asks`]. A record is used
    /// only where this or [`Asks::complete`] is so.
    #[serde(default)]
    pub complete: Complete,
    /// How long it took.
    #[serde(default)]
    pub took_ms: u64,
}

/// An output of a unit.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Output {
    /// `{"path": "…"}`: a file or a directory below the root. The engine keeps a copy and can put it back.
    Path(String),
    /// `{"text": "…"}`: a short value.
    Text(String),
}

/// What a host says to the engine that it drives.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", deny_unknown_fields)]
pub enum Host {
    /// Today's answers that the host already has. The engine then does not ask for them.
    Found {
        /// For whom they are the answers, or null for all.
        asker: Option<String>,
        /// The answers.
        facts: Vec<(Question, Given)>,
    },
    /// Which of these units hold? The host has settled all that they need. The reply is one [`Told::Verdict`] for each, in
    /// the same order, and then [`Told::Done`].
    Hold {
        /// The units.
        units: Vec<Unit>,
    },
    /// Give out the results of these units, for which the last `hold` said `keep` or `restore`: put each output in its
    /// place. The reply is as for `hold`. A unit gets `run` where a result can no longer be given out.
    Give {
        /// Their names.
        units: Vec<String>,
    },
    /// As [`Reply::Facts`], for units that the host ran.
    Facts(Vec<Asked>),
    /// As [`Reply::Shared`].
    Shared {
        /// As in [`Reply::Shared`].
        name: String,
        /// As in [`Reply::Shared`].
        asked: Vec<Asked>,
    },
    /// As [`Reply::Ran`], for a unit about which the host asked with `hold` before it ran.
    Ran(Ran),
    /// The host has said all that it ran. The engine keeps the records and answers [`Told::Done`].
    Done,
}

/// What the engine says to a host.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Told {
    /// What to do with a unit.
    Verdict {
        /// Its name.
        unit: String,
        /// What to do.
        verdict: Verdict,
    },
    /// Nothing more comes for this request.
    Done,
    /// The engine cannot do what it was asked.
    Failed(String),
}

/// What to do with a unit.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Verdict {
    /// An earlier result is still good, and each output is in its place.
    Keep {
        /// The outputs of that result.
        outputs: BTreeMap<String, Kept>,
    },
    /// An earlier result is still good, but an output is not in its place or has other bytes there. The store has it.
    Restore {
        /// The outputs of that result.
        outputs: BTreeMap<String, Kept>,
    },
    /// It has to run.
    Run(Why),
    /// It cannot run.
    CannotRun(String),
}

/// An output as a record holds it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Kept {
    /// `{"path": ["…", "content"]}`: where it was, and the answer to the question for its content.
    Path(String, String),
    /// `{"text": "…"}`: a short value.
    Text(String),
}

/// Why a unit runs. This is what is wrong with its newest record.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Why {
    /// It has no record.
    NoRecord,
    /// The record may not be used, whatever is found today.
    Excluded(String),
    /// The first question whose answer is not the same today.
    Changed {
        /// The question.
        question: Question,
        /// What its run found.
        then: Answer,
        /// What is found today.
        now: Answer,
    },
    /// Everything is the same, but this output is not in its place, and the store does not have it.
    OutputLost(String),
}

fn is_false(value: &bool) -> bool {
    !value
}
