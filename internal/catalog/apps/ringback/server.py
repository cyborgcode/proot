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
import gzip
import json
import os
import re
import shutil
import sys
import threading
import time
import urllib.parse
import wave
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(os.environ["APP_DIR"])
ACCOUNT = HERE / "account.json"
GEMINI_VOICES = HERE / "voices"  # how those sound that were tried
LIBRARY = HERE / "voices.json.gz"  # what Google offers, as the page gets it
GEMINI = HERE / "gemini.json"  # the key, and whether Gemini does the talking
BIG_EARS = HERE / "models/parakeet"  # understands more, but not everyone has the memory for it
TMP = HERE / "tmp"  # what's said in a call passes through here
shutil.rmtree(TMP, ignore_errors=True)
TMP.mkdir(mode=0o700)
os.environ["TMPDIR"] = str(TMP)
os.environ.setdefault("VOICE_CA", "/etc/ssl/certs/ca-certificates.crt")
sys.path[:0] = [str(HERE / "lib"), str(HERE / "ringback")]

import gemini  # noqa: E402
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
OPENING = set("if when while because after before unless although since so hey hi hello".split())
SHORTEST = 0.2   # seconds of silence that count as a pause at all
PATIENCE = 6     # seconds that they may take until they begin to answer
LONGEST = 45     # seconds that they may speak before Claude gets to hear it
UNFINISHED = set("a an the and but or so because if then to of for from with in on at by my your his her their our its "
                 "this that is are was i i'm um uh erm hmm like maybe about when which who whether".split())
MONTHS = "January February March April May June July August September October November December".split()
# What the voice would stumble over, and how to say it.
ALOUD = [(re.compile(a), b) for a, b in (
    (r"\[([^\]]+)\]\([^)\s]+\)", r"\1"), (r"https?://(?:www\.)?|[*`_]{2,}|[*`]|^#+ ", ""),
    (r"\bDr\. (?=[A-Z])", "Doctor "), (r"\bMr\. ", "Mister "), (r"\bMrs\. ", "Missis "), (r"\bMs\. ", "Miz "),
    (r"\be\.g\.,?", "for example"), (r"\bi\.e\.,?", "that is"), (r"\betc\.", "and so on."), (r"\bvs\.?(?= )", "versus"),
    (r"\b(%s)[a-z]?\.? (?=\d)" % "|".join(m[:3] for m in MONTHS),
     lambda m: next(name for name in MONTHS if name.startswith(m[1])) + " "),
    (r"\s?°C\b", " degrees Celsius"), (r"\s?°F\b", " degrees Fahrenheit"), (r"\s?°", " degrees"),
    (r"€\s?(\d[\d.,]*\d|\d)|(\d)\s?€", lambda m: (m[1] or m[2]) + " euros"), (r"£\s?(\d[\d.,]*\d|\d)", r"\1 pounds"),
    (r"(?<=\d)\s?ms\b", " milliseconds"), (r"(?<=\d)\s?km/h\b", " kilometers an hour"), (r"(?<=\d)\s?km\b", " kilometers"),
    (r"(?<=\d)\s?kg\b", " kilos"), (r"(?<=\d)\s?min\b", " minutes"), (r"#(?=\d)", "number "), (r"~\s?(?=\d)", "about "),
    (r"\b\d+(?:\.\d+){3}\b", lambda m: m[0].replace(".", " dot ")),
    (r"\.json\b", " dot jason"), (r"(?<=\w)\.(?=[a-z]{2})", " dot "), (r"(?<=[a-z])/(?=\w)", " slash "), (r"\s*[—–]\s+|\s+-\s+", ", "),
    (r"[\u2190-\u2bff\ufe0f\U0001f000-\U0001faff]", ""), (r"\s+", " "))]
SAMPLE = "Hi, it's Claude. Your backup is done, and nothing needs your attention. Would you like to hear the details?"


def log(text):
    print(time.strftime("%b %e %H:%M"), "", text, flush=True)


