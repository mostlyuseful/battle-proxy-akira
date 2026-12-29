# Project Memory

## Decisions

### Codex text and image output limits

- Direct Codex Astra probe, `store:false`, streaming, no retries: a long text request and a synthetic PNG description each ended at exactly 64 output tokens with `response.incomplete` / `max_output_tokens` (9 and 44 reasoning tokens respectively). This verifies Astra on those two inputs, not every model. `internal/provider/codex_responses.go` now forwards explicit caps for all Codex requests; the separate audio restrictions remain in force.
- Six additional direct calls, no retries, same 64-token cap: 40 sentences on the water cycle or a description of a synthetic 384×384 PNG. Luna (`gpt-6-luna`) and Sol (`gpt-6.2-sol`) each returned HTTP 200, `response.incomplete` / `max_output_tokens`, 64 output tokens (0 reasoning) on both inputs. Terra (`gpt-6.2-terra`) returned HTTP 400 on both, no usage. Both errors matched an unsupported/unknown-parameter check but neither mentioned `max_output_tokens`; the exact detail was not retained. The local Codex catalog listed `gpt-6.1-terra`, not `gpt-6.2-terra`.
- Two authorized direct probes with the corrected `gpt-6.1-terra` ID and the same inputs, no retries: both HTTP 200, returned model `gpt-6.1-terra`, `response.incomplete` / `max_output_tokens`. Text and image used 27 and 208 input tokens respectively, each with exactly 64 output tokens (0 reasoning). The earlier 400s are consistent with a wrong model ID, not evidence against output limits.

### Recovery after an offline boot

- A service can start before usable connectivity despite `network-online.target`. A reload restored the missing dynamic models; the original upstream error was not logged. The offline CLI regression in `cmd/llm-proxy/discovery_test.go` reproduced the missing automatic retry with a local 503, not a live provider.
- The manager owns retry workers per snapshot. Keep the validated config separate from the router's copy-on-write catalog: on failed discovery at reload, reuse the previous catalog only for identical provider configuration, never for a changed endpoint or static-to-dynamic switch. Listing stays local; explicit model resolution can still discover lazily. See `internal/runtime/discovery.go` and `internal/runtime/discovery_test.go`.

### Native Chat tool transport (offline-qualified)

- Scope approved in the Execute-Slice dialogue for `api.native-tool-roundtrip`: only `/v1/chat/completions` → `openai_compatible`, streaming and non-streaming. Responses/Codex tools and any live model/deployment qualification remain outside this packet.
- Implementation: `ir.Message.Extra` carries copied opaque Chat message fields (`tool_calls`, `tool_call_id`, vendor extensions); `Name` and `ContentNull` preserve message identity and explicit null versus empty text. Both request and response translators plus `ChatMessage.MarshalJSON` retain these fields. This does not make incompatible adapters understand Chat extensions.
- Streaming remains raw SSE data pass-through, not server-side argument assembly/tool execution. `cmd/llm-proxy/native_tools_test.go:TestNativeToolCLIRoundtrip` builds the actual CLI and verifies its config → runtime manager → router → provider → local HTTP boundary, replaying received parallel calls with out-of-order tool results. Model responses and image bytes are synthetic; no real provider capability is established.
- The OpenAI-compatible adapter terminates on `[DONE]`. Earlier EOF/read failure becomes a stream error: fallback is allowed only before the first visible SSE event; after a tool delta the client gets `stream_interrupted`, not a successful empty or truncated turn.
- `reasoning_effort=high` is forwarded separately from the model route. The offline CLI test confirms a simulated upstream HTTP 400 for an unsupported parameter surfaces as `invalid_request`; the proxy cannot verify whether a successful upstream honors the setting. Parent task records remaining criteria and verification commands.

### Go module path default

- Context: `project.bootstrap` needed to initialize a Go module, but the spec does not define a public repository/import path and the git repo has no remote configured.
- Decision: use the local module path `battle-proxy-akira` for now.
- Rejected alternatives: a guessed hosted path such as `github.com/.../battle-proxy-akira`, because it would encode an unconfirmed remote location.
- Affected area: Go module/import paths for the initial server skeleton; can be changed later before publishing if a canonical remote path is chosen.

### OpenAI-compatible error status defaults

- Context: `api.openai-errors` required suitable HTTP status mappings, but the spec only enumerates internal codes and example JSON, not exact statuses/types.
- Decision: map invalid requests to 400, unknown models to 404, unsupported modality to 422, no available model/provider exhaustion to 503, upstream/stream interruption/provider auth failures to 502, rate limits to 429, and policy denial to 403. Use `proxy_routing_error` for routing/model lookup failures, `proxy_upstream_error` for provider/upstream failures, `policy_denied` for policy failures, and `invalid_request_error` otherwise.
- Rejected alternatives: returning 400 for unknown models/no available providers, because distinguishing missing models and temporarily unavailable routing is more useful to clients and operations.
- Affected area: API error compatibility and future handler/provider error reporting.

