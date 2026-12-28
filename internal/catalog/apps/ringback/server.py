"""The store app Ringback: phone calls, started by Claude and talked by Gemini.

The calls themselves are the work of Ringback's engine, voice_agent.py. This
adds what it needs on a phone that is a server:

- Gemini at the other end, with sound that streams both ways (gemini.py).
- Its tools over HTTP, for the app Online to pass on to Claude.
- A page to sign in to Linphone, to choose a voice and to try it.

All of it is on the socket $APP_SOCK, which only the owner's programs can open.
"""
import asyncio
import functools
import gzip
import json
import os
import re
import shutil
import sys
import time
import urllib.parse
import wave
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(os.environ["APP_DIR"])
ACCOUNT = HERE / "account.json"
GEMINI_VOICES = HERE / "voices"  # how those sound that were tried
LIBRARY = HERE / "voices.json.gz"  # what Google offers, as the page gets it
GEMINI = HERE / "gemini.json"  # the key, the model and the voice
TMP = HERE / "tmp"
shutil.rmtree(TMP, ignore_errors=True)
TMP.mkdir(mode=0o700)
os.environ["TMPDIR"] = str(TMP)
os.environ.setdefault("VOICE_CA", "/etc/ssl/certs/ca-certificates.crt")
sys.path[:0] = [str(HERE / "lib"), str(HERE / "ringback")]

import gemini  # noqa: E402
import uvicorn  # noqa: E402
import voice_agent  # noqa: E402
from mcp.server.fastmcp import FastMCP  # noqa: E402
from mcp.server.transport_security import TransportSecuritySettings  # noqa: E402
from starlette.responses import FileResponse, JSONResponse  # noqa: E402

PER_HOUR = 10    # calls, in case Claude or whoever has the key goes wild
RATE = 48000     # of the sound in calls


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
        # 16000, where every "s" gets dull.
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


class Stream(voice_agent.pj.AudioMediaPort):
    """Sound that comes from the phone or goes there as it's made.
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
    """Ringback's call, with the sound going to Gemini and coming from it."""

    streams = None  # from the phone and to it. They stay, since removing them is delicate

    def _measure_rms(self, duration=0.6):
        return 0.0  # nobody needs to know how loud it is there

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

    def measure(self):
        """How much sound got lost so far, in percent, and how unevenly it arrived, in ms."""
        try:
            sound = self.call.getStreamStat(0).rtcp
            for name, way in ("gemini", sound.txStat), ("you", sound.rxStat):
                if way.pkt > 100:
                    self.pace["lost_" + name] = [100 * way.loss / (way.pkt + way.loss * (name == "you"))]
                    self.pace["uneven_" + name] = [way.jitterUsec.mean / 1000]
        except Exception:  # there's no sound yet, or no longer
            pass

    def hangup(self):
        self.measure()
        super().hangup()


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
        self.calls = []
        self.pace = {}    # how long the pauses were in the last call, and how much sound got lost
        self.now = ""     # what the page shows while it tries a call
        self.result = None
        self.user = ""
        self.gemini = None  # the conversation, while Gemini is in a call
        self.calling = None  # the task that this call is
        self.ended = ""  # how the last call ended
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

    def talking(self):
        return bool(self.line and self.line.connected)

    def taken(self):
        return self.busy > 0 or self.talking() or self.gemini is not None

    async def start(self, opening, about=None):
        """Calls. Returns when they pick up, or with what went wrong."""
        if not self.user:
            return "Nobody is signed in to Linphone on the server yet. Its owner can do that in phoned, in the app Ringback."
        if "key" not in self.settings:
            return "Gemini, which does the talking, has no API key yet. The server's owner can enter one in phoned, in the app Ringback."
        if self.taken():
            return "There already is a call. get_conversation returns what they say."
        picked_up = asyncio.get_running_loop().create_future()
        self.gemini = gemini.Conversation(self.settings["key"], self.settings["model"], self.settings.get("voice", ""),
                                          opening, about, say=log)
        self.calling = asyncio.create_task(self.talk(self.gemini, picked_up))
        return await asyncio.shield(picked_up)

    async def talk(self, talk, picked_up):
        try:
            await talk.open()  # so that it's there when they pick up
            problem = await self.do(self.ring)
            if problem:
                picked_up.set_result(problem)
                return
            talk.log, talk.pace = self.line.log, self.pace["answer"]
            ears, mouth = await self.do(self.line.connect_streams)
            picked_up.set_result("")
            self.ended = await talk.run(ears, mouth, lambda: self.line.disconnected)
        except Exception as e:
            problem = str(e) if isinstance(e, gemini.Problem) else f"Something went wrong: {e!r}"
            log(f"Gemini: {problem}")
            self.ended = f"Gemini stopped: {problem}"
            if not picked_up.done():
                picked_up.set_result(problem)
        finally:
            if self.line and self.line.streams:
                await self.do(self.line.disconnect_streams)
            await self.do(self.end)
            await talk.close()
            self.gemini = None

    # These run on the thread.

    def ring(self):
        """Calls, and returns what went wrong, if anything."""
        self.calls = [t for t in self.calls if t > time.time() - 3600]
        if len(self.calls) >= PER_HOUR:
            return f"That was too many calls: more than {PER_HOUR} an hour aren't possible."
        self.calls.append(time.time())
        self.ended = ""
        self.pace = {"answer": []}
        if self.line is None:
            line = Line()
            line.start_lib()
            self.line = line
        self.line.log, self.line.code, self.line.pace = [], 0, self.pace
        log("Calling")
        try:
            answered = self.line.place_call(answer_timeout=40)
        except voice_agent.pj.Error as e:  # it couldn't even begin to call
            log(f"Couldn't call: {e.reason}")
            return f"The server couldn't reach Linphone. Is it online? ({e.reason})"
        if answered:
            log("Answered")
            return ""
        code = self.line.code
        self.line.hangup()  # or it would go on ringing
        log(reason(code))
        return reason(code)

    def end(self):
        if self.talking():
            self.line.hangup()
            log("Hung up")

    async def try_out(self):
        self.now = "Ringing"
        problem = await self.start("Hi, it's Gemini, calling from your server. What's on your mind?")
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
    "they want to know about right away. You start the call with call_start, and Gemini, another AI, does the talking. It "
    "knows only what you tell it, so look things up before you call and put all of it into about. Then get_conversation "
    "returns what was said. Call it again until it says that the call is over."),
    # The checks are for servers that a browser could reach.
    transport_security=TransportSecuritySettings(enable_dns_rebinding_protection=False))


