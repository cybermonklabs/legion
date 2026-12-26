package delivery

type deliveryError string

func (e deliveryError) Error() string { return string(e) }

type deployNotInstalledError string

func (e deployNotInstalledError) Error() string { return string(e) }

func (deployNotInstalledError) Unwrap() error { return errTimelineNotStored }
