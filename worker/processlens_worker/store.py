"""PostgreSQL access for the spec worker (asyncpg)."""

from __future__ import annotations

import json
from typing import Any

import asyncpg

from .spec import Chunk

ACTOR = "spec-worker"

# The same wording the Go API attaches to results (discovery.StatDefinitions),
# so the spec explains numbers the way the UI and the agent do.
DEFINITIONS = {
    "wait_before_step": (
        "Time from the previous event in the same case to this step, averaged over every occurrence "
        "of the step. Repeated occurrences are included: for example, a second review after a case was "
        "sent back for correction counts too, and its wait is the time since the case was sent back."
    ),
    "wait_by_weekday": "The same waits, grouped by the weekday (UTC) on which the case's first event happened.",
    "rework_rate": "Share of the cases containing this step in which it happened more than once.",
    "variant_share": "Share of all cases that followed exactly this sequence of activities.",
    "finding_share": "Affected cases divided by the cases the rule applies to.",
    "bucket_share": "Share of the cases in this attribute range that contain the activity.",
}


def vector_literal(values: list[float]) -> str:
    """pgvector's text format, e.g. "[0.1,0.2]" (cast with ::vector in SQL)."""
    return "[" + ",".join(repr(float(v)) for v in values) + "]"


class PostgresStore:
    def __init__(self, pool: asyncpg.Pool) -> None:
        self._pool = pool

    async def spec_exists(self, run_id: int) -> bool:
        return await self._pool.fetchval("SELECT EXISTS (SELECT 1 FROM specs WHERE run_id = $1)", run_id)

    async def mark_job(self, run_id: int, status: str, error: str = "") -> None:
        await self._pool.execute(
            """
            INSERT INTO spec_jobs (run_id, status, error, attempts) VALUES ($1, $2, $3, ($2 = 'running')::int)
            ON CONFLICT (run_id) DO UPDATE
            SET status = $2, error = $3, updated_at = now(),
                attempts = spec_jobs.attempts + ($2 = 'running')::int
            """,
            run_id, status, error,
        )

    async def load_results(self, run_id: int) -> dict[str, Any]:
        """The discovery results of a run, shaped for the prompt."""
        async with self._pool.acquire() as conn:
            run = await conn.fetchrow(
                "SELECT id, log_id, case_count, event_count FROM discovery_runs WHERE id = $1 AND status = 'succeeded'",
                run_id)
            if run is None:
                raise LookupError(f"run {run_id} does not exist or has not succeeded")

            variants = await conn.fetch(
                "SELECT activities, case_count, round(share::numeric, 4) AS share FROM variants "
                "WHERE run_id = $1 ORDER BY position LIMIT 8", run_id)
            variant_count = await conn.fetchval("SELECT count(*) FROM variants WHERE run_id = $1", run_id)
            steps = await conn.fetch(
                """
                SELECT activity, occurrences, cases, repeat_occurrences, round(rework_rate::numeric, 4) AS rework_rate,
                       round((avg_wait_seconds / 3600)::numeric, 2) AS avg_wait_hours,
                       round((p90_wait_seconds / 3600)::numeric, 2) AS p90_wait_hours,
                       wait_by_weekday
                FROM step_stats WHERE run_id = $1 ORDER BY position
                """, run_id)
            edges = await conn.fetch(
                "SELECT from_activity, to_activity, count, round((avg_seconds / 3600)::numeric, 2) AS avg_hours "
                "FROM dfg_edges WHERE run_id = $1 ORDER BY position", run_id)
            findings = await conn.fetch(
                "SELECT kind, description, affected_cases, applicable_cases, round(share::numeric, 4) AS share, "
                "sample_case_ids FROM findings WHERE run_id = $1 ORDER BY position", run_id)
            patterns = await conn.fetch(
                "SELECT attribute, activity, buckets FROM attribute_patterns WHERE run_id = $1 ORDER BY position", run_id)

        def weekday_hours(raw: str) -> dict[str, Any]:
            return {day: {"count": w["count"], "avg_hours": round(w["avg_seconds"] / 3600, 2)}
                    for day, w in json.loads(raw).items()}

        def rounded_buckets(raw: str) -> list[dict[str, Any]]:
            return [{**b, "share": round(b["share"], 4)} for b in json.loads(raw)]

        return {
            "run": {"id": run["id"], "cases": run["case_count"], "events": run["event_count"]},
            "variant_count": variant_count,
            "top_variants": [{"activities": list(v["activities"]), "cases": v["case_count"], "share": v["share"]}
                             for v in variants],
            "steps": [{**{k: s[k] for k in ("activity", "occurrences", "cases", "repeat_occurrences",
                                            "rework_rate", "avg_wait_hours", "p90_wait_hours")},
                       "wait_by_weekday_hours": weekday_hours(s["wait_by_weekday"])} for s in steps],
            "transitions": [{"from": e["from_activity"], "to": e["to_activity"], "count": e["count"],
                             "avg_hours": e["avg_hours"]} for e in edges],
            "compliance_findings": [{**dict(f), "sample_case_ids": list(f["sample_case_ids"])} for f in findings],
            "attribute_patterns": [{"attribute": p["attribute"], "activity": p["activity"],
                                    "buckets": rounded_buckets(p["buckets"])} for p in patterns],
            "definitions": DEFINITIONS,
        }

    async def save_spec(self, run_id: int, markdown: str, chunks: list[Chunk],
                        vectors: list[list[float]], details: dict[str, Any]) -> int:
        """Save spec v1 (draft), its chunks, an audit entry and the job
        status in one transaction."""
        async with self._pool.acquire() as conn, conn.transaction():
            spec_id = await conn.fetchval(
                """
                INSERT INTO specs (run_id, version, content_md, status, created_by)
                VALUES ($1, (SELECT coalesce(max(version), 0) + 1 FROM specs WHERE run_id = $1), $2, 'draft', $3)
                RETURNING id
                """, run_id, markdown, ACTOR)
            await self._insert_chunks(conn, spec_id, chunks, vectors)
            await conn.execute(
                "INSERT INTO audit_log (actor, action, details) VALUES ($1, 'spec.written', $2::jsonb)",
                ACTOR, json.dumps({**details, "spec_id": spec_id}))
            await conn.execute(
                "UPDATE spec_jobs SET status = 'succeeded', error = '', spec_id = $2, updated_at = now() WHERE run_id = $1",
                run_id, spec_id)
        return spec_id

    async def load_spec(self, spec_id: int) -> str | None:
        return await self._pool.fetchval("SELECT content_md FROM specs WHERE id = $1", spec_id)

    async def chunks_exist(self, spec_id: int) -> bool:
        return await self._pool.fetchval("SELECT EXISTS (SELECT 1 FROM spec_chunks WHERE spec_id = $1)", spec_id)

    async def save_chunks(self, spec_id: int, chunks: list[Chunk],
                          vectors: list[list[float]], details: dict[str, Any]) -> None:
        async with self._pool.acquire() as conn, conn.transaction():
            await self._insert_chunks(conn, spec_id, chunks, vectors)
            await conn.execute(
                "INSERT INTO audit_log (actor, action, details) VALUES ($1, 'spec.embedded', $2::jsonb)",
                ACTOR, json.dumps(details))

    @staticmethod
    async def _insert_chunks(conn: asyncpg.Connection, spec_id: int, chunks: list[Chunk],
                             vectors: list[list[float]]) -> None:
        await conn.executemany(
            "INSERT INTO spec_chunks (spec_id, position, content, embedding) VALUES ($1, $2, $3, $4::vector)",
            [(spec_id, i + 1, c.text, vector_literal(v)) for i, (c, v) in enumerate(zip(chunks, vectors, strict=True))])
