"""Run the spec worker: python -m processlens_worker"""

from __future__ import annotations

import asyncio
import logging
import os
import signal
import socket
import sys

import asyncpg
from redis.asyncio import Redis

from .consumer import Consumer
from .gemini import GeminiSpecModel
from .spec import SpecWriter
from .store import PostgresStore

# Must match spec_chunks.embedding (migration 000003).
EMBEDDING_COLUMN_SIZE = 768


def env(name: str, default: str | None = None) -> str:
    """A required (or defaulted) setting, trimmed: a stray space in .env must
    not break an API key."""
    value = os.environ.get(name, default if default is not None else "").strip()
    if not value:
        sys.exit(f"spec worker: {name} is required")
    return value


async def main() -> None:
    logging.basicConfig(level=os.environ.get("LOG_LEVEL", "INFO").upper(),
                        format="%(asctime)s %(levelname)s %(name)s: %(message)s")
    embed_dim = int(env("EMBED_DIM", str(EMBEDDING_COLUMN_SIZE)))
    if embed_dim != EMBEDDING_COLUMN_SIZE:
        sys.exit(f"spec worker: EMBED_DIM is {embed_dim} but the database stores {EMBEDDING_COLUMN_SIZE} dimensions")

    pool = await asyncpg.create_pool(env("DATABASE_URL"), min_size=1, max_size=4)
    # The read timeout must be longer than the consumer's 5s blocking read.
    redis = Redis.from_url(env("REDIS_URL"), decode_responses=True, socket_timeout=30)
    store = PostgresStore(pool)
    model_name = env("GEMINI_MODEL")
    model = GeminiSpecModel(env("GEMINI_API_KEY"), model_name, env("GEMINI_EMBED_MODEL"), embed_dim)
    consumer = Consumer(redis, SpecWriter(store, model, embed_dim, model_name), store,
                        name=f"{socket.gethostname()}-{os.getpid()}")

    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stop.set)  # finish the current job, then exit

    try:
        await consumer.run(stop)
    finally:
        await redis.aclose()
        await pool.close()
        logging.getLogger(__name__).info("spec worker stopped")


if __name__ == "__main__":
    asyncio.run(main())
