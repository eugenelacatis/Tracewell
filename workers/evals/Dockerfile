# Build from the repo root:
#   docker build -f workers/evals/Dockerfile -t tracewell/evals .
FROM ghcr.io/astral-sh/uv:latest AS uv_bin
FROM python:3.12-slim

RUN apt-get update && apt-get install -y --no-install-recommends curl && rm -rf /var/lib/apt/lists/*

COPY --from=uv_bin /uv /uvx /bin/

WORKDIR /app

# Copy proto python package and dependency manifests first for Docker layer caching
COPY proto/gen/python /app/proto/gen/python
COPY workers/evals/pyproject.toml workers/evals/uv.lock workers/evals/.python-version /app/workers/evals/

WORKDIR /app/workers/evals
RUN uv sync --no-dev --no-install-project

ENV PATH="/app/workers/evals/.venv/bin:$PATH"
ENV EVALS_HTTP_ADDR=":8085"
ENV EVALS_KAFKA_BROKERS="kafka:29092"
ENV HF_HOME="/app/.cache/huggingface"
ENV TORCH_HOME="/app/.cache/torch"

# Pre-bake Detoxify('original') weights and tokenizer so HPA scale-out pods start offline cleanly
RUN uv run --no-dev --no-sync python -c "from detoxify import Detoxify; Detoxify('original')" \
    && chmod -R a+rX /app/.cache

COPY workers/evals/src /app/workers/evals/src
RUN uv sync --no-dev

ENV HF_HUB_OFFLINE=1

EXPOSE 8085

CMD ["python", "-m", "tracewell_evals.main"]
