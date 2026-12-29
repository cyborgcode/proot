# The engine is Ringback's, and the calls themselves are made by PJSIP, which
# nobody offers ready-made for phones. Only the parts of it that calls need get
# compiled. Gemini listens and speaks, so nothing here has to.
need_python
need_pkg ca-certificates

say "Getting Ringback"
fetch "https://github.com/mohitbadwal/ringback/archive/dfadf47ef5f106079cb11d48daaa4da39825e140.tar.gz" \
	52c5842bb3fcb08b623a84e1d75ae71a0803dea6b172b5e50e9826b0a6028a81 ringback.tgz
rm -rf ringback && mkdir ringback
tar -xzf ringback.tgz -C ringback --strip-components=1
rm ringback.tgz
# It would accept anyone who claims to be Linphone's server.
sed -i 's/tls\.tlsConfig\.verifyServer = False/tls.tlsConfig.verifyServer = True; tls.tlsConfig.CaListFile = os.environ["VOICE_CA"]/' ringback/voice_agent.py
grep -q 'verifyServer = True; ' ringback/voice_agent.py || die "This isn't the Ringback that was expected."

say "Installing what it needs to talk to Claude and Gemini"
venv/bin/python -c '' 2>/dev/null || python3 -m venv --clear venv
venv/bin/python -m pip install --disable-pip-version-check --no-input --only-binary :all: mcp==1.30.0 websockets==17.4
# Version 11 had a list of voices, and up to 12 they were recorded without their language.
rm -rf voices.json.gz voices
# Up to version 10, it also spoke and listened by itself, with a gigabyte of models.
if [ -d models ]; then
	rm -rf models robot names
	venv/bin/python -m pip uninstall --disable-pip-version-check -y sherpa-onnx sherpa-onnx-core onnxruntime numpy
fi

# Compiled for one version of Python, and with what the system had then.
pj=2.17
if [ "$(cat lib/version 2>/dev/null)" != "$pj" ] || ! PYTHONPATH=lib venv/bin/python -c 'import pjsua2' 2>/dev/null; then
	need_pkg gcc g++ make swig python3-dev libssl-dev libopus-dev
	say "Compiling the part that makes calls"
	echo "This takes a few minutes, and is quiet."
	fetch "https://github.com/pjsip/pjproject/archive/refs/tags/$pj.tar.gz" \
		065fe06c06788d97c35f563796d59f00ce52fe9558a52d7b490a042a966facce pj.tgz
	rm -rf pj lib && mkdir -p pj lib
	tar -xzf pj.tgz -C pj --strip-components=1
	rm pj.tgz
	sh compile.sh >compile.log 2>&1 || { tail -n 25 compile.log; die "That didn't work. The whole story is in $APP_DIR/compile.log"; }
	rm -rf pj compile.log
	PYTHONPATH=lib venv/bin/python -c 'import pjsua2'
	echo "$pj" >lib/version
fi
say "Done. Open Ringback to set it up."
