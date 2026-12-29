package natslayout

import "errors"

const OldHubAPI = "$JS.OLD.API"

const HubLinkAccount = "HUB_LINK"

const HubLinkPort = 7422

const HubLinkSeedVariable = "NATS_HUB_LINK_SEED"

func MirrorDelivery(stream string) string { return "MIRROR." + stream }

var errNotBuilt = errors.New("not built")

func CloseHub(conf, linkKey string) (string, error) { return conf, nil }

func OpenHub(conf string) (string, error) { return conf, nil }

func HubLinkKey(conf string) (string, error) { return "", errNotBuilt }

func LinkOldHub(conf, address string) (string, error) { return conf, nil }

func UnlinkOldHub(conf string) (string, error) { return conf, nil }
