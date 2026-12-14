package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"battle-proxy-akira/internal/ir"
	"battle-proxy-akira/internal/sse"
)

const liveCallLimit = 16
const liveUpstreamTokenEnv = "LLM_PROXY_TEST_UPSTREAM_TOKEN"
const liveTool = "record_color"
const liveToolSchema = `{"name":"record_color","description":"Record the dominant color of the image provided by the user.","parameters":{"type":"object","properties":{"color":{"type":"string","enum":["red","blue","green","yellow"]}},"required":["color"],"additionalProperties":false},"strict":true}`

type liveModel struct {
	BaseURL  string             `json:"base_url"`
	Model    string             `json:"model"`
	TokenEnv string             `json:"token_env"`
	Thinking ir.ReasoningEffort `json:"thinking,omitempty"`
	Provider string             `json:"provider,omitempty"`
	token    string
}

// TestLiveModelToolRoundtrips is opt-in. The offline tests must never resolve
// these targets or read their tokens. Keep authentication in the child env only.
func TestLiveModelToolRoundtrips(t *testing.T) {
	if os.Getenv("LLM_PROXY_LIVE_TEST") != "1" {
		t.Skip("set LLM_PROXY_LIVE_TEST=1 for the explicitly authorized live suite")
	}
	if !liveTestFlagsOK() {
		t.Fatal("live suite requires explicit -count=1 and no -cpu matrix")
	}
	models, err := loadLiveModels(os.Getenv("LLM_PROXY_LIVE_MODELS"), os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	binary := buildProxyTestBinary(t)
	runLiveModelMatrix(t, binary, models)
}

func liveTestFlagsOK() bool {
	ok := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "test.count" && f.Value.String() == "1" {
			ok = true
		}
	})
	return ok && flag.Lookup("test.cpu").Value.String() == ""
}

func loadLiveModels(config string, lookup func(string) (string, bool)) ([]liveModel, error) {
	var models []liveModel
	decoder := json.NewDecoder(strings.NewReader(config))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&models) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || len(models) == 0 || len(models) > 2 {
		return nil, fmt.Errorf("LLM_PROXY_LIVE_MODELS must contain a JSON array with one or two model profiles")
	}
	seen := make(map[[2]string]bool)
	for i := range models {
		m := &models[i]
		if !validLiveTarget(*m) {
			return nil, fmt.Errorf("invalid live model profile %d: require model, token_env, a plain HTTPS base_url (or loopback HTTP), and optional thinking level", i+1)
		}
		key := [2]string{m.BaseURL, m.Model}
		if seen[key] {
			return nil, fmt.Errorf("duplicate live model target in profile %d", i+1)
		}
		seen[key] = true
		value, ok := lookup(m.TokenEnv)
		if !ok || !validLiveToken(value) {
			return nil, fmt.Errorf("profile %d needs a non-empty bearer token in its configured environment variable", i+1)
		}
		m.token = value
	}
	return models, nil
}

func validLiveTarget(m liveModel) bool {
	u, err := url.Parse(m.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
		return false
	}
	if m.Provider != "" && m.Provider != "openai_compatible" && m.Provider != "codex_responses" {
		return false
	}
	return m.Model != "" && strings.TrimSpace(m.Model) == m.Model && validLiveEnvName(m.TokenEnv) && (m.Thinking == "" || m.Thinking.Valid())
}

