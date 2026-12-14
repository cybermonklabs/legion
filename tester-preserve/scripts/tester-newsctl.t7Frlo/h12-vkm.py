import base64, hashlib, json, os, pathlib, re, subprocess, sys, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
DATA=json.loads(zlib.decompress(base64.b64decode('eNq9emmzolqW9l8xMvrbqZMyinRFfwBURAHFCaGj3hMMm0GZZBClov77uzZ6Mk8Ot/rem7c7I06K7LX2mp+1tvDPT65ToU//OfjkIYckfNdlWYSYsUewFBuMERt4iAtGxJgcO57Ljlji098Gn+oS9TyU5yGK40ieZ7kRy49cnkMk6XMcGvOuw7mUR3Iux40xj9tkfoLe3BGDOZW7SGmxmDlHI7SyQ2PLt0SKyZNtTm+avImt0560zT2xkrVW3ymkfYoS3bRP9s5P9ZPAaLsosiiF1E/7VpHtAklR58v83d6eR4q8KNwU9t2KJ1eeFe7W75T5IrGpBGgOd9s0Qk/mz+pRTzxaL1yKCR2TPVnHRWMdN/13Xx6HznHTKTJPu7EYealPuuah8SUxsrNN4sUi4cj7EO7dbQo+KQuuQVaYM/rk3OoTo9NSPbVPAqFNFmd9oidWatH67szonUXZuyi2dptUlxVSO2m3Xr9MuzryIbLn2tWVD5lj8o1KJKtNshDVnXHTdlpjUXzjzxdXVyIphyJqNz3Q3v2D38K81Tvjpk9CAuhJe7JntRT7b99Zp2m72u1puEdZqQHfPQb+WuzPPy3/YX9tUYdI24lnK1WW9sTCcm8WNYu1LkksiJmdajd759HwCfqdaWun0HqXnDRzT4J/4tVWhLjYnUpFiWVu4POG43V1Y36xO9tbY0uAPdNOTfWrm23uLtXWflrXqqnnjnk7e+mhgWuQNW1teRFLYWEYe10V8L8Q/kRzPzvGXmlL3K4y2un0yAXKgWPl2EPybW6EobOQNtMQhUa0edndpOXiwDndZUhyQrQbC6rH1d1pdrFTRTRuItKrtbFX2i4WcoNk6cuCvpxmk/PUNNr6lNm7WZ1kl7vAiG183hmo0tabqTJC/PIkSPKKN5ijQan0aunqWZqqDiU2h22R+eppqGgscTpu42FDGkPu6kuNu3Hv2cYpG2I/4u4ceQnIU3jmHTE8C6XgrnTL425lWb9cgptH7+4v61JgfYlfdi+rjHacM6Ouhvq6uS4P23K6m/lshzj55p2G88XmpqdrqiSyVjw7t+aK8mk4I5lMvUq+UizqkZHrh6PYSafDXRKSpXeUVGl/63yF0TxaWgrn3ErF6mxGl2xxseyFmFpFUZ3TeLS3kbr3I0O/v5DXWRhVeyNa7Y6b6TKsY6MS9op3eFlps3A3YzLhKLYGJShCOyO0eCPv7q2gJOFyeZvcR+PM4pfGaoG60VR64bnseDMTgVgsdtZwglZS0pXbyWq/lKPyIJrTYh+dpWBke/QtEikF1ZnvWsZLOJIydzfh5tSMknOuFeJutaBl+0CZZnNkNiQ9WjRZVc04n0GLu3vbIdUFZdJx7DULfk2nfOjo3IVd15s0q8WYNhGUynlfOomwcpzJUR0KVn7VLiOVnQuBQ039/XRNmtPYv3TdGi06t3XvE7RfTrZTanfSd4eiC8qgm8/W6oqhDy+kVdQ6pVnFMm8FltNWSdCKLkJnh9nL2jpEbbYxS7PaFEu/OF1FJltcp2slYY0bdbovHLrkvHm9aruhP5z56XrElBa74ylLbueibtCXsbGwRJO3wsVdffEly07m8W5UivVILbbz2FvdI34/LyYaqys138m5Js2qA7LYvLRXll+pHT0Kg2PBNolm1q0wmo31YuhJMw+g2djvjxNqOI8yw6dth++EcuLesI5tkmaSObL0cZLHbHM72sOXq3c95X4VGbtuUjXx4pSeS8ue7n3GIxszYXhhuhcm16AVgo7z6dly7eRHlQtzfSWtFy9EbSZBjBY3F/K0oOI0nRjeUl5pdHYnFN2YCgYrzOOrIKkak3l2crRthw2i+THI0xG6t8eajrBuM52pr8Z96W5V9TjMkx15dmjOzfKGcFyLWL/Mj8mEG6eJO61E+rjXs2AsxvH4XubXsyfypbUhDWN4sLYLqlxrPJPpV/Gq6CxUjuJd5Y7VFpMi0T3utHHu7DVINtbIpBzSs/Kl0k4O97Czh8KsZkebMjKs9kXkJH/m1M5NPhdUuhpDXNKxMY5Bj7mjKw6/uEQ32g1O5vAlNoc7NIzHL3yaV0PAqfo8OU9aIQlnLhkLmXJliUWU7tFifalkOm8SBS1aUREmwXA8ddtN09otsR8elqO0KRV+qU3loWx4i+P9pr+kAZPuUEvKs7baLK6a5Lctx8TqXo8D2qCZU2txfHxMWftSQA1PT4LeDdPRWMR/lU6ks8kk2Ehn7Z7FflnfrXr3cllRsjE/yEw1nKaXkxBTG5Hjo6g73oxjN2vcORDz11FHkUZar8LTCey3raHohMptqkBCSfOtw82ReJkR0XZCNtFkJKrQhFOhmNa3TX25LrQ8YaazeTsN3H1NhevbwTfGy5km1KSMwmswpII0fVk1L65+DTIa0TA4rGkxPtKmeIkuXlZ693sb661x2wpGbVtrlTqW2nG991anW5deRFXaHrj0suwK/lBUlzCT5zJkBKvvteFtItZWfbu0jXG11Zd7rYv2Qh3HmXXeN7NQZmh/TtnCbSkKKs/Jy2KhilTNrQJZnUzl2fxWXKy2K8UyqPkje40ofzmVzIWTV5eNPL9Q6yPZ8IpyPDEOSoejo5rSp+kqnK6Mxhld9TN7qijkCy8VkUVMs3kZzavh/1AHwjQU9OEwDUfOpBQjMdp68WK3WFSmGjLHitmudra6rQH9Lq6tk+LlSJ2MYTFs5aXaLZv4ZdPOqTqaH8QJf4iUzKnGHR171BgGKTqRQiaOyJUzTraUI740WbNnGG+2NS8WOxmC3cvtRRO0rp4su7Fg0lkhNzPxNGHm1YI4XMhy6mwzx+LaHpcn9wXaa37enrKyNNxTLa/k++VO6kOejasNrYZhMNGEbOap9FqQTOFwNRXJi4eZkcr2hjm/XFoXQYP6ane7uYoyJ2aTjaHmo0lMU2x23l5fJv72TrrZOkojNmd1brJ3h3o7vIzbBT2ZXGOlNqjF0J8E8Vo8XakFcpP0ksWesNUEev3ilq2M/1oBphF6PI29zcxj3KXBz7e6oAfnE1oXNnK6mbGV9/fVeLrpOOF4Fvx1NBVeXpqYVcMLJ7tckVHaceSC/Ryyi4SkUnOyW7ys19NlHZYsctLVyEnYhX31h1vbF1vJSUII3vy23Sl799pGu1vO8zJgvSvR8dBo/wtP5amTxQGqapjJ//kpzoqmfisc74zwjU/DBIVxng0rr3RqLxrWaTGsgRiVrxlqK69OPtfcrEzy4fWcvrrUq5enaVxXr/1Gn09VnmEZJSryKq7z8o43jeq6qP5zOAzjOmrcz8Ay9O4uKtM8OyeOWz2FfoZ1zBxXeeLUyH/zkjxDv6UVlu/lWV3mSfWZWfLr9DrEYvEOPeObj4o6AnYS7lxRGQex59SwTW84yEBgd4my3u4NcvwBcrxoUDrt4Lnv4GHc4EE2iIAGlX9/kEVONUA3BxxyH9QRGuAz1QDugS8GeO8n02esTk8HwkB1LEsoiiRGT3FV8/zWLw/qfOBkgzgD3RH8B1JrlBZ56ZT3gQyq4JXboELIB5agzNMvwv/eX5WoapI6zsJB0CTJAJ/aBujSOEkFy079vWV4vVexypvSww6powrrOMW6fSGOnCxE1SDPwNjeQBAAJn7R/cGNTYg+D/R8gDMGyMtBDjqVH5er52Z+LzXO4jp2krc2L8+w5dtj7Q0srnHi1GWDgCqIs99Jczq9VbVTN70JO3DHkwksKe59yLL83ZpegS9sfhwEb1WTps4jZb8ulijNawQfAfw5fh9A7Nmody2OLDg9qAaQxxCuvw8giQdJ9fpgG7y+4qypgKRuygxcBQrkTQ21MmihGmCDGAfFRwOiV6j33BtEp4iTPlnfkjir34K8TJ0aqrB6C50OJZC7XoxV0XMQ32R/61Mvq8AbXv10rlcinEDg3+rNaeqodw16MA0+LA5yt3Zi0O1vg6IEYfgC3SDn+isI4nvEBmsngwwD9bFLmwpnICyDByC/BkVTRQOsIwQGnPuvr0mF3Vb1RRc2sY/w5X9/EuSpvtt+Tn2sqrTSdxtF3O8UXX7e8nOv6pEHZOFb/8AWOWA4uMDJ/LcIJQVc473++QlnFjYM45gDsR360CQBL7A1JQTx/TsIj8PsDSPZ57BHiuqeugAgvUpgmJvfPj+IpEeWYJrn/QrVdYJ04P30D7Dud0jF2RckeTtEQYC8+mcyt7VT1pu87e8/r1fZOnGy3yukRF5e+sOnkj+R0ICfrnGFpMSJU91JUe/fL7c3AA/g5s/98irow9Fflqs2+8OWpqiE4oS0aJ3S/4k20yyEVPvck80eVJjkJ7dX2RTQ5/5h1anOQgiZKtSq02SApV+Xojzxt5DPJuiByj+sdYmbQYqqCpP9ttaO7wO+Vhug/hM58Njjx83xdn9Sb6d14voBinECumX/RndMKj3JPnhuW+cFePzLyi8F/Iseb7hyf6LM+zq2WXv4e9Pnb/UogLyo3pUBTXDNZzhh++3+fK2/4fTAwPFBK7xv3yXgljDpaXFprwJhW6NCWKI7TNPhM6WqDe7VqNpBC+1vVn2JfPqDvoJ+GiQxjALfOu23tPqqg1Cdkb/LNcymVP23ZyUodaWj27MghMzXEUw6cwTu+8vj+Bu6mVFeoTX0ViSYkGKr7D2VpplfKdUOXL/LZ9Dpqwg68sOEetVCBf0L59qf+jH6fe7rm8r19Yzur+/V+0r2g2q/4pZO9hi5nvOjos82witDkvTn5xaveIzEDK/v8vtEjBzMNWZ4gmFoygsCgiEon6GRG3AsP+ZGIzR2HSZgXJaiyY+/j48oRME2/njkOwFPO8GYcuEOQY8dlkaOSwQM6zEO25vxaKxfpq7//qMNDBdIPze+gcYUO+qV9hl2TDpjiuRQgHiPwDYQ/Bh8SIy8kTtGNEsHYx+xPoN40C8YIY8a0SxiOIcYUY9p8Jvh+HeHBsfzu3BQr31mvT4z6w/F5cH5k8AQHEMyY4akWZ/lKZcNWNolCZ7lfHbk+rTLjV2OAM0+BiZgKXLsIpceu2TguhyHRi6FAm/kB2N2RAUjL/B8D3l/MDC/3fl+FpwgoAmCZBA5JliXIUeUN/Y4OMlBTpDsmA8QSwX+GPEuGpMMBcY5AY6jG9AjH3KJ+IuDQ7/2beH1vdz/UHTemX4WIH8EkSE9x6V55HBB4JGI4wKP4HjOoTiOh+8sQbn8xwD5rO8DC837DOGP3TFLjMbI4yiWc0fUmIQsZQnGHzt/NkA/bZY/C5Ln+wHFeBRF+iMH/udoHgqHoEne8yBuHOO7NDtmKeQSCEqG4XGEaI/2xg4Dacf9UpD+9eW5WR+MdwD/Y+fyd3z8EprPzy0fEXpHijEb+ARLUxxUD8+BYjRCYwo/1RsxkJwcEXAeQfs+GvsU648Q7bAMHVA8y3q+84i3e6/7gR7cRPS6VwWUUN+o4/6s9HN0xoQwfj7PAt/S9DGBU1vPHuZ9C/r0t689rGf5/AM09mxwFMJc/+9Xuvp/PI7sYAf+DSJw4qSX+EuDwj8+blk17pd55mv+PZ+S2nKS2jGMuKZf4CePKi1GFlVHNnXoVGoT2SaJn5AVLn4imbKRK/FnyzzULsVcbfnQOabfHCk28WmtsalxaMV8a5l6aZl+4t2/0jomS9j46afZAt8scfGTPwr2pJLMTfjGPvqdmvpXKU0a2JdRJlZnTw6JtVMaNcVPNo3WSq1Q2wmtfjIIKSZqdfvL+i6X96pUZOXqybOTQ80y+6h90C9p8NNcN51VH/Y+20e9sKGiHk9G2cxtC8GQhFrfGaw68cJltydW25ZWpqKgyDbpplq4nCvhMuVJX15ckXQOPepA+PIt2fV7RCd/Hob9k0+w3ZfYiUthf0WEKol3KPbQSw8nl16c1fNzj9ni6t/b0MdPVbdiB5+FFAsLyUgKOxYTL1NCZUeEbppUyrxaKsIZr93t44b0UiaEWNyf9Dz48rk2I8E2Qj3rlWUmtTLB/LPaNo3lsgX+wzhcb0WIIZnYQh5KxnnhHQ+Jb+4rBfzkxcII1mnQs7TTG+jH7nx5dvd7XXsbQZcNg21Ss0UC9t7tuQb3dMI6LkBu0nn0IVHPcPDdttjmm28eOl9qQQ+eXhoPmY5p9for0pRXZLZwJZF72AL6pOBXyLNenzD/r8dc+lNs+H5U+CtB4ksX+BEmfmnM/ndg8Wvz+/8qZHxICb6G0GX2gU/hHg1hP+Oy/10lSPtXL61TV+ZplSJhbz85UvbVy/zIS42+nAFmoDzDUOuUTj8pd/3ONKuJQOo7gbFi4aZNBEqfGEt1S9SKPP1LZP5uCPkdexlTIVR30xbg46ZJQglwB5Ci3L6BEnkfLs8HoAeo3J6fL4gc5Hd/LmWdQJJ4+gIh5/6FhgTNjb78lLmYIYndIygr7y7uraNe7ikd9IcynotQVsUDGgAK7KPYmdQDDtRkgV/aWLhHsYIYJ318EwJDwt02gR9s2H2ny4FKCEfe3K2j3zz2xGWftA5+0WWuYd7Im4uJmxo5hjjnKBY2tArvjsufr+zDR/q68GidtHd56Bz1DmCn2VIHtodI6pas4veXcdgt/r41yRb0re2+9ShgG8BQ9wPvIzePygh8A/Zt+B5mjsRSNZLIBt0BEjuAwI8Ql6jp7GwD9II+vSzvW3h76LllDbDhAr7pYRw+C09OsN86+N44Zot1It1MA+iuFh7o54AP/Nnm6lCHBmh6GF+dCGgNt8gxiWb/Hc1SfkJmgn1QJBZt9G3gNyES/O/PIR8fLQLaAob/amGZG/yCSwdt6axMcuAhYW7b5yZJfvDBprdVlYQWdIMcYL6L2bm3w075uzIbY9u+xk7q/Xa3TDazt9/6Arcn3F58mS972d/wse/x6WmwXQ86glckJX7nlY7gD8iZ3mZoW/s+d/p6S7w4at/jcABe0Ps73dhnvPqW88UeaFGQD/tvYvRb7bXX4Yf2Wj3bK3xCPmGab/0McT2KLciCmv2ST4kNdfmRrrflWBMuVSfuKe/t/5DzH3xpNH3NbDG/j7+PvrMTY3SD2+mzBr5fh1HDx/lfYn0hNxqMH31MJPs3axwR+IUqLAva+rl/uWq3nU4rZbqIPGr/vN9fV8qs9+lIkWcd5O8d7DAcuMY1bR2hxmZ+juDapyJcmxNHhnjQGtDrOcgvMS4YgFeQi6I/yUOosQbGo3z50BfHJrZNwNR039eNN1d+0Hd1/0rz/YgEIx0ev2ZAV4FP+lyy0gPuVTCWHACnbwXOxX8zVvxwyP0/nyv+9E9kv2+6+PO/wP2fzRiRT80KX4b8JfmTIycVri03hlEdYv+X7dUWhZtCX5UERuu0m3VSWDVmOsvUWO20h9yZttrEInQhh6MK5NH2fz4a+TASO5RdQU5foWdGDn5ZNPUDi4oKF+OwyfzCzDGjoY8TIC87Uh9easTHrjPMFxLRaTutWm1h7uimHT7K4HnEzg6NdRdyeytcNsAL/MkS+nbvl+nXfX5p7pBtwDOir8HvRvjwiUUJ9rX97CPvWLSXI8CVw6xfm9fbJybm8AlHJfzS7+GMcaSfCwBXnscZwKZe3ugpF3BncwW+tseiLSt+iTnxwU+SuLXNWQcxe+DmEeyL2/AHfIlFoOdbD2QHRl5LZpIqMhxx9xAniDXGGhWOKhj3QZcf8Olx7EoqfCwLMBY/jl1XwCaxx2989PrQx1XQ7XkMyy26nz8I9BXj3+ecp//OS2WO/YmPRv/41/8HN0t1ZA==')))
BASE=DATA['base']
OUT=pathlib.Path('/work/artifacts/vkm-h5')
OUT.mkdir(parents=True,exist_ok=True)
jj=['jj','--config','user.name="Legion Tester"','--config','user.email="legion-reviewer[bot]@users.noreply.github.com"']
def checked(cmd):
    p=subprocess.run(cmd,capture_output=True,text=True)
    if p.returncode:
        raise RuntimeError(str(cmd[:4])+': '+p.stdout+p.stderr)
    return p.stdout.strip()
