---
id: provider.thinking-formats
title: Providerspezifische Thinking-Formate für Reasoning-Level ergänzen
status: done
priority: p2
domain: provider
slice: thinking-formats
depends_on: []
tags:
- provider
- reasoning
context_files:
- README.md
- internal/ir/reasoning.go
- internal/config/config.go
- internal/provider/openai_compatible.go
- internal/provider/codex_responses.go
- cmd/llm-proxy/reasoning_test.go
---

# Providerspezifische Thinking-Formate

## Goal

Separat beauftragtes Follow-up zu [nativen Tool-Roundtrips](../active/api.native-tool-roundtrip.md): Die einheitliche Level-Auswahl für Anbieter mit abweichenden Thinking-Parametern nutzbar machen. OpenRouter und DeepSeek sind die ersten Prüfkandidaten.

## Context

Der Standardpfad sendet `reasoning_effort` an Chat und `reasoning.effort` an Codex. Vor der Umsetzung die aktuellen Anbieter- und Modellverträge anhand der offiziellen Dokumentation prüfen. Keine Gleichwertigkeit von Tokenbudgets, Schaltern und Effort-Stufen unterstellen.

## Acceptance Criteria

- [x] Unterstützte Anbieter, Parameter und Level inklusive `none` dokumentieren. Format explizit auswählen; bestehende Konfigurationen behalten ihr bisheriges Verhalten.
- [x] Request vor konkretem Modell-Default vor Upstream-Default; pro Fallback-Kandidat neu übersetzen. Keine doppelten oder widersprüchlichen Parameter, keine stille Herabstufung bei nicht abbildbaren Werten.
- [x] Lokale HTTP-Tests für Chat und Responses, Streaming und nicht-streamende Requests, Modell-Defaults, Overrides, Fallback und Ablehnung. `LLM_PROXY_LIVE_TEST=0 go test -count=1 ./...` und `go vet ./...` bestehen.

## Out of Scope

Keine Reasoning-History, keine neuen Alias-Defaults, keine Modellaufrufe oder Deployments ohne separate Freigabe.

## Notes

- `providers.<name>.reasoning_format` ist für `openai_compatible` opt-in. Ohne Auswahl bleibt das bisherige Verhalten erhalten. Die Übersetzung in `internal/provider/reasoning.go` arbeitet auf der Request-Kopie jedes Versuchs.
- [OpenRouter](https://openrouter.ai/docs/guides/best-practices/reasoning-tokens.md): alle sechs Proxy-Level als `reasoning.effort`. [DeepSeek Chat](https://api-docs.deepseek.com/api/create-chat-completion/): `none` über `thinking.type=disabled`, `low/high` über `reasoning_effort`. Keine [Kompatibilitätsumdeutung](https://api-docs.deepseek.com/guides/thinking_mode/) von `minimal/medium/xhigh`; stattdessen Konfigurationsfehler oder HTTP 400.
- `cmd/llm-proxy/thinking_formats_test.go`: echte CLI und lokale HTTP-Upstreams prüfen beide APIs und Streamingmodi, 503-Fallback mit neuer Formatwahl, fehlende Einstellungen, Overrides und abgelehnte Konflikte. `LLM_PROXY_LIVE_TEST=0 go test -count=1 ./...`, Race-Suite und `go vet ./...` bestanden. Keine Live-Modellqualifizierung.