### Config loader defaults and strictness

- Context: `config.json-loader` needed sensible defaults and validation behavior, but the spec did not define what happens when no config path is supplied or whether unknown JSON fields are allowed.
- Decision: `config.Load("")` returns a local-development config that can boot health endpoints without providers, with client auth disabled, logging off, and server defaults from the spec. Explicit JSON is decoded strictly with unknown fields rejected, then validated.
- Rejected alternatives: requiring providers for default config, because that would prevent a fresh checkout from booting health endpoints; silently ignoring unknown fields, because typo detection is more useful for operator-managed config.
- Affected area: config loading/validation and future command-line startup behavior.

### Core IR response and event shape

- Context: `ir.core-types` defined Request/Message/ContentPart/SamplingParams in the spec, but Response, Event, Model, usage, and error details were under-specified.
- Decision: keep the IR provider-neutral and minimal: non-streaming `Response` has one assistant `Message`, finish reason, optional usage, metadata, and raw body; streaming `Event` carries a generic type, optional delta/text, finish reason, usage, error, metadata, and raw JSON; `Model` carries ID/provider/name/modalities/synthetic metadata. Request also includes `Extra map[string]json.RawMessage` alongside `RawBody` for unknown provider-compatible fields.
- Rejected alternatives: mirroring OpenAI Chat Completions choices/chunks directly in the IR, because that would leak edge API shape into provider interfaces and make future Responses/non-OpenAI adapters harder.
- Affected area: provider interface implementations, OpenAI translation, routing modality checks, and logging metadata.

### Chat Completions MVP parsing scope

- Context: `openai.chat-types` needed request/response structs and text normalization, while image content parts are explicitly a later task and OpenAI allows `stop` as either a string or array.
- Decision: parse Chat Completions with custom stdlib JSON types that preserve raw body and unknown top-level/message fields; support simple string `content` only for now and return a clear decode error for multimodal content arrays; normalize `stop` string or array into IR `[]string`; provide minimal non-streaming response structs and IR-to-Chat response conversion.
- Rejected alternatives: accepting and partially ignoring multimodal content arrays before modality support exists, because that could silently drop images; modeling every OpenAI request/response field now, because unknown fields can be preserved without expanding MVP scope.
- Affected area: OpenAI edge parsing, future image content parsing, provider request forwarding, and Chat Completions response rendering.

### OpenAI-compatible provider MVP behavior

- Context: `provider.openai-nonstream` required an MVP provider interface and non-streaming adapter, but streaming, retries, circuit breaking, and provider-specific error parsing are later tasks.
- Decision: define the full provider-neutral interface now (`Name`, `Complete`, `Stream`, `Models`, `Health`) but implement only non-streaming `Complete` for OpenAI-compatible providers; `Stream` returns `ErrStreamingUnsupported`, `Models` returns configured model metadata, and `Health` only checks context for now. `Complete` builds a fresh Chat Completions body from IR, forces `stream=false`, appends `/chat/completions` to the configured `base_url`, forwards preserved unknown top-level fields, and does not include upstream error bodies in returned status errors.
- Rejected alternatives: reusing the raw incoming request body as-is, because synthetic model resolution and stream forcing need controlled mutation; fetching live upstream `/models` in this task, because static config is enough for the first non-streaming provider and live discovery is out of scope.
- Affected area: provider adapter contract, router integration, future streaming provider work, and upstream error handling.

### Static direct model routing defaults

- Context: `router.static-model` needed deterministic direct model resolution and error behavior, but duplicate model names across providers and missing provider instances were not specified.
- Decision: support both direct model names and explicit `provider:model` notation. Direct model names are resolved by lexicographically sorted provider name for deterministic behavior when multiple providers configure the same model. A model absent from config returns `unknown_model`; a configured model whose provider instance is unavailable returns `no_available_model`. Static router `MarkSuccess`/`MarkFailure` are no-ops until fallback/circuit-breaker tasks.
- Rejected alternatives: treating duplicate direct model names as ambiguous errors, because a deterministic first-provider rule keeps the MVP simple; returning `unknown_model` when the provider instance is missing, because the model is configured but temporarily unroutable.
- Affected area: router integration, future synthetic alias expansion, API error mapping, and logging of requested vs provider model.

### Synthetic alias routing behavior

- Context: `router.synthetic-models` needed alias expansion, exposed model metadata, and response model rewriting, but alias/direct-name precedence, unavailable provider instances, and unsupported future strategies were not fully specified.
- Decision: explicit `provider:model` notation takes precedence; otherwise a configured synthetic alias takes precedence over direct model lookup. `first_available` aliases expand to configured candidate order, skipping candidates whose provider instance is not currently registered; if all configured candidates are skipped, return `no_available_model`. Exposed aliases appear as synthetic `ir.Model` records with provider `proxy`. `RouteCandidate` keeps requested alias plus actual provider/model and provides helpers to rewrite provider requests to the concrete model and responses back to the requested model.
- Rejected alternatives: returning unavailable candidates for later failures, because the router can only route to registered provider instances today; treating unsupported strategies as `unknown_model`, because the alias exists but is not routable by the current strategy implementation.
- Affected area: synthetic alias routing, `/v1/models` implementation, logging requested vs resolved model, and future fallback/strategy tasks.

