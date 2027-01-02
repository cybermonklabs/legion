set -u
cd "$(dirname "$0")"; export OPENBLAS_NUM_THREADS=1 OMP_NUM_THREADS=1
have() { python3 -c 'import numpy; print("numpy",numpy.__version__)' 2>/dev/null; }
have || { python3 -m venv v && v/bin/pip install -q numpy==2.3.5 && PATH=$PWD/v/bin:$PATH; }
have || { python3 -m pip install -q --target "$PWD/t" numpy==2.3.5 && export PYTHONPATH=$PWD/t; }
have || { python3 -m pip install -q --break-system-packages --target "$PWD/t" numpy && export PYTHONPATH=$PWD/t; }
have || { curl -LsSf https://astral.sh/uv/0.9.17/install.sh | UV_INSTALL_DIR=$PWD/u sh && u/uv venv -q w && u/uv pip install -q --python w/bin/python numpy==2.3.5 && PATH=$PWD/w/bin:$PATH; }
export PATH; have || { command -v python3 pip uv; python3 --version; env | grep -i 'proxy\|index' ; exit 9; }
mkdir -p o; : > jobs
for o in 0 125 250 375 500 625 750 875 1000 1125 1250 1375 1500 1625 1750 1875; do for c in "10 everywhere" "10 by share, long look back slower" "10 by share, short look back slower"; do echo "NOISE=noise3.json OFFSET=$o python3 plan9.py 125 '$c' > 'o/c-$c-$o.txt' 2>&1" >> jobs; done; done
for o in 0 125 250 375 500 625 750 875; do for c in "expected" "3" "5" "equal" "10 cold alone only" "10 cold eight only" "20 in the rows over 7 days only" "20 in the rows up to 7 days only"; do echo "NOISE=noise3.json OFFSET=$o python3 plan9.py 125 '$c' > 'o/c-$c-$o.txt' 2>&1" >> jobs; done; done
xargs -P "${CPUS:-16}" -d "\n" -n 1 bash -c < jobs
for f in o/*.txt; do echo "FILE $f"; cat "$f"; done
