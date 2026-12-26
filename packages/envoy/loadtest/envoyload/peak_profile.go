package envoyload

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

var peakFamilies = []string{"github", "legion", "dispatch", "agent", "envoy_kept", "envoy_resume", "envoy_github_rate", "slack", "other"}

const peakRepository = "notifications.github.example-org.profile-repo"

type peakWebhook struct {
	action string
	notifying bool
	target, serial int
}

type peakKeep struct {
	at, claimAt, completedBy time.Duration
	role, holder, sender int
}

type peakServiceRole struct {
	name string
	filters []string
}

type peakConstruction struct {
	projects int
	ramp time.Duration
	keeps []peakKeep
	connected []peakRoleRequest
	serviceRoles []peakServiceRole
	serviceFactor int
	roleRequests int
	stateMessages int64
	settle time.Duration
	lastPublication time.Duration
}

type peakRoleRequest struct { at time.Duration; role, sender int }

type peakCause struct {
	family, kind, subject, event, action string
	count int
	minutes []int
	pinned int
	at time.Duration
	role, sender, target int
}

type peakBuilder struct {
	s Schedule
	p *peakConstruction
	axes ProfileAxes
	counts map[string]int
	gh map[string][2]int
	causes []peakCause
	follows map[string][]int
	slots, senders, directs, churn []int
	topics [][]string
	roleTopics [][]string
	serial int
	unit int
}

func peakAllocate(count int, weights []float64) []int {
	result:=make([]int,len(weights))
	var total float64
	for _,weight:=range weights { total+=weight }
	if count<=0 || total<=0 { return result }
	order:=make([]int,len(weights)); remainder:=make([]float64,len(weights)); used:=0
	for i,weight:=range weights {
		exact:=float64(count)*weight/total
		result[i]=int(math.Floor(exact));remainder[i]=exact-float64(result[i]);used+=result[i];order[i]=i
	}
	slices.SortFunc(order,func(a,b int)int{return cmp.Or(cmp.Compare(remainder[b],remainder[a]),cmp.Compare(a,b))})
	for _,i:=range order[:count-used] { result[i]++ }
	return result
}

func peakNear(value float64) int { return int(math.Floor(value+0.5)) }