### SSE helper parsing and writing defaults

- Context: `sse.helpers` needed OpenAI-compatible streaming helpers, but exact handling of comments, non-data fields, multiline data fields, and response headers was not specified.
- Decision: parse only `data:` fields for pass-through events, ignore comments/blank non-events/non-data fields, join multiple `data:` lines in one event with `\n`, preserve `[DONE]` as ordinary event data with an `IsDone` helper, and write multiline payloads as multiple `data:` lines followed by a blank line. Provide a small `SetHeaders` helper for common SSE response headers.
- Rejected alternatives: exposing provider/OpenAI-specific chunk structs in the SSE package, because this package should remain provider independent; dropping multiline payload support, because it is part of SSE conventions and cheap to support.
- Affected area: streaming provider implementation and API streaming handlers.

### OpenAI-compatible streaming provider event shape

- Context: `provider.openai-stream` needed to expose upstream SSE through the provider `Stream` method, but mid-stream error representation and chunk JSON translation are later concerns.
- Decision: `Stream` sends the same Chat Completions request path as `Complete` with `stream=true` and `Accept: text/event-stream`, validates non-2xx responses before returning the channel, then reads SSE incrementally in a goroutine. Each upstream `data:` payload becomes an `ir.Event` with `Type=message_delta`, `Text` set to the raw payload, and `Raw` set to the raw JSON bytes; `[DONE]` becomes `Type=done`. Context cancellation uses `http.NewRequestWithContext` and closes the stream goroutine without emitting a synthetic error event.
- Rejected alternatives: decoding OpenAI stream chunk JSON into structured deltas now, because the API layer can still pass through raw payloads and provider-specific event translation is out of scope; returning upstream error bodies on pre-stream status errors, because they may contain sensitive provider details.
- Affected area: streaming provider, API streaming handler, retry-before-first-token logic, and future stream translation/error handling.

### Models endpoint shape and auth hook

- Context: `api.models` needed an OpenAI-compatible `/v1/models` endpoint and consistent client auth, but the client-auth task is not implemented yet and the spec does not define model `owned_by` values.
- Decision: expose a small `ModelLister` interface consumed by the API layer, register `/v1/models` in `NewServer`, and apply an optional `Middleware` hook to client API routes so the later client-auth task can plug in consistently. Return `{object:"list", data:[...]}` with each model as `{id, object:"model", created:0, owned_by}`; direct models use their provider name as `owned_by`, synthetic/unknown-owner models use `proxy`.
- Rejected alternatives: hard-wiring the router concrete type into API handlers, because a small interface is easier to test and replace; blocking this endpoint on the future client-auth implementation, because the middleware hook preserves the integration point without expanding scope.
- Affected area: `/v1/models`, server construction options, future client-auth middleware, and API/router integration.

### Client bearer auth middleware behavior

- Context: `auth.client-bearer` required `none` and `static_bearer`, while the spec/config examples also use `bearer_tokens`, and token parsing/error redaction details were not fully specified.
- Decision: implement reusable API middleware that treats `static_bearer` and existing `bearer_tokens` as equivalent comma-separated env-var token modes. `none` is an identity middleware for local/dev configs. Missing or invalid client `Authorization: Bearer` headers return OpenAI-style `policy_denied` errors with `WWW-Authenticate`, and middleware construction errors avoid including token values or env var names.
- Rejected alternatives: supporting only `static_bearer`, because existing config validation/spec examples already allow `bearer_tokens`; logging or echoing env var names in auth setup errors, because names can reveal deployment secret conventions and are not necessary for runtime client errors.
- Affected area: API client-auth integration, server construction, `/v1/models`, and future chat/responses endpoints.

### Non-streaming Chat Completions endpoint behavior

- Context: `api.chat-nonstream` needed the first end-to-end chat path, while streaming behavior and synthetic fallback are later tasks and usage compatibility can be either omitted or null when unknown.
- Decision: register `/v1/chat/completions` for all servers and require a configured chat router for successful calls. The non-streaming path parses text-only Chat Completions into IR, resolves routes through the router, uses the first returned candidate only, rewrites provider requests/responses through route metadata, and returns OpenAI-compatible JSON with `usage` omitted when the provider does not return usage. Streaming is now handled by `api.chat-stream`.
- Rejected alternatives: silently treating `stream:true` as non-streaming, because that would violate client expectations; implementing candidate fallback here, because retry/fallback has dedicated router tasks; returning zero token usage when unknown, because omitting unknown usage is allowed by the spec and avoids misleading clients.
- Affected area: `/v1/chat/completions`, router/API integration, streaming handler follow-up, fallback follow-up, and usage compatibility.

