export interface CommitStatus {
  context:string;
  state:'pending' | 'success' | 'failure' | 'error';
  created_at:string;
}

export type StatusExecutor = (path:string,repo:string) => Promise<{body:unknown;headers:Record<string,string>}>;

/** Read all commit statuses, oldest first. The executor owns each REST request and its accounting. */
export async function readStatusHistory(repo:string,sha:string,execute:StatusExecutor):Promise<CommitStatus[]> {
  const parts=repo.split('/');
  if (parts.length !== 2 || parts.some(part => !part) || !sha) throw new Error('GitHub status history: invalid repository or commit');
  const endpoint=`/repos/${encodeURIComponent(parts[0])}/${encodeURIComponent(parts[1])}/commits/${encodeURIComponent(sha)}/statuses`;
  let path:string | null=`${endpoint}?per_page=100`;
  const seen=new Set<string>();
  const statuses:CommitStatus[]=[];
  while (path !== null) {
    if (seen.has(path)) throw new Error('GitHub status history: pagination loop');
    seen.add(path);
    let page:{body:unknown;headers:Record<string,string>};
    try { page=await execute(path,repo); }
    catch (error) { throw new Error(`GitHub status history: cannot read ${path}: ${error}`); }
    if (!page || !Array.isArray(page.body) || !page.headers || typeof page.headers !== 'object' || Array.isArray(page.headers)) throw new Error(`GitHub status history: malformed page at ${path}`);
    for (const item of page.body) {
      if (!item || typeof item !== 'object' || typeof item.context !== 'string' || !item.context || typeof item.state !== 'string' || !['pending','success','failure','error'].includes(item.state) || typeof item.created_at !== 'string' || !Number.isFinite(Date.parse(item.created_at))) {
        throw new Error(`GitHub status history: malformed status at ${path}`);
      }
      statuses.push({context:item.context,state:item.state as CommitStatus['state'],created_at:item.created_at});
    }
    const link=Object.entries(page.headers).find(([name]) => name.toLowerCase() === 'link')?.[1];
    if (link === undefined) { path=null; continue; }
    if (typeof link !== 'string' || !link.trim()) throw new Error(`GitHub status history: malformed Link header at ${path}`);
    let next:string | null=null;
    let last:string | null=null;
    for (const part of link.split(',')) {
      const match=part.trim().match(/^<([^>]+)>\s*;(.*)$/);
      const relation=match?.[2].match(/(?:^|;)\s*rel\s*=\s*"([^"]+)"\s*(?:;|$)/i);
      if (!match || !relation) throw new Error(`GitHub status history: malformed Link header at ${path}`);
      const relations=relation[1].split(/\s+/);
      if (!relations.includes('next') && !relations.includes('last')) continue;
      let url:URL;
      try { url=new URL(match[1],'https://api.github.com'); }
      catch { throw new Error(`GitHub status history: malformed pagination link at ${path}`); }
      if (url.pathname !== endpoint || url.hash) throw new Error(`GitHub status history: pagination link targets another resource at ${path}`);
      const target=url.pathname+url.search;
      if (relations.includes('next')) {
        if (next !== null) throw new Error(`GitHub status history: multiple next links at ${path}`);
        next=target;
      }
      if (relations.includes('last')) last=target;
    }
    if (next === null && last !== null && last !== path) throw new Error(`GitHub status history: missing next page at ${path}`);
    path=next;
  }
  return statuses.sort((a,b) => Date.parse(a.created_at)-Date.parse(b.created_at));
}
