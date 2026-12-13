# A day whose daemon.project is ACME while its samples name the legion-go-INFRA-* consumers,
# judged for INFRA: the project rule's own control.
include "samples"; day | map(.consumers |= map(.name |= sub("-ACME-"; "-INFRA-")))