### Streaming Chat Completions API behavior

- Context: `api.chat-stream` needed SSE output for `stream:true`, while fallback across candidates and provider-specific stream chunk translation are later tasks.
- Decision: use the same `/v1/chat/completions` handler to branch on `stream:true` after JSON parsing and route resolution. If provider `Stream` returns an error before headers are written, return OpenAI-style JSON. After a stream starts, set SSE headers and forward each upstream event's raw `Text` payload as `data: ...\n\n`, including `[DONE]`, flushing via the SSE helper; do not attempt fallback or model-name JSON rewriting mid-stream.
- Rejected alternatives: buffering the whole stream to inspect/rewrite chunks, because streaming should be incremental; silently falling back to later candidates after bytes are written, because the spec forbids switching providers after the first streamed token.
- Affected area: `/v1/chat/completions` streaming path, provider stream event contract, future retry-before-stream and stream translation tasks.

### Metadata JSONL logging defaults

- Context: `logging.jsonl-metadata` needed request IDs and logging behavior before the dedicated `api.request-ids` task exists, and the spec did not say whether logging failures should fail requests.
- Decision: add an `internal/logging` package with `off` no-op and `metadata_only` JSONL append modes, plus a small API `WithRequestLogger` hook. Chat handlers log metadata for completed handler paths and ignore logger errors so successful model responses are not failed by observability issues. The log request ID uses `X-Request-ID` when present and otherwise generates a temporary `req_<hex>` value until the request-ID task centralizes propagation.
- Rejected alternatives: failing successful requests when JSONL writes fail, because the task explicitly asks logging failures not to crash successful requests; waiting for `api.request-ids`, because request logging can use a local fallback and later be unified.
- Affected area: chat completion handlers, logging package, future request ID propagation, and later redaction/logging hardening tasks.

### Baseline redaction scope

- Context: `logging.redaction-baseline` needed no-secret guarantees and future redaction helpers, but full transcript/image redaction is out of scope and metadata logs should not include headers or request bodies.
- Decision: keep metadata records header/body-free and add baseline string/record redaction for common bearer-token and `sk-...` API-key patterns before JSONL serialization. API/provider error paths continue returning generic upstream messages/status codes without upstream bodies. Tests search combined response/log output for sentinel client bearer tokens and upstream API keys on representative failure paths.
- Rejected alternatives: deep transcript redaction now, because transcript logging is not implemented and has dedicated future work; trying to redact every possible secret format, because baseline helpers should cover current bearer/API-key risks without overfitting.
- Affected area: metadata JSONL logging, provider/API error handling, future structured logging and redaction hardening.

### Request ID propagation defaults

- Context: `api.request-ids` needed generated/preserved request IDs in handlers, logs, router/provider context, and error correlation, but did not mandate a header name or exact error-body shape.
- Decision: use `X-Request-ID` as the public correlation header, preserve incoming IDs only when they are short printable token-like values without whitespace or obvious secret patterns, generate `req_<128-bit hex>` IDs with `crypto/rand` otherwise, store the ID in request context, copy it into IR `ID` and `metadata.request_id`, and return it on all server responses via the response header. Error responses rely on the header rather than extending the OpenAI-compatible JSON error shape.
- Rejected alternatives: adding a non-standard `request_id` field to OpenAI error bodies, because clients may expect the strict error envelope; trusting arbitrary incoming header values, because unsafe values could leak secrets or control characters back to logs/headers.
- Affected area: API server middleware, chat handlers, request logging, router/provider call context, and future operational tracing.

### Chat image content part parsing scope

- Context: `openai.chat-image-parts` needed Chat Completions `image_url` content arrays, but image fetching/validation, Responses `input_image`, and transcript logging are later work.
- Decision: accept simple string content as before and accept content arrays containing only `text` and `image_url` parts. Require the OpenAI-shaped nested `image_url.url` string while otherwise accepting both ordinary URLs and data URLs without fetch/URL validation; preserve optional `detail` into IR. When converting IR back to OpenAI Chat requests, keep all-text messages as a string and emit multimodal arrays only when image parts are present.
- Rejected alternatives: validating URL schemes/base64 payloads now, because the task only needs request-shape validation; accepting `input_image` in Chat Completions, because that belongs to Responses/future adapters.
- Affected area: OpenAI edge parsing, IR normalization, OpenAI-compatible provider request serialization, future modality filtering and image redaction tasks.

### Request body size limit behavior

