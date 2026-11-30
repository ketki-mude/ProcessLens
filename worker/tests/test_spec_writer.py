"""The spec writer with a fake model and an in-memory store."""

import asyncio

from processlens_worker.spec import REQUIRED_SECTIONS, Job, SpecWriter

DIM = 8

SPEC = "# Invoice approval\n\n" + "\n\n".join(
    f"## {name}\n\n{name} text. Manager review waits 53.06 hours on average." for name in REQUIRED_SECTIONS
)


class FakeModel:
    def __init__(self) -> None:
        self.prompts: list[str] = []
        self.embedded: list[str] = []

    async def write(self, system: str, prompt: str) -> str:
        self.prompts.append(prompt)
        return SPEC

    async def embed(self, texts: list[str]) -> list[list[float]]:
        self.embedded.extend(texts)
        return [[0.1] * DIM for _ in texts]


class FakeStore:
    def __init__(self) -> None:
        self.jobs: dict[int, str] = {}
        self.specs: dict[int, dict] = {}
        self.audit: list[dict] = []

    async def spec_exists(self, run_id: int) -> bool:
        return run_id in self.specs

    async def mark_job(self, run_id: int, status: str, error: str = "") -> None:
        self.jobs[run_id] = status

    async def load_results(self, run_id: int) -> dict:
        return {
            "run": {"id": run_id, "cases": 3000, "events": 13699},
            "steps": [{"activity": "Manager review", "avg_wait_hours": 53.06, "repeat_occurrences": 575}],
        }

    async def save_spec(self, run_id, markdown, chunks, vectors, details) -> int:
        self.specs[run_id] = {"version": 1, "status": "draft", "markdown": markdown,
                              "chunks": chunks, "vectors": vectors}
        self.audit.append({"action": "spec.written", **details})
        self.jobs[run_id] = "succeeded"
        return 99

    async def load_spec(self, spec_id: int):
        return None

    async def chunks_exist(self, spec_id: int) -> bool:
        return False

    async def save_chunks(self, spec_id, chunks, vectors, details) -> None:
        raise AssertionError("not used in this test")


def test_write_spec_job_saves_v1_with_chunks_and_audit_once() -> None:
    store, model = FakeStore(), FakeModel()
    writer = SpecWriter(store, model, embed_dim=DIM, model_name="fake-model")
    job = Job.from_fields({"type": "write_spec", "run_id": "7", "attempt": "1"})

    asyncio.run(writer.handle(job))

    # The model got the discovery results, numbers exactly as stored.
    assert "53.06" in model.prompts[0] and "13699" in model.prompts[0]

    # Spec v1 is saved as a draft, with one embedded chunk per section.
    spec = store.specs[7]
    assert spec["version"] == 1 and spec["status"] == "draft"
    assert [c.section for c in spec["chunks"]] == REQUIRED_SECTIONS
    assert all(len(v) == DIM for v in spec["vectors"])
    assert model.embedded[0].startswith("title: Overview | text: ## Overview")

    # The audit log and job status record it.
    assert store.audit == [{"action": "spec.written", "run_id": 7, "version": 1,
                            "chunks": len(REQUIRED_SECTIONS), "model": "fake-model"}]
    assert store.jobs[7] == "succeeded"

    # A redelivered job does nothing: no second spec, no second model call.
    asyncio.run(writer.handle(job))
    assert len(model.prompts) == 1 and len(store.audit) == 1
