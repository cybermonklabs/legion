//! A host drives: it holds the order, asks the engine which units hold, and says what it ran.

use crate::engine::Engine;
use crate::message::{Ended, Host, Named, Ran, Told, Verdict, Why};
use crate::plugin::{Event, Names, read_lines};
use crate::reason::{Excluded, NotUsed};
use crate::{Error, On, Result};
use std::collections::BTreeSet;
use std::io::{Read, Write};
use std::sync::{Arc, Mutex};

/// What the host said before.
#[derive(Default)]
struct Said {
    names: Names,
    /// The units that it was told to run, and of which it has not said how they ended.
    running: BTreeSet<String>,
}

/// Answers each line of `from` on `to`, until there is none. A thread reads the lines as they come, so that each `ran` line
/// has the times of the file systems of its outputs when it came.
pub fn serve(engine: &mut Engine, from: impl Read + Send + 'static, mut to: impl Write) -> Result<()> {
    let mut before = Said::default();
    let ran: fn(&mut Host) -> Option<&mut Ran<Named>> = |said| if let Host::Ran(ran) = said { Some(ran) } else { None };
    for said in read_lines(from, Arc::new(Mutex::new(Some(engine.clock()))), ran) {
        let said: Host = said.map_err(|error| Error::new(format!("the host: {error}")))?;
        engine.others_run(!before.running.is_empty());
        if let Err(error) = answer(engine, said, &mut before, &mut to) {
            tell(&mut to, &Told::Failed(error.to_string()))?;
            return Err(error);
        }
    }
    engine.close()?;
    engine.clean_up();
    Ok(())
}

fn answer(engine: &mut Engine, said: Host, Said { names, running }: &mut Said, to: &mut impl Write) -> Result<()> {
    let event = match said {
        Host::Names(mut more) => {
            names.0.append(&mut more);
            return Ok(());
        }
        Host::Found { asker, facts } => {
            let facts = facts.into_iter().map(|fact| names.fact(fact)).collect::<Result<_>>()?;
            engine.found(asker, facts);
            return Ok(());
        }
        Host::Hold { units } => {
            let verdicts = engine.hold(&units)?;
            return verdicts_of(units.into_iter().map(|unit| unit.unit).zip(verdicts), running, to);
        }
        Host::Give { units } => {
            // A host has no word for a unit that can not be given out: it runs it, and says why.
            let given = |unit: &String| {
                let given = engine.give(unit)?;
                Ok(given.unwrap_or_else(|unplaced| Verdict::Run(Why::Excluded((&unplaced).into()))))
            };
            let verdicts = units.iter().map(given).collect::<Result<Vec<_>>>()?;
            return verdicts_of(units.into_iter().zip(verdicts), running, to);
        }
        Host::Done => {
            let what = "something was withdrawn since it was given out";
            let why = || Why::Excluded(Excluded::new(NotUsed::Withdrawn, what));
            let old = engine.finish_all()?.into_iter();
            return verdicts_of(old.map(|unit| (unit, Verdict::Run(why()))), &mut BTreeSet::new(), to);
        }
        Host::Facts(facts) => Event::Facts(names.asked(facts)?),
        Host::Shared { name, asked } => Event::Shared(name, names.asked(asked)?),
        Host::Ran(ran) => {
            if !matches!(ran.ended, Ended::NotRun | Ended::Again) {
                running.remove(&ran.unit);
            }
            Event::Ran(names.ran(*ran)?)
        }
    };
    engine.hear(event).map(drop)
}

fn verdicts_of(
    verdicts: impl Iterator<Item = (String, Verdict)>,
    running: &mut BTreeSet<String>,
    to: &mut impl Write,
) -> Result<()> {
    for (unit, verdict) in verdicts {
        if matches!(verdict, Verdict::Run(_)) {
            running.insert(unit.clone());
        }
        write(to, &Told::Verdict { unit, verdict })?;
    }
    tell(to, &Told::Done)
}

fn write(to: &mut impl Write, what: &Told) -> Result<()> {
    serde_json::to_writer(&mut *to, what).on("the host")?;
    to.write_all(b"\n").on("the host")
}

fn tell(to: &mut impl Write, what: &Told) -> Result<()> {
    write(to, what)?;
    to.flush().on("the host")
}