func buildPeakPhysicalSchedule(profile ResolvedProfile,seed int64,ramp,steady time.Duration)(Schedule,error) {
	if seed==0 {return Schedule{},errors.New("profiles schedule: seed must not be zero")}
	if steady<time.Minute {return Schedule{},errors.New("profiles schedule: duration must contain a complete burst minute")}
	if ramp<0 || ramp>time.Duration(1<<63-1)-steady {return Schedule{},errors.New("profiles schedule: ramp must be nonnegative and ramp plus steady must be representable")}
	if err:=profile.Axes.validate();err!=nil {return Schedule{},err}
	m,err:=strconv.ParseFloat(profile.Scale,64)
	if profile.Scale=="fanout" || profile.Scale=="topics" {m=10;err=nil}
	if err!=nil || !positiveProfileNumber(m) {return Schedule{},errors.New("physical schedule: invalid scale")}
	axis:=func(name string)float64 {if value,ok:=profile.constructionAxes[name];ok{return value};return 1}
	for name,value:=range profile.constructionAxes {if value!=1 && value!=2 {return Schedule{},fmt.Errorf("physical schedule: %s multiplier %g has no accepted causal construction",name,value)}}
	p:=&peakConstruction{projects:4,ramp:ramp,serviceFactor:1,settle:5*time.Second}
	b:=peakBuilder{s:Schedule{Version:profile.Version,Scale:profile.Scale,Seed:seed,Duration:ramp+steady},p:p,axes:profile.Axes,counts:map[string]int{},gh:map[string][2]int{},follows:map[string][]int{},unit:1}
	if m==math.Trunc(m) {b.unit=int(m)}
	unitSeconds:=steady.Seconds()*m/float64(b.unit)
	normalized:=map[string]float64{}
	for _,family:=range peakFamilies {normalized[family]=profile.Axes.StoredPerSByFamily.Value[family]/m/axis("stored_per_s_by_family")}
	weights:=make([]float64,len(peakFamilies));var rate float64
	for i,family:=range peakFamilies {weights[i]=normalized[family];rate+=weights[i]}
	baseTotal:=peakNear(rate*unitSeconds)
	base:=peakAllocate(baseTotal,weights)
	baseCounts:=map[string]int{}
	for i,family:=range peakFamilies {baseCounts[family]=base[i]}
	delivered:=0.93*0.756+0.13*0.88
	kept:=0.93*0.036+0.13*0.12
	roleRate:=profile.Axes.RoleSendsPerS.Value/m/axis("role_sends_per_s")
	roleBase:=peakNear(roleRate*unitSeconds)
	outcomes:=peakAllocate(roleBase,[]float64{delivered,kept,1.06-delivered-kept})
	d,k,u:=outcomes[0],outcomes[1],outcomes[2]
	direct:=peakNear(unitSeconds*(0.27+0.05)*14.31/9.59)
	baseCounts["agent"],baseCounts["envoy_kept"]=d+k+direct,3*k
	baseCounts["other"]=baseTotal
	for _,family:=range peakFamilies {if family!="other" {baseCounts["other"]-=baseCounts[family]}}
	for _,family:=range peakFamilies {b.counts[family]=baseCounts[family]*b.unit}
	d*=b.unit;k*=b.unit;u*=b.unit;direct*=b.unit
	requests:=roleBase*b.unit
	if axis("stored_per_s_by_family")==2 {
		for _,family:=range peakFamilies {b.counts[family]=peakNear(unitSeconds*normalized[family]*42/25)*b.unit}
		k=peakNear(float64(b.counts["envoy_kept"])/3);b.counts["envoy_kept"]=3*k
		requests=peakNear(roleRate*unitSeconds*29/25)*b.unit;d=requests-k;u=0;direct=b.counts["agent"]-requests
	}
	if axis("recipients_per_message_by_kind")==2 {
		for _,family:=range peakFamilies {b.counts[family]=peakNear(unitSeconds*normalized[family]*163/200)*b.unit}
		requests=peakNear(roleRate*unitSeconds*237/200)*b.unit
		k=outcomes[1]*b.unit;d=requests-k;u=0;direct=0
		b.counts["github"],b.counts["slack"],b.counts["envoy_kept"],b.counts["agent"]=baseCounts["github"]*b.unit,baseCounts["slack"]*b.unit,3*k,requests
		b.counts["envoy_github_rate"]=peakNear(unitSeconds/48)*b.unit
		p.serviceFactor=2
	}
	if profile.Scale=="fanout" {p.serviceFactor=5}
	p.roleRequests=requests
	connected:=0
	if axis("role_sends_per_s")==2 {connected=roleBase*b.unit;p.roleRequests+=connected}
	if err:=b.prepareSessions(k,profile.Axes.RolesHeld.Value);err!=nil{return Schedule{},err}
	if direct<0 || d<0 || k<0 {return Schedule{},errors.New("physical schedule: negative role or direct outcome")}
	turn:=peakNear(unitSeconds*0.20*14.31/9.59)*b.unit
	if axis("session_starts_and_ends_per_min")==2 {turn=peakNear(1.1*unitSeconds*normalized["envoy_resume"])*b.unit;b.counts["envoy_resume"]=turn}
	ghBase,ghNotify:=peakGitHubCounts(baseCounts["github"],peakNear(unitSeconds*30.62))
	for event,arrivals:=range ghBase {b.gh[event]=[2]int{arrivals*b.unit,ghNotify[event]*b.unit}}
	if axis("webhook_deliveries_per_s")==2 {
		for event,pair:=range b.gh {
			switch event {case "check_run","check_suite","workflow_run":pair[0]*=2;pair[1]=0;default:pair[0]=int(math.Ceil(profile.Axes.WebhookDeliveriesPerS.Value["github"][event]*steady.Seconds()*81/100));pair[1]=pair[0]}
			b.gh[event]=pair
		}
		b.counts["github"]=int(math.Floor(unitSeconds*normalized["github"]*59/50))*b.unit
		left:=b.counts["github"]
		for _,pair:=range b.gh {left-=pair[1]}
		for _,event:=range []string{"workflow_run","check_run"} {pair:=b.gh[event];pair[1]=min(left,pair[0]);left-=pair[1];b.gh[event]=pair}
		if left!=0 {return Schedule{},errors.New("physical schedule: GitHub notifying budget is infeasible")}
	}
	if err:=b.prepareKeeps(k,ramp,steady);err!=nil{return Schedule{},err}
	add:=func(family,kind,subject string,count int){b.causes=append(b.causes,peakCause{family:family,kind:kind,subject:subject,count:count,pinned:-1})}
	add("agent","role",contracts.LegacyAgentSubject(scheduleSessionID(b.s.Roles[0].Session)),d)
	add("legion","refused",bus.LegionWakeTopic,u)
	add("agent","direct",contracts.LegacyAgentSubject(scheduleSessionID(b.directs[0])),direct)
	add("envoy_resume","churn",bus.SessionResumeSubjectPrefix+scheduleSessionID(b.churn[0]),turn)
	fresh:=0
	for _,event:=range slices.Sorted(maps.Keys(b.gh)) {
		pair:=b.gh[event];fresh+=pair[1]
		for _,action:=range peakActions(event,true) {
			b.causes=append(b.causes,peakCause{family:"github",kind:"webhook",event:event,action:action.name,subject:peakWebhookSubject(event,action.name,1),count:action.count(pair[1]),pinned:-1})
		}
	}
	add("github","residual",peakRepository+".push.branch.residual",b.counts["github"]-fresh)
	add("dispatch","dispatch","notifications.dispatch.issue.PROFILE1.PROFILE1-1.updated",b.counts["dispatch"])
	slack:=baseCounts["slack"]*b.unit
	add("slack","slack","notifications.slack.TPROFILE.C1.message",slack)
	add("slack","residual","notifications.slack.TPROFILE.COTHER.message",b.counts["slack"]-slack)
	ready:=0
	for _,offset:=range []time.Duration{10*time.Second,35*time.Second} {
		for at:=offset;at<steady;at+=5*time.Minute {b.causes=append(b.causes,peakCause{family:"legion",kind:"ready",subject:bus.LegionWakeTopic,count:1,pinned:int(at/time.Minute),at:ramp+at});ready++}
	}
	readyBudget:=ready*b.unit
	add("legion","ready-padding",bus.LegionWakeTopic,readyBudget-ready)
	state:=b.counts["legion"]-k-u-readyBudget
	add("legion","state","notifications.legion.PROFILE1.state",state)
	add("envoy_resume","residual",bus.SessionResumeSubjectPrefix+"profile",b.counts["envoy_resume"]-turn)
	realRate:=0
	for at:=15*time.Second;at<steady;at+=time.Minute {b.causes=append(b.causes,peakCause{family:"envoy_github_rate",kind:"real-rate",subject:"notifications.envoy.github_rate._none.dispatch",count:1,pinned:int(at/time.Minute),at:ramp+at});realRate++}
	add("envoy_github_rate","rate","notifications.envoy.github_rate._none.dispatch",b.counts["envoy_github_rate"]-realRate)
	add("other","residual","notifications.load.other.profile",b.counts["other"])
	for _,cause:=range b.causes {if cause.count<0 {return Schedule{},fmt.Errorf("physical schedule: negative %s %s residual",cause.family,cause.kind)}}
	if err:=b.allocateMinutes(steady);err!=nil{return Schedule{},err}
	if err:=b.assignFollowers(direct,profile.Scale=="fanout");err!=nil{return Schedule{},err}
	b.s.resolved=&resolvedSchedule{sessionTopics:map[int][]string{},serviceFilters:map[int][]string{},profile:p}
	if err:=b.materialize(steady,connected);err!=nil{return Schedule{},err}
	if err:=b.prepareRegistrations(steady);err!=nil{return Schedule{},err}
	if err:=b.prepareServices();err!=nil{return Schedule{},err}
	if ramp>0 {if err:=b.appendRamp(profile,seed,ramp);err!=nil{return Schedule{},err}}
	b.sort()
	if err:=b.s.validatePhysical();err!=nil{return Schedule{},err}
	return b.s,nil
}