- Context: `api.body-size-limits` needed `server.max_body_bytes` enforcement for large image/data-URL payloads, but server config is currently exposed to the API layer via construction options rather than full runtime config wiring.
- Decision: default API servers to `config.DefaultMaxBodyBytes` and add `WithServerConfig` so `ServerConfig.MaxBodyBytes` controls chat request body limits. Chat handlers reject requests with oversized `Content-Length` before reading, otherwise wrap the body with `http.MaxBytesReader`, and return OpenAI-style `input_too_large` errors with HTTP 413 while logging the 413 metadata record.
- Rejected alternatives: returning generic 400 for oversized bodies, because 413 is specifically actionable for clients; disabling limits when no explicit option is passed, because the config default exists to protect fresh deployments.
- Affected area: API server options, Chat Completions body reading, OpenAI-style error mapping, and future endpoint request handling.

### Provider error classification defaults

- Context: `provider.error-classification` needed router-visible retry semantics without exposing provider internals, while subscription exhaustion and multi-credential handling are later work.
- Decision: add a provider-neutral `provider.Error` with stable code, HTTP status, provider name, and `Retryable` flag, plus helper functions for routers/API mapping. Treat HTTP 408/429/502/503/504, connection resets/refusals, and timeouts as retryable; keep 400/401/403/413/422 non-retryable; parse only OpenAI-style error `code`/`type` fields to refine internal codes and never include upstream error bodies or tokens in error strings. API responses now map classified provider failures to corresponding OpenAI-style proxy codes.
- Rejected alternatives: returning raw provider response bodies/messages for better diagnostics, because they can contain secrets or provider-specific implementation details; making 401/403 retryable, because multiple credential support/exhaustion detection is not implemented yet.
- Affected area: provider adapters, router retry/fallback decisions, API upstream error mapping, and future circuit breaker/exhaustion tasks.

### Modality filtering defaults

- Context: `router.modality-filtering` needed image requests to avoid text-only models, but missing modality metadata behavior was not specified and legacy tests/configs may omit modalities.
- Decision: use IR `InputModalities`/`HasImages` to require image capability only when normalized content contains image parts. Configured model modalities are authoritative; missing modality metadata is treated as text-only, so text requests can still route but image requests require explicit `image` capability. Direct model resolution continues scanning deterministic provider order and skips unsupported candidates; synthetic aliases filter unsupported candidates from the fallback list. If a configured model/alias exists but no candidate supports the required modalities, return `unsupported_modality` for OpenAI-compatible 422 mapping.
- Rejected alternatives: assuming missing modality metadata supports images, because that could send image payloads to text-only providers; treating unsupported image requests as `no_available_model`, because the model exists but lacks capability rather than availability.
- Affected area: router direct/synthetic candidate resolution, API routing error mapping, future fallback and capability-discovery tasks.

### Streaming retry safety boundary

- Context: `router.retry-before-stream` needed safe fallback for streaming requests while preserving the design rule that providers must never be switched after the first client-visible streamed token.
- Decision: keep candidate retry orchestration in the Chat Completions streaming API handler because it observes both route candidates and whether bytes have been sent to the client. Retry classified retryable provider failures from `Provider.Stream` before headers/data are written, and also retry retryable stream error events only if no event has been emitted. Once the first SSE event is forwarded, never try another candidate; emit an OpenAI-style `stream_interrupted` SSE error event and close instead. Log the final selected provider/model and the pre-stream retry count.
- Rejected alternatives: writing SSE headers before reading the first upstream event, because that would prevent JSON error responses and safe pre-stream fallback; hiding mid-stream failures by silently closing, because clients benefit from an explicit stream interruption marker when possible.
- Affected area: Chat Completions streaming handler, router candidate fallback semantics, provider retryability classification, and future circuit-breaker/fallback policy.

### Candidate fallback routing defaults

- Context: `router.retry-candidates` needed fallback across synthetic candidates for retryable pre-response failures, but the router interface only resolves candidates and does not execute provider calls.
- Decision: keep execution/fallback orchestration in the Chat Completions API handler, iterating router-provided candidates in order. For non-streaming calls, retry classified retryable provider errors before any response is written, stop immediately on non-retryable errors, and return the last candidate's classified error when all retryable candidates fail. For streaming, retain the existing pre-first-event retry boundary. The request is copied through `RouteCandidate.ProviderRequest` for each attempt so only the concrete provider model changes, and logs record the final attempted provider/model plus retry count.
- Rejected alternatives: expanding the router interface to execute provider requests, because that would mix routing with API response/stream state and duplicate the streaming safety boundary; returning a generic no-available-model when all candidates fail, because preserving the last classified provider code is more actionable for clients.
- Affected area: Chat Completions execution, synthetic candidate fallback, request logging retry counts, and future circuit-breaker/backoff tasks.

### Access-token source behavior

