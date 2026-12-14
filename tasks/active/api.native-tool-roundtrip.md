---
id: api.native-tool-roundtrip
title: Native Tool-Calling-Roundtrips ohne Feldverlust transportieren
status: active
priority: p2
domain: api
slice: native-tool-compatibility
depends_on:
  - api.chat-nonstream
  - api.chat-stream
  - api.responses-nonstream
  - api.responses-stream
tags:
  - api
  - tools
  - correctness
  - integration
context_files:
  - docs/spec.md
  - README.md
  - internal/ir/types.go
  - internal/openai/chat_types.go
  - internal/openai/responses_types.go
  - internal/openai/responses_stream.go
  - cmd/llm-proxy/native_tools_test.go
  - cmd/llm-proxy/responses_tools_test.go
  - cmd/llm-proxy/live_models_test.go
  - internal/provider/openai_compatible.go
  - internal/provider/codex_responses.go
  - internal/api/chat.go
  - internal/api/responses.go
---

# Native Tool-Calling-Roundtrips ohne Feldverlust transportieren

## Goal

Multimodale Function-Calling-Dialoge verlustfrei transportieren. Der Client führt erlaubte Tools aus und sendet Ergebnisse mit den zugehörigen Call-IDs zurück.

## Acceptance Criteria

- [x] Native Tool-Felder im IR oder einem klar definierten verlustfreien Pfad repräsentieren. Tooldefinitionen, unterstützte `tool_choice`-/Parallelitätsparameter, Call-IDs, Funktionsnamen, Argumente und Ergebnisse erhalten. `content: null`, mehrere Aufrufe und gemischte Text-/Toolantworten korrekt behandeln.
- [x] Für die OpenAI-kompatible Chat-Route echte mehrstufige Roundtrips in nicht-streamendem und streamendem Modus unterstützen. Argumentfragmente aus mehreren SSE-Chunks dürfen nicht verloren gehen, doppelt erscheinen oder falschen Calls zugeordnet werden.
- [x] Für Responses eine ausdrückliche Capability-Matrix festlegen und die als unterstützt angebotenen nativen `function_call`-/`function_call_output`-Requests, Antworten und SSE-Lebenszyklen erhalten beziehungsweise korrekt übersetzen. Nicht implementierte Kombinationen früh und eindeutig ablehnen, niemals als erfolgreiche leere Textantwort ausgeben.
- [x] Opt-in-Live-Suite für bis zu zwei Modelle bereitstellen: Bildinput und nativer Tool-Roundtrip über Chat und Responses, jeweils streamend und nicht-streamend; höchstens 16 Aufrufe, keine Retries/Fallbacks, Secrets nur zur Laufzeit. Den Ablauf offline gegen einen lokalen HTTP-Upstream verifizieren.
- [ ] Den konkret ausgewählten Provider-/Endpunktpfad mit Bildinput und nativem Tool-Roundtrip qualifizieren. Codex-Unterstützung nur dann ausbauen, wenn dieser Pfad tatsächlich gewählt/angefordert wird; andernfalls Einschränkung eindeutig dokumentieren und verlustreiches stilles Forwarding verhindern.
- [ ] Modellroute und Thinking-Einstellung trennen. `high` nur über den von der gewählten Upstream-API tatsächlich unterstützten Parameter senden. Unsupported-Parameter nicht still ignorieren; Verhalten dokumentieren/testen. Kein neuer Modellalias mit angehängtem `:high`.
- [x] Offline-HTTP-Integrationstest mit echtem Proxyhandler/Router/Provideradapter und `httptest`-Upstream: multimodaler Startrequest → mehrere native Toolaufrufe → zugeordnete Toolergebnisse → finale Antwort. Beide HTTP-Seiten einschließlich Call-IDs/Argumenten/Text/Bildteilen prüfen, nicht nur isolierte JSON-Structs. Dieser Test muss mit dem bisherigen Feldverlust scheitern.
- [x] Bestehende Text-/Bild-, Auth-, Request-ID-, Usage-, Alias-/Fallback- und Streamingabbruchverträge erhalten. Nach bereits ausgelieferten Tool-Events keine unkontrollierte Providerumschaltung oder automatische doppelte Werkzeugausführung verursachen. Tools werden weiterhin vom Client ausgeführt.
- [x] Keine Bearer-/Upstreamtokens oder Bilder versehentlich in neue Diagnosepfade schreiben. Bestehende Loggingmodi respektieren; Modell-/Routingprovenienz nicht durch Aliasnamen allein vortäuschen.
- [x] Relevante Go-Tests und Projektchecks bestehen; README/Capability-Grenzen aktualisieren. Ergebnis mit Commit-/Quelldateireferenz und konkretem Offline-E2E-Befehl dokumentieren. Laufende Binary/Deployment nur nach eigener Freigabe aktualisieren und separat nachweisen; ein grüner Test ist kein Nachweis des Livezustands.

## Context

Bei `cf227e0` blieben Tooldefinitionen und einzelne SSE-Deltas erhalten, aber die Chat-Normalisierung verlor Aufrufe und Ergebnis-IDs. Responses lehnte `function_call_output` ab. Die ausführbaren Regressionstests prüfen deshalb sowohl die erste Antwort als auch das Replay.

## Out of Scope

Keine Toolausführung im Proxy. Live-Aufrufe und Deployment benötigen separate Freigaben.

## Notes

- Chat: `internal/openai/chat_tools_test.go` prüft den IR-Roundtrip einschließlich Null-Content und opaker Felder. `TestNativeToolCLIRoundtrip` prüft die echte CLI mit lokalem HTTP-Upstream, Bildinput, parallelen Aufrufen, vertauschten Ergebnissen, Auth und Metadata-Logs. EOF vor `[DONE]` erlaubt Fallback nur vor der ersten Ausgabe. Die simulierte Ablehnung von `reasoning_effort: high` belegt die Fehlerabbildung, nicht die Modellunterstützung.
- Offline: `LLM_PROXY_LIVE_TEST=0 go test -count=1 ./cmd/llm-proxy` (synthetische Bilddaten und lokale Upstreams).
- Responses: `TestResponsesToolCLIRoundtrip` prüft die Übersetzung auf Upstream-Chat, fragmentierte Argumente, Item-/Call-IDs, ungültige History und abgebrochene Streams. `TestLiveModelMatrixOffline` prüft den opt-in Runner mit zwei lokalen Modellen und 16 Requests.
- Historischer Smoke-Test mit `openai_compatible`: Chat und Responses jeweils mit und ohne Streaming bestanden (acht Anfragen, PNG-Farberkennung und Quittung per Tool-Replay). Kein Thinking-Override.
- Codex: `TestCodexToolMatrixOffline` prüft die vier Varianten über die CLI mit lokalem Codex-SSE-Upstream. `internal/provider/codex_tool_stream_test.go` deckt parallele Deltas und inkonsistente Terminals ab. Reasoning-Replay bleibt nicht unterstützt.
- Reasoning-Level: `TestReasoningFallbackCLI`, `TestInvalidReasoningCLI`, `TestCodexToolMatrixOffline` und `TestCodexModelReasoningDefault` prüfen Request-Vorrang, Modell-Defaults, Fallbacks und native Parameter offline. Separate Erweiterung: [providerspezifische Thinking-Formate](../done/provider.thinking-formats.md).
- Historischer Smoke-Test mit `codex_responses`: dieselben vier Varianten bestanden (acht Anfragen ohne Thinking-Override). Die Smoke-Tests belegen weder Modellqualität noch Deployment. Endgültige Routenauswahl und Thinking-Qualifizierung bleiben offen.
