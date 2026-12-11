import type { Store } from '../store';

export async function readWithRetry<T>(db:Store,source:string,read:() => Promise<T>,wait:(ms:number) => Promise<unknown> = Bun.sleep):Promise<T> {
  for (let attempt=1;;attempt++) {
    try { return await read(); }
    catch (error) {
      const text=String(error);
      if (attempt >= 3 || !/IncompleteRead|ECONNRESET|connection (?:reset|closed)|\b(?:HTTP\s*)?5\d\d\b/i.test(text)) throw error;
      const now=new Date().toISOString();
      db.query('INSERT INTO runs(id,kind,started_at,ended_at,ok,note) VALUES(?,?,?,?,?,?)').run(crypto.randomUUID(),'source_retry',now,now,0,`${source}: ${text.slice(0,300)}`);
      await wait(200*2**(attempt-1));
    }
  }
}
