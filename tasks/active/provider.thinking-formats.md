---
id: provider.thinking-formats
title: Providerspezifische Thinking-Formate für Reasoning-Level ergänzen
status: active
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

Separat beauftragtes Follow-up zu [nativen Tool-Roundtrips](api.native-tool-roundtrip.md): Die einheitliche Level-Auswahl für Anbieter mit abweichenden Thinking-Parametern nutzbar machen. OpenRouter und DeepSeek sind die ersten Prüfkandidaten.

## Context

Der Standardpfad sendet `reasoning_effort` an Chat und `reasoning.effort` an Codex. Vor der Umsetzung die aktuellen Anbieter- und Modellverträge anhand der offiziellen Dokumentation prüfen. Keine Gleichwertigkeit von Tokenbudgets, Schaltern und Effort-Stufen unterstellen.

## Acceptance Criteria

- [ ] Unterstützte Anbieter, Parameter und Level inklusive `none` dokumentieren. Format explizit auswählen; bestehende Konfigurationen behalten ihr bisheriges Verhalten.
- [ ] Request vor konkretem Modell-Default vor Upstream-Default; pro Fallback-Kandidat neu übersetzen. Keine doppelten oder widersprüchlichen Parameter, keine stille Herabstufung bei nicht abbildbaren Werten.
- [ ] Lokale HTTP-Tests für Chat und Responses, Streaming und nicht-streamende Requests, Modell-Defaults, Overrides, Fallback und Ablehnung. `LLM_PROXY_LIVE_TEST=0 go test -count=1 ./...` und `go vet ./...` bestehen.

## Out of Scope

Keine Reasoning-History, keine neuen Alias-Defaults, keine Modellaufrufe oder Deployments ohne separate Freigabe.

## Notes

Reaktivierung bei separatem Implementierungsauftrag; kein Blocker für die Standardadapter.
