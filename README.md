![banner](banner.webp)

# Battle Proxy Akira

A small, dependency-light LLM proxy that exposes an OpenAI-compatible client API
and forwards requests to one or more upstream providers. It supports chat
completions and responses, streaming via SSE, text and image inputs, synthetic
fallback aliases, optional metadata-only request logging, and live config
reload on `SIGHUP`.

## Build and run

```bash
make build
./llm-proxy -config ./config.json

# use /etc/battle-proxy-akira/config.json when present; otherwise use defaults
./llm-proxy

# or run via Make
make run
```

### CLI flags

```text
-addr string     server listen address (overrides config)
-config string   path to JSON config file
-help            show usage information
-verbose         log informational and debug messages
```

Reload config without restarting: `kill -HUP <pid>`.

### Arch Linux package and systemd service

The repository `PKGBUILD` creates a VCS package from the `main` branch. It
installs the binary as `/usr/bin/battle-proxy-akira`, the starter config as
`/etc/battle-proxy-akira/config.json`, and the unit
`battle-proxy-akira.service`. The config is a pacman backup file: local edits
are preserved during upgrades and conflicting updates are installed as a
`.pacnew` file.

After installing the package, edit the config and enable the service:

```sh
sudoedit /etc/battle-proxy-akira/config.json
sudo systemctl enable --now battle-proxy-akira.service
```

The service runs as the unprivileged `battle-proxy` account. A systemd-tmpfiles
rule makes the config readable by that account while keeping it non-world-
readable, so secrets in the config are not exposed to other local users. It
writes logs to the journal; if request logging is enabled, configure its path
under `/var/log/battle-proxy-akira/`. Reload edited configuration with
`sudo systemctl reload battle-proxy-akira.service`. For file-based provider
tokens, store the token under `/etc/battle-proxy-akira/` (the service cannot
read paths under `/home`) and grant the `battle-proxy` account read access to
the token file.

---

## Configuration file

The proxy reads a JSON file passed via `-config`. An explicit `-config` path
wins; otherwise, it loads `/etc/battle-proxy-akira/config.json` when that file
exists. If neither is available, it starts with built-in defaults (no upstream
providers; health endpoints only). The systemd service uses the `/etc` path
explicitly, so it fails to start if that file is missing.

All fields are optional except where noted. Unknown fields are rejected.

### Top-level shape

```jsonc
{
  "server": { /* ServerConfig */ },
  "client_auth": { /* ClientAuthConfig */ },
  "providers": { /* map<string, ProviderConfig> */ },
  "synthetic_models": { /* map<string, SyntheticModelConfig> */ },
  "logging": { /* LoggingConfig */ }
}
```

### `server`

Controls the local HTTP server.

| Field                  | Type   | Default        | Notes                                            |
|------------------------|--------|----------------|--------------------------------------------------|
| `addr`                 | string | `127.0.0.1:8080` | Listen address. Override at runtime with `-addr`. |
| `read_timeout_seconds` | int    | `30`           | Non-negative.                                    |
| `write_timeout_seconds`| int    | `0`            | `0` keeps streaming-friendly behavior.           |
| `idle_timeout_seconds` | int    | `120`          | Non-negative.                                    |
| `max_body_bytes`       | int64  | `20971520`     | Must be positive. 20 MiB by default.             |

Example:

```json
{
  "server": {
    "addr": "0.0.0.0:8080",
    "read_timeout_seconds": 30,
    "write_timeout_seconds": 0,
    "idle_timeout_seconds": 120,
    "max_body_bytes": 20971520
  }
}
```

### `client_auth`

Authenticates incoming client requests.

| Field       | Type   | Required when              | Notes                                   |
|-------------|--------|----------------------------|-----------------------------------------|
| `mode`      | string | always (defaults to `none`)| `none`, `static_bearer`, `bearer_tokens` |
| `tokens_env`| string | for bearer modes           | Env var name holding allowed token(s). |
| `tokens_val`| string | optional for `static_bearer` | Hardcoded client bearer token(s). |

Modes:

- `none` — no client auth.
- `static_bearer` — accepts token(s) from `tokens_val`, or falls back to the env var.
- `bearer_tokens` — accepts any token from a comma/newline-separated list in the env var.

Example:

```json
{
  "client_auth": {
    "mode": "static_bearer",
    "tokens_val": "local-dev-token"
  }
}
```

