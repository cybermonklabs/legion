import importlib
import os
import sys

sys.path.insert(0, os.environ["TOOLS_DIR"])
plugin = importlib.import_module(sys.argv[1])
