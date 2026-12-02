package indirect // want package:`\Q2 declarations: GET "/api/v1/users" (*api.server).listUsers; row POST "/items" (*api.server).createItemV2 scopes=person\E}$`

import "github.com/sjawhar/envoy/internal/direct"

// Version is direct's, so the package reaches api only through direct.
const Version = direct.Version