def save(path, secret):
    """Writes what only the owner may read."""
    fresh = path.with_suffix(".new")
    with open(os.open(fresh, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "w") as f:
        json.dump(secret, f)
    fresh.replace(path)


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


class Speech:
    """Speaks and understands, with models that are loaded when needed."""

    def __init__(self):
        self.lock = threading.Lock()
        self.ears = self.speaker = self.turns = None
        self.early = {}  # what is being prepared: text -> a future file
        # In a call, sending the sound comes first. The models' own threads inherit this.
        self.pool = ThreadPoolExecutor(1, initializer=lambda: os.setpriority(
            os.PRIO_PROCESS, threading.get_native_id(), 10))
        self.aside = ThreadPoolExecutor(1)
        self.steps = 6  # more sound better and take longer

    def load(self, turns=False):
        with self.lock:
            if self.ears is None:
                self.ears = self.parakeet() if BIG_EARS.exists() else self.moonshine()
            if self.speaker is None:
                self.speaker = self.supertonic()
            if self.turns is None:
                self.turns = Turns()
            return self.turns if turns else (self.speaker, self.ears)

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
        supertonic = sherpa_onnx.OfflineTtsSupertonicModelConfig(
            duration_predictor=str(voice / "duration_predictor.int8.onnx"),
            text_encoder=str(voice / "text_encoder.int8.onnx"),
            vector_estimator=str(voice / "vector_estimator.int8.onnx"),
            vocoder=str(voice / "vocoder.int8.onnx"), tts_json=str(voice / "tts.json"),
            unicode_indexer=str(voice / "unicode_indexer.bin"), voice_style=str(voice / "voice.bin"))
        return sherpa_onnx.OfflineTts(sherpa_onnx.OfflineTtsConfig(
            model=sherpa_onnx.OfflineTtsModelConfig(num_threads=2, supertonic=supertonic)))

    def unload(self):
        with self.lock:
            if self.ears or self.speaker:
                self.ears = self.speaker = self.turns = None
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

    def record(self, text):
        how = sherpa_onnx.GenerationConfig()
        how.sid = 0
        how.num_steps = self.steps
        how.speed = 1.05
        how.extra["lang"] = "en"
        speaker = self.load()[0]
        started, samples, rate = time.time(), numpy.zeros(0, numpy.float32), 44100
        if re.search(r"\w", text):  # or there is nothing to say, like in "..."
            sound = speaker.generate(aloud(text), how)
            samples, rate = numpy.asarray(sound.samples, dtype=numpy.float32), sound.sample_rate or rate
        took, length = time.time() - started, len(samples) / rate
        if length > 1.5:
            # As good as this server can do it without a long pause. With less than 6 it hisses.
            self.steps = min(8, max(6, int(self.steps * 0.3 / (took / length))))
        if length > 0.1:
            # The model adds silence of its own, up to a second.
            level = numpy.abs(samples)
            loud = numpy.flatnonzero(level > level.max() * 0.02)
            samples = samples[max(0, loud[0] - rate // 25):loud[-1] + rate // 12]
            # Every sentence equally loud: by its louder parts, without the pauses.
            parts = samples[:len(samples) // 1024 * 1024].reshape(-1, 1024)
            loud = float(numpy.percentile(numpy.sqrt((parts ** 2).mean(axis=1)), 80))
            samples = samples * min(0.16 / max(loud, 1e-4), 0.92 / max(float(abs(samples).max()), 1e-4))
        # The line needs a moment to begin, and a listener one between two sentences.
        samples = numpy.concatenate([numpy.zeros(rate // 8, numpy.float32), samples,
                                     numpy.zeros(rate // (20 if text[-1:] in ",;:" else 5), numpy.float32)])
        path = voice_agent.tempfile.mktemp(suffix=".wav")
        with wave.open(path, "wb") as w:
            w.setnchannels(1)
            w.setsampwidth(2)
            w.setframerate(rate)
            w.writeframes((samples.clip(-1, 1) * 32767).astype("<i2").tobytes())
        return path

    def sample(self):
        """A recording of the voice, to hear it without a call."""
        path = TMP / "sample.wav"
        if not path.exists():
            os.replace(self.record(SAMPLE), path)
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

    def follow(self, sound):
        """What was said, and how much it sounded like the end."""
        done = self.aside.submit(self.load(turns=True).done, sound)
        return self.hear(sound), done.result()


class Turns:
    """Tells by the melody of speech whether somebody is done, or only takes a breath."""

    def __init__(self):
        self.model = None
        try:
            import onnxruntime
            sys.path.append(str(HERE / "models/turns"))
            import features
            self.features = features.compute_whisper_log_mel_features
            options = onnxruntime.SessionOptions()
            options.intra_op_num_threads = 1
            self.model = onnxruntime.InferenceSession(str(HERE / "models/turns/model.onnx"), options,
                                                      providers=["CPUExecutionProvider"])
        except Exception as e:  # it works without, only slower
            log(f"Can't listen for the end of sentences: {e}")

    def done(self, sound):
        """From 0 to 1, or None if it can't tell."""
        if self.model is None:
            return None
        sound = sound[-8 * 16000:]
        sound = numpy.pad(sound, (8 * 16000 - len(sound), 0)).astype(numpy.float32)
        return float(self.model.run(None, {"input_features": self.features(sound)[None]})[0].ravel()[0])


def aloud(text):
    """The text as somebody would read it to you."""
    for pattern, spoken in ALOUD:
        text = pattern.sub(spoken, text)
    return text.strip()


def voice_finder(longest=60, silence=0.3):
    """Tells speech from other sounds, however loud or quiet they are."""
    return sherpa_onnx.VoiceActivityDetector(sherpa_onnx.VadModelConfig(
        silero_vad=sherpa_onnx.SileroVadModelConfig(
            model=str(HERE / "models/vad.onnx"), threshold=0.4, min_silence_duration=silence,
            min_speech_duration=0.1, max_speech_duration=longest),
        sample_rate=16000), buffer_size_in_seconds=90)


def sentences(text):
    """The text in parts that can be spoken one by one, so that the first is ready soon."""
    parts = []
    for part in re.split(r"(?<=[.?!])(?<!\b[DM]r\.)(?<!\bMs\.)(?<!\bMrs\.)(?<!\be\.g\.)(?<!\bi\.e\.)(?<!\bvs\.)\s+", text.strip()):
        if parts and len(parts[-1]) < 20:  # too short to get the next one ready meanwhile
            parts[-1] += " " + part
        else:
            parts.append(part)
    if len(parts[0]) > 70:  # the first one shouldn't keep them waiting
        pause = re.compile(r"[,;:](?=\s.{20})").search(parts[0], 24)
        if pause and pause.end() < 80:
            parts[:1] = [parts[0][:pause.end()], parts[0][pause.end():].strip()]
    return parts


def patience(text, done=None):
    """How many seconds of silence mean that they are done, and not looking for a word."""
    words = re.findall(r"[\w']+", text.lower())
    if words[-1] in UNFINISHED:
        return 2.6
    whole = text[-1] in ".?!"
    if 1 < len(words) < 8 and words[0] in OPENING and "," not in text[4:-1] and text[-1] != "?":
        return 1.8  # "If the backup fails" sounds complete, but something has to follow
    if done is not None and done > 0.8:
        return 0.6 if whole else 0.8
    if done is not None and done < 0.2:
        return 1.6 if whole else 2.1
    return 1.1 if whole else 1.6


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


class Stream(voice_agent.pj.AudioMediaPort):
    """Sound that comes from the phone or goes there as it's made, for Gemini.
    The engine calls this every 20 ms, and an error in here would end everything."""

    def __init__(self, name, rate):
        super().__init__()
        self.sound = bytearray()
        form = voice_agent.pj.MediaFormatAudio()
        form.init(voice_agent.pj.PJMEDIA_FORMAT_PCM, rate, 1, 20000, 16)
        self.createPort(name, form)

    def onFrameReceived(self, frame):
        if frame.type == voice_agent.pj.PJMEDIA_FRAME_TYPE_AUDIO:
            self.sound += bytes(frame.buf)

    def onFrameRequested(self, frame):
        part = self.take(frame.size)
        frame.type = voice_agent.pj.PJMEDIA_FRAME_TYPE_AUDIO
        frame.buf = voice_agent.pj.ByteVector(part.ljust(frame.size, b"\0"))

    def take(self, most=None):
        part = bytes(self.sound[:most])
        del self.sound[:len(part)]
        return part


class Line(voice_agent.CallSession):
    """Ringback's call, which listens in its own way: from before its line is over
    until they are really done, by what is speech and not by what is loud."""

    tape = None
    answered = 0  # when Claude got their last answer
    players = ()  # those that are done, and when that was
    quick = False  # nobody needs to know how loud it is there
    streams = None  # from the phone and to it, for Gemini. They stay, since removing them is delicate

    def _measure_rms(self, duration=0.6):
        return 0.0 if self.quick else super()._measure_rms(duration)

    def connect_streams(self):
        self._reg()
        if self.streams is None:
            self.streams = Stream("ears", gemini.HEARS), Stream("mouth", gemini.SPEAKS)
        ears, mouth = self.streams
        ears.sound.clear()
        mouth.sound.clear()
        if self.connected and self.aud:
            self.aud.startTransmit(ears)
            mouth.startTransmit(self.aud)
        return ears, mouth

    def disconnect_streams(self):
        self._reg()
        for source, target in (self.aud, self.streams[0]), (self.streams[1], self.aud):
            try:
                source.stopTransmit(target)
            except Exception:  # the call is over
                pass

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
        finder, fed = voice_finder(silence=SHORTEST), begin
        first = last = guess = None  # where speech began and ended, and what it could be up to there
        kept, waited = [], begin
        while True:
            time.sleep(0.05)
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
                if guess[1].done() and guess[0] - first > 8 * 16000 and guess[1].result()[0]:
                    kept.append(guess[1].result()[0])  # no need to work through it again
                    first = guess[0]
                guess = None
            quiet = SHORTEST + (fed - last) / 16000
            if guess is None and (quiet > SHORTEST + 0.03 or over):
                guess = last, speech.pool.submit(speech.follow, sound[first:])
            if guess and (over or guess[1].done()):
                text, done = guess[1].result()
                if over or text and quiet > patience(text, done):
                    kept.append(text)
                    self.pace["hear"].append(SHORTEST + (len(self.tape.read()) - last) / 16000)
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
        self.gemini = None  # the conversation, while Gemini is in a call
        self.calling = None  # the task that this call is
        self.ended = ""  # how Gemini's last call ended
        self.settings = json.loads(GEMINI.read_text()) if GEMINI.exists() else {}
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

    def taken(self):
        return self.busy > 0 or self.talking() or self.gemini is not None

    async def let_gemini(self, opening, about=None):
        """Starts a call in which Gemini talks. Returns when they pick up, or with what went wrong,
        and whether that was Gemini."""
        picked_up = asyncio.get_running_loop().create_future()
        self.gemini = gemini.Conversation(self.settings["key"], self.settings["model"], self.settings.get("voice", ""),
                                          opening, about, say=log)
        self.calling = asyncio.create_task(self.with_gemini(self.gemini, picked_up))
        return await asyncio.shield(picked_up)

    async def with_gemini(self, talk, picked_up):
        try:
            await talk.open()  # so that it's there when they pick up
            problem = await self.do(self.ring, talk.opening, False)
            if problem:
                picked_up.set_result((problem, False))
                return
            talk.log, talk.pace = self.line.log, self.pace["answer"]
            ears, mouth = await self.do(self.line.connect_streams)
            picked_up.set_result(("", False))
            finder = voice_finder(silence=SHORTEST)

            def speaking(sound):
                finder.accept_waveform(numpy.frombuffer(sound, "<i2").astype(numpy.float32) / 32768)
                while not finder.empty():
                    finder.pop()
                return finder.is_speech_detected()
            self.ended = await talk.run(ears, mouth, lambda: self.line.disconnected, speaking)
            await self.do(self.line.disconnect_streams)
            await self.do(self.end)
        except Exception as e:
            problem = str(e) if isinstance(e, gemini.Problem) else f"Something went wrong: {e!r}"
            log(f"Gemini: {problem}")
            self.ended = f"Gemini stopped: {problem}"
            if not picked_up.done():
                picked_up.set_result((problem, True))
            if self.talking():
                await self.do(self.line.disconnect_streams)
                await self.do(self.end, "Gemini doesn't answer anymore. Goodbye.")
        finally:
            await talk.close()
            self.gemini = None

    # These run on the thread.

    def ring(self, words, prepare=True):
        """Calls, and returns what went wrong, if anything."""
        if not self.user:
            return "Nobody is signed in to Linphone on the server yet. Its owner can do that in phoned, in the app Ringback."
        if self.talking():
            return "There already is a call. Go on with converse, or end it with call_end."
        self.calls = [t for t in self.calls if t > time.time() - 3600]
        if len(self.calls) >= PER_HOUR:
            return f"That was too many calls: more than {PER_HOUR} an hour aren't possible."
        self.calls.append(time.time())
        self.ended = ""
        if prepare:
            speech.prepare(words)  # while it rings
        self.pace = {"hear": [], "think": [], "speak": [], "answer": []}
        if self.line is None:
            line = Line()
            line.start_lib()
            self.line = line
        self.line.log, self.line.code, self.line.pace, self.line.answered = [], 0, self.pace, 0
        self.line.quick = not prepare
        log("Calling")
        try:
            answered = self.line.place_call(answer_timeout=40)
        except voice_agent.pj.Error as e:  # it couldn't even begin to call
            if prepare:
                speech.drop(speech.parts(words))
            log(f"Couldn't call: {e.reason}")
            return f"The server couldn't reach Linphone. Is it online? ({e.reason})"
        if answered:
            log("Answered")
            return ""
        code = self.line.code
        self.line.hangup()  # or it would go on ringing
        if prepare:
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

    async def try_gemini(self):
        self.now = "Ringing"
        problem, _ = await self.let_gemini("Hi, it's Gemini, calling from your server. What's on your mind?")
        if problem:
            return {"ok": False, "text": problem}
        self.now = "Talking"
        await asyncio.wait({self.calling})
        if self.ended.startswith("Gemini stopped"):
            return {"ok": False, "text": self.ended}
        if any(e["who"] == "user" for e in self.line.log):
            return {"ok": True, "text": "It works. Gemini heard you and answered."}
        return {"ok": False, "text": "You picked up, but Gemini didn't hear anything. May Linphone use the microphone?"}


phone = Phone()

mcp = FastMCP("ringback", stateless_http=True, log_level="WARNING", instructions=(
    "Calls the owner of this server on the phone. Use it only if they asked to be called, or for something urgent that "
    "they want to know about right away. First call_start, then converse for each turn, and call_end when you're done. "
    "Everything you say is read aloud, so keep it to one or two short sentences of plain English, without lists, links, "
    "code or long numbers. The line stays silent while you think, so look things up before you call, and answer at once "
    "in a call: call converse with your first thought instead of planning. "
    "A program writes down what they say, and it mishears words. If one doesn't fit, think of what sounds like it, and "
    "ask when it matters. "
    "The owner can choose that Gemini does the talking. Then call_start says so, and what to do instead."),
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


def transcript():
    lines = []
    for e in phone.line.log if phone.line else []:
        cut = f" (they didn't hear: {e['unsaid']})" if e.get("unsaid") else " (they interrupted)" if e.get("interrupted") else ""
        lines.append({"claude": "You: ", "gemini": "Gemini: "}.get(e["who"], "They: ") + e["text"].strip() + cut)
    return "\n".join(lines)


NO_CALL = "There is no call. They hung up, or it hasn't started: call_start starts one."


@mcp.tool()
async def call_start(opening_line: str, about: str = "") -> str:
    """Ring the owner's phone, say opening_line when they pick up, and return their answer.

    It rings for up to 40 seconds. Say who you are and why you're calling, in one or two short sentences.
    If they don't pick up, don't call again right away. Write to them instead.
    about is for when the owner let Gemini do the talking, which knows nothing about you or your conversation:
    write down everything it needs to know, and what it should find out.
    """
    def run():
        problem = phone.ring(opening_line)
        return f"No call. {problem}" if problem else told(phone.turn(opening_line))
    if phone.gemini:
        return "There already is a call, in which Gemini is talking. get_conversation returns what they say."
    instead = ""
    if phone.settings.get("on") and phone.user and not phone.taken():
        problem, its_fault = await phone.let_gemini(opening_line, about)
        if not problem:
            return ("They picked up. Gemini is talking with them in your place, because the owner chose that. Call "
                    "get_conversation now, and again until it says that the call is over. It waits for that, up to 45 "
                    "seconds each time. With converse you can tell Gemini something.")
        if not its_fault:
            return f"No call. {problem}"
        instead = f"Gemini should have talked, but it doesn't work: {problem} So you're talking yourself, with converse. "
    return instead + await phone.do(run)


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
    if phone.gemini:
        phone.gemini.tell(f"Claude says: “{text}” Work it into the conversation.")
        return "Gemini got that, and will tell them. Go on with get_conversation."
    return await phone.do(run)


@mcp.tool()
async def call_end(closing_line: str = "") -> str:
    """Hang up, after saying closing_line if there is one. Always end a call with this."""
    def run():
        if not phone.talking():
            return NO_CALL
        phone.end(closing_line)
        return "The call is over."
    if phone.gemini:
        phone.gemini.leave(closing_line)
        await asyncio.wait({phone.calling}, timeout=40)
        return "The call is over."
    return await phone.do(run)


@mcp.tool()
async def get_conversation() -> str:
    """What was said in the current or the last call, on both sides.

    While Gemini is talking, this waits for the end of the call, up to 45 seconds.
    """
    if not phone.gemini:
        return (f"The call is over. {phone.ended}\n" if phone.ended else "") + (transcript() or "There was no call yet.")
    await asyncio.wait({phone.calling}, timeout=45)
    if phone.gemini:
        return "The call is still going on, so call this again. Until now:\n" + (transcript() or "Nobody has said anything.")
    return f"The call is over. {phone.ended}\n" + (transcript() or "Nobody said anything.")


def state():
    return JSONResponse({"user": phone.user, "now": phone.now, "result": phone.result,
                         "gemini": {"on": phone.settings.get("on", False), "key": "key" in phone.settings,
                                    "model": phone.settings.get("model", gemini.MODELS[0]),
                                    "voice": phone.settings.get("voice", "")},
                         "pace": {k: round(sum(v) / len(v), 1) for k, v in phone.pace.items() if v},
                         "talking": phone.taken()}, headers={"Cache-Control": "no-store"})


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
    if phone.taken():
        return JSONResponse({"error": "There's a call right now. Try again after it."}, 409)
    if user and (not re.fullmatch(r"[\w.+-]{1,64}", user, re.ASCII) or not password):
        return JSONResponse({"error": "That isn't a Linphone username, the part before @sip.linphone.org."
                             if password else "The password is missing."}, 400)
    if user:
        save(ACCOUNT, {"user": user, "password": password})
    else:
        ACCOUNT.unlink(missing_ok=True)
    # The engine takes its account at the start.
    asyncio.get_running_loop().call_later(0.3, functools.partial(os.execv, sys.executable, [sys.executable, *sys.argv]))
    return JSONResponse({"user": user})


asking_gemini = asyncio.Lock()
asking_library = asyncio.Lock()
tapped = None  # the voice that was chosen last. Those tapped before it needn't be asked for anymore


async def gemini_sample(settings, again=False):
    """A recording of Gemini's voice. The first time it has to speak, which also tells
    whether the key, the model and the voice are right."""
    path = GEMINI_VOICES / f"{settings['model']} {urllib.parse.quote(settings.get('voice', ''), safe=' ')[:200]}.wav"
    if again or not path.exists():
        sound = await gemini.Conversation(settings["key"], settings["model"], settings.get("voice", ""),
                                          "Hi, it's Gemini, calling from your server. Do you have a minute?", say=log).sample()
        GEMINI_VOICES.mkdir(exist_ok=True)
        with wave.open(str(TMP / "voice.wav"), "wb") as w:
            w.setnchannels(1)
            w.setsampwidth(2)
            w.setframerate(gemini.SPEAKS)
            w.writeframes(sound)
        os.replace(TMP / "voice.wav", path)
        for old in sorted(GEMINI_VOICES.iterdir(), key=lambda p: p.stat().st_mtime)[:-100]:  # 250 KB each
            old.unlink()
    return path


def voice_name(text):
    name = " ".join(str(text).split())
    return name if len(name) <= 100 and name.isprintable() else None


@mcp.custom_route("/gemini", methods=["POST"])
async def set_gemini(request):
    """Takes what should change: on, key, model or voice."""
    global tapped
    ask = await request.json()
    if "voice" in ask:
        tapped = voice_name(ask["voice"])
    async with asking_gemini:
        if "voice" in ask and tapped != voice_name(ask["voice"]):
            return state()
        if phone.taken():
            return JSONResponse({"error": "There's a call right now. Try again after it."}, 409)
        if ask.get("forget"):
            GEMINI.unlink(missing_ok=True)
            phone.settings = {}
            return state()
        new = {"on": False, "model": gemini.MODELS[0], "voice": ""} | phone.settings
        if "on" in ask:
            new["on"] = bool(ask["on"])
        if key := str(ask.get("key", "")).strip():
            new["key"] = key
        if ask.get("model") in gemini.MODELS:
            new["model"] = ask["model"]
        if "voice" in ask:
            new["voice"] = voice_name(ask["voice"])
            if new["voice"] is None:
                return JSONResponse({"error": "That isn't the name of a voice."}, 400)
        if new["on"]:
            if not re.fullmatch(r"[\w.-]{10,300}", new.get("key", ""), re.ASCII):
                return JSONResponse({"error": "That isn't an API key." if key else "The API key is missing."}, 400)
            try:
                await gemini_sample(new, new["key"] != phone.settings.get("key"))
            except gemini.Problem as e:
                return JSONResponse({"error": str(e)}, 400)
        save(GEMINI, new)
        phone.settings = new
        return state()


@mcp.custom_route("/voices", methods=["GET"])
async def voices(request):
    """Google's voices to choose from. They're asked for again after a day."""
    async with asking_library:
        if not LIBRARY.exists() or time.time() - LIBRARY.stat().st_mtime > 86400:
            try:
                found = await asyncio.to_thread(gemini.library, phone.settings.get("key", ""))
                part = LIBRARY.with_suffix(".part")
                part.write_bytes(gzip.compress(json.dumps({"voices": found}, ensure_ascii=False).encode()))
                os.replace(part, LIBRARY)
            except gemini.Problem as e:
                log(f"Google's voices: {e}")
                if not LIBRARY.exists():
                    return JSONResponse({"error": str(e)}, 502)
    return FileResponse(LIBRARY, media_type="application/json", headers={"Content-Encoding": "gzip", "Cache-Control": "no-cache"})


@mcp.custom_route("/sample", methods=["GET"])
async def get_sample(request):
    global tapped
    if phone.taken():  # it would slow down the call
        return JSONResponse({"error": "There's a call right now. Try again after it."}, 409)
    if phone.settings.get("on"):
        voice = voice_name(request.query_params.get("voice", phone.settings.get("voice", "")))
        if voice is None:
            return JSONResponse({"error": "That isn't the name of a voice."}, 400)
        try:
            tapped = voice
            async with asking_gemini:
                if tapped != voice:
                    return JSONResponse({"error": "Another voice was chosen."}, 409)
                path = await gemini_sample(phone.settings | {"voice": voice})
        except gemini.Problem as e:
            return JSONResponse({"error": str(e)}, 502)
        return FileResponse(path, media_type="audio/wav", headers={"Cache-Control": "no-store"})
    phone.touched = time.time()  # keeps the models for a while
    path = await asyncio.get_running_loop().run_in_executor(speech.pool, speech.sample)
    return FileResponse(path, media_type="audio/wav", headers={"Cache-Control": "no-store"})


@mcp.custom_route("/try", methods=["POST"])
async def try_call(request):
    async def run():
        try:
            phone.result = await (phone.try_gemini() if phone.settings.get("on") else phone.do(phone.try_out))
        except Exception as e:
            log(f"The test failed: {e}")
            phone.result = {"ok": False, "text": f"Something went wrong: {e}"}
        phone.now = ""
    if not phone.now and not phone.taken():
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
            if not phone.busy and not phone.gemini:
                # Not through do, which would count as a sign of life.
                await asyncio.get_running_loop().run_in_executor(phone.thread, phone.tidy)
    tidying = asyncio.create_task(tidy())
    await server.serve()
    tidying.cancel()
    if phone.talking():
        phone.line.hangup()
    os._exit(0)  # the engine's own way out can hang


asyncio.run(main())
