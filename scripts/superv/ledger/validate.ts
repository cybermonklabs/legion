import { madeChange, turnsOf, type Message, type Call, type Change, type Head } from './turns';

const instant = (time:string) => Date.parse(time.includes('T') ? time : time.replace(' ','T')+'Z');
export function validateWindow(messages:readonly Message[],calls:readonly Call[],changes:readonly Change[],heads:readonly Head[],from:string,to:string) {
  const start=instant(from),end=instant(to);
  const windowMessages=messages.filter(message => message.ts && instant(message.ts)>=start && instant(message.ts)<end);
  const windowCalls=calls.filter(call => call.started_at && instant(call.started_at)>=start && instant(call.started_at)<end);
  const turns=turnsOf(windowMessages,windowCalls,changes);
  const findings=turns.map(turn => ({turn,change:madeChange(turn,changes,heads)}));
  const commitCalls=windowCalls.filter(call => call.command?.includes('commit'));
  const commitLikeChanged=commitCalls.filter(call => findings.some(finding => finding.turn.calls.includes(call) && madeChange({...finding.turn,calls:[call]},[],[]).made)).length;
  return {wakes:turns.length,calls:windowCalls.length,changed:findings.filter(finding => finding.change.made).length,commitLike:commitCalls.length,commitLikeChanged,findings};
}
