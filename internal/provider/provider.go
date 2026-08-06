package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/BeyondXinXin/modelpilot/internal/config"
)

const (
	EndpointChatCompletions = "/chat/completions"
	EndpointResponses       = "/responses"
)

type Client struct {
	httpClient *http.Client
}

func New(timeout time.Duration) *Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ResponseHeaderTimeout: timeout,
		TLSHandshakeTimeout:   10 * time.Second,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
	}
	return &Client{httpClient: &http.Client{Transport: transport}}
}

// Call 向上游 Provider 发送一次 OpenAI 兼容请求（指定端点路径）。
// payload 会被就地改写 model 字段后重新序列化，因此调用方无需关心原始请求体格式。
// 返回的 *http.Response 在非 nil 时由调用方负责关闭 Body。
func (c *Client) Call(ctx context.Context, provider config.Provider, endpoint string, model string, payload map[string]any) (*http.Response, error) {
	payload["model"] = model
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化请求体失败: %w", err)
	}
	target := strings.TrimRight(provider.BaseURL, "/") + endpoint
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if provider.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+provider.APIKey)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, classifyError(err)
	}
	return response, nil
}

// ChatCompletion 转发 Chat Completions API 请求。
func (c *Client) ChatCompletion(ctx context.Context, provider config.Provider, model string, payload map[string]any) (*http.Response, error) {
	return c.Call(ctx, provider, EndpointChatCompletions, model, payload)
}

// Responses 转发 Responses API 请求（Codex 等客户端使用）。
func (c *Client) Responses(ctx context.Context, provider config.Provider, model string, payload map[string]any) (*http.Response, error) {
	return c.Call(ctx, provider, EndpointResponses, model, payload)
}

// ListModels 获取上游 Provider 的模型列表（GET /models），返回去重后的模型名。
func (c *Client) ListModels(ctx context.Context, provider config.Provider) ([]string, error) {
	target := strings.TrimRight(provider.BaseURL, "/") + "/models"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if provider.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+provider.APIKey)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, classifyError(err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("上游返回 HTTP %d", response.StatusCode)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %w", err)
	}
	seen := make(map[string]struct{}, len(payload.Data))
	models := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, id)
	}
	return models, nil
}

// FallbackStatus 判断上游返回的 HTTP 状态码是否应触发切换到下一个 Provider。
// 4xx 中的 400/404/422 等属于请求本身的问题，切换 Provider 不会改善，因此不触发。
func FallbackStatus(code int) bool {
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return code >= 500
}

func classifyError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("请求超时: %w", err)
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return fmt.Errorf("连接超时: %w", err)
	}
	return fmt.Errorf("网络错误: %w", err)
}
