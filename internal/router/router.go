package router

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BeyondXinXin/modelpilot/internal/config"
	"github.com/BeyondXinXin/modelpilot/internal/health"
	"github.com/BeyondXinXin/modelpilot/internal/portcheck"
	"github.com/BeyondXinXin/modelpilot/internal/provider"
	"github.com/BeyondXinXin/modelpilot/internal/runlog"
	"github.com/BeyondXinXin/modelpilot/internal/stats"
	"github.com/BeyondXinXin/modelpilot/internal/winutil"
)

const maxRequestBody = 64 << 20

type candidate struct {
	provider config.Provider
	model    string
}

type Server struct {
	mu         sync.RWMutex
	cfg        config.Config
	routes     map[string]config.ModelRoute
	providers  map[string]config.Provider
	client     *provider.Client
	stats      *stats.Collector
	monitor    *health.Monitor
	logger     *runlog.Logger
	httpServer *http.Server
	listener   net.Listener
	running    atomic.Bool
}

func New(cfg config.Config, statsCollector *stats.Collector, monitor *health.Monitor, logger *runlog.Logger) *Server {
	server := &Server{
		routes:    make(map[string]config.ModelRoute),
		providers: make(map[string]config.Provider),
		stats:     statsCollector,
		monitor:   monitor,
		logger:    logger,
	}
	server.UpdateConfig(cfg)
	return server
}

func (s *Server) UpdateConfig(cfg config.Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	s.routes = make(map[string]config.ModelRoute, len(cfg.ModelRoutes))
	for _, route := range cfg.ModelRoutes {
		s.routes[route.Name] = route
	}
	s.providers = make(map[string]config.Provider, len(cfg.Providers))
	for _, providerEntry := range cfg.Providers {
		s.providers[providerEntry.Name] = providerEntry
	}
	s.client = provider.New(time.Duration(cfg.RequestTimeoutSeconds) * time.Second)
}

func (s *Server) Config() config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Server) Address() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fmt.Sprintf("http://%s:%d", s.cfg.Service.Host, s.cfg.Service.Port)
}

func (s *Server) Running() bool {
	return s.running.Load()
}

func (s *Server) Start() error {
	if s.running.Load() {
		return nil
	}
	listener, err := s.acquireListener()
	if err != nil {
		return err
	}
	s.httpServer = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	s.listener = listener
	s.running.Store(true)
	go func() {
		serveErr := s.httpServer.Serve(listener)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.logger.Printf("API 服务异常退出: %v", serveErr)
		}
	}()
	s.logger.Printf("API 服务已启动: %s/v1", s.Address())
	return nil
}

// acquireListener 获取监听器，处理端口冲突：
// 1. 端口被残留的 ModelPilot 占用时，直接结束残留进程并复用端口
// 2. 端口被其他程序占用时，自动向后寻找可用端口
func (s *Server) acquireListener() (net.Listener, error) {
	s.mu.RLock()
	host, port := s.cfg.Service.Host, s.cfg.Service.Port
	s.mu.RUnlock()

	if listener, err := tryListen(host, port); err == nil {
		return listener, nil
	}
	info, inspectErr := portcheck.Inspect(host, port)
	if inspectErr == nil && info.Occupied && info.PID != 0 && winutil.IsSelfProcess(info.ProcessName) {
		s.logger.Printf("端口 %d 被残留的 ModelPilot 占用 (PID %d)，关闭后重启", port, info.PID)
		if killErr := portcheck.Terminate(info); killErr != nil {
			return nil, fmt.Errorf("关闭残留 ModelPilot 失败: %w", killErr)
		}
		if _, waitErr := portcheck.WaitUntilFree(host, port, 6*time.Second); waitErr != nil {
			return nil, fmt.Errorf("结束残留进程后端口 %d 仍未释放: %w", port, waitErr)
		}
		listener, listenErr := tryListen(host, port)
		if listenErr != nil {
			return nil, fmt.Errorf("监听 %s 失败: %w", net.JoinHostPort(host, strconv.Itoa(port)), listenErr)
		}
		return listener, nil
	}
	occupant := "未知程序"
	if inspectErr == nil && info.ProcessName != "" {
		occupant = info.ProcessName
	}
	for candidate := port + 1; candidate <= port+50; candidate++ {
		if listener, listenErr := tryListen(host, candidate); listenErr == nil {
			s.mu.Lock()
			s.cfg.Service.Port = candidate
			s.mu.Unlock()
			s.logger.Printf("端口 %d 被 %s 占用，已自动切换到 %d", port, occupant, candidate)
			return listener, nil
		}
	}
	return nil, fmt.Errorf("端口 %d 被 %s 占用，且在 %d-%d 范围内未找到可用端口", port, occupant, port, port+50)
}

