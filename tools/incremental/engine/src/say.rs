//! What the engine says to a reader of each unit, one line for each.
//!
//! These lines go to a terminal and into logs that many can read. So none has the value of a variable or an argument, also
//! not in part, and what a plug-in answered is shown only as the text that the plug-in gave for a reader.

use crate::drive::End;
use crate::engine::{Later, name};
use crate::hidden::are_of_two_keys;
use crate::message::{Answer, Observer, Question, Why};
use crate::plugin::OutOfDate;
use crate::reason::News;

/// Who vouches that a unit is kept rightly.
pub fn seen(by: Observer) -> &'static str {
    match by {
        Observer::Engine => "nothing that it used changed; the engine saw its run",
        Observer::PlugIn => "nothing that it used changed; the plug-in vouches that this is all",
        Observer::User => "nothing that it names changed; nobody ran it, the user gave its result",
    }
}

/// Why a unit runs.
pub fn because(why: &Why) -> String {
    match why {
        Why::NoRecord => "it has no record".to_owned(),
        Why::Excluded(why) => format!("its record is not used: {why}"),
        Why::Changed { question, then, now, then_text, now_text } => {
            let how = match (then_text, now_text) {
                (None, None) => changed(question, then, now),
                _ => was_and_is(question, (then, then_text), (now, now_text)),
            };
            format!("{} {how}", serde_json::to_string(question).unwrap_or_default())
        }
        Why::Used { question, then, now, key } => {
            let (question_text, how) =
                (serde_json::to_string(question).unwrap_or_default(), changed(question, then, now));
            if matches!(question, Question::Variable(_)) && are_of_two_keys(then, now) {
                return format!("{question_text} {how}");
            }
            let key =
                key.map_or_else(String::new, |(kind, name)| format!(" under the key {kind:x}/{name:x}, which it used"));
            format!("{question_text} {how}, and gives something else{key}")
        }
        Why::OutputLost(name) => format!("its output {name} is gone, and the store does not have it"),
    }
}

/// Of a unit whose outputs a look foresees put back ([`Now::Restores`](crate::drive::Now::Restores)), those that are not
/// here, where there are: another place holds them, and the host said it can bring them.
pub fn elsewhere(names: &[String]) -> Option<String> {
    match names {
        [] => None,
        [one] => Some(format!("its output {one} is not here: another place holds it, and it can be brought")),
        [first @ .., last] => Some(format!(
            "its outputs {} and {last} are not here: another place holds them, and they can be brought",
            first.join(", ")
        )),
    }
}

/// The one line of a run whose record is complete as the files that its unit was given hold again what they held before, though their
/// times moved, as in the run before it ([`crate::reason::Gap::Changed`]). Only that run says it.
pub fn same_again(unit: &str, names: &[String]) -> String {
    match names {
        [] => String::new(),
        [one] => format!("{one} was written while {unit} ran and holds the same again"),
        [first @ .., last] => {
            format!("{} and {last} were written while {unit} ran and hold the same again", first.join(", "))
        }
    }
}

/// Why the next run starts a unit that ran in this one and stays as it ended, if there is a word to say. `has_run` is false for one
/// that has an earlier result and did not start in this run. `last` is for one that gets no further start in this run: how often it
/// started, and whether it has a result. A reader has to know then that this one is out of date.
pub fn later(later: &Later, has_run: bool, last: Option<(usize, bool)>) -> Option<String> {
    let next = if later.starts { "the next run starts it" } else { "the next run puts back what an earlier run made" };
    let (after, once) = if has_run {
        ("it had run", "and nothing starts twice in one run for that")
    } else {
        ("its earlier result was taken", "and this run does not decide about it again")
    };
    Some(match &later.news {
        News::Nothing => return None,
        _ if let Some((starts, has_result)) = last => {
            let holds = match &later.why {
                _ if !has_result => "",
                Why::Changed { .. } | Why::Used { .. } => ", so its result is out of date",
                _ => ", so its result is not used again",
            };
            let why = because(&later.why);
            format!("it started {starts} times in this run and gets no further start{holds}: {next}, because {why}")
        }
        News::Meanwhile { question } => format!("{} changed while it ran: {next}", name(question)),
        News::After { question } => format!("{} changed after {after}, {once}: {next}", name(question)),
        News::Why => format!("{}, {once}: {next}", because(&later.why)),
    })
}

/// The one line of all units whose results may be out of date ([`crate::plugin::Plugin::out_of_date`]): the first few by name.
pub fn out_of_date(units: &[OutOfDate]) -> String {
    const NAMED: usize = 3;
    let named = units.iter().take(NAMED).map(|OutOfDate { unit, path, by, more }| {
        let more = match more {
            0 => String::new(),
            1 => ", and 1 more such path".to_owned(),
            more => format!(", and {more} more such paths"),
        };
        format!("{unit} read {path}, which {by} changed in the same run{more}")
    });
    let mut named = named.collect::<Vec<_>>().join("; ");
    if let Some(more) = units.len().checked_sub(NAMED).filter(|more| *more > 0) {
        named.push_str(&format!("; and {more} more"));
    }
    let results = if units.len() == 1 { "1 result".to_owned() } else { format!("{} results", units.len()) };
    format!(
        "{results} may be out of date until what they read is declared: {named}. Declare such a path as an input of the one that \
         reads it, and it runs after the one that writes it"
    )
}