- Context: `auth.access-token-sources` needed subscription-style token sources for env, file, and command auth without depending on undocumented Codex local files.
- Decision: implement `env_access_token`, `file_access_token`, and `access_token_command` under the existing `TokenSource` interface. Env and file sources trim whitespace and reject empty values. Command sources execute the configured command directly, parse JSON with `access_token` and optional RFC3339 `expires_at`, reject malformed/empty/expired tokens, and do not cache tokens yet. Errors identify source type/path/env/command failure class but never include token values or command output.
- Rejected alternatives: caching command tokens until `expires_at`, because token cache/refresh behavior has separate future work; accepting plain-text command output, because the spec requires JSON and future expiry metadata.
- Affected area: provider auth construction, access-token based providers, future token caching/refresh and exhaustion handling.

### Access-token cache behavior

- Context: `auth.token-cache` needed command/access-token caching without leaking token values and while avoiding concurrent command stampedes.
- Decision: cache only command-source tokens that include valid `expires_at`; refresh when `expires_at <= now + refresh_before_seconds`. Sources or command outputs without expiry are handled conservatively as uncached one-shot tokens, so env/file sources and no-expiry command outputs are re-read/re-run. Command token refresh is guarded by a mutex so concurrent callers share one in-flight refresh and then use the cached token.
- Rejected alternatives: caching no-expiry tokens forever or for an arbitrary TTL, because without expiry metadata there is no safe refresh window; adding a background refresh goroutine, because on-demand refresh is simpler and enough for MVP.
- Affected area: access-token command auth, provider auth construction, future refresh/backoff/exhaustion handling.

### Image logging metadata defaults

- Context: `logging.image-hash` needed safe image metadata without raw base64 logging, while full transcript logging controls and configurable redaction policy are later work.
- Decision: extract image metadata from normalized IR when chat requests are parsed. For `data:*;base64,...` URLs, log only source, MIME type, decoded byte length, and SHA-256 of decoded bytes. For external image URLs, default to recording only that a URL image was present with `url_redacted=true`; no raw URL is stored until a redaction policy is introduced. Malformed data URLs are still treated as data URL inputs but omit hash/length rather than logging raw data.
- Rejected alternatives: logging external URLs by default, because URLs can contain sensitive query parameters; hashing the raw base64 string, because decoded bytes provide stable identity across base64 formatting variants.
- Affected area: metadata JSONL records, Chat Completions logging, future full transcript logging and redaction policy configuration.

### Availability state defaults

- Context: `router.availability-state` needed in-memory provider/model state, but backoff policy and admin state exposure are later work.
- Decision: add a mutex-protected `AvailabilityTracker` owned by `StaticRouter`. `MarkFailure` records provider/model, `Healthy=false`, increments failures, stores a classified provider error code (or `upstream_error` fallback), and applies a short in-memory exhaustion window for `provider_rate_limited`/`provider_exhausted`. `MarkSuccess` resets the pair to healthy and clears failures/error/exhaustion. Current routing does not skip candidates yet; `IsCandidateAvailable`, `Availability`, and `AvailabilityStates` expose snapshots for later routing/circuit-breaker tasks.
- Rejected alternatives: skipping candidates immediately on any failure, because no health probe/backoff policy exists yet and that could strand models indefinitely; persisting state, because MVP hardening only requires process-local state.
- Affected area: static router outcome recording, future circuit breaking/exhaustion buffering, and admin state reporting.

### Circuit breaker backoff defaults

- Context: `router.circuit-breaker` required Retry-After support and exponential backoff, but did not define base/max intervals or whether direct explicit model requests should be filtered.
- Decision: provider classification parses `Retry-After` as delta-seconds or HTTP-date and carries it on `provider.Error`. Router availability uses that exact time for rate-limit/exhaustion failures when present; otherwise it applies process-local exponential backoff starting at 30s, doubling per consecutive failure, capped at 5m. Successful requests reset the provider/model state. Synthetic routing skips candidates in an active exhaustion window; direct/explicit routes also return `no_available_model` while a configured candidate is temporarily unavailable.
- Rejected alternatives: using a fixed 30s window for every failure, because repeated exhaustion should back off more aggressively; making 401/403 authentication failures unavailable, because credential alternates are not modeled yet and the task notes say to be conservative for auth failures; skipping only synthetic aliases, because direct routing should not immediately hammer a provider/model already known to be exhausted.
- Affected area: provider error classification, static router candidate resolution, circuit-breaker state, and future admin/metrics state reporting.

### Server runtime shutdown defaults

- Context: `server.timeouts-shutdown` needed graceful shutdown and timeout configuration, but no config field exists for the shutdown grace period and the bootstrap server still used env-only address configuration.
- Decision: load runtime config from `LLM_PROXY_CONFIG` when present, preserve `LLM_PROXY_ADDR` as a development address override, and build the `http.Server` from `server.read_timeout_seconds`, `server.write_timeout_seconds`, and `server.idle_timeout_seconds` exactly as configured. Keep `write_timeout_seconds=0` as Go's zero `WriteTimeout` to support long-lived SSE streams. Handle SIGINT/SIGTERM by calling `http.Server.Shutdown` with a fixed 10s grace window, then force-close on timeout.
- Rejected alternatives: adding a new JSON shutdown timeout field in this task, because the current config schema/spec does not define one; setting a nonzero default write timeout, because that could break streaming by default.
- Affected area: CLI runtime startup, HTTP server lifecycle, streaming compatibility, and future operations/config schema work.