### `providers`

Map of upstream provider name to `ProviderConfig`.

```jsonc
{
  "providers": {
    "openai_api": { /* ProviderConfig */ },
    "codex":      { /* ProviderConfig */ }
  }
}
```

#### `ProviderConfig`

| Field    | Type                              | Required | Notes                                        |
|----------|-----------------------------------|----------|----------------------------------------------|
| `type`   | string                            | yes      | `openai_compatible` or `codex_responses`.    |
| `base_url` | string                          | yes      | Absolute `http(s)://...` URL.                |
| `reasoning_format` | string | no | For `openai_compatible` only: `openrouter` or `deepseek`. Omit for standard Chat forwarding. |
| `allow_redirects` | bool                   | no       | Follow redirects for model discovery and completion requests (default `false`). |
| `auth`   | `AuthConfig`                      | yes      | How to fetch the upstream token.             |
| `models` | map<string, `ModelConfig`>        | conditional | Required for `codex_responses`; OpenAI-compatible providers may discover models. |

#### Automatic model discovery

For an OpenAI-compatible provider with no configured models, the proxy
queries the upstream `GET /models` at startup and on config reload. Failed
or empty discovery results trigger per-provider background retries after
1, 2, 4, 8, … seconds, capped at five minutes (longer `Retry-After` hints
are honored). Discovery requests have a ten-second timeout. Retries stop
on a non-empty result. No completion or manual reload is needed.

`GET /v1/models` reads the local catalog without waiting on the network.
If discovery fails during a reload, an unchanged provider keeps its last
known catalog until recovery. The cache is in memory only, not shared with
changed providers or retained across restarts. Configured model lists are
never replaced by discovery. Failures and recovery are logged even without
`--verbose`.

#### `ModelConfig`

| Field       | Type     | Required | Notes                                   |
|-------------|----------|----------|-----------------------------------------|
| `modalities`| string[] | yes      | Subset of `text` and/or `image`.        |
| `reasoning_effort` | string | no | Default effort for this concrete model. Omit to use the upstream default. |

Example:

```jsonc
{
  "providers": {
    "openai_api": {
      "type": "openai_compatible",
      "base_url": "https://api.openai.com/v1",
      "auth": { "type": "bearer_env", "env": "OPENAI_API_KEY" },
      "models": {
        "gpt-5.2":      { "modalities": ["text", "image"], "reasoning_effort": "medium" },
        "gpt-5-mini":   { "modalities": ["text"] }
      }
      // Or omit `models` and the proxy will discover them from GET /models.
    }
  }
}
```

For ChatGPT subscription-backed Codex models, use the dedicated Responses
adapter. It decodes `ChatGPT-Account-ID` from the access-token JWT, always
streams from the Codex backend, and buffers when the downstream request is
non-streaming. It supports stateless native function calls and string tool
results. Reasoning effort is supported; reasoning history and built-in tools are not.

```jsonc
{
  "providers": {
    "codex": {
      "type": "codex_responses",
      "base_url": "https://chatgpt.com/backend-api/codex",
      "auth": {
        "type": "access_token_command",
        "command": ["codex-access-token", "--json"],
        "refresh_before_seconds": 120
      },
      "models": {
        "gpt-5.3-codex-spark": { "modalities": ["text", "image"] }
      }
    }
  }
}
```

The adapter forwards text, image inputs, and function-tool history through the
Codex Responses API. It forwards Responses `max_output_tokens` and Chat
`max_completion_tokens` (or legacy `max_tokens`) as `max_output_tokens`.
Limits must be positive; conflicting Chat limits return HTTP 400. Without
a limit the field is omitted. Reasoning tokens count toward this budget.
The proxy does not strip the limit on rejection or forward unknown
endpoint-specific fields. Actual enforcement depends on the upstream model.

### `auth` (provider token source)

How the proxy retrieves an upstream provider token. The proxy never logs
secrets or headers.

| Field                    | Type     | Notes                                                                                |
|--------------------------|----------|--------------------------------------------------------------------------------------|
| `type`                   | string   | `bearer_env`, `bearer_val`, `env_access_token`, `file_access_token`, `access_token_command`. |
| `env`                    | string   | Env var name (`bearer_env`, `env_access_token`).                                     |
| `value`                  | string   | Inline bearer token (`bearer_val`).                                                  |
| `file`                   | string   | File path (`file_access_token`).                                                     |
| `command`                | string[] | Command to run (`access_token_command`). Output: `{"access_token":"...", "expires_at":"RFC3339"}`. |
| `refresh_before_seconds` | int      | Optional refresh window for `access_token_command` when `expires_at` is present.     |

