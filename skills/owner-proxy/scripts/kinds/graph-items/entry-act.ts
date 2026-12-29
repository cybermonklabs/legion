import {
  CLOSE_STATUSES,
  type Evidence,
  fail,
  type GraphAct,
  type GraphVerdict,
  nullableOf,
  objectOf,
  oneOf,
  stringOf,
  stringsOf,
  VERDICTS,
} from "./entry-fields.ts";

export function evidenceOf(value: unknown): Evidence {
  const raw = objectOf(value, "act.evidence");
  const tier = raw.tier;
  if (tier !== 1 && tier !== 2 && tier !== 3) fail("act.evidence.tier must be 1, 2 or 3");
  return {
    source: stringOf(raw.source, "act.evidence.source"),
    quote: stringOf(raw.quote, "act.evidence.quote"),
    tier,
  };
}

export function parseGraphAct(value: unknown): GraphAct {
  const raw = objectOf(value, "act");
  const type = oneOf(raw.type, VERDICTS, "act.type");
  switch (type) {
    case "close":
      return {
        type,
        status: oneOf(raw.status, CLOSE_STATUSES, "act.status"),
        evidence: evidenceOf(raw.evidence),
      };
    case "link": {
      const urls = stringsOf(raw.urls, "act.urls");
      if (urls.length === 0) fail("a link act needs at least one URL");
      if (urls.some((url) => url.trim() === "")) fail("a link act needs non-empty URLs");
      return { type, urls };
    }
    case "hand_on":
      return {
        type,
        via: oneOf(raw.via, ["comment", "issue"] as const, "act.via"),
        url: stringOf(raw.url, "act.url"),
        to: stringOf(raw.to, "act.to"),
        tracked_by: stringOf(raw.tracked_by, "act.tracked_by"),
      };
    case "ask": {
      if (!Array.isArray(raw.options)) fail("act.options must be a list");
      const question = stringOf(raw.question, "act.question");
      if (question.trim() === "") fail("act.question must not be empty");
      if (typeof raw.reused !== "boolean") fail("act.reused must be true or false");
      return {
        type,
        ask_id: nullableOf(raw.ask_id, (v) => stringOf(v, "act.ask_id")),
        project: stringOf(raw.project, "act.project"),
        reused: raw.reused,
        tracked_by: nullableOf(raw.tracked_by, (v) => stringOf(v, "act.tracked_by")),
        question,
        options: raw.options.map((option, i) => {
          const o = objectOf(option, `act.options[${i}]`);
          return {
            label: stringOf(o.label, `act.options[${i}].label`),
            description: stringOf(o.description, `act.options[${i}].description`),
          };
        }),
        drafts: stringsOf(raw.drafts, "act.drafts"),
      };
    }
  }
}

export type JudgedFields = { verdict: unknown; act: unknown; evidence: unknown; reason: unknown };

export function judgedOf(raw: JudgedFields): {
  verdict: GraphVerdict | null;
  act: GraphAct | null;
  evidence: string[];
  reason: string;
} {
  const verdict = nullableOf(raw.verdict, (v) => oneOf(v, VERDICTS, "entry.verdict"));
  const act = nullableOf(raw.act, parseGraphAct);
  if (act !== null && verdict !== null && act.type !== verdict) {
    fail(`the act's type ${act.type} is not the verdict ${verdict}`);
  }
  return {
    verdict,
    act,
    evidence: stringsOf(raw.evidence, "entry.evidence"),
    reason: stringOf(raw.reason, "entry.reason"),
  };
}

export function parseJudgedAct(raw: JudgedFields): {
  verdict: GraphVerdict;
  act: GraphAct;
  evidence: string[];
  reason: string;
} {
  const judged = judgedOf(raw);
  const { verdict, act } = judged;
  if (verdict === null || act === null) fail("a final entry needs a verdict and an act");
  return { ...judged, verdict, act };
}