### Config reload design

- Context: `config.reload` required safe runtime reload without dropping in-flight requests or corrupting routing state. The spec lists config reload under operational hardening but does not specify a trigger mechanism, and the task notes say to prefer correctness over automatic filesystem watching. The prior `main.go` did not wire a router or providers at all, only health endpoints.
- Decision: introduce `internal/runtime.Manager` holding an `atomic.Pointer[Snapshot]` of `(config, *router.StaticRouter, providers)`. `Manager` implements `router.Router` (Resolve/MarkFailure/MarkSuccess) and exposes `Models` by delegating to the current snapshot, so the API handler built once at startup always uses the latest config. `Reload` re-runs the configured loader (which validates via `config.Load`/`Validate`), rebuilds providers and router, reconciles availability state for unchanged provider/model pairs via `AvailabilityTracker.Restore`/`StaticRouter.RestoreAvailability` (states for removed pairs are dropped), and atomically swaps the snapshot; any load/build/validation failure leaves the previous snapshot active. In-flight requests are not interrupted because they hold already-resolved `RouteCandidate` values and provider instances, and the swap is a single atomic pointer store. The explicit reload trigger is `SIGHUP`, handled by a separate `runReloadLoop` goroutine in `main.go` (disjoint from the SIGINT/SIGTERM shutdown loop); reload failures are logged but never terminate the proxy. `main.go` now wires the manager as chat router and model lister, plus client auth and logging built once from the initial config.
- Rejected alternatives: filesystem watching/inotify, because the task notes prefer an explicit trigger and it adds platform complexity; an admin HTTP reload endpoint, because admin endpoints are a separate task and out of scope; reloading client auth/logging/server timeouts live, because those are wired once at startup and changing addr/timeouts requires a restart — only routing/provider config is hot-reloaded here; reusing the old `AvailabilityTracker` directly across reloads, because that would retain state for removed provider/model pairs, so states are filtered to pairs still present in the new config.
- Affected area: runtime/config reload, router availability reconciliation, main server wiring, and future admin/metrics endpoints that may expose reload status.

### Responses API struct and IR mapping

- Context: `openai.responses-types` required Responses API request/response structs that normalize text and image inputs into IR, but the OpenAI Responses shape differs from Chat Completions (e.g. `input` is a string or array of EasyInputMessage items, image parts use `input_image` with `image_url`/`file_id`/`detail`, and sampling uses `max_output_tokens` rather than `max_tokens`/`max_completion_tokens`).
- Decision: in `internal/openai/responses_types.go`, model `ResponseRequest` with `Input` accepting either a plain string (single user message) or an array of message items; `instructions` becomes a `developer` role message in IR; `input_image` parts normalize to IR `input_image` content parts (reusing `ir.ContentTypeInputImage`); `max_output_tokens` maps to `SamplingParams.MaxCompletionTokens` only (Responses has no `max_tokens`, so `MaxTokens` stays nil). For output, model the assistant `message` item with `output_text`/`refusal` content parts; `ResponseFromIR` sets the item `status` from the IR finish reason (`length`/`max_output_tokens` -> `incomplete`, otherwise `completed`) and `ToIR` maps status back to a finish reason. Unknown input/output item types and unknown content part types are preserved verbatim in `Raw`/`Extra` rather than rejected at parse time, so forwarding is not lossy; structural validation (missing model/empty input/unsupported item type/image part without image_url or file_id) happens in `ToIR`.
- Rejected alternatives: mapping Responses `max_output_tokens` to both IR `MaxTokens` and `MaxCompletionTokens`, because the Chat Completions provider translation already reads `MaxCompletionTokens` and duplicating would risk double-setting; treating `input_image` parts as `image_url` IR parts, because the spec/IR distinguishes Chat Completions `image_url` from Responses `input_image` and preserving the distinction lets future provider adapters emit the correct part type; rejecting unknown item/content types at parse time, because the task notes say to reuse the IR and keep forwarding lossless, and strict rejection is enforced only when normalizing to IR.
- Affected area: Responses API edge parsing/translation, IR image content part type usage, and future Responses endpoint/provider-adapter tasks.

### Non-streaming Responses endpoint