if checked(['git','rev-parse','HEAD'])!=BASE or checked(['git','rev-parse','HEAD^{tree}'])!=DATA['tree'] or checked(['git','status','--porcelain']):
    raise ValueError('wrong or dirty base')
print('SOURCE',BASE,'TREE',DATA['tree'],flush=True)
bundle=pathlib.Path('/work/tmp/vkm-controls.bundle')
blob=base64.b64decode(DATA['bundle_b64'])
if hashlib.sha256(blob).hexdigest()!=DATA['manifest']['bundle']['sha256']:
    raise ValueError('bundle hash mismatch')
bundle.write_bytes(blob)
(OUT/'controls.bundle').write_bytes(blob)
(OUT/'commit-manifest.json').write_text(json.dumps(DATA['manifest'],indent=2)+'\n')
checked(['git','bundle','verify',str(bundle)])
refs=['refs/heads/'+m['branch']+':refs/remotes/vkm-controls/'+m['branch'] for m in DATA['manifest']['controls'].values()]
checked(['git','fetch','--no-tags',str(bundle),*refs])
checked(jj+['git','init','--colocate','.'])
receipt={'head':BASE,'tree':DATA['tree'],'transport':'verified local Git bundle; no credentials or remote push needed','controls':{},'positive':{}}
def run(label,cmd,names,positive):
    print('COMMAND',label,json.dumps(cmd),flush=True)
    with (OUT/(label+'.jsonl')).open('w') as stream:
        p=subprocess.run(cmd,stdout=stream,stderr=subprocess.STDOUT,env={**os.environ,'GOMAXPROCS':'2'})
    text=(OUT/(label+'.jsonl')).read_text()
    (OUT/(label+'.process.json')).write_text(json.dumps({'exit':p.returncode})+'\n')
    events=[json.loads(line) for line in text.splitlines() if line.startswith('{')]
    if not events or any(e.get('Action') in ['skip','build-fail'] for e in events) or re.search(r'(?m)^panic:|\[build failed\]|\[setup failed\]',text):
        raise ValueError(label+': empty/skip/build/panic')
    action='pass' if positive else 'fail'
    if p.returncode!=(0 if positive else 1):
        raise ValueError(label+': wrong exit '+str(p.returncode))
    for name in names:
        if sum(e.get('Test')==name and e.get('Action')=='run' for e in events)!=1 or sum(e.get('Test')==name and e.get('Action')==action for e in events)!=1:
            raise ValueError(label+': missing test outcome '+name)
    if positive and any(e.get('Action')=='fail' for e in events):
        raise ValueError(label+': failed positive')
    for e in events:
        if e.get('OutputType')=='error':
            print('ASSERT',e['Output'].strip()[:1200],flush=True)
    return {'command':cmd,'exit':p.returncode,'tests':names}
