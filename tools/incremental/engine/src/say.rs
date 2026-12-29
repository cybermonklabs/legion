//! What the engine says to a reader of each unit, one line for each.
//!
//! These lines go to a terminal and into logs that many can read. So none has the value of a variable or an argument, also
//! not in part, and what a plug-in answered is shown only as the text that the plug-in gave for a reader.

use crate::drive::End;
use crate::hidden::are_of_two_keys;
use crate::message::{Answer, Observer, Question, Why};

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
        Why::OutputLost(name) => format!("its output {name} is gone, and the store does not have it"),
    }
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
            }
        }
    }
}
