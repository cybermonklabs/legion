import { segments } from '../ledger/toolclass';
import type { CallRow } from './transcripts';

export type RerunRequest = {at:string;callId:string} & ({runId:string;jobId?:never} | {jobId:string;runId?:never});

export function rerunsFromCalls(calls:readonly CallRow[]):RerunRequest[] {
  const result:RerunRequest[]=[];
  for (const call of calls) {
    if (!call.started_at || call.exit_code !== 0 || call.is_error || !call.command || call.command.includes('||')) continue;
    const parts=segments(call.command);
    const certain=call.command.includes(';') ? parts.slice(-1) : parts;
    for (const segment of certain) {
      const rest=/^(?:(?:[A-Za-z_][A-Za-z0-9_]*=\S+)\s+)*(?:env\s+)?(?:gh\s+api|curl)\b/.test(segment) && /(?:^|\s)(?:-X\s*POST|--method(?:=|\s+)POST)(?:\s|$)/i.test(segment);
      const route=rest ? /(?:^|\/)actions\/(?:runs\/(\d+)\/rerun(?:-failed-jobs)?|jobs\/(\d+)\/rerun)(?:[?\s'"]|$)/.exec(segment) : null;
      if (route) {
        if (route[1]) result.push({runId:route[1],at:call.started_at,callId:call.call_id});
        else if (route[2]) result.push({jobId:route[2],at:call.started_at,callId:call.call_id});
        continue;
      }
      const match=/^(?:(?:[A-Za-z_][A-Za-z0-9_]*=\S+)\s+)*(?:env\s+)?gh(?:\s+(?:-R|--repo)\s+\S+)?\s+run\s+rerun(?:\s+|$)(.*)$/.exec(segment);
      if (!match || /(?:^|\s)--dry-run(?:\s|$)/.test(match[1])) continue;
      const tokens=match[1].trim().split(/\s+/);
      let runId:string | undefined,jobId:string | undefined;
      for (let index=0;index<tokens.length;index++) {
        const token=tokens[index];
        if (token === '-j' || token === '--job') { const value=tokens[++index]?.replace(/^['"]|['"]$/g,''); if (value && /^\d+$/.test(value)) jobId=value; continue; }
        if (token.startsWith('--job=')) { const value=token.slice(6); if (/^\d+$/.test(value)) jobId=value; continue; }
        if (token === '-R' || token === '--repo') { index++; continue; }
        if (token.startsWith('-')) continue;
        const value=token.replace(/^['"]|['"]$/g,'');
        if (/^\d+$/.test(value)) { runId=value; break; }
      }
      if (runId) result.push({runId,at:call.started_at,callId:call.call_id});
      else if (jobId) result.push({jobId,at:call.started_at,callId:call.call_id});
    }
  }
  return result;
}
