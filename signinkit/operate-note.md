For operate.md, with the two settings (INFRA-9351 plan v12, login page v84):
- A stack sets ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS and ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS only once Cipher's own part is off at each copy.
- If somebody switches Cipher's part on again before the new keys, programs are out until it is off.
