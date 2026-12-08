# llm-exporter

A [Prometheus](https://prometheus.io) exporter for local model servers. It reports
which models are currently loaded, how much memory they use and, where the server
tells us, how long they stay loaded.

Supported servers:

- [Ollama](https://ollama.com) (GGUF and MLX models)
- [mlx-audio](https://github.com/Blaizzy/mlx-audio) server

Each collector is optional and off by default. The exporter is a single static
binary (no cgo) for macOS and Linux.

## Quick start

```sh
llm-exporter -ollama -mlx-audio
curl -s localhost:9877/metrics
```

At least one of `-ollama` / `-mlx-audio` is required.

**Run the exporter natively on the machine that runs the model servers**, as the same
user (or root). It reads the memory of the servers' processes, which does not work
from a container or another host.

## Flags

```
-listen              :9877
-ollama              false  (enable the Ollama collector)
-ollama-url          http://localhost:11434
-ollama-models-dir   $OLLAMA_MODELS or ~/.ollama/models
-mlx-audio           false  (enable the mlx-audio collector)
-mlx-audio-url       http://127.0.0.1:8000
-mlx-audio-match     mlx_audio.server
-mlx-audio-hf-cache  $HF_HUB_CACHE, $HF_HOME/hub or ~/.cache/huggingface/hub
```

The environment variables in the defaults are read from the exporter's own
environment, which is not necessarily the one of the model server. If the server
uses a custom model location, pass it explicitly.

## Metrics

### Ollama

| Metric | Labels | Description |
|---|---|---|
| `ollama_up` | – | 1 if `GET /api/ps` answered |
| `ollama_model_memory_bytes` | `model` | Memory of a loaded model (`size` from `/api/ps`). Measured by the runner for MLX models, Ollama's estimate for GGUF models |
| `ollama_model_vram_bytes` | `model` | Part of it on the GPU (`size_vram`) |
| `ollama_model_context_length` | `model` | Context length the model is loaded with |
| `ollama_model_expires_in_seconds` | `model` | Time until the model is unloaded. **Absent** for models kept loaded forever (`keep_alive: -1`) |
| `ollama_model_info` | `model`, `family`, `parameter_size`, `quantization`, `format` | Always 1 |
| `ollama_runner_memory_bytes` | `model`, `runner`, `pid` | Measured memory of each runner process (macOS: `phys_footprint`, the "Memory" column of Activity Monitor, including GPU allocations; other systems: RSS) |

**Runner discovery:** a runner is any descendant process of `ollama serve` that has a
`--model` argument, whatever the binary is called. Two kinds are known:

- MLX models: `ollama runner --model <model name> …` – the name is used as is.
- GGUF models: `llama-server --model <…/blobs/sha256-…> …` – the blob hash is mapped
  to model names through the manifests in `--ollama-models-dir`
  (`manifests/<host>/<namespace>/<model>/<tag>`). Layers shared between models
  (template, license, params, system, messages) are ignored. If several tags share
  the same weights, the ones loaded according to `/api/ps` are preferred.

The runners' own (internal) HTTP APIs are deliberately not used. If Ollama is not
started as `ollama serve` (for example by a desktop app), runners may not be found.

### mlx-audio

Only what is visible from outside the server is used; mlx-audio is not patched.

| Metric | Labels | Description |
|---|---|---|
| `mlx_audio_up` | – | 1 if `GET /v1/models` answered |
| `mlx_audio_model_loaded` | `model` | A model is loaded in the server (from `GET /v1/models`) |
| `mlx_audio_model_weights_bytes` | `model` | Size of the model's weight files, an approximation of its memory (not measured) |
| `mlx_audio_process_memory_bytes` | `pid` | Measured memory of the server process (matched by `-mlx-audio-match` in its command line) |

Limits:

- All models live in one process, so the measured memory cannot be split per model.
  `process_memory - sum(weights)` is roughly the runtime overhead (Python, activations, MLX cache).
- Weight sizes come from the Hugging Face cache (`<hf-cache>/models--<org>--<name>/snapshots/<rev>`)
  or a local model directory. If the server uses another cache, set `-mlx-audio-hf-cache`;
  a loaded model whose files cannot be found is logged once.
- If a repo ships several weight formats, only the first one present is counted
  (`.safetensors`, `.npz`, `.gguf`, `.bin`, `.pt`, `.pth`).
- mlx-audio loads models on first use and unloads them only on request, so there is no
  expiry metric.

## Installation

Download a binary for macOS or Linux (arm64/amd64) from the releases page, or build it:

```sh
go build -o llm-exporter .
```

There is no cgo: on macOS, process memory is read through libproc loaded at runtime
(`purego`), so every target can be cross-compiled from any OS, e.g.
`GOOS=darwin GOARCH=arm64 go build`.

### launchd (macOS)

`contrib/llm-exporter.plist` is a template: replace `YOUR_USER`, adjust the arguments
and the binary path, then copy it to `/Library/LaunchDaemons/` and load it. The service
must run as the user that runs the model servers (or as root); custom paths such as
`-mlx-audio-hf-cache` must point to that user's directories.

## Prometheus

```yaml
scrape_configs:
  - job_name: llm
    static_configs:
      - targets: ["localhost:9877"]
```

## Development

```sh
go vet ./... && go test ./...
```

- `main.go` – flags, HTTP server
- `ollama.go` – Ollama collector, manifest mapping, runner discovery
- `mlxaudio.go` – mlx-audio collector
- `mem_darwin.go` / `mem_other.go` – process memory (`phys_footprint` / RSS)

CI (`.github/workflows/build.yml`) tests and builds all targets, and attaches the
binaries to a GitHub release for every `vX.Y.Z` tag.
