import dataclasses
import json
import os
import sys
from pathlib import Path

from host_driver import Host


def main():
    os.umask(0o077)
    name, plugin, scratch, bun = sys.argv[1:]
    config = json.loads(sys.stdin.readline())
    host = Host(name, plugin, Path(scratch), bun)
    try:
        host.connect(config['url'], token=config['token'])
        print(json.dumps({'ready': True}), flush=True)
        for line in sys.stdin:
            result = host.command(json.loads(line))
            print(json.dumps(dataclasses.asdict(result)), flush=True)
    finally:
        host.close()


if __name__ == '__main__':
    main()
