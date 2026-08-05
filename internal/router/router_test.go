package router

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/health"
	"github.com/BeyondXinXin/modelpilot/internal/stats"
)

type upstreamRecorder struct {
	mu       sync.Mutex
	requests []string
}

func (r *upstreamRecorder) record(name string) {
	r.mu.Lock()
	r.requests = append(r.requests, name)
	r.mu.Unlock()
}

func (r *upstreamRecorder) called(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range r.requests {
		if item == name {
			return true
		}
	}
	return false
}

func testConfig(upstreamA, upstreamB string) config.Config {
	enabled := true
	fallback := true
	noFallback := false
	return config.Config{
		Service: config.ServiceConfig{Host: "127.0.0.1", Port: 8787},
		Providers: []config.Provider{
			{Name: "a", BaseURL: upstreamA, APIKey: "key-a", Enabled: &enabled, HealthMode: config.HealthModeTCP},
			{Name: "b", BaseURL: upstreamB, APIKey: "key-b", Enabled: &enabled, HealthMode: config.HealthModeTCP},
		},
		ModelRoutes: []config.ModelRoute{
			{Name: "gpt-5.6", Fallback: &fallback, Providers: []config.RouteProvider{
				{Provider: "a", Model: "gpt-5.6-sol"},
				{Provider: "b", Model: "gpt-5.6-sol-b"},
			}},
			{Name: "single", Fallback: &noFallback, Providers: []config.RouteProvider{{Provider: "a"}}},
		},
		Health:                config.HealthConfig{IntervalSeconds: 30, TimeoutSeconds: 5, SlowThresholdMs: 2000},
		RequestTimeoutSeconds: 10,
	}
}

func newTestServer(t *testing.T, cfg config.Config) *httptest.Server {
	t.Helper()
	server := New(cfg, stats.New(), health.New(cfg, nil), nil)
	return httptest.NewServer(server.Handler())
}

func postCompletion(t *testing.T, baseURL, model string, stream bool) *http.Response {
	t.Helper()
	payload := fmt.Sprintf(`{"model":%q,"stream":%v,"messages":[{"role":"user","content":"hi"}]}`, model, stream)
	request, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func readBody(t *testing.T, response *http.Response) string {
	t.Helper()
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func completionUpstream(t *testing.T, recorder *upstreamRecorder, name string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record(name)
		if request.URL.Path != "/chat/completions" {
			http.Error(writer, "unexpected path", http.StatusNotFound)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(request.Body).Decode(&payload)
		model, _ := payload["model"].(string)
		if request.Header.Get("Authorization") != "Bearer key-"+name {
			http.Error(writer, "bad auth", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(writer, `{"id":"`+name+`","model":`+quote(model)+`,"choices":[{"message":{"role":"assistant","content":"hello from `+name+`"}}]}`)
	}))
}

func quote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}

func responsesUpstream(t *testing.T, recorder *upstreamRecorder, name string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record(name)
		if request.URL.Path != "/responses" {
			http.Error(writer, "unexpected path "+request.URL.Path, http.StatusNotFound)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(request.Body).Decode(&payload)
		model, _ := payload["model"].(string)
		stream, _ := payload["stream"].(bool)
		if stream {
			writer.Header().Set("Content-Type", "text/event-stream")
			writer.WriteHeader(http.StatusOK)
			flusher, _ := writer.(http.Flusher)
			chunks := []string{
				"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"model\":" + quote(model) + "}}",
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello from " + name + "\"}",
				"event: response.completed\ndata: {\"type\":\"response.completed\"}",
			}
			for _, chunk := range chunks {
				_, _ = io.WriteString(writer, chunk+"\n\n")
				flusher.Flush()
			}
			return
		}
		_, _ = io.WriteString(writer, `{"id":"resp-`+name+`","object":"response","model":`+quote(model)+`,"output_text":"hello from `+name+`"}`)
	}))
}