def transcript():
    lines = []
    for e in phone.line.log if phone.line else []:
        cut = " (they interrupted)" if e.get("interrupted") else ""
        lines.append(("Gemini: " if e["who"] == "gemini" else "They: ") + e["text"].strip() + cut)
    return "\n".join(lines)


NO_CALL = "There is no call. They hung up, or it hasn't started: call_start starts one."


@mcp.tool()
async def call_start(opening_line: str, about: str = "") -> str:
    """Ring the owner's phone and let Gemini talk with them. Returns when they pick up.

    It rings for up to 40 seconds. Gemini begins with opening_line: who is calling and why, in one or two short sentences.
    about is what Gemini goes by, since it knows nothing about you or your conversation: write down everything it needs to
    know, and what it should find out.
    If they don't pick up, don't call again right away. Write to them instead.
    """
    problem = await phone.start(opening_line, about)
    return f"No call. {problem}" if problem else (
        "They picked up, and Gemini is talking with them. Call get_conversation now, and again until it says that the call is "
        "over. It waits for that, up to 45 seconds each time. With converse you can tell Gemini something.")


@mcp.tool()
async def converse(text: str) -> str:
    """Tell Gemini something during the call, which it then passes on in its own words."""
    if not phone.gemini:
        return NO_CALL
    phone.gemini.tell(f"Claude says: “{text}” Work it into the conversation.")
    return "Gemini got that, and will tell them. Go on with get_conversation."


@mcp.tool()
async def call_end(closing_line: str = "") -> str:
    """End the call early, after Gemini said closing_line or a short goodbye. Usually Gemini ends it by itself."""
    if not phone.gemini:
        return NO_CALL
    phone.gemini.leave(closing_line)
    await asyncio.wait({phone.calling}, timeout=40)
    return "The call is over."


@mcp.tool()
async def get_conversation() -> str:
    """What was said in the current or the last call, on both sides.

    During a call, this waits for its end, up to 45 seconds.
    """
    if not phone.gemini:
        return (f"The call is over. {phone.ended}\n" if phone.ended else "") + (transcript() or "There was no call yet.")
    await asyncio.wait({phone.calling}, timeout=45)
    if phone.gemini:
        return "The call is still going on, so call this again. Until now:\n" + (transcript() or "Nobody has said anything.")
    return f"The call is over. {phone.ended}\n" + (transcript() or "Nobody said anything.")


def state():
    return JSONResponse({"user": phone.user, "now": phone.now, "result": phone.result,
                         "key": "key" in phone.settings, "model": phone.settings.get("model", gemini.MODELS[0]),
                         "voice": phone.settings.get("voice", ""),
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
    """Takes what should change: key, model or voice."""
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
        new = {"model": gemini.MODELS[0], "voice": ""} | phone.settings
        new.pop("on", None)  # once there was a choice
        if key := str(ask.get("key", "")).strip():
            new["key"] = key
        if ask.get("model") in gemini.MODELS:
            new["model"] = ask["model"]
        if "voice" in ask:
            new["voice"] = voice_name(ask["voice"])
            if new["voice"] is None:
                return JSONResponse({"error": "That isn't the name of a voice."}, 400)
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
    """How a voice sounds."""
    global tapped
    if phone.taken():
        return JSONResponse({"error": "There's a call right now. Try again after it."}, 409)
    voice = voice_name(request.query_params.get("voice", ""))
    if voice is None or "key" not in phone.settings:
        return JSONResponse({"error": "That isn't the name of a voice."}, 400)
    tapped = voice
    try:
        async with asking_gemini:
            if tapped != voice:
                return JSONResponse({"error": "Another voice was chosen."}, 409)
            path = await gemini_sample(phone.settings | {"voice": voice})
    except gemini.Problem as e:
        return JSONResponse({"error": str(e)}, 502)
    return FileResponse(path, media_type="audio/wav", headers={"Cache-Control": "no-store"})


@mcp.custom_route("/try", methods=["POST"])
async def try_call(request):
    async def run():
        try:
            phone.result = await phone.try_out()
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
    await server.serve()
    if phone.talking():
        phone.line.hangup()
    os._exit(0)  # the engine's own way out can hang


asyncio.run(main())
