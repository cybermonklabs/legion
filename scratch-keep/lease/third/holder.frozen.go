package third

// The input is an observation, not a proposed library action. Times are
// milliseconds. IDs identify individual tries; Number identifies a read whose
// tries share a place. Claim identifies the host/library claim across tries.
type Kind uint8
const ( CallOut Kind = iota; Answer; MailEnd; RightsChange )
type Operation uint8
const ( Claim Operation = iota; Read; Release )
type Result uint8
const ( Held Result = iota; Refused; Lease; Released; NoLease; Done; Superseded; ClaimAgain; Unavailable )
type HolderKind uint8
const ( Unknown HolderKind = iota; Self; SameSession; OtherSession; HiddenSession; Nobody )
type Holder struct { Kind HolderKind; Name string }
type Event struct {
 Kind Kind
 Time int64
 ID, Number, Claim, Try int
 Op Operation
 Force bool
 Rights, Epoch int
 Result Result
 Holder Holder
 // Ending forbids leaving out an older read answer (rules 2 and 16).
 Ending bool
}
type question struct {
 Valid bool
 Event Event
 RestoreRelease bool
 Order, High, Own, EndSerial int
 Holder Holder
}
type Belief struct {
 High int
 // Own records epochs observed for this process. Over is the subset ended.
 Own, Over uint64
 Holder Holder
 HolderEpoch int
 LastQuestion int
 LastWasRefusal bool
 RefusalAnchor Holder
 EndedAt [64]int
 Calls [32]question
 LatestClaim [8]int
 LatestRead [32]int
 LastMailEnd, EndSerial int
}
type Value struct { Rights, Order int; Beliefs []Belief }

