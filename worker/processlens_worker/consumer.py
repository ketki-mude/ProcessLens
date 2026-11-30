"""Read spec jobs from a Redis stream with a consumer group.

A message is acknowledged only after its job succeeded, or after it was
handed on: re-queued with attempt + 1, or (after the last attempt, or if it
can never succeed) copied to the dead-letter stream.
"""

from __future__ import annotations

import asyncio
import logging

from redis.asyncio import Redis
from redis.exceptions import ConnectionError as RedisConnectionError
from redis.exceptions import ResponseError
from redis.exceptions import TimeoutError as RedisTimeoutError

from .spec import InvalidJob, Job, SpecStore, SpecWriter

log = logging.getLogger(__name__)

STREAM = "processlens:spec-jobs"  # shared with the Go API (internal/jobs)
GROUP = "spec-writers"
MAX_ATTEMPTS = 3
CLAIM_IDLE_MS = 60_000  # reclaim messages a crashed worker left unacknowledged


class Consumer:
    def __init__(self, redis: Redis, writer: SpecWriter, store: SpecStore, name: str,
                 stream: str = STREAM, group: str = GROUP, max_attempts: int = MAX_ATTEMPTS,
                 block_ms: int = 5000, retry_delay_s: float = 2.0) -> None:
        self._redis = redis
        self._writer = writer
        self._store = store
        self._name = name
        self._stream = stream
        self._dead = stream + ":dead"
        self._group = group
        self._max_attempts = max_attempts
        self._block_ms = block_ms
        self._retry_delay_s = retry_delay_s

    async def ensure_group(self) -> None:
        try:
            await self._redis.xgroup_create(self._stream, self._group, id="0", mkstream=True)
        except ResponseError as e:
            if "BUSYGROUP" not in str(e):  # the group already exists
                raise

    async def run(self, stop: asyncio.Event) -> None:
        await self.ensure_group()
        log.info("waiting for jobs on %s as %s", self._stream, self._name)
        while not stop.is_set():
            try:
                await self._poll()
            except (RedisConnectionError, RedisTimeoutError) as e:
                # Redis restarting or briefly unreachable: wait and try again.
                log.warning("Redis unavailable (%s); retrying in 2s", e)
                await asyncio.sleep(2)

    async def _poll(self) -> None:
        _, claimed, *_ = await self._redis.xautoclaim(
            self._stream, self._group, self._name, min_idle_time=CLAIM_IDLE_MS, start_id="0-0", count=10)
        for msg_id, fields in claimed:
            await self.process(msg_id, fields)

        batches = await self._redis.xreadgroup(
            self._group, self._name, {self._stream: ">"}, count=1, block=self._block_ms)
        for _, messages in batches or []:
            for msg_id, fields in messages:
                await self.process(msg_id, fields)

    async def process(self, msg_id: str, fields: dict[str, str]) -> None:
        try:
            job = Job.from_fields(fields)
            await self._writer.handle(job)
            log.info("job %s done: %s", msg_id, fields)
        except InvalidJob as e:
            log.error("job %s can never succeed: %s", msg_id, e)
            await self._dead_letter(fields, str(e))
        except Exception as e:  # any other failure is retried, up to the limit
            await self._retry_or_give_up(job, fields, e)
        await self._redis.xack(self._stream, self._group, msg_id)

    async def _retry_or_give_up(self, job: Job, fields: dict[str, str], error: Exception) -> None:
        reason = f"{type(error).__name__}: {error}"
        if job.attempt < self._max_attempts:
            log.warning("job attempt %d/%d failed (%s); retrying", job.attempt, self._max_attempts, reason)
            await asyncio.sleep(self._retry_delay_s * job.attempt)
            await self._redis.xadd(self._stream, {**fields, "attempt": str(job.attempt + 1)})
            return
        log.error("job failed after %d attempts: %s", job.attempt, reason)
        await self._dead_letter(fields, reason)
        if job.run_id is not None:
            await self._store.mark_job(job.run_id, "failed", reason[:500])

    async def _dead_letter(self, fields: dict[str, str], reason: str) -> None:
        await self._redis.xadd(self._dead, {**fields, "error": reason[:500]})