Examples:

```jsonc
// 1. API key from environment variable.
{ "type": "bearer_env", "env": "OPENAI_API_KEY" }

// 2. Inline API key in config.
{ "type": "bearer_val", "value": "sk-..." }

// 3. OAuth-style token from environment.
{ "type": "env_access_token", "env": "CODEX_ACCESS_TOKEN" }

// 4. OAuth-style token from a local file.
{ "type": "file_access_token", "file": "/etc/llm-proxy/codex-token" }

// 5. Token from a command (e.g. a refresh CLI). Caches until near expiry.
{
  "type": "access_token_command",
  "command": ["codex", "auth", "token", "--json"],
  "refresh_before_seconds": 120
}
```

If `access_token_command` returns `expires_at` (RFC3339), the token is cached
and re-fetched `refresh_before_seconds` before expiry. If no `expires_at` is
returned, the command is invoked on every request.

### `synthetic_models`

Exposes aliases that map to a fallback pool of provider:model candidates.

| Field        | Type     | Notes                                                |
|--------------|----------|------------------------------------------------------|
| `strategy`   | string   | `first_available` or `least_cost_available`.         |
| `expose`     | bool     | If true, alias appears in `GET /v1/models`.          |
| `candidates` | string[] | Ordered `provider:model` references.                 |

Example:

```json
{
  "synthetic_models": {
    "coding": {
      "strategy": "first_available",
      "expose": true,
      "candidates": [
        "openai_api:gpt-5.2",
        "openai_api:gpt-5-mini"
      ]
    }
  }
}
```

Resolution rules:

- The router skips candidates whose model lacks a required modality (e.g.
  image requests).
- Unavailable candidates (recent failures) are skipped.
- If all candidates are exhausted, the proxy returns `no_available_model`.

### `logging`

Optional request logging to a JSONL file. Token redaction is applied before
writes; logger failures do not fail requests.

| Field     | Type   | Required when           | Notes                                                |
|-----------|--------|-------------------------|------------------------------------------------------|
| `enabled` | bool   | always (default false)  | Master switch.                                       |
| `mode`    | string | when `enabled`          | `off`, `metadata_only`, or `invasive`.               |
| `path`    | string | when `enabled`          | Local JSONL file path. Created if missing.           |

Example:

```json
{
  "logging": {
    "enabled": true,
    "mode": "metadata_only",
    "path": "/var/log/llm-proxy/requests.jsonl"
  }
}
```

`metadata_only` logs request metadata only. `invasive` also logs the raw
request body plus per-attempt upstream response/stream chunks with baseline
secret redaction applied. For multi-request session stitching, send an optional
`X-Session-Id` header; it is logged alongside each `request_id`.

---

## Endpoints

| Method | Path                   | Description                                       |
|--------|------------------------|---------------------------------------------------|
| GET    | `/healthz`             | Liveness probe.                                   |
| GET    | `/readyz`              | Readiness probe.                                  |
| GET    | `/metrics`             | Runtime metrics in JSON (counts, latency p50/95/99). |
| GET    | `/v1/models`           | List configured models and exposed synthetic aliases. |
| POST   | `/v1/chat/completions` | OpenAI-compatible chat completions (text + image, streaming). |
| POST   | `/v1/responses`        | OpenAI-compatible responses (text + image, streaming). |

---

## One-shot WAV input (post-MVP)

Only `POST /v1/responses` with the exact direct model `codex:gpt-6.3-astra`
(configured on the `codex_responses` provider named `codex`) accepts audio.
No alias, discovery, other provider, Chat translation or text fallback. The
existing direct route needs no change to the text/image pool metadata.
Send one user message with one nonempty `input_text` and one
`{"type":"input_audio","audio_url":"data:audio/wav;base64,…"}`. Use a
canonical 44-byte WAV header, PCM16 mono or stereo, 8–48 kHz, at most
60 seconds, and stay within the server's JSON body limit. No file references,
external URLs, history, tools or storage. Even invasive logs omit the
transcript for audio, and malformed Responses requests are metadata-only.

