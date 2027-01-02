set -u
cd "$(dirname "$0")"; export OPENBLAS_NUM_THREADS=1 OMP_NUM_THREADS=1 NOISE=noise3.json
have() { python3 -c 'import numpy; print("numpy",numpy.__version__)' 2>/dev/null; }
have || { python3 -m venv v && v/bin/pip install -q numpy==2.3.5 && PATH=$PWD/v/bin:$PATH; }
have || { python3 -m pip install -q --target "$PWD/t" numpy==2.3.5 && export PYTHONPATH=$PWD/t; }
have || { curl -LsSf https://astral.sh/uv/0.9.17/install.sh | UV_INSTALL_DIR=$PWD/u sh && u/uv venv -q w && u/uv pip install -q --python w/bin/python numpy==2.3.5 && PATH=$PWD/w/bin:$PATH; }
export PATH; have || { command -v python3 pip uv; exit 9; }
mkdir -p o; : > jobs; echo "python3 plan12.py 1500 > o/limits.txt 2>&1" >> jobs
for o in $(seq 0 250 1750); do for c in "equal" "3" "5" "7" "10" "12" "15" "20" "30" "0, slowest tenth 20" "3, slowest tenth 20" "3, slowest tenth 30"; do echo "OFFSET=$o python3 plan13.py 250 '$c' > 'o/short-$c-$o.txt' 2>&1" >> jobs; done; done
for o in $(seq 0 20 380); do for c in "expected" "3" "5" "7" "equal" "10 everywhere" "10 cold eight only" "10 cold alone only"; do echo "OFFSET=$o python3 plan11.py 20 '$c' > 'o/pairs-$c-$o.txt' 2>&1" >> jobs; done; done
xargs -P "${CPUS:-16}" -d "\n" -n 1 bash -c < jobs
for f in o/*.txt; do echo "FILE $f"; cat "$f"; done