func validLiveEnvName(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for _, r := range name {
		if r != '_' && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func validLiveToken(token string) bool {
	if token == "" {
		return false
	}
	for _, c := range token {
		if c <= ' ' || c >= 127 {
			return false
		}
	}
	return true
}

func runLiveModelMatrix(t *testing.T, binary string, models []liveModel) {
	t.Helper()
	client := &http.Client{Timeout: 45 * time.Second,
		Transport:     &http.Transport{}, // loopback only; do not honor ambient proxy env
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	remaining := liveCallLimit
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal("could not generate loopback client token")
	}
	clientToken := hex.EncodeToString(token[:])
	for i, m := range models {
		ok := t.Run(fmt.Sprintf("model-%d", i+1), func(t *testing.T) {
			base := startLiveProxy(t, binary, m, clientToken)
			for _, api := range []liveAPI{liveChat, liveResponses} {
				for _, stream := range []bool{false, true} {
					ok := t.Run(fmt.Sprintf("%s/stream=%t", api, stream), func(t *testing.T) {
						runLiveToolDialog(t, client, base, clientToken, m, api, stream, &remaining)
					})
					if !ok {
						return
					}
				}
			}
		})
		if !ok {
			return
		}
	}
}

func startLiveProxy(t *testing.T, binary string, model liveModel, clientToken string) string {
	t.Helper()
	provider := model.Provider
	if provider == "" {
		provider = "openai_compatible"
	}
	cfg := map[string]any{
		"logging":     map[string]any{"enabled": false, "mode": "off"},
		"client_auth": map[string]any{"mode": "static_bearer", "tokens_env": "LLM_PROXY_TEST_CLIENT_TOKEN"},
		"providers": map[string]any{"live": map[string]any{
			"type": provider, "base_url": model.BaseURL, "allow_redirects": false,
			"auth":   map[string]any{"type": "bearer_env", "env": liveUpstreamTokenEnv},
			"models": map[string]any{model.Model: map[string]any{"modalities": []string{"text", "image"}}},
		}},
	}
	// No secret in args, temporary config or diagnostics. No ambient HTTP
	// proxy, other credentials, or discovery/fallback model in the child.
	return startProxyTestCLI(t, binary, cfg, []string{
		liveUpstreamTokenEnv + "=" + model.token, "LLM_PROXY_TEST_CLIENT_TOKEN=" + clientToken,
	}, 7*time.Minute, true)
}

type liveAPI string

const (
	liveChat      liveAPI = "chat"
	liveResponses liveAPI = "responses"
)

func (api liveAPI) path() string {
	if api == liveChat {
		return "/v1/chat/completions"
	}
	return "/v1/responses"
}

type liveFixture struct{ ImageURL, Color, Receipt string }

func newLiveFixture(t *testing.T) liveFixture {
	t.Helper()
	var random [17]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal("could not generate live fixture")
	}
	palette := []struct {
		Name  string
		Color color.RGBA
	}{
		{"red", color.RGBA{230, 0, 0, 255}}, {"blue", color.RGBA{0, 0, 230, 255}},
		{"green", color.RGBA{0, 190, 0, 255}}, {"yellow", color.RGBA{235, 235, 0, 255}},
	}
	selected := palette[int(random[0])%len(palette)]
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	draw.Draw(img, img.Bounds(), image.NewUniform(selected.Color), image.Point{}, draw.Src)
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal("could not encode fixture image")
	}
	return liveFixture{ImageURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes()), Color: selected.Name, Receipt: "ACK-" + hex.EncodeToString(random[1:])}
}

func liveInitialRequest(model liveModel, imageURL string, api liveAPI, stream bool) (map[string]any, string, []any) {
	const prompt = "Inspect the image and call record_color once with the dominant color (red, blue, green or yellow). After receiving the tool result, reply with just the receipt string returned by the tool."
	request := map[string]any{"model": "live:" + model.Model, "stream": stream, "parallel_tool_calls": false, "tool_choice": "required", "store": false}
	if api == liveChat {
		request["max_completion_tokens"] = 2048
		request["tools"] = json.RawMessage(`[{"type":"function","function":` + liveToolSchema + `}]`)
		if model.Thinking != "" {
			request["reasoning_effort"] = model.Thinking
		}
		return request, "messages", []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": prompt}, map[string]any{"type": "image_url", "image_url": map[string]string{"url": imageURL}},
		}}}
	}
	request["max_output_tokens"] = 2048
	request["tools"] = json.RawMessage(`[{"type":"function",` + liveToolSchema[1:] + `]`)
	if model.Thinking != "" {
		request["reasoning"] = map[string]ir.ReasoningEffort{"effort": model.Thinking}
	}
	return request, "input", []any{map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "input_text", "text": prompt}, map[string]any{"type": "input_image", "image_url": imageURL},
	}}}
}

