# Build from the repo root, because Fernpay installs the Tracewell SDK from sdk/python:
#   docker build -f examples/fernpay/Dockerfile -t tracewell/fernpay .
FROM ghcr.io/astral-sh/uv:latest AS uv_bin
FROM python:3.11-slim

COPY --from=uv_bin /uv /uvx /bin/
ENV UV_PYTHON_DOWNLOADS=never UV_LINK_MODE=copy

# Only the files each project needs, so local .venv folders never reach the image.
COPY sdk/python/pyproject.toml sdk/python/README.md /app/sdk/python/
COPY sdk/python/src /app/sdk/python/src
COPY examples/fernpay/pyproject.toml examples/fernpay/uv.lock examples/fernpay/.python-version examples/fernpay/README.md /app/examples/fernpay/

WORKDIR /app/examples/fernpay
RUN uv sync --no-dev --frozen --no-install-project
COPY examples/fernpay/src /app/examples/fernpay/src
RUN uv sync --no-dev --frozen

RUN useradd --uid 10001 --no-create-home app
USER app
ENV PATH="/app/examples/fernpay/.venv/bin:$PATH" FERNPAY_ADDR="0.0.0.0:8090"
EXPOSE 8090
HEALTHCHECK --interval=10s --timeout=3s CMD ["python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8090/healthz', timeout=2)"]
CMD ["fernpay"]