func tryListen(host string, port int) (net.Listener, error) {
	return net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(port)))
}

func (s *Server) Stop(ctx context.Context) error {
	if !s.running.Load() {
		return nil
	}
	s.running.Store(false)
	if s.httpServer == nil {
		return nil
	}
	if err := s.httpServer.Shutdown(ctx); err != nil {
		if closeErr := s.httpServer.Close(); closeErr != nil {
			return fmt.Errorf("优雅停止失败: %v; 强制关闭失败: %w", err, closeErr)
		}
	}
	s.logger.Printf("API 服务已停止")
	return nil
}

func (s *Server) Restart(ctx context.Context) error {
	if err := s.Stop(ctx); err != nil {
		return err
	}
	return s.Start()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", s.requireKey(s.handleModelRequest(provider.EndpointChatCompletions)))
	mux.HandleFunc("/v1/responses", s.requireKey(s.handleModelRequest(provider.EndpointResponses)))
	mux.HandleFunc("/v1/models", s.requireKey(s.handleModels))
	mux.HandleFunc("/", s.handleRoot)
	return mux
}

// requireKey 校验客户端携带的本地访问密钥；配置为空时不校验。
func (s *Server) requireKey(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		s.mu.RLock()
		key := s.cfg.APIKey
		s.mu.RUnlock()
		if key != "" && !validKey(request, key) {
			writeAPIError(writer, http.StatusUnauthorized, "未授权：请在客户端配置 API Key 为 ModelPilot 的访问密钥")
			return
		}
		next(writer, request)
	}
}

func validKey(request *http.Request, expected string) bool {
	authorization := strings.TrimSpace(request.Header.Get("Authorization"))
	if !strings.HasPrefix(authorization, "Bearer ") {
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(authorization, "Bearer "))
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

// handleModelRequest 处理指定 OpenAI 兼容端点的模型请求：解析路由、按序回退、透传响应。
func (s *Server) handleModelRequest(endpoint string) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			writeAPIError(writer, http.StatusMethodNotAllowed, "仅支持 POST 方法")
			return
		}
		body, err := io.ReadAll(io.LimitReader(request.Body, maxRequestBody))
		if err != nil {
			writeAPIError(writer, http.StatusBadRequest, "读取请求体失败: "+err.Error())
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			writeAPIError(writer, http.StatusBadRequest, "请求体不是有效的 JSON")
			return
		}
		model, _ := payload["model"].(string)
		model = strings.TrimSpace(model)
		if model == "" {
			writeAPIError(writer, http.StatusBadRequest, "请求体缺少 model 字段")
			return
		}
		stream, _ := payload["stream"].(bool)

		s.mu.RLock()
		route, exists := s.routes[model]
		s.mu.RUnlock()
		if !exists {
			writeAPIError(writer, http.StatusNotFound, fmt.Sprintf("模型 %s 未配置路由", model))
			return
		}
		candidates := s.candidates(route)
		if len(candidates) == 0 {
			writeAPIError(writer, http.StatusBadGateway, fmt.Sprintf("模型 %s 没有可用的 Provider", model))
			return
		}

		var lastError error
		var lastResponse *http.Response
		for index, item := range candidates {
			started := time.Now()
			response, attemptErr := s.client.Call(request.Context(), item.provider, endpoint, item.model, payload)
			if attemptErr != nil {
				s.stats.Record(item.provider.Name, false, time.Since(started))
				s.logger.Servicef(item.provider.Name, "请求失败: %v", attemptErr)
				lastError = attemptErr
				if route.FallbackEnabled() && index < len(candidates)-1 {
					continue
				}
				break
			}
			if provider.FallbackStatus(response.StatusCode) && route.FallbackEnabled() && index < len(candidates)-1 {
				s.stats.Record(item.provider.Name, false, time.Since(started))
				s.logger.Servicef(item.provider.Name, "返回 HTTP %d，切换到下一个 Provider", response.StatusCode)
				_ = response.Body.Close()
				lastResponse = response
				continue
			}
			success := response.StatusCode >= 200 && response.StatusCode < 300
			s.stats.Record(item.provider.Name, success, time.Since(started))
			s.forward(writer, request, response, stream)
			return
		}

		if lastResponse != nil {
			writeAPIError(writer, http.StatusBadGateway, fmt.Sprintf("所有 Provider 请求失败（最后一次 HTTP %d）", lastResponse.StatusCode))
			return
		}
		if lastError != nil {
			status := http.StatusBadGateway
			if errors.Is(lastError, context.DeadlineExceeded) {
				status = http.StatusGatewayTimeout
			}
			writeAPIError(writer, status, "所有 Provider 请求失败："+lastError.Error())
			return
		}
		writeAPIError(writer, http.StatusBadGateway, "所有 Provider 请求失败")
	}
}