func runLiveToolDialog(t *testing.T, client *http.Client, base, clientToken string, model liveModel, api liveAPI, stream bool, remaining *int) {
	t.Helper()
	fixture := newLiveFixture(t)
	request, historyKey, history := liveInitialRequest(model, fixture.ImageURL, api, stream)
	request[historyKey] = history
	first := livePost(t, client, base+api.path(), clientToken, request, remaining)
	turn := parseLiveTurn(t, api, stream, first)
	if len(turn.Calls) != 1 || turn.Calls[0].Name != liveTool || turn.Calls[0].ID == "" {
		t.Fatal("initial turn did not end with exactly one named tool call and a call ID")
	}
	call := turn.Calls[0]
	var args struct {
		Color string `json:"color"`
	}
	if json.Unmarshal([]byte(call.Arguments), &args) != nil || args.Color != fixture.Color {
		t.Fatal("tool arguments did not identify the fixture image color")
	}
	request[historyKey] = append(history, liveFollowup(api, turn, call.ID, fixture.Receipt)...)
	request["tool_choice"] = "none"
	final := livePost(t, client, base+api.path(), clientToken, request, remaining)
	result := parseLiveTurn(t, api, stream, final)
	if len(result.Calls) != 0 || strings.TrimSpace(result.Text) != fixture.Receipt {
		t.Fatal("final turn did not return the receipt from the client tool result")
	}
}

func liveFollowup(api liveAPI, turn liveTurn, id, receipt string) []any {
	if api == liveChat {
		return []any{turn.History[0], map[string]string{"role": "tool", "tool_call_id": id, "content": receipt}}
	}
	history := make([]any, 0, len(turn.History)+1)
	for _, raw := range turn.History {
		history = append(history, raw)
	}
	return append(history, dialogToolResult(id, receipt))
}

func livePost(t *testing.T, client *http.Client, endpoint, clientToken string, request map[string]any, remaining *int) []byte {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal("encode live request")
	}
	if *remaining <= 0 {
		t.Fatal("live request limit exhausted")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal("could not build local HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+clientToken)
	*remaining = *remaining - 1
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("live request failed at local HTTP boundary")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("live proxy returned HTTP %d (response suppressed)", resp.StatusCode)
	}
	const maxBody = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		t.Fatal("live response could not be read within the response budget")
	}
	return raw
}

type liveToolCall struct{ ID, Name, Arguments string }
type liveTurn struct {
	History []json.RawMessage
	Calls   []liveToolCall
	Text    string
}

func parseLiveTurn(t *testing.T, api liveAPI, stream bool, raw []byte) liveTurn {
	t.Helper()
	if api == liveChat {
		if stream {
			return parseLiveChatStream(t, raw)
		}
		return parseLiveChatCompletion(t, raw)
	}
	if stream {
		return parseLiveResponsesStream(t, raw)
	}
	return parseLiveResponses(t, raw)
}

