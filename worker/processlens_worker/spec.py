"""Turn discovery results into a written, searchable process spec.

This module holds the logic only. It talks to the database and the model
through the small SpecStore and SpecModel protocols, so tests can use fakes.
"""

from __future__ import annotations

import json
import logging
import re
from dataclasses import dataclass
from typing import Any, Protocol

log = logging.getLogger(__name__)

REQUIRED_SECTIONS = [
    "Overview",
    "Standard path",
    "Variants and exceptions",
    "Rules",
    "Bottlenecks",
    "Compliance findings",
    "Open questions",
]

# Passages longer than this are split at paragraph boundaries.
MAX_CHUNK_CHARS = 1200

SYSTEM_PROMPT = f"""You write process specifications from process-mining results.

Rules:
- Use only the data you are given. Never invent steps, numbers, rules, causes, people or systems.
- State every number exactly as it appears in the data. You may add units ("hours") and convert shares to percentages (0.2001 is 20.01%).
- Use the activity names exactly as written in the data.
- The definitions in the data say what each statistic measures; follow them (for example, a step's wait includes repeat occurrences).
- If the data doesn't support something a reader would expect, list it under "Open questions" instead of guessing.
- Write Markdown: a level-1 title, then exactly these level-2 headings in this order: {", ".join("## " + s for s in REQUIRED_SECTIONS)}.
- Be concise: short paragraphs and bullet lists."""


class SpecModel(Protocol):
    """The language model, as the spec writer needs it."""

    async def write(self, system: str, prompt: str) -> str: ...

    async def embed(self, texts: list[str]) -> list[list[float]]: ...


class SpecStore(Protocol):
    """The database, as the spec writer needs it."""

    async def spec_exists(self, run_id: int) -> bool: ...

    async def mark_job(self, run_id: int, status: str, error: str = "") -> None: ...

    async def load_results(self, run_id: int) -> dict[str, Any]: ...

    async def save_spec(self, run_id: int, markdown: str, chunks: list[Chunk],
                        vectors: list[list[float]], details: dict[str, Any]) -> int: ...

    async def load_spec(self, spec_id: int) -> str | None: ...

    async def chunks_exist(self, spec_id: int) -> bool: ...

    async def save_chunks(self, spec_id: int, chunks: list[Chunk],
                          vectors: list[list[float]], details: dict[str, Any]) -> None: ...


class InvalidJob(ValueError):
    """A stream message that can never succeed (it is dead-lettered at once)."""


class SpecFormatError(RuntimeError):
    """The model's spec is missing required sections (the job is retried)."""


@dataclass(frozen=True)
class Job:
    """One message from the spec stream."""

    type: str
    run_id: int | None = None
    spec_id: int | None = None
    attempt: int = 1

    @classmethod
    def from_fields(cls, fields: dict[str, str]) -> Job:
        """Parse and validate the string fields of a Redis stream message."""
        job_type = fields.get("type", "")
        try:
            attempt = int(fields.get("attempt", "1"))
            if job_type == "write_spec":
                return cls(type=job_type, run_id=int(fields["run_id"]), attempt=attempt)
            if job_type == "embed_spec":
                return cls(type=job_type, spec_id=int(fields["spec_id"]), attempt=attempt)
        except (KeyError, ValueError) as e:
            raise InvalidJob(f"bad {job_type or 'job'} message {fields}: {e}") from e
        raise InvalidJob(f"unknown job type {job_type!r}")


@dataclass(frozen=True)
class Chunk:
    """A passage of a spec, embedded for search_spec."""

    section: str
    text: str

    def embedding_input(self) -> str:
        # gemini-embedding-2 takes the task as a prefix. Documents use this
        # form; the Go agent prefixes queries with "task: search result | query: ".
        return f"title: {self.section} | text: {self.text}"


def build_prompt(results: dict[str, Any]) -> str:
    """The user prompt: the discovery results as JSON."""
    return (
        "Write the process specification for this discovery run.\n\n"
        "DATA (JSON):\n" + json.dumps(results, indent=2, sort_keys=True, default=str)
    )


def _normalize_heading(title: str) -> str:
    # "1. Overview" or "Overview:" both count as "overview".
    return re.sub(r"^[\d.)\s]+", "", title).strip().rstrip(":").lower()


