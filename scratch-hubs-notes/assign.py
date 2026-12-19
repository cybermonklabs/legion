# line ranges (inclusive start line of declaration keyword region per scout) -> module
R = [
 (19,304,'identity'),
 (305,311,'issues'),          # DeliveryRankCutoverActor
 (312,335,'identity'),
 (336,353,'projects'),        # Viewer, ServerViewer, ServerReader
 (354,445,'identity'),
 (446,510,'documents'),       # Anchor, DecodeAnchor
 (511,526,'posts'),           # DeletedPostMark
 (527,537,'documents'),       # AnchorInput
 (538,748,'projects'),
 (749,768,'github'),
 (769,780,'projects'),        # GatedStep*
 (781,870,'priorities'),
 (871,898,'architecture'),
 (899,906,'issues'),          # ExternalLink
 (907,920,'architecture'),    # IssueComponents
 (921,1172,'issues'),
 (1173,1281,'search'),
 (1282,1297,'platform'),      # DispatchLimits
 (1298,1410,'search'),        # related-item check
 (1411,1494,'issues'),        # near-copy gate, IssueChild
 (1495,1600,'architecture'),
 (1601,1781,'documents'),
 (1782,1789,'graph'),         # ReferencesPublishedEventPayload
 (1790,1838,'documents'),
 (1839,2308,'checks'),
 (2309,2320,'outbox'),        # RoleUndeliveredEventType
 (2321,2327,'posts'),         # SystemMessage
 (2328,2354,'outbox'),
 (2355,2650,'documents'),
 (2651,2847,'asks'),
 (2848,2857,'posts'),         # ThreadFollowerEventPayload
 (2858,2902,'asks'),
 (2903,2911,'graph'),         # NewReferenceChangesPayload
 (2912,2943,'asks'),
 (2944,3053,'issues'),
 (3054,3173,'asks'),
 (3174,3192,'documents'),
 (3193,3337,'asks'),
 (3338,3359,'posts'),
 (3360,3368,'documents'),     # ApprovalGateLine
 (3369,3492,'agents'),
 (3493,3536,'asks'),
 (3537,3627,'posts'),
 (3628,3633,'agents'),        # PersonWordsEventTypesSQL
 (3634,3825,'posts'),
 (3826,3833,'outbox'),        # OwedTopicFamily
 (3834,4154,'posts'),
 (4155,4164,'search'),        # Block embedding consts
 (4165,4170,'posts'),         # Suggestion
 (4171,4238,'-'),             # ReferenceChanges family (every module)
 (4239,4266,'-'),             # EventBody
 (4267,4500,'posts'),
 (4501,4509,'agents'),
 (4510,4530,'priorities'),
 (4531,4543,'posts'),
 (4544,4584,'posts'),
 (4585,4815,'legion'),
 (4816,4970,'graph'),
 (4971,4979,'going'),         # GraphFrame
 (4980,5100,'graph'),
 (5101,5107,'documents'),
 (5108,5128,'-'),             # Event
 (5129,5172,'documents'),
 (5173,5300,'issues'),
]
def mod(line):
    for a,b,m in R:
        if a<=line<=b: return m
    return '?'
runs=[]
for l in open('model-decls.txt'):
    rng,name=l.split(' ',1); name=name.strip().split(' ')[0]
    s,e=map(int,rng.split('-'))
    # use the keyword line: doc start may precede; take e for safety? use s+1 heuristic: take midpoint
    m=mod(s)
    if not runs or runs[-1][0]!=m: runs.append([m,name,s])
print(len(runs))
for m,name,s in runs: print(s, m, name)
