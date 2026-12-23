"""The store app Ringback: phone calls for Claude.

The calls themselves are the work of Ringback's engine, voice_agent.py. This
adds what it needs on a phone that is a server:

- Speech in both directions from models that stay in memory during a call.
  Ringback starts a program for every sentence, which takes seconds there.
- Its tools over HTTP, for the app Online to pass on to Claude.
- A page to sign in to Linphone and to try it.

All of it is on the socket $APP_SOCK, which only the owner's programs can open.
"""
import asyncio
import ctypes
import functools
import json
import os
import re
import shutil
import sys
import threading
import time
import wave
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(os.environ["APP_DIR"])
ACCOUNT = HERE / "account.json"
VOICE = HERE / "voice"  # the number of the voice that was chosen
ROBOT = HERE / "robot"  # exists if it should sound like one
BIG_EARS = HERE / "models/parakeet"  # understands more, but not everyone has the memory for it
TMP = HERE / "tmp"  # what's said in a call passes through here
shutil.rmtree(TMP, ignore_errors=True)
TMP.mkdir(mode=0o700)
os.environ["TMPDIR"] = str(TMP)
os.environ.setdefault("VOICE_CA", "/etc/ssl/certs/ca-certificates.crt")
sys.path[:0] = [str(HERE / "lib"), str(HERE / "ringback")]

import numpy  # noqa: E402
import sherpa_onnx  # noqa: E402
import uvicorn  # noqa: E402
import voice_agent  # noqa: E402
from mcp.server.fastmcp import FastMCP  # noqa: E402
from mcp.server.transport_security import TransportSecuritySettings  # noqa: E402
from starlette.responses import FileResponse, JSONResponse  # noqa: E402

PER_HOUR = 10    # calls, in case Claude or whoever has the key goes wild
FORGOTTEN = 120  # seconds without a word from Claude until we hang up
KEEP = 300       # seconds that the models stay in memory after a call
RATE = 48000     # of the sound in calls
VOICES = 11
PATIENCE = 6     # seconds that they may take until they begin to answer
LONGEST = 45     # seconds that they may speak before Claude gets to hear it
UNFINISHED = set("a an the and but or so because if then to of for from with in on at by my your his her their our its "
                 "this that is are was i i'm um uh erm hmm like maybe about when which who whether".split())
BRITISH = 10      # the last one is a model of its own
SAMPLE = "Hi, it's Claude. Your backup is done, and nothing needs your attention. Would you like to hear the details?"


def log(text):
    print(time.strftime("%b %e %H:%M"), "", text, flush=True)


class Endpoint(voice_agent.pj.Endpoint):
    """The engine's calls, set up for the best sound."""

    def libInit(self, config):
        # Or it leaves out what it takes for silence, and with that the soft
        # beginnings and ends of words.
        config.medConfig.noVad = True
        # Its mixer, which cuts off all sound above half of this. Ringback counts on
        # 16000, where every "s" gets dull; tail_rms and hear make up for that.
        config.medConfig.clockRate = RATE
        super().libInit(config)
        # The phone takes the first one it knows. By itself PJSIP would begin
        # with Speex, which Opus replaced long ago.
        best = ["opus/48000", "speex/16000", "G722/16000", "PCMU/8000", "PCMA/8000"]
        for codec in self.codecEnum2():
            place = [i for i, name in enumerate(best) if codec.codecId.startswith(name)]
            self.codecSetPriority(codec.codecId, 250 - 10 * place[0] if place else 0)
        opus = self.getCodecOpusConfig()
        opus.bit_rate = 32000  # more would hardly sound better, and be harder on weak Wi-Fi
        opus.complexity = 8
        opus.packet_loss = 25  # adds what it takes to patch small gaps
        self.setCodecOpusConfig(opus)


class Account(voice_agent.pj.Account):
    def create(self, config, *more):
        # Marks the sound as a call. Wi-Fi then lets it go before downloads.
        config.mediaConfig.transportConfig.qosType = voice_agent.pj.PJ_QOS_TYPE_VOICE
        super().create(config, *more)


voice_agent.pj.Endpoint = Endpoint
voice_agent.pj.Account = Account
tail_rms = voice_agent._tail_rms
voice_agent._tail_rms = lambda path, seconds=0.25: tail_rms(path, seconds * RATE / 16000)


