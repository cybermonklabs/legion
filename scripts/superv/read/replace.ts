import type { Store } from '../store';

type Value = string | number | null;
type Row = Record<string, Value>;
export interface IssueFacts { steps: Row[]; spans: Row[]; asks: Row[]; prs: Row[]; heads: Row[] }

export function replaceIssueFacts(db: Store, issue: string, facts: IssueFacts): void {
  const tables: [string, string[], Row[]][] = [
    ['steps',['id','task','step','role','session','started_at','ended_at','result','returned_to','start_commit','end_commit'],facts.steps],
    ['status_spans',['status','from','to'],facts.spans],
    ['asks',['id','opened_at','answered_at','asked_of'],facts.asks],
    ['prs',['repo','number','opened_at','merged_at','closed_at','head_ref','author_kind','approved','docs_only'],facts.prs],
    ['heads',['pr','sha','pushed_at','checks_started_at','checks_settled_at','conclusion'],facts.heads],
  ];
  db.transaction(() => {
    for (const [table, columns, rows] of tables) {
      db.query(`DELETE FROM ${table} WHERE issue = ?`).run(issue);
      const names = ['issue',...columns].map(name => `"${name}"`).join(',');
      const params = ['issue',...columns].map(() => '?').join(',');
      const insert = db.query(`INSERT INTO ${table} (${names}) VALUES (${params})`);
      for (const row of rows) insert.run(issue,...columns.map(column => row[column] ?? null));
    }
  })();
}
