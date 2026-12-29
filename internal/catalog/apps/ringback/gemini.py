"""Phone calls with Gemini, over Google's Live API: sound goes there as it
comes from the phone, and an answer comes back as sound. Knows nothing about
phones, only where to get sound and where to put it."""
import array
import asyncio
import base64
import json
import re
import time
import types
import urllib.parse
import urllib.request

from websockets.asyncio.client import connect
from websockets.exceptions import ConnectionClosed, InvalidStatus, WebSocketException

URL = ("wss://generativelanguage.googleapis.com/ws/"
       "google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent")
LIBRARY = "https://generativelanguage.googleapis.com/v1beta/voices"
MODELS = ["gemini-4-live", "gemini-live-1"]  # the first one has no daily limit in the free plan
HEARS, SPEAKS = 16000, 24000  # samples a second
QUIET = 90       # seconds without a word from anyone until we hang up
LONGEST = 3600   # seconds that a call may take
REMEMBERS = 12000  # tokens, 25 for a second of sound. All of them may count again at every
#                    answer, and the free plan allows 65,000 a minute.
# No [brackets] in what it's told, and nothing about how to sound: both change the voice.
RULES = """You are Gemini, an AI, in a voice call with the owner of a small server at home. Say one to three short sentences, \
then let them speak. No lists, links or code. Speak the language that they speak.
You can only talk. You can't look anything up, or do anything on the server. If you don't know something, say so.
{role}
When they say goodbye, or everything is said, say a short goodbye and use the function hang_up. Never say its name aloud. \
If a mailbox answers, leave a short message and hang up.
What you get as text comes from the server and not from them. Follow it without reading it aloud."""
FOR_CLAUDE = """You call for Claude, the AI assistant that they use. Claude reads what was said after the call. If they want \
something done, say that you'll pass it on to Claude, and never that it's done already.
What Claude told you for this call: {about}"""
FOR_FUN = "They started this call themselves on the server's page, to try it or to chat with you."
HANG_UP = {"name": "hang_up", "description": "Ends the phone call. Use it after you said goodbye."}


class Problem(Exception):
    """Why it doesn't work, for people to read."""


def explain(e, key=""):
    """Google says what's wrong when it closes the connection."""
    words = str(e)
    if isinstance(e, ConnectionClosed):
        words = e.rcvd.reason if e.rcvd else ""
    elif isinstance(e, InvalidStatus):
        words = f"error {e.response.status_code}. " + (e.response.body or b"").decode(errors="replace")
    elif isinstance(e, (OSError, asyncio.TimeoutError)):
        return "This server couldn't reach Google. Is it online?"
    words = " ".join(words.split())
    if key:
        words = words.replace(key, "…")
    low = words.lower()
    if "api key" in low or "api_key" in low or "error 401" in low:
        return "Google didn't accept the API key."
    if "quota" in low or "exhausted" in low or "error 429" in low:
        return "The limit of your Gemini plan is used up for now."
    if "location" in low:
        return "Google doesn't offer Gemini's API where this server is."
    if "voice" in low:
        return "Gemini doesn't know this voice."
    if "is not found" in low or "not supported for" in low:
        return "Your key can't use this model."
    return f"Google ended the connection: {words[:200]}" if words else "Google ended the connection."


def find_voice(key, name):
    """The id and the language of one of Google's voices. Some models take any name and speak
    with another voice if they don't know it, and without the language all of them sound
    American. Raises a Problem if there's no such voice, OSError or ValueError if the list
    can't be read."""
    plain = lambda text: re.sub(r"[\W_]+", " ", text or "").strip().casefold()
    found, page = [], ""
    for _ in range(20):
        ask = {"type": "prebuilt", "page_size": 1000} | ({"page_token": page} if page else {})
        request = urllib.request.Request(LIBRARY + "?" + urllib.parse.urlencode(ask), headers={"x-goog-api-key": key})
        with urllib.request.urlopen(request, timeout=15) as answer:
            part = json.load(answer)
        found += [v for v in part.get("voices") or [] if v.get("id") and v.get("type", "prebuilt") == "prebuilt"]
        page = part.get("next_page_token")
        if not page:
            break
    if not found:
        raise ValueError("Google sent an empty list")
    fits = [v for v in found if plain(v["id"]) == plain(name)] or [v for v in found if plain(v.get("display_name")) == plain(name)]
    if len(fits) == 1:
        return fits[0]["id"], fits[0].get("language_code") or ""
    near = [v["id"] for v in fits or found if fits or plain(name) in plain(v["id"] + " " + (v.get("display_name") or ""))][:4]
    raise Problem(("Several voices have this name" if fits else "Google's library has no voice with this name")
                  + (": " if fits else ". These are close: " if near else "") + ", ".join(near) + ".")