func (b *peakBuilder) prepareSessions(fresh int,heldTarget float64) error {
	live:=peakNear(b.axes.LiveSessions.Value)
	if live<2 {return errors.New("physical schedule: causal profile requires two distinct sessions")}
	weights:=make([]float64,len(b.axes.TopicsPerSession.Value));for i,bucket:=range b.axes.TopicsPerSession.Value {weights[i]=bucket.Share}
	counts:=peakAllocate(live,weights)
	interval:=registrationInterval(float64(live),b.axes.RegistrationsPerS.Value)
	if interval<=0 {return errors.New("physical schedule: unrepresentable registration interval")}
	for i,bucket:=range b.axes.TopicsPerSession.Value {for range counts[i] {id:=len(b.s.Sessions);b.s.Sessions=append(b.s.Sessions,ProfileSession{ID:id,Topics:peakNear(bucket.Topics),RegistrationInterval:interval})}}
	b.topics=make([][]string,live);b.roleTopics=make([][]string,live)
	minimum:=b.s.Sessions[0].Topics
	for _,session:=range b.s.Sessions {minimum=min(minimum,session.Topics)}
	var small []int
	for _,session:=range b.s.Sessions {if session.Topics==minimum {small=append(small,session.ID)}}
	if len(small)<3 {small=[]int{0,1,live-1}}
	third:=max(1,len(small)/3)
	b.senders=small[:third];b.directs=small[third:2*third];b.churn=small[2*third:]
	if len(b.churn)==0 {b.churn=small[len(small)-1:]}
	held:=peakNear(heldTarget)
	eligible:=0
	for _,session:=range b.s.Sessions {if session.Topics>minimum {eligible++}}
	if held<=eligible {held=min(held,max(0,eligible-fresh))}
	if held<1 {return errors.New("physical schedule: no initial held role")}
	for level,assigned:=0,0;assigned<held+fresh;level++ {
		before:=assigned
		for _,session:=range b.s.Sessions {
			if session.Topics<=minimum || session.Topics-1<=level {continue}
			role:=assigned;assigned++
			b.roleTopics[session.ID]=append(b.roleTopics[session.ID],contracts.RoleTopicPrefix+scheduleRoleID(role))
			if role<held {b.s.Roles=append(b.s.Roles,ProfileRole{ID:role,Session:session.ID})} else {b.p.keeps=append(b.p.keeps,peakKeep{role:role,holder:session.ID,sender:b.senders[(role-held)%len(b.senders)]})}
			if assigned==held+fresh {break}
		}
		if assigned==before {return errors.New("physical schedule: held roles and fresh claims exceed actual topic capacity")}
	}
	for _,session:=range b.s.Sessions {b.topics[session.ID]=append([]string{contracts.LegacyAgentSubject(scheduleSessionID(session.ID))},b.roleTopics[session.ID]...)}
	return nil
}

