import difflib
R='/legion/scratch/tmp/i7055/move/'
def mut(name,why,test,f,a,b):
    f='packages/envoy/'+f
    s=open(R+f).read(); assert s.count(a)==1,(name,s.count(a))
    d=''.join(difflib.unified_diff(s.splitlines(1),s.replace(a,b).splitlines(1),'a/'+f,'b/'+f,n=3))
    open(R+f'packages/envoy/internal/cipher/natscallout/testdata/mutants/{name}.patch','w').write(f'# {name}: {why}\n# package: ./internal/cipher/natscallout/\n# must fail: {test}\n'+d)
reach='TestTheLoginThatMovesTheLogReachesTheMovedStoresAlone'
mut('nats-log-move-without-the-readers','the login that moves the log may make no reader that belongs to another program.',reach,'internal/cipher/natscallout/decide.go','		return natsgrant.LogMoveOwner()\n','		return natsgrant.ConsumerOwner{}\n')
mut('nats-log-move-deletes-readers-of-others','the login that moves the log may delete a reader that belongs to another program.',reach,'natsgrant/protected.go','	case ownerLogMove:\n		return consumerCreate | consumerReset\n','	case ownerLogMove:\n		return consumerCreate | consumerReset | consumerDelete\n')
mut('nats-log-move-answers-where-the-operator-listens','the answers to the move come where the operator\'s login listens too.','TestNoOtherLoginHearsTheAnswersOfTheLoginThatMovesTheLog','natsgrant/log_move.go','const LogMoveInbox = ReplyRoot + "._log_move"\n','const LogMoveInbox = OperatorInbox\n')