func postResponses(t *testing.T, baseURL, model string, stream bool) *http.Response {
	t.Helper()
	payload := fmt.Sprintf(`{"model":%q,"stream":%v,"input":"hi"}`, model, stream)
	request, err := http.NewRequest(http.MethodPost, baseURL+"/v1/responses", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func TestResponsesNonStream(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstream := responsesUpstream(t, recorder, "a")
	defer upstream.Close()
	cfg := testConfig(upstream.URL, upstream.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postResponses(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	body := readBody(t, response)
	if !strings.Contains(body, `"model":"gpt-5.6-sol"`) || !strings.Contains(body, "hello from a") {
		t.Fatalf("unexpected body %q", body)
	}
}

func TestResponsesStream(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstream := responsesUpstream(t, recorder, "a")
	defer upstream.Close()
	cfg := testConfig(upstream.URL, upstream.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postResponses(t, server.URL, "gpt-5.6", true)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	body := readBody(t, response)
	if !strings.Contains(body, "event: response.output_text.delta") || !strings.Contains(body, "event: response.completed") {
		t.Fatalf("unexpected SSE body %q", body)
	}
}

func TestResponsesFallback(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
		http.Error(writer, "a down", http.StatusServiceUnavailable)
	}))
	defer upstreamA.Close()
	upstreamB := responsesUpstream(t, recorder, "b")
	defer upstreamB.Close()
	cfg := testConfig(upstreamA.URL, upstreamB.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postResponses(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	if !strings.Contains(readBody(t, response), "hello from b") {
		t.Fatalf("expected fallback to provider b")
	}
}

func TestResponsesRequiresAuth(t *testing.T) {
	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	cfg.APIKey = "mp-key"
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postResponses(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", response.StatusCode)
	}
	_ = response.Body.Close()
}

func TestChatCompletionsModelMapping(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstream := completionUpstream(t, recorder, "a")
	defer upstream.Close()
	cfg := testConfig(upstream.URL, upstream.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	body := readBody(t, response)
	if !strings.Contains(body, "hello from a") {
		t.Fatalf("unexpected body %q", body)
	}
}

func TestChatCompletionsStream(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
		var payload map[string]any
		_ = json.NewDecoder(request.Body).Decode(&payload)
		model, _ := payload["model"].(string)
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		flusher, _ := writer.(http.Flusher)
		for _, chunk := range []string{`data: {"model":` + quote(model) + `,"delta":"1"}`, `data: {"delta":"2"}`, "data: [DONE]"} {
			_, _ = io.WriteString(writer, chunk+"\n\n")
			flusher.Flush()
		}
	}))
	defer upstream.Close()
	cfg := testConfig(upstream.URL, upstream.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", true)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	body := readBody(t, response)
	if !strings.Contains(body, `"model":"gpt-5.6-sol"`) {
		t.Fatalf("expected upstream model in SSE stream, got %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected stream end marker, got %q", body)
	}
}

func TestFallbackOnHTTPError(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
		http.Error(writer, "provider a down", http.StatusInternalServerError)
	}))
	defer upstreamA.Close()
	upstreamB := completionUpstream(t, recorder, "b")
	defer upstreamB.Close()
	cfg := testConfig(upstreamA.URL, upstreamB.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	if !recorder.called("a") || !recorder.called("b") {
		t.Fatalf("expected both providers called, got %v", recorder.requests)
	}
	if !strings.Contains(readBody(t, response), "hello from b") {
		t.Fatalf("expected response from provider b")
	}
}

func TestFallbackOnNetworkError(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
	}))
	deadURL := upstreamA.URL
	upstreamA.Close()
	upstreamB := completionUpstream(t, recorder, "b")
	defer upstreamB.Close()
	cfg := testConfig(deadURL, upstreamB.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	if !strings.Contains(readBody(t, response), "hello from b") {
		t.Fatalf("expected response from provider b")
	}
}

func TestNoFallbackForwardsError(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
		http.Error(writer, "bad gateway", http.StatusBadGateway)
	}))
	defer upstreamA.Close()
	upstreamB := completionUpstream(t, recorder, "b")
	defer upstreamB.Close()
	cfg := testConfig(upstreamA.URL, upstreamB.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "single", false)
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("unexpected status %d", response.StatusCode)
	}
	if recorder.called("b") {
		t.Fatalf("provider b must not be called")
	}
}