Set `store:false` and an integer `max_output_tokens` (1–1024, e.g. 512).
The proxy forwards this ceiling unchanged **for audio**, never retries
without it, blocks redirects even with provider redirects enabled, and
buffers up to 2 MiB of upstream SSE before returning JSON or streaming
the validated text. Missing/invalid output usage or an overrun fails
closed. Incomplete results remain incomplete. This is not a local billing
cap: only the upstream can constrain generation. Some Codex routes reject
this parameter or audio; a catalog entry is not evidence of support.
Text and image inputs do not use the audio-specific buffering or 1024-token ceiling.

## Native function-calling transport

| Public API / provider | Native function-call support |
|-----------------------|------------------------------|
| `/v1/chat/completions` → `openai_compatible` | Supported for streaming and non-streaming transport, subject to upstream model capabilities. |
| `/v1/responses` → `openai_compatible` | Stateless function tools with text and `input_image.image_url`, streaming and non-streaming. Uses the upstream **Chat Completions** endpoint; does not require the upstream Responses API. |
| Chat or Responses → `codex_responses` | Text/image and stateless function-tool roundtrips in both modes. Upstream Codex Responses always streams. Reasoning effort is supported; reasoning replay is not. |

The Chat path preserves `tools`, `tool_choice`, `parallel_tool_calls`, message
`tool_calls`, `tool_call_id`, `name`, function names/argument strings and explicit
`content: null`. Multiple calls, mixed text/tool responses, image history and
out-of-order tool results retain their associations. API-specific message fields
are copied as opaque JSON through `ir.Message.Extra`; this is a compatible Chat
transport path, not a claim that other APIs/adapters interpret those fields.
Non-streaming Chat responses still expose only the first completion choice;
multiple tool calls within that choice are supported.

**Fallback privacy:** A retry on another provider can send the entire request
to that provider, including images, tool results and opaque message fields
such as vendor metadata or reasoning history. Only group providers authorized
to receive the same data. Otherwise pin the request to one provider.

Streaming Chat SSE data is passed through unchanged, including interleaved
argument fragments and call indices. The **client** assembles arguments, executes
only its permitted tools, and sends results as `role: "tool"` messages with the
matching `tool_call_id`. The proxy never executes tools. It expects `[DONE]`
from the Chat upstream: EOF or a read error before `[DONE]` can trigger fallback
only before the first client-visible event. After a tool delta, the proxy emits
`stream_interrupted` and closes without switching providers. Clients should not
execute incomplete calls or automatically repeat external tool side effects.

**Reasoning effort:** Set `reasoning_effort` under
`providers.<provider>.models.<model>`, not on an alias or in the model ID.
Override it per request with `"reasoning_effort": "high"` on Chat or
`"reasoning": {"effort": "high"}` on Responses. For either endpoint, the
proxy normally sends `reasoning_effort` to OpenAI-compatible Chat upstreams and
`reasoning.effort` to Codex.

Accepted levels are `none`, `minimal`, `low`, `medium`, `high`, and `xhigh`.
An explicit value (including `none`) applies to every attempt. Otherwise each
fallback candidate uses its own model default. With neither setting, the
proxy omits the option. Invalid levels fail config loading or return HTTP 400.
Not all models support every level. Upstream HTTP 400 is surfaced as
`invalid_request` without retrying at a lower level. A successful response
does not prove the model honored the setting.

**Provider-specific formats.** Set `reasoning_format` next to `type` on
the provider, not the model. The proxy never guesses from the URL or model ID.
For example, a provider entry inside `providers`:

```json
{
  "type": "openai_compatible",
  "base_url": "https://api.deepseek.com",
  "auth": {"type": "bearer_env", "env": "DEEPSEEK_API_KEY"},
  "reasoning_format": "deepseek",
  "models": {"deepseek-flash": {"modalities": ["text"], "reasoning_effort": "low"}}
}
```