func (b *peakBuilder) prepareKeeps(count int,ramp,steady time.Duration) error {
	if len(b.p.keeps)!=count {return errors.New("physical schedule: fresh role count mismatch")}
	for i:=range b.p.keeps {
		keep:=&b.p.keeps[i]
		at:=4*time.Second+time.Duration(float64(steady-12*time.Second)*float64(2*i+1)/float64(2*count))
		if at%time.Minute>56*time.Second {at=at/time.Minute*time.Minute+63*time.Second}
		keep.at=ramp+at;keep.claimAt=keep.at+time.Second;keep.completedBy=keep.at+1500*time.Millisecond
		if keep.completedBy>=ramp+steady || at/time.Minute!=(keep.completedBy-ramp)/time.Minute {return errors.New("physical schedule: keep completion leaves its measured minute")}
		for _,row:=range []struct{family,kind,subject string;count int;at time.Duration}{{"envoy_kept","kept",bus.KeptRoleSubject(scheduleRoleID(keep.role)),1,keep.at},{"envoy_kept","cursor",bus.KeptRoleCursorSubject(scheduleRoleID(keep.role)),2,keep.completedBy},{"agent","forward",contracts.LegacyAgentSubject(scheduleSessionID(keep.holder)),1,keep.completedBy},{"legion","keep-wake",bus.LegionWakeTopic,1,keep.at}} {
			b.causes=append(b.causes,peakCause{family:row.family,kind:row.kind,subject:row.subject,count:row.count,pinned:int(at/time.Minute),at:row.at,role:keep.role,sender:keep.sender,target:keep.holder})
		}
	}
	return nil
}