def missing_sections(markdown: str) -> list[str]:
    """Required sections that have no level-2 heading."""
    present = {_normalize_heading(line[3:]) for line in markdown.splitlines() if line.startswith("## ")}
    return [s for s in REQUIRED_SECTIONS if s.lower() not in present]


def chunk_markdown(markdown: str, max_chars: int = MAX_CHUNK_CHARS) -> list[Chunk]:
    """Split a spec into passages: one per section, and long sections at
    paragraph boundaries. Each passage starts with its heading, so it reads
    on its own when the agent finds it."""
    sections: list[tuple[str, list[str]]] = []
    for line in markdown.splitlines():
        if line.startswith("## "):
            sections.append((line[3:].strip(), [line]))
        elif sections:
            sections[-1][1].append(line)
        # Text before the first section (the title) is not a passage.

    chunks: list[Chunk] = []
    for title, lines in sections:
        heading, body = lines[0], "\n".join(lines[1:]).strip()
        current = heading
        for paragraph in (p.strip() for p in body.split("\n\n")):
            if not paragraph:
                continue
            if len(current) + len(paragraph) + 2 > max_chars and current != heading:
                chunks.append(Chunk(title, current))
                current = heading + " (continued)"
            current += "\n\n" + paragraph
        if current not in (heading, heading + " (continued)"):
            chunks.append(Chunk(title, current))
    return chunks


class SpecWriter:
    """Handles spec jobs: write a spec for a run, or embed a spec version."""

    def __init__(self, store: SpecStore, model: SpecModel, embed_dim: int, model_name: str = "") -> None:
        self._store = store
        self._model = model
        self._embed_dim = embed_dim
        self._model_name = model_name

    async def handle(self, job: Job) -> None:
        if job.type == "write_spec" and job.run_id is not None:
            await self.write_spec(job.run_id)
        elif job.type == "embed_spec" and job.spec_id is not None:
            await self.embed_spec(job.spec_id)
        else:
            raise InvalidJob(f"cannot handle {job}")

    async def write_spec(self, run_id: int) -> int | None:
        """Write, chunk, embed and save spec version 1 for a run.

        A redelivered job finds the spec already saved and does nothing, so
        a crash between saving and acknowledging can't create a duplicate.
        """
        if await self._store.spec_exists(run_id):
            log.info("spec for run %d already exists; nothing to do", run_id)
            await self._store.mark_job(run_id, "succeeded")
            return None

        await self._store.mark_job(run_id, "running")
        results = await self._store.load_results(run_id)
        markdown = (await self._model.write(SYSTEM_PROMPT, build_prompt(results))).strip()

        if missing := missing_sections(markdown):
            raise SpecFormatError(f"the spec is missing sections: {', '.join(missing)}")

        chunks = chunk_markdown(markdown)
        vectors = await self._embed(chunks)
        spec_id = await self._store.save_spec(run_id, markdown, chunks, vectors, {
            "run_id": run_id,
            "version": 1,
            "chunks": len(chunks),
            "model": self._model_name,
        })
        log.info("wrote spec %d for run %d (%d chunks)", spec_id, run_id, len(chunks))
        return spec_id

    async def embed_spec(self, spec_id: int) -> None:
        """Chunk and embed an existing spec version (for example one created
        by approving a proposal)."""
        if await self._store.chunks_exist(spec_id):
            log.info("spec %d is already embedded; nothing to do", spec_id)
            return
        markdown = await self._store.load_spec(spec_id)
        if markdown is None:
            raise InvalidJob(f"spec {spec_id} does not exist")
        chunks = chunk_markdown(markdown)
        vectors = await self._embed(chunks)
        await self._store.save_chunks(spec_id, chunks, vectors, {"spec_id": spec_id, "chunks": len(chunks)})
        log.info("embedded spec %d (%d chunks)", spec_id, len(chunks))

    async def _embed(self, chunks: list[Chunk]) -> list[list[float]]:
        if not chunks:
            raise SpecFormatError("the spec has no sections to embed")
        vectors = await self._model.embed([c.embedding_input() for c in chunks])
        if len(vectors) != len(chunks):
            raise RuntimeError(f"got {len(vectors)} embeddings for {len(chunks)} chunks")
        for v in vectors:
            if len(v) != self._embed_dim:
                raise RuntimeError(f"embedding has {len(v)} dimensions, want {self._embed_dim}")
        return vectors
