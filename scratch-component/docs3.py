root='/legion/scratch/tmp/impl/component/'
def once(s,a,c):
    assert s.count(a)==1,(a[:80],s.count(a)); return s.replace(a,c)
P='packages/envoy/infra/ARCHITECTURE.md'
s=open(root+'main/'+P).read()
a='''  A replica has to stay ready for 30 seconds before the next one goes, because the program can end itself in its first 15.
'''
s=once(s,a,a+'''
- `gcp:EnvoyLogin` stands beside the hub too, because its program also answers hubs that this component library did not make.
  It takes the hub's own `authCallout` and the user's entry, so that the program compares its keys with the public keys that the hub has.
  `core.EnvoyLoginConfig` holds what is the same on every platform: the copies, the ports and times of a rollout, the tokens, the settings, and the command that makes the tables where there is no Cipher.
  The seeds are files, and the address of the database is an entry of a Secret or, where it holds no password, a plain setting. So `EnvoyLoginWorkload.Env` gives each setting as a value or as the name of an entry.
  The tokens with which services sign in to the hub are those of Kubernetes or those of AWS roles, and `gcp:EnvoyLogin` always takes the first.
  `core` takes the names of the program's settings from Envoy's `internal/envoylogin/settingnames`, which imports nothing.
  The package that reads the settings would make Cipher's configuration, and with it each change there, an input of this module's releases.
''')
open(root+'tree/'+P,'w').write(s)
F='packages/envoy/.changes/unreleased/INFRA-9351-login-component-Added-20270102-063000.yaml'
open(root+'tree/'+F,'w').write('''kind: Added
body: |-
  **The component `gcp:EnvoyLogin` runs `envoy-login` on GKE.** The program answers the sign-ins at a NATS hub that has an auth service, beside Cipher or with a sign-in service of your own. The component makes its Deployment, its Service and its tokens, and gives it the settings. `packages/envoy/infra/README.md` ("Deploy the login") lists the inputs and the order of the first deploy, and `packages/envoy/deploy/README.md` has the settings for a hub without the component.
time: 2027-01-02T06:30:00Z
custom:
  Issue: INFRA-9351
''')
