#!/bin/sh
# Builds the public demo: the real web UI with a pretend server
# (web/demo-mock.js) in front of it. Usage: scripts/build-demo.sh OUTDIR
set -eu
cd "$(dirname "$0")/.."
out=${1:?where to put it}
mkdir -p "$out"
cp -r web/. "$out/"
sed -i 's|<!-- demo -->|<script defer src="demo-mock.js"></script>|' "$out/index.html"
grep -q demo-mock.js "$out/index.html"
# The store shows the same apps as the real one.
python3 - "$out/store.json" <<'PY'
import glob, json, os, sys
apps = [dict(json.load(open(f)), id=os.path.basename(os.path.dirname(f))) for f in glob.glob("internal/catalog/apps/*/app.json")]
json.dump(sorted(apps, key=lambda a: a["order"]), open(sys.argv[1], "w"))
PY