// Next returns fresh value state. A read answer that rule 2 permits the library
// to omit forks the value into both permitted beliefs. It never chooses silently.
func Next(v Value, e Event) Value {
 v.Order++
 states:=v.Beliefs
 if len(states)==0 {states=[]Belief{{}}}
 v.Beliefs=nil
 for _, before:=range states {
  s:=before
  switch e.Kind {
  case RightsChange:
   v.Rights=e.Rights
  case CallOut:
   q:=question{Valid:true,Event:e,Order:v.Order,High:s.High,Holder:s.Holder,EndSerial:s.EndSerial}
   if s.Holder.Kind==Self && s.HolderEpoch>0 && s.Over&(uint64(1)<<s.HolderEpoch)==0 {q.Own=s.HolderEpoch}
   if e.Op==Release && e.Epoch>0 && s.Over&(uint64(1)<<e.Epoch)!=0 {q.RestoreRelease=true}
   s.Calls[e.ID]=q
   if e.Op==Claim {s.LatestClaim[e.Claim]=e.ID}
   if e.Op==Read {
    number:=e.Number; if number==0 {number=e.ID}
    s.LatestRead[number]=e.ID
   }
  case MailEnd:
   // Rule 2's exception preserves mail endings even under old rights.
   bit:=uint64(1)<<e.Epoch
   if s.Own&bit!=0 && s.Over&bit==0 {
    s.Over|=bit; s.EndedAt[e.Epoch]=v.Order; s.EndSerial++
    if s.Holder.Kind==Self && s.HolderEpoch==e.Epoch {
     s.Holder=Holder{}; s.HolderEpoch=0; s.LastQuestion=v.Order; s.LastWasRefusal=false
    }
   }
   s.LastMailEnd=v.Order
  case Answer:
   q:=s.Calls[e.ID]
   if !q.Valid || q.Event.Rights!=v.Rights || e.Result==Unavailable {v.Beliefs=append(v.Beliefs,s);continue}
   optional:=false
   if q.Event.Op==Read && !e.Ending {
    number:=q.Event.Number; if number==0 {number=q.Event.ID}
    optional=s.LatestRead[number]!=q.Event.ID
    // An old read may be omitted beside the read after a mail ending.
    if q.Order<s.LastMailEnd {
     for _, other:=range s.Calls {if other.Valid && other.Event.Op==Read && other.Order>s.LastMailEnd {optional=true}}
    }
   }
   if optional {v.Beliefs=append(v.Beliefs,before)}
   h:=e.Holder; epoch:=e.Epoch; observe:=false; refusal:=false
   end:=func(n int) {
    if n<=0 || n>=64 {return}; bit:=uint64(1)<<n
    if s.Own&bit!=0 && s.Over&bit==0 {s.Over|=bit;s.EndedAt[n]=v.Order;s.EndSerial++}
   }
   switch q.Event.Op {
   case Claim:
    if e.Result==Held {
     s.Own|=uint64(1)<<epoch
     // Rules 2 and 8: an ended own epoch cannot be resurrected.
     if epoch>s.High {observe=true;h=Holder{Kind:Self}}
     if epoch<s.High {end(epoch)}
     if epoch==s.High && s.Over&(uint64(1)<<epoch)==0 {observe=true;h=Holder{Kind:Self}}
    }
    if e.Result==Refused {
     if h.Kind==Unknown {h=Holder{Kind:HiddenSession}}
     foreign:=h.Kind!=Self
     if foreign && q.Own>0 && s.High<=q.High {end(q.Own)}
     if s.LatestClaim[q.Event.Claim]!=e.ID {
      // Earlier-try refusals end an own epoch, but name no new holder.
      if foreign && q.Own>0 && s.High<=q.High && s.Holder.Kind==Self {
       s.Holder=Holder{};s.HolderEpoch=0;s.LastQuestion=v.Order;s.LastWasRefusal=false
      }
      break
     }
     refusal=true;epoch=0
     observe=s.High<=q.High
    }
   case Read:
    if e.Result==Lease || e.Result==Released {
     observe=epoch>=s.High
     if e.Result==Released {h=Holder{Kind:Nobody};end(epoch)}
     if h.Kind==Self {
      s.Own|=uint64(1)<<epoch
      if s.Over&(uint64(1)<<epoch)!=0 {observe=false}
     }
    }
    if e.Result==NoLease {
     // Rule 8: this does not end an epoch learned after the read went out.
     if s.High<=q.High {end(q.High);observe=true;h=Holder{Kind:Nobody};epoch=0}
    }
   case Release:
    if e.Result==Done {
     end(q.Event.Epoch)
     // Rule 8's restore exception: a successful release proves nobody.
     restore:=q.RestoreRelease
     observe=q.Event.Epoch>=s.High || restore
     epoch=q.Event.Epoch;h=Holder{Kind:Nobody}
    }
    if e.Result==Superseded || e.Result==ClaimAgain {
     end(q.Event.Epoch)
     if s.Holder.Kind==Self && s.HolderEpoch==q.Event.Epoch {s.Holder=Holder{};s.HolderEpoch=0;s.LastQuestion=v.Order;s.LastWasRefusal=false}
    }
   }
   if epoch>s.High && (e.Result==Held || e.Result==Lease || e.Result==Released) {
    // A higher epoch always counts; every lower own epoch is over.
    for n:=1;n<epoch;n++ {end(n)}
    s.High=epoch
   }
   if observe {
    take:=q.Order>=s.LastQuestion
    if epoch>before.High {take=true}
    if refusal && !s.LastWasRefusal && h!=q.Holder && s.High<=q.High {take=true}
    // A new-holder refusal outranks a read of its old holder/nobody,
    // including one whose question went out later (rule 2, K13.11).
    if !refusal && epoch<=before.High && s.LastWasRefusal && q.High<=s.High && (h==s.RefusalAnchor || h.Kind==Nobody) {take=false}
    // Successful restored-epoch release speaks of now, not its old epoch.
    if q.Event.Op==Release && e.Result==Done {take=true}
    if take {s.Holder=h;s.HolderEpoch=epoch;s.LastQuestion=q.Order;s.LastWasRefusal=refusal;s.RefusalAnchor=q.Holder}
   }
  }
  duplicate:=false
  for _, old:=range v.Beliefs {if old==s {duplicate=true;break}}
  if !duplicate {v.Beliefs=append(v.Beliefs,s)}
 }
 return v
}