func (b *peakBuilder) allocateMinutes(steady time.Duration) error {
	minutes:=int((steady+time.Minute-1)/time.Minute)
	total:=0;for _,count:=range b.counts {total+=count}
	peak:=peakNear(b.axes.Burst.Value)
	targets:=make([]int,minutes)
	if minutes==1 {if total!=peak {return errors.New("profiles schedule: burst minute exceeds the available stored messages")};targets[0]=peak} else {
		two:=peakNear(120*b.axes.Burst.TwoMinutePerS)
		if two==0 {two=2*peak-1}
		if total<two || two<peak || two>2*peak {return errors.New("profiles schedule: stored two-minute burst is infeasible")}
		targets[0],targets[1]=peak,two-peak
		if minutes==2 {if total!=two{return errors.New("profiles schedule: stores do not fit two complete burst minutes")}} else {weights:=make([]float64,minutes-2);for i:=range weights {weights[i]=float64(min(time.Minute,steady-time.Duration(i+2)*time.Minute))};copy(targets[2:],peakAllocate(total-two,weights))}
	}
	for i,count:=range targets {if count>peak || i>0 && count+targets[i-1]>peakNear(120*b.axes.Burst.TwoMinutePerS) && b.axes.Burst.TwoMinutePerS>0 {return errors.New("profiles schedule: burst is below the busiest minute required by stored_per_s_by_family")}}
	left:=slices.Clone(targets)
	for i:=range b.causes {cause:=&b.causes[i];if cause.pinned>=0 {cause.minutes=make([]int,minutes);cause.minutes[cause.pinned]=cause.count;left[cause.pinned]-=cause.count}}
	for _,count:=range left {if count<0 {return errors.New("physical schedule: pinned causal stores exceed minute capacity")}}
	for i:=range b.causes {cause:=&b.causes[i];if cause.pinned>=0 {continue};weights:=make([]float64,minutes);for j,count:=range left {weights[j]=float64(count)};cause.minutes=peakAllocate(cause.count,weights);for j,count:=range cause.minutes {left[j]-=count;if left[j]<0{return errors.New("physical schedule: causal store transport exceeds minute capacity")}}}
	for _,count:=range left {if count!=0{return errors.New("physical schedule: causal stores do not conserve the complete family budget")}}
	return nil
}

func (b *peakBuilder) assignFollowers(direct int,fanout bool) error {
	total:=0;for _,count:=range b.counts {total+=count}
	buckets:=b.axes.RecipientsPerMessageByKind.Value[RecipientSession]
	shares:=make([]float64,len(buckets));for i,bucket:=range buckets {shares[i]=bucket.Share}
	counts:=peakAllocate(total/b.unit,shares);rows:=map[int]int{}
	for i,bucket:=range buckets {if bucket.Recipients>0 {rows[peakNear(bucket.Recipients)]+=counts[i]*b.unit}}
	if fanout {rows[1]=direct;rows[5]-=direct/5}
	rows[1]-=direct
	if rows[1]<0 {return errors.New("physical schedule: direct sends exceed one-session stores")}
	var eligible []int
	for _,session:=range b.s.Sessions {if session.Topics>1 && len(b.topics[session.ID])<session.Topics {eligible=append(eligible,session.ID)}}
	eligible=peakSpread(eligible)
	copies:=0;for size,count:=range rows {if count>0 {copies+=size*count}}
	groups:=map[int]int{};demand:=0
	for _,size:=range slices.Sorted(maps.Keys(rows)) {count:=rows[size];if count<=0 {continue};groups[size]=min(count/b.unit,max(1,len(eligible)/b.unit*count/max(1,copies)));demand+=size*groups[size]}
	limit:=len(eligible)/b.unit
	for demand>limit {changed:=false;for _,size:=range slices.SortedFunc(maps.Keys(groups),func(a,c int)int{return cmp.Compare(c,a)}) {if groups[size]>1 {groups[size]--;demand-=size;changed=true;break}};if !changed{return errors.New("physical schedule: distinct follower identities cannot fit every cohort")}}
	for _,size:=range slices.Sorted(maps.Keys(groups)) {extra:=min(rows[size]/b.unit-groups[size],(limit-demand)/size);groups[size]+=extra;demand+=extra*size}
	for size,count:=range groups {groups[size]=count*b.unit}
	pairLeft:=map[string]int{}
	for _,cause:=range b.causes {if cause.kind=="webhook" {pairLeft[cause.event+"/"+cause.action]=cause.count}}
	cursor,serial:=0,0
	for _,size:=range slices.Sorted(maps.Keys(groups)) {
		weights:=make([]float64,groups[size]);for i:=range weights {weights[i]=1}
		partition:=peakAllocate(rows[size],weights)
		if size==slices.Min(slices.Collect(maps.Keys(groups))) && len(partition)>1 {partition[0]=min(partition[0],b.counts["slack"]);weights=weights[1:];copy(partition[1:],peakAllocate(rows[size]-partition[0],weights))}
		for i,count:=range partition {
			if count<=0 || cursor+size>len(eligible) {return errors.New("physical schedule: reserved cohort has insufficient distinct followers")}
			ids:=slices.Clone(eligible[cursor:cursor+size]);cursor+=size;serial++
			subject:=""
			if serial==1 {subject=fmt.Sprintf("notifications.slack.TPROFILE.C%d.message",100000+serial)} else if serial%2==0 {
				best:="";for _,key:=range slices.Sorted(maps.Keys(pairLeft)) {if !strings.HasPrefix(key,"merge_group/") && pairLeft[key]>=count && (best=="" || pairLeft[key]>pairLeft[best]) {best=key}}
				if best!="" {event,action,_:=strings.Cut(best,"/");subject=peakWebhookSubject(event,action,100000+serial);pairLeft[best]-=count}
			}
			if subject=="" {subject=fmt.Sprintf("notifications.dispatch.issue.PROFILE1.PROFILE1-%d.updated",100000+serial)}
			b.follows[subject]=ids
			for _,id:=range ids {b.topics[id]=append(b.topics[id],subject)}
			b.causes=append(b.causes,peakCause{kind:"cohort",subject:subject,count:count,target:100000+serial})
			_ = i
		}
	}
	return nil
}