/// How the answer changed, where there is no text for a reader.
fn changed(question: &Question, then: &Answer, now: &Answer) -> String {
    let (comes, goes) = match question {
        Question::Variable(_) | Question::Arguments(()) if are_of_two_keys(then, now) => {
            return "was noted with another key, so nobody can tell whether it changed".to_owned();
        }
        Question::Variable(_) => ("is now set", "is no longer set"),
        Question::Arguments(()) | Question::Own(..) => ("is there now", "is no longer there"),
        _ => return was_and_is(question, (then, &None), (now, &None)),
    };
    let how = match (then, now) {
        (Answer::Absent, Answer::Found(_)) => comes,
        (Answer::Found(_), Answer::Absent) => goes,
        (_, Answer::Unknown) => "is not known now",
        (Answer::Unknown, _) => "was not known",
        _ => "changed",
    };
    how.to_owned()
}

fn was_and_is(question: &Question, then: (&Answer, &Option<String>), now: (&Answer, &Option<String>)) -> String {
    // A fact of the machine is a list of short values, and which of them moved is what a reader needs to see. Of the
    // variables it is a list of names.
    let is_whole = matches!(question, Question::Variables(()) | Question::Host(_));
    let is_told = matches!(question, Question::Variable(_) | Question::Arguments(()) | Question::Own(..));
    let short = |(answer, text): (&Answer, &Option<String>)| match (text, answer) {
        (Some(text), _) => text.clone(),
        (_, Answer::Found(_)) if is_told => "something else".to_owned(),
        (_, Answer::Found(text)) if text.chars().count() > 20 && !is_whole => {
            text.chars().take(12).chain("…".chars()).collect()
        }
        (_, Answer::Found(text)) => text.clone(),
        (_, Answer::Absent) => "nothing".to_owned(),
        (_, Answer::Unknown) => "not known".to_owned(),
    };
    format!("was {}, and is {}", short(then), short(now))
}

/// What became of a unit. `from` stands before the reason of one that is kept.
pub fn line(unit: &str, end: &End, from: &str) -> String {
    match end {
        End::Kept(by) => format!("kept      {unit}: {from}{}", seen(*by)),
        End::Restored(by) => format!("restored  {unit}: {from}{}", seen(*by)),
        End::Ran(why, None) => format!("ran       {unit}: {}", because(why)),
        End::Ran(why, Some(word)) => format!("ran       {unit} ({word}): {}", because(why)),
        End::Failed(why, word) => format!("failed    {unit}: {word}; it ran, because {}", because(why)),
        End::CannotRun(why) => format!("no run    {unit}: {why}"),
        End::Unplaced(unplaced) => format!("failed    {unit}: {unplaced}"),
    }
}

#[cfg(test)]
mod tests {
    use super::because;
    use crate::message::{Answer, Question, Why};

    fn said(question: Question, then: &str, now: &str) -> String {
        let found = |text: &str| Answer::Found(text.to_owned());
        because(&Why::Changed { question, then: found(then), now: found(now), then_text: None, now_text: None })
    }

    fn said_of_used(question: Question, then: Answer, now: Answer) -> String {
        because(&Why::Used { question, then, now, key: Some((0xab, 0xcd)) })
    }

    #[test]
    fn a_fact_of_the_machine_that_changed_is_shown_whole() {
        let (then, now) = ("-1 -1, 8192 8192, -1 -1, nice 0", "-1 -1, 8192 8192, -1 -1, nice 5");
        let said = said(Question::Host("limits".to_owned()), then, now);
        assert!(said.contains(then) && said.contains(now), "{said}");
    }

    #[test]
    fn a_value_is_not_shown_and_not_a_part_of_it() {
        let value = Question::Variable("TOKEN".to_owned());
        let own = Question::Own("k".to_owned(), "v".to_owned());
        for question in [value, Question::Arguments(()), own] {
            for (then, now) in [("then", "now"), ("then and very much longer", "now and very much longer")] {
                let said = said(question.clone(), then, now);
                assert!(said.ends_with(" changed") && !said.contains("then") && !said.contains("now"), "{said}");
                let found = |text: &str| Answer::Found(text.to_owned());
                let used = said_of_used(question.clone(), found(then), found(now));
                let end = " changed, and gives something else under the key ab/cd, which it used";
                assert!(used.ends_with(end) && !used.contains("then") && !used.contains("now"), "{used}");
            }
        }
    }

    #[test]
    fn a_question_that_a_run_used_in_part_is_named_with_how_it_changed() {
        let found = |text: &str| Answer::Found(text.to_owned());
        let output = || Question::Output("a".to_owned(), "keys".to_owned());
        let changed = said_of_used(output(), found("0123456789abcdef0123456789"), found("fedcba98765432100123456789"));
        assert_eq!(
            changed,
            r#"{"output":["a","keys"]} was 0123456789ab…, and is fedcba987654…, and gives something else under the key ab/cd, which it used"#
        );
        let own = || Question::Own("k".to_owned(), "v".to_owned());
        let left = said_of_used(own(), found("a value"), Answer::Absent);
        assert!(left.starts_with(r#"{"own":["k","v"]} is no longer there, and gives something else"#), "{left}");
        let joined = said_of_used(own(), Answer::Absent, found("a value"));
        assert!(joined.starts_with(r#"{"own":["k","v"]} is there now, and gives something else"#), "{joined}");
    }
}