- Context: `api.responses-nonstream` required a `POST /v1/responses` endpoint backed by the existing IR and provider routing, reusing chat provider calls and translating at the edge. The task notes that unsupported features must fail clearly rather than be silently ignored, and streaming Responses is out of scope (a separate task).
- Decision: add `internal/api/responses.go` with `RegisterResponsesRoutes` mirroring the chat handler (client auth, request-ID propagation, body-size limits, metadata logging, retryable pre-response fallback across candidates). Parse with `openaiapi.ParseResponseRequest` and normalize via `ResponseRequest.ToIR`; reject `stream: true` requests with `invalid_request` (400) so streaming is not silently degraded. Route the IR request through the shared `router.Router`, rewrite the successful provider response to the requested model alias via `RouteCandidate.RewriteResponse`, and emit the Responses shape via `openaiapi.ResponseFromIR`. Add a `WithResponsesRouter` server option that defaults to the chat router, so deployments can share one router or supply a dedicated one.
- Rejected alternatives: silently treating `stream: true` as non-streaming, because the task requires clear failures for unsupported features and clients expect SSE for streaming; building a separate Responses-specific router/provider path, because the IR and router are model-resolution agnostic and reuse is explicitly requested; returning Chat Completions JSON from `/v1/responses`, because the endpoint must return a Responses-compatible output shape.
- Affected area: API endpoint registration, Responses edge translation wiring, and future Responses streaming/translate tasks.

### Responses streaming translation

- Context: `api.responses-stream` required `stream=true` on `/v1/responses` with SSE translated from provider events. Providers stream Chat Completions-shaped `ir.Event`s (raw chunk JSON in `Text`/`Raw`), but Responses uses typed semantic SSE events. The Codex CLI is strict about the event sequence (it discards `output_text.delta` without a prior `content_part.added`).
- Decision: add `internal/openai/responses_stream.go` with a `ChatCompletionChunk` parser and a stateful `ResponsesStreamTranslator`. The translator parses each provider chunk to extract `choices[0].delta.content`, finish reason, and optional usage, and emits the lifecycle sequence `response.created` → `response.output_item.added` → `response.content_part.added` → `response.output_text.delta`* → `response.output_text.done` → `response.content_part.done` → `response.output_item.done` → `response.completed`. Role-only chunks produce no delta; unparseable chunks are skipped (not fatal). Response/item IDs are derived from the request ID (`req_` → `resp_`/`msg_`); the requested model alias is preserved in all response objects. Add `sse.WriteTypedEvent` for named `event:`+`data:` lines. The `streamResponsesRequest` handler reuses the chat streaming policy: retryable pre-stream errors fall back to the next candidate (JSON error if exhausted), no fallback after the first event, mid-stream failures emit an `error` SSE event then close without emitting closing lifecycle events. Usage from a final chunk is propagated into `response.completed`; finish reason `length` maps to `incomplete` status.
- Rejected alternatives: pass-through of raw Chat Completions chunks as Responses data, because Responses clients expect typed semantic events and `[DONE]` is Chat-Completions-specific; emitting the full Responses event taxonomy (refusal/tool/function-call/file/reasoning), because the task scopes to supported text output and full parity is out of scope; aborting the stream on an unparseable chunk, because one malformed chunk should not lose an otherwise healthy stream.
- Intentionally unsupported Responses event types (documented per task notes): refusal deltas, function_call/file_search/code_interpreter/computer/reasoning events, and annotation events. Only `output_text` deltas are translated.
- Affected area: Responses streaming edge translation, SSE helpers, and future Responses feature/tool-call streaming tasks.

### Metrics endpoint design

- Context: `ops.metrics-endpoint` required structured runtime counters (request counts by endpoint/status class, error counts by internal code, latency summaries) exposed as JSON, without a metrics dependency. The task notes call for stdlib sync primitives and low overhead; Prometheus exposition and distributed metrics are out of scope.
- Decision: add `internal/metrics` with a mutex-protected `Collector` holding request counts keyed by `(endpoint, statusClass)`, error counts by internal error code, per-bucket `latencySummary` (count/sum/min/max/mean) plus a 128-sample ring buffer of recent durations for nearest-rank p50/p95/p99. Expose `GET /metrics` returning a sorted, deterministic JSON `Snapshot` (requests, errors, latency, totals, started_at/generated_at). Wire via `api.WithMetrics`, an outer `metricsMiddleware` using a `statusRecorder` to capture the status code and record endpoint/status-class/latency per request, and a context-stored collector so `writeLoggedOpenAIError` (the single proxy-error choke point) records internal error codes by reading the collector from the request context. `main.go` constructs one collector for the process lifetime.
- Rejected alternatives: a Prometheus text-format endpoint, because it is explicitly out of scope and would require a format/dependency decision; recording metrics inside each handler inline, because that is high-touch and error-prone versus one outer middleware for endpoint/status/latency plus the existing error choke point for codes; per-request full-latency histograms, because the nearest-rank ring buffer keeps memory bounded while still offering percentile estimates; histogram buckets à la Prometheus, because MVP only needs aggregate summaries and recent percentiles.
- Affected area: operations observability, request lifecycle middleware, and future admin/metrics exposition (Prometheus, per-route, per-model dimensions).
