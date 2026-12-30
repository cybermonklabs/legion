package third

import "testing"

// These cases catch resurrection, arrival-order selection, and treating a
// refusal of an earlier try as a fresh holder observation.
func TestListKnowledge(t *testing.T) {
 self := Holder{Kind: Self}
 peer := Holder{Kind: SameSession}
 b := Holder{Kind: OtherSession, Name: "B"}
 c := Holder{Kind: OtherSession, Name: "C"}
 tests := []struct{name string; events []Event; high int; holder Holder; over uint64}{
  {"K2 pending then held", []Event{
   {Kind: CallOut, ID:1, Op:Claim, Claim:1, Try:1},
   {Kind: Answer, ID:1, Result:Refused, Holder:peer},
   {Kind: CallOut, ID:2, Op:Claim, Claim:1, Try:2, Time:6000},
   {Kind: Answer, ID:2, Result:Held, Epoch:2, Holder:self, Time:6001},
  },2,self,0},
  {"K3 no lease ends own epoch", []Event{
   {Kind: CallOut, ID:1, Op:Read}, {Kind: Answer, ID:1, Result:Lease, Epoch:1, Holder:self},
   {Kind: CallOut, ID:2, Op:Read, Time:1}, {Kind: Answer, ID:2, Result:NoLease, Time:2},
  },1,Holder{Kind:Nobody},2},
  {"K3 superseded then new own hold", []Event{
   {Kind: CallOut, ID:1, Op:Read}, {Kind: Answer, ID:1, Result:Lease, Epoch:1, Holder:self},
   {Kind: MailEnd, Epoch:1, Result:Superseded, Time:1},
   {Kind: CallOut, ID:2, Op:Read, Time:2}, {Kind: Answer, ID:2, Result:Lease, Epoch:2, Holder:self, Time:3},
  },2,self,2},
  {"K4 released lease says nobody", []Event{
   {Kind: CallOut, ID:1, Op:Claim, Claim:1, Try:1, Force:true},
   {Kind: CallOut, ID:2, Op:Read, Time:6000},
   {Kind: Answer, ID:2, Result:Released, Epoch:2, Time:6001},
  },2,Holder{Kind:Nobody},0},
  {"K13 higher late answer wins", []Event{
   {Kind: CallOut, ID:1, Op:Read},
   {Kind: CallOut, ID:2, Op:Claim, Claim:1, Try:1, Time:6000},
   {Kind: Answer, ID:2, Result:Refused, Holder:c, Time:6001},
   {Kind: Answer, ID:1, Result:Lease, Epoch:3, Holder:b, Time:6002},
  },3,b,0},
  {"K13 new refusal beats later old read", []Event{
   {Kind: CallOut, ID:1, Op:Read}, {Kind: Answer, ID:1, Result:Lease, Epoch:1, Holder:b},
   {Kind: CallOut, ID:2, Op:Claim, Claim:1, Try:1, Time:1},
   {Kind: CallOut, ID:3, Op:Read, Time:6001}, {Kind: Answer, ID:3, Result:Lease, Epoch:1, Holder:b, Time:6002},
   {Kind: Answer, ID:2, Result:Refused, Holder:c, Time:6003},
  },1,c,0},
  {"K13 earlier refusal ends own epoch", []Event{
   {Kind: CallOut, ID:1, Op:Read}, {Kind: Answer, ID:1, Result:Lease, Epoch:1, Holder:self},
   {Kind: CallOut, ID:2, Op:Claim, Claim:1, Try:1, Time:1},
   {Kind: CallOut, ID:3, Op:Claim, Claim:1, Try:2, Time:6001},
   {Kind: Answer, ID:3, Result:Held, Epoch:1, Time:6002},
   {Kind: Answer, ID:2, Result:Refused, Holder:b, Time:6003},
  },1,Holder{Kind:Unknown},2},
  {"K14 late own epoch still known", []Event{
   {Kind: CallOut, ID:1, Op:Read}, {Kind: Answer, ID:1, Result:Lease, Epoch:1, Holder:b},
   {Kind: CallOut, ID:2, Op:Read, Time:1}, {Kind: Answer, ID:2, Result:Lease, Epoch:2, Holder:self, Time:2},
  },2,self,0},
  {"old rights answer changes nothing", []Event{
   {Kind: CallOut, ID:1, Op:Read}, {Kind: RightsChange, Rights:1, Time:1},
   {Kind: Answer, ID:1, Result:Lease, Epoch:3, Holder:self, Time:2},
  },0,Holder{Kind:Unknown},0},
 }
 for _, tt := range tests {t.Run(tt.name,func(t *testing.T){
  var v Value
  for _, e := range tt.events {v=Next(v,e)}
  if len(v.Beliefs)!=1 {t.Fatalf("beliefs=%+v",v.Beliefs)}
  got:=v.Beliefs[0]
  if got.High!=tt.high || got.Holder!=tt.holder || got.Over!=tt.over {t.Fatalf("got %+v; want high=%d holder=%+v over=%d",got,tt.high,tt.holder,tt.over)}
 })}
}
