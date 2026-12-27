//! The engine drives: it asks for the units, decides about each after what it needs, and runs those that it must.

use crate::engine::{Engine, Heard};
use crate::message::{Ended, Kept, Observer, Question, Unit, Verdict, Why};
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
        let mut ends = Drive {
            engine,
            found: HashMap::new(),
            jobs: jobs.max(1),
            ends: BTreeMap::new(),
            queue: Vec::new(),
            open: HashMap::new(),
        }
        .settle(wanted)?;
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
    let mut ends: BTreeMap<String, End> = BTreeMap::new();
    loop {
        let plan = Plan::new(engine, &ends)?;
        let undecided = plan.undecided(wanted, |unit| now.contains_key(unit))?;
        if undecided.is_empty() {
            return Ok(now);
        }
        let mut ready = Vec::new();
        let mut waits = Vec::new();
        for unit in undecided {
            let open = |need: &&String| !plan.is_settled(need, &ends);
            match unit.needs.iter().find(open) {
                None => ready.push(unit.clone()),
                Some(need) if now.contains_key(need) => waits.push((unit.unit.clone(), Now::Waits(need.clone()))),
                Some(_) => {}
            }
        }
        if ready.is_empty() && waits.is_empty() {
            return Err(Error::new("some units need each other"));
        }
        now.extend(waits);
        for (unit, verdict) in ready.iter().zip(engine.hold(&ready)?) {
            let is = match verdict {
                Verdict::Keep { observed_by, .. } => match engine.give(&unit.unit)? {
                    Verdict::Run(why) => Now::Runs(why),
                    _ => {
                        ends.insert(unit.unit.clone(), End::Kept(observed_by));
                        Now::Holds(observed_by)
                    }
                },
                Verdict::Restore { .. } => Now::Restores,
                Verdict::Run(why) => Now::Runs(why),
                Verdict::CannotRun(why) => Now::Waits(why),
            };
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

/// The units as they are known now, with those that each unit made.
struct Plan {
    units: BTreeMap<String, Unit>,
    made: BTreeMap<String, Vec<String>>,
}

impl Plan {
    fn new(engine: &mut Engine, ends: &BTreeMap<String, End>) -> Result<Self> {
        let mut plan = Self { units: BTreeMap::new(), made: BTreeMap::new() };
        let mut next = plan.add(engine.units(None)?)?;
        while let Some(unit) = next.pop() {
            if plan.units[&unit].makes && ends.get(&unit).is_some_and(End::is_good) {
                let made = plan.add(engine.units(Some(&unit))?)?;
                next.extend(made.iter().cloned());
                plan.made.insert(unit, made);
            }
        }
        Ok(plan)
    }

    fn add(&mut self, units: Vec<Unit>) -> Result<Vec<String>> {
        let names = units.iter().map(|unit| unit.unit.clone()).collect();
        for unit in units {
            if let Some(twice) = self.units.insert(unit.unit.clone(), unit) {
                return Err(Error::new(format!("the unit {} is listed twice", twice.unit)));
            }
        }
        Ok(names)
    }

    /// These units with all that they need and all that is made by them.
    fn needed(&self, wanted: &[String]) -> Result<BTreeSet<String>> {
        let mut all = BTreeSet::new();
        let mut next = wanted.to_vec();
        while let Some(unit) = next.pop() {
            let listed = self.units.get(&unit).ok_or_else(|| Error::new(format!("there is no unit {unit}")))?;
            if all.insert(unit.clone()) {
                next.extend(listed.needs.iter().cloned());
                next.extend(self.made.get(&unit).into_iter().flatten().cloned());
            }
        }
        Ok(all)
    }

    /// The needed units that are not left out by this.
    fn undecided(&self, wanted: &[String], leaves_out: impl Fn(&str) -> bool) -> Result<Vec<&Unit>> {
        let all: Vec<String> = self.units.keys().filter(|_| wanted.is_empty()).cloned().collect();
        let needed = self.needed(if wanted.is_empty() { &all } else { wanted })?;
        Ok(self.units.values().filter(|unit| needed.contains(&unit.unit) && !leaves_out(&unit.unit)).collect())
    }

    fn is_settled(&self, unit: &str, ends: &BTreeMap<String, End>) -> bool {
        ends.contains_key(unit) && self.made.get(unit).into_iter().flatten().all(|made| self.is_settled(made, ends))
    }

    /// The first without a result, of this unit and those that it made.
    fn bad<'a>(&'a self, unit: &'a str, ends: &BTreeMap<String, End>) -> Option<&'a str> {
        if ends.get(unit).is_some_and(|end| !end.is_good()) {
            return Some(unit);
        }
        self.made.get(unit).into_iter().flatten().find_map(|made| self.bad(made, ends))
    }
}

/// A request to run units.
struct Open {
    units: Vec<(Unit, Why)>,
    until: Option<Instant>,
    ended: bool,
}

struct Drive<'a, 'b> {
    engine: &'a mut Engine<'b>,
    /// What each unit turned out to need besides what the plug-in says, as far as it was looked at.
    found: HashMap<String, BTreeSet<String>>,
    jobs: usize,
    ends: BTreeMap<String, End>,
    queue: Vec<(Unit, Why)>,
    open: HashMap<u64, Open>,
}

impl Drive<'_, '_> {
    fn settle(mut self, wanted: &[String]) -> Result<BTreeMap<String, End>> {
        let mut all_decided = false;
        loop {
            while !all_decided && self.engine.can_ask() {
                all_decided = self.decide(wanted)?;
            }
            self.start()?;
            if self.open.is_empty() {
                return Ok(self.ends);
            }
            all_decided &= !self.wait()?;
        }
    }

    /// Decides about each unit that is ready. False where that settled one, so that others may be ready now.
    fn decide(&mut self, wanted: &[String]) -> Result<bool> {
        let plan = Plan::new(self.engine, &self.ends)?;
        let runs =
            self.open.values().flat_map(|open| &open.units).chain(&self.queue).map(|(unit, _)| unit.unit.as_str());
        let runs: BTreeSet<&str> = runs.collect();
        let undecided = plan.undecided(wanted, |unit| self.ends.contains_key(unit) || runs.contains(unit))?;
        let ready = undecided.iter().filter(|unit| unit.needs.iter().all(|need| plan.is_settled(need, &self.ends)));
        let mut ready: Vec<&Unit> = ready.copied().collect();
        let unknown: Vec<&&Unit> = ready.iter().filter(|unit| !self.found.contains_key(&unit.unit)).collect();
        if !unknown.is_empty() {
            let made = self.engine.made(plan.units.keys());
            for unit in unknown {
                self.found.insert(unit.unit.clone(), self.engine.needs(&unit.unit, &made));
            }
        }
        let open: BTreeSet<&str> =
            undecided.iter().map(|unit| unit.unit.as_str()).chain(runs.iter().copied()).collect();
        let waits = |unit: &&Unit| self.found[&unit.unit].iter().any(|need| open.contains(need.as_str()));
        if !runs.is_empty() || !ready.iter().all(waits) {
            ready.retain(|unit| !waits(unit));
        }
        if ready.is_empty() {
            if runs.is_empty() && !undecided.is_empty() {
                let units: Vec<&str> = undecided.iter().map(|unit| unit.unit.as_str()).collect();
                return Err(Error::new(format!("these units need each other: {}", units.join(", "))));
            }
            return Ok(true);
        }
        let settled = self.ends.len();
        let mut units = Vec::new();
        for unit in ready {
            match unit.needs.iter().find_map(|need| plan.bad(need, &self.ends)) {
                Some(bad) => {
                    let why = format!("it needs {bad}, which has no result");
                    self.ends.insert(unit.unit.clone(), End::CannotRun(why));
                }
                None => units.push(unit.clone()),
            }
        }
        let verdicts = self.engine.hold(&units)?;
        for (unit, verdict) in units.into_iter().zip(verdicts) {
            let end = match &verdict {
                Verdict::Run(why) => Err(why.clone()),
                Verdict::CannotRun(why) => Ok(End::CannotRun(why.clone())),
                Verdict::Keep { observed_by, .. } => match self.engine.give(&unit.unit)? {
                    Verdict::Run(why) => Err(why),
                    _ => Ok(End::Kept(*observed_by)),
                },
                Verdict::Restore { observed_by, .. } => match self.engine.give(&unit.unit)? {
                    Verdict::Run(why) => Err(why),
                    _ => Ok(End::Restored(*observed_by)),
                },
            };
            match end {
                Ok(end) => drop(self.ends.insert(unit.unit, end)),
                Err(why) => self.queue.push((unit, why)),
            }
        }
        Ok(self.ends.len() == settled)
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

    /// Waits until something is settled, or a place is free. True where a unit has to be decided about.
    fn wait(&mut self) -> Result<bool> {
        let until = self.open.values().filter_map(|open| open.until).min();
        match self.engine.event(until)? {
            None => self.late().map(|()| true),
            Some(Heard::More) => Ok(false),
            Some(Heard::Ended { ended: Ended::NotRun, .. }) => Ok(false),
            Some(Heard::Ended { unit, ended, word }) => {
                for open in self.open.values_mut() {
                    if let Some(place) = open.units.iter().position(|(one, _)| one.unit == unit) {
                        let (_, why) = open.units.remove(place);
                        open.ended = true;
                        let end = match ended {
                            Ended::Done => End::Ran(why, word),
                            _ => End::Failed(why, word.unwrap_or_default()),
                        };
                        self.ends.insert(unit, end);
                        break;
                    }
                }
                Ok(true)
            }
            Some(Heard::Done(id)) => {
                if let Some(open) = self.open.remove(&id)
                    && !open.ended
                {
                    let none = || End::CannotRun("the plug-in ran nothing that it was asked to".to_owned());
                    self.ends.extend(open.units.into_iter().map(|(unit, _)| (unit.unit, none())));
                }
                Ok(true)
            }
        }
    }

    /// Ends the plug-in, because a request took too long. The units of others that ran beside it are asked for again.
    fn late(&mut self) -> Result<()> {
        self.engine.abandon()?;
        let now = Instant::now();
        for open in std::mem::take(&mut self.open).into_values() {
            if open.until.is_some_and(|until| until <= now) {
                for (unit, why) in open.units {
                    let took = unit.time_ms.unwrap_or_default();
                    self.ends.insert(unit.unit, End::Failed(why, format!("it took longer than its {took} ms")));
                }
            }
        }
        Ok(())
    }
}