# The check requires every committed control before the unmodified positives.
for c in DATA['spec']:
    m=DATA['manifest']['controls'][c['id']]
    line=checked(['git','show','-s','--format=%H %P %T',m['sha']]).split()
    if line!=[m['sha'],BASE,m['tree']]:
        raise ValueError('wrong committed control parent/tree: '+c['id'])
    paths=checked(['git','diff','--name-only',BASE,m['sha']]).splitlines()
    if paths!=m['changed_paths']:
        raise ValueError('wrong committed control paths')
    checked(jj+['new',m['sha']])
    if checked(['git','diff',m['sha'],'--name-only']):
        raise ValueError('working tree differs from committed control')
    (OUT/(c['id']+'.diff')).write_text(checked(['git','diff',BASE,m['sha']])+'\n')
    cmd=['go','-C','packages/daemon','test','-json','-p=1','-parallel=1','-count=1','-timeout=20m','-run',c['run'],*c['packages']]
    result=run(c['id'],cmd,c['expected_fail'],False)
    result.update({'commit':m['sha'],'parent':BASE,'tree':m['tree'],'paths':paths})
    receipt['controls'][c['id']]=result
    (OUT/'receipt.json').write_text(json.dumps(receipt,indent=2)+'\n')
    print('CONTROL-COMMIT',c['id'],m['sha'],'parent',BASE,'exit',result['exit'],flush=True)
