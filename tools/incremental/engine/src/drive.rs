//! The engine drives: it asks for the units, decides about each after what it needs, and runs those that it must.

use crate::engine::{Engine, Heard};
use crate::message::{Ended, Kept, Observer, Question, Unit, Verdict, Why};
use crate::plan::Plan;
use crate::store::Record;
use crate::{Error, Result};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::rc::Rc;
use std::time::{Duration, Instant, SystemTime};

/// How a unit ended.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum End {
    /// An earlier result was given out, and its outputs were in their place. This one vouches for its record.
    Kept(Observer),
    /// An earlier result was given out, and an output was put back.
    Restored(Observer),
    /// It ran and has a result. The text is how its language says that.
    Ran(Why, Option<String>),
    /// It ran and has no result.
    Failed(Why, String),
    /// It could not run.
    CannotRun(String),
}

impl End {
    /// Whether the unit has a result.
    pub fn is_good(&self) -> bool {
        matches!(self, Self::Kept(_) | Self::Restored(_) | Self::Ran(..))
    }
}

/// Settles these units and all that they need, or all units where `wanted` is empty. Up to `jobs` requests to run units
/// are open at the same time.
pub fn drive(engine: &mut Engine, wanted: &[String], jobs: usize) -> Result<BTreeMap<String, End>> {
    let mut before = BTreeMap::new();
    let ends = loop {
        let number = engine.store().withdrawn()?.number;
        let mut ends = Drive::new(engine, wanted, jobs).settle()?;
        for (unit, end) in ends.iter_mut().filter(|(_, end)| matches!(end, End::Kept(_))) {
            if let Some(ran) = before.remove(unit) {
                *end = ran;
            }
        }
        if engine.store().withdrawn()?.number == number {
            break ends;
        }
        before = ends.into_iter().filter(|(_, end)| matches!(end, End::Ran(..))).collect();
    };
    engine.close()?;
    Ok(ends)
}

/// What is so of a unit now, before anything runs.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Now {
    /// Its result is still good and in its place. This one vouches for its record.
    Holds(Observer),
    /// Its result is still good, and an output would be put back.
    Restores,
    /// It would run.
    Runs(Why),
    /// Nobody can say before this unit, which it needs, is settled.
    Waits(String),
}

/// What is so of these units now, or of all where `wanted` is empty. Nothing is run and nothing is put back, so a unit
/// behind one that has to run only waits: whether that one's outputs come out equal is not known.
pub fn status(engine: &mut Engine, wanted: &[String]) -> Result<BTreeMap<String, Now>> {
    let mut now: BTreeMap<String, Now> = BTreeMap::new();
    let mut plan = Plan::default();
    list(engine, &mut plan, None, wanted)?;
    loop {
        let all_hold = now.values().all(|one| matches!(one, Now::Holds(_)));
        let ready = plan.take(all_hold);
        if ready.is_empty() {
            now.extend(plan.waiting().map(|(unit, need)| (unit.to_owned(), Now::Waits(need.to_owned()))));
            return Ok(now);
        }
        for (unit, verdict) in ready.iter().zip(engine.hold(&ready)?) {
            let is = match verdict {
                Verdict::Keep { observed_by, .. } => match engine.give(&unit.unit)? {
                    Verdict::Run(why) => Now::Runs(why),
                    _ => Now::Holds(observed_by),
                },
                Verdict::Restore { .. } => Now::Restores,
                Verdict::Run(why) => Now::Runs(why),
                Verdict::CannotRun(why) => Now::Waits(why),
            };
            if matches!(is, Now::Holds(_)) {
                if unit.makes {
                    list(engine, &mut plan, Some(&unit.unit), wanted)?;
                }
                plan.settle(&unit.unit, true)?;
            }
            now.insert(unit.unit.clone(), is);
        }
    }
}