func peakSpread(ids []int) []int {
	out:=make([]int,len(ids));if len(ids)==0{return out}
	step:=977;gcd:=func(a,c int)int{for c!=0 {a,c=c,a%c};return a}
	for gcd(step,len(ids))!=1 {step+=2}
	for i:=range out {out[i]=ids[i*step%len(ids)]};return out
}

func peakGitHubCounts(notifying,total int)(map[string]int,map[string]int) {
	events:=[]string{"check_run","check_suite","issue_comment","issues","merge_group","pull_request","pull_request_review","pull_request_review_comment","push","workflow_run"}
	weights:=[]float64{.28,0,.04,.01*3/26,.01*23/26,.13,.06,.08,.10,.30}
	pub:=peakAllocate(notifying,weights)
	non:=peakAllocate(total-notifying,[]float64{16772,1603})
	arrivals,stored:=map[string]int{},map[string]int{}
	for i,event:=range events {stored[event]=pub[i];arrivals[event]=pub[i]}
	arrivals["check_run"]+=non[0];arrivals["check_suite"]+=non[1]
	return arrivals,stored
}

type peakAction struct {name string;weight float64;index int;weights []float64}
func (a peakAction) count(total int)int{return peakAllocate(total,a.weights)[a.index]}
func peakActions(event string,notifying bool) []peakAction {
	names:=[]string{"none"};weights:=[]float64{1}
	switch event {
	case "check_run":names=[]string{"completed"};weights=[]float64{545};if !notifying {names=[]string{"completed","created"};weights=[]float64{8386,8386}}
	case "check_suite":names=[]string{"completed","requested"};weights=[]float64{1553,50}
	case "workflow_run":names=[]string{"completed","in_progress","requested"};weights=[]float64{308,314,310}
	case "issue_comment":names=[]string{"created","deleted","edited"};weights=[]float64{62,8,3}
	case "issues":names=[]string{"closed","edited","opened"};weights=[]float64{1,1,1}
	case "merge_group":names=[]string{"checks_requested","destroyed"};weights=[]float64{10,13}
	case "pull_request":names=[]string{"closed","dequeued","edited","enqueued","labeled","opened","ready_for_review","review_requested","synchronize"};weights=[]float64{16,12,158,8,3,8,1,2,74}
	case "pull_request_review":names=[]string{"dismissed","edited","submitted"};weights=[]float64{2,5,122}
	case "pull_request_review_comment":names=[]string{"created"}
	}
	out:=make([]peakAction,len(names));for i,name:=range names {out[i]=peakAction{name:name,weight:weights[i],index:i,weights:weights}};return out
}

func peakWebhookSubject(event,action string,target int) string {
	switch event {
	case "check_run":return fmt.Sprintf("%s.job.%d.completed",peakRepository,target)
	case "workflow_run":return fmt.Sprintf("%s.workflow.profile-%d_yaml.%s",peakRepository,target,action)
	case "push":return fmt.Sprintf("%s.push.branch.profile-%d",peakRepository,target)
	case "pull_request":return fmt.Sprintf("%s.pr.%d",peakRepository,target)
	case "pull_request_review":return fmt.Sprintf("%s.pr.%d.review",peakRepository,target)
	case "pull_request_review_comment":return fmt.Sprintf("%s.pr.%d.comment",peakRepository,target)
	case "issue_comment":return fmt.Sprintf("%s.issue.%d.comment",peakRepository,target)
	case "issues":return fmt.Sprintf("%s.issue.%d",peakRepository,target)
	case "merge_group":return peakRepository+".merge_group"
	}
	return ""
}
