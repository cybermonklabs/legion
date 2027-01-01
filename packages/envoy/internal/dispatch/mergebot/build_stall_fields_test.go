package mergebot

import "time"

// stallStartKinds are the journal kinds that show that a Job of a push started: the manager
// admitted it, or a worker holds a copy of it or a pod of it. A stalled end refuses such a push.
var stallStartKinds = []string{BuildJobAdmitted, BuildJobWorker, BuildPodSeen, BuildPodEnd}

func stampBuildRead(p *StagingPush, at time.Time) { p.BuildReadAt = at }