# The models that listen want 16000 samples a second. What doesn't fit into that would become noise.
STEP = RATE // 16000
SOFTEN = numpy.arange(-16 * STEP, 16 * STEP + 1)
SOFTEN = numpy.sinc(SOFTEN / STEP * 0.92) * numpy.hanning(len(SOFTEN))
SOFTEN = (SOFTEN / SOFTEN.sum()).astype(numpy.float32)


def robotic(sound, rate):
    """A metallic touch, like a voice from a small speaker inside a machine."""
    # Without the deepest and highest sounds, as from a small speaker.
    waves = numpy.fft.rfft(sound)
    pitch = numpy.fft.rfftfreq(len(sound), 1 / rate)
    waves *= 1 / (1 + (180 / numpy.maximum(pitch, 1)) ** 4) / (1 + (pitch / 7000) ** 6)
    sound = numpy.fft.irfft(waves, len(sound)).astype(numpy.float32)
    # Echoes too close together to be heard as such make it sound of metal.
    out = sound.copy()
    for ms, part in (7, 0.5), (11, 0.35), (17, 0.2):
        back = rate * ms // 1000
        if back < len(sound):
            out[back:] += part * sound[:-back]
    # And a slight buzz.
    hum = numpy.sin(2 * numpy.pi * 55 * numpy.arange(len(out)) / rate)
    return (out * (0.8 + 0.2 * hum)).astype(numpy.float32)


