import { segments } from '../ledger/toolclass';
import type { CallRow } from './transcripts';

export interface RerunRequest {runId:string;at:string;callId:string}

export function rerunsFromCalls(calls:readonly CallRow[]):RerunRequest[] {
  const result:RerunRequest[]=[];
  for (const call of calls) {
    if (!call.started_at || call.exit_code !== 0 || call.is_error || !call.command || call.command.includes('||')) continue;
    const parts=segments(call.command);
    const certain=call.command.includes(';') ? parts.slice(-1) : parts;
    for (const segment of certain) {
      const match=/^(?:(?:[A-Za-z_][A-Za-z0-9_]*=\S+)\s+)*(?:env\s+)?gh(?:\s+(?:-R|--repo)\s+\S+)?\s+run\s+rerun(?:\s+|$)(.*)$/.exec(segment);
      if (!match || /(?:^|\s)--dry-run(?:\s|$)/.test(match[1])) continue;
      const tokens=match[1].trim().split(/\s+/);
      let runId:string | undefined;
      for (let index=0;index<tokens.length;index++) {
        const token=tokens[index];
        if (['-j','--job','-R','--repo'].includes(token)) { index++; continue; }
        if (token.startsWith('-')) continue;
        const value=token.replace(/^['"]|['"]$/g,'');
        if (/^\d+$/.test(value)) { runId=value; break; }
      }
      if (runId) result.push({runId,at:call.started_at,callId:call.call_id});
    }
  }
  return result;
}
