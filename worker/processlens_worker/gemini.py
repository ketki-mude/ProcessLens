"""Gemini, as the spec writer needs it (google-genai SDK, async API)."""

from __future__ import annotations

import asyncio

from google import genai
from google.genai import types

# How many embedding requests run at the same time.
EMBED_CONCURRENCY = 5


class GeminiSpecModel:
    def __init__(self, api_key: str, model: str, embed_model: str, embed_dim: int) -> None:
        self._client = genai.Client(api_key=api_key)
        self._model = model
        self._embed_model = embed_model
        self._embed_dim = embed_dim

    async def write(self, system: str, prompt: str) -> str:
        response = await self._client.aio.models.generate_content(
            model=self._model,
            contents=prompt,
            config=types.GenerateContentConfig(
                system_instruction=system,
                # The worker gives the model no tools; skip the SDK's tool loop.
                automatic_function_calling=types.AutomaticFunctionCallingConfig(disable=True),
            ),
        )
        text = response.text or ""
        if not text.strip():
            raise RuntimeError(f"{self._model} returned an empty spec")
        return text

    async def embed(self, texts: list[str]) -> list[list[float]]:
        # One request per text: gemini-embedding-2 is multimodal and treats a
        # list of texts as parts of ONE input, returning a single embedding.
        limit = asyncio.Semaphore(EMBED_CONCURRENCY)

        async def embed_one(text: str) -> list[float]:
            async with limit:
                response = await self._client.aio.models.embed_content(
                    model=self._embed_model,
                    contents=text,
                    config=types.EmbedContentConfig(output_dimensionality=self._embed_dim),
                )
            embeddings = response.embeddings or []
            if len(embeddings) != 1:
                raise RuntimeError(f"{self._embed_model} returned {len(embeddings)} embeddings for one text")
            return list(embeddings[0].values or [])

        # gather keeps the results in the same order as texts.
        return list(await asyncio.gather(*(embed_one(t) for t in texts)))