/// A unit that holds, and that gave something else when it ran again.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Rerun {
    /// Its name.
    pub unit: String,
    /// The outputs that its record has.
    pub kept: BTreeMap<String, Kept>,
    /// The outputs of the new run. There are none where it failed.
    pub now: BTreeMap<String, Kept>,
    /// What the new run asked and the record does not have. One of these may be what the record misses.
    pub new: Vec<Question>,
}

/// Runs up to `count` of these units again that hold now, and gives how many ran and which gave something else. Such a
/// unit gives another result for the same answers, or its record misses something.
pub fn rerun(engine: &mut Engine, wanted: &[String], count: usize, jobs: usize) -> Result<(usize, Vec<Rerun>)> {
    let holds = status(engine, wanted)?.into_iter().filter(|(_, now)| matches!(now, Now::Holds(_)));
    let holds: Vec<String> = holds.map(|(unit, _)| unit).collect();
    let step = holds.len().div_ceil(count.max(1)).max(1);
    let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    let first = since.subsec_nanos() as usize % step;
    let sample: Vec<String> = holds.into_iter().skip(first).step_by(step).take(count).collect();
    let before: Vec<Rc<Record>> = sample.iter().filter_map(|unit| engine.used(unit)).collect();
    let why = Why::Excluded("a check runs it again".to_owned());
    let mut queue = sample.iter();
    let mut open = 0;
    let mut now = BTreeMap::new();
    loop {
        while open < jobs.max(1)
            && engine.can_ask()
            && let Some(unit) = queue.next()
        {
            engine.start(vec![(unit.clone(), why.clone())])?;
            open += 1;
        }
        if open == 0 {
            break;
        }
        match engine.event(None)? {
            Some(Heard::Ended { unit, ended, .. }) => {
                let outputs = engine.outputs(&unit).filter(|_| ended == Ended::Done).cloned();
                now.insert(unit, outputs.unwrap_or_default());
            }
            Some(Heard::Done(_)) => open -= 1,
            _ => {}
        }
    }
    engine.close()?;
    let mut differ = Vec::new();
    for (unit, record) in sample.iter().zip(before) {
        let now = now.remove(unit).unwrap_or_default();
        if now != record.outputs {
            let new = engine.store().records(unit).first().map(|new| engine.store().new_questions(&record, new));
            differ.push(Rerun { unit: unit.clone(), kept: record.outputs.clone(), now, new: new.unwrap_or_default() });
        }
    }
    Ok((sample.len(), differ))
}

/// Asks for the units of the project, or for those that a unit made.
fn list(engine: &mut Engine, plan: &mut Plan, maker: Option<&str>, wanted: &[String]) -> Result<()> {
    let units = engine.units(maker)?;
    let reads = engine.reads(&units, plan.all().chain(units.iter().map(|unit| unit.unit.as_str())));
    let is_wanted = |unit: &str| maker.is_none() && (wanted.is_empty() || wanted.iter().any(|one| one == unit));
    plan.add(maker, units, &reads, is_wanted)
}

/// A request to run units.
struct Open {
    units: Vec<(Unit, Why)>,
    until: Option<Instant>,
    ended: bool,
}

/// A unit that has an end.
struct Settled {
    end: End,
    /// How many units had an end when this one was decided. Only those can count as settled before it.
    decided: usize,
    /// How many had one when this one got it, itself included.
    settled: usize,
}

struct Drive<'a, 'b> {
    engine: &'a mut Engine<'b>,
    wanted: &'a [String],
    jobs: usize,
    plan: Plan,
    /// The units that have a result and make others, for which nobody asked yet.
    makers: Vec<String>,
    settled: HashMap<String, Settled>,
    /// How many units had an end when each of those that wait or run was decided.
    decided: HashMap<String, usize>,
    count: usize,
    queue: Vec<(Unit, Why)>,
    open: HashMap<u64, Open>,
}

impl<'a, 'b> Drive<'a, 'b> {
    fn new(engine: &'a mut Engine<'b>, wanted: &'a [String], jobs: usize) -> Self {
        Self {
            engine,
            wanted,
            jobs: jobs.max(1),
            plan: Plan::default(),
            makers: Vec::new(),
            settled: HashMap::new(),
            decided: HashMap::new(),
            count: 0,
            queue: Vec::new(),
            open: HashMap::new(),
        }
    }