func TestClientErrorNoFallback(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
		http.Error(writer, "bad request", http.StatusBadRequest)
	}))
	defer upstreamA.Close()
	upstreamB := completionUpstream(t, recorder, "b")
	defer upstreamB.Close()
	cfg := testConfig(upstreamA.URL, upstreamB.URL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unexpected status %d", response.StatusCode)
	}
	if recorder.called("b") {
		t.Fatalf("4xx must not trigger fallback")
	}
}

func TestAllProvidersFailed(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("a")
		http.Error(writer, "a down", http.StatusInternalServerError)
	}))
	defer upstreamA.Close()
	upstreamB := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record("b")
	}))
	deadURL := upstreamB.URL
	upstreamB.Close()
	cfg := testConfig(upstreamA.URL, deadURL)
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusBadGateway {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	if !strings.Contains(readBody(t, response), "所有 Provider 请求失败") {
		t.Fatalf("expected synthesized error body")
	}
}

func TestUnknownModel(t *testing.T) {
	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "no-such-model", false)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unexpected status %d", response.StatusCode)
	}
	if !strings.Contains(readBody(t, response), "未配置路由") {
		t.Fatalf("unexpected error body")
	}
}

func TestListModels(t *testing.T) {
	cfg := testConfig("http://127.0.0.1:1", "http://127.0.0.1:1")
	server := newTestServer(t, cfg)
	defer server.Close()

	response, err := http.Get(server.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d", response.StatusCode)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if len(payload.Data) != 2 {
		t.Fatalf("unexpected model count %d", len(payload.Data))
	}
	if payload.Data[0].ID != "gpt-5.6" || payload.Data[1].ID != "single" {
		t.Fatalf("unexpected models %v", payload.Data)
	}
}

func TestAPIKeyAuth(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstream := completionUpstream(t, recorder, "a")
	defer upstream.Close()
	cfg := testConfig(upstream.URL, upstream.URL)
	cfg.APIKey = "mp-secret-key"
	server := newTestServer(t, cfg)
	defer server.Close()

	// 不带密钥 → 401
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.6"}`))
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", response.StatusCode)
	}
	_ = response.Body.Close()

	// 错误密钥 → 401
	request, _ = http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.6"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer wrong-key")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong key, got %d", response.StatusCode)
	}
	_ = response.Body.Close()

	// 正确密钥 → 正常转发
	request, _ = http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.6","messages":[{"role":"user","content":"hi"}]}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer mp-secret-key")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with correct key, got %d: %s", response.StatusCode, readBody(t, response))
	}
	_ = response.Body.Close()

	// /v1/models 同样需要密钥
	response, err = http.Get(server.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for /v1/models without key, got %d", response.StatusCode)
	}
	_ = response.Body.Close()
}

func TestEmptyAPIKeyDisablesAuth(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstream := completionUpstream(t, recorder, "a")
	defer upstream.Close()
	cfg := testConfig(upstream.URL, upstream.URL)
	cfg.APIKey = ""
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 without key when auth disabled, got %d", response.StatusCode)
	}
	_ = response.Body.Close()
}

func TestDisabledProviderSkipped(t *testing.T) {
	recorder := &upstreamRecorder{}
	upstreamA := completionUpstream(t, recorder, "a")
	defer upstreamA.Close()
	upstreamB := completionUpstream(t, recorder, "b")
	defer upstreamB.Close()
	cfg := testConfig(upstreamA.URL, upstreamB.URL)
	disabled := false
	cfg.Providers[0].Enabled = &disabled
	server := newTestServer(t, cfg)
	defer server.Close()

	response := postCompletion(t, server.URL, "gpt-5.6", false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", response.StatusCode, readBody(t, response))
	}
	if recorder.called("a") {
		t.Fatalf("disabled provider must not be called")
	}
	if !strings.Contains(readBody(t, response), "hello from b") {
		t.Fatalf("expected response from provider b")
	}
}
