# Bounded Codex audio input — 2026-12-27

Status: accepted (post-MVP extension).

The original MVP excludes audio. A stateless client now needs one in-memory
WAV with a strict output budget. A generic multimodal route could disclose
a recording through alias retries or raw transcript logs. Instead we accept
one text/WAV pair only on the explicit, configured Codex Astra Responses
route. The existing direct model ID selects this path without expanding
fallback pool capabilities. We do not change the MVP baseline.

Keep the provider-neutral audio part typed; send only inline PCM16 and
store=false. Never strip or increase an audio output cap. Reject unverified
usage and do not release deltas before validation. This trades first-token
latency for a checkable result. Only the backend can enforce generation cost.
A backend rejecting the cap is incompatible, not a reason to retry uncapped.
Do not log an audio transcript. Text/image transport stays independent.
