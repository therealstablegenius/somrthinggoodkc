import os


def env(name, default=""):
    return os.environ.get(name, default)


def envlist(name, default=""):
    return [x.strip() for x in env(name, default).split(",") if x.strip()]


class Config:
    headend = env("HEADEND_URL", "http://headend:8080").rstrip("/")
    ai_key = env("HEADEND_AI_KEY")            # matches headend "aiKey"
    listen = env("AI_LISTEN", "0.0.0.0:8090")
    api_key = env("AI_API_KEY")               # callers (edge/headend) -> this service
    data = env("AI_DATA", "/data")
    channels = envlist("AI_CHANNELS")         # channels to caption; empty = all
    # speech
    asr = env("ASR_ENGINE", "whisper")        # whisper | deepgram | off
    whisper_model = env("WHISPER_MODEL", "distil-small.en")
    whisper_device = env("WHISPER_DEVICE", "auto")  # auto | cuda | cpu
    deepgram_key = env("DEEPGRAM_API_KEY")
    spoken = env("CAPTION_LANG", "en")
    translate_to = envlist("TRANSLATE_TO", "es")
    # language models (Ollama)
    ollama = env("OLLAMA_URL", "http://ollama:11434").rstrip("/")
    llm = env("LLM_MODEL", "llama3.2:3b")
    vlm = env("VLM_MODEL", "llama3.2-vision")
    guard = env("GUARD_MODEL", "llama-guard3:1b")
    embed_model = env("EMBED_MODEL", "nomic-embed-text")
    openai_key = env("OPENAI_API_KEY")       # optional: text-embedding-3-small
    # storage
    database_url = env("DATABASE_URL")       # Postgres with pgvector; empty = in-memory vectors
    # AXIOM0 ledger (optional)
    axiom0_url = env("AXIOM0_URL").rstrip("/")
    axiom0_key = env("AXIOM0_API_KEY")
    # jobs
    markers_every = int(env("MARKERS_EVERY_MIN", "10"))
    highlights_every = int(env("HIGHLIGHTS_EVERY_MIN", "15"))
    epgfix_every = int(env("EPGFIX_EVERY_MIN", "60"))
    upscale_dirs = envlist("UPSCALE_DIRS")    # folders of masters to upscale (needs Real-ESRGAN + Vulkan GPU)