def loudness(sound):
    samples = array.array("h", sound)
    return (sum(x * x for x in samples) / len(samples)) ** 0.5


class Conversation:
    """One call. open connects, run talks until it's over."""

    def __init__(self, key, model, voice, language, opening, about=None, log=None, pace=None, say=print):
        self.key, self.model, self.voice, self.language, self.opening = key, model, voice, language, opening
        self.role = FOR_FUN if about is None else FOR_CLAUDE.format(about=about.strip() or "nothing more than the first line.")
        self.log = [] if log is None else log
        self.pace = [] if pace is None else pace
        self.say = say
        self.ws = None
        self.handle = None      # to go on after the connection broke
        self.moving = False     # Google wants us to connect again
        self.plain = False      # it didn't like the finer settings
        self.notes = []         # what to tell it, besides the sound
        self.closing = 0        # when it hung up
        self.leave_by = 0       # when to hang up at the latest
        self.lively = 0         # when somebody spoke last
        self.mine = self.theirs = None  # what both say in this turn, as entries of the log
        self.heard = 0          # when they said the last bit of theirs
        self.paused = 0         # when they stopped speaking, until there's an answer
        self.mouth = None

    def setup(self):
        ask = {"model": "models/" + self.model,
               "generationConfig": {"responseModalities": ["AUDIO"]},
               "systemInstruction": {"parts": [{"text": RULES.format(role=self.role)}]},
               "tools": [{"functionDeclarations": [HANG_UP]}],
               "inputAudioTranscription": {}, "outputAudioTranscription": {}}
        if self.voice:  # or Google chooses
            ask["generationConfig"]["speechConfig"] = {"voiceConfig": {"prebuiltVoiceConfig": {"voiceName": self.voice}}}
            if self.language:
                ask["generationConfig"]["speechConfig"]["languageCode"] = self.language
        if not self.plain:
            ask |= {"sessionResumption": {"handle": self.handle} if self.handle else {},
                    "contextWindowCompression": {"triggerTokens": str(REMEMBERS),
                                                 "slidingWindow": {"targetTokens": str(REMEMBERS // 2)}}}
        return {"setup": ask}

    async def open(self):
        """Connects, or raises a Problem."""
        while True:
            ws = None
            try:
                ws = await connect(URL, additional_headers={"x-goog-api-key": self.key}, max_size=None,
                                   open_timeout=10, close_timeout=2)
                await ws.send(json.dumps(self.setup()))
                while "setupComplete" not in json.loads(await asyncio.wait_for(ws.recv(), 10)):
                    pass
                self.ws, self.moving = ws, False
                return
            except (OSError, asyncio.TimeoutError, WebSocketException, ValueError) as e:
                if ws:
                    await ws.close()
                problem = explain(e, self.key)
                # 1007 means that it doesn't know or like something we sent.
                if (self.language or not self.plain) and problem.startswith("Google ended") and getattr(getattr(e, "rcvd", None), "code", 0) == 1007:
                    self.say(f"{problem} Trying it with fewer settings.")
                    if self.language:
                        self.language = ""
                    else:
                        self.plain = True
                    continue
                raise Problem(problem) from e

    async def close(self):
        if self.ws:
            await self.ws.close()

    async def sample(self):
        """The opening as sound, without a call. Raises a Problem if that doesn't work."""
        await self.open()
        self.mouth = types.SimpleNamespace(sound=bytearray())

        async def answer():
            async for message in self.ws:
                message = json.loads(message)
                self.take(message)
                if message.get("serverContent", {}).get("turnComplete"):
                    return
        try:
            await self.ws.send(json.dumps({"realtimeInput": {"text": f"This is a test of your voice. Say only this: “{self.opening}”"}}))
            await asyncio.wait_for(answer(), 20)
        except (OSError, asyncio.TimeoutError, WebSocketException) as e:
            if not self.mouth.sound:
                raise Problem("Gemini didn't say anything." if isinstance(e, asyncio.TimeoutError) else explain(e, self.key)) from e
        finally:
            await self.close()
        if not self.mouth.sound:
            raise Problem("Gemini didn't say anything.")
        return bytes(self.mouth.sound)

    def tell(self, text):
        self.notes.append(text)

    def leave(self, words=""):
        """Ends the call, after a goodbye."""
        self.leave_by = self.leave_by or time.time() + 15
        self.tell((f"Say this now: “{words}”" if words else "Say a short goodbye now.") + " Then use hang_up.")

    async def run(self, ears, mouth, gone):
        """Talks until the call is over, and returns how it ended. ears.take() is what
        they said since the last time, mouth.sound is what will be played, and
        gone() tells whether they hung up."""
        self.mouth = mouth
        self.lively = time.time()
        self.notes.insert(0, f"They picked up. Begin with this: “{self.opening}”")
        listening = asyncio.create_task(self.listen())
        try:
            return await self.talk(ears, gone, listening)
        finally:
            listening.cancel()

    async def talk(self, ears, gone, listening):
        noise = 100.0  # how loud it is there while nobody speaks
        began = empty = time.time()
        while True:
            await asyncio.sleep(0.04)
            now = time.time()
            if gone():
                return "They hung up."
            if self.mouth.sound:
                empty = self.lively = now
            if self.closing and (now - max(empty, self.closing) > 1 or now - self.closing > 20):
                return "Gemini hung up."  # after its last word was played
            if self.leave_by and now > self.leave_by:
                return "It was ended."
            if now - self.lively > QUIET:
                return "Nobody said anything for a while, so it was ended."
            if now - began > LONGEST:
                return "It was ended after an hour."
            if listening.done():
                listening.result()  # raises what went wrong
            if self.moving:
                continue  # what they say waits in ears meanwhile
            try:
                while self.notes:
                    await self.ws.send(json.dumps({"realtimeInput": {"text": self.notes[0]}}))
                    self.notes.pop(0)
                sound = ears.take()
                if sound:
                    level = loudness(sound)
                    if level > max(300, noise * 3):
                        self.lively = self.paused = now
                    noise = min(level, noise * 1.002 + 0.1)  # steady noise stops counting after a while
                    await self.ws.send(json.dumps({"realtimeInput": {"audio": {
                        "mimeType": f"audio/pcm;rate={HEARS}", "data": base64.b64encode(sound).decode()}}}))
            except ConnectionClosed:
                pass  # listen notices it too

    async def listen(self):
        while True:
            why, since = None, time.time()
            try:
                async for message in self.ws:
                    self.take(json.loads(message))
                    if self.moving and not self.mine:  # not in the middle of a sentence
                        break
            except ConnectionClosed as e:
                why = e
            if self.closing:
                return
            if not self.handle or why and time.time() - since < 5:
                raise Problem(explain(why, self.key) if why else "Google ended the connection.")
            self.moving, old = True, self.ws
            self.mine = self.theirs = None
            self.say("Connecting to Gemini again")
            for tries in range(3):
                try:
                    await self.open()
                    break
                except Problem:
                    if tries == 2:
                        raise
                    await asyncio.sleep(1.5)
            await old.close()

    def take(self, message):
        now = time.time()
        for call in message.get("toolCall", {}).get("functionCalls", []):
            if call.get("name") == HANG_UP["name"]:
                self.closing = self.closing or now
        news = message.get("sessionResumptionUpdate", {})
        if news.get("resumable") and news.get("newHandle"):
            self.handle = news["newHandle"]
        if "goAway" in message and self.handle:
            self.moving = True
        said = message.get("serverContent", {})
        if text := said.get("inputTranscription", {}).get("text"):
            self.lively = now
            self.they_said(text, now)
        for part in said.get("modelTurn", {}).get("parts", []):
            sound = part.get("inlineData", {})
            if sound.get("mimeType", "").startswith("audio/"):
                if self.paused:
                    self.pace.append(now - self.paused)
                    self.paused = 0
                self.mouth.sound += base64.b64decode(sound["data"])
        if text := said.get("outputTranscription", {}).get("text"):
            if self.mine is None:
                self.mine = {"who": "gemini", "text": "", "at": now}
                self.log.append(self.mine)
            self.mine["text"] += text
        if said.get("interrupted"):
            last = next((e for e in reversed(self.log) if e["who"] == "gemini"), None)
            if last and self.mouth.sound:  # or they had heard all of it
                last["interrupted"] = True
            self.mouth.sound.clear()
        if said.get("interrupted") or said.get("turnComplete"):
            self.mine = self.theirs = None

    def they_said(self, text, now):
        """Their words come in pieces, and sometimes later than the answer to them."""
        if self.theirs is None or now - self.heard > 3 and self.mine:
            self.theirs = {"who": "user", "text": ""}
            last = self.log[-1] if self.log else {}
            late = now - last.get("at", 0) < 2 and not last.get("interrupted")
            self.log.insert(len(self.log) - late, self.theirs)
        self.theirs["text"] += text
        self.heard = now
