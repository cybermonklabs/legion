package direct // want package:`\Q2 declarations: GET "/api/v1/users" (*api.server).listUsers; row POST "/items" (*api.server).createItemV2 scopes=person\E}$`

import "github.com/sjawhar/envoy/internal/dispatch/api"

// Version is api's, so the package imports it.
const Version = api.Version