    fn settle(mut self) -> Result<BTreeMap<String, End>> {
        self.list(None)?;
        if let Some(unit) = self.wanted.iter().find(|unit| !self.plan.needed().any(|needed| needed == **unit)) {
            return Err(Error::new(format!("there is no unit {unit}")));
        }
        loop {
            while self.engine.can_ask() && self.decide()? {}
            self.start()?;
            if !self.open.is_empty() {
                self.wait()?;
                continue;
            }
            if let Some((unit, need)) = self.plan.waiting().next() {
                return Err(Error::new(format!("some units need each other: {unit} waits for {need}")));
            }
            let ran = self.settled.values().any(|one| !matches!(one.end, End::Kept(_) | End::CannotRun(_)));
            if !ran || !self.list_again()? {
                let needed: BTreeSet<&str> = self.plan.needed().collect();
                let ends = self.settled.into_iter().filter(|(unit, _)| needed.contains(unit.as_str()));
                return Ok(ends.map(|(unit, one)| (unit, one.end)).collect());
            }
        }
    }

    fn list(&mut self, maker: Option<&str>) -> Result<()> {
        list(self.engine, &mut self.plan, maker, self.wanted)
    }

    /// Asks for all units again, because what ran may have changed which there are and what they need. False where nothing
    /// is left to do. A unit is decided again where it needs one that got its result after this one was decided.
    fn list_again(&mut self) -> Result<bool> {
        self.plan = Plan::default();
        self.list(None)?;
        loop {
            let ready = self.plan.take(true);
            if ready.is_empty() {
                return Ok(self.plan.release() || self.plan.waiting().next().is_some());
            }
            for unit in ready {
                let one = self.settled.get(&unit.unit);
                let before = |one: &&Settled| {
                    let mut needs = unit.needs.iter().map(|need| self.settled.get(need));
                    needs.all(|need| need.is_some_and(|need| need.settled <= one.decided))
                };
                let Some(one) = one.filter(before) else {
                    self.plan.hold_back(&unit.unit)?;
                    continue;
                };
                let is_good = one.end.is_good();
                if is_good && unit.makes {
                    self.list(Some(&unit.unit))?;
                }
                self.plan.settle(&unit.unit, is_good)?;
            }
        }
    }

    /// Decides about each unit that is ready. False where there is none.
    fn decide(&mut self) -> Result<bool> {
        if let Some(maker) = self.makers.pop() {
            self.list(Some(&maker))?;
            self.plan.settle(&maker, true)?;
            return Ok(true);
        }
        let ready = self.plan.take(self.open.is_empty() && self.queue.is_empty());
        if ready.is_empty() {
            return Ok(false);
        }
        let mut units = Vec::with_capacity(ready.len());
        for unit in ready {
            self.decided.insert(unit.unit.clone(), self.count);
            match self.plan.bad(&unit).map(|bad| format!("it needs {bad}, which has no result")) {
                Some(why) => self.end(&unit, End::CannotRun(why))?,
                None => units.push(unit),
            }
        }
        let verdicts = self.engine.hold(&units)?;
        for (unit, verdict) in units.into_iter().zip(verdicts) {
            let kept = match verdict {
                Verdict::Run(why) => {
                    self.queue.push((unit, why));
                    continue;
                }
                Verdict::CannotRun(why) => End::CannotRun(why),
                Verdict::Keep { observed_by, .. } => End::Kept(observed_by),
                Verdict::Restore { observed_by, .. } => End::Restored(observed_by),
            };
            if kept.is_good()
                && let Verdict::Run(why) = self.engine.give(&unit.unit)?
            {
                self.queue.push((unit, why));
            } else {
                self.end(&unit, kept)?;
            }
        }
        Ok(true)
    }