class Speech:
    """Speaks and understands, with models that are loaded when needed."""

    def __init__(self):
        self.lock = threading.Lock()
        self.ears = self.speaker = None
        self.early = {}  # what is being prepared: text -> a future file
        # In a call, sending the sound comes first. The models' own threads inherit this.
        self.pool = ThreadPoolExecutor(1, initializer=lambda: os.setpriority(
            os.PRIO_PROCESS, threading.get_native_id(), 10))
        self.steps = 5  # more sound better and take longer
        try:
            self.voice = int(VOICE.read_text()) % VOICES
        except (OSError, ValueError):
            self.voice = 0

        self.robot = ROBOT.exists()

    def choose(self, voice=None, robot=None):
        if voice is not None:
            self.voice = voice
            VOICE.write_text(str(voice))
        if robot is not None:
            self.robot = robot
            ROBOT.touch() if robot else ROBOT.unlink(missing_ok=True)

    def load(self, voice=None):
        """The models that speak and listen. Of those that speak, there's only one at a time."""
        british = (self.voice if voice is None else voice) == BRITISH
        with self.lock:
            if self.ears is None:
                self.ears = self.parakeet() if BIG_EARS.exists() else self.moonshine()
            if self.speaker is None or self.speaker[0] != british:
                self.speaker = None
                self.speaker = (british, sherpa_onnx.OfflineTts(sherpa_onnx.OfflineTtsConfig(
                    model=self.british() if british else self.supertonic())))
            return self.speaker[1], self.ears

    @staticmethod
    def parakeet():
        return sherpa_onnx.OfflineRecognizer.from_transducer(
            encoder=str(BIG_EARS / "encoder.int8.onnx"), decoder=str(BIG_EARS / "decoder.int8.onnx"),
            joiner=str(BIG_EARS / "joiner.int8.onnx"), tokens=str(BIG_EARS / "tokens.txt"),
            num_threads=4, model_type="nemo_transducer")

    @staticmethod
    def moonshine():
        ears = HERE / "models/ears"
        return sherpa_onnx.OfflineRecognizer.from_moonshine(
            preprocessor=str(ears / "preprocess.onnx"), encoder=str(ears / "encode.int8.onnx"),
            uncached_decoder=str(ears / "uncached_decode.int8.onnx"),
            cached_decoder=str(ears / "cached_decode.int8.onnx"),
            tokens=str(ears / "tokens.txt"), num_threads=2)

    @staticmethod
    def supertonic():
        voice = HERE / "models/voice"
        return sherpa_onnx.OfflineTtsModelConfig(num_threads=2, supertonic=sherpa_onnx.OfflineTtsSupertonicModelConfig(
            duration_predictor=str(voice / "duration_predictor.int8.onnx"),
            text_encoder=str(voice / "text_encoder.int8.onnx"),
            vector_estimator=str(voice / "vector_estimator.int8.onnx"),
            vocoder=str(voice / "vocoder.int8.onnx"), tts_json=str(voice / "tts.json"),
            unicode_indexer=str(voice / "unicode_indexer.bin"), voice_style=str(voice / "voice.bin")))

    @staticmethod
    def british():
        voice = HERE / "models/british"
        return sherpa_onnx.OfflineTtsModelConfig(num_threads=2, vits=sherpa_onnx.OfflineTtsVitsModelConfig(
            model=str(voice / "en_GB-northern_english_male-medium.onnx"), tokens=str(voice / "tokens.txt"),
            data_dir=str(voice / "espeak-ng-data")))

    def unload(self):
        with self.lock:
            if self.ears or self.speaker:
                self.ears = self.speaker = None
                ctypes.CDLL(None).malloc_trim(0)  # or the memory stays with us, all of it

    def prepare(self, text):
        """Begins to turn a text into sound, one sentence after the other."""
        self.early[text] = [self.pool.submit(self.record, part) for part in sentences(text)]

    def parts(self, text):
        """The sentences, each with a recording that is ready or will be soon."""
        if text not in self.early:
            self.prepare(text)
        return list(zip(sentences(text), self.early.pop(text)))

    def drop(self, parts):
        for _, sound in parts:
            if not sound.cancel():
                sound.add_done_callback(lambda done: done.exception() or voice_agent._rm(done.result()))

    def record(self, text, voice=None):
        how = sherpa_onnx.GenerationConfig()
        voice = self.voice if voice is None else voice
        how.sid = 0 if voice == BRITISH else voice
        how.num_steps = self.steps
        how.speed = 1.05
        how.extra["lang"] = "en"
        speaker = self.load(voice)[0]
        started, samples, rate = time.time(), numpy.zeros(0, numpy.float32), 44100
        if re.search(r"\w", text):  # or there is nothing to say, like in "..."
            sound = speaker.generate(text, how)
            samples, rate = numpy.asarray(sound.samples, dtype=numpy.float32), sound.sample_rate or rate
        took, length = time.time() - started, len(samples) / rate
        if length > 1.5 and voice != BRITISH:  # which has no steps
            # As good as this server can do it without a long pause.
            self.steps = min(8, max(4, int(self.steps * 0.3 / (took / length))))
        if length > 0.1:
            # The model adds silence of its own, up to a second.
            level = numpy.abs(samples)
            loud = numpy.flatnonzero(level > level.max() * 0.02)
            samples = samples[max(0, loud[0] - rate // 25):loud[-1] + rate // 12]
            if self.robot:
                samples = robotic(samples, rate)
            # Every sentence equally loud: by its louder parts, without the pauses.
            parts = samples[:len(samples) // 1024 * 1024].reshape(-1, 1024)
            loud = float(numpy.percentile(numpy.sqrt((parts ** 2).mean(axis=1)), 80))
            samples = samples * min(0.16 / max(loud, 1e-4), 0.92 / max(float(abs(samples).max()), 1e-4))
        # The line needs a moment to begin, and a listener one between two sentences.
        samples = numpy.concatenate([numpy.zeros(rate // 8, numpy.float32), samples, numpy.zeros(rate // 5, numpy.float32)])
        path = voice_agent.tempfile.mktemp(suffix=".wav")
        with wave.open(path, "wb") as w:
            w.setnchannels(1)
            w.setsampwidth(2)
            w.setframerate(rate)
            w.writeframes((samples.clip(-1, 1) * 32767).astype("<i2").tobytes())
        return path

    def sample(self, voice):
        """A recording of a voice, to choose by."""
        path = TMP / f"sample-{voice}{'-robot' * self.robot}.wav"
        if not path.exists():
            os.replace(self.record(SAMPLE, voice), path)
        return path

    def hear(self, sound):
        """What was said in a recording. The models that understand speech get
        confused by silence, so another one finds the parts with speech first."""
        ears = self.load()[1]
        finder = voice_finder(longest=60 if BIG_EARS.exists() else 6)
        for i in range(0, len(sound), 512):
            finder.accept_waveform(sound[i:i + 512])
        finder.flush()
        parts = []
        while not finder.empty():
            start = finder.front.start
            parts.append((max(0, start - 4800), start + len(finder.front.samples) + 4800))
            finder.pop()
        if parts and BIG_EARS.exists():  # it understands more with everything around it
            parts = [(parts[0][0], parts[-1][1])]
        words = []
        for start, end in parts:
            stream = ears.create_stream()
            stream.accept_waveform(16000, sound[start:end])
            ears.decode_stream(stream)
            words.append(stream.result.text)
        text = " ".join(" ".join(words).split())
        return text if re.search(r"\w", text) else ""


def voice_finder(longest=60):
    """Tells speech from other sounds, however loud or quiet they are."""
    return sherpa_onnx.VoiceActivityDetector(sherpa_onnx.VadModelConfig(
        silero_vad=sherpa_onnx.SileroVadModelConfig(
            model=str(HERE / "models/vad.onnx"), threshold=0.4, min_silence_duration=0.3,
            min_speech_duration=0.1, max_speech_duration=longest),
        sample_rate=16000), buffer_size_in_seconds=90)


def sentences(text):
    """The text in parts that can be spoken one by one, so that the first is ready soon."""
    parts = []
    for part in re.split(r"(?<=[.?!])\s+", text.strip()):
        if parts and len(parts[-1]) < 20:  # too short to get the next one ready meanwhile
            parts[-1] += " " + part
        else:
            parts.append(part)
    return parts


def patience(text):
    """How many seconds of silence mean that they are done, and not looking for a word."""
    if re.findall(r"[\w']+", text.lower())[-1] in UNFINISHED:
        return 2.3
    return 0.8 if text[-1] in ".?!" else 1.3


speech = Speech()
voice_agent._tts_to_wav = speech.record


class Tape:
    """Records what comes from the phone, and can be read while it runs."""

    def __init__(self, line):
        self.path = voice_agent.tempfile.mktemp(suffix=".wav")
        self.line, self.at, self.rest = line, 44, numpy.zeros(0, numpy.float32)
        self.sound = numpy.zeros(0, numpy.float32)
        self.recorder = voice_agent.pj.AudioMediaRecorder()
        self.recorder.createRecorder(self.path)
        line.aud.startTransmit(self.recorder)

    def read(self):
        """Everything so far, as the models want it."""
        with open(self.path, "rb") as f:
            f.seek(self.at)
            raw = f.read()
        raw = raw[:len(raw) // 2 * 2]
        self.at += len(raw)
        new = numpy.concatenate([self.rest, numpy.frombuffer(raw, dtype="<i2").astype(numpy.float32) / 32768])
        count = (len(new) - len(SOFTEN) + 1) // STEP
        if count > 0:
            self.sound = numpy.concatenate([self.sound, numpy.convolve(new, SOFTEN, "valid")[:count * STEP:STEP]])
            new = new[count * STEP:]
        self.rest = new
        return self.sound

    def close(self):
        try:
            self.line.aud.stopTransmit(self.recorder)
        except Exception:  # the call is over
            pass
        self.recorder = None
        voice_agent._rm(self.path)


class Line(voice_agent.CallSession):
    """Ringback's call, which listens in its own way: from before its line is over
    until they are really done, by what is speech and not by what is loud."""

    tape = None
    answered = 0  # when Claude got their last answer
    players = ()  # those that are done, and when that was

    def fresh_tape(self):
        if self.tape:
            self.tape.close()
        self.tape = Tape(self) if self.connected and self.aud else None

    def measure(self):
        """How much sound got lost so far, in percent, and how unevenly it arrived, in ms."""
        try:
            sound = self.call.getStreamStat(0).rtcp
            for name, way in ("claude", sound.txStat), ("you", sound.rxStat):
                if way.pkt > 100:
                    self.pace["lost_" + name] = [100 * way.loss / (way.pkt + way.loss * (name == "you"))]
                    self.pace["uneven_" + name] = [way.jitterUsec.mean / 1000]
        except Exception:  # there's no sound yet, or no longer
            pass

    def hangup(self):
        self.measure()
        if self.tape:
            self.tape.close()
            self.tape = None
        super().hangup()

    def speak_interruptible(self, text, listen_after=True, **_):
        self._reg()
        asked = time.time()
        turn = {"ok": True, "ended": False, "interrupted": False, "spoken": text, "unsaid": "", "user": "", "before": ""}
        if not (self.connected and self.aud):
            return turn | {"ok": False, "ended": self.disconnected, "spoken": ""}
        if self.answered:
            self.pace["think"].append(asked - self.answered)
        if self.tape is None:
            self.fresh_tape()
        parts = speech.parts(text)
        # What they said while Claude was thinking.
        before = speech.pool.submit(speech.hear, self.tape.read())
        since = len(self.tape.sound)
        spoken, talked = self.play(parts, asked)
        now = len(self.tape.read())
        # They may have begun already.
        since = max(since, now - int(16000 * (talked + 0.7))) if talked else now
        if spoken is not None:
            turn |= {"interrupted": True, "spoken": spoken, "unsaid": " ".join(text.split()[len(spoken.split()):])}
        self.answered = 0
        if listen_after or talked:
            turn["user"] = self.listen_from(since)
            self.answered = time.time()
        turn["before"] = before.result()
        turn["ended"] = self.disconnected
        self.measure()
        self.fresh_tape()
        if turn["before"]:
            self.log.append({"who": "user", "text": turn["before"]})
        self.log.append({"who": "claude", "text": turn["spoken"], "interrupted": turn["interrupted"], "unsaid": turn["unsaid"]})
        if turn["user"]:
            self.log.append({"who": "user", "text": turn["user"]})
        return turn

    def speak(self, text):
        self._reg()
        if self.connected and self.aud:
            self.play(speech.parts(text), 0)

    def play(self, parts, asked):
        """Plays the sentences until the end, or until they interrupt. Returns what was said by
        then, if they did, and for how many seconds they have been talking by now."""
        pj = voice_agent.pj
        noticed = since = begun = None
        if self.tape is None:
            self.fresh_tape()
        said = []
        for i, (words, sound) in enumerate(parts):
            path = sound.result()
            length = voice_agent._wav_duration(path)
            player = pj.AudioMediaPlayer()
            player.createPlayer(path, pj.PJMEDIA_FILE_NO_LOOP)
            stopped, started = None, time.time()
            if not self.disconnected:
                player.startTransmit(self.aud)
            if begun is None:
                begun = started
                if self.log and asked:  # the first line was prepared while it rang
                    self.pace["speak"].append(begun - asked)
                time.sleep(0.4)
                # What comes back while we speak is no interruption.
                limit = min(max(voice_agent.BARGE_RMS_MIN, voice_agent._tail_rms(self.tape.path, 0.3) * 2),
                            voice_agent.RMS_CAP)
                noticed = voice_agent._BargeState(limit)
            while time.time() - started < length + (0.2 if i == len(parts) - 1 else 0) and not self.disconnected:
                time.sleep(0.08)
                if self.half_duplex or not asked:  # their phone sends our voice back, or it's the goodbye
                    continue
                now = time.time()
                level = voice_agent._tail_rms(self.tape.path)
                since = (since or now) if level > limit else None
                verdict = noticed.feed(now - begun, level)
                if verdict == "echo":  # too early to be an answer
                    self.half_duplex = True
                elif verdict == "barge":
                    stopped = now - started
                    break
            try:
                player.stopTransmit(self.aud)
            except Exception:  # the call is over
                pass
            # The engine still tells it that its sound is over, a moment later and from another
            # thread. If it were gone by then, everything would crash.
            self.players = [p for p in self.players if time.time() - p[0] < 5] + [(time.time(), player)]
            del player
            voice_agent._rm(path)
            if stopped is not None:
                words = words.split()
                said += words[:max(1, round(len(words) * min(1, stopped / max(length, 0.1))))]
            if stopped is not None or self.disconnected:
                speech.drop(parts[i + 1:])
                break
            said += words.split()
        if self.half_duplex:
            time.sleep(voice_agent.POST_SPEAK_DRAIN)
            since = None
        return " ".join(said) if stopped is not None else None, time.time() - since + 0.25 if since else 0

    def listen_from(self, begin):
        """What they say from there on. Waits longer if they seem to look for a word."""
        finder, fed = voice_finder(), begin
        first = last = guess = None  # where speech began and ended, and what it could be up to there
        kept, waited = [], begin
        while True:
            time.sleep(0.1)
            sound = self.tape.read()
            while fed + 512 <= len(sound):
                finder.accept_waveform(sound[fed:fed + 512])
                fed += 512
                if finder.is_speech_detected():
                    first, last = first or max(begin, fed - 8000), fed
            while not finder.empty():
                finder.pop()
            over = self.disconnected or fed - begin > LONGEST * 16000
            if first is None:
                if over or fed - waited > PATIENCE * 16000:
                    break
                continue
            if guess and last > guess[0]:  # they go on
                if guess[1].done() and guess[0] - first > 8 * 16000 and guess[1].result():
                    kept.append(guess[1].result())  # no need to work through it again
                    first = guess[0]
                guess = None
            quiet = (fed - last) / 16000
            if guess is None and (quiet > 0.1 or over):
                guess = last, speech.pool.submit(speech.hear, sound[first:])
            if guess and (over or guess[1].done()):
                text = guess[1].result()
                if over or text and quiet > patience(text):
                    kept.append(text)
                    self.pace["hear"].append(0.3 + (len(self.tape.read()) - last) / 16000)
                    break
                if not text:  # a cough, or a door
                    first, waited, guess = None, fed, None
        text = " ".join(t for t in kept if t)
        print(f"Listened for {(fed - begin) / 16000:.1f} s, understood {len(text.split())} words", flush=True)
        return text
voice_agent._wsrv_warm = lambda: None


class Call(voice_agent._Call):
    """Remembers why a call ended, for those who wonder."""

    def onCallState(self, prm):
        info = self.getInfo()
        self.session.code = info.lastStatusCode
        super().onCallState(prm)


voice_agent._Call = Call


def reason(code):
    if code in (401, 403, 407):
        return "Linphone didn't accept the username and password."
    if code == 404:
        return "Linphone doesn't know this username."
    if code in (408, 480):
        return "The phone couldn't be reached. Is it online, and signed in to the Linphone app?"
    if code in (486, 600, 603):
        return "The call was declined."
    if code >= 500:
        return f"Linphone's server couldn't be reached. Is this server online? (error {code})"
    return "Nobody picked up." if code < 300 else f"The call didn't go through (error {code})."


class Phone:
    """The one line there is. Everything about it happens on one thread, since
    the engine can't be used from several at once."""

    def __init__(self):
        self.thread = ThreadPoolExecutor(1)
        self.line = None
        self.busy = 0
        self.touched = 0.0
        self.calls = []
        self.pace = {}    # how long the parts of a pause took, in the last call
        self.now = ""     # what the page shows while it tries a call
        self.result = None
        self.user = ""
        if ACCOUNT.exists():
            account = json.loads(ACCOUNT.read_text())
            self.user = account["user"]
            voice_agent.SIP_USER, voice_agent.SIP_PASS = account["user"], account["password"]
            voice_agent.SIP_ID = voice_agent.SIP_CALLEE = f"sip:{account['user']}@sip.linphone.org"
            voice_agent.SIP_DISPLAY_NAME = voice_agent.SIP_DISPLAY_NAME or "Claude"

    async def do(self, fn, *args):
        self.busy += 1
        try:
            return await asyncio.get_running_loop().run_in_executor(self.thread, fn, *args)
        finally:
            self.busy -= 1
            self.touched = time.time()

    def talking(self):
        return bool(self.line and self.line.connected)

    # These run on the thread.

    def ring(self, words):
        """Calls, and returns what went wrong, if anything."""
        if not self.user:
            return "Nobody is signed in to Linphone on the server yet. Its owner can do that in phoned, in the app Ringback."
        if self.talking():
            return "There already is a call. Go on with converse, or end it with call_end."
        self.calls = [t for t in self.calls if t > time.time() - 3600]
        if len(self.calls) >= PER_HOUR:
            return f"That was too many calls: more than {PER_HOUR} an hour aren't possible."
        self.calls.append(time.time())
        speech.prepare(words)  # while it rings
        self.pace = {"hear": [], "think": [], "speak": []}
        if self.line is None:
            line = Line()
            line.start_lib()
            self.line = line
        self.line.log, self.line.code, self.line.pace, self.line.answered = [], 0, self.pace, 0
        log("Calling")
        try:
            answered = self.line.place_call(answer_timeout=40)
        except voice_agent.pj.Error as e:  # it couldn't even begin to call
            speech.drop(speech.parts(words))
            log(f"Couldn't call: {e.reason}")
            return f"The server couldn't reach Linphone. Is it online? ({e.reason})"
        if answered:
            log("Answered")
            return ""
        code = self.line.code
        self.line.hangup()  # or it would go on ringing
        speech.drop(speech.parts(words))
        log(reason(code))
        return reason(code)

    def turn(self, words, answer=True):
        return self.line.speak_interruptible(words, answer)

    def end(self, words=""):
        if self.talking():
            if words:
                self.line.speak(words)
                time.sleep(1)  # or the last word gets lost
            self.line.hangup()
            log("Hung up")

    def tidy(self):
        if self.talking() and time.time() - self.touched > FORGOTTEN:
            self.end("I have to go. Goodbye.")
        if not self.talking() and time.time() - self.touched > KEEP:
            speech.unload()

    def try_out(self):
        self.now = "Ringing"
        problem = self.ring("Hi, this is your server. Say something, and I will repeat it.")
        if problem:
            return {"ok": False, "text": problem}
        self.now = "Talking"
        heard = self.turn("Hi, this is your server. Say something, and I will repeat it.")["user"]
        self.end(f"You said: {heard} Everything works. Goodbye." if heard else "I didn't hear anything. Goodbye.")
        if heard:
            return {"ok": True, "text": f"It works. It heard: “{heard}”"}
        return {"ok": False, "text": "You picked up, but it didn't hear anything. "
                "May Linphone use the microphone? If you did hear the voice, try it again and speak right after it."}


phone = Phone()

mcp = FastMCP("ringback", stateless_http=True, log_level="WARNING", instructions=(
    "Calls the owner of this server on the phone. Use it only if they asked to be called, or for something urgent that "
    "they want to know about right away. First call_start, then converse for each turn, and call_end when you're done. "
    "Everything you say is read aloud, so keep it to one or two short sentences of plain English, without lists, links, "
    "code or long numbers. The line stays silent while you think, so look things up before you call, and answer at once "
    "in a call: call converse with your first thought instead of planning. "
    "A program writes down what they say, and it mishears words. If one doesn't fit, think of what sounds like it, and "
    "ask when it matters."),
    # The checks are for servers that a browser could reach.
    transport_security=TransportSecuritySettings(enable_dns_rebinding_protection=False))


def told(turn):
    """What happened in a turn, in words for Claude."""
    said = turn["user"]
    if turn["interrupted"]:
        text = f"They interrupted you after “{turn['spoken']}” with: “{said or '(unclear)'}”."
        if turn["unsaid"]:
            text += f" They didn't hear: “{turn['unsaid']}”."
    else:
        text = f"They said: “{said}”" if said else "They said nothing."
    if turn["before"]:
        text = f"While you were thinking, they said: “{turn['before']}”. Then you spoke. {text}"
    if turn.get("ended"):
        text += " Then they hung up. The call is over."
    return text


NO_CALL = "There is no call. They hung up, or it hasn't started: call_start starts one."


@mcp.tool()
async def call_start(opening_line: str) -> str:
    """Ring the owner's phone, say opening_line when they pick up, and return their answer.

    It rings for up to 40 seconds. Say who you are and why you're calling, in one or two short sentences.
    If they don't pick up, don't call again right away. Write to them instead.
    """
    def run():
        problem = phone.ring(opening_line)
        return f"No call. {problem}" if problem else told(phone.turn(opening_line))
    return await phone.do(run)


@mcp.tool()
async def converse(text: str, wait_for_answer: bool = True) -> str:
    """Say something in the call and return the answer. One or two short sentences.

    They hear nothing until you call this, so do it right away, without writing or planning anything first.
    If you have to look something up, say so with wait_for_answer=false. Then this returns as soon as it's said.
    They can interrupt you. Then this tells you what they didn't hear.
    """
    def run():
        if not phone.talking():
            return NO_CALL
        turn = phone.turn(text, wait_for_answer)
        if not (wait_for_answer or turn["user"] or turn["ended"]):
            return "Said. They are waiting for you to go on." + (
                f" Before that, they said: “{turn['before']}”." if turn["before"] else "")
        return told(turn)
    return await phone.do(run)


@mcp.tool()
async def call_end(closing_line: str = "") -> str:
    """Hang up, after saying closing_line if there is one. Always end a call with this."""
    def run():
        if not phone.talking():
            return NO_CALL
        phone.end(closing_line)
        return "The call is over."
    return await phone.do(run)


@mcp.tool()
async def get_conversation() -> str:
    """What was said in the current or the last call, on both sides."""
    lines = []
    for e in phone.line.log if phone.line else []:
        cut = f" (they didn't hear: {e['unsaid']})" if e.get("unsaid") else ""
        lines.append(("You: " if e["who"] == "claude" else "They: ") + e["text"] + cut)
    return "\n".join(lines) or "There was no call yet."


def state():
    return JSONResponse({"user": phone.user, "now": phone.now, "result": phone.result,
                         "voice": speech.voice, "robot": speech.robot,
                         "pace": {k: round(sum(v) / len(v), 1) for k, v in phone.pace.items() if v},
                         "talking": phone.talking() or phone.busy > 0}, headers={"Cache-Control": "no-store"})


@mcp.custom_route("/", methods=["GET"])
async def page(request):
    return FileResponse(HERE / "page.html", headers={
        "Cache-Control": "no-cache", "Referrer-Policy": "no-referrer",
        "Content-Security-Policy": "default-src 'none'; connect-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "
                                   "media-src 'self'"})


@mcp.custom_route("/state", methods=["GET"])
async def get_state(request):
    return state()


@mcp.custom_route("/account", methods=["POST"])
async def set_account(request):
    ask = await request.json()
    # People may paste the whole address.
    user = re.sub(r"^sips?:|@sip\.linphone\.org$", "", str(ask.get("user", "")).strip())
    password = str(ask.get("password", ""))
    if phone.busy or phone.talking():
        return JSONResponse({"error": "There's a call right now. Try again after it."}, 409)
    if user and (not re.fullmatch(r"[\w.+-]{1,64}", user, re.ASCII) or not password):
        return JSONResponse({"error": "That isn't a Linphone username, the part before @sip.linphone.org."
                             if password else "The password is missing."}, 400)
    if user:
        fresh = ACCOUNT.with_suffix(".new")
        with open(os.open(fresh, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "w") as f:
            json.dump({"user": user, "password": password}, f)
        fresh.replace(ACCOUNT)
    else:
        ACCOUNT.unlink(missing_ok=True)
    # The engine takes its account at the start.
    asyncio.get_running_loop().call_later(0.3, functools.partial(os.execv, sys.executable, [sys.executable, *sys.argv]))
    return JSONResponse({"user": user})


def which(value):
    return int(value) if re.fullmatch(r"\d{1,2}", str(value), re.ASCII) and int(value) < VOICES else None


@mcp.custom_route("/voice", methods=["POST"])
async def set_voice(request):
    ask = await request.json()
    voice, robot = which(ask.get("voice")), ask.get("robot")
    if voice is None and not isinstance(robot, bool):
        return JSONResponse({"error": "There's no such voice."}, 400)
    speech.choose(voice, robot if isinstance(robot, bool) else None)
    return state()


@mcp.custom_route("/sample", methods=["GET"])
async def get_sample(request):
    voice = which(request.query_params.get("voice"))
    if voice is None:
        return JSONResponse({"error": "There's no such voice."}, 400)
    if phone.talking() or phone.busy:  # it would slow down the call
        return JSONResponse({"error": "There's a call right now. Try again after it."}, 409)
    phone.touched = time.time()  # keeps the models for the next one
    path = await asyncio.get_running_loop().run_in_executor(speech.pool, speech.sample, voice)
    return FileResponse(path, media_type="audio/wav", headers={"Cache-Control": "no-store"})


@mcp.custom_route("/try", methods=["POST"])
async def try_call(request):
    async def run():
        try:
            phone.result = await phone.do(phone.try_out)
        except Exception as e:
            log(f"The test failed: {e}")
            phone.result = {"ok": False, "text": f"Something went wrong: {e}"}
        phone.now = ""
    if not phone.now:
        phone.now, phone.result = "Starting", None
        phone.trying = asyncio.create_task(run())
    return state()


async def main():
    app = mcp.streamable_http_app()
    server = uvicorn.Server(uvicorn.Config(app, uds=os.environ["APP_SOCK"], log_level="warning", access_log=False,
                                           timeout_graceful_shutdown=2))
    log(f"Ready to call {phone.user}." if phone.user else "Open this app's page to sign in to Linphone.")

    async def tidy():
        while True:
            await asyncio.sleep(10)
            if not phone.busy:
                # Not through do, which would count as a sign of life.
                await asyncio.get_running_loop().run_in_executor(phone.thread, phone.tidy)
    tidying = asyncio.create_task(tidy())
    await server.serve()
    tidying.cancel()
    if phone.talking():
        phone.line.hangup()
    os._exit(0)  # the engine's own way out can hang


asyncio.run(main())