func (s *Server) handleModels(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeAPIError(writer, http.StatusMethodNotAllowed, "仅支持 GET 方法")
		return
	}
	s.mu.RLock()
	names := make([]string, 0, len(s.routes))
	for name := range s.routes {
		names = append(names, name)
	}
	s.mu.RUnlock()
	sort.Strings(names)
	data := make([]map[string]any, 0, len(names))
	for _, name := range names {
		data = append(data, map[string]any{"id": name, "object": "model", "created": 0, "owned_by": "modelpilot"})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) handleRoot(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/" {
		http.NotFound(writer, request)
		return
	}
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(writer, "ModelPilot - AI API 路由中枢\r\n\r\nPOST /v1/chat/completions\r\nPOST /v1/responses\r\nGET  /v1/models\r\n")
}

func (s *Server) candidates(route config.ModelRoute) []candidate {
	s.mu.RLock()
	defer s.mu.RUnlock()
	primary := make([]candidate, 0, len(route.Providers))
	secondary := make([]candidate, 0, len(route.Providers))
	for _, entry := range route.Providers {
		providerEntry, exists := s.providers[entry.Provider]
		if !exists || !providerEntry.EnabledValue() {
			continue
		}
		model := entry.Model
		if strings.TrimSpace(model) == "" {
			model = route.Name
		}
		item := candidate{provider: providerEntry, model: model}
		if s.monitor != nil {
			if info, found := s.monitor.Status(entry.Provider); found && info.Status == health.HealthFailed {
				secondary = append(secondary, item)
				continue
			}
		}
		primary = append(primary, item)
	}
	return append(primary, secondary...)
}

func (s *Server) forward(writer http.ResponseWriter, request *http.Request, response *http.Response, stream bool) {
	for key, values := range response.Header {
		switch strings.ToLower(key) {
		case "connection", "keep-alive", "transfer-encoding", "content-length", "content-encoding", "date":
			continue
		}
		for _, value := range values {
			writer.Header().Add(key, value)
		}
	}
	writer.WriteHeader(response.StatusCode)
	flusher, _ := writer.(http.Flusher)
	if stream {
		buffer := make([]byte, 32*1024)
		for {
			readCount, readErr := response.Body.Read(buffer)
			if readCount > 0 {
				if _, writeErr := writer.Write(buffer[:readCount]); writeErr != nil {
					break
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if readErr != nil {
				break
			}
		}
	} else {
		// 非流式响应长时间不结束会导致客户端挂起，超时后强制断开上游连接
		timer := time.AfterFunc(s.requestTimeout(), func() { _ = response.Body.Close() })
		_, _ = io.Copy(writer, response.Body)
		timer.Stop()
	}
	_ = response.Body.Close()
}

func (s *Server) requestTimeout() time.Duration {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return time.Duration(s.cfg.RequestTimeoutSeconds) * time.Second
}

func writeAPIError(writer http.ResponseWriter, status int, message string) {
	writeJSON(writer, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "upstream_error",
			"code":    nil,
		},
	})
}

func writeJSON(writer http.ResponseWriter, status int, payload any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = writer.Write(data)
}