    fn end(&mut self, unit: &Unit, end: End) -> Result<()> {
        self.count += 1;
        let decided = self.decided.remove(&unit.unit).unwrap_or_default();
        if end.is_good() && unit.makes {
            self.makers.push(unit.unit.clone());
        } else {
            self.plan.settle(&unit.unit, end.is_good())?;
        }
        let one = match (self.settled.remove(&unit.unit), end) {
            (Some(before), End::Kept(_)) if before.end.is_good() => Settled { decided, ..before },
            (_, end) => Settled { end, decided, settled: self.count },
        };
        self.settled.insert(unit.unit.clone(), one);
        Ok(())
    }

    /// Fills the free places.
    fn start(&mut self) -> Result<()> {
        while self.open.len() < self.jobs && self.engine.can_ask() {
            let running = self.open.values().flat_map(|open| &open.units).map(|(unit, _)| unit);
            let most = running.filter_map(|unit| unit.beside).min().unwrap_or(usize::MAX);
            let fits = |unit: &Unit| self.open.len() < most.min(unit.beside.unwrap_or(usize::MAX)).max(1);
            let Some(place) = self.queue.iter().position(|(unit, _)| fits(unit)) else { return Ok(()) };
            let units = match self.queue[place].0.asker.clone() {
                None => vec![self.queue.remove(place)],
                asker => self.queue.extract_if(.., |(unit, _)| unit.asker == asker).collect(),
            };
            let time = units.iter().map(|(unit, _)| unit.time_ms).sum::<Option<u64>>();
            let id = self.engine.start(units.iter().map(|(unit, why)| (unit.unit.clone(), why.clone())).collect())?;
            let until = time.map(|time| Instant::now() + Duration::from_millis(time));
            self.open.insert(id, Open { units, until, ended: false });
        }
        Ok(())
    }

    /// Waits until the plug-in says something, and takes all that it said by then.
    fn wait(&mut self) -> Result<()> {
        let late = self.open.values().filter_map(|open| open.until).min();
        let write = self.engine.write_by();
        let until = late.into_iter().chain(write).min();
        match self.engine.event(until)? {
            Some(heard) => self.hear(heard)?,
            None if late.is_some_and(|late| late <= Instant::now()) => return self.late(),
            None => return self.engine.flush(),
        }
        while !self.open.is_empty()
            && let Some(heard) = self.engine.event(Some(Instant::now()))?
        {
            self.hear(heard)?;
        }
        Ok(())
    }

    fn hear(&mut self, heard: Heard) -> Result<()> {
        match heard {
            Heard::More | Heard::Ended { ended: Ended::NotRun, .. } => {}
            Heard::Ended { unit, ended, word } => {
                for open in self.open.values_mut() {
                    if let Some(place) = open.units.iter().position(|(one, _)| one.unit == unit) {
                        let (unit, why) = open.units.remove(place);
                        open.ended = true;
                        let end = match ended {
                            Ended::Done => End::Ran(why, word),
                            _ => End::Failed(why, word.unwrap_or_default()),
                        };
                        return self.end(&unit, end);
                    }
                }
            }
            Heard::Done(id) => {
                let Some(open) = self.open.remove(&id) else { return Ok(()) };
                for (unit, why) in open.units {
                    if open.ended {
                        self.queue.push((unit, why));
                    } else {
                        self.end(&unit, End::CannotRun("the plug-in ran nothing that it was asked to".to_owned()))?;
                    }
                }
            }
        }
        Ok(())
    }

    /// Ends the plug-in, because a request took too long. The units of others that ran beside it are asked for again.
    fn late(&mut self) -> Result<()> {
        self.engine.abandon()?;
        let now = Instant::now();
        for open in std::mem::take(&mut self.open).into_values() {
            let is_late = open.until.is_some_and(|until| until <= now);
            for (unit, why) in open.units {
                if is_late {
                    let took = unit.time_ms.unwrap_or_default();
                    self.end(&unit, End::Failed(why, format!("it took longer than its {took} ms")))?;
                } else {
                    self.queue.push((unit, why));
                }
            }
        }
        Ok(())
    }
}