checked(jj+['new',BASE])
if checked(['git','diff',BASE,'--name-only']):
    raise ValueError('source did not return to base')
positive={
 './internal/daemon/':['TestADesignNewsOfAStepAKeyedAgentWorksReachesThatAgentsClaim'],
 './internal/workflow/':['TestAMergeForwardMessageNamesTheClaimOfItsRolesStep','TestAKeyedAgentAskedToMergeIsAskedAgainAtItsNextLaunchAndNeverHeld','TestAKeyedAgentWhosePhaseAWaitOnChildrenEndsIsToldToFinishTheMergeItOwes','TestTheAgentOfAKeyGetsOneLandedMessageForAMergeThatLandsWhileItTests']}
for pkg,names in positive.items():
    cmd=['go','-C','packages/daemon','test','-json','-p=1','-parallel=1','-count=1','-timeout=20m','-run','^('+'|'.join(names)+')$',pkg]
    label='positive-'+pkg.strip('./').replace('/','-')
    receipt['positive'][pkg]=run(label,cmd,names,True)
    (OUT/'receipt.json').write_text(json.dumps(receipt,indent=2)+'\n')
    print('POSITIVE-QUALIFIED',pkg,flush=True)
receipt['restored']=not checked(['git','diff',BASE,'--name-only'])
(OUT/'receipt.json').write_text(json.dumps(receipt,indent=2)+'\n')
print('VKM-COMMITTED-CONTROLS-H5-QUALIFIED',BASE,flush=True)