| Format | Accepted proxy levels | Upstream Chat request |
|---|---|---|
| Omitted | All six | Standard `reasoning_effort`; existing vendor extensions pass through. |
| [`openrouter`](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens) | All six, subject to model support | `{"reasoning":{"effort":"high"}}` or the selected level, including `none`. Models with mandatory reasoning can reject `none`. |
| [`deepseek`](https://api-docs.deepseek.com/api/create-chat-completion/) | `none`, `low`, `high` | `none` sends only `{"thinking":{"type":"disabled"}}`; `low` and `high` send only `reasoning_effort`, which enables thinking. |

For direct DeepSeek Chat (`deepseek-flash`, `deepseek-v4-pro`), the proxy
rejects `minimal`, `medium` and `xhigh` rather than accepting DeepSeek's
[remapping](https://api-docs.deepseek.com/guides/thinking_mode/) to `low`,
`high` and `high`. Provider-only `max` is not a proxy level. For models
accessed **through OpenRouter**, use `openrouter`, not the direct API format.
Effort translation does not add reasoning history: DeepSeek tool dialogs
requiring `reasoning_content` replay need a client and path that preserve it.

Both explicit formats reserve the top-level Chat fields `thinking`,
`reasoning` and `include_reasoning`; use the standard client controls above
instead. Unsupported defaults fail configuration validation. Conflicts or
unrepresentable overrides return HTTP 400 before sending to that candidate,
including during fallback. With no effort set, neither format adds a control.

For Responses tool dialogs, send flat `type: "function"` tool definitions.
`tool_choice` supports `auto`, `required`, `none`, or a named function;
`parallel_tool_calls` accepts a boolean. Replay the original input and the
assistant's `output` items, then append one `function_call_output` with a string
`output` per returned `call_id` (not the output item's `id`). Results may be in
any order within a turn. In SSE, each function item has a stable `item_id` and
`output_index`, argument delta/done events, and a final item in
`response.completed`. An interrupted or malformed tool stream is not a
completed turn. Built-in/custom tools, array-valued tool results, `file_id`
images, server-side history (`previous_response_id` / `conversation`), and
reasoning items or summaries are not supported. Use an upstream model that
accepts ordinary stateless Chat tool-history replay without vendor-specific
continuation state.

When translating Responses or Codex tool output, the proxy accepts at most
128 calls and 8 MiB of decoded argument strings combined per response.
Exceeding either limit fails translation. These are not HTTP body limits
and do not apply to transparent Chat-to-Chat forwarding. Completed calls
require Chat `finish_reason: "tool_calls"` or a completed Codex response
with completed function items. Length-limited output remains incomplete.

Offline production-path regression tests (no real model or credentials):

```bash
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -count=1 -v ./cmd/llm-proxy \
  -run '^(TestNativeToolCLIRoundtrip|TestResponsesToolCLIRoundtrip|TestLiveModelMatrixOffline|TestCodexToolMatrixOffline)$'
```

This builds and starts `cmd/llm-proxy` with an isolated config, real runtime
manager/router/provider and real local HTTP on both sides. Only the model is
simulated by an `httptest` upstream; image bytes are synthetic. Tests cover both
response modes, parallel fragmented calls, tool-result history, alias resolution,
authentication, request IDs, usage and metadata-log secrecy. They also cover early
EOF fallback, interrupted tool streams and rejection of an unsupported Thinking
setting. They do not verify live model quality, a deployment or the installed binary.
Logging modes are unchanged: `metadata_only` does not acquire tool bodies;
`invasive` still records request/response bodies and therefore tool content.

### Opt-in integration tests with real models

Normal `go test` skips `TestLiveModelToolRoundtrips`. After authorizing a live
run, export `LLM_PROXY_LIVE_MODELS` as a JSON list of up to two model profiles.
Use each upstream's final API base URL (including `/v1` where required) and
exact model ID. A profile holds only a **variable name** (`token_env`), never
its secret. Inject bearer tokens from your environment or secret manager, not
from a repo file or a literal in the test command. The optional `thinking`
field accepts the same six levels on both adapters. Use a level supported
by the target model. A Codex
subscription profile sets `"provider":"codex_responses"`, uses
`"base_url":"https://chatgpt.com/backend-api/codex"`, and names an environment
variable holding a Codex access-token JWT.

```bash
# Illustrative profiles; replace the URLs, model IDs and token variable names.
export LLM_PROXY_LIVE_MODELS='[
  {"base_url":"https://api.example.invalid/v1","model":"vision-model-a","token_env":"PROVIDER_A_TOKEN","thinking":"high"},
  {"base_url":"https://api.example.invalid/v1","model":"vision-model-b","token_env":"PROVIDER_B_TOKEN"}
]'
LLM_PROXY_LIVE_TEST=1 go test -count=1 -timeout=15m -v ./cmd/llm-proxy \
  -run '^TestLiveModelToolRoundtrips$'
```

The matrix runs Chat and Responses, streaming and non-streaming, through the
real CLI. It requires the model to identify a random color in a generated PNG
via `record_color`, then echo a fresh receipt supplied as the tool result.
This is a protocol/capability check, not a model-quality benchmark. A model
profile needs vision, function tools, and the Chat parameters used in the test.
Each case uses at most two model requests (16 total), with bounded time/output,
no retries, fallback, discovery or upstream redirects, and stops on the first
failure. The test sets `store: false`, disables proxy request logging, and does
not print provider bodies or tokens. The provider still receives the generated
fixture and may apply its own data-retention policies.

**Redirect policy:** Redirects are now blocked by default, including for
existing configurations. Prefer the final upstream URL. Only set
`"allow_redirects": true` on a provider if all redirect targets are trusted:
307/308 can replay the entire request body. The live suite keeps redirects off.

---

## Full examples

### Minimal: defaults only

No `-config` and no `-addr`:

```bash
./llm-proxy
# /healthz, /readyz, /metrics are available; chat endpoints return no_available_model
```

### Single OpenAI-compatible provider

```json
{
  "server": { "addr": "127.0.0.1:8080" },
  "providers": {
    "openai_api": {
      "type": "openai_compatible",
      "base_url": "https://api.openai.com/v1",
      "auth": { "type": "bearer_env", "env": "OPENAI_API_KEY" },
      "models": {
        "gpt-5.2":    { "modalities": ["text", "image"] },
        "gpt-5-mini": { "modalities": ["text"] }
      }
    }
  },
  "synthetic_models": {
    "coding": {
      "strategy": "first_available",
      "expose": true,
      "candidates": ["openai_api:gpt-5.2", "openai_api:gpt-5-mini"]
    }
  },
  "logging": {
    "enabled": true,
    "mode": "metadata_only",
    "path": "./llm-proxy.jsonl"
  }
}
```

```bash
OPENAI_API_KEY=sk-... ./llm-proxy -config ./config.json
```

### Two providers, OAuth-style token, image-aware routing

```json
{
  "server": { "addr": "0.0.0.0:8080", "max_body_bytes": 33554432 },
  "client_auth": { "mode": "bearer_tokens", "tokens_env": "CLIENT_TOKENS" },
  "providers": {
    "openai_api": {
      "type": "openai_compatible",
      "base_url": "https://api.openai.com/v1",
      "auth": { "type": "bearer_env", "env": "OPENAI_API_KEY" },
      "models": {
        "gpt-5.2": { "modalities": ["text", "image"] }
      }
    },
    "codex": {
      "type": "openai_compatible",
      "base_url": "https://api.openai.com/v1",
      "auth": {
        "type": "access_token_command",
        "command": ["codex", "auth", "token", "--json"],
        "refresh_before_seconds": 120
      },
      "models": {
        "codex-1": { "modalities": ["text"] }
      }
    }
  },
  "synthetic_models": {
    "default": {
      "strategy": "first_available",
      "expose": true,
      "candidates": ["openai_api:gpt-5.2", "codex:codex-1"]
    },
    "vision": {
      "strategy": "first_available",
      "expose": true,
      "candidates": ["openai_api:gpt-5.2"]
    }
  }
}
```

```bash
CLIENT_TOKENS="token-a,token-b" \
  OPENAI_API_KEY=sk-... \
  ./llm-proxy -config ./config.json -addr :80
```

---

## Verbose diagnostics

`-verbose` enables informational and debug messages via `log/slog` without
sacrificing safety: bearer tokens, upstream API keys, and `Authorization`
headers are never logged. Diagnostics cover:

- Config source (file path vs. defaults) and overridden server address.
- Runtime manager build and reload state.
- Provider base URL, configured models, and token source type (not values).
- Router decisions (direct model, synthetic candidate accepted/skipped/rejected).
- Provider call lifecycle (request sent, status class, response received).
- Request logger mode and per-record JSONL writes.
- Metrics collector initialization, request and error recordings, snapshots.

## Make targets

```text
make build   # go build ./cmd/llm-proxy
make run     # build and run ./llm-proxy
```
