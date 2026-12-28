# The engine is Ringback's, and the calls themselves are made by PJSIP, which
# nobody offers ready-made for phones. Only the parts of it that calls need get
# compiled. Speech comes from sherpa-onnx, with a voice of Supertonic 3,
# Silero to notice when somebody speaks, Smart Turn (BSD) to notice when they
# are done, and NVIDIA's Parakeet to understand it.
# With little memory it's Moonshine, which mishears more.
need_python
need_pkg ca-certificates bzip2

say "Getting Ringback"
fetch "https://github.com/mohitbadwal/ringback/archive/dfadf47ef5f106079cb11d48daaa4da39825e140.tar.gz" \
	52c5842bb3fcb08b623a84e1d75ae71a0803dea6b172b5e50e9826b0a6028a81 ringback.tgz
rm -rf ringback && mkdir ringback
tar -xzf ringback.tgz -C ringback --strip-components=1
rm ringback.tgz
# It would accept anyone who claims to be Linphone's server.
sed -i 's/tls\.tlsConfig\.verifyServer = False/tls.tlsConfig.verifyServer = True; tls.tlsConfig.CaListFile = os.environ["VOICE_CA"]/' ringback/voice_agent.py
grep -q 'verifyServer = True; ' ringback/voice_agent.py || die "This isn't the Ringback that was expected."

say "Installing what it needs to speak and understand"
venv/bin/python -c '' 2>/dev/null || python3 -m venv --clear venv
venv/bin/python -m pip install --disable-pip-version-check --no-input --only-binary :all: \
	mcp==1.30.0 sherpa-onnx==1.13.8 websockets==17.4 'numpy>=2,<3'
# Without this one it only waits a little longer until it answers.
venv/bin/python -m pip install --disable-pip-version-check --no-input --only-binary :all: 'onnxruntime>=1.20,<2' 'numpy>=2,<3' ||
	echo "Going on without the part that notices early when you're done."
models=https://github.com/k2-fsa/sherpa-onnx/releases/download
# model NAME ADDRESS SHA256
model() {
	[ ! -f "models/$1/.done-$3" ] || return 0
	fetch "$2" "$3" model.tar.bz2
	rm -rf "models/$1" && mkdir -p "models/$1"
	tar -xjf model.tar.bz2 -C "models/$1" --strip-components=1
	rm model.tar.bz2
	touch "models/$1/.done-$3"
}
model voice "$models/tts-models/sherpa-onnx-supertonic-3-tts-int8-2026-05-11.tar.bz2" \
	82fa96f91c4ef8abaae3a14a3f4153facf88bed821d1f7331cec2700f432c427
rm -rf models/british voice robot names # there were more voices once, and a list of names
if [ "$(awk '/^MemTotal:/ { print int($2 / 1000) }' /proc/meminfo)" -ge 5000 ]; then
	model parakeet "$models/asr-models/sherpa-onnx-nemo-parakeet-unified-en-0.6b-int8-non-streaming.tar.bz2" \
		99f63605b3a85a54c250c0869670a687b7d6598a47bf2421515e1f839a76e150
	rm -rf models/ears
else
	model ears "$models/asr-models/sherpa-onnx-moonshine-base-en-int8.tar.bz2" \
		21870cecaa2e44e4e2bf63e02d1072bed183ccd10284871353bd9d24dad14e5e
	rm -rf models/parakeet
fi
[ -f models/vad.onnx ] || fetch "$models/asr-models/silero_vad.onnx" \
	9e2449e1087496d8d4caba907f23e0bd3f78d91fa552479bb9c23ac09cbb1fd6 models/vad.onnx
if [ ! -f models/turns/.done-3.2 ]; then
	# The model comes inside of Pipecat, of which nothing else is needed.
	fetch "https://files.pythonhosted.org/packages/30/5b/65af97703819852bc90263a9e9461b037344afc896a74b4f532deef0d5ca/pipecat_ai-1.19.0-py3-none-any.whl" \
		c64cb496400753d764db4695a5ca0fc5d3280d069112ae26d64286c1a9ca2d19 pipecat.zip
	rm -rf models/turns && mkdir -p models/turns
	venv/bin/python - <<'END'
import zipfile
with zipfile.ZipFile("pipecat.zip") as z:
    for name, path in (("model.onnx", "pipecat/audio/turn/smart_turn/data/smart-turn-v3.2-cpu.onnx"),
                       ("features.py", "pipecat/audio/turn/smart_turn/_whisper_features.py"),
                       ("LICENSE", "pipecat_ai-1.19.0.dist-info/licenses/LICENSE")):
        with open("models/turns/" + name, "wb") as f:
            f.write(z.read(path))
END
	rm pipecat.zip
	touch models/turns/.done-3.2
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
say "Done. Open Ringback to sign in to Linphone."