type liveChatCall struct {
	Index    int    `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type liveChatMessage struct {
	Role    string         `json:"role"`
	Content *string        `json:"content"`
	Calls   []liveChatCall `json:"tool_calls,omitempty"`
}

func parseLiveChatCompletion(t *testing.T, raw []byte) liveTurn {
	t.Helper()
	var response struct {
		Choices []struct {
			Message json.RawMessage
			Finish  string `json:"finish_reason"`
		}
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Choices) != 1 {
		t.Fatal("expected one Chat completion choice")
	}
	choice := response.Choices[0]
	return liveChatTurn(t, choice.Message, choice.Finish)
}

func parseLiveChatStream(t *testing.T, raw []byte) liveTurn {
	t.Helper()
	var state liveChatMessage
	state.Role = "assistant"
	var text strings.Builder
	var finish string
	seenDone := false
	readLiveSSE(t, raw, func(data string) {
		if seenDone {
			t.Fatal("extra event after Chat [DONE]")
		}
		if data == sse.DoneData {
			seenDone = true
			return
		}
		choice := parseLiveChatDelta(t, data)
		if choice == nil {
			return
		}
		if choice.Finish != "" {
			finish = choice.Finish
		}
		if choice.Delta.Content != nil {
			text.WriteString(*choice.Delta.Content)
		}
		for _, fragment := range choice.Delta.Calls {
			addLiveCallFragment(t, &state, fragment)
		}
	})
	if !seenDone {
		t.Fatal("Chat stream did not reach [DONE]")
	}
	if text.Len() != 0 {
		value := text.String()
		state.Content = &value
	}
	// A Chat history message does not contain the streaming-only call index.
	for i := range state.Calls {
		state.Calls[i].Index = 0
	}
	message, err := json.Marshal(state)
	if err != nil {
		t.Fatal("encode assembled Chat message")
	}
	return liveChatTurn(t, message, finish)
}

type liveChatDelta struct {
	Delta  liveChatMessage
	Finish string `json:"finish_reason"`
}

func parseLiveChatDelta(t *testing.T, data string) *liveChatDelta {
	t.Helper()
	var chunk struct {
		Choices []liveChatDelta
		Error   json.RawMessage
	}
	if json.Unmarshal([]byte(data), &chunk) != nil || len(chunk.Error) > 0 || len(chunk.Choices) > 1 {
		t.Fatal("invalid or failed Chat stream event")
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	return &chunk.Choices[0]
}

func addLiveCallFragment(t *testing.T, state *liveChatMessage, fragment liveChatCall) {
	t.Helper()
	if fragment.Index != 0 {
		t.Fatal("live Chat fixture supports exactly one tool call")
	}
	if len(state.Calls) == 0 {
		state.Calls = append(state.Calls, fragment)
		return
	}
	call := &state.Calls[0]
	if fragment.ID != "" && call.ID != "" || fragment.Type != "" && call.Type != "" {
		t.Fatal("duplicate Chat call identity in stream")
	}
	call.ID += fragment.ID
	call.Type += fragment.Type
	call.Function.Name += fragment.Function.Name
	call.Function.Arguments += fragment.Function.Arguments
}

func liveChatTurn(t *testing.T, raw json.RawMessage, finish string) liveTurn {
	t.Helper()
	var message liveChatMessage
	if json.Unmarshal(raw, &message) != nil || message.Role != "assistant" {
		t.Fatal("invalid Chat assistant turn")
	}
	turn := liveTurn{History: []json.RawMessage{raw}}
	if message.Content != nil {
		turn.Text = *message.Content
	}
	for _, call := range message.Calls {
		if call.Type != "function" {
			t.Fatal("unexpected Chat tool type")
		}
		turn.Calls = append(turn.Calls, liveToolCall{call.ID, call.Function.Name, call.Function.Arguments})
	}
	if len(turn.Calls) > 0 && finish != "tool_calls" || len(turn.Calls) == 0 && finish != "stop" {
		t.Fatal("unexpected Chat finish reason")
	}
	return turn
}

func parseLiveResponsesStream(t *testing.T, raw []byte) liveTurn {
	t.Helper()
	var response json.RawMessage
	var text strings.Builder
	calls := make(map[int]*responseToolProgress)
	readLiveSSE(t, raw, func(data string) {
		if response != nil {
			t.Fatal("extra SSE event after response.completed")
		}
		var event responseToolEvent
		if json.Unmarshal([]byte(data), &event) != nil {
			t.Fatal("invalid Responses SSE event")
		}
		switch event.Type {
		case "response.completed":
			response = event.Response
		case "response.output_text.delta":
			text.WriteString(event.Delta)
		case "error", "response.incomplete", "response.failed":
			t.Fatal("Responses stream failed or was incomplete")
		default:
			if err := trackResponseCallEvent(calls, event); err != nil {
				t.Fatal(err)
			}
		}
	})
	if response == nil {
		t.Fatal("Responses stream did not reach response.completed")
	}
	turn := parseLiveResponses(t, response)
	if len(turn.Calls) != len(calls) || turn.Text != text.String() {
		t.Fatal("Responses terminal output does not match streamed deltas")
	}
	for _, call := range calls {
		if !call.closed || len(turn.Calls) != 1 || turn.Calls[0].ID != call.callID || turn.Calls[0].Arguments != call.arguments {
			t.Fatal("Responses terminal call does not match its streamed lifecycle")
		}
	}
	return turn
}

func readLiveSSE(t *testing.T, raw []byte, consume func(string)) {
	t.Helper()
	reader := sse.NewReader(bytes.NewReader(raw))
	for {
		event, err := reader.Read()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal("could not decode live SSE frame")
		}
		consume(event.Data)
	}
}

func parseLiveResponses(t *testing.T, raw []byte) liveTurn {
	t.Helper()
	var response struct {
		Status string
		Output []json.RawMessage
	}
	if json.Unmarshal(raw, &response) != nil || response.Status != "completed" {
		t.Fatal("expected a completed Responses object")
	}
	turn := liveTurn{History: response.Output}
	for _, raw := range response.Output {
		var item struct {
			dialogResponseItem
			Content []struct{ Type, Text string }
		}
		if json.Unmarshal(raw, &item) != nil {
			t.Fatal("invalid Responses output item")
		}
		switch item.Type {
		case "function_call":
			turn.Calls = append(turn.Calls, liveToolCall{item.CallID, item.Name, item.Arguments})
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" {
					turn.Text += part.Text
				}
			}
		default:
			t.Fatal("unexpected Responses output item type")
		}
	}
	return turn
}
